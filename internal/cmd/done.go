package cmd

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/callercwd"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// gt done is a thin cobra shell: it binds the flags into done.Options, supplies
// the command layer's seams (role detection, the agent-bead state write), and
// calls the leaf package (D10). The submission logic itself lives
// in internal/done so the phase-3 landing path can call it in process.

var doneCmd = &cobra.Command{
	Use:     "done",
	GroupID: GroupWork,
	Short:   "Submit your branch for landing and end the polecat session",
	Long: `Submit your finished branch for landing, record completion on the agent
bead, and end the polecat session. gt done never lands anything on the target branch: the
daemon's landing worker does that (ADR 0004).

For COMPLETED, gt done:
1. Fetches origin and rebases the branch onto the target (default: the rig's
   default branch; --target or the bead's base_branch override it)
2. Squashes auto-save and checkpoint commits into one descriptive commit,
   and strips Co-Authored-By trailers and AI attribution lines from every
   commit message (a subject line that is itself one is refused)
3. Runs the local gate on the rebased tree: make presubmit (lint, go build
   ./..., and go test of the packages the branch changed), or the rig's
   presubmit_command. The rig's Forgejo CI gate runs the full make gate on
   the candidate branch after this. A rig without go.mod runs its
   lint_command, build_command and test_command
4. Pushes the branch under a lease and reads the tip back
5. Marks the work bead ready to land (label gt:ready-to-land and a
   READY TO LAND notes block naming branch, head and target)
6. Records completion on the agent bead and retires the session

A polecat cannot skip the gate, and gt done never lands directly.

Crew (GT_ROLE or BD_ACTOR <rig>/crew/<name>, or run from a <rig>/crew/<name>
worktree with no polecat identity) submit a
branch they already pushed: gt done checks origin/<branch> is at HEAD, runs
make presubmit (skipped with --pre-verified), then comments "Submitted for
landing: <branch> @ <sha> onto <target>", appends the READY TO LAND block and
adds gt:ready-to-land. The bead comes from --bead, else from the branch name.
BD_ACTOR falls back to git user.name. Crew sessions are not retired.

Exit statuses:
  COMPLETED      - Work done, branch submitted for landing (default)
  ESCALATED      - Hit blocker, needs human intervention
  DEFERRED       - Work paused; the bead is released open and unassigned
                   unless it is parked, in landing, or claimed by another

Process exit codes (the work was not submitted; no completion is recorded
and the session stays up so you can fix it and re-run gt done):
  10  push failed: origin does not have the commit
  11  push unverified: origin is not at the commit gt done would declare
  12  the work bead could not be marked ready to land
  13  the no-code completion could not close the bead
  14  rebase onto the target conflicted
  15  the local gate failed
  16  the local gate could not run (not a verdict on the change)

Examples:
  gt done                              # Submit branch, notify COMPLETED, exit session
  gt done --target feat/my-branch      # Explicit target branch
  gt done --issue gt-abc               # Explicit issue ID
  gt done --status ESCALATED           # Signal blocker, submit nothing
  gt done --status DEFERRED            # Pause work, submit nothing
  gt done --bead gt-abc                # Crew: submit the pushed branch for gt-abc
  gt done --bead gt-abc --branch crew/x/gt-abc --head <sha>
                                       # Crew, worktree not in this process: submit
                                       # the pushed branch at <sha>, read from origin
  gt done --finding "the retry never resets its counter"
                                       # Record a defect met outside this task`,
	RunE:         runDone,
	SilenceUsage: true, // Don't print usage on operational errors (confuses agents)
}

var (
	doneIssue         string
	doneStatus        string
	doneCleanupStatus string
	doneTarget        string
	doneAllowReverts  bool

	doneAllowThrowawayPaths bool

	// doneFindings are the --finding texts, recorded on the source bead as
	// FINDING: comments.
	doneFindings []string

	// doneBead and donePreVerified are crew submission flags.
	doneBead        string
	donePreVerified bool

	// doneBranch and doneHead are the crew submission facts for a worktree
	// that is not in this process; both or neither.
	doneBranch string
	doneHead   string
)

// The command layer's indirections for gt done's agent-bead write (the close
// invariants live in cmd), its local gate and its retry timing. They exist so
// cmd's end-to-end tests can substitute them; runDone passes the real ones
// into done.Options. A nil gate or retry schedule defers to the leaf's real
// implementation.
var (
	updateAgentStateOnDoneFn = updateAgentStateOnDone
	doneLocalGate            func(townRoot, rigName, dir string) (land.Gate, error)
	pushLandingRetryDelays   []time.Duration
	doneRetrySleep           func(time.Duration)
)

// Valid exit types for gt done, re-exported for the command tree.
const (
	ExitCompleted = done.ExitCompleted
	ExitEscalated = done.ExitEscalated
	ExitDeferred  = done.ExitDeferred
)

// envDoneFromHandoff marks a `gt done` subprocess as gt handoff's polecat
// redirect (handoff.go). The value lives in internal/done; this alias keeps
// handoff.go reading the name it always has.
const envDoneFromHandoff = done.EnvFromHandoff

func init() {
	doneCmd.Flags().StringVar(&doneIssue, "issue", "", "Source issue ID (default: parse from branch name)")
	doneCmd.Flags().StringVar(&doneStatus, "status", ExitCompleted, "Exit status: COMPLETED, ESCALATED, or DEFERRED")
	doneCmd.Flags().StringVar(&doneCleanupStatus, "cleanup-status", "", "Git cleanup status: clean, uncommitted, unpushed, stash, unknown (ZFC: agent-observed)")
	doneCmd.Flags().StringVar(&doneTarget, "target", "", "Explicit target branch (overrides the bead's base_branch and the rig default)")
	doneCmd.Flags().BoolVar(&doneAllowReverts, "allow-reverts", false, "Submit a branch that undoes content already merged to the target (refused by default); waived for a bead labeled deletes-by-spec whose description names every reverted path verbatim, or the directory above it with a trailing slash")
	doneCmd.Flags().BoolVar(&doneAllowThrowawayPaths, "allow-throwaway-paths", false, "Submit a branch that adds scratch, backup or /tmp files to the target (refused by default)")
	doneCmd.Flags().StringVar(&doneBead, "bead", "", "Crew: the work bead to submit (default: parse from the branch name)")
	doneCmd.Flags().BoolVar(&donePreVerified, "pre-verified", false, "Crew only: skip the local presubmit gate (the landing worker still gates the merged tree)")
	doneCmd.Flags().StringVar(&doneBranch, "branch", "", "Crew only, with --head: the pushed branch to submit, for a worktree not in this process (the local gate does not run)")
	doneCmd.Flags().StringVar(&doneHead, "head", "", "Crew only, with --branch: the full commit id origin must have the branch at")
	doneCmd.Flags().StringArrayVar(&doneFindings, "finding", nil, "Polecat: report a defect met outside your task; recorded as a FINDING: comment on the source bead (repeatable, up to 5)")

	rootCmd.AddCommand(doneCmd)
}

func runDone(cmd *cobra.Command, args []string) error {
	cwd, byFlags, err := doneCallerDir(doneBranch, doneHead, os.Getenv)
	if err != nil {
		return err
	}
	opts := done.Options{
		Status:              doneStatus,
		Issue:               doneIssue,
		CleanupStatus:       doneCleanupStatus,
		Target:              doneTarget,
		Bead:                doneBead,
		Branch:              doneBranch,
		Head:                doneHead,
		WorktreeAbsent:      byFlags,
		ProcessDir:          doneCwd(),
		AllowReverts:        doneAllowReverts,
		AllowThrowawayPaths: doneAllowThrowawayPaths,
		PreVerified:         donePreVerified,
		Findings:            doneFindings,
		Env:                 os.Getenv,
		Getwd:               func() (string, error) { return cwd, nil },
		Detect:              detectDoneAgent,
		RecordAgentState: func(cwd, townRoot, exitType, issueID string, pending beads.AgentFieldUpdates) (bool, error) {
			return updateAgentStateOnDoneFn(cwd, townRoot, exitType, issueID, pending)
		},
		RecordFindings: func(cwd, issueID string, findings []string) {
			recordDoneFindings(os.Stderr, cwd, issueID, findings, done.OpenSourceStore)
		},
		RaiseSizeRefusal: func(bead, refusal string) error {
			return raiseSizeRefusal(escalateRunFromFlags(), bead, refusal)
		},
		LocalGate:   doneLocalGate,
		RetryDelays: pushLandingRetryDelays,
		Sleep:       doneRetrySleep,
	}
	if byFlags {
		// The stale-base check fetches in the caller's worktree, which is not
		// in this process; the flags carry the facts the submission needs.
		return done.Run(opts)
	}
	seatGit := seatGitAtTop(cwd, done.GitTopLevel, os.Stderr)
	check := fileModeBranchCheck(cwd, func(baseRef, taskDir string) error {
		return done.CheckFileModeBranch(seatGit, baseRef, opts.AllowThrowawayPaths, opts.AllowReverts, taskDir)
	})
	return runDoneWork(cwd, opts, seatGitAdapter{seatGit}, check, done.Run, os.Stderr, time.Now().UTC())
}

// seatGitAtTop opens the seat's git handle at the worktree top level so every
// pathspec judges the whole tree even when gt done runs from a subfolder. A
// failed lookup keeps cwd and says so: outside a worktree every git call fails
// by itself, and a refusal that makes no git call must still run.
func seatGitAtTop(cwd string, topLevel func(string) (string, error), warn io.Writer) *git.Git {
	top, err := topLevel(cwd)
	if err == nil && top == "" {
		err = errors.New("git top level is empty")
	}
	if err != nil {
		fmt.Fprintf(warn, "gt done: git top level for %s: %s; keeping the git handle at %s\n", cwd, strings.Join(strings.Fields(err.Error()), " "), cwd)
		return git.NewGit(cwd)
	}
	return git.NewGit(top)
}

// fileModeBranchCheck finds the seat root and hands check its task directory,
// where the revert report reads the deletes-by-spec waiver; a root it cannot
// find or read refuses rather than submitting with the waiver absent.
func fileModeBranchCheck(cwd string, check func(baseRef, taskDir string) error) func(baseRef string) error {
	return func(baseRef string) error {
		root, err := taskfile.FindSeatRoot(cwd)
		if err != nil {
			return fmt.Errorf("cannot submit: %w", err)
		}
		if root == "" {
			return errors.New("cannot submit: the seat root cannot be found, so the deletes-by-spec waiver cannot be read")
		}
		return check(baseRef, filepath.Join(root, taskfile.SeatTaskDir))
	}
}

// runDoneWork runs a non-flags gt done through its seams. submit is the dolt
// submission (done.Run), the one path that reaches the seat's bead; a file-mode
// seat returns before it and makes no bead call. check is the branch
// check a file-mode submission runs before its push. Findings a file-mode
// ESCALATED exit wrote to result.json are dropped before the dolt submission,
// so its bead store is not asked to record them again.
func runDoneWork(cwd string, opts done.Options, seatGit doneSeatGit, check func(baseRef string) error, submit func(done.Options) error, warn io.Writer, now time.Time) error {
	next := opts
	doltPush := func() error {
		return submitWithStaleBaseWarning(warn, seatGit, func() error { return submit(next) })
	}
	return runDoneFileModeOrPush(cwd, opts.Status, doltPush, seatGit, check, warn, opts.Target, opts.Findings, now, func() { next.Findings = nil })
}

// runDoneFileModeOrPush runs the file-mode submission, else the dolt push.
// onFindingsInOutbox, when given, runs once a file-mode ESCALATED exit has
// written its findings to result.json, before the dolt push runs.
func runDoneFileModeOrPush(cwd, status string, doltPush func() error, g doneSeatGit, check func(baseRef string) error, warn io.Writer, target string, findings []string, now time.Time, onFindingsInOutbox ...func()) error {
	if fileMode, err := runDoneFileMode(cwd, status, g, check, warn, target, findings, now, onFindingsInOutbox...); err != nil || fileMode {
		return err
	}
	return doltPush()
}

type doneSeatGit interface {
	CurrentBranch() (string, error)
	Rev(ref string) (string, error)
	RemoteDefaultBranch() string
	// Push puts branch on remote: a file-mode seat's submission is this push.
	Push(remote, branch string, force bool) error
	// StripAttribution rewrites baseRef..HEAD before that push.
	StripAttribution(baseRef string) error
	// FetchRefspecWithTimeout and CountCommitsBehind are the stale-base check of both paths.
	FetchRefspecWithTimeout(remote, refspec string, timeout time.Duration) error
	CountCommitsBehind(ref string) (int, error)
	// CheckUncommittedWork reads the worktree the submission would push from.
	CheckUncommittedWork() (*git.UncommittedWorkStatus, error)
	// RecoverRefusedPush replaces origin's tip for branch with local HEAD when
	// a rebased rework's push was refused non-fast-forward.
	RecoverRefusedPush(branch, base string) (recovered bool, diagnosis string, err error)
	// CheckoutNewBranch and ResetBranch move a refused rework push to a new branch.
	CheckoutNewBranch(branch, startPoint string) error
	ResetBranch(name, ref string) error
	// AddedLinesSince counts the worktree's added lines over base.
	AddedLinesSince(base string) (int, error)
	// CommittedLinesSince counts the lines the submission's commits add over base.
	CommittedLinesSince(base string) (int, error)
	// DiffNamesKept and ShowFileBytesAtRev feed the Go parse check (done_format.go).
	DiffNamesKept(base, head string) ([]string, error)
	ShowFileBytesAtRev(ref, path string) ([]byte, error)
	// Output runs git in the worktree and returns raw stdout; presubmit.ReadDiff takes it as its Runner.
	Output(args []string) ([]byte, error)
	WorkDir() string
}

// seatGitAdapter adds the recovery a file-mode push falls back to; *git.Git has
// no RecoverRefusedPush method.
type seatGitAdapter struct{ *git.Git }

func (s seatGitAdapter) RecoverRefusedPush(branch, base string) (bool, string, error) {
	return done.RecoverRefusedPush(s.Git, branch, base)
}

func (s seatGitAdapter) StripAttribution(baseRef string) error {
	return done.StripAttribution(s.Git, baseRef)
}

// refuseUncommittedSeatWork refuses a file-mode submission whose worktree holds
// uncommitted work, before anything is pushed: this path saves nothing, so the
// files would stay in a sandbox whose seat reports done. It applies the rule of
// submitForLanding: an unjudgeable comparison still judges the files it read,
// and runtime artifacts do not block.
func refuseUncommittedSeatWork(g doneSeatGit) error {
	status, err := g.CheckUncommittedWork()
	if err != nil && !(errors.Is(err, git.ErrComparisonUnjudgeable) && status != nil) {
		return fmt.Errorf("cannot submit: checking git status: %w", err)
	}
	if status == nil {
		return errors.New("cannot submit: the worktree's git status is unknown")
	}
	if status.HasUncommittedChanges && !status.CleanExcludingRuntime() {
		return fmt.Errorf("cannot submit: uncommitted changes would be lost\nCommit them, then run gt done again\nUncommitted: %s", strings.Join(status.NonRuntimePaths(), ", "))
	}
	return nil
}

// escalatedExitNotRecordedWarning is the warning for an ESCALATED exit whose
// outbox write or seat read failed: it names the escalation and, only when
// findings were given, the --finding values, so the warning says what was not
// recorded.
func escalatedExitNotRecordedWarning(findings []string, err error) string {
	if len(findings) > 0 {
		return fmt.Sprintf("gt done: the escalation and the --finding values are not recorded in the outbox: %v", err)
	}
	return fmt.Sprintf("gt done: the escalation is not recorded in the outbox: %v", err)
}

// fileModeSeatError returns err for a non-escalated exit; on an ESCALATED exit
// it warns that the escalation is not recorded in the outbox, naming the
// --finding values only when some were given, and returns nil, so a failed
// read never stops the exit.
func fileModeSeatError(warn io.Writer, status string, findings []string, err error) error {
	if status == ExitEscalated {
		fmt.Fprintln(warn, escalatedExitNotRecordedWarning(findings, err))
		return nil
	}
	return fmt.Errorf("cannot submit: %w", err)
}

// runDoneFileMode handles a file-mode exit: COMPLETED pushes the seat's branch
// with git once, then writes result.json; DEFERRED writes the deferred result
// and stops, submitting nothing; ESCALATED writes the escalation request to
// result.json when it holds none, appends any --finding values, calls
// onFindingsInOutbox when that write records findings, and stays unhandled, so the
// escalated path still runs. The findings are in both the escalation text and
// result.Findings on purpose, and the two change together. For COMPLETED and
// DEFERRED it never runs the dolt submission, whose bead calls a seat without
// bead access cannot make. handled reports that the seat owns the
// exit, so the caller skips the dolt push; a refusal returns false beside its
// error, checked first. check refuses a branch that adds throwaway files or
// executables: it runs on the fetched base (origin/<base>) before the push, and
// a refusal pushes nothing. A push that fails and cannot be recovered writes the
// deferred result, so the host learns why the seat did not submit; a rework
// whose refused non-fast-forward push cannot be recovered moves to a fresh
// branch at HEAD without force. Every refusal before the push writes nothing.
// The added-line check runs after the push: a count error is returned and writes
// no result.json, while a size refusal writes the needs-split result, returning
// a failed write's error and otherwise no error. A malformed added-line limit
// refuses before the push. The guard stamp check refuses an unstamped change.
// findings are the --finding values, recorded in result.json by doneFileFindings.
func runDoneFileMode(cwd, status string, g doneSeatGit, check func(baseRef string) error, warn io.Writer, target string, findings []string, now time.Time, onFindingsInOutbox ...func()) (handled bool, err error) {
	s := strings.ToUpper(status)
	if s != ExitCompleted && s != ExitDeferred && s != ExitEscalated {
		return false, nil
	}
	root, err := taskfile.FindSeatRoot(cwd)
	if err != nil {
		return false, fileModeSeatError(warn, s, findings, err)
	}
	if root == "" {
		return false, nil
	}
	data, err := os.ReadFile(filepath.Join(root, taskfile.SeatTaskDir, seatTaskFile))
	if err != nil {
		return false, fileModeSeatError(warn, s, findings, fmt.Errorf("reading the seat's task file: %w", err))
	}
	beadID, err := taskBeadID(string(data))
	if err != nil {
		return false, fileModeSeatError(warn, s, findings, err)
	}
	// An ESCALATED exit writes the escalation request and any findings to the
	// outbox and stays unhandled so the escalated path still runs. Once the
	// findings are in result.json the callback drops them from that path; a
	// failed write warns that the escalation and any findings were not recorded
	// and leaves the findings for the bead store.
	if s == ExitEscalated {
		cleaned := doneFileFindings(warn, findings)
		seat := &seatOutbox{beadID: beadID, dir: filepath.Join(root, outbox.Dir)}
		if err := (&beadVerbs{}).writeEscalatedExitOutboxResult(seat, escalatedExitRequest(findings), cleaned, warn); err != nil {
			fmt.Fprintln(warn, escalatedExitNotRecordedWarning(cleaned, err))
		} else if len(cleaned) > 0 && len(onFindingsInOutbox) > 0 && onFindingsInOutbox[0] != nil {
			onFindingsInOutbox[0]()
		}
		return false, nil
	}
	// The findings are cleaned once here for a deferred exit and a submission, so a warning prints once.
	recorded := doneFileFindings(warn, findings)
	// A deferred exit submits nothing, so it records the deferral and skips the submission checks.
	if s == ExitDeferred {
		seat := &seatOutbox{beadID: beadID, dir: filepath.Join(root, outbox.Dir)}
		if err := (&beadVerbs{}).writeDeferredExitOutboxResultWithFindings(seat, recorded, warn); err != nil {
			return false, err
		}
		fmt.Fprintln(warn, "deferred: the result is in the outbox; the daemon applies it when it next reads the outbox, so a bead still showing hooked is expected and neither gt done nor an escalation should be repeated")
		return true, nil
	}
	// Comments written since the seat started stop a submission before any push.
	if err := stopOnNewComments(root, string(data)); err != nil {
		return false, err
	}
	// The seat's acceptance boxes are in its own files, so they are judged before
	// the push: a refusal here pushes nothing and leaves result.json as it was.
	if err := done.RefuseUntickedSeatWork(cwd); err != nil {
		return false, err
	}
	// Uncommitted work is judged before the push too: a refusal pushes nothing
	// and writes nothing, the same as the box check above.
	if err := refuseUncommittedSeatWork(g); err != nil {
		return false, err
	}
	// The added-line limit is read from the TASK.md already read and validated
	// before the push: a malformed limit refuses here, pushing and writing nothing.
	declared, floor, hasLimit, err := fileModeTaskLimit(string(data))
	if err != nil {
		return false, fmt.Errorf("cannot submit: %w", err)
	}
	seat := &seatOutbox{beadID: beadID, dir: filepath.Join(root, outbox.Dir)}
	// SubmitAfterPush runs the push first and the write only after it returns
	// nil, so the branch and base are set before the write reads them: each is
	// read once.
	var branch, base string
	// pushFailed is set when the submission's push fails, including a refused
	// rework that cannot move to a new branch; SubmitAfterPush's deferred writer
	// writes nothing for the base fetch, branch check and branch read refusals.
	var pushFailed error
	// sizeRefusal is the added-line refusal text past the limit, set once
	// the branch is pushed so the submission write routes to the needs-split result.
	var sizeRefusal string
	// A rework seat's TASK.md carries this heading line; prose mentioning it does not.
	rework := taskIsRework(string(data))
	push := func() error {
		// The base is the target the submission names, else the remote's default
		// branch. It is fetched before the push so the submission is against the
		// current target; a failed fetch refuses the push.
		base = target
		if base == "" {
			base = g.RemoteDefaultBranch()
		}
		if err := g.FetchRefspecWithTimeout("origin", "+refs/heads/"+base+":refs/remotes/origin/"+base, git.RemoteQueryTimeout); err != nil {
			return fmt.Errorf("cannot submit: fetching origin/%s before the push: %w", base, err)
		}
		// The branch check reads the branch against the base just fetched; a
		// refusal returns before the push, so nothing is pushed or written.
		if err := check("origin/" + base); err != nil {
			return err
		}
		if err := refuseUnparsedGoFiles(g, "origin/"+base); err != nil {
			return err
		}
		if err := refuseUnboundedTestWaits(g, "origin/"+base); err != nil {
			return err
		}
		if err := refuseNewFailOpenGuards(g); err != nil {
			return err
		}
		if err := refuseUnstampedGuardChange(g); err != nil {
			return err
		}
		// The strip rewrites only origin/<base>..HEAD, so a rework whose earlier
		// commits are already on origin stays a fast-forward. A trailer-carrying
		// commit pushed before (a deferral push) diverges: the push is refused
		// non-fast-forward and RecoverRefusedPush cannot find origin's tip, so the
		// seat defers and rewords the commit by hand. No force push. A strip
		// refusal pushes nothing and writes nothing.
		if err := g.StripAttribution("origin/" + base); err != nil {
			return err
		}
		// A refusal is handed to RecoverRefusedPush, which leases local HEAD over
		// origin only when origin's work is already in local history (a rebase,
		// not real divergence); a rework that still does not recover goes to a new
		// branch, and any other refusal keeps the push error.
		pushed, err := g.CurrentBranch()
		if err != nil {
			return fmt.Errorf("reading the branch to push: %w", err)
		}
		if err := g.Push("origin", pushed, false); err != nil {
			refused := strings.Contains(err.Error(), "non-fast-forward") || strings.Contains(err.Error(), "fetch first")
			err = recoverRefusedPush(g, pushed, base, err)
			if err != nil && refused && rework {
				pushed, err = pushReworkBranch(g, pushed, warn, now, err)
			}
			if err != nil {
				pushFailed = err
				return err
			}
		}
		branch = pushed
		// The added-line check runs after the push, so the sandbox never holds the
		// only copy. A count error returned here writes no result.json; a
		// size refusal is handed to the submission write as the needs-split result.
		sizeRefusal, err = fileModeLineLimit(warn, g, base, declared, floor, hasLimit, rework)
		return err
	}
	// A file-mode seat gets the same stale-base warning as a dolt seat.
	return true, done.SubmitAfterPush(func() error {
		return submitWithStaleBaseWarning(warn, g, push)
	}, func() error {
		head, err := g.Rev("HEAD")
		if err != nil {
			return fmt.Errorf("reading the pushed head: %w", err)
		}
		if sizeRefusal != "" {
			if err := writeNeedsSplitResult(seat, sizeRefusal, branch, done.ShortSHA(head), recorded, warn); err != nil {
				return err
			}
			fmt.Fprintln(warn, "the branch is over twice the limit, so the bead goes back for a split; the result is deferred in the outbox")
			return nil
		}
		sub := outbox.Submission{Branch: branch, Head: head, Target: base, SubmittedAt: now}
		var next []byte
		compose := func(fsys outboxFS) ([]byte, error) {
			err := done.WriteSubmittedResultWithTicks(
				func() ([]byte, error) { return fsys.ReadFile(filepath.Join(seat.dir, outbox.ResultFile)) },
				func(data []byte) error { next = data; return nil },
				seat.beadID, sub, recorded, string(data), warn)
			return next, err
		}
		err = (&beadVerbs{}).writeOutboxFile(seat, "submitting", outbox.ResultFile, compose)
		if err == nil {
			fmt.Fprintln(warn, fileModeSubmittedNote(branch, head))
		}
		return err
	}, func(error) error {
		// Only a push that reached the remote and failed is deferred; a refusal
		// from the base fetch, the branch check or the branch read writes nothing.
		if pushFailed == nil {
			return nil
		}
		return (&beadVerbs{}).writeDeferredOutboxResult(seat, pushFailed)
	})
}

// commentsShownDigestFile sits beside the outbox, which the host's copy leaves.
const commentsShownDigestFile = "comments-shown.digest"

// stopOnNewComments stops a file-mode COMPLETED submission once per
// new-comments section, printing it; its digest beside the outbox keeps the
// same section from stopping a second run. A digest read or write error refuses.
func stopOnNewComments(root, taskText string) error {
	section, ok := taskfile.NewComments(taskText)
	if !ok {
		return nil
	}
	want := fmt.Sprintf("%x", sha256.Sum256([]byte(section)))
	digestPath := filepath.Join(root, filepath.Dir(outbox.Dir), commentsShownDigestFile)
	seen, err := os.ReadFile(digestPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot submit: reading the shown-comments digest: %w", err)
	}
	if err == nil && strings.TrimSpace(string(seen)) == want {
		return nil
	}
	if err := os.WriteFile(digestPath, []byte(want+"\n"), 0o644); err != nil {
		return fmt.Errorf("cannot submit: recording the shown-comments digest: %w", err)
	}
	msg := "cannot submit: comments were written since this seat started and have not been shown:\n\n" + section
	if limit := taskLimitLine(taskText); limit != "" {
		msg += "\n\n" + limit
	}
	return errors.New(msg + "\n\nAct on them, then run gt done again")
}

// taskIsRework reports whether a TASK.md carries the rework heading Assemble
// writes; prose mentioning it does not count.
func taskIsRework(text string) bool {
	return strings.Contains("\n"+text+"\n", "\n## Earlier rejections\n")
}

// taskLimitLine names the added-line limit TASK.md states and the threshold that
// applies: the smaller of twice the larger limit and the town's maximum for a
// first pass, or the rework maximum for a rework. A declared 0 or a TASK.md
// with no limit line says no limit applies, as done.SeatLineLimit runs no check
// for them; any other limit line taskfile.LineLimit cannot read returns "", so
// the stop adds nothing.
func taskLimitLine(taskText string) string {
	lines := strings.Split(taskText, "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[2], "Added-line limit:") {
		return "no added-line limit applies"
	}
	if declared, floor, ok := taskfile.LineLimit(taskText); ok {
		threshold := min(done.RefusalThreshold(declared, floor), taskfile.MaxAddedLines)
		if taskIsRework(taskText) {
			threshold = taskfile.MaxReworkAddedLines
		}
		return fmt.Sprintf("Added-line limit in force: declared %d, floor %d; gt done refuses past %d added lines.", declared, floor, threshold)
	}
	var declared, floor int
	if _, err := fmt.Sscanf(lines[2], "Added-line limit: declared %d, floor %d.", &declared, &floor); err == nil && declared == 0 {
		return "no added-line limit applies"
	}
	return ""
}

// fileModeTaskLimit reads the added-line limit the seat's TASK.md states. A
// TASK.md with no limit line reports hasLimit false; a limit line taskfile.LineLimit
// cannot read, or a negative floor, is refused before the push.
func fileModeTaskLimit(taskText string) (declared, floor int, hasLimit bool, err error) {
	if lines := strings.Split(taskText, "\n"); len(lines) > 2 && strings.HasPrefix(lines[2], "Added-line limit:") {
		d, f, ok := taskfile.LineLimit(taskText)
		if !ok || f < 0 {
			return 0, 0, false, errors.New("the seat's task file states an invalid added-line limit")
		}
		return d, f, true, nil
	}
	return 0, 0, false, nil
}

// errLineLimitCount marks the added-line count itself failing, apart from the size
// refusal done.SeatLineLimit prints, so the caller tells one from the other.
var errLineLimitCount = errors.New("added-line count failed")

// fileModeLineLimit runs the added-line check of a file-mode submission against
// the limit its TASK.md states, counting origin/<base> after the push. No limit
// runs no count. A size refusal printed by done.SeatLineLimit is returned as its
// text with a nil error, so the submission write leaves the needs-split result;
// a count that fails is returned as an error so no result.json is written.
func fileModeLineLimit(warn io.Writer, g doneSeatGit, base string, declared, floor int, hasLimit, rework bool) (string, error) {
	if !hasLimit {
		return "", nil
	}
	var labels []string
	if rework {
		labels = []string{"rework"}
	}
	err := done.SeatLineLimit(warn, func() (int, error) {
		added, err := g.CommittedLinesSince("origin/" + base)
		if err != nil {
			return 0, fmt.Errorf("%w: %w", errLineLimitCount, err)
		}
		return added, nil
	}, declared, floor, labels)
	if errors.Is(err, errLineLimitCount) {
		return "", err
	}
	if err != nil {
		return err.Error(), nil
	}
	return "", nil
}

// writeNeedsSplitResult writes a file-mode seat's needs-split result under
// writeOutboxFile, the same lock and rename as the submitted result, with the
// cleaned findings appended to those held. A failed write is returned.
func writeNeedsSplitResult(seat *seatOutbox, refusal, branch, sha string, findings []string, warn io.Writer) error {
	return (&beadVerbs{}).writeOutboxFile(seat, "deferring", outbox.ResultFile, func(fsys outboxFS) ([]byte, error) {
		var next []byte
		err := done.WriteNeedsSplitResultWithFindings(func() ([]byte, error) {
			return fsys.ReadFile(filepath.Join(seat.dir, outbox.ResultFile))
		}, func(data []byte) error { next = data; return nil }, seat.beadID, refusal, branch, sha, findings, warn)
		return next, err
	})
}

// pushReworkBranch moves a refused rework push to a fresh branch at HEAD, pushes it without force, and resets the old branch to origin's tip.
func pushReworkBranch(g doneSeatGit, old string, warn io.Writer, now time.Time, refused error) (string, error) {
	meta, ok := polecat.ParseBranchName(old)
	originTip, err := g.Rev("origin/" + old)
	if !ok || meta.Polecat == "" || meta.Issue == "" || err != nil {
		return "", refused
	}
	newBranch := polecat.FormatGeneratedBranchName(meta.Polecat, meta.Issue, strconv.FormatInt(now.UnixMilli(), 36))
	if err := g.CheckoutNewBranch(newBranch, "HEAD"); err != nil {
		return "", fmt.Errorf("%w; creating new branch %s: %w", refused, newBranch, err)
	}
	if err := g.ResetBranch(old, originTip); err != nil {
		return "", fmt.Errorf("%w; moving %s back to origin's tip: %w", refused, old, err)
	}
	fmt.Fprintf(warn, "push of %s was refused non-fast-forward; this rework is pushed to new branch %s\n", old, newBranch)
	if err := g.Push("origin", newBranch, false); err != nil {
		return "", fmt.Errorf("%w; pushing new branch %s: %w", refused, newBranch, err)
	}
	return newBranch, nil
}

// recoverRefusedPush returns nil when branch's non-fast-forward refusal was
// recovered; any other error is returned unchanged, and a refusal that does not
// recover keeps the push error and adds the diagnosis or recovery error.
func recoverRefusedPush(g doneSeatGit, branch, base string, pushErr error) error {
	text := pushErr.Error()
	if !strings.Contains(text, "non-fast-forward") && !strings.Contains(text, "fetch first") {
		return pushErr
	}
	recovered, diagnosis, err := g.RecoverRefusedPush(branch, base)
	switch {
	case recovered:
		return nil
	case err != nil:
		return fmt.Errorf("%w (recovery failed: %v)", pushErr, err)
	case diagnosis != "":
		return fmt.Errorf("%w (%s)", pushErr, diagnosis)
	}
	return pushErr
}

// fileModeSubmittedNote is the note a file-mode seat prints once its submission is in the outbox.
func fileModeSubmittedNote(branch, head string) string {
	if len(head) > 8 {
		head = head[:8]
	}
	return fmt.Sprintf("submitted %s at %s to the outbox; the daemon marks the bead ready to land when it next reads the outbox, so a bead still showing hooked is expected and neither gt done nor an escalation should be repeated", branch, head)
}

// doneFileFindings returns the findings a file-mode submission records in
// result.json: each cleaned as sanitizeDoneFinding cleans a dolt finding, then
// marked with doneFindingMarker on its own line, the marker the daemon's
// findings filer reads. A finding empty once cleaned is not recorded and warns
// on w once; the submission is still written.
func doneFileFindings(w io.Writer, findings []string) []string {
	var recorded []string
	for i, raw := range findings {
		text := sanitizeDoneFinding(raw)
		if text == "" {
			style.FprintWarning(w, "--finding %d is empty once control characters are removed; not recorded", i+1)
			continue
		}
		recorded = append(recorded, doneFindingMarker+"\n"+text)
	}
	return recorded
}

// doneCallerDir is the directory gt done acts for. It is refused unless it is
// present in this process: gt done fetches, rebases, gates and pushes there.
// The one exception is a crew submission that names its branch and head while
// its worktree is absent from this process: its facts come from the flags, so
// the caller's directory names the role and the display only, the town comes
// from the process's own directory (done.Options.ProcessDir), and byFlags is
// true. With the
// worktree present the flags are checked against it and the worktree rule
// applies, so the local gate runs. A lone flag, or a flagged call from a
// non-crew session, takes the worktree rule and is refused by done.Run.
func doneCallerDir(branch, head string, getenv func(string) string) (cwd string, byFlags bool, err error) {
	if branch == "" && head == "" {
		cwd, err = callercwd.Require()
		return cwd, false, err
	}
	cwd, err = callercwd.Getwd()
	if err != nil {
		return "", false, err
	}
	if branch != "" && head != "" && done.IsCrewRun(getenv, cwd) {
		present, existsErr := callercwd.Exists()
		if existsErr != nil {
			return "", false, existsErr
		}
		if !present {
			return cwd, true, nil
		}
	}
	cwd, err = callercwd.Require()
	return cwd, false, err
}

// detectDoneAgent is internal/cmd's role detection behind done.Detect. The
// leaf package cannot import cmd (D10), so the CLI layer hands its detection
// down as a function.
func detectDoneAgent(cwd, townRoot string, getenv func(string) string) (done.Agent, string, bool) {
	info, err := getRoleWithContextEnv(cwd, townRoot, getenv)
	if err != nil {
		return done.Agent{}, "", false
	}
	agent := done.Agent{
		Role:     info.Role,
		Rig:      info.Rig,
		Polecat:  info.Polecat,
		TownRoot: townRoot,
		WorkDir:  cwd,
	}
	if info.Role == RoleUnknown {
		// The rig and polecat are still worth refining the seeded identity
		// with; only the log actor is withheld (see resolveDoneAgentIdentity).
		return agent, "", false
	}
	return agent, info.ActorString(), true
}
