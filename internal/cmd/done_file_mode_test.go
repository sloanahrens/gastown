package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/git"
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
// branch is pushed once and not at all before the push can run. fetches counts
// the fetches (the stale-base refresh, then the base fetch), so a row asserts the
// box check runs before them; refspecs records each fetch's refspec in order.
// fetchErr fails the first fetch, baseFetchErr every later one.
type fakeDoneSeatGit struct {
	branch, head, defaultBranch string
	branchErr, headErr, pushErr error
	pushes                      int
	fetches                     int
	refspecs                    []string
	behind                      int
	fetchErr                    error
	baseFetchErr                error
	// recoverCalls counts the calls RecoverRefusedPush makes, which returns
	// recovered, diagnosis and recoverErr and records its branch and base.
	recoverCalls               int
	recovered                  bool
	diagnosis                  string
	recoverErr                 error
	recoverBranch, recoverBase string
	// retryPushErr is returned by every Push after the first; pushed and forced
	// record each Push, originTip is Rev("origin/<branch>"), and the two errors
	// drive the rework branch move.
	retryPushErr          error
	pushed                []string
	forced                []bool
	originTip             string
	checkoutErr, resetErr error
	// work is the status CheckUncommittedWork reports; nil is a clean status, and
	// workNil reports a nil status. workErr is the error it returns beside either.
	work    *git.UncommittedWorkStatus
	workNil bool
	workErr error
	// stripCalls counts StripAttribution; stripBases and order record its baseRefs and "strip"/"push" order; stripErr is its failure.
	stripCalls int
	stripBases []string
	order      []string
	stripErr   error
	// addedCalls counts CommittedLinesSince and addedBases records its bases; added and addedErr are what it returns.
	addedCalls int
	addedBases []string
	added      int
	addedErr   error
	// worktreeCalls counts AddedLinesSince, which the file-mode check must not call.
	worktreeCalls int
	worktree      int
	// changed and changedErr are DiffNamesKept's result; files is each path's bytes at HEAD (a listed path absent from files reads as ErrNotAtRef); readErr fails every read.
	changed    []string
	changedErr error
	files      map[string][]byte
	readErr    error
	workDir    string
	// diff and diffErr are Output's result, which presubmit.ReadDiff takes as its Runner.
	diff    []byte
	diffErr error
}

func (f *fakeDoneSeatGit) CurrentBranch() (string, error) { return f.branch, f.branchErr }
func (f *fakeDoneSeatGit) Rev(ref string) (string, error) {
	if ref == "origin/"+f.branch && f.originTip != "" {
		return f.originTip, f.headErr
	}
	return f.head, f.headErr
}
func (f *fakeDoneSeatGit) RemoteDefaultBranch() string { return f.defaultBranch }
func (f *fakeDoneSeatGit) Push(_ string, branch string, force bool) error {
	f.pushes++
	f.pushed = append(f.pushed, branch)
	f.forced = append(f.forced, force)
	f.order = append(f.order, "push")
	if f.pushes > 1 {
		return f.retryPushErr
	}
	return f.pushErr
}

func (f *fakeDoneSeatGit) CheckoutNewBranch(branch, startPoint string) error {
	f.order = append(f.order, "checkout "+branch+" "+startPoint)
	return f.checkoutErr
}
func (f *fakeDoneSeatGit) ResetBranch(name, ref string) error {
	f.order = append(f.order, "reset "+name+" "+ref)
	return f.resetErr
}

func (f *fakeDoneSeatGit) StripAttribution(baseRef string) error {
	f.stripCalls++
	f.stripBases = append(f.stripBases, baseRef)
	f.order = append(f.order, "strip")
	return f.stripErr
}

func (f *fakeDoneSeatGit) RecoverRefusedPush(branch, base string) (bool, string, error) {
	f.recoverCalls++
	f.recoverBranch, f.recoverBase = branch, base
	return f.recovered, f.diagnosis, f.recoverErr
}

func (f *fakeDoneSeatGit) FetchRefspecWithTimeout(_ string, refspec string, _ time.Duration) error {
	f.fetches++
	f.refspecs = append(f.refspecs, refspec)
	if f.fetches == 1 {
		return f.fetchErr
	}
	return f.baseFetchErr
}
func (f *fakeDoneSeatGit) CountCommitsBehind(string) (int, error) { return f.behind, nil }

func (f *fakeDoneSeatGit) CommittedLinesSince(base string) (int, error) {
	f.addedCalls++
	f.addedBases = append(f.addedBases, base)
	f.order = append(f.order, "added")
	return f.added, f.addedErr
}

func (f *fakeDoneSeatGit) AddedLinesSince(string) (int, error) {
	f.worktreeCalls++
	return f.worktree, nil
}

func (f *fakeDoneSeatGit) CheckUncommittedWork() (*git.UncommittedWorkStatus, error) {
	if f.workNil {
		return nil, f.workErr
	}
	if f.work == nil {
		return &git.UncommittedWorkStatus{}, f.workErr
	}
	return f.work, f.workErr
}

func (f *fakeDoneSeatGit) DiffNamesKept(string, string) ([]string, error) {
	return f.changed, f.changedErr
}
func (f *fakeDoneSeatGit) ShowFileBytesAtRev(_ string, path string) ([]byte, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	if data, ok := f.files[path]; ok {
		return data, nil
	}
	return nil, git.ErrNotAtRef
}
func (f *fakeDoneSeatGit) WorkDir() string                 { return f.workDir }
func (f *fakeDoneSeatGit) Output([]string) ([]byte, error) { return f.diff, f.diffErr }

func setGoWorktree(t *testing.T, g *fakeDoneSeatGit, files map[string][]byte) {
	g.workDir = t.TempDir()
	for p, data := range files {
		mustMkdirAll(t, filepath.Join(g.workDir, filepath.Dir(p)))
		if err := os.WriteFile(filepath.Join(g.workDir, p), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func goFileSeatGit(changed []string, files map[string][]byte) fakeDoneSeatGit {
	return fakeDoneSeatGit{branch: "polecat/furiosa/gt-seat2+abc", head: strings.Repeat("ab", 20), defaultBranch: "main", changed: changed, files: files}
}

// passingBranchCheck is the branch check of a submission that is not refused.
func passingBranchCheck(string) error { return nil }

type doneFileSeatCase struct {
	marker, status, breakTask string
	git                       fakeDoneSeatGit
	olderRaw                  []byte
	// checkErr is what the branch check returns; nil passes it.
	checkErr    error
	wantHandled bool
	wantPush    int
	wantErr     error
	wantText    string
	// wantStripSet asserts wantStrip strip calls; wantOrder and wantStripBases, when set, are its exact order and bases.
	wantStripSet   bool
	wantStrip      int
	wantOrder      []string
	wantStripBases []string
	// wantRecover is how many times the push refusal's recovery is called;
	// wantDiagnosis is a substring the returned error must hold.
	wantRecover   int
	wantDiagnosis string
	// wantDeferred is the one row whose refusal writes result.json: a failed
	// push leaves the deferred result, so its bytes are read rather than
	// compared with the earlier ones.
	wantDeferred bool
	// wantEscalation asserts an unhandled exit wrote a deferred result.json
	// holding an escalation and no submission; checked before the left-alone branch.
	wantEscalation bool
	// wantTicked, when set, is the ticked_boxes the written submission must hold.
	wantTicked []int
	// taskText replaces the seat's TASK.md; wantBranch overrides the submitted
	// branch; wantPushed and wantWarn assert the Push branches and a warning line.
	taskText   string
	wantBranch string
	wantPushed []string
	wantWarn   string
}

// TestNoBeadAccessFileModeSubmitPushesOnce: a file-mode COMPLETED exit pushes
// the branch once with git and writes result.json only on success.
func TestNoBeadAccessFileModeSubmitPushesOnce(t *testing.T) {
	t.Parallel()
	sub := outbox.Submission{Branch: "polecat/furiosa/gt-seat2+abc", Head: strings.Repeat("ab", 20), Target: "main", SubmittedAt: time.Unix(1, 0).UTC()}
	okGit := fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main"}
	pushErr, branchErr, headErr := errors.New("push refused"), errors.New("detached"), errors.New("no head")
	nonFastForward := errors.New("! [rejected] polecat/furiosa/gt-seat2+abc -> polecat/furiosa/gt-seat2+abc (non-fast-forward)")
	fetchFirst := errors.New("! [rejected] polecat/furiosa/gt-seat2+abc -> polecat/furiosa/gt-seat2+abc (fetch first)")
	const rebaseDiagnosis = "diverged by rebase, content identical (origin=aaaa local=bbbb)"
	recoverErr := errors.New("leased force-push failed")
	statusErr := errors.New("status unreadable")
	baseFetchErr := errors.New("base fetch refused")
	unjudged := fmt.Errorf("origin moved: %w", git.ErrComparisonUnjudgeable)
	refused := errors.New("branch adds a throwaway file")
	stripErr := errors.New("refusing to submit: the subject of commit abcd1234 is an AI attribution line")
	dirty := &git.UncommittedWorkStatus{HasUncommittedChanges: true, ModifiedFiles: []string{"internal/cmd/done.go"}}
	runtimeOnly := &git.UncommittedWorkStatus{HasUncommittedChanges: true, UntrackedFiles: []string{".claude/settings.local.json"}}
	reworkTask := "# TASK " + doneFileSeatBead + ": a task\n\n## Earlier rejections\n\n### Attempt 1\n"
	newBranch := "polecat/furiosa/gt-seat2+rs"
	tip := "1111111111111111111111111111111111111111"
	checkoutErr, resetErr, retryErr := errors.New("checkout failed"), errors.New("reset failed"), errors.New("new branch push failed")
	baseOrder := []string{"strip", "push"}
	reworkOrder := []string{"strip", "push", "checkout " + newBranch + " HEAD", "reset " + sub.Branch + " " + tip, "push"}
	for name, tc := range map[string]doneFileSeatCase{
		"a successful submit pushes once and writes the submission":                 {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, wantHandled: true, wantPush: 1},
		"a successful submit strips attribution once before its one push":           {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, wantHandled: true, wantPush: 1, wantStripSet: true, wantStrip: 1, wantOrder: []string{"strip", "push"}, wantStripBases: []string{"origin/main"}},
		"a seat whose boxes are all ticked pushes once and writes the submission":   {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "ticked", olderRaw: outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDone, Ticked: []int{0}}), wantHandled: true, wantPush: 1, wantTicked: []int{0}},
		"a hand-ticked TASK.md writes its ticks into the submission":                {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "hand", wantHandled: true, wantPush: 1, wantTicked: []int{0}},
		"an unticked box refuses before the push and writes no submission":          {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "unticked", wantText: "- [ ] the first box"},
		"a failed push writes the deferred result and returns the push error":       {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, pushErr: pushErr}, wantHandled: true, wantPush: 1, wantErr: pushErr, wantDeferred: true},
		"a non-fast-forward refusal that recovers writes the submission":            {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", pushErr: nonFastForward, recovered: true, diagnosis: rebaseDiagnosis}, wantHandled: true, wantPush: 1, wantRecover: 1},
		"a refused push with no earlier rejection creates no branch":                {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", pushErr: nonFastForward, diagnosis: rebaseDiagnosis}, wantHandled: true, wantPush: 1, wantErr: nonFastForward, wantDiagnosis: rebaseDiagnosis, wantRecover: 1, wantDeferred: true, wantOrder: baseOrder},
		"a fetch-first refusal calls the recovery too":                              {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", pushErr: fetchFirst, diagnosis: rebaseDiagnosis}, wantHandled: true, wantPush: 1, wantErr: fetchFirst, wantDiagnosis: rebaseDiagnosis, wantRecover: 1, wantDeferred: true},
		"another push error never calls the recovery":                               {marker: taskfile.ModeFiles, status: ExitCompleted, taskText: reworkTask, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, pushErr: pushErr, recovered: true}, wantHandled: true, wantPush: 1, wantErr: pushErr, wantRecover: 0, wantDeferred: true, wantOrder: baseOrder},
		"a refused rework push goes to a new branch at HEAD without force":          {marker: taskfile.ModeFiles, status: ExitCompleted, taskText: reworkTask, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", originTip: tip, pushErr: nonFastForward, diagnosis: rebaseDiagnosis}, wantHandled: true, wantPush: 2, wantRecover: 1, wantOrder: reworkOrder, wantPushed: []string{sub.Branch, newBranch}, wantBranch: newBranch, wantWarn: "push of " + sub.Branch + " was refused non-fast-forward; this rework is pushed to new branch " + newBranch},
		"a failed push of the new branch is deferred":                               {marker: taskfile.ModeFiles, status: ExitCompleted, taskText: reworkTask, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", originTip: tip, pushErr: nonFastForward, diagnosis: rebaseDiagnosis, retryPushErr: retryErr}, wantHandled: true, wantPush: 2, wantErr: retryErr, wantRecover: 1, wantOrder: reworkOrder, wantPushed: []string{sub.Branch, newBranch}, wantDeferred: true},
		"a rework on a branch that is no seat bead branch keeps the refusal":        {marker: taskfile.ModeFiles, status: ExitCompleted, taskText: reworkTask, git: fakeDoneSeatGit{branch: "polecat/furiosa", head: sub.Head, defaultBranch: "main", originTip: tip, pushErr: nonFastForward, diagnosis: rebaseDiagnosis}, wantHandled: true, wantPush: 1, wantErr: nonFastForward, wantDiagnosis: rebaseDiagnosis, wantRecover: 1, wantDeferred: true, wantOrder: baseOrder},
		"a rework with an unreadable origin tip keeps the refusal":                  {marker: taskfile.ModeFiles, status: ExitCompleted, taskText: reworkTask, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", originTip: tip, headErr: headErr, pushErr: nonFastForward, diagnosis: rebaseDiagnosis}, wantHandled: true, wantPush: 1, wantErr: nonFastForward, wantDiagnosis: rebaseDiagnosis, wantRecover: 1, wantDeferred: true, wantOrder: baseOrder},
		"a rework branch checkout failure is deferred":                              {marker: taskfile.ModeFiles, status: ExitCompleted, taskText: reworkTask, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", originTip: tip, pushErr: nonFastForward, diagnosis: rebaseDiagnosis, checkoutErr: checkoutErr}, wantHandled: true, wantPush: 1, wantErr: checkoutErr, wantDiagnosis: rebaseDiagnosis, wantRecover: 1, wantDeferred: true, wantOrder: reworkOrder[:3]},
		"a rework branch reset failure is deferred":                                 {marker: taskfile.ModeFiles, status: ExitCompleted, taskText: reworkTask, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", originTip: tip, pushErr: nonFastForward, diagnosis: rebaseDiagnosis, resetErr: resetErr}, wantHandled: true, wantPush: 1, wantErr: resetErr, wantDiagnosis: rebaseDiagnosis, wantRecover: 1, wantDeferred: true, wantOrder: reworkOrder[:4]},
		"a refusal whose recovery fails names the recovery error":                   {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", pushErr: nonFastForward, recoverErr: recoverErr}, wantHandled: true, wantPush: 1, wantErr: nonFastForward, wantDiagnosis: recoverErr.Error(), wantRecover: 1, wantDeferred: true},
		"a refusal with no diagnosis keeps the push error":                          {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", pushErr: nonFastForward}, wantHandled: true, wantPush: 1, wantErr: nonFastForward, wantRecover: 1, wantDeferred: true},
		"a refused branch check pushes nothing and writes no submission":            {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, checkErr: refused, wantHandled: true, wantPush: 0, wantErr: refused, wantStripSet: true, wantStrip: 0},
		"a strip refusal pushes nothing and writes no submission":                   {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", stripErr: stripErr}, wantHandled: true, wantPush: 0, wantStripSet: true, wantStrip: 1, wantErr: stripErr},
		"a failed base fetch pushes nothing and writes no submission":               {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", baseFetchErr: baseFetchErr}, wantHandled: true, wantPush: 0, wantErr: baseFetchErr},
		"an unreadable branch pushes nothing and writes no submission":              {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branchErr: branchErr}, wantHandled: true, wantPush: 0, wantErr: branchErr},
		"an unreadable head writes no submission":                                   {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: "f", headErr: headErr}, wantHandled: true, wantPush: 1, wantErr: headErr},
		"uncommitted work refuses before the push and writes no submission":         {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, work: dirty}, wantText: "internal/cmd/done.go"},
		"a status read that fails refuses before the push and writes no submission": {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, workErr: statusErr}, wantErr: statusErr},
		"a nil status refuses before the push and writes no submission":             {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, workNil: true}, wantText: "unknown"},
		"an unjudgeable status with no status refuses before the push":              {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, workNil: true, workErr: unjudged}, wantText: "checking git status"},
		"an unjudgeable comparison with uncommitted work refuses before the push":   {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, work: dirty, workErr: unjudged}, wantText: "internal/cmd/done.go"},
		"an unjudgeable comparison with a clean status pushes once":                 {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", workErr: unjudged}, wantHandled: true, wantPush: 1},
		"a runtime-only status pushes once":                                         {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", work: runtimeOnly}, wantHandled: true, wantPush: 1},
		// An undecodable result.json leaves the ticked boxes unknown, so the box check refuses before the push.
		"an invalid earlier result writes no submission":                          {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, olderRaw: []byte("{"), wantHandled: false, wantPush: 0, wantText: "result"},
		"a missing task file errors before the push":                              {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "missing", wantText: "task file"},
		"a task file naming no bead errors before the push":                       {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "nobead", wantText: "TASK.md"},
		"an unreadable marker errors before the push":                             {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "badmarker", wantText: "marker"},
		"an empty marker leaves the dolt path":                                    {status: ExitCompleted, git: okGit, wantHandled: false},
		"a deferred exit is handled by the file-mode seat":                        {marker: taskfile.ModeFiles, status: ExitDeferred, git: okGit, wantHandled: true, wantPush: 0, wantStripSet: true},
		"an escalated exit writes the escalation and stays on the escalated path": {marker: taskfile.ModeFiles, status: ExitEscalated, git: okGit, wantHandled: false, wantEscalation: true},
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
			case "unticked", "ticked", "hand":
				boxes := []taskfile.Box{{Text: "the first box", Ticked: tc.breakTask == "hand"}}
				writeDoneSeatFile(t, filepath.Join(taskDir, seatTaskFile), taskfile.Assemble(taskfile.Input{BeadID: doneFileSeatBead, Title: "a task", Boxes: boxes}))
			case "badmarker":
				marker := filepath.Join(taskDir, taskfile.ModeFile)
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(marker, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.taskText != "" {
				writeDoneSeatFile(t, filepath.Join(taskDir, seatTaskFile), tc.taskText)
			}
			if tc.olderRaw != nil {
				dir := filepath.Join(root, outbox.Dir)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				writeDoneSeatFile(t, filepath.Join(dir, outbox.ResultFile), string(tc.olderRaw))
			}
			g := tc.git // a copy: pushes is recorded under this subtest's parallel run
			check := func(string) error { return tc.checkErr }
			var warn strings.Builder
			handled, err := runDoneFileMode(worktree, tc.status, &g, check, &warn, "", nil, sub.SubmittedAt)
			// wantText names a refusal; otherwise wantErr must match (nil = no error).
			errOK := (tc.wantText != "" && err != nil && strings.Contains(err.Error(), tc.wantText)) || (tc.wantText == "" && errors.Is(err, tc.wantErr))
			recoverOK := g.recoverCalls == tc.wantRecover && (tc.wantRecover == 0 || (g.recoverBranch == tc.git.branch && g.recoverBase == "main"))
			diagOK := tc.wantDiagnosis == "" || (err != nil && strings.Contains(err.Error(), tc.wantDiagnosis))
			stripOK := (!tc.wantStripSet || g.stripCalls == tc.wantStrip) &&
				(tc.wantOrder == nil || slices.Equal(g.order, tc.wantOrder)) &&
				(tc.wantStripBases == nil || slices.Equal(g.stripBases, tc.wantStripBases))
			pushedOK := (tc.wantPushed == nil || slices.Equal(g.pushed, tc.wantPushed)) && !slices.Contains(g.forced, true)
			warnOK := tc.wantWarn == "" || strings.Contains(warn.String(), tc.wantWarn)
			if handled != tc.wantHandled || g.pushes != tc.wantPush || !stripOK || !errOK || !recoverOK || !diagOK || !pushedOK || !warnOK {
				t.Fatalf("runDoneFileMode = (handled %v, pushes %d, strips %d, order %q, bases %q, recovers %d, pushed %q, forced %v, warn %q, err %v), want (%v, %d, %d, %q, %q, %d, %q, no force, %q, %v) naming %q", handled, g.pushes, g.stripCalls, g.order, g.stripBases, g.recoverCalls, g.pushed, g.forced, warn.String(), err, tc.wantHandled, tc.wantPush, tc.wantStrip, tc.wantOrder, tc.wantStripBases, tc.wantRecover, tc.wantPushed, tc.wantWarn, tc.wantErr, tc.wantText)
			}
			resultPath := filepath.Join(root, outbox.Dir, outbox.ResultFile)
			raw, readErr := os.ReadFile(resultPath)
			if readErr != nil && !os.IsNotExist(readErr) {
				t.Fatalf("reading result.json: %v", readErr)
			}
			if tc.wantDeferred {
				if readErr != nil {
					t.Fatalf("reading the deferred result.json: %v", readErr)
				}
				got, verr := outbox.Validate(raw, nil, doneFileSeatBead)
				if verr != nil {
					t.Fatalf("the deferred result.json does not validate: %v", verr)
				}
				if got.Status != outbox.StatusDeferred || got.Submission != nil || got.Escalation == nil || !strings.Contains(got.Escalation.Text, tc.git.pushErr.Error()) || (tc.wantErr != nil && !strings.Contains(got.Escalation.Text, tc.wantErr.Error())) {
					t.Errorf("the deferred result = %+v, want deferred with no submission and an escalation naming %q and %v", got, tc.git.pushErr.Error(), tc.wantErr)
				}
				return
			}
			if tc.wantEscalation {
				got, verr := outbox.Validate(raw, nil, doneFileSeatBead)
				if verr != nil {
					t.Fatalf("the escalated exit's result.json does not validate: %v", verr)
				}
				if got.Status != outbox.StatusDeferred || got.Submission != nil || got.Escalation == nil {
					t.Errorf("the escalated exit's result = %+v, want deferred with an escalation and no submission", got)
				}
				return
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
			if tc.status == ExitDeferred {
				if got.Status != outbox.StatusDeferred || got.Submission != nil {
					t.Errorf("result = status %q, submission %+v, want deferred with no submission", got.Status, got.Submission)
				}
				return
			}
			wantBranch := sub.Branch
			if tc.wantBranch != "" {
				wantBranch = tc.wantBranch
			}
			if s := got.Submission; got.Status != outbox.StatusDone || s == nil || s.Branch != wantBranch || s.Head != sub.Head || s.Target != sub.Target || !s.SubmittedAt.Equal(sub.SubmittedAt) {
				t.Errorf("result = status %q, submission %+v, want done on %s with %+v", got.Status, s, wantBranch, sub)
			}
			if tc.wantTicked != nil && !slices.Equal(got.Ticked, tc.wantTicked) {
				t.Errorf("result.json ticked boxes = %v, want %v", got.Ticked, tc.wantTicked)
			}
		})
	}
}

// TestNoBeadAccessFileModePrintsTheSubmittedNote: a submitted run prints its
// note once with the short head; a failed push or outbox write prints none.
func TestNoBeadAccessFileModePrintsTheSubmittedNote(t *testing.T) {
	t.Parallel()
	const branch = "polecat/furiosa/gt-seat2+abc"
	full := strings.Repeat("ab", 20)
	pushErr := errors.New("push refused")
	for name, tc := range map[string]struct {
		git         fakeDoneSeatGit
		lockDir     bool
		wantHead    string
		wantErr     error
		wantErrText string
	}{
		"a successful submission prints the note once with the 8-character head": {git: fakeDoneSeatGit{branch: branch, head: full, defaultBranch: "main"}, wantHead: full[:8]},
		"a failed push prints no note":                                           {git: fakeDoneSeatGit{branch: branch, head: full, pushErr: pushErr}, wantErr: pushErr},
		"a failed outbox write prints no note":                                   {git: fakeDoneSeatGit{branch: branch, head: full, defaultBranch: "main"}, lockDir: true, wantErrText: "the outbox lock cannot be taken"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			if tc.lockDir {
				if err := os.MkdirAll(filepath.Join(root, outbox.Dir, "..", outboxLockFile), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			g := tc.git // a copy: pushes is recorded under this subtest's parallel run
			var warn strings.Builder
			_, err := runDoneFileMode(worktree, ExitCompleted, &g, passingBranchCheck, &warn, "", nil, time.Unix(1, 0))
			if g.pushes != 1 {
				t.Fatalf("pushes = %d, want one", g.pushes)
			}
			if tc.wantHead == "" {
				if err == nil || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) || !strings.Contains(err.Error(), tc.wantErrText) {
					t.Fatalf("runDoneFileMode error = %v, want %v naming %q", err, tc.wantErr, tc.wantErrText)
				}
				if warn.Len() != 0 {
					t.Errorf("warnings = %q, want none on a failed submission", warn.String())
				}
				return
			}
			if err != nil {
				t.Fatalf("runDoneFileMode error = %v, want none", err)
			}
			if n := strings.Count(warn.String(), "\n"); n != 1 || !strings.Contains(warn.String(), branch+" at "+tc.wantHead+" ") || strings.Contains(warn.String(), full) {
				t.Errorf("warnings = %q, want the note once naming %q at head %q", warn.String(), branch, tc.wantHead)
			}
		})
	}
}

// TestFileModeSubmittedNoteNamesAShortHeadWhole: the note shortens a head to
// eight characters and names a shorter one whole. A submission never carries a
// short head (the outbox refuses one), so the function is driven directly.
func TestFileModeSubmittedNoteNamesAShortHeadWhole(t *testing.T) {
	t.Parallel()
	for head, want := range map[string]string{"abc": " at abc to the outbox", strings.Repeat("ab", 20): " at abababab to the outbox"} {
		if got := fileModeSubmittedNote("polecat/furiosa/gt-seat2+abc", head); !strings.Contains(got, want) {
			t.Errorf("fileModeSubmittedNote(%q) = %q, want it to contain %q", head, got, want)
		}
	}
}

// TestNoBeadAccessFileModeRecordsFindings: a file-mode COMPLETED submit writes
// each --finding into result.json marked and cleaned. A finding empty once
// cleaned warns once and is not sent, and the submission is still written.
func TestNoBeadAccessFileModeRecordsFindings(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		findings     []string
		wantFindings []string
		wantWarns    int
	}{
		"two findings are marked and cleaned": {
			findings:     []string{"rig: gastown\n\nthe first\x07 finding", "the second finding"},
			wantFindings: []string{"FINDING:\nrig: gastown\n\nthe first finding", "FINDING:\nthe second finding"},
		},
		"an empty finding warns once and is not sent": {
			findings:     []string{"\x07", "the kept finding"},
			wantFindings: []string{"FINDING:\nthe kept finding"},
			wantWarns:    1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			sub := outbox.Submission{Branch: "polecat/furiosa/gt-seat2+abc", Head: strings.Repeat("ab", 20), Target: "main", SubmittedAt: time.Unix(1, 0).UTC()}
			g := &fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main"}
			var warn strings.Builder
			handled, err := runDoneFileMode(worktree, ExitCompleted, g, passingBranchCheck, &warn, "main", tc.findings, sub.SubmittedAt)
			if !handled || err != nil || g.pushes != 1 {
				t.Fatalf("runDoneFileMode = (handled %v, pushes %d, err %v), want the submission pushed once", handled, g.pushes, err)
			}
			if n := strings.Count(warn.String(), "not recorded"); n != tc.wantWarns {
				t.Errorf("warnings = %d, want %d, in %q", n, tc.wantWarns, warn.String())
			}
			raw, err := os.ReadFile(filepath.Join(root, outbox.Dir, outbox.ResultFile))
			if err != nil {
				t.Fatalf("reading result.json: %v", err)
			}
			got, verr := outbox.Validate(raw, nil, doneFileSeatBead)
			if verr != nil {
				t.Fatalf("result.json does not validate: %v", verr)
			}
			if !slices.Equal(got.Findings, tc.wantFindings) {
				t.Errorf("findings = %q, want %q", got.Findings, tc.wantFindings)
			}
			if s := got.Submission; got.Status != outbox.StatusDone || s == nil || s.Branch != sub.Branch {
				t.Errorf("result = status %q, submission %+v, want the submission written", got.Status, s)
			}
		})
	}
}

// TestNoBeadAccessFileModeRefusesBeforeTheStaleBaseFetch: the box check runs
// before the stale-base refresh, so a refused seat makes no fetch and prints no
// stale-base warning, while a ticked seat makes the refresh and the base fetch
// before its one push. The base is far behind and the refresh fails, so a
// refresh that ran would warn.
func TestNoBeadAccessFileModeRefusesBeforeTheStaleBaseFetch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ticked    []int
		wantFetch int
		wantPush  int
		wantText  string
	}{
		"an unticked box refuses before the stale-base fetch":                             {wantText: "- [ ] the first box"},
		"a ticked seat refreshes the base then fetches the target once, then pushes once": {ticked: []int{0}, wantFetch: 2, wantPush: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			boxes := []taskfile.Box{{Text: "the first box"}}
			writeDoneSeatFile(t, filepath.Join(root, taskfile.SeatTaskDir, seatTaskFile), taskfile.Assemble(taskfile.Input{BeadID: doneFileSeatBead, Title: "a task", Boxes: boxes}))
			if tc.ticked != nil {
				dir := filepath.Join(root, outbox.Dir)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				writeDoneSeatFile(t, filepath.Join(dir, outbox.ResultFile), string(outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDone, Ticked: tc.ticked})))
			}
			g := &fakeDoneSeatGit{branch: "polecat/furiosa/gt-seat2+abc", head: strings.Repeat("ab", 20), defaultBranch: "main", behind: staleBaseThreshold + 1, fetchErr: errors.New("offline")}
			var warn strings.Builder
			_, err := runDoneFileMode(worktree, ExitCompleted, g, passingBranchCheck, &warn, "", nil, time.Unix(1, 0))
			if tc.wantText != "" && (err == nil || !strings.Contains(err.Error(), tc.wantText)) {
				t.Fatalf("runDoneFileMode err = %v, want a refusal naming %q", err, tc.wantText)
			}
			if tc.wantText == "" && err != nil {
				t.Fatalf("runDoneFileMode err = %v, want the submission", err)
			}
			if g.fetches != tc.wantFetch || g.pushes != tc.wantPush {
				t.Fatalf("stale-base fetches = %d, pushes = %d, want %d and %d", g.fetches, g.pushes, tc.wantFetch, tc.wantPush)
			}
			if tc.wantText != "" && warn.Len() != 0 {
				t.Fatalf("refused seat printed %q, want no stale-base warning", warn.String())
			}
		})
	}
}

// TestNoBeadAccessFileModeFetchesTheBaseBeforeThePush: after the stale-base
// refresh of main, the base fetch names the target the submission gives, or the
// remote's default branch without one, and it runs before the push. The branch
// check then receives origin/<that base> after both fetches and before the push.
func TestNoBeadAccessFileModeFetchesTheBaseBeforeThePush(t *testing.T) {
	t.Parallel()
	const mainRefspec = "+refs/heads/main:refs/remotes/origin/main"
	for name, tc := range map[string]struct {
		target, defaultBranch, wantBase string
	}{
		"a given target is the base fetched":             {target: "release", defaultBranch: "main", wantBase: "release"},
		"without a target the default branch is fetched": {defaultBranch: "develop", wantBase: "develop"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			sub := outbox.Submission{Branch: "polecat/furiosa/gt-seat2+abc", Head: strings.Repeat("ab", 20), Target: tc.wantBase, SubmittedAt: time.Unix(1, 0).UTC()}
			g := &fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: tc.defaultBranch}
			var checked string
			var fetchesAtCheck, pushesAtCheck int
			check := func(baseRef string) error {
				checked, fetchesAtCheck, pushesAtCheck = baseRef, g.fetches, g.pushes
				return nil
			}
			if _, err := runDoneFileMode(worktree, ExitCompleted, g, check, io.Discard, tc.target, nil, sub.SubmittedAt); err != nil {
				t.Fatalf("runDoneFileMode = %v, want the submission", err)
			}
			wantFetches := []string{mainRefspec, "+refs/heads/" + tc.wantBase + ":refs/remotes/origin/" + tc.wantBase}
			if !slices.Equal(g.refspecs, wantFetches) || g.pushes != 1 {
				t.Fatalf("fetch refspecs = %q, pushes = %d, want %q and one push", g.refspecs, g.pushes, wantFetches)
			}
			if checked != "origin/"+tc.wantBase || fetchesAtCheck != len(wantFetches) || pushesAtCheck != 0 {
				t.Fatalf("branch check ref = %q after %d fetch(es) and %d push(es), want origin/%s after %d fetches and no push", checked, fetchesAtCheck, pushesAtCheck, tc.wantBase, len(wantFetches))
			}
			raw, err := os.ReadFile(filepath.Join(root, outbox.Dir, outbox.ResultFile))
			if err != nil {
				t.Fatalf("reading result.json: %v", err)
			}
			got, verr := outbox.Validate(raw, nil, doneFileSeatBead)
			if verr != nil {
				t.Fatalf("result.json does not validate: %v", verr)
			}
			if s := got.Submission; s == nil || s.Target != tc.wantBase {
				t.Errorf("submission target = %+v, want %q", s, tc.wantBase)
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
	if err := runDoneFileModeOrPush(worktree, ExitCompleted, func() error { pushes++; return nil }, &fakeDoneSeatGit{}, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0)); err == nil || !strings.Contains(err.Error(), "TASK.md") || pushes != 0 {
		t.Fatalf("runDoneFileModeOrPush = (pushes %d, err %v), want the refusal naming TASK.md before any push", pushes, err)
	}
}

// noBeadStore is the bead store a file-mode gt done must never reach. The
// embedded interface is nil, so a call on any method panics and fails the test;
// Show, which the dolt-mode control calls, fails it by name.
type noBeadStore struct {
	beads.Client
	t     *testing.T
	calls int
}

func (s *noBeadStore) Show(string) (*beads.Issue, error) {
	s.calls++
	s.t.Errorf("file-mode gt done called Show; it must make no bead call")
	return nil, errors.New("no bead access")
}

// TestNoBeadAccessDoneMakesNoBeadCall: a successful file-mode gt done pushes
// the seat's branch and writes result.json without the dolt submission, whose
// store fake here fails the test on any bead call.
func TestNoBeadAccessDoneMakesNoBeadCall(t *testing.T) {
	t.Parallel()
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	sub := outbox.Submission{Branch: "polecat/furiosa/gt-seat2+abc", Head: strings.Repeat("ab", 20), Target: "main", SubmittedAt: time.Unix(1, 0).UTC()}
	// A refresh that fails on a base far behind writes both warning lines.
	g := &fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", behind: staleBaseThreshold + 1, fetchErr: errors.New("offline")}
	store := &noBeadStore{t: t}
	var warn strings.Builder
	submit := func(done.Options) error {
		_, _ = store.Show(doneFileSeatBead)
		return nil
	}
	if err := runDoneWork(worktree, done.Options{Status: ExitCompleted}, g, passingBranchCheck, submit, &warn, sub.SubmittedAt); err != nil {
		t.Fatalf("runDoneWork = %v, want the file-mode submission", err)
	}
	if store.calls != 0 {
		t.Fatalf("the dolt submission made %d bead call(s); a file-mode gt done must make no bead call", store.calls)
	}
	if w := warn.String(); g.pushes != 1 || !strings.Contains(w, "could not refresh origin/main") || !strings.Contains(w, "Warning: your branch base is") {
		t.Errorf("push calls = %d, warning %q, want one push and both stale-base lines", g.pushes, w)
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
// dolt path uses.
func TestNoBeadAccessDoneRunsTheSubmissionForADoltSeat(t *testing.T) {
	t.Parallel()
	_, worktree := newDoneFileSeat(t, "")
	submits := 0
	submit := func(done.Options) error {
		submits++
		return nil
	}
	if err := runDoneWork(worktree, done.Options{Status: ExitCompleted}, &fakeDoneSeatGit{}, passingBranchCheck, submit, io.Discard, time.Unix(1, 0)); err != nil {
		t.Fatalf("runDoneWork = %v, want the dolt submission", err)
	}
	if submits != 1 {
		t.Fatalf("dolt gt done ran the submission %d time(s), want once; the injected door must be the one the dolt path uses", submits)
	}
}

// TestRunDoneWork drives the command's branch check: an unknown or unreadable
// seat root refuses before the check runs, and a file-mode submission hands the
// check the seat's task directory, whose refusal reaches the caller before the
// push and writes nothing to the outbox.
func TestRunDoneWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		markerDir bool
		wantText  string
	}{
		// The walk reaches the filesystem root: this row assumes no seat marker above the temp dir.
		{"a seat root that cannot be found refuses", false, "the seat root cannot be found"},
		{"a seat marker that cannot be read refuses", true, "cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if tc.markerDir {
				if err := os.MkdirAll(filepath.Join(root, taskfile.SeatTaskDir, taskfile.ModeFile), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			called := false
			err := fileModeBranchCheck(root, func(string, string) error { called = true; return nil })("origin/main")
			if called || err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("check = %v (check called %v), want a refusal containing %q", err, called, tc.wantText)
			}
		})
	}
	t.Run("a check refusal writes nothing", func(t *testing.T) {
		t.Parallel()
		root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
		refusal := errors.New("branch check refusal")
		var taskDir string
		check := fileModeBranchCheck(worktree, func(_, dir string) error { taskDir = dir; return refusal })
		g := &fakeDoneSeatGit{branch: "polecat/furiosa/gt-seat2+abc", head: strings.Repeat("ab", 20), defaultBranch: "main"}
		err := runDoneWork(worktree, done.Options{Status: ExitCompleted}, g, check, func(done.Options) error { t.Errorf("the dolt submission ran"); return nil }, io.Discard, time.Unix(1, 0))
		wantDir := filepath.Join(root, taskfile.SeatTaskDir)
		if !errors.Is(err, refusal) || g.pushes != 0 || taskDir != wantDir {
			t.Fatalf("runDoneWork = %v, pushes %d, task dir %q; want %v, no push, dir %q", err, g.pushes, taskDir, refusal, wantDir)
		}
		if _, statErr := os.Stat(filepath.Join(root, outbox.Dir, outbox.ResultFile)); !os.IsNotExist(statErr) {
			t.Errorf("outbox result.json stat = %v, want nothing written", statErr)
		}
	})
}

// fileModeLimitTask is a seat's TASK.md stating the added-line limit the way the
// daemon writes it.
func fileModeLimitTask(declared, floor int) string {
	return taskfile.Assemble(taskfile.Input{BeadID: doneFileSeatBead, Title: "a task", DeclaredLines: declared, FloorLines: floor})
}

// fileModeLimitRun seeds a seat whose TASK.md is task and runs one submission
// against g, returning the root, handled and runDoneFileMode's error.
func fileModeLimitRun(t *testing.T, task string, g *fakeDoneSeatGit, warn io.Writer) (string, bool, error) {
	t.Helper()
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	writeDoneSeatFile(t, filepath.Join(root, taskfile.SeatTaskDir, seatTaskFile), task)
	handled, err := runDoneFileMode(worktree, ExitCompleted, g, passingBranchCheck, warn, "", nil, time.Unix(1, 0).UTC())
	return root, handled, err
}

// fileModeLimitGit is a fake seat git with an added-line count result on main.
func fileModeLimitGit(added int, addedErr error) *fakeDoneSeatGit {
	return &fakeDoneSeatGit{branch: "polecat/furiosa/gt-seat2+abc", head: strings.Repeat("ab", 20), defaultBranch: "main", added: added, addedErr: addedErr}
}

func assertNoResult(t *testing.T, root string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, outbox.Dir, outbox.ResultFile)); !os.IsNotExist(err) {
		t.Errorf("outbox result.json stat = %v, want nothing written", err)
	}
}

// TestFileModeLineLimitReport: a file-mode submission counts origin/main against
// the limit its TASK.md states after its push. A count within the limit, or a
// TASK.md with no limit line, writes the submission with no verdict.
func TestFileModeLineLimitReport(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		task      string
		added     int
		wantCount bool
	}{
		"a count within the limit prints no verdict and writes the submission": {task: fileModeLimitTask(60, 0), added: 60, wantCount: true},
		"no limit line runs no count, and a quoted one is not read":            {task: "# TASK " + doneFileSeatBead + ": a task\n\n## Description\n\nAdded-line limit: declared 60, floor 0. gt done refuses past twice the larger.\n", added: 121},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := fileModeLimitGit(tc.added, nil)
			var warn strings.Builder
			root, handled, err := fileModeLimitRun(t, tc.task, g, &warn)
			if !handled || err != nil {
				t.Fatalf("runDoneFileMode = (handled %v, %v), want the submission to stand", handled, err)
			}
			if g.pushes != 1 || tc.wantCount != (g.addedCalls == 1) || (tc.wantCount && (!slices.Equal(g.addedBases, []string{"origin/main"}) || !slices.Equal(g.order, []string{"strip", "push", "added"}))) {
				t.Errorf("pushes = %d, AddedLinesSince calls = %d over %q, order %q; want one push, counted %v after it", g.pushes, g.addedCalls, g.addedBases, g.order, tc.wantCount)
			}
			if strings.Contains(warn.String(), "Change exceeds the") {
				t.Errorf("warn = %q, want no verdict", warn.String())
			}
			raw, err := os.ReadFile(filepath.Join(root, outbox.Dir, outbox.ResultFile))
			if err != nil {
				t.Fatalf("reading result.json: %v", err)
			}
			got, err := outbox.Validate(raw, nil, doneFileSeatBead)
			if err != nil || got.Status != outbox.StatusDone || got.Submission == nil || got.Submission.Branch != "polecat/furiosa/gt-seat2+abc" {
				t.Errorf("result = %+v, err %v; want done on the pushed branch", got, err)
			}
		})
	}
}

// TestFileModeNeedsSplitResult: a first-pass count past the limit the gate
// applies — twice the larger of declared and floor or the town's maximum of
// 200 added lines, whichever is smaller — leaves the branch pushed and the
// deferred needs-split result, with no submission and a note that the bead
// goes back for a split; a failed write returns its error after the push.
func TestFileModeNeedsSplitResult(t *testing.T) {
	t.Parallel()
	const branch = "polecat/furiosa/gt-seat2+abc"
	head := strings.Repeat("ab", 20)
	g := fileModeLimitGit(250, nil)
	var warn strings.Builder
	root, handled, err := fileModeLimitRun(t, fileModeLimitTask(60, 100), g, &warn)
	if !handled || err != nil {
		t.Fatalf("runDoneFileMode = (handled %v, %v), want the needs-split result with no error", handled, err)
	}
	if g.pushes != 1 || g.addedCalls != 1 || !slices.Equal(g.order, []string{"strip", "push", "added"}) || !slices.Equal(g.addedBases, []string{"origin/main"}) {
		t.Errorf("pushes = %d, AddedLinesSince calls = %d, order %q, bases %q; want one push then the count on origin/main", g.pushes, g.addedCalls, g.order, g.addedBases)
	}
	if !strings.Contains(warn.String(), "goes back for a split") {
		t.Errorf("warn = %q, want it to say the bead goes back for a split", warn.String())
	}
	raw, err := os.ReadFile(filepath.Join(root, outbox.Dir, outbox.ResultFile))
	if err != nil {
		t.Fatalf("reading result.json: %v", err)
	}
	got, err := outbox.Validate(raw, nil, doneFileSeatBead)
	if err != nil || got.Status != outbox.StatusDeferred || got.Submission != nil || got.Escalation != nil {
		t.Fatalf("result = %+v, err %v; want deferred with no submission or escalation", got, err)
	}
	for _, want := range []string{"the 100-added-line constraint: 250 added lines against 60 declared", "branch " + branch + " at " + head[:8]} {
		if !strings.Contains(got.NeedsSplit, want) {
			t.Errorf("needs_split = %q, want it to hold %q", got.NeedsSplit, want)
		}
	}
	froot, fwork := newDoneFileSeat(t, taskfile.ModeFiles)
	writeDoneSeatFile(t, filepath.Join(froot, taskfile.SeatTaskDir, seatTaskFile), fileModeLimitTask(60, 100))
	if err := os.Mkdir(filepath.Join(froot, ".gt", outboxLockFile), 0o755); err != nil {
		t.Fatal(err)
	}
	fg := fileModeLimitGit(250, nil)
	fhandled, ferr := runDoneFileMode(fwork, ExitCompleted, fg, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0).UTC())
	if !fhandled || ferr == nil || !strings.Contains(ferr.Error(), "not deferring on "+doneFileSeatBead) || !strings.Contains(ferr.Error(), "the outbox lock cannot be taken") || fg.pushes != 1 {
		t.Errorf("runDoneFileMode = (handled %v, %v, pushes %d), want the failed needs-split write returned after one push", fhandled, ferr, fg.pushes)
	}
	assertNoResult(t, froot)
}

// TestFileModeReworkPastTwiceIsNotRefused: a rework TASK.md is refused only
// past 400 added lines, so 300 against a declared 110 submits and defers nothing.
func TestFileModeReworkPastTwiceIsNotRefused(t *testing.T) {
	t.Parallel()
	task := taskfile.Assemble(taskfile.Input{BeadID: doneFileSeatBead, Title: "a task", DeclaredLines: 110,
		Rework: &taskfile.Rework{Attempts: []taskfile.Rejection{{Attempt: 1, Kind: "review"}}}})
	g := fileModeLimitGit(300, nil)
	var warn strings.Builder
	root, handled, err := fileModeLimitRun(t, task, g, &warn)
	if !handled || err != nil || g.pushes != 1 || g.addedCalls != 1 {
		t.Fatalf("runDoneFileMode = (handled %v, %v, pushes %d, added %d), want the submission with one count", handled, err, g.pushes, g.addedCalls)
	}
	if strings.Contains(warn.String(), "goes back for a split") {
		t.Errorf("warn = %q, want no deferral for a split", warn.String())
	}
	raw, rerr := os.ReadFile(filepath.Join(root, outbox.Dir, outbox.ResultFile))
	got, verr := outbox.Validate(raw, nil, doneFileSeatBead)
	if rerr != nil || verr != nil || got.Status != outbox.StatusDone || got.Submission == nil {
		t.Errorf("result = %+v (read %v, validate %v), want done with a submission", got, rerr, verr)
	}
}

// TestFileModeLineLimitCountError: a count error after the push is returned and
// writes no result.json. The push still happens first.
func TestFileModeLineLimitCountError(t *testing.T) {
	t.Parallel()
	countErr := errors.New("diff against origin/main unreadable")
	g := fileModeLimitGit(0, countErr)
	root, handled, err := fileModeLimitRun(t, fileModeLimitTask(60, 0), g, io.Discard)
	if !handled || !errors.Is(err, countErr) {
		t.Errorf("runDoneFileMode = (handled %v, %v), want handled with %v", handled, err, countErr)
	}
	if g.pushes != 1 || g.addedCalls != 1 || !slices.Equal(g.order, []string{"strip", "push", "added"}) {
		t.Errorf("pushes = %d, AddedLinesSince calls = %d, order %q; want one push then the count", g.pushes, g.addedCalls, g.order)
	}
	assertNoResult(t, root)
}

// TestCommittedLinesFileModeCheck: the file-mode check counts the commits it
// pushed, not the worktree: 10 committed lines pass beside 400 in the worktree,
// and 250 are refused beside none (the limit is twice 100).
func TestCommittedLinesFileModeCheck(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		committed, worktree int
		wantSplit           bool
	}{
		"committed lines within the limit pass beside a full worktree":  {committed: 10, worktree: 400},
		"committed lines past the limit are refused beside a clean one": {committed: 250, wantSplit: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := fileModeLimitGit(tc.committed, nil)
			g.worktree = tc.worktree
			root, handled, err := fileModeLimitRun(t, fileModeLimitTask(60, 100), g, io.Discard)
			if !handled || err != nil {
				t.Fatalf("runDoneFileMode = (handled %v, %v), want the submission to stand", handled, err)
			}
			if g.worktreeCalls != 0 || !slices.Equal(g.addedBases, []string{"origin/main"}) {
				t.Errorf("worktree calls = %d, committed bases %q; want none and origin/main", g.worktreeCalls, g.addedBases)
			}
			raw, err := os.ReadFile(filepath.Join(root, outbox.Dir, outbox.ResultFile))
			if err != nil {
				t.Fatal(err)
			}
			got, err := outbox.Validate(raw, nil, doneFileSeatBead)
			if err != nil || (got.Status == outbox.StatusDeferred) != tc.wantSplit {
				t.Errorf("result = %+v, err %v; want deferred %v", got, err, tc.wantSplit)
			}
		})
	}
}

// TestFileModeLineLimitMalformed: a limit TASK.md states but the check cannot
// read, or a negative floor, is refused before the push: nothing is pushed and no
// result.json is written.
func TestFileModeLineLimitMalformed(t *testing.T) {
	t.Parallel()
	for name, task := range map[string]string{
		"a limit line LineLimit cannot read": "# TASK " + doneFileSeatBead + ": a task\n\nAdded-line limit: declared sixty, floor 0. gt done refuses past twice the larger.\n",
		"a negative band floor":              fileModeLimitTask(60, -1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := fileModeLimitGit(0, nil)
			root, handled, err := fileModeLimitRun(t, task, g, io.Discard)
			if handled || err == nil || !strings.Contains(err.Error(), "invalid added-line limit") {
				t.Errorf("runDoneFileMode = (handled %v, %v), want a pre-push invalid-limit refusal", handled, err)
			}
			if g.pushes != 0 || g.addedCalls != 0 {
				t.Errorf("pushes = %d, AddedLinesSince calls = %d, want neither", g.pushes, g.addedCalls)
			}
			assertNoResult(t, root)
		})
	}
}

// TestFileModeNewComments: a file-mode COMPLETED exit stops once on an unshown
// new-comments section, printing it with no push; the same section submits next
// run and a changed one stops again. A deferred exit never stops, and a digest
// that cannot be read or written refuses.
func TestFileModeNewComments(t *testing.T) {
	t.Parallel()
	mkTask := func(text string) string {
		return taskfile.Assemble(taskfile.Input{BeadID: doneFileSeatBead, Title: "a task", NewComments: []taskfile.Comment{{Author: "overseer", Text: text}}})
	}
	first, second := mkTask("fix the retry counter"), mkTask("also cover the refusal")
	firstSection, _ := taskfile.NewComments(first)
	secondSection, _ := taskfile.NewComments(second)
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	taskPath := filepath.Join(root, taskfile.SeatTaskDir, seatTaskFile)
	writeDoneSeatFile(t, taskPath, first)
	const branch, head = "polecat/furiosa/gt-seat2+abc", "abababababababababababababababababababab"
	g := &fakeDoneSeatGit{branch: branch, head: head, defaultBranch: "main"}
	run := func(status string) (bool, error) {
		return runDoneFileMode(worktree, status, g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0))
	}
	if handled, err := run(ExitCompleted); handled || err == nil || !strings.Contains(err.Error(), firstSection) || !strings.Contains(err.Error(), "run gt done again") || g.pushes != 0 {
		t.Fatalf("first run = (handled %v, err %v, pushes %d), want a stop printing the section and instruction with no push", handled, err, g.pushes)
	}
	assertNoResult(t, root)
	if handled, err := run(ExitCompleted); !handled || err != nil || g.pushes != 1 {
		t.Fatalf("second run = (handled %v, err %v, pushes %d), want the submission", handled, err, g.pushes)
	}
	resultPath := filepath.Join(root, outbox.Dir, outbox.ResultFile)
	raw, readErr := os.ReadFile(resultPath)
	if got, verr := outbox.Validate(raw, nil, doneFileSeatBead); readErr != nil || verr != nil || got.Status != outbox.StatusDone || got.Submission == nil {
		t.Fatalf("result = %+v (read %v, validate %v), want done with a submission", got, readErr, verr)
	}
	writeDoneSeatFile(t, taskPath, second)
	if handled, err := run(ExitCompleted); handled || err == nil || !strings.Contains(err.Error(), secondSection) || g.pushes != 1 {
		t.Fatalf("changed-section run = (handled %v, err %v, pushes %d), want a stop printing the new section with no push", handled, err, g.pushes)
	}
	if after, err := os.ReadFile(resultPath); err != nil || !bytes.Equal(after, raw) {
		t.Errorf("result.json = %q (err %v), want the earlier %q kept", after, err, raw)
	}
	droot, dwork := newDoneFileSeat(t, taskfile.ModeFiles)
	writeDoneSeatFile(t, filepath.Join(droot, taskfile.SeatTaskDir, seatTaskFile), first)
	if handled, err := runDoneFileMode(dwork, ExitDeferred, g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0)); !handled || err != nil || g.pushes != 1 {
		t.Fatalf("deferred = (handled %v, err %v, pushes %d), want handled with no stop or push", handled, err, g.pushes)
	}
	for name, setup := range map[string]func(root, digest string) error{
		"unreadable": func(_, digest string) error { return os.MkdirAll(digest, 0o755) },
		"unwritable": func(root, digest string) error { return os.Symlink(filepath.Join(root, "missing", "digest"), digest) },
	} {
		r, w := newDoneFileSeat(t, taskfile.ModeFiles)
		writeDoneSeatFile(t, filepath.Join(r, taskfile.SeatTaskDir, seatTaskFile), first)
		if err := setup(r, filepath.Join(r, filepath.Dir(outbox.Dir), commentsShownDigestFile)); err != nil {
			t.Fatalf("%s setup: %v", name, err)
		}
		if handled, err := runDoneFileMode(w, ExitCompleted, g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0)); handled || err == nil || !strings.Contains(err.Error(), "shown-comments digest") || g.pushes != 1 {
			t.Fatalf("%s = (handled %v, err %v, pushes %d), want a digest refusal with no new push", name, handled, err, g.pushes)
		}
	}
}

// TestFileModeNewCommentsNamesLimit: a new-comments stop names the limit TASK.md
// states, or says no limit applies for no limit line or a declared 0; an
// unreadable limit line adds nothing, not even a blank line. Each row asserts the
// whole stop message.
func TestFileModeNewCommentsNamesLimit(t *testing.T) {
	t.Parallel()
	comments := []taskfile.Comment{{Author: "overseer", Text: "fix the retry counter"}}
	noLimit := taskfile.Assemble(taskfile.Input{BeadID: doneFileSeatBead, Title: "a task", NewComments: comments})
	// The limit line is TASK.md's third line, directly after the heading and its blank line.
	withLimitLine := func(line string) string {
		return strings.Replace(noLimit, "\n\n## ", "\n\n"+line+"\n\n## ", 1)
	}
	const act = "\n\nAct on them, then run gt done again"
	for name, tc := range map[string]struct{ task, limit string }{
		"a stated limit": {
			task:  taskfile.Assemble(taskfile.Input{BeadID: doneFileSeatBead, Title: "a task", DeclaredLines: 45, FloorLines: 30, NewComments: comments}),
			limit: "\n\nAdded-line limit in force: declared 45, floor 30; gt done refuses past 90 added lines.",
		},
		"a limit over 100 names the maximum": {
			task:  taskfile.Assemble(taskfile.Input{BeadID: doneFileSeatBead, Title: "a task", DeclaredLines: 150, NewComments: comments}),
			limit: "\n\nAdded-line limit in force: declared 150, floor 0; gt done refuses past 200 added lines.",
		},
		"a rework limit names 400": {
			task:  taskfile.Assemble(taskfile.Input{BeadID: doneFileSeatBead, Title: "a task", DeclaredLines: 110, NewComments: comments, Rework: &taskfile.Rework{Attempts: []taskfile.Rejection{{Attempt: 1}}}}),
			limit: "\n\nAdded-line limit in force: declared 110, floor 0; gt done refuses past 400 added lines.",
		},
		"no limit":            {task: noLimit, limit: "\n\nno added-line limit applies"},
		"a declared 0":        {task: withLimitLine("Added-line limit: declared 0, floor 0. gt done refuses past twice the larger."), limit: "\n\nno added-line limit applies"},
		"an unreadable limit": {task: withLimitLine("Added-line limit: declared sixty, floor 0. gt done refuses past twice the larger."), limit: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			writeDoneSeatFile(t, filepath.Join(root, taskfile.SeatTaskDir, seatTaskFile), tc.task)
			g := &fakeDoneSeatGit{branch: "polecat/furiosa/gt-seat2+abc", head: strings.Repeat("ab", 20), defaultBranch: "main"}
			handled, err := runDoneFileMode(worktree, ExitCompleted, g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0))
			section, _ := taskfile.NewComments(tc.task)
			want := "cannot submit: comments were written since this seat started and have not been shown:\n\n" + section + tc.limit + act
			if handled || err == nil || err.Error() != want || g.pushes != 0 {
				t.Errorf("runDoneFileMode = (handled %v, err %q, pushes %d), want (false, %q, 0)", handled, err, g.pushes, want)
			}
		})
	}
}

// TestFileModeDoneRefusesAGoFileThatDoesNotParse: each refusal pushes nothing and writes no result.json.
func TestFileModeDoneRefusesAGoFileThatDoesNotParse(t *testing.T) {
	t.Parallel()
	listFails, readFails := goFileSeatGit(nil, nil), goFileSeatGit([]string{"internal/cmd/x.go"}, nil)
	listFails.changedErr, readFails.readErr = errors.New("diff refused"), errors.New("object unreadable")
	for name, tc := range map[string]struct {
		git      fakeDoneSeatGit
		wantText string
	}{
		"a changed Go file that does not parse": {git: goFileSeatGit([]string{"internal/cmd/x.go"}, map[string][]byte{"internal/cmd/x.go": []byte("package cmd\n\nfunc broken( {\n")}), wantText: "internal/cmd/x.go"},
		"a failed path list":                    {git: listFails, wantText: "diff refused"},
		"a failed read":                         {git: readFails, wantText: "object unreadable"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			handled, err := runDoneFileMode(worktree, ExitCompleted, &tc.git, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0).UTC())
			_, statErr := os.Stat(filepath.Join(root, outbox.Dir, outbox.ResultFile))
			if !handled || err == nil || !strings.Contains(err.Error(), tc.wantText) || tc.git.pushes != 0 || !os.IsNotExist(statErr) {
				t.Errorf("runDoneFileMode = (handled %v, err %v, pushes %d, result.json %v), want a refusal naming %q, unpushed", handled, err, tc.git.pushes, statErr, tc.wantText)
			}
		})
	}
}

// TestFileModeDoneRefusesAChangedGoFileItCannotRead: a listed Go file whose read answers ErrNotAtRef is refused, naming the file, unpushed.
func TestFileModeDoneRefusesAChangedGoFileItCannotRead(t *testing.T) {
	t.Parallel()
	g := goFileSeatGit([]string{"internal/cmd/x.go"}, nil)
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	handled, err := runDoneFileMode(worktree, ExitCompleted, &g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0).UTC())
	_, statErr := os.Stat(filepath.Join(root, outbox.Dir, outbox.ResultFile))
	if !handled || err == nil || !strings.Contains(err.Error(), "internal/cmd/x.go") || g.pushes != 0 || !os.IsNotExist(statErr) {
		t.Errorf("runDoneFileMode = (handled %v, err %v, pushes %d, result.json %v), want a refusal naming internal/cmd/x.go, unpushed", handled, err, g.pushes, statErr)
	}
}

// TestFileModeDoneSubmitsGoFilesThatParse: a parsing Go file, and a non-Go or testdata/vendor file holding unparsable text, are submitted once.
func TestFileModeDoneSubmitsGoFilesThatParse(t *testing.T) {
	t.Parallel()
	bad := []byte("package cmd\n\nfunc broken( {\n")
	for name, g := range map[string]fakeDoneSeatGit{
		"a parsing Go file":                 goFileSeatGit([]string{"internal/cmd/x.go"}, map[string][]byte{"internal/cmd/x.go": []byte("package cmd\n\nvar x = 1\n")}),
		"a non-Go, testdata or vendor file": goFileSeatGit([]string{"notes.txt", "internal/cmd/testdata/bad.go", "vendor/x/bad.go"}, map[string][]byte{"notes.txt": bad, "internal/cmd/testdata/bad.go": bad, "vendor/x/bad.go": bad}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			handled, err := runDoneFileMode(worktree, ExitCompleted, &g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0).UTC())
			if !handled || err != nil || g.pushes != 1 {
				t.Errorf("runDoneFileMode = (handled %v, err %v, pushes %d), want (true, nil, 1)", handled, err, g.pushes)
			}
		})
	}
}

// TestFileModeDoneRefusesUnformattedGo: an unformatted Go file refuses the submission naming each file, its first differing line and that line as gofmt writes it, and pushes nothing.
func TestFileModeDoneRefusesUnformattedGo(t *testing.T) {
	t.Parallel()
	g := goFileSeatGit([]string{"internal/cmd/x.go", "internal/cmd/y.go"}, map[string][]byte{
		"internal/cmd/x.go": []byte("package cmd\n\nvar x=1\n"),
		"internal/cmd/y.go": []byte("package cmd\n\nfunc f(){}\n"),
	})
	setGoWorktree(t, &g, g.files)
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	handled, err := runDoneFileMode(worktree, ExitCompleted, &g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0).UTC())
	_, statErr := os.Stat(filepath.Join(root, outbox.Dir, outbox.ResultFile))
	if !handled || err == nil || g.pushes != 0 || !os.IsNotExist(statErr) {
		t.Fatalf("runDoneFileMode = (handled %v, err %v, pushes %d, result.json %v), want an unpushed refusal", handled, err, g.pushes, statErr)
	}
	for _, want := range []string{"internal/cmd/x.go line 3", "var x = 1", "internal/cmd/y.go line 3", "func f() {}", "formatted them in the worktree"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not name %q", err, want)
		}
	}
	file := filepath.Join(g.workDir, "internal/cmd/x.go")
	got, readErr := os.ReadFile(file)
	if info, err := os.Stat(file); err != nil || readErr != nil || string(got) != "package cmd\n\nvar x = 1\n" || info.Mode().Perm() != 0o600 {
		t.Errorf("worktree x.go = %q (read %v, stat %v), want the formatted bytes at mode 0600", got, readErr, err)
	}
}

// TestFileModeDoneRefusesAFailedGoWrite: a formatted file the worktree cannot take
// refuses naming it and pushes nothing; a symlinked internal/cmd cannot write
// outside the worktree. The y.go makes internal/cmd exist.
func TestFileModeDoneRefusesAFailedGoWrite(t *testing.T) {
	t.Parallel()
	src := []byte("package cmd\n\nvar x=1\n")
	for name, setup := range map[string]func(t *testing.T, g *fakeDoneSeatGit, outside string){
		"a missing file": func(*testing.T, *fakeDoneSeatGit, string) {},
		"a symlink out of the worktree": func(t *testing.T, g *fakeDoneSeatGit, outside string) {
			mustSymlink(t, outside, filepath.Join(g.workDir, "internal/cmd/x.go"))
		},
		"a read-only file": func(t *testing.T, g *fakeDoneSeatGit, _ string) {
			if err := os.WriteFile(filepath.Join(g.workDir, "internal/cmd/x.go"), src, 0o400); err != nil {
				t.Fatal(err)
			}
		},
		"a symlinked internal/cmd to a directory outside the worktree": func(t *testing.T, g *fakeDoneSeatGit, outside string) {
			if err := os.RemoveAll(filepath.Join(g.workDir, "internal", "cmd")); err != nil {
				t.Fatal(err)
			}
			mustSymlink(t, filepath.Dir(outside), filepath.Join(g.workDir, "internal", "cmd"))
		},
		"a worktree that cannot be opened": func(t *testing.T, g *fakeDoneSeatGit, _ string) {
			if err := os.RemoveAll(g.workDir); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := goFileSeatGit([]string{"internal/cmd/x.go"}, map[string][]byte{"internal/cmd/x.go": src})
			setGoWorktree(t, &g, map[string][]byte{"internal/cmd/y.go": src})
			outside := filepath.Join(t.TempDir(), "x.go")
			if err := os.WriteFile(outside, src, 0o600); err != nil {
				t.Fatal(err)
			}
			setup(t, &g, outside)
			_, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			handled, err := runDoneFileMode(worktree, ExitCompleted, &g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0).UTC())
			if !handled || err == nil || !strings.Contains(err.Error(), "internal/cmd/x.go") || g.pushes != 0 {
				t.Fatalf("runDoneFileMode = (handled %v, err %v, pushes %d), want a refusal naming the file, unpushed", handled, err, g.pushes)
			}
			if got, readErr := os.ReadFile(outside); readErr != nil || !bytes.Equal(got, src) {
				t.Errorf("outside x.go = %q (%v), want the unformatted bytes %q left unchanged", got, readErr, src)
			}
		})
	}
}

// TestFileModeDoneLeavesWorktreeUntouchedOnParseFailure: a parse refusal after an
// unformatted file leaves that file untouched and pushes nothing.
func TestFileModeDoneLeavesWorktreeUntouchedOnParseFailure(t *testing.T) {
	t.Parallel()
	files := map[string][]byte{"internal/cmd/x.go": []byte("package cmd\n\nvar x=1\n"), "internal/cmd/bad.go": []byte("package cmd\n\nfunc broken( {\n")}
	g := goFileSeatGit([]string{"internal/cmd/x.go", "internal/cmd/bad.go"}, files)
	setGoWorktree(t, &g, files)
	_, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	handled, err := runDoneFileMode(worktree, ExitCompleted, &g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0).UTC())
	if !handled || err == nil || !strings.Contains(err.Error(), "internal/cmd/bad.go") || g.pushes != 0 {
		t.Fatalf("runDoneFileMode = (handled %v, err %v, pushes %d), want a parse refusal naming bad.go, unpushed", handled, err, g.pushes)
	}
	if got, readErr := os.ReadFile(filepath.Join(g.workDir, "internal/cmd/x.go")); readErr != nil || string(got) != "package cmd\n\nvar x=1\n" {
		t.Errorf("worktree x.go = %q (%v), want the unformatted bytes untouched", got, readErr)
	}
}

// TestFileModeDoneSubmitsFormattedGo: a gofmt-clean Go file is submitted once.
func TestFileModeDoneSubmitsFormattedGo(t *testing.T) {
	t.Parallel()
	g := goFileSeatGit([]string{"internal/cmd/x.go"}, map[string][]byte{"internal/cmd/x.go": []byte("package cmd\n\nvar x = 1\n")})
	_, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	handled, err := runDoneFileMode(worktree, ExitCompleted, &g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0).UTC())
	if !handled || err != nil || g.pushes != 1 {
		t.Errorf("runDoneFileMode = (handled %v, err %v, pushes %d), want (true, nil, 1)", handled, err, g.pushes)
	}
}

// waitDiffLine writes the -U0 diff adding text as line n of path, as presubmit.ReadDiff returns it.
func waitDiffLine(path string, n int, text string) string {
	return fmt.Sprintf("diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -%d,0 +%d,1 @@\n+%s\n", path, path, path, path, n-1, n, text)
}

// TestFileModeDoneRefusesAnUnboundedTestWait: an unbounded receive is refused with its path:line, a bounded select is pushed, and a worktree without the rule file skips the check.
func TestFileModeDoneRefusesAnUnboundedTestWait(t *testing.T) {
	t.Parallel()
	const path = "internal/cmd/x_test.go"
	const receiveSrc = "package cmd\n\nimport \"testing\"\n\nfunc TestWait(t *testing.T) {\n\tch := make(chan int)\n\t<-ch\n}\n"
	const selectSrc = "package cmd\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestWait(t *testing.T) {\n\tch := make(chan int)\n\tselect {\n\tcase <-ch:\n\tcase <-time.After(time.Second):\n\t}\n}\n"
	rule := map[string][]byte{testwaitsRuleFile: []byte("package presubmit\n")}
	for name, tc := range map[string]struct {
		worktree map[string][]byte
		diff     string
		src      string
		wantErr  bool
		push     int
	}{
		"an unbounded receive is refused":                  {rule, waitDiffLine(path, 7, "\t<-ch"), receiveSrc, true, 0},
		"the same receive beside a timer arm is pushed":    {rule, waitDiffLine(path, 11, "\tcase <-ch:"), selectSrc, false, 1},
		"a worktree without the rule file skips the check": {nil, waitDiffLine(path, 7, "\t<-ch"), receiveSrc, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := goFileSeatGit([]string{path}, map[string][]byte{path: []byte(tc.src)})
			g.diff = []byte(tc.diff)
			setGoWorktree(t, &g, tc.worktree)
			_, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			handled, err := runDoneFileMode(worktree, ExitCompleted, &g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0).UTC())
			if !handled || (err != nil) != tc.wantErr || g.pushes != tc.push {
				t.Fatalf("runDoneFileMode = (handled %v, err %v, pushes %d), want (true, wantErr %v, pushes %d)", handled, err, g.pushes, tc.wantErr, tc.push)
			}
			if tc.wantErr && (!strings.Contains(err.Error(), path+":7: added wait with no bound: <-ch") || !strings.Contains(err.Error(), "select case on a timer")) {
				t.Errorf("refusal %q does not name %s:7 with its text and how to bound a wait", err, path)
			}
		})
	}
}

// TestFileModeDoneRefusesWhenTheWaitCheckCannotRun: a failed diff read, a changed testdata test file whose read fails
// (the parse check leaves testdata to the wait check) and a stat error that is not "not exist" each refuse the push.
func TestFileModeDoneRefusesWhenTheWaitCheckCannotRun(t *testing.T) {
	t.Parallel()
	rule := map[string][]byte{testwaitsRuleFile: []byte("package presubmit\n")}
	const unreadable = "internal/cmd/testdata/x_test.go"
	for name, tc := range map[string]struct {
		git      func(t *testing.T) *fakeDoneSeatGit
		wantText string
	}{
		"a failed diff read": {func(t *testing.T) *fakeDoneSeatGit {
			g := goFileSeatGit(nil, nil)
			g.diffErr = errors.New("diff read failed")
			setGoWorktree(t, &g, rule)
			return &g
		}, "diff read failed"},
		"a changed test file that cannot be read": {func(t *testing.T) *fakeDoneSeatGit {
			g := goFileSeatGit([]string{unreadable}, nil)
			g.diff = []byte(waitDiffLine(unreadable, 4, "\t<-ch"))
			setGoWorktree(t, &g, rule)
			return &g
		}, unreadable},
		"a stat error other than not exist": {func(t *testing.T) *fakeDoneSeatGit {
			g := goFileSeatGit(nil, nil)
			g.workDir = t.TempDir()
			writeDoneSeatFile(t, filepath.Join(g.workDir, "internal"), "not a directory")
			return &g
		}, "testwaits check applies"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := tc.git(t)
			_, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			handled, err := runDoneFileMode(worktree, ExitCompleted, g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0).UTC())
			if !handled || err == nil || !strings.Contains(err.Error(), tc.wantText) || g.pushes != 0 {
				t.Errorf("runDoneFileMode = (handled %v, err %v, pushes %d), want a refusal naming %q, unpushed", handled, err, g.pushes, tc.wantText)
			}
		})
	}
}

// failOpenGuardPath and failOpenGuardSrc are a function guardlint flags at line
// 5 (key failOpenGuardPath+":guard"), returning true on a path already holding a non-nil error.
const (
	failOpenGuardPath = "internal/cmd/guard.go"
	failOpenGuardSrc  = "package cmd\n\nfunc guard(path string) (bool, error) {\n\tif _, err := stat(path); err != nil {\n\t\treturn true, nil\n\t}\n\treturn false, nil\n}\n"
)

// TestFileModeDoneRefusesANewFailOpenBranch: a fail-open guard finding not in the baseline refuses the submission, naming file, line and function, and pushes nothing; the same finding with its key in the baseline, and a worktree without the baseline file, are pushed.
func TestFileModeDoneRefusesANewFailOpenBranch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		worktree map[string][]byte
		wantErr  bool
	}{
		"a new finding is refused":         {map[string][]byte{failOpenGuardPath: []byte(failOpenGuardSrc), failOpenBaselineFile: []byte("# empty\n")}, true},
		"a baselined finding is pushed":    {map[string][]byte{failOpenGuardPath: []byte(failOpenGuardSrc), failOpenBaselineFile: []byte(failOpenGuardPath + ":guard\n")}, false},
		"no baseline file skips the check": {map[string][]byte{failOpenGuardPath: []byte(failOpenGuardSrc)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := goFileSeatGit(nil, nil)
			setGoWorktree(t, &g, tc.worktree)
			_, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			handled, err := runDoneFileMode(worktree, ExitCompleted, &g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0).UTC())
			wantPushes := 1
			if tc.wantErr {
				wantPushes = 0
			}
			if !handled || (err != nil) != tc.wantErr || g.pushes != wantPushes {
				t.Fatalf("runDoneFileMode = (handled %v, err %v, pushes %d), want (true, wantErr %v, pushes %d)", handled, err, g.pushes, tc.wantErr, wantPushes)
			}
			if tc.wantErr && (!strings.Contains(err.Error(), failOpenGuardPath+":5:") || !strings.Contains(err.Error(), "func guard") || !strings.Contains(err.Error(), failOpenBaselineFile)) {
				t.Errorf("refusal %q does not name %s:5, func guard and the baseline", err, failOpenGuardPath)
			}
		})
	}
}

// TestFileModeDoneRefusesAnUnstampedGuardChange: a guard source stamp no corpus
// row carries refuses the submission, naming each missing guard, the stamp, the
// corpus and its columns, pushing nothing and writing no result.json; stamped
// rows for all three guards and a worktree without guard sources are pushed;
// missing-corpus, stat, read and parse errors refuse naming the cause.
func TestFileModeDoneRefusesAnUnstampedGuardChange(t *testing.T) {
	t.Parallel()
	const (
		guardFile  = "internal/cmd/tap_guard_fixture.go"
		parserFile = "internal/shellparse/parse.go"
		corpusRel  = "internal/cmd/testdata/guard_corpus.tsv"
		guardSrc   = "package cmd\n\nfunc guardName() string { return \"guard\" }\n"
		parserSrc  = "package shellparse\n\nfunc parse() {}\n"
	)
	row := func(guard, stamp string) string {
		return guard + "\tpolecat\t\"ls\"\tallow\t\tgt-fixture\t" + stamp + "\n"
	}
	stampOf := func(t *testing.T, workDir string) string {
		t.Helper()
		stamp, err := guardSourceHash(filepath.Join(workDir, "internal/cmd"), filepath.Join(workDir, "internal/shellparse"))
		if err != nil {
			t.Fatalf("guardSourceHash: %v", err)
		}
		return stamp
	}
	for name, tc := range map[string]struct {
		setup   func(t *testing.T, workDir string) []string
		wantErr bool
	}{
		"a row for each guard at the stamp is pushed": {setup: func(t *testing.T, workDir string) []string {
			stamp := stampOf(t, workDir)
			writeDoneSeatFile(t, filepath.Join(workDir, corpusRel), "# header comment\n\n"+row(corpusContainerSuite, stamp)+row(corpusDangerous, stamp)+row(corpusTestScope, stamp))
			return nil
		}},
		"one guard missing its row refuses and pushes nothing": {wantErr: true, setup: func(t *testing.T, workDir string) []string {
			stamp := stampOf(t, workDir)
			writeDoneSeatFile(t, filepath.Join(workDir, corpusRel), row(corpusContainerSuite, stamp)+row(corpusDangerous, stamp))
			return []string{corpusTestScope, stamp, corpusRel, "guard, context, command, verdict, reason_key, bead, stamp", "tab-separated", "Go-quoted", "command must be new for that guard and context"}
		}},
		"two guards missing their rows names both": {wantErr: true, setup: func(t *testing.T, workDir string) []string {
			stamp := stampOf(t, workDir)
			writeDoneSeatFile(t, filepath.Join(workDir, corpusRel), row(corpusContainerSuite, stamp))
			return []string{corpusRel, "for any of: " + corpusDangerous + ", " + corpusTestScope}
		}},
		"no guard sources and no corpus passes": {setup: func(t *testing.T, workDir string) []string {
			if err := os.Remove(filepath.Join(workDir, guardFile)); err != nil {
				t.Fatal(err)
			}
			return nil
		}},
		"guard sources without a corpus refuse": {wantErr: true, setup: func(*testing.T, string) []string { return []string{corpusRel, "holds guard sources", "restore it"} }},
		"a corpus that cannot be read refuses": {wantErr: true, setup: func(t *testing.T, workDir string) []string {
			mustMkdirAll(t, filepath.Join(workDir, corpusRel))
			return []string{corpusRel, "reading the guard corpus"}
		}},
		"a corpus whose stat fails refuses": {wantErr: true, setup: func(t *testing.T, workDir string) []string {
			if err := os.RemoveAll(filepath.Join(workDir, "internal/cmd")); err != nil {
				t.Fatal(err)
			}
			writeDoneSeatFile(t, filepath.Join(workDir, "internal/cmd"), "not a directory")
			return []string{"checking whether the guard stamp applies"}
		}},
		"an unparsable guard file refuses": {wantErr: true, setup: func(t *testing.T, workDir string) []string {
			writeDoneSeatFile(t, filepath.Join(workDir, guardFile), "package cmd\nfunc (\n")
			writeDoneSeatFile(t, filepath.Join(workDir, corpusRel), "# empty\n")
			return []string{"computing the guard source stamp", "tap_guard_fixture.go"}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := goFileSeatGit(nil, nil)
			setGoWorktree(t, &g, map[string][]byte{guardFile: []byte(guardSrc), parserFile: []byte(parserSrc)})
			mustMkdirAll(t, filepath.Join(g.workDir, "internal/cmd/testdata"))
			wantText := tc.setup(t, g.workDir)
			root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			handled, err := runDoneFileMode(worktree, ExitCompleted, &g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0).UTC())
			if !handled || (err != nil) != tc.wantErr || (!tc.wantErr && g.pushes != 1) || (tc.wantErr && g.pushes != 0) {
				t.Fatalf("runDoneFileMode = (handled %v, err %v, pushes %d), want handled with error %v", handled, err, g.pushes, tc.wantErr)
			}
			if !tc.wantErr {
				return
			}
			for _, want := range wantText {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not name %q", err, want)
				}
			}
			assertNoResult(t, root)
		})
	}
}

// TestFileModeDoneRefusesWhenTheGuardCannotRun: a stat error other than "not exist", a Go file that does not parse and an unreadable baseline each refuse the push.
func TestFileModeDoneRefusesWhenTheGuardCannotRun(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		worktree func(t *testing.T) string
		wantText string
	}{
		"a stat error other than not exist": {func(t *testing.T) string {
			workDir := t.TempDir()
			mustMkdirAll(t, filepath.Join(workDir, "internal"))
			writeDoneSeatFile(t, filepath.Join(workDir, "internal", "guardlint"), "not a directory")
			return workDir
		}, "fail-open guard check applies"},
		"a Go file that does not parse": {func(t *testing.T) string {
			workDir := t.TempDir()
			mustMkdirAll(t, filepath.Join(workDir, "internal", "guardlint"))
			writeDoneSeatFile(t, filepath.Join(workDir, failOpenBaselineFile), "")
			mustMkdirAll(t, filepath.Join(workDir, "internal", "cmd"))
			writeDoneSeatFile(t, filepath.Join(workDir, "internal", "cmd", "broken.go"), "package cmd\nfunc (\n")
			return workDir
		}, "broken.go"},
		"an unreadable baseline": {func(t *testing.T) string {
			workDir := t.TempDir()
			mustMkdirAll(t, filepath.Join(workDir, "internal", "guardlint"))
			writeDoneSeatFile(t, filepath.Join(workDir, failOpenBaselineFile), "")
			if err := os.Chmod(filepath.Join(workDir, failOpenBaselineFile), 0o000); err != nil {
				t.Fatal(err)
			}
			return workDir
		}, "fail-open guard baseline"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := goFileSeatGit(nil, nil)
			g.workDir = tc.worktree(t)
			_, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			handled, err := runDoneFileMode(worktree, ExitCompleted, &g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0).UTC())
			if !handled || err == nil || !strings.Contains(err.Error(), tc.wantText) || g.pushes != 0 {
				t.Errorf("runDoneFileMode = (handled %v, err %v, pushes %d), want a refusal naming %q, unpushed", handled, err, g.pushes, tc.wantText)
			}
		})
	}
}
