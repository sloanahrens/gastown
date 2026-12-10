package done

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/builtbinary"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/taskfile"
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

// fileModeRevertGit stands in for the worktree the revert report reads: an empty
// branch diff, a fixed subject and a fixed HEAD.
type fileModeRevertGit struct{}

func (fileModeRevertGit) DiffStatThreeDot(string, string) (string, error) { return "", nil }
func (fileModeRevertGit) CommitSubject(string) (string, error)            { return "subject", nil }
func (fileModeRevertGit) Rev(string) (string, error) {
	return "0000000000000000000000000000000000000000", nil
}
func (fileModeRevertGit) IsAncestor(string, string) (bool, error) { return false, nil }

// revertDetected is a detection that finds one merged commit undone.
func revertDetected() (git.RevertReport, error) {
	return git.RevertReport{Reverted: []git.RevertedMerge{{
		Commit: "1111111111111111111111111111111111111111",
		Paths:  []string{"internal/x/x.go"},
	}}}, nil
}

// revertClean is a detection that finds nothing undone.
func revertClean() (git.RevertReport, error) {
	return git.RevertReport{}, nil
}

// revertCheck is the revert report with the detection given and no waiver.
func revertCheck(t *testing.T, detect func() (git.RevertReport, error)) func() error {
	return func() error { return fileModeRevertCheck(fileModeRevertGit{}, detect, "origin/main", t.TempDir()) }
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
			err := checkFileModeBranch(new(bytes.Buffer), nil, "origin/main", false, false, revertCheck(t, revertClean), s.throwaway, s.binaries)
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
	if err := checkFileModeBranch(new(bytes.Buffer), nil, "origin/main", false, false, revertCheck(t, revertClean), s.throwaway, s.binaries); err != nil {
		t.Fatalf("checkFileModeBranch() = %v, want nil for a clean branch", err)
	}
}

// TestNoBeadAccessAllowSkipsBothWithWarning: the option skips both reports, which
// would refuse here, and prints the warning naming the flag and the base.
func TestNoBeadAccessAllowSkipsBothWithWarning(t *testing.T) {
	t.Parallel()
	s := &fileModeReports{throwawayErr: errors.New("throwaway refusal"), binaryErr: errors.New("binary refusal")}
	var warn bytes.Buffer
	if err := checkFileModeBranch(&warn, nil, "origin/main", true, false, revertCheck(t, revertClean), s.throwaway, s.binaries); err != nil {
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

// TestNoBeadAccessRevertRunsFirst: the revert report runs before both file reports.
// A detected revert refuses before either file report, even with the file checks
// allowed; a detection error refuses the same way; a clean report hands on to both.
func TestNoBeadAccessRevertRunsFirst(t *testing.T) {
	t.Parallel()
	detectErr := errors.New("detection failed")
	tests := []struct {
		name          string
		detect        func() (git.RevertReport, error)
		allow         bool
		wantErr       bool
		wantThrowaway bool
		wantBinary    bool
	}{
		{"detected revert refuses", revertDetected, false, true, false, false},
		{"detected revert refuses with the file checks allowed", revertDetected, true, true, false, false},
		{"detection error refuses", func() (git.RevertReport, error) { return git.RevertReport{}, detectErr }, false, true, false, false},
		{"clean report passes on to both file reports", revertClean, false, false, true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &fileModeReports{}
			err := checkFileModeBranch(new(bytes.Buffer), nil, "origin/main", tc.allow, false, revertCheck(t, tc.detect), s.throwaway, s.binaries)
			if (err != nil) != tc.wantErr {
				t.Fatalf("checkFileModeBranch() = %v, want a refusal %v", err, tc.wantErr)
			}
			if s.throwawayRan != tc.wantThrowaway || s.binaryRan != tc.wantBinary {
				t.Errorf("throwaway ran = %v, binary ran = %v; want %v, %v", s.throwawayRan, s.binaryRan, tc.wantThrowaway, tc.wantBinary)
			}
		})
	}
}

// TestNoBeadAccessRevertRefusalSaysEscalate: the refusal names the reverted path
// and tells the seat to escalate, since a file-mode seat has no bead to waive a deletion on.
func TestNoBeadAccessRevertRefusalSaysEscalate(t *testing.T) {
	t.Parallel()
	err := fileModeRevertCheck(fileModeRevertGit{}, revertDetected, "origin/main", t.TempDir())
	if err == nil {
		t.Fatal("fileModeRevertCheck() = nil, want a refusal for a detected revert")
	}
	for _, want := range []string{"undoes: internal/x/x.go", "gt escalate"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal = %q, want it to contain %q", err.Error(), want)
		}
	}
}

// TestNoBeadAccessDetectionErrorRefuses: a detection that cannot run refuses and
// keeps its cause, rather than reading as a branch that reverts nothing.
func TestNoBeadAccessDetectionErrorRefuses(t *testing.T) {
	t.Parallel()
	detectErr := errors.New("detection failed")
	err := fileModeRevertCheck(fileModeRevertGit{}, func() (git.RevertReport, error) { return git.RevertReport{}, detectErr }, "origin/main", t.TempDir())
	if !errors.Is(err, detectErr) {
		t.Fatalf("fileModeRevertCheck() = %v, want the detection error %v", err, detectErr)
	}
}

// TestFileModeRevertCheckHonorsTheWaiver: the revert report reads the seat's
// staged deletes-by-spec waiver, so a deletion the bead's spec names submits,
// and a partly named, absent or unreadable waiver each refuses with its own
// reason.
func TestFileModeRevertCheckHonorsTheWaiver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, waiver, want string
		dir                bool
	}{
		{"every path named", "remove internal/x/x.go", "", false},
		{"only some named", "remove internal/other/x.go", "unnamed: internal/x/x.go", false},
		{"no waiver", "", "the bead's description must name every deleted path", false},
		{"an unreadable waiver", "", "reading the seat waiver", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			taskDir := t.TempDir()
			path := filepath.Join(taskDir, taskfile.WaiverFile)
			if tc.dir {
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			} else if tc.waiver != "" {
				if err := os.WriteFile(path, []byte(tc.waiver), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			err := fileModeRevertCheck(fileModeRevertGit{}, revertDetected, "origin/main", taskDir)
			if (err == nil) != (tc.want == "") || (err != nil && !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("fileModeRevertCheck() = %v, want a refusal containing %q", err, tc.want)
			}
		})
	}
}

// TestFileModeAllowRevertsSkipsRevertReport: allow-reverts skips the seat revert
// report even where it would refuse, runs both file reports, and warns that the
// host judges the reverts against the bead as it is now.
func TestFileModeAllowRevertsSkipsRevertReport(t *testing.T) {
	t.Parallel()
	s := &fileModeReports{}
	revertRan := false
	revert := func() error {
		revertRan = true
		return errors.New("revert refusal")
	}
	var warn bytes.Buffer
	if err := checkFileModeBranch(&warn, nil, "origin/main", false, true, revert, s.throwaway, s.binaries); err != nil {
		t.Fatalf("checkFileModeBranch() = %v, want nil with allow-reverts set", err)
	}
	if revertRan {
		t.Error("revert report ran, want it skipped with allow-reverts set")
	}
	if !s.throwawayRan || !s.binaryRan {
		t.Errorf("throwaway ran = %v, binary ran = %v; want both with allow-reverts set", s.throwawayRan, s.binaryRan)
	}
	want := "the host judges the reverts against the bead as it is now"
	if !strings.Contains(warn.String(), want) {
		t.Errorf("warning = %q, want it to contain %q", warn.String(), want)
	}
}

// TestFileModeRefusesRevertWithoutAllowReverts: without allow-reverts a reverting
// branch with no waiver is refused before the file reports, and the refusal names
// gt done --allow-reverts for a bead changed after the session started.
func TestFileModeRefusesRevertWithoutAllowReverts(t *testing.T) {
	t.Parallel()
	s := &fileModeReports{}
	err := checkFileModeBranch(new(bytes.Buffer), nil, "origin/main", false, false, revertCheck(t, revertDetected), s.throwaway, s.binaries)
	if err == nil {
		t.Fatal("checkFileModeBranch() = nil, want a refusal for an unwaived revert")
	}
	if !strings.Contains(err.Error(), "run gt done --allow-reverts") {
		t.Errorf("refusal = %q, want it to name gt done --allow-reverts", err.Error())
	}
	if s.throwawayRan || s.binaryRan {
		t.Errorf("throwaway ran = %v, binary ran = %v; want neither after a revert refusal", s.throwawayRan, s.binaryRan)
	}
}
