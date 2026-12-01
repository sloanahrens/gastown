package done

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/builtbinary"
	"github.com/steveyegge/gastown/internal/git"
)

// fileModeReports stands in for the two reports and records which ran.
type fileModeReports struct {
	throwawayErr, binaryErr error
	throwawayRan, binaryRan bool
}

func (s *fileModeReports) throwaway(*git.Git, string) error {
	s.throwawayRan = true
	return s.throwawayErr
}

func (s *fileModeReports) binaries(builtbinary.Reader, string) error {
	s.binaryRan = true
	return s.binaryErr
}

// TestNoBeadAccessRefusesFirstReport: a refusal or read failure from either
// report is returned, and the binary report does not run after a throwaway error.
func TestNoBeadAccessRefusesFirstReport(t *testing.T) {
	t.Parallel()
	throwawayRefusal := errors.New("throwaway refusal")
	binaryRefusal := errors.New("binary refusal")
	throwawayRead := errors.New("throwaway read failed")
	binaryRead := errors.New("binary read failed")
	tests := []struct {
		name       string
		reports    fileModeReports
		want       error
		wantBinary bool
	}{
		{"throwaway refusal", fileModeReports{throwawayErr: throwawayRefusal}, throwawayRefusal, false},
		{"binary refusal", fileModeReports{binaryErr: binaryRefusal}, binaryRefusal, true},
		{"throwaway read fails", fileModeReports{throwawayErr: throwawayRead}, throwawayRead, false},
		{"binary read fails", fileModeReports{binaryErr: binaryRead}, binaryRead, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := tc.reports
			err := checkFileModeBranch(new(bytes.Buffer), nil, "origin/main", false, s.throwaway, s.binaries)
			if !errors.Is(err, tc.want) {
				t.Fatalf("checkFileModeBranch() = %v, want %v", err, tc.want)
			}
			if s.binaryRan != tc.wantBinary {
				t.Errorf("binary report ran = %v, want %v", s.binaryRan, tc.wantBinary)
			}
		})
	}
}

// TestNoBeadAccessCleanBranchReturnsNil: both reports pass, so the check passes.
func TestNoBeadAccessCleanBranchReturnsNil(t *testing.T) {
	t.Parallel()
	s := &fileModeReports{}
	if err := checkFileModeBranch(new(bytes.Buffer), nil, "origin/main", false, s.throwaway, s.binaries); err != nil {
		t.Fatalf("checkFileModeBranch() = %v, want nil for a clean branch", err)
	}
}

// TestNoBeadAccessAllowSkipsBothWithWarning: the option skips both reports, which
// would refuse here, and prints the warning naming the flag and the base.
func TestNoBeadAccessAllowSkipsBothWithWarning(t *testing.T) {
	t.Parallel()
	s := &fileModeReports{throwawayErr: errors.New("throwaway refusal"), binaryErr: errors.New("binary refusal")}
	var warn bytes.Buffer
	if err := checkFileModeBranch(&warn, nil, "origin/main", true, s.throwaway, s.binaries); err != nil {
		t.Fatalf("checkFileModeBranch() = %v, want nil with the allow option set", err)
	}
	if s.throwawayRan || s.binaryRan {
		t.Errorf("throwaway ran = %v, binary ran = %v; want neither with the allow option set", s.throwawayRan, s.binaryRan)
	}
	want := "skipping throwaway-file and built-binary checks (--allow-throwaway-paths): the branch may add scratch files or an executable to origin/main"
	if !strings.Contains(warn.String(), want) {
		t.Errorf("warning = %q, want it to contain %q", warn.String(), want)
	}
}
