package cmd

import (
	"strings"
	"testing"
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
	err = report.ValidateRequiredFlags()
	if err == nil || !strings.Contains(err.Error(), "since") || !strings.Contains(err.Error(), "switch") {
		t.Errorf("report: want --since and --switch required, got %v", err)
	}
}
