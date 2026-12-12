package cmd

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/rig"
)

func TestSeatCheckIsRegistered(t *testing.T) {
	t.Parallel()
	parent, _, err := rootCmd.Find([]string{"seat-check"})
	if err != nil || parent.Name() != "seat-check" {
		t.Fatalf("seat-check not registered on rootCmd: %v", err)
	}
	if parent.GroupID != GroupDiag {
		t.Errorf("seat-check GroupID = %q, want %q", parent.GroupID, GroupDiag)
	}
	report, _, err := parent.Find([]string{"report"})
	if err != nil || report.Name() != "report" {
		t.Fatalf("seat-check has no report subcommand: %v", err)
	}
	for _, name := range []string{"since", "switch"} {
		flag := report.Flags().Lookup(name)
		if flag == nil {
			t.Fatalf("report has no --%s flag", name)
		}
		if _, ok := flag.Annotations[cobra.BashCompOneRequiredFlag]; !ok {
			t.Errorf("report --%s is not marked required", name)
		}
	}
}

func TestSeatCheckReportInLookupErrors(t *testing.T) {
	t.Parallel()
	townErr := errors.New("no town")
	rigErr := errors.New("no rig")
	tests := []struct {
		name         string
		townErr      error
		rigErr       error
		wantErr      error
		wantText     string
		wantRigCalls int
	}{
		{name: "town root lookup fails", townErr: townErr, wantErr: townErr, wantText: "finding the town root", wantRigCalls: 0},
		{name: "rig lookup fails", rigErr: rigErr, wantErr: rigErr, wantText: "finding the current rig", wantRigCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rigCalls := 0
			findTown := func() (string, error) { return "/town", tt.townErr }
			findRig := func(string) (string, *rig.Rig, error) {
				rigCalls++
				return "gastown", nil, tt.rigErr
			}
			err := seatCheckReportIn(findTown, findRig, time.Time{}, time.Time{}, io.Discard)
			if !errors.Is(err, tt.wantErr) || !strings.Contains(err.Error(), tt.wantText) {
				t.Errorf("seatCheckReportIn() error = %v, want it to wrap %v and name %q", err, tt.wantErr, tt.wantText)
			}
			if rigCalls != tt.wantRigCalls {
				t.Errorf("findRig called %d times, want %d", rigCalls, tt.wantRigCalls)
			}
		})
	}
}
