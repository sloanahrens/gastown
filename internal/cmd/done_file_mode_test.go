package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

const doneFileSeatBead = "gt-seat2"

// newDoneFileSeat builds a file-mode seat with the marker, its TASK.md, and a worktree.
func newDoneFileSeat(t *testing.T, marker string) (root, worktree string) {
	t.Helper()
	root = t.TempDir()
	taskDir := filepath.Join(root, taskfile.SeatTaskDir)
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeDoneSeatFile(t, filepath.Join(taskDir, taskfile.ModeFile), marker+"\n")
	writeDoneSeatFile(t, filepath.Join(taskDir, seatTaskFile), "# TASK "+doneFileSeatBead+": a task\n")
	worktree = filepath.Join(root, taskfile.SeatTownDir, "gastown", "polecats", "furiosa", "gastown")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	return root, worktree
}

func writeDoneSeatFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeDoneSeatGit is the git surface a submission reads, with a failure per call.
type fakeDoneSeatGit struct {
	branch, head, defaultBranch string
	branchErr, headErr          error
}

func (f fakeDoneSeatGit) CurrentBranch() (string, error) { return f.branch, f.branchErr }
func (f fakeDoneSeatGit) Rev(string) (string, error)     { return f.head, f.headErr }
func (f fakeDoneSeatGit) RemoteDefaultBranch() string    { return f.defaultBranch }

type doneFileSeatCase struct {
	marker, status, breakTask string
	git                       fakeDoneSeatGit
	pushErr                   error
	olderRaw                  []byte
	wantHandled               bool
	wantPush                  int
	wantErr                   error
	wantText                  string
}

// TestNoBeadAccessFileModeSubmitPushesOnce: a COMPLETED exit in a file-mode
// seat pushes once and writes result.json only on success; failures write nothing.
func TestNoBeadAccessFileModeSubmitPushesOnce(t *testing.T) {
	t.Parallel()
	sub := outbox.Submission{Branch: "polecat/furiosa/gt-seat2+abc", Head: strings.Repeat("ab", 20), Target: "main", SubmittedAt: time.Unix(1, 0).UTC()}
	okGit := fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main"}
	pushErr, branchErr, headErr := errors.New("push refused"), errors.New("detached"), errors.New("no head")
	for name, tc := range map[string]doneFileSeatCase{
		"a successful submit pushes once and writes the submission": {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, wantHandled: true, wantPush: 1},
		"a failed push writes no submission":                        {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, pushErr: pushErr, wantHandled: true, wantPush: 1, wantErr: pushErr},
		"an unreadable branch writes no submission":                 {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branchErr: branchErr}, wantHandled: true, wantPush: 1, wantErr: branchErr},
		"an unreadable head writes no submission":                   {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: "f", headErr: headErr}, wantHandled: true, wantPush: 1, wantErr: headErr},
		"an invalid earlier result writes no submission":            {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, olderRaw: []byte("{"), wantHandled: true, wantPush: 1, wantText: "result"},
		"a missing task file refuses before the push":               {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "missing", wantText: "task file"},
		"a task file naming no bead refuses before the push":        {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "nobead", wantText: "TASK.md"},
		"an unreadable marker refuses before the push":              {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "badmarker", wantText: "marker"},
		"an empty marker leaves the dolt path":                      {status: ExitCompleted, git: okGit, wantHandled: false},
		"a non-completed exit leaves the dolt path":                 {marker: taskfile.ModeFiles, status: ExitDeferred, git: okGit, wantHandled: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, worktree := newDoneFileSeat(t, tc.marker)
			taskDir := filepath.Join(root, taskfile.SeatTaskDir)
			switch tc.breakTask {
			case "missing":
				if err := os.Remove(filepath.Join(taskDir, seatTaskFile)); err != nil {
					t.Fatal(err)
				}
			case "nobead":
				writeDoneSeatFile(t, filepath.Join(taskDir, seatTaskFile), "# TASK\n")
			case "badmarker":
				marker := filepath.Join(taskDir, taskfile.ModeFile)
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(marker, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.olderRaw != nil {
				dir := filepath.Join(root, outbox.Dir)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				writeDoneSeatFile(t, filepath.Join(dir, outbox.ResultFile), string(tc.olderRaw))
			}
			pushes := 0
			handled, err := runDoneFileMode(worktree, tc.status, func() error { pushes++; return tc.pushErr }, tc.git, "", sub.SubmittedAt)
			// wantText names a refusal; otherwise wantErr must match (nil = no error).
			errOK := (tc.wantText != "" && err != nil && strings.Contains(err.Error(), tc.wantText)) || (tc.wantText == "" && errors.Is(err, tc.wantErr))
			if handled != tc.wantHandled || pushes != tc.wantPush || !errOK {
				t.Fatalf("runDoneFileMode = (handled %v, pushes %d, err %v), want (%v, %d, %v) naming %q", handled, pushes, err, tc.wantHandled, tc.wantPush, tc.wantErr, tc.wantText)
			}
			resultPath := filepath.Join(root, outbox.Dir, outbox.ResultFile)
			if err != nil || !handled {
				raw, readErr := os.ReadFile(resultPath)
				if readErr != nil && !os.IsNotExist(readErr) {
					t.Fatalf("reading result.json: %v", readErr)
				}
				if !bytes.Equal(raw, tc.olderRaw) {
					t.Errorf("result.json = %q, want the earlier %q left alone", raw, tc.olderRaw)
				}
				return
			}
			raw, err := os.ReadFile(resultPath)
			if err != nil {
				t.Fatalf("reading result.json: %v", err)
			}
			got, err := outbox.Validate(raw, nil, doneFileSeatBead)
			if err != nil {
				t.Fatalf("result.json does not validate: %v", err)
			}
			if s := got.Submission; got.Status != outbox.StatusDone || s == nil || s.Branch != sub.Branch || s.Head != sub.Head || s.Target != sub.Target || !s.SubmittedAt.Equal(sub.SubmittedAt) {
				t.Errorf("result = status %q, submission %+v, want done with %+v", got.Status, s, sub)
			}
		})
	}
}

//testpolicy:allow parallel — runDone resolves the seat from the process working directory, which the test sets
func TestNoBeadAccessDoneRefusesAFileModeSeatBeforeTheDoltPush(t *testing.T) {
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	writeDoneSeatFile(t, filepath.Join(root, taskfile.SeatTaskDir, seatTaskFile), "# TASK\n")
	//testpolicy:allow no-chdir — runDone finds the seat by walking up from the cwd
	t.Chdir(worktree)
	if err := runDone(nil, nil); err == nil || !strings.Contains(err.Error(), "TASK.md") {
		t.Fatalf("runDone = %v, want the refusal naming TASK.md", err)
	}
}
