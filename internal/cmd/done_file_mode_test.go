package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/done"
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
// pushes counts the calls the file-mode submission makes, so a row asserts the
// branch is pushed once and not at all before the push can run.
type fakeDoneSeatGit struct {
	branch, head, defaultBranch string
	branchErr, headErr, pushErr error
	pushes                      int
}

func (f *fakeDoneSeatGit) CurrentBranch() (string, error) { return f.branch, f.branchErr }
func (f *fakeDoneSeatGit) Rev(string) (string, error)     { return f.head, f.headErr }
func (f *fakeDoneSeatGit) RemoteDefaultBranch() string    { return f.defaultBranch }
func (f *fakeDoneSeatGit) Push(string, string, bool) error {
	f.pushes++
	return f.pushErr
}

// The stale-base check runs only on the dolt path; the file-mode rows never
// reach it, and the dolt-mode control only needs it to answer.
func (f *fakeDoneSeatGit) FetchRefspecWithTimeout(string, string, time.Duration) error { return nil }
func (f *fakeDoneSeatGit) CountCommitsBehind(string) (int, error)                      { return 0, nil }

type doneFileSeatCase struct {
	marker, status, breakTask string
	git                       fakeDoneSeatGit
	olderRaw                  []byte
	wantHandled               bool
	wantPush                  int
	wantErr                   error
	wantText                  string
}

// TestNoBeadAccessFileModeSubmitPushesOnce: a file-mode COMPLETED exit pushes
// the branch once with git and writes result.json only on success.
func TestNoBeadAccessFileModeSubmitPushesOnce(t *testing.T) {
	t.Parallel()
	sub := outbox.Submission{Branch: "polecat/furiosa/gt-seat2+abc", Head: strings.Repeat("ab", 20), Target: "main", SubmittedAt: time.Unix(1, 0).UTC()}
	okGit := fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main"}
	pushErr, branchErr, headErr := errors.New("push refused"), errors.New("detached"), errors.New("no head")
	for name, tc := range map[string]doneFileSeatCase{
		"a successful submit pushes once and writes the submission":    {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, wantHandled: true, wantPush: 1},
		"a failed push writes no submission":                           {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, pushErr: pushErr}, wantHandled: true, wantPush: 1, wantErr: pushErr},
		"an unreadable branch pushes nothing and writes no submission": {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branchErr: branchErr}, wantHandled: true, wantPush: 0, wantErr: branchErr},
		"an unreadable head writes no submission":                      {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: "f", headErr: headErr}, wantHandled: true, wantPush: 1, wantErr: headErr},
		"an invalid earlier result writes no submission":               {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, olderRaw: []byte("{"), wantHandled: true, wantPush: 1, wantText: "result"},
		"a missing task file errors before the push":                   {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "missing", wantText: "task file"},
		"a task file naming no bead errors before the push":            {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "nobead", wantText: "TASK.md"},
		"an unreadable marker errors before the push":                  {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "badmarker", wantText: "marker"},
		"an empty marker leaves the dolt path":                         {status: ExitCompleted, git: okGit, wantHandled: false},
		"a non-completed exit leaves the dolt path":                    {marker: taskfile.ModeFiles, status: ExitDeferred, git: okGit, wantHandled: false},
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
			g := tc.git // a copy: pushes is recorded under this subtest's parallel run
			handled, err := runDoneFileMode(worktree, tc.status, &g, "", sub.SubmittedAt)
			// wantText names a refusal; otherwise wantErr must match (nil = no error).
			errOK := (tc.wantText != "" && err != nil && strings.Contains(err.Error(), tc.wantText)) || (tc.wantText == "" && errors.Is(err, tc.wantErr))
			if handled != tc.wantHandled || g.pushes != tc.wantPush || !errOK {
				t.Fatalf("runDoneFileMode = (handled %v, pushes %d, err %v), want (%v, %d, %v) naming %q", handled, g.pushes, err, tc.wantHandled, tc.wantPush, tc.wantErr, tc.wantText)
			}
			resultPath := filepath.Join(root, outbox.Dir, outbox.ResultFile)
			raw, readErr := os.ReadFile(resultPath)
			if readErr != nil && !os.IsNotExist(readErr) {
				t.Fatalf("reading result.json: %v", readErr)
			}
			if err != nil || !handled {
				if !bytes.Equal(raw, tc.olderRaw) {
					t.Errorf("result.json = %q, want the earlier %q left alone", raw, tc.olderRaw)
				}
				return
			}
			got, verr := outbox.Validate(raw, nil, doneFileSeatBead)
			if verr != nil {
				t.Fatalf("result.json does not validate: %v", verr)
			}
			if s := got.Submission; got.Status != outbox.StatusDone || s == nil || s.Branch != sub.Branch || s.Head != sub.Head || s.Target != sub.Target || !s.SubmittedAt.Equal(sub.SubmittedAt) {
				t.Errorf("result = status %q, submission %+v, want done with %+v", got.Status, s, sub)
			}
		})
	}
}

// TestNoBeadAccessDoneStopsAFileModeSeatBeforeTheDoltPush drives the refusal seam without changing the working directory.
func TestNoBeadAccessDoneStopsAFileModeSeatBeforeTheDoltPush(t *testing.T) {
	t.Parallel()
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	writeDoneSeatFile(t, filepath.Join(root, taskfile.SeatTaskDir, seatTaskFile), "# TASK\n")
	pushes := 0
	if err := runDoneFileModeOrPush(worktree, ExitCompleted, func() error { pushes++; return nil }, &fakeDoneSeatGit{}, "", time.Unix(1, 0)); err == nil || !strings.Contains(err.Error(), "TASK.md") || pushes != 0 {
		t.Fatalf("runDoneFileModeOrPush = (pushes %d, err %v), want the refusal naming TASK.md before any push", pushes, err)
	}
}

// noBeadAccessDoneStore is the bead store a file-mode gt done must never
// reach: a bead read fails the test. It wraps a non-nil fake, so a method it
// does not override answers from the fake instead of panicking on an embedded
// nil client (gt-ekxgzt).
type noBeadAccessDoneStore struct {
	*beadsfake.Fake
	t     *testing.T
	calls int
}

func (s *noBeadAccessDoneStore) Show(id string) (*beads.Issue, error) {
	s.calls++
	s.t.Errorf("file-mode gt done read bead %q; it must make no bead call", id)
	return nil, nil
}

// TestNoBeadAccessDoneMakesNoBeadCall: a successful file-mode gt done pushes
// the seat's branch with git and writes result.json without running the dolt
// submission. runDoneWork's submit door stands in for done.Run, the one path
// that reaches the seat's bead, and its store fake fails the test on any read,
// so a file-mode run that opened the bead would fail here (gt-ekxgzt).
func TestNoBeadAccessDoneMakesNoBeadCall(t *testing.T) {
	t.Parallel()
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	sub := outbox.Submission{Branch: "polecat/furiosa/gt-seat2+abc", Head: strings.Repeat("ab", 20), Target: "main", SubmittedAt: time.Unix(1, 0).UTC()}
	g := &fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main"}
	store := &noBeadAccessDoneStore{Fake: beadsfake.New(), t: t}
	submit := func(done.Options) error {
		store.Show(doneFileSeatBead)
		return nil
	}
	if err := runDoneWork(worktree, done.Options{Status: ExitCompleted}, g, submit, sub.SubmittedAt); err != nil {
		t.Fatalf("runDoneWork = %v, want the file-mode submission", err)
	}
	if store.calls != 0 {
		t.Fatalf("the dolt submission made %d bead call(s); a file-mode gt done must make no bead call", store.calls)
	}
	if g.pushes != 1 {
		t.Errorf("git push calls = %d, want the seat's branch pushed once", g.pushes)
	}
	raw, err := os.ReadFile(filepath.Join(root, outbox.Dir, outbox.ResultFile))
	if err != nil {
		t.Fatalf("reading result.json: %v", err)
	}
	got, verr := outbox.Validate(raw, nil, doneFileSeatBead)
	if verr != nil {
		t.Fatalf("result.json does not validate: %v", verr)
	}
	if s := got.Submission; got.Status != outbox.StatusDone || s == nil || s.Branch != sub.Branch || s.Head != sub.Head || s.Target != sub.Target {
		t.Errorf("result = status %q, submission %+v, want done with %+v", got.Status, s, sub)
	}
}

// TestNoBeadAccessDoneRunsTheSubmissionForADoltSeat: a seat without the
// file-mode marker runs the injected submit door. It proves the door in
// TestNoBeadAccessDoneMakesNoBeadCall is the one the dolt path uses; that
// test's zero bead reads are the file-mode branch skipping it (gt-ekxgzt).
func TestNoBeadAccessDoneRunsTheSubmissionForADoltSeat(t *testing.T) {
	t.Parallel()
	_, worktree := newDoneFileSeat(t, "")
	submits := 0
	submit := func(done.Options) error {
		submits++
		return nil
	}
	if err := runDoneWork(worktree, done.Options{Status: ExitCompleted}, &fakeDoneSeatGit{}, submit, time.Unix(1, 0)); err != nil {
		t.Fatalf("runDoneWork = %v, want the dolt submission", err)
	}
	if submits != 1 {
		t.Fatalf("dolt gt done ran the submission %d time(s), want once; the injected door must be the one the dolt path uses", submits)
	}
}
