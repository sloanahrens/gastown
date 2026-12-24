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
	// addedCalls counts AddedLinesSince and addedBases records its bases; added and addedErr are what it returns.
	addedCalls int
	addedBases []string
	added      int
	addedErr   error
}

func (f *fakeDoneSeatGit) CurrentBranch() (string, error) { return f.branch, f.branchErr }
func (f *fakeDoneSeatGit) Rev(string) (string, error)     { return f.head, f.headErr }
func (f *fakeDoneSeatGit) RemoteDefaultBranch() string    { return f.defaultBranch }
func (f *fakeDoneSeatGit) Push(string, string, bool) error {
	f.pushes++
	f.order = append(f.order, "push")
	return f.pushErr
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

func (f *fakeDoneSeatGit) AddedLinesSince(base string) (int, error) {
	f.addedCalls++
	f.addedBases = append(f.addedBases, base)
	return f.added, f.addedErr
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
	// wantTicked, when set, is the ticked_boxes the written submission must hold.
	wantTicked []int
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
	for name, tc := range map[string]doneFileSeatCase{
		"a successful submit pushes once and writes the submission":                 {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, wantHandled: true, wantPush: 1},
		"a successful submit strips attribution once before its one push":           {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, wantHandled: true, wantPush: 1, wantStripSet: true, wantStrip: 1, wantOrder: []string{"strip", "push"}, wantStripBases: []string{"origin/main"}},
		"a seat whose boxes are all ticked pushes once and writes the submission":   {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "ticked", olderRaw: outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDone, Ticked: []int{0}}), wantHandled: true, wantPush: 1, wantTicked: []int{0}},
		"a hand-ticked TASK.md writes its ticks into the submission":                {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "hand", wantHandled: true, wantPush: 1, wantTicked: []int{0}},
		"an unticked box refuses before the push and writes no submission":          {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "unticked", wantText: "- [ ] the first box"},
		"a failed push writes the deferred result and returns the push error":       {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, pushErr: pushErr}, wantHandled: true, wantPush: 1, wantErr: pushErr, wantDeferred: true},
		"a non-fast-forward refusal that recovers writes the submission":            {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", pushErr: nonFastForward, recovered: true, diagnosis: rebaseDiagnosis}, wantHandled: true, wantPush: 1, wantRecover: 1},
		"a non-fast-forward refusal that does not recover defers":                   {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", pushErr: nonFastForward, diagnosis: rebaseDiagnosis}, wantHandled: true, wantPush: 1, wantErr: nonFastForward, wantDiagnosis: rebaseDiagnosis, wantRecover: 1, wantDeferred: true},
		"a fetch-first refusal calls the recovery too":                              {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", pushErr: fetchFirst, diagnosis: rebaseDiagnosis}, wantHandled: true, wantPush: 1, wantErr: fetchFirst, wantDiagnosis: rebaseDiagnosis, wantRecover: 1, wantDeferred: true},
		"another push error never calls the recovery":                               {marker: taskfile.ModeFiles, status: ExitCompleted, git: fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, pushErr: pushErr, recovered: true}, wantHandled: true, wantPush: 1, wantErr: pushErr, wantRecover: 0, wantDeferred: true},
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
		"an invalid earlier result writes no submission":    {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, olderRaw: []byte("{"), wantHandled: false, wantPush: 0, wantText: "result"},
		"a missing task file errors before the push":        {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "missing", wantText: "task file"},
		"a task file naming no bead errors before the push": {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "nobead", wantText: "TASK.md"},
		"an unreadable marker errors before the push":       {marker: taskfile.ModeFiles, status: ExitCompleted, git: okGit, breakTask: "badmarker", wantText: "marker"},
		"an empty marker leaves the dolt path":              {status: ExitCompleted, git: okGit, wantHandled: false},
		"a deferred exit is handled by the file-mode seat":  {marker: taskfile.ModeFiles, status: ExitDeferred, git: okGit, wantHandled: true, wantPush: 0, wantStripSet: true},
		"an escalated exit leaves the dolt path":            {marker: taskfile.ModeFiles, status: ExitEscalated, git: okGit, wantHandled: false},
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
			if tc.olderRaw != nil {
				dir := filepath.Join(root, outbox.Dir)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				writeDoneSeatFile(t, filepath.Join(dir, outbox.ResultFile), string(tc.olderRaw))
			}
			g := tc.git // a copy: pushes is recorded under this subtest's parallel run
			check := func(string) error { return tc.checkErr }
			handled, err := runDoneFileMode(worktree, tc.status, &g, check, io.Discard, "", nil, sub.SubmittedAt)
			// wantText names a refusal; otherwise wantErr must match (nil = no error).
			errOK := (tc.wantText != "" && err != nil && strings.Contains(err.Error(), tc.wantText)) || (tc.wantText == "" && errors.Is(err, tc.wantErr))
			recoverOK := g.recoverCalls == tc.wantRecover && (tc.wantRecover == 0 || (g.recoverBranch == sub.Branch && g.recoverBase == "main"))
			diagOK := tc.wantDiagnosis == "" || (err != nil && strings.Contains(err.Error(), tc.wantDiagnosis))
			stripOK := (!tc.wantStripSet || g.stripCalls == tc.wantStrip) &&
				(tc.wantOrder == nil || slices.Equal(g.order, tc.wantOrder)) &&
				(tc.wantStripBases == nil || slices.Equal(g.stripBases, tc.wantStripBases))
			if handled != tc.wantHandled || g.pushes != tc.wantPush || !stripOK || !errOK || !recoverOK || !diagOK {
				t.Fatalf("runDoneFileMode = (handled %v, pushes %d, strips %d, order %q, bases %q, recovers %d, err %v), want (%v, %d, %d, %q, %q, %d, %v) naming %q", handled, g.pushes, g.stripCalls, g.order, g.stripBases, g.recoverCalls, err, tc.wantHandled, tc.wantPush, tc.wantStrip, tc.wantOrder, tc.wantStripBases, tc.wantRecover, tc.wantErr, tc.wantText)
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
				if got.Status != outbox.StatusDeferred || got.Submission != nil || got.Escalation == nil || !strings.Contains(got.Escalation.Text, tc.git.pushErr.Error()) {
					t.Errorf("the deferred result = %+v, want deferred with no submission and an escalation naming %q", got, tc.git.pushErr.Error())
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
			if s := got.Submission; got.Status != outbox.StatusDone || s == nil || s.Branch != sub.Branch || s.Head != sub.Head || s.Target != sub.Target || !s.SubmittedAt.Equal(sub.SubmittedAt) {
				t.Errorf("result = status %q, submission %+v, want done with %+v", got.Status, s, sub)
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
// Show, which the dolt-mode control calls, fails it by name (gt-ekxgzt).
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
// store fake here fails the test on any bead call (gt-ekxgzt).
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
// dolt path uses (gt-ekxgzt).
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

// fileModeLimitTask is a seat's TASK.md that states the added-line limit the way
// the daemon writes it.
func fileModeLimitTask(declared, floor int) string {
	return taskfile.Assemble(taskfile.Input{BeadID: doneFileSeatBead, Title: "a task", DeclaredLines: declared, FloorLines: floor})
}

// TestFileModeLineLimitReport: a file-mode submission counts the lines past the
// limit its TASK.md states, after its push. A count past twice the limit prints
// the verdict and still pushes and writes the submission; a count within it, or
// a TASK.md with no limit line, does the same without a refusal. The count reads
// origin/main, and a TASK.md with no limit line runs no count.
func TestFileModeLineLimitReport(t *testing.T) {
	t.Parallel()
	sub := outbox.Submission{Branch: "polecat/furiosa/gt-seat2+abc", Head: strings.Repeat("ab", 20), Target: "main", SubmittedAt: time.Unix(1, 0).UTC()}
	for name, tc := range map[string]struct {
		task        string
		added       int
		wantCounted bool
		// wantPrint is a substring the verdict prints; "" means nothing is printed.
		wantPrint string
	}{
		"a count within the limit prints nothing and writes the submission":         {task: fileModeLimitTask(60, 0), added: 60, wantCounted: true},
		"a count past the limit and within twice it prints the warning and writes":  {task: fileModeLimitTask(60, 0), added: 61, wantCounted: true, wantPrint: "61 added lines against 60 declared"},
		"a count past twice the limit prints the verdict and writes the submission": {task: fileModeLimitTask(60, 0), added: 121, wantCounted: true, wantPrint: "121 added lines against 60 declared"},
		"the band floor is the limit when it is larger than the declared one":       {task: fileModeLimitTask(60, 100), added: 150, wantCounted: true, wantPrint: "the 100-added-line constraint"},
		"no limit line runs no count, and a quoted one is not read":                 {task: "# TASK " + doneFileSeatBead + ": a task\n\n## Description\n\nAdded-line limit: declared 60, floor 0. gt done refuses past twice the larger.\n", added: 121},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			writeDoneSeatFile(t, filepath.Join(root, taskfile.SeatTaskDir, seatTaskFile), tc.task)
			g := fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", added: tc.added}
			var warn strings.Builder
			handled, err := runDoneFileMode(worktree, ExitCompleted, &g, passingBranchCheck, &warn, "", nil, sub.SubmittedAt)
			if !handled || err != nil {
				t.Fatalf("runDoneFileMode = (handled %v, %v), want the submission to stand with no error", handled, err)
			}
			if g.pushes != 1 {
				t.Errorf("pushes = %d, want one push before the check", g.pushes)
			}
			if tc.wantCounted != (g.addedCalls == 1) || (tc.wantCounted && !slices.Equal(g.addedBases, []string{"origin/main"})) {
				t.Errorf("AddedLinesSince calls = %d over %q, want counted %v over origin/main", g.addedCalls, g.addedBases, tc.wantCounted)
			}
			if tc.wantPrint == "" && warn.Len() != 0 {
				t.Errorf("verdict = %q, want nothing printed", warn.String())
			}
			if tc.wantPrint != "" && !strings.Contains(warn.String(), tc.wantPrint) {
				t.Errorf("verdict = %q, want it to contain %q", warn.String(), tc.wantPrint)
			}
			raw, readErr := os.ReadFile(filepath.Join(root, outbox.Dir, outbox.ResultFile))
			if readErr != nil {
				t.Fatalf("reading result.json: %v", readErr)
			}
			got, verr := outbox.Validate(raw, nil, doneFileSeatBead)
			if verr != nil {
				t.Fatalf("result.json does not validate: %v", verr)
			}
			if got.Status != outbox.StatusDone || got.Submission == nil || got.Submission.Branch != sub.Branch {
				t.Errorf("result = status %q, submission %+v, want done on %q", got.Status, got.Submission, sub.Branch)
			}
		})
	}
}

// TestFileModeLineLimitCountError: a count that cannot be read is returned after
// the push and writes no result.json, and so does a limit the check cannot
// apply, which is refused before any count. The push still happens first.
func TestFileModeLineLimitCountError(t *testing.T) {
	t.Parallel()
	countErr := errors.New("diff against origin/main unreadable")
	sub := outbox.Submission{Branch: "polecat/furiosa/gt-seat2+abc", Head: strings.Repeat("ab", 20), Target: "main", SubmittedAt: time.Unix(1, 0).UTC()}
	for name, tc := range map[string]struct {
		task        string
		addedErr    error
		wantCounted bool
		wantErr     error
		wantText    string
	}{
		"an unreadable count is returned and writes no result.json": {task: fileModeLimitTask(60, 0), addedErr: countErr, wantCounted: true, wantErr: countErr},
		"a negative band floor is refused before any count":         {task: fileModeLimitTask(60, -1), wantText: "negative"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
			writeDoneSeatFile(t, filepath.Join(root, taskfile.SeatTaskDir, seatTaskFile), tc.task)
			g := fakeDoneSeatGit{branch: sub.Branch, head: sub.Head, defaultBranch: "main", addedErr: tc.addedErr}
			_, err := runDoneFileMode(worktree, ExitCompleted, &g, passingBranchCheck, io.Discard, "", nil, sub.SubmittedAt)
			if g.pushes != 1 {
				t.Errorf("pushes = %d, want the push before the check", g.pushes)
			}
			if tc.wantCounted != (g.addedCalls == 1) {
				t.Errorf("AddedLinesSince calls = %d, want counted %v", g.addedCalls, tc.wantCounted)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("runDoneFileMode error = %v, want %v", err, tc.wantErr)
			}
			if tc.wantText != "" && (err == nil || !strings.Contains(err.Error(), tc.wantText)) {
				t.Errorf("runDoneFileMode error = %v, want it to name %q", err, tc.wantText)
			}
			if err == nil {
				t.Fatalf("runDoneFileMode returned no error, want one")
			}
			if _, statErr := os.Stat(filepath.Join(root, outbox.Dir, outbox.ResultFile)); !os.IsNotExist(statErr) {
				t.Errorf("outbox result.json stat = %v, want nothing written", statErr)
			}
		})
	}
}
