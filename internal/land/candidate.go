package land

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/forgejo"
)

// The candidate gate's timings. Each Forgejo call carries its own deadline
// inside the wait window, so a hung instance takes the infra retry instead of
// stalling the landing worker.
const (
	// DefaultCandidatePollInterval is the wait after a status read with no
	// verdict yet.
	DefaultCandidatePollInterval = 3 * time.Second
	// DefaultCandidateErrorPollInterval is the wait after a failed status read:
	// 15 s keeps three consecutive errors riding out about 45 s of a Forgejo
	// hiccup, where the poll interval would ride out 9 s.
	DefaultCandidateErrorPollInterval = 15 * time.Second
	// DefaultCandidateCallTimeout bounds one Forgejo API call.
	DefaultCandidateCallTimeout = 30 * time.Second
	// DefaultCandidateWaitTimeout bounds the whole wait for a verdict: the CI
	// wait. A gate here takes 30 seconds to 3 minutes, so 20 minutes is a hung
	// or lost runner, not slow work. The landing's own deadline has to outlive
	// it (the daemon's landingRigLandTimeout: this wait, plus the om timeout,
	// plus the merge slack), or this window is unreachable.
	DefaultCandidateWaitTimeout = 20 * time.Minute
	// candidateTailBytes is the tail the rework note's excerpt is read from when
	// that tail already names a failure: the note carries the failure the
	// verdict rested on rather than every earlier one.
	candidateTailBytes = 16 * 1024
	// candidateFullLogBytes bounds the one job log read behind a red verdict. It
	// is the log kept for a rejection, and the whole of it is what the note's
	// excerpt falls back to when the tail names no failure: the failure can sit
	// far enough from the end that 16 KiB of passing packages hides it.
	// The bound is a ceiling on the request, not its
	// size: the server returns a shorter log whole, so only a log longer than
	// this transfers this much.
	candidateFullLogBytes = 2 << 20
	// candidateStatusErrorTolerance is how many consecutive status read errors
	// the wait absorbs before it gives up. A read error says nothing about the
	// run, so the count is consecutive and a good read resets it; the wait
	// window still bounds the retry.
	candidateStatusErrorTolerance = 3
)

// ErrCISilence is why the candidate gate reports no verdict: nothing posted
// the required context within the wait window, or the run never finished. It
// is infrastructure — a down or hung runner — never a verdict on the work, so
// it takes the infra backoff rather than a rework (design: "CI silence is an
// infra retry").
var ErrCISilence = errors.New("the candidate gate reported no verdict")

// ErrCIStillRunning is why the gate reports no verdict when its run was still
// running as the window closed: progress, not a dead runner.
var ErrCIStillRunning = errors.New("the candidate gate was still running")

// StillRunningError is a run still going at window close; it wraps ErrCIStillRunning, never ErrCISilence.
type StillRunningError struct {
	SHA     string
	RunID   int64
	Context string
	wait    time.Duration
}

func (e *StillRunningError) Error() string {
	return fmt.Sprintf("%s: run %d on %s was still running when the %s CI wait closed", e.Context, e.RunID, shortSHA(e.SHA), e.wait)
}
func (e *StillRunningError) Unwrap() error { return ErrCIStillRunning }

// GateWorkflow identifies a rig's gate workflow by what CI reports it under:
// the workflow's name and the job whose verdict is the required commit status.
// Both are read from the workflow file, so renaming either is a one-file
// change and cannot silently orphan the branch-protection rule (design open
// question 1).
type GateWorkflow struct {
	// Name is the workflow's `name:` line, the left half of the context.
	Name string
	// Job is the single job's name as Forgejo reports it: its `name:` when it
	// sets one, otherwise its key under `jobs:`.
	Job string
}

// Context is the commit status the gate job reports for a push to a candidate
// branch: "<workflow name> / <job> (push)", e.g. "ci / gate (push)". It is the
// push context, not the PR context a `land/<bead>` PR also gets on its merge
// ref — that one tests a different tree (design, "Where the epic cannot be
// followed exactly").
func (w GateWorkflow) Context() string {
	return fmt.Sprintf("%s / %s (push)", w.Name, w.Job)
}

// GateWorkflowPath is where a rig's gate workflow lives in its tree.
func GateWorkflowPath(workflow string) string {
	return filepath.Join(".forgejo", "workflows", workflow+".yml")
}

// ParseGateWorkflow reads a gate workflow file's identity. The file must name
// the workflow and hold exactly one job: an identity this cannot read is a
// context that cannot be derived, which fails the landing closed rather than
// polling a guess. The job reports under its `name:` when it sets one, so that
// is the half of the context this returns, not the key.
func ParseGateWorkflow(data []byte) (GateWorkflow, error) {
	var doc struct {
		Name string `yaml:"name"`
		Jobs map[string]struct {
			Name string `yaml:"name"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return GateWorkflow{}, fmt.Errorf("parsing the gate workflow: %w", err)
	}
	name := strings.TrimSpace(doc.Name)
	if name == "" {
		return GateWorkflow{}, errors.New("the gate workflow has no name:, so the status context it reports cannot be derived")
	}
	if len(doc.Jobs) != 1 {
		return GateWorkflow{}, fmt.Errorf("the gate workflow has %d jobs, want exactly one: the required context is <name> / <job> (push)", len(doc.Jobs))
	}
	job := ""
	for key, j := range doc.Jobs {
		job = strings.TrimSpace(j.Name)
		if job == "" {
			job = strings.TrimSpace(key)
		}
	}
	if job == "" {
		return GateWorkflow{}, errors.New("the gate workflow's job has no name, so the status context it reports cannot be derived")
	}
	return GateWorkflow{Name: name, Job: job}, nil
}

// LoadGateWorkflow reads the gate workflow from dir's tree: the tree CI is
// about to test, which is the one that owns the context.
func LoadGateWorkflow(dir, workflow string) (GateWorkflow, error) {
	path := GateWorkflowPath(workflow)
	data, err := os.ReadFile(filepath.Join(dir, path)) //nolint:gosec // G304: the tree being gated
	if err != nil {
		return GateWorkflow{}, fmt.Errorf("reading the gate workflow %s: %w", path, err)
	}
	wf, err := ParseGateWorkflow(data)
	if err != nil {
		return GateWorkflow{}, fmt.Errorf("%s: %w", path, err)
	}
	return wf, nil
}

// RepoFromRemoteURL splits a Forgejo remote URL into the repository's owner
// and name: "https://forgejo.example/gastown/gastown.git" is
// ("gastown", "gastown").
func RepoFromRemoteURL(raw string) (owner, repo string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", "", fmt.Errorf("forgejo remote %q: %w", raw, err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", "", fmt.Errorf("forgejo remote %q is not a URL with a scheme and host, so the repository it names cannot be addressed", raw)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[len(parts)-2] == "" || parts[len(parts)-1] == "" {
		return "", "", fmt.Errorf("forgejo remote %q does not name an owner and a repository", raw)
	}
	return parts[len(parts)-2], strings.TrimSuffix(parts[len(parts)-1], ".git"), nil
}

// APIBaseFromRemoteURL is the API root of the instance a Forgejo remote URL
// names: "<scheme>://<host>/api/v1".
func APIBaseFromRemoteURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("forgejo remote %q is not a URL with a scheme and host, so its API root cannot be derived", raw)
	}
	return u.Scheme + "://" + u.Host + "/api/v1", nil
}

// CandidateStatus is the part of the Forgejo client the candidate gate uses:
// the required context's status, the run that posted it, that job's log, and
// the delete of the branch a terminal outcome leaves behind. *forgejo.Client
// implements it; tests pass a fake.
type CandidateStatus interface {
	CombinedStatus(ctx context.Context, owner, repo, ref string) (*forgejo.CombinedStatus, error)
	ListRuns(ctx context.Context, owner, repo string, f forgejo.RunFilter) (*forgejo.RunList, error)
	ListRunJobs(ctx context.Context, owner, repo string, runID int64) ([]forgejo.ActionRunJob, error)
	JobLogsTail(ctx context.Context, owner, repo string, jobID, maxBytes int64) (string, error)
	DeleteBranch(ctx context.Context, owner, repo, branch string) error
}

// CandidateState is what the candidate gate saw on the pushed commit.
type CandidateState int

const (
	// CandidateSilent is no verdict: the required context had not reported, or
	// stayed pending, through the whole wait window. Infrastructure.
	CandidateSilent CandidateState = iota
	// CandidatePassed is the required context reporting success.
	CandidatePassed
	// CandidateFailed is the required context reporting anything but success:
	// the work's, and the polecat's to fix.
	CandidateFailed
)

// CandidateResult is one run of the candidate gate.
type CandidateResult struct {
	State CandidateState
	// Branch and SHA are the candidate the verdict is about: land/<bead> and
	// the merged commit pushed on it.
	Branch string
	SHA    string
	// Pushed is set when this run put the branch on the remote and read it back
	// at SHA. A run that failed before the push, or whose push did not take,
	// leaves it false, and the branch that may already be there is some other
	// landing's to delete.
	Pushed bool
	// Context is the required commit status polled.
	Context string
	// Tail is the failing job's log tail, for CandidateFailed.
	Tail string
	// FailedTests are the tests the gate job log named failing, FailedTestsDropped the count
	// past failedTestsKept, and FailedTestsRead tells named, none_named or log_unreadable.
	FailedTests        []FailedTest
	FailedTestsDropped int
	FailedTestsRead    string
	// GateLog is the job log the gate read, kept on disk for a rejected gate so
	// the rework note's excerpt can be checked against it after the run record
	// is gone. It is the whole log: a log longer than
	// candidateFullLogBytes is kept as its last candidateFullLogBytes bytes
	// behind a first line that says so, the widest read this bead
	// allows. Empty when no log was kept: a gate built
	// with no log directory, an unreadable log, or a write that failed.
	GateLog string
	// RunStatus is the status of the run that tested SHA: for a red context,
	// whether it ran or ended without judging the work; for a silent context
	// whose run was still going, "running". It is "unknown" when no run could
	// be read, so a red verdict never claims a run it did not see.
	RunStatus string
	// contextStatus is the status the required context carried on SHA when
	// state read it, "" when the context had not reported.
	contextStatus forgejo.CommitState
	// Err is why no verdict was reached — the workflow file, the push, the API
	// — or that the wait ended with nothing reported. A result carrying Err is
	// infrastructure whatever State says.
	Err error
}

// Candidate is the rig's gate: the merged tree pushed as w's candidate branch,
// and the rig's Forgejo CI verdict on that commit. *CandidateGate is the
// production one; tests pass a fake. It is required on every Lander.
type Candidate interface {
	// Run pushes head as w's merge candidate from the worktree wt, then returns
	// the gate workflow's verdict on that commit. dir is wt's tree, where the
	// gate workflow is read from.
	Run(ctx context.Context, wt Repo, dir string, w Work, head string) CandidateResult
	// Discard deletes the branch res pushed, for a landing that ends without
	// merging its candidate. Best-effort.
	Discard(ctx context.Context, w Work, res CandidateResult)
}

// CandidateGate pushes a landing's merge candidate as land/<bead> and reads
// the gate workflow's verdict on that commit from Forgejo. It is the gate
// path: the local gate it replaced was removed once every rig was cut over.
type CandidateGate struct {
	// Client is the Forgejo API.
	Client CandidateStatus
	// Owner and Repo name the Forgejo repository the candidate is pushed to.
	Owner, RepoName string
	// Workflow is the gate workflow's file name — config's
	// merge_queue.forgejo.gate_workflow, e.g. "gate" for
	// .forgejo/workflows/gate.yml. The required context and the job whose log a
	// red verdict carries are read from that file, never typed here. Empty
	// means config.DefaultGateWorkflow.
	Workflow string
	// Remote is the git remote the candidate is pushed to; "" means origin.
	// It is a remote name, not merge_queue.forgejo.remote_url: the daemon
	// resolves the configured URL to the remote that carries it and sets this,
	// so a cut-over rig's candidate reaches the CI that gates it.
	Remote string
	// PollInterval, CallTimeout and WaitTimeout bound the poll; a zero means
	// the DefaultCandidate* constant; a set PollInterval covers both waits.
	PollInterval, CallTimeout, WaitTimeout time.Duration
	// waitTimer is the timer the poll waits on; nil means time.After. Tests
	// inject one that returns at once and records each wait.
	waitTimer func(time.Duration) <-chan time.Time
	// windowContext is the context the wait window is made from, given the
	// gate's WaitTimeout; nil means context.WithTimeout. Tests inject one that is
	// already canceled or never expires, so a test that does not assert the
	// window does not depend on the wall clock.
	windowContext func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc)
	// GateLogDir is where a rejected gate's job log is kept, the rig's
	// GateLogDir(townRoot, rig). Empty keeps no log.
	GateLogDir string
	// Now is the clock a kept log is named and dated with; nil means time.Now.
	// It is one clock for both, so retention reads the time the name carries
	// and never a filesystem mtime.
	Now func() time.Time
	// Out, when set, receives one line per poll, so a long wait is visible
	// beside the rest of the landing's output.
	Out io.Writer
	// Recorder, when set, receives one GateRun per gate run with a verdict, pass
	// or red. It never changes the verdict.
	Recorder func(GateRun)
}

const (
	// candidateRunPage bounds the runs listed when a red verdict is looking
	// for the job whose log it carries.
	candidateRunPage = 20
	// candidateRunningPage bounds the running runs a gate record counts.
	candidateRunningPage = 50
	// candidateJobFailure is the job status Forgejo reports for a job that ran
	// and failed, the fallback when the named job is not in the run.
	candidateJobFailure = "failure"
	// candidateRunFailure is the run status Forgejo reports for a run that ran
	// and came back red: the one status that is a verdict on the work.
	candidateRunFailure = "failure"
	// candidateRunCancelled and candidateRunSkipped are the terminal run
	// statuses a run reaches without judging the work. A cancel is what an
	// operator's cancel, a runner restart or a dind recreate leaves behind
	// (verified on Forgejo 16.0.5). The infrastructure signature
	// table carries them (signatures.go).
	candidateRunCancelled = "cancelled" //nolint:misspell // the run status Forgejo reports
	candidateRunSkipped   = "skipped"
	// candidateRunUnknown goes in a result whose red context's run could not be
	// found or read.
	candidateRunUnknown = "unknown"
)

// Run pushes head as w's candidate branch and waits for the gate workflow's
// verdict on it. With w.PendingGate set it first returns that earlier attempt's
// red or still-running error without a push. Otherwise a remote candidate that
// is the same merge, and whose gate passed or is still running, is adopted and
// waited on; any other candidate is pushed over.
func (g *CandidateGate) Run(ctx context.Context, wt Repo, dir string, w Work, head string) CandidateResult {
	res := CandidateResult{Branch: w.Candidate(), SHA: head}
	wf, err := LoadGateWorkflow(dir, g.workflow())
	if err != nil {
		res.Err = err
		return res
	}
	res.Context = wf.Context()
	// A previous attempt may have left a gate still running on PendingGate: read
	// its verdict before pushing, so a red it judged is this landing's and a run
	// still going holds the landing with nothing pushed.
	if w.PendingGate != "" {
		if prior, ok := g.earlier(ctx, wf, w.PendingGate); ok {
			// The verdict is about the earlier attempt's SHA, but it is this
			// landing's candidate branch: the red's log line names it.
			prior.Branch = res.Branch
			g.fillFailedTestFacts(wt, &prior)
			return prior
		}
	}
	// A rebuilt-merge candidate already on the remote is adopted, not pushed over.
	if sha, ok := g.adopt(ctx, wf, w, wt, res.Branch, head); ok {
		res.SHA = sha
	} else if err := g.push(wt, res.Branch, head); err != nil {
		res.Err = err
		return res
	}
	res.Pushed = true
	res = g.wait(ctx, wf, res)
	g.fillFailedTestFacts(wt, &res)
	g.record(ctx, wf, w, res)
	return res
}

// fillFailedTestFacts fills OnBase and FileChanged on a failed result whose
// log names tests, read against the gated commit's first parent. A failed Rev
// or facts read is logged and leaves the facts it could not judge unknown; the
// verdict already decided does not change. A passed, silent or testless result
// reads nothing.
func (g *CandidateGate) fillFailedTestFacts(wt Repo, res *CandidateResult) {
	if res.State != CandidateFailed || len(res.FailedTests) == 0 {
		return
	}
	base, err := wt.Rev(res.SHA + "^")
	if err != nil {
		unknown := slices.Clone(res.FailedTests)
		for i := range unknown {
			unknown[i].OnBase, unknown[i].FileChanged = "unknown", "unknown"
		}
		res.FailedTests = unknown
		g.logf("%s: the base of %s could not be read for the failed test facts: %v", res.Branch, shortSHA(res.SHA), err)
		return
	}
	res.FailedTests, err = failedTestFacts(wt, base, res.SHA, res.FailedTests)
	if err != nil {
		g.logf("%s: the failed test facts on %s could not all be read: %v", res.Branch, shortSHA(res.SHA), err)
	}
}

// record hands the finished gate run to Recorder. The run is the
// one that tested res.SHA; its job log gives the stage times, its timestamps
// give the queue and run seconds, and its first job's first runs_on label gives
// Runner. Passed is res.State, never the log's. A run or
// log that cannot be read is logged and the row is still recorded with what was
// read, so a failed read never drops a finished gate. A run that cannot be read
// has no timestamps, so its queue_s and run_s are -1, unmeasured, never 0: a
// zero would read as a run that started and stopped at once. A failed row copies
// res.FailedTests, FailedTestsDropped and FailedTestsRead, reading an empty
// FailedTestsRead as log_unreadable; a passed row carries none of the three. The
// verdict is already decided and is not touched here.
func (g *CandidateGate) record(parent context.Context, wf GateWorkflow, w Work, res CandidateResult) {
	if g.Recorder == nil || res.Err != nil || res.State == CandidateSilent {
		return
	}
	var row GateRun
	run, err := g.runFor(parent, res.SHA)
	if err != nil {
		g.logf("%s: the run that tested %s could not be read for its gate record: %v", w.BeadID, shortSHA(res.SHA), err)
		row.QueueS, row.RunS = -1, -1
	} else {
		if log, _, err := g.jobLog(parent, wf, run); err != nil {
			g.logf("%s: the gate job log on %s could not be read for its gate record: %v", w.BeadID, shortSHA(res.SHA), err)
		} else {
			row = ParseGateRunLog(log)
		}
		row.RunID = strconv.FormatInt(run.ID, 10)
		row.QueueS = secondsBetween(run.Created, run.Started)
		row.RunS = secondsBetween(run.Started, run.Stopped)
		row.Runner = g.runnerLabel(parent, run.ID)
	}
	row.TS, row.Rig, row.Bead, row.SHA = g.now(), g.RepoName, w.BeadID, res.SHA
	row.RunningRuns = g.runningRuns(parent, w.BeadID, res.SHA)
	// Passed is the verdict's: a failed log read must not record a pass as red.
	row.Passed = res.State == CandidatePassed
	if row.Passed {
		row.FailedCheck = ""
	} else {
		if row.FailedCheck == "" {
			row.FailedCheck = "unknown" // the log named no check or could not be read
		}
		row.FailedTests, row.FailedTestsDropped, row.FailedTestsRead = res.FailedTests, res.FailedTestsDropped, res.FailedTestsRead
		if row.FailedTestsRead == "" {
			row.FailedTestsRead = FailedTestsLogUnreadable // the run could not be read
		}
	}
	g.Recorder(row)
}

// runningRuns counts the repository's running runs for a gate record, at most
// candidateRunningPage. A failed list is -1 and logged; the verdict, already
// decided, does not change.
func (g *CandidateGate) runningRuns(parent context.Context, bead, sha string) int {
	ctx, cancel := context.WithTimeout(parent, g.callTimeout())
	defer cancel()
	runs, err := g.Client.ListRuns(ctx, g.Owner, g.RepoName, forgejo.RunFilter{
		Status: []string{"running"}, Limit: candidateRunningPage,
	})
	if err != nil {
		g.logf("%s: the running runs on %s could not be counted for its gate record: %v", bead, shortSHA(sha), err)
		return -1
	}
	return len(runs.Runs)
}

// secondsBetween is the seconds from one RFC3339 run timestamp to the next: zero
// when either is unset (a run that has not started or stopped reads as the zero
// time) or the end is before the start.
func secondsBetween(from, to string) float64 {
	start, errFrom := time.Parse(time.RFC3339, from)
	end, errTo := time.Parse(time.RFC3339, to)
	if errFrom != nil || errTo != nil {
		return 0
	}
	return stageSeconds(start, end)
}

// Discard deletes the candidate branch res pushed, so a landing that ends red
// or infra does not leave it on the remote for good: only a later attempt's
// force-push would replace it, and a bead that is rejected or abandoned never
// gets one. A result whose run never pushed the branch is left
// alone — a branch already there belongs to whatever put it there. It is
// best-effort: a failed delete is logged and the landing's outcome, already
// decided, does not change.
func (g *CandidateGate) Discard(ctx context.Context, w Work, res CandidateResult) {
	if !res.Pushed {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, g.callTimeout())
	defer cancel()
	if err := g.Client.DeleteBranch(ctx, g.Owner, g.RepoName, res.Branch); err != nil {
		g.logf("%s: could not delete the candidate %s left by the gate: %v", w.BeadID, res.Branch, err)
		return
	}
	g.logf("%s: deleted the candidate %s left by the gate", w.BeadID, res.Branch)
}

// CancelRun cancels gate run runID on the rig's repo; a client without the cancel refuses it.
func (g *CandidateGate) CancelRun(ctx context.Context, runID int64) error {
	c, ok := g.Client.(interface {
		CancelRun(ctx context.Context, owner, repo string, runID int64) error
	})
	if !ok {
		return fmt.Errorf("the gate's Forgejo client cannot cancel run %d", runID)
	}
	return c.CancelRun(ctx, g.Owner, g.RepoName, runID)
}

// adopt returns the remote candidate under branch when it is the rebuilt merge
// and its gate passed or is still running; otherwise it logs why
// (unless the remote has no branch at all) and returns false to push head.
func (g *CandidateGate) adopt(ctx context.Context, wf GateWorkflow, w Work, wt Repo, branch, head string) (string, bool) {
	sha, why := adoptableCandidate(wt, g.remote(), branch, head)
	if sha == "" {
		if why != "no candidate branch on the remote" {
			g.logf("%s: not adopted: %s", w.BeadID, why)
		}
		return "", false
	}
	if why = g.gateReason(ctx, wf, sha); why != "" {
		g.logf("%s: not adopted: %s", w.BeadID, why)
		return "", false
	}
	g.logf("%s: adopted %s: same parents and tree as the rebuilt merge", w.BeadID, shortSHA(sha))
	return sha, true
}

// gateReason is why the candidate at sha must not be adopted, or "" when its
// gate passed or a queued or running run is live. It reads the
// status once, through state, on a scratch result.
func (g *CandidateGate) gateReason(ctx context.Context, wf GateWorkflow, sha string) string {
	res := &CandidateResult{SHA: sha}
	state, err := g.state(ctx, wf, res)
	switch {
	case errors.Is(err, ErrCISilence):
		return "its gate ended on infrastructure (no verdict)"
	case err != nil:
		return fmt.Sprintf("its gate could not be read: %v", err)
	case state == CandidateFailed:
		return "its gate is red"
	case state == CandidatePassed:
		return ""
	}
	if run, err := g.runFor(ctx, sha); err == nil && (run.Status == forgejo.RunStatusRunning || run.Status == forgejo.RunStatusWaiting) {
		return ""
	}
	if res.contextStatus == "" {
		return "its gate never ran"
	}
	return "its gate has no live run"
}

// push force-updates the candidate branch to head and reads it back. The
// branch belongs to the landing bot (land/** is push-whitelisted to it), and
// every retry rebuilds it, so the new tip replaces the old rather than racing
// it. Run skips push when it adopts a remote candidate.
func (g *CandidateGate) push(wt Repo, branch, head string) error {
	remote := g.remote()
	if err := wt.Push(remote, head+":refs/heads/"+branch, true); err != nil {
		return fmt.Errorf("pushing the candidate %s: %w", branch, err)
	}
	tip, err := wt.PushRemoteBranchTip(remote, branch)
	if err != nil {
		return fmt.Errorf("reading the candidate %s back: %w", branch, err)
	}
	if tip != head {
		return fmt.Errorf("the candidate %s is %s after the push, not the pushed %s", branch, shortSHA(tip), shortSHA(head))
	}
	return nil
}

// wait polls the required context until it reports, or the wait window ends
// with nothing reported (silence). A status read that comes back an error is
// not a verdict on the run, so the wait retries it up to
// candidateStatusErrorTolerance times in a row; a status that reported a
// failure is a verdict on the first read.
func (g *CandidateGate) wait(parent context.Context, wf GateWorkflow, res CandidateResult) CandidateResult {
	ctx, cancel := g.waitWindow(parent, g.waitTimeout())
	defer cancel()
	blips := 0
	// unreported counts the consecutive reads with no verdict: the poll line is
	// written on the first and every fifth of them.
	unreported := 0
	for {
		interval := g.pollInterval()
		state, err := g.state(ctx, wf, &res)
		if err != nil {
			if ctx.Err() != nil {
				// The window closed under the read: its error is the window's,
				// not a blip to tolerate.
				return g.waitedOut(parent, wf, res)
			}
			if errors.Is(err, ErrCISilence) {
				// An infrastructure red is a finished run's verdict, not a failed
				// read: the run does not change between reads, so the first read ends the wait.
				res.Err = err
				return res
			}
			unreported = 0
			blips++
			if blips > candidateStatusErrorTolerance {
				res.Err = fmt.Errorf("%d consecutive status reads failed: %w", blips, err)
				return res
			}
			interval = g.errorPollInterval()
			g.logf("%s: reading %s on %s failed (%d of %d tolerated); %v; checking again in %s",
				res.Branch, wf.Context(), shortSHA(res.SHA), blips, candidateStatusErrorTolerance, err, interval)
		} else {
			blips = 0
			switch state {
			case CandidatePassed:
				res.State = CandidatePassed
				return res
			case CandidateFailed:
				// redVerdict read the job log with the signature check; its
				// excerpt for the rework note is already on the result.
				res.State = CandidateFailed
				return res
			}
			unreported++
			if unreported%5 == 1 {
				g.logf("%s: %s has not reported on %s yet; checking again in %s", res.Branch, wf.Context(), shortSHA(res.SHA), interval)
			}
		}
		select {
		case <-g.pollTimer(interval):
		case <-ctx.Done():
			return g.waitedOut(parent, wf, res)
		}
	}
}

// waitedOut is a wait whose window closed: the landing's own error when it was
// canceled, ErrCIStillRunning when the run was still going, else ErrCISilence.
func (g *CandidateGate) waitedOut(parent context.Context, wf GateWorkflow, res CandidateResult) CandidateResult {
	if parent.Err() != nil {
		res.Err = parent.Err()
		return res
	}
	// The window is closed, so the read takes the parent (bounded by callTimeout); only a running run is progress.
	if run, err := g.runFor(parent, res.SHA); err == nil && run.Status == forgejo.RunStatusRunning {
		res.RunStatus = run.Status
		res.Err = &StillRunningError{SHA: res.SHA, RunID: run.ID, Context: wf.Context(), wait: g.waitTimeout()}
		return res
	}
	res.Err = fmt.Errorf("%w: %s reported nothing on %s within %s", ErrCISilence, wf.Context(), shortSHA(res.SHA), g.waitTimeout())
	return res
}

// earlier reads the verdict a gate left on sha after the landing that pushed it
// deleted the candidate branch: a run still going at that landing's window close
// may report after the delete, and its red is otherwise never seen.
// It reads the status once and the run list at most once, and never waits. A
// red the run judged is the work's, and res carries the job log tail. A pending
// or absent status is held only while that run is still running and started
// under two CI windows ago: the earlier attempt's window ended when it left the
// run going, and this landing's is the second, so a run past both is lost, not
// slow. The age counts from Started, since the worker keeps no
// time. A pass is not adopted: the caller's rebuilt merge commit is another
// SHA, and nothing proves the trees equal, so it runs a fresh gate. A read
// error, an infrastructure red (state returns ErrCISilence), a red whose run
// cannot be read, and every other pending or absent form leave no verdict: res
// carries the error when there is one, and the caller gates afresh.
func (g *CandidateGate) earlier(parent context.Context, wf GateWorkflow, sha string) (CandidateResult, bool) {
	res := CandidateResult{SHA: sha, Context: wf.Context()}
	verdict, err := g.state(parent, wf, &res)
	if err != nil {
		res.Err = err
		return res, false
	}
	switch verdict {
	case CandidateFailed:
		if res.RunStatus == candidateRunUnknown {
			res.Err = fmt.Errorf("%w: %s on %s: the run that tested it could not be read, so no infrastructure check applies",
				ErrCISilence, wf.Context(), shortSHA(sha))
			return res, false
		}
		res.State = CandidateFailed
		return res, true
	case CandidatePassed:
		return res, false
	}
	// No verdict yet: hold only a young run still going from the earlier gate.
	run, err := g.runFor(parent, sha)
	if err != nil || run.Status != forgejo.RunStatusRunning {
		return res, false
	}
	started, err := time.Parse(time.RFC3339, run.Started)
	if err != nil || g.now().Sub(started) >= 2*g.waitTimeout() {
		return res, false
	}
	res.Err = &StillRunningError{SHA: sha, RunID: run.ID, Context: wf.Context(), wait: g.waitTimeout()}
	return res, true
}

// state reads the required context's status on the candidate commit. A context
// that has not reported and one still pending are both "no verdict yet": the
// wait window decides when the second becomes silence.
func (g *CandidateGate) state(parent context.Context, wf GateWorkflow, res *CandidateResult) (CandidateState, error) {
	ctx, cancel := context.WithTimeout(parent, g.callTimeout())
	defer cancel()
	combined, err := g.Client.CombinedStatus(ctx, g.Owner, g.RepoName, res.SHA)
	if err != nil {
		return CandidateSilent, fmt.Errorf("reading %s on %s: %w", wf.Context(), shortSHA(res.SHA), err)
	}
	status := combined.StatusFor(wf.Context())
	if status == nil {
		recordStatusWait(ctx, statusWait{Context: wf.Context(), SHA: shortSHA(res.SHA)})
		return CandidateSilent, nil
	}
	res.contextStatus = status.Status
	if status.Status == forgejo.StatePending {
		recordStatusWait(ctx, statusWait{Context: wf.Context(), SHA: shortSHA(res.SHA), Link: status.TargetURL})
		return CandidateSilent, nil
	}
	recordStatusWait(ctx, statusWait{})
	if status.Status == forgejo.StateSuccess {
		return CandidatePassed, nil
	}
	// failure, error, warning, skipped: the context is required, so anything
	// but success is the gate not passing, unless a signature in the
	// infrastructure table claims the red (signatures.go).
	return g.redVerdict(ctx, wf, res, status.Status)
}

// redVerdict reads the run behind a red required context and consults the
// infrastructure signature table (signatures.go). A signature match is
// infrastructure -- the runner or the environment failed before the work was
// judged -- and returns ErrCISilence, so the worker takes the infra backoff
// instead of sending the polecat a rework for a run it did not fail.
// No match leaves the red a verdict on the work,
// and the result carries the job's log for the rework note.
func (g *CandidateGate) redVerdict(ctx context.Context, wf GateWorkflow, res *CandidateResult, contextState forgejo.CommitState) (CandidateState, error) {
	run, err := g.runFor(ctx, res.SHA)
	if err != nil {
		// No run to read: the red stands, and the result records that the run
		// behind it is unknown rather than reporting a failure it never saw.
		res.RunStatus = candidateRunUnknown
		g.logf("%s is %s on %s and the run that tested it could not be read: %v; the red stands", wf.Context(), contextState, shortSHA(res.SHA), err)
		return CandidateFailed, nil
	}
	res.RunStatus = run.Status
	facts := gateFacts{RunStatus: run.Status}
	log, whole, logErr := g.jobLog(ctx, wf, run)
	if logErr != nil {
		// No log to read: the status-only signatures still apply, and the red
		// stands without a note when none matches.
		res.FailedTestsRead = FailedTestsLogUnreadable
		g.logf("%s: the gate job log on %s could not be read: %v", wf.Context(), shortSHA(res.SHA), logErr)
	} else {
		facts.Log, facts.LogWhole = log, whole
		res.FailedTests, res.FailedTestsDropped, res.FailedTestsRead = failedTestsFromLog(log)
	}
	if sig, ok := matchInfraSignature(facts); ok {
		return CandidateSilent, fmt.Errorf("%w: %s is %s on %s; the run is %s: %s",
			ErrCISilence, wf.Context(), contextState, shortSHA(res.SHA), run.Status, sig.name)
	}
	if logErr == nil {
		res.Tail = firstFailureTail(log, gateTailLines)
		g.keepGateLog(res, log, whole)
	}
	return CandidateFailed, nil
}

// keepGateLog keeps the job log the red verdict was read from and records where
// the note names it. A log the read cut short (not whole) opens with
// a marker line naming its bytes. A write that fails is logged and
// leaves the rejection and its excerpt as they are, so a full disk costs the
// log, never the verdict.
func (g *CandidateGate) keepGateLog(res *CandidateResult, log string, whole bool) {
	if g.GateLogDir == "" {
		return
	}
	if !whole {
		log = fmt.Sprintf("gate log: truncated, the last %d bytes of the job log follow; its head is not kept\n", len(log)) + log
	}
	path, err := keepGateLog(gateLogFS{}, g.GateLogDir, res.SHA, log, g.now())
	if err != nil {
		g.logf("%s: keeping the gate job log on %s failed: %v", res.Context, shortSHA(res.SHA), err)
	}
	if path != "" {
		res.GateLog = path
	}
}

// runFor is the run that tested sha: the one whose job log carries a red
// verdict, and whose status says whether that verdict was ever reached.
func (g *CandidateGate) runFor(parent context.Context, sha string) (forgejo.ActionRun, error) {
	ctx, cancel := context.WithTimeout(parent, g.callTimeout())
	defer cancel()
	runs, err := g.Client.ListRuns(ctx, g.Owner, g.RepoName, forgejo.RunFilter{
		Event: []string{"push"}, HeadSHA: sha, Limit: candidateRunPage,
	})
	if err != nil {
		return forgejo.ActionRun{}, err
	}
	for _, run := range runs.Runs {
		if run.CommitSHA == sha {
			return run, nil
		}
	}
	return forgejo.ActionRun{}, fmt.Errorf("no workflow run tested %s", shortSHA(sha))
}

// CandidateRun is what the candidate gate read about the run for a commit: its
// status, when a runner started it (zero while it waits), and the runner label
// its first job asks for.
type CandidateRun struct {
	Status  string
	Started time.Time
	Runner  string
}

// CandidateRun reads the run for sha: its status, its Started time (zero when
// unset or unparsable) and the first runs_on label of its first job. A failed
// job read or a missing or empty label leaves Runner "unknown" and is no
// error; a failed run read is the error.
func (g *CandidateGate) CandidateRun(parent context.Context, sha string) (CandidateRun, error) {
	run, err := g.runFor(parent, sha)
	if err != nil {
		return CandidateRun{}, err
	}
	out := CandidateRun{Status: run.Status, Runner: g.runnerLabel(parent, run.ID)}
	if started, err := time.Parse(time.RFC3339, run.Started); err == nil {
		out.Started = started
	}
	return out, nil
}

// runnerLabel is the first runs_on label of the run's first job, or
// candidateRunUnknown when the job read fails or the label is missing or empty.
func (g *CandidateGate) runnerLabel(parent context.Context, runID int64) string {
	ctx, cancel := context.WithTimeout(parent, g.callTimeout())
	defer cancel()
	jobs, err := g.Client.ListRunJobs(ctx, g.Owner, g.RepoName, runID)
	if err != nil || len(jobs) == 0 || len(jobs[0].RunsOn) == 0 || jobs[0].RunsOn[0] == "" {
		return candidateRunUnknown
	}
	return jobs[0].RunsOn[0]
}

// jobLog reads the gate job's log in run, bounded at candidateFullLogBytes: the
// whole log the gate keeps for a rejection, and the source of the rework note's
// excerpt. It also returns whether the read reached the log's start (the server
// returned fewer bytes than the cap), so the head -- where the runner prints a
// step marker -- is in hand. One read serves both: a kept log wider than the one
// the verdict was read from would cost a second Forgejo request on every red.
// It is also the cheapest read that holds the
// whole log: the old tail-then-widen pair could spend two requests where this
// spends one, and a log under the cap is returned at its own length.
func (g *CandidateGate) jobLog(parent context.Context, wf GateWorkflow, run forgejo.ActionRun) (string, bool, error) {
	ctx, cancel := context.WithTimeout(parent, g.callTimeout())
	defer cancel()
	jobID, err := g.gateJobID(ctx, wf, run)
	if err != nil {
		return "", false, err
	}
	log, err := g.Client.JobLogsTail(ctx, g.Owner, g.RepoName, jobID, candidateFullLogBytes)
	if err != nil {
		return "", false, err
	}
	return log, len(log) < candidateFullLogBytes, nil
}

// excerptSource is the text failureExcerpt reads: the capped tail when that tail
// already names a failing test, so the note carries the failure the verdict
// rested on and not the earlier ones, and the whole log when the tail names
// none, so a failure far enough from the end is still named. A
// tail holding only the summary lines every red ends with -- the gate's FAILED
// line, make's Error line, the build-failed marker -- names no failing test, so
// it is not a source: the cause sits above it.
func excerptSource(log string) string {
	if len(log) <= candidateTailBytes {
		return log
	}
	tail := log[len(log)-candidateTailBytes:]
	if logHasTestFailure(tail) {
		return tail
	}
	return log
}

// gateJobID is the job in run whose log the gate reads: the one named wf.Job,
// else the first failed job.
func (g *CandidateGate) gateJobID(ctx context.Context, wf GateWorkflow, run forgejo.ActionRun) (int64, error) {
	jobs, err := g.Client.ListRunJobs(ctx, g.Owner, g.RepoName, run.ID)
	if err != nil {
		return 0, err
	}
	for _, job := range jobs {
		if job.Name == wf.Job {
			return job.ID, nil
		}
	}
	for _, job := range jobs {
		if job.Status == candidateJobFailure {
			return job.ID, nil
		}
	}
	return 0, fmt.Errorf("run %d has no job %q and no failed job", run.ID, wf.Job)
}

// Packages reads the per-package ok or FAIL lines of the gate job's log for
// res's commit, up to the full-log cap. It is read only: no verdict depends on
// it. dir is the gated tree, where the gate workflow is read from.
func (g *CandidateGate) Packages(parent context.Context, dir string, res CandidateResult) ([]PackageResult, error) {
	wf, err := LoadGateWorkflow(dir, g.workflow())
	if err != nil {
		return nil, err
	}
	run, err := g.runFor(parent, res.SHA)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, g.callTimeout())
	defer cancel()
	jobID, err := g.gateJobID(ctx, wf, run)
	if err != nil {
		return nil, err
	}
	log, err := g.Client.JobLogsTail(ctx, g.Owner, g.RepoName, jobID, candidateFullLogBytes)
	if err != nil {
		return nil, err
	}
	return parseGoTestOutput(log), nil
}

// failureExcerpt is the rework note's excerpt of a gate job log: the failure
// itself, wherever it sits in the log, not just the last lines. Every failure
// marker keeps the output printed with it -- for a "--- FAIL" line, the lines
// the test printed under it up to the next block -- plus a few lines of
// context, de-duplicated and in log order. A log with no marker at all falls
// back to its last lines. The excerpt is at most budget lines, each with the
// Forgejo timestamp prefix stripped.
func failureExcerpt(log string, budget int) string {
	lines := logLines(log)
	if len(lines) == 0 || budget <= 0 {
		return ""
	}
	kept := failureLines(lines)
	if len(kept) == 0 {
		return lastLines(strings.Join(lines, "\n")+"\n", budget)
	}
	kept = trimToBudget(kept, budget)
	out := make([]string, len(kept))
	for i, at := range kept {
		out[i] = lines[at]
	}
	return strings.Join(out, "\n") + "\n"
}

// logHasTestFailure reports whether a job log names a failing test or a
// unit-tier rule report: a marker whose own line says what failed. A log ending
// only in the summary lines every red ends with -- make's Error line, the
// build-failed marker -- names no failing test, so it cannot stand as the
// excerpt's source.
func logHasTestFailure(log string) bool {
	for _, line := range logLines(log) {
		if isTestFailureMarker(line) {
			return true
		}
	}
	return false
}

// isTestFailureMarker reports whether line is the first line of a failure that
// names a test, a rule or a finding: the markers a capped tail must hold to be
// read as the excerpt's source. The gate's verdict is not one: it names no
// failure by itself, and counting it would let a tail holding only the summary
// lines stand as the source.
func isTestFailureMarker(line string) bool {
	return failedTestRE.MatchString(line) || failLineRE.MatchString(line) ||
		panicLineRE.MatchString(line) || ruleReportRE.MatchString(line) ||
		shellFailRowRE.MatchString(line) || stalePinRE.MatchString(line) ||
		fileLineRE.MatchString(line)
}

// shellFailRowRE is the row a shell test prints when it fails: "FAIL: <name>"
// after optional leading spaces, as the tier-sweep shell tests do.
// A "PASS:" row, a "FAILED" summary and prose that only contains FAIL do not
// match.
var shellFailRowRE = regexp.MustCompile(`^ *FAIL: `)

// stalePinRE is the pin check's "STALE: sha256-<arch> is ..." line, which names
// the digest a rework copies. STALE after other text does not match.
var stalePinRE = regexp.MustCompile(`^STALE: `)

// fileLineRE matches a finding's own line: a path with a file extension, a
// line number and an optional column, as golangci-lint, go vet and a compile
// error print. Anchored at the line's first character, the indented output a
// test prints inside its --- FAIL block is no marker.
var fileLineRE = regexp.MustCompile(`^[A-Za-z0-9_./-]+\.[A-Za-z0-9_]+:[0-9]+(?::[0-9]+)?:`)

// gateFailedRE matches the gate's verdict, its log's last line, whose stage
// report ends above it in lines that may name no file and line.
var gateFailedRE = regexp.MustCompile(`^gate: FAILED at `)

// gateFailedLines is how many lines above the verdict the excerpt keeps.
const gateFailedLines = 15

// failureLines is the excerpt's line indices: every failure marker with the
// range it carries, de-duplicated and in log order.
func failureLines(lines []string) []int {
	keep := map[int]bool{}
	for i, line := range lines {
		if !isFailureMarker(line) {
			continue
		}
		lo, hi := failureSpan(lines, i)
		for j := lo; j <= hi; j++ {
			keep[j] = true
		}
	}
	if len(keep) == 0 {
		return nil
	}
	idx := make([]int, 0, len(keep))
	for i := range keep {
		idx = append(idx, i)
	}
	slices.Sort(idx)
	return idx
}

// failureSpan is the line range one failure marker carries. A "--- FAIL" block
// runs to the next block boundary, so the test's own output comes with it; a
// unit-tier rule report runs to its closing rule line, so the entries it names
// come with it; the gate's verdict takes the report above it, back no further
// than the failure block or report before it; any other marker takes
// failureContextLines either side of itself.
func failureSpan(lines []string, at int) (int, int) {
	lo := max(at-failureContextLines, 0)
	if ruleReportRE.MatchString(lines[at]) {
		return lo, ruleReportEnd(lines, at)
	}
	if gateFailedRE.MatchString(lines[at]) {
		lo := max(at-gateFailedLines, 0)
		if end, ok := precedingBlockEnd(lines, at); ok {
			lo = max(lo, min(end+1, at))
		}
		return lo, at
	}
	if !failedTestRE.MatchString(lines[at]) {
		return lo, min(at+failureContextLines, len(lines)-1)
	}
	hi := at
	for hi+1 < len(lines) && !startsLogBlock(lines[hi+1]) {
		hi++
	}
	return lo, hi
}

// precedingBlockEnd is where the nearest "--- FAIL" block or unit-tier rule
// report before at ends. The verdict's window starts after it, so an earlier
// failure's block is neither repeated nor cut, and the report the verdict
// closes keeps its whole run. A single-line marker -- a finding, a
// "FAIL" package line -- names one line and does not shorten the window.
func precedingBlockEnd(lines []string, at int) (int, bool) {
	for i := at - 1; i >= 0; i-- {
		if ruleReportRE.MatchString(lines[i]) {
			return ruleReportEnd(lines, i), true
		}
		if failedTestRE.MatchString(lines[i]) {
			hi := i
			for hi+1 < len(lines) && !startsLogBlock(lines[hi+1]) {
				hi++
			}
			return hi, true
		}
	}
	return 0, false
}

// ruleReportEnd is the line a rule report ends on: the rule line that closes
// it, or the log's last line when the log was cut before the report closed.
func ruleReportEnd(lines []string, at int) int {
	for i := at + 1; i < len(lines); i++ {
		if ruleLineRE.MatchString(lines[i]) {
			return i
		}
	}
	return len(lines) - 1
}

// startsLogBlock reports whether line begins a fresh go test or make block,
// where a "--- FAIL" block's output ends.
func startsLogBlock(line string) bool {
	return failedTestRE.MatchString(line) || failLineRE.MatchString(line) ||
		packageDoneRE.MatchString(line) || panicLineRE.MatchString(line) ||
		makeErrorRE.MatchString(line) || strings.HasPrefix(line, "=== ") ||
		strings.Contains(line, buildFailedMarker)
}

// trimToBudget brings an over-long excerpt back to budget lines, keeping the
// earliest failures: it drops the last run of kept lines whole (a later
// failure is usually the earlier one's cascade), and a single run still over
// budget keeps its head, where the failure and the output under it are.
func trimToBudget(idx []int, budget int) []int {
	for len(idx) > budget {
		if start := lastRunStart(idx); start > 0 {
			idx = idx[:start]
			continue
		}
		return idx[:budget]
	}
	return idx
}

// lastRunStart is where the last contiguous run of idx begins. An excerpt of
// one failure block plus the closing make error is two runs; the gap between
// them is the log the excerpt left out.
func lastRunStart(idx []int) int {
	start := len(idx) - 1
	for start > 0 && idx[start-1]+1 == idx[start] {
		start--
	}
	return start
}

// The markers that say a gate log went red: a "--- FAIL" per test and a "FAIL"
// per package (go test, or "[build failed]" on the package line when the build
// never ran), a bare "panic:" (a panicking test prints no "--- FAIL" line),
// make's closing "*** ... Error N", and a unit-tier rule report.
var (
	failLineRE    = regexp.MustCompile(`^FAIL\b`)
	packageDoneRE = regexp.MustCompile(`^(ok|PASS|SKIP)\b`)
	panicLineRE   = regexp.MustCompile(`^panic: `)
	makeErrorRE   = regexp.MustCompile(`^make(\[\d+\])?: \*\*\*.*Error \d+`)
)

// The tier-rule reports internal/testutil/unittier and internal/testutil's
// TestMain helpers print, and the rule line they put above and below
// themselves. A package that breaks a tier rule prints no failing test, only
// the report, so without these markers a rule-only red showed none of its
// reason in the note.
var (
	ruleReportRE = regexp.MustCompile(`^(SUBPROCESS TRIPWIRE|GOROUTINE LEAK|HERMETIC TRIPWIRE|DOLT CATALOG GUARD): `)
	ruleLineRE   = regexp.MustCompile(`^={72}$`)
)

// buildFailedMarker is what go test writes on the package line of a package
// that never compiled.
const buildFailedMarker = "[build failed]"

// failureContextLines is how much context either side of a marker the excerpt
// keeps without one: enough to see what the gate was doing when it stopped.
const failureContextLines = 2

// isFailureMarker reports whether line is a failure's own first line. A rule
// line is not one by itself: it carries no word of what failed, and the report
// header that does carries the rule line through failureSpan. Reading a bare
// rule line as a failure would stop the note reading the whole log when a tail
// is cut inside a report, leaving the note with the report's guidance text and
// none of its reason. A shell test's "   FAIL: <name>" row is one by
// itself: it names the failing row, so the excerpt keeps it even when no go
// test or make line sits near it. A finding's "path:line:col:" line
// is one too, and so is the gate's verdict, whose span carries the report above
// it.
func isFailureMarker(line string) bool {
	return failedTestRE.MatchString(line) || failLineRE.MatchString(line) ||
		panicLineRE.MatchString(line) || makeErrorRE.MatchString(line) ||
		ruleReportRE.MatchString(line) || shellFailRowRE.MatchString(line) ||
		stalePinRE.MatchString(line) || fileLineRE.MatchString(line) ||
		gateFailedRE.MatchString(line) || strings.Contains(line, buildFailedMarker)
}

// forgejoTimestampRE is the timestamp Forgejo prefixes every line of a job log
// with.
var forgejoTimestampRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z `)

// logLines splits a job log into lines with the per-line timestamp stripped.
func logLines(log string) []string {
	log = strings.TrimRight(log, "\n")
	if strings.TrimSpace(log) == "" {
		return nil
	}
	lines := strings.Split(log, "\n")
	for i, line := range lines {
		lines[i] = forgejoTimestampRE.ReplaceAllString(line, "")
	}
	return lines
}

// VerifyReported reports whether the required context has reported on a
// commit this rig landed, the startup check that catches a renamed workflow or
// job before a landing waits on a context that never arrives (design open
// question 1).
func (g *CandidateGate) VerifyReported(parent context.Context, commit, statusContext string) error {
	ctx, cancel := context.WithTimeout(parent, g.callTimeout())
	defer cancel()
	combined, err := g.Client.CombinedStatus(ctx, g.Owner, g.RepoName, commit)
	if err != nil {
		return fmt.Errorf("reading statuses on %s: %w", shortSHA(commit), err)
	}
	if combined.StatusFor(statusContext) == nil {
		return fmt.Errorf("no %s status has reported on %s; the workflow or its job may have been renamed", statusContext, shortSHA(commit))
	}
	return nil
}

func (g *CandidateGate) workflow() string {
	if g.Workflow == "" {
		return config.DefaultGateWorkflow
	}
	return g.Workflow
}

func (g *CandidateGate) remote() string {
	if g.Remote == "" {
		return "origin"
	}
	return g.Remote
}

// now is the clock a kept log is named and dated with.
func (g *CandidateGate) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func (g *CandidateGate) pollInterval() time.Duration {
	return nonZero(g.PollInterval, DefaultCandidatePollInterval)
}

// errorPollInterval is the wait after a failed status read.
func (g *CandidateGate) errorPollInterval() time.Duration {
	return nonZero(g.PollInterval, DefaultCandidateErrorPollInterval)
}

// pollTimer is the timer the poll waits on; a nil waitTimer is a real one.
func (g *CandidateGate) pollTimer(d time.Duration) <-chan time.Time {
	if g.waitTimer != nil {
		return g.waitTimer(d)
	}
	return time.After(d)
}

// waitWindow is the context the wait runs under: the windowContext seam when it
// is set, else a real deadline of d.
func (g *CandidateGate) waitWindow(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if g.windowContext != nil {
		return g.windowContext(parent, d)
	}
	return context.WithTimeout(parent, d)
}

func (g *CandidateGate) callTimeout() time.Duration {
	return nonZero(g.CallTimeout, DefaultCandidateCallTimeout)
}

func (g *CandidateGate) waitTimeout() time.Duration {
	return nonZero(g.WaitTimeout, DefaultCandidateWaitTimeout)
}

func (g *CandidateGate) logf(format string, args ...any) {
	if g.Out != nil {
		_, _ = fmt.Fprintf(g.Out, "[land] "+format+"\n", args...)
	}
}

func nonZero(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}
