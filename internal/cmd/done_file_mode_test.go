package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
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
	pushes, staleChecks         int
	behind                      int
	fetchErr                    error
}

func (f *fakeDoneSeatGit) CurrentBranch() (string, error) { return f.branch, f.branchErr }
func (f *fakeDoneSeatGit) Rev(string) (string, error)     { return f.head, f.headErr }
func (f *fakeDoneSeatGit) RemoteDefaultBranch() string    { return f.defaultBranch }
func (f *fakeDoneSeatGit) Push(string, string, bool) error {
	f.pushes++
	return f.pushErr
}

// staleChecks counts the stale-base fetches, which both submission paths make
// before their push.
func (f *fakeDoneSeatGit) FetchRefspecWithTimeout(string, string, time.Duration) error {
	f.staleChecks++
	return f.fetchErr
}
func (f *fakeDoneSeatGit) CountCommitsBehind(string) (int, error) { return f.behind, nil }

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
			handled, err := runDoneFileMode(worktree, tc.status, &g, io.Discard, "", sub.SubmittedAt)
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
	if err := runDoneFileModeOrPush(worktree, ExitCompleted, func() error { pushes++; return nil }, &fakeDoneSeatGit{}, io.Discard, "", time.Unix(1, 0)); err == nil || !strings.Contains(err.Error(), "TASK.md") || pushes != 0 {
		t.Fatalf("runDoneFileModeOrPush = (pushes %d, err %v), want the refusal naming TASK.md before any push", pushes, err)
	}
}

// noBeadStore is the bead store a file-mode gt done must never reach: every
// method fails the test, so no bead call passes silently (gt-ekxgzt).
type noBeadStore struct {
	t     interface{ Errorf(string, ...any) }
	calls int
}

var _ beads.Client = (*noBeadStore)(nil)

// refuse records a bead call and fails the test: a file-mode gt done makes none.
func (s *noBeadStore) refuse(method string) error {
	s.calls++
	s.t.Errorf("file-mode gt done called %s; it must make no bead call", method)
	return errors.New("no bead access")
}

func (s *noBeadStore) Show(string) (issue *beads.Issue, err error) { return issue, s.refuse("Show") }
func (s *noBeadStore) ShowText(string, []string) (text string, err error) {
	return text, s.refuse("ShowText")
}
func (s *noBeadStore) ShowMultiple([]string) (issues map[string]*beads.Issue, err error) {
	return issues, s.refuse("ShowMultiple")
}
func (s *noBeadStore) List(beads.ListOptions) (issues []*beads.Issue, err error) {
	return issues, s.refuse("List")
}
func (s *noBeadStore) ListByAssignee(string) (issues []*beads.Issue, err error) {
	return issues, s.refuse("ListByAssignee")
}
func (s *noBeadStore) GetAssignedIssue(string) (issue *beads.Issue, err error) {
	return issue, s.refuse("GetAssignedIssue")
}
func (s *noBeadStore) ListIssueStatuses(...beads.IssueStatus) (issues []*beads.Issue, err error) {
	return issues, s.refuse("ListIssueStatuses")
}
func (s *noBeadStore) ListAssignedIssueStatuses(string, ...beads.IssueStatus) (issues []*beads.Issue, err error) {
	return issues, s.refuse("ListAssignedIssueStatuses")
}
func (s *noBeadStore) Ready() (issues []*beads.Issue, err error) { return issues, s.refuse("Ready") }
func (s *noBeadStore) ReadyAll() (issues []*beads.Issue, err error) {
	return issues, s.refuse("ReadyAll")
}
func (s *noBeadStore) ReadyFiltered(beads.ReadyOptions) (issues []*beads.Issue, err error) {
	return issues, s.refuse("ReadyFiltered")
}
func (s *noBeadStore) Children(string) (issues []*beads.Issue, err error) {
	return issues, s.refuse("Children")
}
func (s *noBeadStore) ChildrenOf(...string) (issues map[string][]*beads.Issue, err error) {
	return issues, s.refuse("ChildrenOf")
}
func (s *noBeadStore) Comments(string) (list []beads.Comment, err error) {
	return list, s.refuse("Comments")
}
func (s *noBeadStore) Create(beads.CreateOptions) (issue *beads.Issue, err error) {
	return issue, s.refuse("Create")
}
func (s *noBeadStore) Update(string, beads.UpdateOptions) (err error) { return s.refuse("Update") }
func (s *noBeadStore) Close(...string) (err error)                    { return s.refuse("Close") }
func (s *noBeadStore) CloseWithReason(string, ...string) (err error) {
	return s.refuse("CloseWithReason")
}
func (s *noBeadStore) ForceCloseWithReason(string, ...string) (err error) {
	return s.refuse("ForceCloseWithReason")
}
func (s *noBeadStore) DeleteIssues(...string) (err error)    { return s.refuse("DeleteIssues") }
func (s *noBeadStore) Release(string) (err error)            { return s.refuse("Release") }
func (s *noBeadStore) AddComment(string, string) (err error) { return s.refuse("AddComment") }
func (s *noBeadStore) AddCommentAs(string, string, string) (err error) {
	return s.refuse("AddCommentAs")
}
func (s *noBeadStore) AddDependency(string, string) (err error) { return s.refuse("AddDependency") }
func (s *noBeadStore) AddTypedDependency(string, string, string) (err error) {
	return s.refuse("AddTypedDependency")
}
func (s *noBeadStore) DepList(string, string) (deps []beads.IssueDep, err error) {
	return deps, s.refuse("DepList")
}
func (s *noBeadStore) DepListUp(string, string) (deps []beads.IssueDep, err error) {
	return deps, s.refuse("DepListUp")
}
func (s *noBeadStore) RemoveDependency(string, string) (err error) {
	return s.refuse("RemoveDependency")
}
func (s *noBeadStore) AppendNotes(string, string) (err error) { return s.refuse("AppendNotes") }
func (s *noBeadStore) GateCheck(...string) (text string, err error) {
	return text, s.refuse("GateCheck")
}
func (s *noBeadStore) ReleaseIfAssignee(string, string) (ok bool, err error) {
	return ok, s.refuse("ReleaseIfAssignee")
}
func (s *noBeadStore) TransferIfAssignee(string, string, string, string) (ok bool, err error) {
	return ok, s.refuse("TransferIfAssignee")
}
func (s *noBeadStore) WriteCostSample(context.Context, beads.Sample) (err error) {
	return s.refuse("WriteCostSample")
}
func (s *noBeadStore) ReadCostSamples(context.Context, string, time.Time, int) (samples []beads.Sample, err error) {
	return samples, s.refuse("ReadCostSamples")
}
func (s *noBeadStore) CheckUsageRecordRow(context.Context, beads.UsageRecordRow) (err error) {
	return s.refuse("CheckUsageRecordRow")
}
func (s *noBeadStore) WriteUsageRecord(context.Context, beads.UsageRecordRow) (err error) {
	return s.refuse("WriteUsageRecord")
}
func (s *noBeadStore) ReadUsageRecords(context.Context, time.Time, int) (rows []beads.UsageRecordRow, err error) {
	return rows, s.refuse("ReadUsageRecords")
}

// TestNoBeadAccessDoneMakesNoBeadCall: a successful file-mode gt done pushes
// the seat's branch and writes result.json without the dolt submission, whose
// store fake here fails the test on any bead call (gt-ekxgzt).
func TestNoBeadAccessDoneMakesNoBeadCall(t *testing.T) {
	t.Parallel()
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	sub := outbox.Submission{Branch: "polecat/furiosa/gt-seat2+abc", Head: strings.Repeat("ab", 20), Target: "main", SubmittedAt: time.Unix(1, 0).UTC()}
	g := &fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main"}
	store := &noBeadStore{t: t}
	submit := func(done.Options) error {
		_, _ = store.Show(doneFileSeatBead)
		return nil
	}
	if err := runDoneWork(worktree, done.Options{Status: ExitCompleted}, g, submit, io.Discard, sub.SubmittedAt); err != nil {
		t.Fatalf("runDoneWork = %v, want the file-mode submission", err)
	}
	if store.calls != 0 {
		t.Fatalf("the dolt submission made %d bead call(s); a file-mode gt done must make no bead call", store.calls)
	}
	if g.pushes != 1 || g.staleChecks != 1 {
		t.Errorf("push calls = %d, stale-base checks = %d, want one of each", g.pushes, g.staleChecks)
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

// TestNoBeadAccessDoneRunsTheSubmissionForADoltSeat: a seat without the marker
// runs the injected submit door, so the door in the test above is the one the
// dolt path uses (gt-ekxgzt).
func TestNoBeadAccessDoneRunsTheSubmissionForADoltSeat(t *testing.T) {
	t.Parallel()
	_, worktree := newDoneFileSeat(t, "")
	submits := 0
	submit := func(done.Options) error {
		submits++
		return nil
	}
	if err := runDoneWork(worktree, done.Options{Status: ExitCompleted}, &fakeDoneSeatGit{}, submit, io.Discard, time.Unix(1, 0)); err != nil {
		t.Fatalf("runDoneWork = %v, want the dolt submission", err)
	}
	if submits != 1 {
		t.Fatalf("dolt gt done ran the submission %d time(s), want once; the injected door must be the one the dolt path uses", submits)
	}
}

// TestNoBeadAccessDoneWarnsAboutAStaleBase: a file-mode submission writes the
// stale-base warning, and the failed-refresh line, to the caller's writer.
func TestNoBeadAccessDoneWarnsAboutAStaleBase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		behind   int
		fetchErr error
		want     string
	}{
		{"a base far behind", staleBaseThreshold + 1, nil, "Warning: your branch base is"},
		{"a refresh that fails", 0, errors.New("offline"), "could not refresh origin/main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			g := &fakeDoneSeatGit{branch: "polecat/furiosa/gt-seat2+abc", head: strings.Repeat("ab", 20), defaultBranch: "main", behind: tc.behind, fetchErr: tc.fetchErr}
			var warn strings.Builder
			if _, err := runDoneFileMode(worktree, ExitCompleted, g, &warn, "", time.Unix(1, 0)); err != nil {
				t.Fatalf("runDoneFileMode = %v", err)
			}
			if !strings.Contains(warn.String(), tc.want) || g.pushes != 1 {
				t.Errorf("warning %q, pushes %d, want %q and one push", warn.String(), g.pushes, tc.want)
			}
		})
	}
}

// errorfRecorder keeps the failures a noBeadStore reports.
type errorfRecorder struct{ got []string }

func (r *errorfRecorder) Errorf(format string, args ...any) {
	r.got = append(r.got, fmt.Sprintf(format, args...))
}

// TestNoBeadAccessStoreRefusesAWrite: a call other than Show fails the fake too.
func TestNoBeadAccessStoreRefusesAWrite(t *testing.T) {
	t.Parallel()
	rec := &errorfRecorder{}
	store := &noBeadStore{t: rec}
	if err := store.Update(doneFileSeatBead, beads.UpdateOptions{}); err == nil || len(rec.got) != 1 || !strings.Contains(rec.got[0], "Update") {
		t.Errorf("Update = %v, failures %q, want an error and one failure naming Update", err, rec.got)
	}
}
