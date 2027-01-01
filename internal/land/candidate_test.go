package land

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/internal/forgejo"
)

// gateWorkflowYAML is a gate workflow as slice 10 writes it: the workflow is
// named ci and holds one job, gate, which is what makes the required context
// "ci / gate (push)".
const gateWorkflowYAML = `name: ci
on:
  push:
    branches: [land/**]
jobs:
  gate:
    runs-on: forgejo-runner
    steps:
      - run: make gate
`

// writeGateWorkflow puts the gate workflow in a fresh tree and returns the
// directory, standing in for the candidate worktree the gate is read from.
func writeGateWorkflow(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, GateWorkflowPath("gate"))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// fakeForgejo answers the candidate gate's Forgejo calls from canned data.
// statuses gives one whole status per poll and the last one repeats, so a test
// drives pending -> success without a second clock. runs carries each run's
// status, so a test says whether the run behind a red context ran, was
// cancelled, or was never there.
type fakeForgejo struct {
	mu       sync.Mutex
	statuses []forgejo.CommitStatus
	// byRef, when set, answers one status per ref instead of the poll sequence.
	byRef      map[string]forgejo.CommitStatus
	polls      int
	runs       []forgejo.ActionRun
	runsErr    error
	running    []forgejo.ActionRun
	runningErr error
	jobs       []forgejo.ActionRunJob
	jobsErr    error
	log        string
	// limits is the maxBytes of every log fetch, in order: what the gate asked
	// the server for.
	limits []int64
	// deleted is the branch of every DeleteBranch call, in order.
	deleted   []string
	deleteErr error
	err       error
	logErr    error
	// statusErrs is the error of the first len(statusErrs) status reads, in
	// order; reads past it fall back to err. It stands in for a Forgejo that
	// blips a few times before it answers.
	statusErrs []error
}

func (f *fakeForgejo) CombinedStatus(_ context.Context, _, _, ref string) (*forgejo.CombinedStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polls++
	if len(f.statusErrs) > 0 {
		err := f.statusErrs[0]
		f.statusErrs = f.statusErrs[1:]
		return nil, err
	}
	if f.err != nil {
		return nil, f.err
	}
	combined := &forgejo.CombinedStatus{}
	if f.byRef != nil {
		if st, ok := f.byRef[ref]; ok {
			combined.Statuses = []forgejo.CommitStatus{st}
		}
		return combined, nil
	}
	if len(f.statuses) > 0 {
		i := min(f.polls, len(f.statuses)) - 1
		combined.Statuses = []forgejo.CommitStatus{f.statuses[i]}
	}
	return combined, nil
}

func (f *fakeForgejo) ListRuns(_ context.Context, _, _ string, filter forgejo.RunFilter) (*forgejo.RunList, error) {
	if slices.Contains(filter.Status, "running") {
		if f.runningErr != nil {
			return nil, f.runningErr
		}
		return &forgejo.RunList{Runs: f.running}, nil
	}
	if f.runsErr != nil {
		return nil, f.runsErr
	}
	return &forgejo.RunList{Runs: f.runs}, nil
}

func (f *fakeForgejo) ListRunJobs(context.Context, string, string, int64) ([]forgejo.ActionRunJob, error) {
	return f.jobs, f.jobsErr
}

// JobLogsTail is the server's read of a job log's last maxBytes bytes.
func (f *fakeForgejo) JobLogsTail(_ context.Context, _, _ string, _ int64, maxBytes int64) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limits = append(f.limits, maxBytes)
	if f.logErr != nil {
		return "", f.logErr
	}
	if int64(len(f.log)) <= maxBytes {
		return f.log, nil
	}
	return f.log[int64(len(f.log))-maxBytes:], nil
}

func (f *fakeForgejo) DeleteBranch(_ context.Context, _, _, branch string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, branch)
	return f.deleteErr
}

func status(state forgejo.CommitState, context string) forgejo.CommitStatus {
	return forgejo.CommitStatus{Status: state, Context: context}
}

// fastGatePollBudget caps the status reads a fastGate makes. The reads of a
// silenceGate wait stay under it: its 200 ms window allows about 200 polls at
// the 1 ms poll interval.
const fastGatePollBudget = 300

// errFastGatePollBudget is the status read error past fastGatePollBudget.
var errFastGatePollBudget = errors.New("fastGate poll budget spent: the status never reported")

// budgetedStatus counts the status reads of one fastGate wait. fastGate's
// window never closes, so a status that stays pending would poll without end;
// past the budget every read fails, and the wait's tolerance ends it with
// that error.
type budgetedStatus struct {
	CandidateStatus
	reads atomic.Int64
}

func (b *budgetedStatus) CombinedStatus(ctx context.Context, owner, repo, ref string) (*forgejo.CombinedStatus, error) {
	if b.reads.Add(1) > fastGatePollBudget {
		return nil, errFastGatePollBudget
	}
	return b.CandidateStatus.CombinedStatus(ctx, owner, repo, ref)
}

// fastGate polls every millisecond and waits for nothing: its window never
// closes on its own, so a wait ends on a status verdict, a read error or the
// tolerance, and a status that stays pending ends on the read budget (which
// reads as a read error). A test that asserts the silence timeout uses
// silenceGate.
func fastGate(client CandidateStatus) *CandidateGate {
	return &CandidateGate{
		Client: &budgetedStatus{CandidateStatus: client}, Owner: "gastown", RepoName: "gastown", Workflow: "gate",
		PollInterval: time.Millisecond, CallTimeout: time.Second,
		windowContext: func(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
			return context.WithCancel(parent)
		},
	}
}

// silenceGate is fastGate with the real 200 ms wait window and no seam. Only a
// test that asserts the window closing (ErrCISilence as the expected ending)
// may use it: it waits the window out by design, so the window must stay short.
func silenceGate(client CandidateStatus) *CandidateGate {
	gate := fastGate(client)
	gate.windowContext = nil
	gate.WaitTimeout = 200 * time.Millisecond
	return gate
}

func TestWorkCandidate(t *testing.T) {
	t.Parallel()
	if got := (Work{BeadID: "gt-abc"}).Candidate(); got != "land/gt-abc" {
		t.Errorf("Candidate() = %q, want land/gt-abc", got)
	}
	if got := (Work{BeadID: "gt-abc", CandidateBranch: "land/other"}).Candidate(); got != "land/other" {
		t.Errorf("Candidate() = %q, want the field to win", got)
	}
}

func TestParseGateWorkflow(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		body    string
		want    string
		wantErr string
	}{
		{name: "slice 10's gate workflow", body: gateWorkflowYAML, want: "ci / gate (push)"},
		{name: "missing name", body: "jobs:\n  gate:\n    runs-on: x\n", wantErr: "no name:"},
		{name: "two jobs", body: "name: ci\njobs:\n  gate:\n    runs-on: x\n  other:\n    runs-on: x\n", wantErr: "2 jobs"},
		{name: "no jobs", body: "name: ci\n", wantErr: "0 jobs"},
		{name: "unparsable", body: "name: [\n", wantErr: "parsing the gate workflow"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wf, err := ParseGateWorkflow([]byte(tt.body))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseGateWorkflow: %v", err)
			}
			if got := wf.Context(); got != tt.want {
				t.Fatalf("Context() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestParseGateWorkflowUsesJobNameContext holds the context to what Forgejo
// reports: a job that sets name: posts "<workflow> / <name> (push)", not its
// key, so waiting on the key waits out the window and reads as CI silence.
func TestParseGateWorkflowUsesJobNameContext(t *testing.T) {
	t.Parallel()
	wf, err := ParseGateWorkflow([]byte("name: ci\njobs:\n  gate:\n    name: Merge gate\n    runs-on: x\n"))
	if err != nil {
		t.Fatalf("ParseGateWorkflow: %v", err)
	}
	if got, want := wf.Context(), "ci / Merge gate (push)"; got != want {
		t.Fatalf("Context() = %q, want %q", got, want)
	}
}

// TestGateWorkflowContext pins this repo's committed
// gate workflow to the contract the candidate gate derives from it. The file
// is the single source of the required context "ci / gate (push)". The job
// reports under its `name:` when it sets one, else its key, so this fails if the
// workflow name, the job key or a job `name:` moves without the branch-protection rule moving too, the landing
// waits on a context nobody posts and every candidate goes silently red.
func TestGateWorkflowContext(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	wf, err := LoadGateWorkflow(root, "gate")
	if err != nil {
		t.Fatalf("this repo's gate workflow: %v", err)
	}
	if wf.Name != "ci" || wf.Job != "gate" {
		t.Fatalf("gate workflow = %+v, want the ci workflow's gate job", wf)
	}
	if got := wf.Context(); got != "ci / gate (push)" {
		t.Fatalf("Context() = %q, want %q", got, "ci / gate (push)")
	}
}

// TestGastownGateWorkflowRunsTheMergeQueueGate holds the workflow to the
// targets the rig's merge_queue.gate names, so the local gate and the CI job
// cannot drift into testing different things (design: "the same targets").
// lint-tools runs first because the runner image carries no lint tools: without
// it the gate's lint stage is red with "golangci-lint missing".
func TestGastownGateWorkflowRunsTheMergeQueueGate(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, GateWorkflowPath("gate")))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Jobs map[string]struct {
			Steps []struct {
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parsing this repo's gate workflow: %v", err)
	}
	// The make invocations are the targets this test is about; the job's
	// fetch step runs git, not the gate.
	var runs []string
	for _, step := range doc.Jobs["gate"].Steps {
		if strings.HasPrefix(step.Run, "make ") {
			runs = append(runs, step.Run)
		}
	}
	if want := []string{"make lint-tools", "make gate"}; !slices.Equal(runs, want) {
		t.Fatalf("gate job runs %q, want exactly %q in that order — the lint tools, then gastown's merge_queue.gate", runs, want)
	}
	wf, err := ParseGateWorkflow(data)
	if err != nil {
		t.Fatalf("this repo's gate workflow: %v", err)
	}
	if got := wf.Context(); got != "ci / gate (push)" {
		t.Fatalf("Context() = %q, want %q", got, "ci / gate (push)")
	}
}

func TestRepoFromRemoteURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		url        string
		owner, rep string
		wantErr    bool
	}{
		{url: "https://forgejo.example/gastown/gastown", owner: "gastown", rep: "gastown"},
		{url: "https://forgejo.example/gastown/gastown.git", owner: "gastown", rep: "gastown"},
		{url: "http://127.0.0.1:3000/owner/gastown.git/", owner: "owner", rep: "gastown"},
		{url: "git@forgejo.example:gastown/gastown.git", wantErr: true},
		{url: "https://forgejo.example/gastown", wantErr: true},
		{url: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			t.Parallel()
			owner, repo, err := RepoFromRemoteURL(tt.url)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("RepoFromRemoteURL(%q) = %q/%q, want an error", tt.url, owner, repo)
				}
				return
			}
			if err != nil {
				t.Fatalf("RepoFromRemoteURL(%q): %v", tt.url, err)
			}
			if owner != tt.owner || repo != tt.rep {
				t.Fatalf("RepoFromRemoteURL(%q) = %q/%q, want %q/%q", tt.url, owner, repo, tt.owner, tt.rep)
			}
		})
	}
}

func TestAPIBaseFromRemoteURL(t *testing.T) {
	t.Parallel()
	got, err := APIBaseFromRemoteURL("https://forgejo.example/gastown/gastown.git")
	if err != nil || got != "https://forgejo.example/api/v1" {
		t.Fatalf("APIBaseFromRemoteURL = %q, %v; want https://forgejo.example/api/v1", got, err)
	}
	if _, err := APIBaseFromRemoteURL("git@forgejo.example:gastown/gastown.git"); err == nil {
		t.Fatal("an scp-style remote has no API root; want an error")
	}
}

// TestCandidateGatePushesTheCandidateAndTakesTheVerdict is the slice's happy
// path: the merged commit goes up as land/<bead>, and the required context's
// success on that commit is the gate passing.
func TestCandidateGatePushesTheCandidateAndTakesTheVerdict(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{statuses: []forgejo.CommitStatus{status(forgejo.StateSuccess, "ci / gate (push)")}}
	gate := fastGate(client)

	res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err != nil {
		t.Fatalf("Run: %v", res.Err)
	}
	if res.State != CandidatePassed {
		t.Fatalf("state = %v, want passed", res.State)
	}
	if res.Branch != "land/gt-abc" || res.SHA != sha || res.Context != "ci / gate (push)" {
		t.Fatalf("result %+v; want the candidate land/gt-abc@%s polled as ci / gate (push)", res, sha)
	}
	if got := f.git.Ref(f.origin, "refs/heads/land/gt-abc"); got != sha {
		t.Fatalf("origin land/gt-abc = %s, want the merged %s", got, sha)
	}
}

// adoptionTip makes origin's land/gt-abc the rebuilt merge's tree on parent.
func adoptionTip(f *landFixture, parent string) string {
	onto := f.base
	if parent == "work" {
		onto = f.work.Head
	}
	f.git.SetRef(f.t, f.origin, "refs/heads/land/gt-abc", onto)
	return f.git.CommitRemoving(f.t, f.origin, "land/gt-abc", "candidate: the first attempt", map[string]string{"c.txt": "x\n"}, "b.txt")
}

// TestCandidateGateAdoptionRows: a remote candidate that is the rebuilt merge
// with a passing or live gate is adopted; any other is pushed over and logged.
func TestCandidateGateAdoptionRows(t *testing.T) {
	t.Parallel()
	const required = "ci / gate (push)"
	pending := []forgejo.CommitStatus{status(forgejo.StatePending, required), status(forgejo.StateSuccess, required)}
	tests := []struct {
		name           string
		parent         string
		statuses       []forgejo.CommitStatus
		candidateState forgejo.CommitState
		statusErrs     []error
		run            string
		adopted        bool
		fresh          bool
		line           string
	}{
		{name: "the same merge with a success status is adopted", parent: "main", statuses: []forgejo.CommitStatus{status(forgejo.StateSuccess, required)}, adopted: true},
		{name: "a gate still running on the same merge is adopted", parent: "main", run: forgejo.RunStatusRunning, adopted: true, statuses: pending},
		{name: "a queued gate on the same merge is adopted", parent: "main", run: forgejo.RunStatusWaiting, adopted: true, statuses: pending},
		{name: "a candidate on another base is not adopted", parent: "work", line: "gt-abc: not adopted: the parents differ"},
		{name: "a red candidate is not adopted", parent: "main", candidateState: forgejo.StateFailure, line: "gt-abc: not adopted: its gate is red"},
		{name: "an infrastructure red is not adopted", parent: "main", candidateState: forgejo.StateFailure, run: candidateRunCancelled,
			line: "gt-abc: not adopted: its gate ended on infrastructure (no verdict)"},
		{name: "a status read error is not adopted", parent: "main", candidateState: forgejo.StateSuccess, statusErrs: []error{errors.New("connection refused")},
			line: "gt-abc: not adopted: its gate could not be read: reading ci / gate (push)"},
		{name: "a pending candidate with no run is not adopted", parent: "main", candidateState: forgejo.StatePending,
			line: "gt-abc: not adopted: its gate has no live run"},
		{name: "a pending candidate whose run ended is not adopted", parent: "main", candidateState: forgejo.StatePending, run: candidateRunFailure,
			line: "gt-abc: not adopted: its gate has no live run"},
		{name: "an absent context with no run is not adopted", parent: "main",
			line: "gt-abc: not adopted: its gate never ran"},
		{name: "a fresh landing with no candidate branch pushes and logs no adoption line", parent: "main", fresh: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
			remote := ""
			if !tt.fresh {
				remote = adoptionTip(f, tt.parent)
			}
			client := &fakeForgejo{statuses: tt.statuses, statusErrs: tt.statusErrs}
			if !tt.adopted {
				client.byRef = map[string]forgejo.CommitStatus{sha: status(forgejo.StateSuccess, required)}
				if tt.candidateState != "" {
					client.byRef[remote] = status(tt.candidateState, required)
				}
			}
			if tt.run != "" {
				client.runs = []forgejo.ActionRun{{ID: 7, CommitSHA: remote, Status: tt.run}}
			}
			var out strings.Builder
			gate := fastGate(client)
			gate.Out = &out
			res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
			want, line := sha, tt.line
			if tt.adopted {
				want, line = remote, "gt-abc: adopted "+shortSHA(remote)+": same parents and tree as the rebuilt merge"
			}
			if res.Err != nil || res.SHA != want || res.State != CandidatePassed {
				t.Fatalf("Run = %+v; want passed on %s", res, want)
			}
			if got := f.git.Ref(f.origin, "refs/heads/land/gt-abc"); got != want {
				t.Fatalf("origin land/gt-abc = %s, want %s: an adopted candidate stays, a refused one is pushed over", got, want)
			}
			if tt.fresh {
				if strings.Contains(out.String(), "adopted") {
					t.Fatalf("log %q on a fresh landing, want no adoption line", out.String())
				}
			} else if !strings.Contains(out.String(), line) {
				t.Fatalf("log %q, want the line %q", out.String(), line)
			}
		})
	}
}

// TestCandidateGateRedCarriesTheJobLogTail: a failure verdict is the work's,
// and the rework note carries the failing job's log. The log carries the step
// marker a started job prints, so no infrastructure signature claims it.
func TestCandidateGateRedCarriesTheJobLogTail(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{
		statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
		runs:     []forgejo.ActionRun{{ID: 7, CommitSHA: sha, Status: "failure"}},
		jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}},
		log:      gateJobLog("⭐ Run Main actions/checkout@v4", "make gate", "--- FAIL: TestThing"),
	}
	res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err != nil {
		t.Fatalf("Run: %v", res.Err)
	}
	if res.State != CandidateFailed {
		t.Fatalf("state = %v, want failed", res.State)
	}
	if res.RunStatus != "failure" {
		t.Fatalf("RunStatus = %q, want the failed run's status", res.RunStatus)
	}
	if !strings.Contains(res.Tail, "--- FAIL: TestThing") {
		t.Fatalf("tail %q; want the failing job's log", res.Tail)
	}
	if !slices.Equal(client.limits, []int64{candidateFullLogBytes}) {
		t.Fatalf("log fetches %v; want the one read at the full-log cap", client.limits)
	}
}

// TestCandidateGateDiscardDeletesTheBranchTheRunPushed: a landing that ends red
// or infra leaves no land/<bead> behind — the gate deletes the branch its own
// run pushed.
func TestCandidateGateDiscardDeletesTheBranchTheRunPushed(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{
		statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
		runs:     []forgejo.ActionRun{{ID: 7, CommitSHA: sha, Status: "failure"}},
		jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}},
		log:      gateJobLog("⭐ Run Main actions/checkout@v4", "make gate", "--- FAIL: TestThing"),
	}
	gate := fastGate(client)
	res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.State != CandidateFailed || !res.Pushed {
		t.Fatalf("result %+v; want a failed verdict on a branch the run pushed", res)
	}
	gate.Discard(context.Background(), f.work, res)
	if !slices.Equal(client.deleted, []string{"land/gt-abc"}) {
		t.Fatalf("deleted %v; want the candidate branch the run pushed", client.deleted)
	}
}

// TestCandidateGateDiscardLeavesABranchTheRunDidNotPush: a run that never got
// the candidate onto the remote — here the gate workflow is not in the tree it
// reads — deletes nothing, because a branch already there is some other
// landing's.
func TestCandidateGateDiscardLeavesABranchTheRunDidNotPush(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{}
	gate := fastGate(client)
	res := gate.Run(context.Background(), f.git.Open(f.repo), t.TempDir(), f.work, sha)
	if res.Err == nil || res.Pushed {
		t.Fatalf("result %+v; want a run that failed before the push", res)
	}
	gate.Discard(context.Background(), f.work, res)
	if len(client.deleted) != 0 {
		t.Fatalf("deleted %v; want a branch the run did not push left alone", client.deleted)
	}
}

// TestCandidateGateDiscardLogsAFailedDelete: the delete is best-effort. A
// failure is logged and nothing else changes — the landing's outcome is
// already decided when it runs.
func TestCandidateGateDiscardLogsAFailedDelete(t *testing.T) {
	t.Parallel()
	client := &fakeForgejo{deleteErr: errors.New("forgejo: DELETE returned 500")}
	gate := fastGate(client)
	var out strings.Builder
	gate.Out = &out

	gate.Discard(context.Background(), Work{BeadID: "gt-abc"}, CandidateResult{Branch: "land/gt-abc", Pushed: true})

	if !slices.Equal(client.deleted, []string{"land/gt-abc"}) {
		t.Fatalf("deleted %v; want the delete attempted", client.deleted)
	}
	if !strings.Contains(out.String(), "land/gt-abc") {
		t.Fatalf("output %q; want the failed delete logged with the branch", out.String())
	}
}

type cancelingForgejo struct {
	*fakeForgejo
	owner, repo string
	runID       int64
	err         error
}

func (c *cancelingForgejo) CancelRun(_ context.Context, owner, repo string, runID int64) error {
	c.owner, c.repo, c.runID = owner, repo, runID
	return c.err
}

// TestCandidateGateCancelRunPassesTheRunToACancelingClient: the gate's repo and run reach the client, and its error comes back unchanged.
func TestCandidateGateCancelRunPassesTheRunToACancelingClient(t *testing.T) {
	t.Parallel()
	client := &cancelingForgejo{fakeForgejo: &fakeForgejo{}, err: errors.New("forgejo: POST returned 409")}
	err := (&CandidateGate{Client: client, Owner: "alice", RepoName: "gastown"}).CancelRun(context.Background(), 4217)
	if err != client.err || client.owner != "alice" || client.repo != "gastown" || client.runID != 4217 {
		t.Fatalf("err = %v, client got (%q, %q, %d); want its error and (alice, gastown, 4217)", err, client.owner, client.repo, client.runID)
	}
}

func TestCandidateGateCancelRunNamesTheRunWhenTheClientCannotCancel(t *testing.T) {
	t.Parallel()
	if err := (&CandidateGate{Client: &fakeForgejo{}}).CancelRun(context.Background(), 4217); err == nil || !strings.Contains(err.Error(), "run 4217") {
		t.Fatalf("err = %v, want an error naming run 4217", err)
	}
}

// TestCandidateGateNoteNamesAFailurePastTheTailCap: the failure goes in the
// note even when it sits far enough from the end that the excerpt's tail cap
// cuts it out. go test prints its packages in order, so a 16 KiB tail is
// passing packages and the note would name no failure at all.
func TestCandidateGateNoteNamesAFailurePastTheTailCap(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		log     string
		want    string
		notWant string
	}{
		{
			name: "the log names the failure above the tail",
			log:  gateLogPastTheTailCap(redGateLog()),
			want: "TestThing",
		},
		{
			// The first failure opens the note and the excerpt is the tail's:
			// the polecat reads both.
			name: "the first failure opens the note and the excerpt is the tail's",
			log: gateJobLog(
				"⭐ Run Main actions/checkout@v4", "--- FAIL: TestEarly (0.01s)", "FAIL\tgithub.com/x/a\t0.1s") +
				strings.Repeat(gateJobLog("ok  \tgithub.com/x/filler\t0.1s"), candidateTailBytes/40+1) +
				gateJobLog("--- FAIL: TestLate (0.02s)", "FAIL\tgithub.com/x/z\t0.1s"),
			want:    "TestLate",
			notWant: "TestEarly",
		},
		{
			name: "a log that names none leaves its last lines standing",
			log: gateLogPastTheTailCap(gateJobLog(
				"⭐ Run Main actions/checkout@v4", "ok  \tgithub.com/x/zzz\t0.1s")) +
				gateJobLog("the last line the note falls back to"),
			want: "the last line the note falls back to",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
			client := &fakeForgejo{
				statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
				runs:     []forgejo.ActionRun{{ID: 7, CommitSHA: sha, Status: "failure"}},
				jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}},
				log:      tt.log,
			}
			res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
			if res.State != CandidateFailed {
				t.Fatalf("state = %v, want failed (err %v)", res.State, res.Err)
			}
			if !strings.Contains(res.Tail, tt.want) {
				t.Fatalf("tail %q; want it to carry %q", res.Tail, tt.want)
			}
			if tt.notWant != "" {
				head, excerpt, ok := strings.Cut(res.Tail, "\n...\n")
				if !ok || head != "--- FAIL: TestEarly (0.01s)" || strings.Contains(excerpt, tt.notWant) {
					t.Fatalf("tail %q; want the first failure, then an excerpt without it", res.Tail)
				}
			}
			if !slices.Equal(client.limits, []int64{candidateFullLogBytes}) {
				t.Fatalf("log fetches %v; want the one read at the full-log cap", client.limits)
			}
		})
	}
}

// TestCandidateGateCappedLogCannotSayTheRunnerNeverStarted: the step marker is
// at the log's head, so only a read that reached the log's start may report the
// runner-never-started signature. A read cut at candidateFullLogBytes is a
// verdict on the work.
func TestCandidateGateCappedLogCannotSayTheRunnerNeverStarted(t *testing.T) {
	t.Parallel()
	// A job log past the full cap with no step marker: the gate cannot see its
	// head, so it cannot say the runner never started a step.
	filler := strings.Repeat(gateJobLog("ok  \tgithub.com/x/filler\t0.1s"), candidateFullLogBytes/40+1)
	tests := []struct {
		name string
		log  string
		want CandidateState
	}{
		{name: "a whole log with no step marker is infrastructure", log: gateJobLog("make gate", "--- FAIL: TestThing (0.01s)"), want: CandidateSilent},
		{name: "a log cut at the cap is a verdict on the work", log: filler + gateJobLog("--- FAIL: TestThing (0.01s)"), want: CandidateFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
			client := &fakeForgejo{
				statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
				runs:     []forgejo.ActionRun{{ID: 7, CommitSHA: sha, Status: "failure"}},
				jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}},
				log:      tt.log,
			}
			res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
			if res.State != tt.want {
				t.Fatalf("state = %v (err %v); want %v", res.State, res.Err, tt.want)
			}
		})
	}
}

// gateJobLogLine timestamps a line the way Forgejo prefixes every line of an
// action job log, the noise the note's excerpt strips.
func gateJobLogLine(line string) string {
	return "2026-10-04T23:49:26.0641253Z " + line
}

// gateJobLog stamps lines and joins them into a job log body.
func gateJobLog(lines ...string) string {
	stamped := make([]string, len(lines))
	for i, line := range lines {
		stamped[i] = gateJobLogLine(line)
	}
	return strings.Join(stamped, "\n") + "\n"
}

// TestFailureExcerptShowsTheFailureNotTheEndOfTheLog is the be-bl8 trial
// landing: the red was TestRunSync_KillsDescendants in internal/hooks, but the
// note carried only the passing packages go test printed after it, so the
// polecat reading it could not see what failed.
func TestFailureExcerptShowsTheFailureNotTheEndOfTheLog(t *testing.T) {
	t.Parallel()
	log := gateJobLog(
		"ok  \tgithub.com/x/aaa\t0.1s",
		"=== RUN   TestRunSync_KillsDescendants",
		"    sync_test.go:42: want 3 descendants, got 1",
		"--- FAIL: TestRunSync_KillsDescendants (0.03s)",
		"FAIL\tgithub.com/x/hooks\t0.4s",
		"ok  \tgithub.com/x/bbb\t0.2s",
		"ok  \tgithub.com/x/ccc\t0.3s",
		"ok  \tgithub.com/x/ddd\t0.2s",
		"ok  \tgithub.com/x/eee\t0.1s",
		"ok  \tgithub.com/x/fff\t0.2s",
		"ok  \tgithub.com/x/ggg\t0.4s",
		"make: *** [Makefile:290: gate] Error 1",
	)
	got := failureExcerpt(log, gateTailLines)
	for _, want := range []string{
		"TestRunSync_KillsDescendants",
		"sync_test.go:42: want 3 descendants, got 1",
		"make: *** [Makefile:290: gate] Error 1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("excerpt does not carry %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "2026-10-04T") {
		t.Errorf("excerpt keeps the Forgejo timestamps:\n%s", got)
	}
	if strings.Contains(got, "github.com/x/ddd") {
		t.Errorf("excerpt keeps passing packages that explain nothing:\n%s", got)
	}
	if n := strings.Count(got, "\n"); n > gateTailLines {
		t.Errorf("excerpt is %d lines, over the %d-line budget:\n%s", n, gateTailLines, got)
	}
	if strings.Index(got, "TestRunSync") > strings.Index(got, "make: ***") {
		t.Errorf("excerpt is not in log order:\n%s", got)
	}
}

// TestFailureExcerptReadsTheWholeLogForASummaryOnlyTail: every red ends with
// the same summary -- the gate's own FAILED line, make's Error 1, the runner's
// exit code -- so a tail holding only those names no failing test, and the
// test that did fail can sit far above the tail. The excerpt must read the
// whole log then, or the note carries the summary and hides the cause.
func TestFailureExcerptReadsTheWholeLogForASummaryOnlyTail(t *testing.T) {
	t.Parallel()
	log := gateJobLog(
		"⭐ Run Main actions/checkout@v4",
		"--- FAIL: TestX (0.01s)",
		"    x_test.go:9: want 3, got 1",
		"FAIL\tgithub.com/x/a\t0.2s") +
		strings.Repeat(gateJobLog("ok  \tgithub.com/x/filler\t0.1s"), candidateTailBytes/40+1) +
		gateJobLog(
			"gate: FAILED at unit tier (unit): exit status 1",
			"make: *** [Makefile:290: gate] Error 1",
			"[runner]: exitcode 2")
	if len(log) <= candidateTailBytes {
		t.Fatalf("log is %d bytes; want it past the %d-byte tail cap", len(log), candidateTailBytes)
	}
	if tail := log[len(log)-candidateTailBytes:]; strings.Contains(tail, "--- FAIL") {
		t.Fatalf("the tail holds the failing test already; the fixture does not exercise the summary-only tail")
	}
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{
		statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
		runs:     []forgejo.ActionRun{{ID: 7, CommitSHA: sha, Status: "failure"}},
		jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}},
		log:      log,
	}
	res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.State != CandidateFailed {
		t.Fatalf("state = %v, want failed (err %v)", res.State, res.Err)
	}
	for _, want := range []string{"--- FAIL: TestX", "x_test.go:9: want 3, got 1"} {
		if !strings.Contains(res.Tail, want) {
			t.Errorf("tail %q; want it to name %q", res.Tail, want)
		}
	}
	if strings.Contains(res.Tail, "2026-10-04T") {
		t.Errorf("tail keeps the Forgejo timestamps: %q", res.Tail)
	}
	if n := strings.Count(res.Tail, "\n"); n > gateTailLines {
		t.Errorf("tail is %d lines, over the %d-line budget: %q", n, gateTailLines, res.Tail)
	}
}

// TestFailureExcerptNamesAShellTestRow: a shell tier sweep prints its failing
// row as "   FAIL: <name> (rc=N)", not as a go test line, so a tail holding only
// that row above the summary lines is a tail that names a failure. Filler lines
// put the summary's make Error out of failureContextLines reach of the row, so
// the excerpt names it only if the row is a failure marker itself. An older
// "--- FAIL" block above the tail must stay out of the note: the excerpt is
// read from the shell row's tail, not the whole log.
func TestFailureExcerptNamesAShellTestRow(t *testing.T) {
	t.Parallel()
	log := gateJobLog(
		"=== RUN   TestOld",
		"--- FAIL: TestOld (0.01s)",
		"    old_test.go:1: want 1, got 2",
	) +
		strings.Repeat(gateJobLog("ok  \tgithub.com/x/filler\t0.1s"), candidateTailBytes/40+1) +
		gateJobLog(
			"   FAIL: some shell row (rc=3)",
			"sweep: unit tier checked 12 rows",
			"sweep: 1 row failed",
			"gate: FAILED at unit tier (unit): exit status 1",
			"make: *** [Makefile:290: gate] Error 1",
			"[runner]: exitcode 2",
		)
	if len(log) <= candidateTailBytes {
		t.Fatalf("log is %d bytes; want it past the %d-byte tail cap", len(log), candidateTailBytes)
	}
	if tail := log[len(log)-candidateTailBytes:]; !strings.Contains(tail, "   FAIL: some shell row (rc=3)") || strings.Contains(tail, "--- FAIL: TestOld") {
		t.Fatalf("the tail does not hold the shell row alone; the fixture does not exercise the shell-row tail")
	}
	lines := logLines(log)
	rowAt, makeAt := -1, -1
	for i, line := range lines {
		if strings.Contains(line, "   FAIL: some shell row (rc=3)") {
			rowAt = i
		}
		if makeErrorRE.MatchString(line) {
			makeAt = i
		}
	}
	if rowAt < 0 || makeAt < 0 || makeAt-rowAt <= failureContextLines {
		t.Fatalf("make's Error is %d lines from the shell row (row %d, make %d); want more than %d, so the fixture proves the row is a marker rather than passing by proximity", makeAt-rowAt, rowAt, makeAt, failureContextLines)
	}
	got := failureExcerpt(excerptSource(log), gateTailLines)
	if !strings.Contains(got, "   FAIL: some shell row (rc=3)") {
		t.Errorf("excerpt does not name the shell row:\n%s", got)
	}
	if strings.Contains(got, "TestOld") {
		t.Errorf("excerpt names an older failure the tail's shell row already superseded:\n%s", got)
	}
}

// TestFailureExcerptReadsShellPassAndProseAsNoFailure: only a shell row that
// starts with FAIL after its indent, or a STALE: pin line, is a failing row. A
// PASS row, a summary line whose word is FAILED, and prose that merely contains
// FAIL name no failure, so a red whose tail holds only them does not stand as
// the source.
func TestFailureExcerptReadsShellPassAndProseAsNoFailure(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		line string
		want bool
	}{
		{"indented shell FAIL row", "   FAIL: some shell row (rc=3)", true},
		{"shell FAIL row at column zero", "FAIL: some shell row (rc=3)", true},
		{"shell PASS row", "   PASS: some shell row", false},
		{"prose with FAIL: mid-line", "the sweep saw FAIL: some shell row and kept going", false},
		{"prose with the word FAIL", "   a row that did not FAIL: it waited", false},
		{"indented FAILED summary", "   FAILED: some shell row (rc=3)", false},
		{"gate FAILED summary line", "gate: FAILED at unit tier (unit): exit status 1", false},
		{"indented test output", "    y_test.go:12: want 3, got 1", false},
		{"tab-indented trace", "\t/src/pkg/cache.go:41 +0x2c", false},
		{"file and line finding", "internal/x/y.go:12:3: undefined: zz", true},
		{"pin check STALE line", "STALE: sha256-amd64 is 1111aaaa, the build of this tree is 2222bbbb: run gt-host pin --write", true},
		{"STALE after other text", "pin check: STALE: sha256-amd64 is 1111aaaa, the build of this tree is 2222bbbb", false},
	}
	for _, tt := range tests {
		if got := isTestFailureMarker(tt.line); got != tt.want {
			t.Errorf("%s: isTestFailureMarker(%q) = %v, want %v", tt.name, tt.line, got, tt.want)
		}
	}
}

// TestFailureExcerptKeepsTheStalePinLines: the STALE lines are the digests a
// rework copies, kept whole whether the tail is capped or not.
func TestFailureExcerptKeepsTheStalePinLines(t *testing.T) {
	t.Parallel()
	stale := []string{
		"STALE: sha256-amd64 is 1111aaaa, the build of this tree is 2222bbbb: run gt-host pin --write",
		"STALE: sha256-arm64 is 3333cccc, the build of this tree is 4444dddd: run gt-host pin --write",
	}
	pin := []string{"go run ./cmd/gt-host pin", stale[0], stale[1], "exit status 1"}
	end := []string{"make: *** [Makefile:290: gate] Error 1", "[runner]: exitcode 2"}
	check := append(append([]string{}, pin...), end...)
	filler := strings.Repeat(gateJobLog("ok  \tgithub.com/x/filler\t0.1s"), candidateTailBytes/40+1)
	tests := []struct {
		name string
		log  string
	}{
		{"passing lines exceed the budget", gateJobLog(append(passingGatePackages(), check...)...)},
		{"the tail cap cuts the pin check off", gateJobLog(pin...) + filler + gateJobLog(end...)},
		{"the pin check sits inside the capped tail", filler + gateJobLog(check...)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := failureExcerpt(excerptSource(tt.log), gateTailLines)
			for _, want := range stale {
				if !strings.Contains(got, want) {
					t.Errorf("excerpt does not carry %q:\n%s", want, got)
				}
			}
			if n := strings.Count(got, "\n"); n > gateTailLines {
				t.Errorf("excerpt is %d lines, over the %d-line budget:\n%s", n, gateTailLines, got)
			}
		})
	}
}

// TestFailureExcerptKeepsATailThatHoldsATestFailure: the excerpt is still read
// from the capped tail while that tail names a failing test -- a "--- FAIL"
// block, a bare panic, a FAIL package line, or a unit-tier rule report -- so an
// earlier failure this red already answered stays out of the excerpt, though
// the raw log's first failure opens the tail ahead of it.
func TestFailureExcerptKeepsATailThatHoldsATestFailure(t *testing.T) {
	t.Parallel()
	rule := strings.Repeat("=", 72)
	filler := strings.Repeat(gateJobLog("ok  \tgithub.com/x/filler\t0.1s"), candidateTailBytes/40+1)
	tests := []struct {
		name string
		tail []string
		want []string
	}{
		{
			name: "a --- FAIL block",
			// The FAIL package line a real log prints under the block is left
			// out here so this row goes red on the --- FAIL regex alone; the
			// FAIL package line is the next row's claim.
			tail: []string{"--- FAIL: TestLate (0.02s)", "    late_test.go:4: boom"},
			want: []string{"TestLate", "late_test.go:4: boom"},
		},
		{
			name: "a bare panic",
			// The FAIL package line is left out so this row goes red on the
			// panic regex alone; that marker is the FAIL package row's claim.
			tail: []string{"=== RUN   TestLate", "panic: runtime error: index out of range [3] with length 2", "goroutine 12 [running]:"},
			want: []string{"panic: runtime error", "goroutine 12 [running]:"},
		},
		{
			name: "a FAIL package line",
			tail: []string{"# github.com/x/c", "=== RUN   TestLate", "    late_test.go:9: want 2, got 3", "FAIL\tgithub.com/x/c\t0.4s"},
			want: []string{"late_test.go:9: want 2, got 3", "FAIL\tgithub.com/x/c"},
		},
		{
			name: "a unit-tier rule report",
			tail: []string{rule, "GOROUTINE LEAK: 1 goroutine(s) outlived the unit tests", "goroutine 12 [chan receive]:", rule},
			want: []string{"GOROUTINE LEAK: 1 goroutine(s) outlived the unit tests", "goroutine 12 [chan receive]:"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			log := gateJobLog("⭐ Run Main actions/checkout@v4", "--- FAIL: TestEarly (0.01s)", "FAIL\tgithub.com/x/early\t0.1s") +
				filler + gateJobLog(tt.tail...)
			f := newLandFixture(t)
			sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
			client := &fakeForgejo{
				statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
				runs:     []forgejo.ActionRun{{ID: 7, CommitSHA: sha, Status: "failure"}},
				jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}},
				log:      log,
			}
			res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
			if res.State != CandidateFailed {
				t.Fatalf("state = %v, want failed (err %v)", res.State, res.Err)
			}
			for _, want := range tt.want {
				if !strings.Contains(res.Tail, want) {
					t.Errorf("tail %q; want it to carry %q", res.Tail, want)
				}
			}
			head, excerpt, ok := strings.Cut(res.Tail, "\n...\n")
			if !ok || head != "--- FAIL: TestEarly (0.01s)" || strings.Contains(excerpt, "TestEarly") {
				t.Fatalf("tail %q; want the first failure, then an excerpt without it", res.Tail)
			}
		})
	}
}

// TestFailureExcerptCarriesEveryShapeOfRed: each marker a gate log can go red
// on keeps the output that explains it.
func TestFailureExcerptCarriesEveryShapeOfRed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		log  string
		want []string
	}{
		{
			name: "a go test failure prints its output before the --- FAIL line",
			log:  gateJobLog("=== RUN   TestAlpha", "    a_test.go:9: want 2, got 3", "--- FAIL: TestAlpha (0.00s)", "FAIL\tgithub.com/x/a\t0.1s"),
			want: []string{"TestAlpha", "a_test.go:9: want 2, got 3", "FAIL\tgithub.com/x/a"},
		},
		{
			name: "a --- FAIL block keeps the output printed under it",
			log:  gateJobLog("--- FAIL: TestBeta (0.01s)", "    b_test.go:5: first", "    b_test.go:6: second", "FAIL\tgithub.com/x/b\t0.1s"),
			want: []string{"TestBeta", "b_test.go:5: first", "b_test.go:6: second"},
		},
		{
			name: "a build failure keeps the compiler errors",
			log:  gateJobLog("# github.com/x/c", "./c.go:3:2: undefined: zzz", "FAIL\tgithub.com/x/c [build failed]", "make: *** [Makefile:290: gate] Error 1"),
			want: []string{"[build failed]", "undefined: zzz", "make: *** [Makefile:290: gate] Error 1"},
		},
		{
			name: "a panic, which prints no --- FAIL line of its own",
			log:  gateJobLog("=== RUN   TestGamma", "panic: runtime error: index out of range [3] with length 2", "goroutine 12 [running]:", "FAIL\tgithub.com/x/d\t0.2s"),
			want: []string{"panic: runtime error: index out of range [3] with length 2", "goroutine 12 [running]:", "FAIL\tgithub.com/x/d"},
		},
		{
			name: "a make error with no test output at all",
			log:  gateJobLog("go build ./...", "make: *** [Makefile:106: build] Error 1"),
			want: []string{"go build ./...", "make: *** [Makefile:106: build] Error 1"},
		},
		{
			// The finding sits more than failureContextLines above make's
			// Error, so the summary's own context cannot carry it.
			name: "a golangci finding followed by the lint step's make error",
			log: gateJobLog(
				"lint: golangci-lint run --timeout=5m",
				"internal/land/candidate.go:739:12: unused variable kept (unused)",
				"lint: golangci-lint run in daemon",
				"lint: golangci-lint run in pkg/bar",
				"make: *** [Makefile:328: lint] Error 1"),
			want: []string{"internal/land/candidate.go:739:12: unused variable kept (unused)", "make: *** [Makefile:328: lint] Error 1"},
		},
		{
			name: "a testwaits finding",
			log: gateJobLog(
				"testwaits: judged 4 added test line(s), 1 with a wait with no bound",
				"internal/land/candidate_test.go:912: added wait with no bound: <-ch",
				"testwaits: bound each wait with a select case on a deadline, a timeout, or a loop condition",
				"presubmit: docs/testing.md, the rules",
				"make: *** [Makefile:650: presubmit] Error 1"),
			want: []string{"internal/land/candidate_test.go:912: added wait with no bound: <-ch", "make: *** [Makefile:650: presubmit] Error 1"},
		},
		{
			name: "an errbranch finding list",
			log: gateJobLog(
				"errbranch: judged 3 of 4 added error returns in Go sources",
				"internal/land/candidate.go:120: added error branch no test drives: if err != nil {",
				"internal/land/candidate.go:128: added error branch no test drives: if err != nil {",
				"errbranch: drive each added error branch or name it in an exemption file",
				"errbranch: docs/testing.md, an error branch",
				"make: *** [Makefile:650: presubmit] Error 1"),
			want: []string{
				"internal/land/candidate.go:120: added error branch no test drives: if err != nil {",
				"internal/land/candidate.go:128: added error branch no test drives: if err != nil {",
				"make: *** [Makefile:650: presubmit] Error 1",
			},
		},
		{
			name: "a compile error",
			log: gateJobLog(
				"# github.com/x/cmd",
				"./cmd/x/y.go:9:2: undefined: bazzinga",
				"gate: build (the nested modules: daemon)",
				"gate: FAILED at build",
				"make: *** [Makefile:290: gate] Error 1"),
			want: []string{"./cmd/x/y.go:9:2: undefined: bazzinga", "gate: FAILED at build", "make: *** [Makefile:290: gate] Error 1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := failureExcerpt(tt.log, gateTailLines)
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("excerpt does not carry %q:\n%s", want, got)
				}
			}
			if strings.Contains(got, "2026-10-04T") {
				t.Errorf("excerpt keeps the Forgejo timestamps:\n%s", got)
			}
			if n := strings.Count(got, "\n"); n > gateTailLines {
				t.Errorf("excerpt is %d lines, over the %d-line budget:\n%s", n, gateTailLines, got)
			}
		})
	}
}

// TestFailureExcerptKeepsTheLinesAboveAGateVerdict: the gate's verdict closes
// the log, and the failing stage's report ends just above it in lines like
// tierwall's that name no file and line. The verdict keeps the 15 lines before
// it, each once, with the earlier failure's block still in the note.
func TestFailureExcerptKeepsTheLinesAboveAGateVerdict(t *testing.T) {
	t.Parallel()
	got := failureExcerpt(gateJobLog(
		"--- FAIL: TestEarly (0.01s)",
		"FAIL\tgithub.com/x/early\t0.2s",
		"gate: unit tier (every package)",
		"ok  \tgithub.com/x/aaa\t0.1s",
		"tierwall: github.com/x/cmd 30s",
		"tierwall: slow tests",
		"tierwall:   github.com/x/cmd TestSlow 9s",
		"gate: FAILED at unit tier (Go suite, exit 1) after 42s wall",
	), gateTailLines)
	for _, want := range []string{
		"tierwall: github.com/x/cmd 30s",
		"tierwall:   github.com/x/cmd TestSlow 9s",
		"gate: FAILED at unit tier (Go suite, exit 1) after 42s wall",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("excerpt does not carry %q:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "--- FAIL: TestEarly (0.01s)"); n != 1 {
		t.Errorf("excerpt carries the earlier failure %d times, want once:\n%s", n, got)
	}
	if n := strings.Count(got, "\n"); n > gateTailLines {
		t.Errorf("excerpt is %d lines, over the %d-line budget:\n%s", n, gateTailLines, got)
	}
}

// TestFailureExcerptVerdictWindowStopsAtAFailureBlock: the verdict's 15 lines
// start no earlier than the line after an earlier "--- FAIL" block, so the note
// carries that block once, with its own output, and does not reach back to
// lines the block left out. The report lines between the block and the verdict
// stay in the note.
func TestFailureExcerptVerdictWindowStopsAtAFailureBlock(t *testing.T) {
	t.Parallel()
	got := failureExcerpt(gateJobLog(
		"gate: build (the nested modules: daemon)",
		"ok  \tgithub.com/x/aaa\t0.1s",
		"gate: build finished",
		"=== RUN   TestBlocked",
		"--- FAIL: TestBlocked (0.01s)",
		"    y_test.go:12: want 3, got 1",
		"FAIL\tgithub.com/x/blocked\t0.2s",
		"tierwall: github.com/x/cmd 30s",
		"tierwall: slow tests",
		"gate: FAILED at unit tier (unit): exit status 1",
	), gateTailLines)
	for _, want := range []string{
		"--- FAIL: TestBlocked (0.01s)",
		"    y_test.go:12: want 3, got 1",
		"tierwall: github.com/x/cmd 30s",
		"tierwall: slow tests",
		"gate: FAILED at unit tier (unit): exit status 1",
	} {
		if n := strings.Count(got, want); n != 1 {
			t.Errorf("excerpt carries %q %d times, want once:\n%s", want, n, got)
		}
	}
	if strings.Contains(got, "gate: build (the nested modules: daemon)") {
		t.Errorf("excerpt reaches back past the earlier failure block:\n%s", got)
	}
}

// TestFailureExcerptReadsTheWholeLogForAVerdictOnlyTail: a red can end in only
// the summary lines -- the gate's verdict, make's Error, the runner's exit code
// -- and none of them names a failure, so a tail holding just those is no
// source. The lint finding above it has to reach the note from the whole log;
// counting the verdict as a test failure would read the tail alone and hide it.
func TestFailureExcerptReadsTheWholeLogForAVerdictOnlyTail(t *testing.T) {
	t.Parallel()
	finding := "internal/land/candidate.go:739:12: unused variable kept (unused)"
	log := gateJobLog("⭐ Run Main actions/checkout@v4", finding) +
		strings.Repeat(gateJobLog("ok  \tgithub.com/x/filler\t0.1s"), candidateTailBytes/40+1) +
		gateJobLog("gate: FAILED at lint", "make: *** [Makefile:290: gate] Error 1", "[runner]: exitcode 2")
	if len(log) <= candidateTailBytes {
		t.Fatalf("log is %d bytes; want it past the %d-byte tail cap", len(log), candidateTailBytes)
	}
	if tail := log[len(log)-candidateTailBytes:]; strings.Contains(tail, finding) {
		t.Fatalf("the tail holds the finding; the fixture does not exercise the verdict-only tail")
	}
	src := excerptSource(log)
	if src != log {
		t.Fatalf("excerptSource read %d of %d bytes; want the whole log", len(src), len(log))
	}
	if got := failureExcerpt(src, gateTailLines); !strings.Contains(got, finding) {
		t.Errorf("excerpt %q does not name the finding above the summary-only tail", got)
	}
}

// TestFailureExcerptNamesAUnitTierRuleReport: a package that fails only on a
// unit-tier rule prints no failing test, only the report between its rule
// lines, so the report has to reach the note from wherever it sits in the log.
func TestFailureExcerptNamesAUnitTierRuleReport(t *testing.T) {
	t.Parallel()
	rule := strings.Repeat("=", 72)
	tests := []struct {
		name string
		log  string
		want []string
	}{
		{
			name: "a subprocess tripwire report names the tools the test started",
			log: gateJobLog(append([]string{
				"ok  \tgithub.com/x/aaa\t0.1s",
				"",
				rule,
				"SUBPROCESS TRIPWIRE: the unit tier started an external tool 2 time(s)",
				"  - /tmp/a\ttmux -L x kill-server",
				"  - /tmp/b\tps -p 1 -o args=",
				"Each start was refused, and the refusal fails the run even when the code",
				"under test tolerated the error. Answer the tool through a seam or canned",
				"output, or move the test to the integration tier (docs/testing.md, \"The rules\").",
				rule,
			}, passingGatePackages()...)...),
			want: []string{
				"SUBPROCESS TRIPWIRE: the unit tier started an external tool 2 time(s)",
				"  - /tmp/a\ttmux -L x kill-server",
				"  - /tmp/b\tps -p 1 -o args=",
			},
		},
		{
			name: "a goroutine leak report names the goroutine that outlived the tests",
			log: gateJobLog(append([]string{
				"ok  \tgithub.com/x/aaa\t0.1s",
				"",
				rule,
				"GOROUTINE LEAK: 1 goroutine(s) outlived the unit tests",
				"",
				"goroutine 12 [chan receive]:",
				"example.com/pkg.(*cache).enqueue(0xc0000b4000)",
				"\t/src/pkg/cache.go:41 +0x2c",
				"",
				"A goroutine a test starts, or starts through the code under test, must",
				"have returned by the time the test ends: stop it in t.Cleanup (cancel its",
				"context, close its channel) and wait for it. \"created by\" names the",
				"function that started it (docs/testing.md, \"The rules\").",
				rule,
			}, passingGatePackages()...)...),
			want: []string{
				"GOROUTINE LEAK: 1 goroutine(s) outlived the unit tests",
				"goroutine 12 [chan receive]:",
				"example.com/pkg.(*cache).enqueue(0xc0000b4000)",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := failureExcerpt(tt.log, gateTailLines)
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("excerpt does not carry %q:\n%s", want, got)
				}
			}
			if strings.Contains(got, "2026-10-04T") {
				t.Errorf("excerpt keeps the Forgejo timestamps:\n%s", got)
			}
			if n := strings.Count(got, "\n"); n > gateTailLines {
				t.Errorf("excerpt is %d lines, over the %d-line budget:\n%s", n, gateTailLines, got)
			}
		})
	}
}

// passingGatePackages is more passing package lines than the excerpt budget
// holds: a log whose report sits above them cannot reach the note by the
// no-marker tail fallback.
func passingGatePackages() []string {
	lines := make([]string, 0, 2*gateTailLines)
	for i := range 2 * gateTailLines {
		lines = append(lines, fmt.Sprintf("ok  \tgithub.com/x/later%03d\t0.1s", i))
	}
	return lines
}

// TestCandidateGateNoteNamesAReportCutBelowItsHeader: the excerpt's tail cap can
// cut a unit-tier report below its header, so the tail holds the report's
// guidance text and its closing rule line and no word of what failed. A rule
// line names no failure by itself, so the note is read from the whole log and
// carries the report's own line.
func TestCandidateGateNoteNamesAReportCutBelowItsHeader(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	rule := strings.Repeat("=", 72)
	var log strings.Builder
	log.WriteString(gateJobLog(
		runMainMarker+" actions/checkout@v4",
		"ok  \tgithub.com/x/aaa\t0.1s",
		"",
		rule,
		"GOROUTINE LEAK: 1 goroutine(s) outlived the unit tests",
		"",
		"goroutine 12 [chan receive]:",
		"example.com/pkg.(*cache).enqueue(0xc0000b4000)",
		"\t/src/pkg/cache.go:41 +0x2c",
		"",
	))
	// The header goes further from the end than the excerpt's tail cap reaches,
	// so only the whole log names it.
	for log.Len() < candidateTailBytes {
		log.WriteString(gateJobLog("ok  \tgithub.com/x/filler\t0.1s"))
	}
	log.WriteString(gateJobLog(
		"context, close its channel) and wait for it. \"created by\" names the",
		"function that started it (docs/testing.md, \"The rules\").",
		rule,
	))
	client := &fakeForgejo{
		statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
		runs:     []forgejo.ActionRun{{ID: 7, CommitSHA: sha, Status: "failure"}},
		jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}},
		log:      log.String(),
	}
	res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.State != CandidateFailed {
		t.Fatalf("state = %v, want failed (err %v)", res.State, res.Err)
	}
	if want := "GOROUTINE LEAK: 1 goroutine(s) outlived the unit tests"; !strings.Contains(res.Tail, want) {
		t.Fatalf("tail %q; want it to carry %q", res.Tail, want)
	}
	if !slices.Equal(client.limits, []int64{candidateFullLogBytes}) {
		t.Fatalf("log fetches %v; want the one read at the full-log cap", client.limits)
	}
}

// TestCandidateGateNoteNamesAHermeticReport: a run that fails only on a report
// the unit tier's test main prints names no failing test, so the report's own
// header is what has to reach the note.
func TestCandidateGateNoteNamesAHermeticReport(t *testing.T) {
	t.Parallel()
	rule := strings.Repeat("=", 72)
	tests := []struct {
		name   string
		header string
		detail []string
	}{
		{
			name:   "a hermetic tripwire report",
			header: "HERMETIC TRIPWIRE: the unit tier started git 1 time(s) under WithoutGit",
			detail: []string{"  - /tmp/a\tgit status --porcelain"},
		},
		{
			name:   "a Dolt catalog guard report",
			header: `DOLT CATALOG GUARD: database "beads" was created`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
			lines := []string{runMainMarker + " actions/checkout@v4", "ok  \tgithub.com/x/aaa\t0.1s", "", rule, tt.header}
			lines = append(lines, tt.detail...)
			lines = append(lines, "The refusal fails the run even when the code under test tolerated it.", rule)
			lines = append(lines, passingGatePackages()...)
			client := &fakeForgejo{
				statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
				runs:     []forgejo.ActionRun{{ID: 7, CommitSHA: sha, Status: "failure"}},
				jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}},
				log:      gateJobLog(lines...),
			}
			res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
			if res.State != CandidateFailed {
				t.Fatalf("state = %v, want failed (err %v)", res.State, res.Err)
			}
			for _, want := range append([]string{tt.header}, tt.detail...) {
				if !strings.Contains(res.Tail, want) {
					t.Errorf("tail does not carry %q:\n%s", want, res.Tail)
				}
			}
			if strings.Contains(res.Tail, "github.com/x/later") {
				t.Errorf("tail is the passing packages, not the report:\n%s", res.Tail)
			}
		})
	}
}

// TestCandidateGateNoteKeepsACutReportToTheLogEnd: the runner can die with a
// report still printing, leaving no rule line to close it. The note keeps the
// report to the log's last line, where the entries it names are.
func TestCandidateGateNoteKeepsACutReportToTheLogEnd(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	rule := strings.Repeat("=", 72)
	log := gateJobLog(
		runMainMarker+" actions/checkout@v4",
		"ok  \tgithub.com/x/aaa\t0.1s",
		"",
		rule,
		"SUBPROCESS TRIPWIRE: the unit tier started an external tool 2 time(s)",
		"  - /tmp/a\ttmux -L x kill-server",
		"  - /tmp/b\tps -p 1 -o args=",
	)
	client := &fakeForgejo{
		statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
		runs:     []forgejo.ActionRun{{ID: 7, CommitSHA: sha, Status: "failure"}},
		jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}},
		log:      log,
	}
	res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.State != CandidateFailed {
		t.Fatalf("state = %v, want failed (err %v)", res.State, res.Err)
	}
	if want := "  - /tmp/b\tps -p 1 -o args="; !strings.Contains(res.Tail, want) {
		t.Fatalf("tail %q; want it to carry the log's last line %q", res.Tail, want)
	}
}

// TestFailureExcerptWithoutAMarkerIsTheTail: a log that names no failure --
// the gate dying before it printed one -- still yields the last lines, and
// that fallback is bounded too.
func TestFailureExcerptWithoutAMarkerIsTheTail(t *testing.T) {
	t.Parallel()
	lines := make([]string, 0, 3*gateTailLines)
	for i := range 3 * gateTailLines {
		lines = append(lines, fmt.Sprintf("ok  \tgithub.com/x/p%03d\t0.1s", i))
	}
	got := failureExcerpt(gateJobLog(lines...), gateTailLines)
	if n := strings.Count(got, "\n"); n != gateTailLines {
		t.Errorf("excerpt is %d lines, want the %d-line tail:\n%s", n, gateTailLines, got)
	}
	if !strings.Contains(got, "github.com/x/p119") {
		t.Errorf("excerpt does not end at the log's last line:\n%s", got)
	}
	if strings.Contains(got, "github.com/x/p079") || strings.Contains(got, "2026-10-04T") {
		t.Errorf("excerpt is not the last %d stripped lines:\n%s", gateTailLines, got)
	}
}

// TestFailureExcerptStaysInBudget: a log with more failures than the budget
// holds keeps the earliest ones whole rather than every failure's name.
func TestFailureExcerptStaysInBudget(t *testing.T) {
	t.Parallel()
	var lines []string
	for i := range 2 * gateTailLines {
		lines = append(lines,
			fmt.Sprintf("--- FAIL: TestMany%d (0.00s)", i),
			fmt.Sprintf("    many_test.go:1: boom %d", i),
			fmt.Sprintf("    many_test.go:2: more %d", i),
			"FAIL\tgithub.com/x/many\t0.5s")
	}
	got := failureExcerpt(gateJobLog(lines...), gateTailLines)
	if n := strings.Count(got, "\n"); n > gateTailLines {
		t.Errorf("excerpt is %d lines, over the %d-line budget:\n%s", n, gateTailLines, got)
	}
	for _, want := range []string{"TestMany0", "many_test.go:1: boom 0", "many_test.go:2: more 0"} {
		if !strings.Contains(got, want) {
			t.Errorf("excerpt dropped the earliest failure's %q:\n%s", want, got)
		}
	}
}

// TestCandidateGateRunStatusDecidesTheRed: the run behind a red context decides
// whether the red reaches the polecat. Only a run that ran and failed is the
// work's; a run an operator cancelled — or a runner restart, or a dind recreate,
// which Forgejo reports the same way — never judged the work, so it takes the
// infra backoff instead of a rework.
func TestCandidateGateRunStatusDecidesTheRed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		run       *forgejo.ActionRun
		runsErr   error
		wantState CandidateState
		// wantErr is the run status the infra result must name; "" means the red
		// verdict stands with no error.
		wantErr string
		wantRun string
	}{
		{name: "a failed run is the work's red", run: &forgejo.ActionRun{ID: 7, Status: "failure"},
			wantState: CandidateFailed, wantRun: "failure"},
		{name: "a cancelled run is infrastructure", run: &forgejo.ActionRun{ID: 7, Status: "cancelled"},
			wantState: CandidateSilent, wantErr: "cancelled", wantRun: "cancelled"},
		{name: "a skipped run is infrastructure", run: &forgejo.ActionRun{ID: 7, Status: "skipped"},
			wantState: CandidateSilent, wantErr: "skipped", wantRun: "skipped"},
		{name: "a run that has not finished keeps today's red", run: &forgejo.ActionRun{ID: 7, Status: "running"},
			wantState: CandidateFailed, wantRun: "running"},
		{name: "no run leaves the red unverified", wantState: CandidateFailed, wantRun: "unknown"},
		{name: "a run list that cannot be read leaves the red unverified",
			runsErr: errors.New("connection refused"), wantState: CandidateFailed, wantRun: "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
			client := &fakeForgejo{
				statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
				runsErr:  tt.runsErr,
			}
			if tt.run != nil {
				tt.run.CommitSHA = sha
				client.runs = []forgejo.ActionRun{*tt.run}
			}
			res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
			if res.State != tt.wantState {
				t.Fatalf("state = %v, want %v (err %v)", res.State, tt.wantState, res.Err)
			}
			if tt.wantErr == "" {
				if res.Err != nil {
					t.Fatalf("err = %v; want the red verdict to stand with no error", res.Err)
				}
			} else if !errors.Is(res.Err, ErrCISilence) || !strings.Contains(res.Err.Error(), tt.wantErr) {
				t.Fatalf("err = %v; want one wrapping ErrCISilence and naming the %q run", res.Err, tt.wantErr)
			}
			if res.RunStatus != tt.wantRun {
				t.Fatalf("RunStatus = %q, want %q", res.RunStatus, tt.wantRun)
			}
		})
	}
}

// TestCandidateGateInfraRedEndsTheWaitAtTheFirstRead: a red whose canceled run
// an infrastructure signature claims is ErrCISilence on the first read, never a
// status-read blip retried up to the tolerance.
func TestCandidateGateInfraRedEndsTheWaitAtTheFirstRead(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{
		statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
		runs:     []forgejo.ActionRun{{ID: 7, CommitSHA: sha, Status: candidateRunCancelled}},
	}
	res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.State != CandidateSilent {
		t.Fatalf("state = %v, want silent: an infrastructure red is no verdict", res.State)
	}
	if !errors.Is(res.Err, ErrCISilence) || strings.Contains(res.Err.Error(), "consecutive") {
		t.Fatalf("err = %v; want one wrapping ErrCISilence with no retry count", res.Err)
	}
	if client.polls != 1 {
		t.Fatalf("polled %d time(s); want the infrastructure red to end the wait on the first read", client.polls)
	}
}

// TestCandidateGateSilenceIsNoVerdict: a context that never reports inside the
// wait window is ErrCISilence — the infra retry — and never a rework.
func TestCandidateGateSilenceIsNoVerdict(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{statuses: []forgejo.CommitStatus{status(forgejo.StatePending, "ci / gate (push)")}}
	res := silenceGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.State != CandidateSilent {
		t.Fatalf("state = %v, want silent", res.State)
	}
	if !errors.Is(res.Err, ErrCISilence) {
		t.Fatalf("err = %v, want one wrapping ErrCISilence", res.Err)
	}
	if client.polls < 2 {
		t.Fatalf("polled %d times; want the wait to keep asking", client.polls)
	}
}

// TestCandidateGateWaitIs20Minutes: the CI wait is 20 minutes, a gate with no
// wait of its own takes it, and a context that never reports inside the window
// is ErrCISilence — the infrastructure outcome — never a verdict on the work.
// The fake client and a millisecond-scale window stand in for
// the 20 minutes the constant names.
func TestCandidateGateWaitIs20Minutes(t *testing.T) {
	t.Parallel()
	if DefaultCandidateWaitTimeout != 20*time.Minute {
		t.Fatalf("DefaultCandidateWaitTimeout = %s, want 20m", DefaultCandidateWaitTimeout)
	}
	if got := (&CandidateGate{}).waitTimeout(); got != DefaultCandidateWaitTimeout {
		t.Fatalf("waitTimeout() = %s, want the default %s", got, DefaultCandidateWaitTimeout)
	}
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	// No statuses at all: the fake reports nothing however long the gate polls.
	client := &fakeForgejo{}
	res := silenceGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.State != CandidateSilent {
		t.Fatalf("state = %v, want the no-verdict state", res.State)
	}
	if !errors.Is(res.Err, ErrCISilence) {
		t.Fatalf("err = %v, want one wrapping ErrCISilence: a wait that outlives the window is infrastructure", res.Err)
	}
}

// TestCandidateWaitedOutNamesARunningGate: a run still running when the CI wait
// window closes is progress, not silence, not the other endings.
func TestCandidateWaitedOutNamesARunningGate(t *testing.T) {
	t.Parallel()
	pending := status(forgejo.StatePending, "ci / gate (push)")
	tests := []struct {
		name     string
		client   *fakeForgejo
		run      *forgejo.ActionRun
		canceled bool
	}{
		{name: "pending context, running run", client: &fakeForgejo{statuses: []forgejo.CommitStatus{pending}}, run: &forgejo.ActionRun{ID: 26819, Status: forgejo.RunStatusRunning}},
		{name: "absent context, running run", client: &fakeForgejo{}, run: &forgejo.ActionRun{ID: 26820, Status: forgejo.RunStatusRunning}},
		{name: "waiting run", client: &fakeForgejo{statuses: []forgejo.CommitStatus{pending}}, run: &forgejo.ActionRun{ID: 26821, Status: forgejo.RunStatusWaiting}},
		{name: "unreadable run list", client: &fakeForgejo{statuses: []forgejo.CommitStatus{pending}, runsErr: errors.New("connection refused")}},
		{name: "canceled landing", client: &fakeForgejo{statuses: []forgejo.CommitStatus{pending}, statusErrs: []error{context.Canceled}}, canceled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
			if tt.run != nil {
				tt.run.CommitSHA = sha
				tt.client.runs = []forgejo.ActionRun{*tt.run}
			}
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.canceled {
				cancel()
			}
			res := silenceGate(tt.client).Run(parent, f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
			var still *StillRunningError
			switch {
			case tt.run != nil && tt.run.Status == forgejo.RunStatusRunning:
				if res.State != CandidateSilent || res.RunStatus != forgejo.RunStatusRunning || !errors.Is(res.Err, ErrCIStillRunning) ||
					errors.Is(res.Err, ErrCISilence) || !errors.As(res.Err, &still) || still.SHA != sha || still.RunID != tt.run.ID {
					t.Fatalf("state = %v, RunStatus = %q, err = %v; want silent with a *StillRunningError for %s run %d, not ErrCISilence", res.State, res.RunStatus, res.Err, shortSHA(sha), tt.run.ID)
				}
			case tt.canceled:
				if !errors.Is(res.Err, context.Canceled) || errors.Is(res.Err, ErrCIStillRunning) || errors.Is(res.Err, ErrCISilence) {
					t.Fatalf("err = %v; want the landing's cancellation, neither sentinel", res.Err)
				}
			default:
				if !errors.Is(res.Err, ErrCISilence) || errors.Is(res.Err, ErrCIStillRunning) {
					t.Fatalf("err = %v; want ErrCISilence", res.Err)
				}
			}
		})
	}
}

// TestCandidateGateWindowComesFromTheSeam: with windowContext set, the wait runs
// under the seam's context, asked for the gate's wait timeout. A window that is
// already canceled ends the wait after one read with ErrCISilence; a window that
// never expires lets a passing run pass. The timer seam never fires, so only the
// window can end a wait, and the test reads no clock.
func TestCandidateGateWindowComesFromTheSeam(t *testing.T) {
	t.Parallel()
	canceled := func(parent context.Context) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(parent)
		cancel()
		return ctx, cancel
	}
	never := func(parent context.Context) (context.Context, context.CancelFunc) {
		return parent, func() {}
	}
	tests := []struct {
		name        string
		window      func(context.Context) (context.Context, context.CancelFunc)
		state       forgejo.CommitState
		wantState   CandidateState
		wantSilence bool
	}{
		{name: "a canceled window ends the wait", window: canceled, state: forgejo.StatePending, wantState: CandidateSilent, wantSilence: true},
		{name: "a window that never expires lets a pass", window: never, state: forgejo.StateSuccess, wantState: CandidatePassed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
			client := &fakeForgejo{statuses: []forgejo.CommitStatus{status(tt.state, "ci / gate (push)")}}
			gate := fastGate(client)
			gate.waitTimer = func(time.Duration) <-chan time.Time { return make(chan time.Time) }
			var asked time.Duration
			gate.windowContext = func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
				asked = d
				return tt.window(parent)
			}
			res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
			if want := gate.waitTimeout(); asked != want {
				t.Fatalf("window asked for %s; want the gate's wait timeout %s", asked, want)
			}
			if client.polls != 1 {
				t.Fatalf("polled %d times; want the window to end the wait after one read", client.polls)
			}
			if res.State != tt.wantState {
				t.Fatalf("state = %v, want %v", res.State, tt.wantState)
			}
			if tt.wantSilence && !errors.Is(res.Err, ErrCISilence) {
				t.Fatalf("err = %v, want one wrapping ErrCISilence", res.Err)
			}
			if !tt.wantSilence && res.Err != nil {
				t.Fatalf("Run: %v", res.Err)
			}
		})
	}
}

// TestCandidateGateFastGateHasNoRealWindow: fastGate's window never closes by
// itself. Asked for a one-nanosecond window it hands back an open context with
// no deadline, and its WaitTimeout stays zero. silenceGate keeps the real 200 ms
// window and no seam. The check reads the deadline rather than waiting for
// expiry, so it reads no clock and cannot race a loaded scheduler.
func TestCandidateGateFastGateHasNoRealWindow(t *testing.T) {
	t.Parallel()
	ctx, cancel := fastGate(&fakeForgejo{}).waitWindow(context.Background(), time.Nanosecond)
	defer cancel()
	if _, ok := ctx.Deadline(); ok {
		t.Fatal("fastGate's window carries a deadline; want the window that never closes")
	}
	if ctx.Err() != nil {
		t.Fatalf("fastGate's window is closed: %v", ctx.Err())
	}
	if w := fastGate(&fakeForgejo{}).WaitTimeout; w != 0 {
		t.Fatalf("fastGate WaitTimeout = %s; want zero", w)
	}
	silence := silenceGate(&fakeForgejo{})
	if silence.windowContext != nil {
		t.Fatal("silenceGate sets a window seam; want the real window")
	}
	if silence.WaitTimeout != 200*time.Millisecond {
		t.Fatalf("silenceGate WaitTimeout = %s; want 200ms", silence.WaitTimeout)
	}
}

// TestCandidateGateFastGateBoundsAStuckWait: fastGate's window never closes, so
// a status that stays pending would poll for as long as the test binary runs.
// Past its read budget every read fails, and the tolerance ends the wait with
// that read error: not silence, and not a hang.
func TestCandidateGateFastGateBoundsAStuckWait(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{statuses: []forgejo.CommitStatus{status(forgejo.StatePending, "ci / gate (push)")}}
	res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err == nil || errors.Is(res.Err, ErrCISilence) || !strings.Contains(res.Err.Error(), "consecutive") {
		t.Fatalf("err = %v; want the stuck wait to end in the status-read error past the budget", res.Err)
	}
	if res.State != CandidateSilent {
		t.Fatalf("state = %v, want no verdict", res.State)
	}
}

// TestCandidateGateAPIFailureIsNotAVerdict: a Forgejo that answers with an
// error on every read exhausts the tolerance and fails the landing into the
// infra path rather than stalling it.
func TestCandidateGateAPIFailureIsNotAVerdict(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	res := fastGate(&fakeForgejo{err: errors.New("connection refused")}).
		Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err == nil || !strings.Contains(res.Err.Error(), "connection refused") {
		t.Fatalf("err = %v, want the API failure", res.Err)
	}
	if res.State != CandidateSilent {
		t.Fatalf("state = %v, want no verdict", res.State)
	}
}

// TestCandidateGateAbsorbsTransientStatusErrors: a status read that comes back
// an error is not a verdict. Two blips in a row, then the required context
// reporting success, must still take the verdict without touching the
// candidate.
func TestCandidateGateAbsorbsTransientStatusErrors(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{
		statusErrs: []error{errors.New("forgejo: GET statuses returned 502"), errors.New("context deadline exceeded")},
		statuses:   []forgejo.CommitStatus{status(forgejo.StateSuccess, "ci / gate (push)")},
	}
	gate := fastGate(client)
	var log strings.Builder
	gate.Out = &log

	res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err != nil {
		t.Fatalf("Run: %v; two blips must not end the wait", res.Err)
	}
	if res.State != CandidatePassed {
		t.Fatalf("state = %v, want passed: the success after the blips is the verdict", res.State)
	}
	if got := f.git.Ref(f.origin, "refs/heads/land/gt-abc"); got != sha {
		t.Fatalf("origin land/gt-abc = %s, want the pushed %s: no blip discards the candidate", got, sha)
	}
	if client.polls != 3 {
		t.Fatalf("polled %d time(s), want the two blips and the success", client.polls)
	}
	for _, want := range []string{"502", "context deadline exceeded"} {
		if !strings.Contains(log.String(), want) {
			t.Fatalf("log %q; want every tolerated read error logged (%q)", log.String(), want)
		}
	}
}

// TestCandidateGateNonConsecutiveBlipsDoNotAddUp: a good read clears the blip
// count, so errors separated by reads that report nothing do not add up to a
// give-up — they are a long wait, not a broken Forgejo.
func TestCandidateGateNonConsecutiveBlipsDoNotAddUp(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	// A blip on every other read, and the last read reports success. Were the
	// count cumulative rather than consecutive, the fourth blip would have
	// ended the wait.
	client := &fakeForgejo{statuses: []forgejo.CommitStatus{
		status(forgejo.StatePending, "ci / gate (push)"),
		status(forgejo.StatePending, "ci / gate (push)"),
		status(forgejo.StatePending, "ci / gate (push)"),
		status(forgejo.StateSuccess, "ci / gate (push)"),
	}}
	gate := fastGate(&blipAfterReads{CandidateStatus: client, blipAt: map[int]error{
		2: errors.New("forgejo: GET statuses returned 502"),
		4: errors.New("connection reset by peer"),
		6: errors.New("context deadline exceeded"),
		8: errors.New("forgejo: GET statuses returned 502"),
	}})
	// Four blips separated by four pending reads take nine polls to play out;
	// the window is wide enough that the interleaving, not the silence window,
	// decides the outcome.
	res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err != nil {
		t.Fatalf("Run: %v; non-consecutive blips must not add up", res.Err)
	}
	if res.State != CandidatePassed {
		t.Fatalf("state = %v, want passed", res.State)
	}
}

// blipAfterReads fails the nth read (1-based) with the mapped error and
// delegates every other read to the status source it embeds. It lets a test
// interleave errors and pending reads, which fakeForgejo's single status
// sequence cannot.
type blipAfterReads struct {
	CandidateStatus
	blipAt map[int]error
	reads  int
}

func (b *blipAfterReads) CombinedStatus(ctx context.Context, owner, repo, ref string) (*forgejo.CombinedStatus, error) {
	b.reads++
	if err, ok := b.blipAt[b.reads]; ok {
		return nil, err
	}
	return b.CandidateStatus.CombinedStatus(ctx, owner, repo, ref)
}

// pollLines counts the "has not reported" lines a gate writes before a pass.
func pollLines(t *testing.T, client CandidateStatus) int {
	t.Helper()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	gate := fastGate(client)
	var log strings.Builder
	gate.Out = &log
	res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.State != CandidatePassed {
		t.Fatalf("state = %v, want passed", res.State)
	}
	return strings.Count(log.String(), "has not reported")
}

// pollReadLog is the gate's log writer for a position check: each poll line
// records the status read count at the moment it is written, so a test reads
// the cadence by which silent read wrote the line.
type pollReadLog struct {
	client *fakeForgejo
	reads  []int
}

func (p *pollReadLog) Write(b []byte) (int, error) {
	if strings.Contains(string(b), "has not reported") {
		p.client.mu.Lock()
		defer p.client.mu.Unlock()
		p.reads = append(p.reads, p.client.polls)
	}
	return len(b), nil
}

// TestCandidateGatePollLogsEveryFifthRead: ten silent reads then a pass. The
// poll line is written on silent reads 1 and 6 and on no other: a fourth-read
// cadence would also write it on 5 and 9, which a line count cannot tell apart.
func TestCandidateGatePollLogsEveryFifthRead(t *testing.T) {
	t.Parallel()
	pending := status(forgejo.StatePending, "ci / gate (push)")
	statuses := append(slices.Repeat([]forgejo.CommitStatus{pending}, 10), status(forgejo.StateSuccess, "ci / gate (push)"))
	client := &fakeForgejo{statuses: statuses}
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	log := &pollReadLog{client: client}
	gate := fastGate(client)
	gate.Out = log
	res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.State != CandidatePassed {
		t.Fatalf("state = %v, want passed", res.State)
	}
	if client.polls != 11 {
		t.Fatalf("%d status reads, want ten silent reads and the pass on the eleventh", client.polls)
	}
	if !slices.Equal(log.reads, []int{1, 6}) {
		t.Fatalf("poll line written on status reads %v, want [1 6]: the first silent read and the sixth, and no other", log.reads)
	}
}

// TestCandidateGatePollLogsResetOnError: an error between silent reads makes the
// next silent read write the line again.
func TestCandidateGatePollLogsResetOnError(t *testing.T) {
	t.Parallel()
	pending := status(forgejo.StatePending, "ci / gate (push)")
	statuses := append(slices.Repeat([]forgejo.CommitStatus{pending}, 3), status(forgejo.StateSuccess, "ci / gate (push)"))
	gate := &blipAfterReads{CandidateStatus: &fakeForgejo{statuses: statuses}, blipAt: map[int]error{3: errors.New("connection reset by peer")}}
	if got := pollLines(t, gate); got != 2 {
		t.Fatalf("%d poll line(s), want the first read's and the one after the error", got)
	}
}

// TestCandidateGatePollIntervals: a read with no verdict is followed by the 3 s
// poll interval, a read error by the 15 s error interval, and a set
// PollInterval overrides both.
func TestCandidateGatePollIntervals(t *testing.T) {
	t.Parallel()
	if DefaultCandidatePollInterval != 3*time.Second || DefaultCandidateErrorPollInterval != 15*time.Second {
		t.Fatalf("defaults = %s and %s, want 3s and 15s", DefaultCandidatePollInterval, DefaultCandidateErrorPollInterval)
	}
	pending := status(forgejo.StatePending, "ci / gate (push)")
	passed := status(forgejo.StateSuccess, "ci / gate (push)")
	for _, tt := range []struct {
		poll time.Duration
		blip bool
		want time.Duration
	}{
		{0, false, 3 * time.Second},
		{0, true, 15 * time.Second},
		{time.Millisecond, false, time.Millisecond},
		{time.Millisecond, true, time.Millisecond},
	} {
		client := &fakeForgejo{statuses: []forgejo.CommitStatus{pending, passed}}
		if tt.blip {
			client.statusErrs = []error{errors.New("connection reset by peer")}
		}
		gate := fastGate(client)
		gate.PollInterval = tt.poll
		var waits []time.Duration
		gate.waitTimer = func(d time.Duration) <-chan time.Time {
			waits = append(waits, d)
			fired := make(chan time.Time)
			close(fired)
			return fired
		}
		res := gate.wait(context.Background(), GateWorkflow{Name: "ci", Job: "gate"}, CandidateResult{Branch: "land/gt-abc"})
		if res.State != CandidatePassed || len(waits) != 1 || waits[0] != tt.want {
			t.Fatalf("poll=%s blip=%v: state = %v, waits = %v; want passed and [%s]", tt.poll, tt.blip, res.State, waits, tt.want)
		}
	}
}

// TestCandidateGateGivesUpAfterTheTolerance: errors past the tolerance are not
// a wait that never ends; the landing takes the infra path with the last
// error.
func TestCandidateGateGivesUpAfterTheTolerance(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	blip := errors.New("forgejo: GET statuses returned 502")
	client := &fakeForgejo{
		statusErrs: []error{blip, blip, blip, blip, blip},
		statuses:   []forgejo.CommitStatus{status(forgejo.StateSuccess, "ci / gate (push)")},
	}
	res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err == nil {
		t.Fatal("errors past the tolerance must end the wait")
	}
	if !errors.Is(res.Err, blip) {
		t.Fatalf("err = %v, want the last status read error", res.Err)
	}
	if !strings.Contains(res.Err.Error(), "consecutive") {
		t.Fatalf("err = %q; want it to say the reads failed in a row", res.Err)
	}
	if res.State != CandidateSilent {
		t.Fatalf("state = %v, want no verdict: a blip is never a verdict on the work", res.State)
	}
	if errors.Is(res.Err, ErrCISilence) {
		t.Fatalf("err = %v; giving up on the reads is not the wait reporting nothing", res.Err)
	}
	if client.polls != candidateStatusErrorTolerance+1 {
		t.Fatalf("polled %d time(s), want the tolerance plus the read that gives up", client.polls)
	}
}

// TestCandidateGatePollErrorToleranceUnchanged pins the tolerated outage at
// candidateStatusErrorTolerance consecutive read errors: they are retried, the
// one past them fails, and a good read between errors clears the count.
// Mutation: reset the count on every read and the past-the-tolerance case passes.
func TestCandidateGatePollErrorToleranceUnchanged(t *testing.T) {
	t.Parallel()
	blip := errors.New("forgejo: GET statuses returned 502")
	pending := status(forgejo.StatePending, "ci / gate (push)")
	passed := status(forgejo.StateSuccess, "ci / gate (push)")
	// waitOnce drives the production wait on an instant poll timer.
	waitOnce := func(client CandidateStatus) CandidateResult {
		gate := fastGate(client)
		gate.waitTimer = func(time.Duration) <-chan time.Time {
			fired := make(chan time.Time)
			close(fired)
			return fired
		}
		return gate.wait(context.Background(), GateWorkflow{Name: "ci", Job: "gate"}, CandidateResult{Branch: "land/gt-abc"})
	}

	tolerated := &fakeForgejo{statusErrs: slices.Repeat([]error{blip}, candidateStatusErrorTolerance), statuses: []forgejo.CommitStatus{passed}}
	if res := waitOnce(tolerated); res.Err != nil || res.State != CandidatePassed {
		t.Fatalf("%d consecutive errors: state = %v, err = %v; the tolerance's own reads must still reach the verdict",
			candidateStatusErrorTolerance, res.State, res.Err)
	}

	past := &fakeForgejo{statusErrs: slices.Repeat([]error{blip}, candidateStatusErrorTolerance+1), statuses: []forgejo.CommitStatus{passed}}
	res := waitOnce(past)
	if res.Err == nil || !errors.Is(res.Err, blip) || !strings.Contains(res.Err.Error(), "consecutive") || res.State != CandidateSilent || past.polls != candidateStatusErrorTolerance+1 {
		t.Fatalf("state = %v after %d poll(s), err = %v; want the consecutive-errors failure past the tolerance as no verdict",
			res.State, past.polls, res.Err)
	}

	// A good read between the errors clears the count, so the tolerance has to
	// run out again behind it rather than on the first error past it.
	blipAt := map[int]error{}
	for i := 1; i <= 2*candidateStatusErrorTolerance+2; i++ {
		if i != candidateStatusErrorTolerance+1 {
			blipAt[i] = blip
		}
	}
	reset := &blipAfterReads{CandidateStatus: &fakeForgejo{statuses: []forgejo.CommitStatus{pending}}, blipAt: blipAt}
	res = waitOnce(reset)
	if res.Err == nil || !strings.Contains(res.Err.Error(), "consecutive") || reset.reads != 2*candidateStatusErrorTolerance+2 {
		t.Fatalf("reads = %d, state = %v, err = %v; want the pending read to clear the count and a give-up on read %d",
			reset.reads, res.State, res.Err, 2*candidateStatusErrorTolerance+2)
	}
}

// TestCandidateGateFailedStatusEndsTheWaitImmediately: a status that reported a
// failure is a verdict, not a blip. It is not retried, even with blips left in
// the tolerance.
func TestCandidateGateFailedStatusEndsTheWaitImmediately(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{
		statusErrs: []error{errors.New("forgejo: GET statuses returned 502")},
		statuses:   []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
		runs:       []forgejo.ActionRun{{ID: 7, CommitSHA: sha, Status: "failure"}},
		jobs:       []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}},
		log:        gateJobLog("⭐ Run Main actions/checkout@v4", "make gate", "--- FAIL: TestThing"),
	}
	res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err != nil {
		t.Fatalf("Run: %v", res.Err)
	}
	if res.State != CandidateFailed {
		t.Fatalf("state = %v, want failed: a reported failure is the verdict", res.State)
	}
	if client.polls != 2 {
		t.Fatalf("polled %d time(s); want the blip then the red read that ends the wait", client.polls)
	}
}

// TestCandidateGateWithoutTheWorkflowFailsClosed: the context cannot be
// derived from a tree with no gate workflow, and a guess would poll a status
// nobody posts.
func TestCandidateGateWithoutTheWorkflowFailsClosed(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	res := fastGate(&fakeForgejo{}).Run(context.Background(), f.git.Open(f.repo), t.TempDir(), f.work, sha)
	if res.Err == nil || !strings.Contains(res.Err.Error(), "gate workflow") {
		t.Fatalf("err = %v, want the missing workflow", res.Err)
	}
	if got := f.git.Ref(f.origin, "refs/heads/land/gt-abc"); got != "" {
		t.Fatalf("origin land/gt-abc = %s; nothing should be pushed without a derivable context", got)
	}
}

// TestCandidateGateVerifyReported is the startup check: a required context
// that has never reported is caught before a landing waits on it.
func TestCandidateGateVerifyReported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	missing := fastGate(&fakeForgejo{statuses: []forgejo.CommitStatus{status(forgejo.StateSuccess, "ci / other (push)")}})
	if err := missing.VerifyReported(ctx, "abc", "ci / gate (push)"); err == nil {
		t.Fatal("a context absent from the commit's statuses must be reported")
	}
	present := fastGate(&fakeForgejo{statuses: []forgejo.CommitStatus{status(forgejo.StateSuccess, "ci / gate (push)")}})
	if err := present.VerifyReported(ctx, "abc", "ci / gate (push)"); err != nil {
		t.Fatalf("VerifyReported: %v", err)
	}
}

// fakeCandidate stands in for the Forgejo gate inside Land, so a test drives a
// verdict without a repository or an HTTP server.
type fakeCandidate struct {
	calls []Work
	dirs  []string
	res   CandidateResult
	// discarded is the branch of every Discard call Land made.
	discarded []string
}

func (c *fakeCandidate) Run(_ context.Context, _ Repo, dir string, w Work, head string) CandidateResult {
	c.calls = append(c.calls, w)
	c.dirs = append(c.dirs, dir)
	res := c.res
	if res.Branch == "" {
		res.Branch = w.Candidate()
	}
	if res.SHA == "" {
		res.SHA = head
	}
	return res
}

func (c *fakeCandidate) Discard(_ context.Context, _ Work, res CandidateResult) {
	c.discarded = append(c.discarded, res.Branch)
}

// TestLandLandsThroughTheCandidateGate: a rig with a candidate gate pushes the
// merge candidate and takes its CI verdict instead of running the local gate.
func TestLandLandsThroughTheCandidateGate(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	cand := &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
	l.Candidate = cand

	res, err := l.Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land: %v", err)
	}
	if len(f.gate.dirs) != 0 {
		t.Fatalf("the local gate ran %d time(s) on a rig landing through CI", len(f.gate.dirs))
	}
	if len(cand.calls) != 1 {
		t.Fatalf("the candidate gate ran %d time(s), want once", len(cand.calls))
	}
	if len(cand.discarded) != 0 {
		t.Fatalf("discarded %v; a merged candidate's branch is the merger's to delete", cand.discarded)
	}
	if got := cand.calls[0]; got.CandidateBranch != "land/gt-abc" || got.CandidateHead != res.LandedCommit {
		t.Fatalf("Work handed to the gate = %+v; want the candidate land/gt-abc@%s", got, res.LandedCommit)
	}
	if got := f.originMain(); got != res.LandedCommit {
		t.Fatalf("origin/main = %s, want the landed %s", got, res.LandedCommit)
	}
	if res.Gate.Passed != true || len(res.Gate.Steps) != 1 || res.Gate.Steps[0].Name != StageCI {
		t.Fatalf("result gate = %+v; want one passing ci step", res.Gate)
	}
}

// TestLandCandidateRedNoteCarriesFailedTests: a red candidate verdict's failed
// tests, their two facts and the dropped count are written into the rejection
// note the bead carries.
func TestLandCandidateRedNoteCarriesFailedTests(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	l.Candidate = &fakeCandidate{res: CandidateResult{
		State: CandidateFailed, Context: "ci / gate (push)", Tail: "--- FAIL: TestThing\n", Pushed: true,
		FailedTests:     []FailedTest{{Pkg: "github.com/x/a", Test: "TestThing", OnBase: "no", FileChanged: "yes"}},
		FailedTestsRead: FailedTestsNamed,
	}}

	_, err := l.Land(context.Background(), f.work)
	f.assertRejected(t, err, RejectGate, LabelRework)
	want := "\nFailed test: github.com/x/a TestThing (on base: no; file changed by branch: yes)\n"
	if notes := f.bead().Notes; !strings.Contains(notes, want) {
		t.Fatalf("the rejection note lacks the failed test %q:\n%s", want, notes)
	}
}

// TestLandCandidateRedNoteRecordsTheTargetItBuiltOn: a red gate's rejection note
// names the target tip the merged tree was built on, so gt done can tell later
// whether the target has moved past the tip the gate ran on.
func TestLandCandidateRedNoteRecordsTheTargetItBuiltOn(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	l.Candidate = &fakeCandidate{res: CandidateResult{
		State: CandidateFailed, Context: "ci / gate (push)", Tail: "--- FAIL: TestThing\n", Pushed: true}}

	_, err := l.Land(context.Background(), f.work)
	f.assertRejected(t, err, RejectGate, LabelRework)
	if want := "\nTarget tip: " + f.originMain(); !strings.Contains(f.bead().Notes, want) {
		t.Fatalf("the rejection note does not record the target tip the gate ran on (want %q):\n%s", want, f.bead().Notes)
	}
}

// TestLandCandidateRedIsReworkWithTheLogTail: a red CI verdict comes back as
// a gate rework the polecat resumes from, carrying the job log, and the
// candidate branch it pushed is deleted: the landing ended without merging it.
func TestLandCandidateRedIsReworkWithTheLogTail(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	cand := &fakeCandidate{res: CandidateResult{
		State: CandidateFailed, Context: "ci / gate (push)", Tail: "--- FAIL: TestThing\n", Pushed: true}}
	l.Candidate = cand

	_, err := l.Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectGate, LabelRework)
	if !strings.Contains(rej.Reason, "ci / gate (push)") {
		t.Fatalf("reason %q; want it to name the failing context", rej.Reason)
	}
	if !strings.Contains(f.bead().Notes, "--- FAIL: TestThing") {
		t.Fatalf("the rejection note carries no job log tail:\n%s", f.bead().Notes)
	}
	if !slices.Equal(cand.discarded, []string{"land/gt-abc"}) {
		t.Fatalf("discarded %v; want the branch the red gate pushed", cand.discarded)
	}
}

// TestLandReportsTheCIGateFailure: a red candidate verdict is handed to the
// CI-failure watch as the gate reads it — the bead, the job log tail, and the
// tests parsed out of the tail — and a green verdict reports nothing.
func TestLandReportsTheCIGateFailure(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	tail := "=== RUN   TestThing\n--- FAIL: TestThing (0.00s)\nFAIL\nFAIL\tgithub.com/x/a\t0.1s\n"
	cand := &fakeCandidate{res: CandidateResult{
		State: CandidateFailed, Context: "ci / gate (push)", Tail: tail, Pushed: true}}
	l.Candidate = cand
	var got []CIFailure
	l.CIFailure = func(f CIFailure) { got = append(got, f) }

	_, err := l.Land(context.Background(), f.work)
	f.assertRejected(t, err, RejectGate, LabelRework)
	if len(got) != 1 {
		t.Fatalf("CIFailure called %d time(s), want once", len(got))
	}
	if got[0].Bead != "gt-abc" || got[0].Tail != tail {
		t.Errorf("CIFailure = %+v, want the bead and the job log tail", got[0])
	}
	if want := []TestFailure{{Package: "github.com/x/a", Test: "TestThing"}}; !slices.Equal(got[0].Tests, want) {
		t.Errorf("CIFailure tests = %v, want %v", got[0].Tests, want)
	}
}

// TestLandReportsNoCIGateFailureForAGreenCandidate: only a red verdict is a
// failure to watch; a green one reports nothing.
func TestLandReportsNoCIGateFailureForAGreenCandidate(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	cand := &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
	l.Candidate = cand
	var calls int
	l.CIFailure = func(CIFailure) { calls++ }

	if _, err := l.Land(context.Background(), f.work); err != nil {
		t.Fatalf("Land: %v", err)
	}
	if calls != 0 {
		t.Errorf("CIFailure called %d time(s) on a green candidate, want none", calls)
	}
}

// TestLandCandidateSilenceIsInfrastructure: CI reporting nothing is the infra
// retry, not a rejection the polecat would be sent back to fix — and the
// candidate branch it pushed goes with the infra outcome.
func TestLandCandidateSilenceIsInfrastructure(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	cand := &fakeCandidate{res: CandidateResult{
		State: CandidateSilent, Context: "ci / gate (push)", Err: ErrCISilence, Pushed: true}}
	l.Candidate = cand

	_, err := l.Land(context.Background(), f.work)
	var infra *InfraError
	if !errors.As(err, &infra) || !errors.Is(err, ErrCISilence) {
		t.Fatalf("Land error = %T %v, want an *InfraError wrapping ErrCISilence", err, err)
	}
	if infra.Stage != StageCI {
		t.Fatalf("stage = %q, want %q", infra.Stage, StageCI)
	}
	if !slices.Equal(cand.discarded, []string{"land/gt-abc"}) {
		t.Fatalf("discarded %v; want the branch the silent gate pushed", cand.discarded)
	}
	f.assertUntouched(t)
}

// recordLogPass and recordLogRed are gate job logs with the stage markers
// ParseGateRunLog reads: setup 3s, lint 2s, build 4s, unit wall 139s.
const recordLogPass = "2026-11-19T10:00:00Z " + runnerTaskLine + "\n" +
	"2026-11-19T10:00:03Z lint: golangci-lint run\n" +
	"2026-11-19T10:00:05Z gate: build (go build ./...)\n" +
	"2026-11-19T10:00:09Z gate: unit tier (every package)\n" +
	"2026-11-19T10:02:28Z gate: PASSED in 139s wall\n"

const recordLogRed = "2026-11-19T10:00:00Z " + runnerTaskLine + "\n" +
	"⭐ Run Main actions/checkout@v4\n" +
	"2026-11-19T10:00:03Z lint: golangci-lint run\n" +
	"2026-11-19T10:00:05Z gate: build (go build ./...)\n" +
	"2026-11-19T10:00:09Z gate: unit tier (every package)\n" +
	"--- FAIL: TestThing\n" +
	"2026-11-19T10:02:28Z gate: FAILED at unit tier (Go suite, exit 1) after 139s wall\n"

// recordRun is the run that tested sha: queued 10s, run for 140s.
func recordRun(sha, status string) forgejo.ActionRun {
	return forgejo.ActionRun{ID: 7, CommitSHA: sha, Status: status,
		Created: "2026-11-19T10:00:00Z", Started: "2026-11-19T10:00:10Z", Stopped: "2026-11-19T10:02:30Z"}
}

// TestCandidateGateRecordsAPass: a passing gate hands one row to Recorder,
// carrying the job log's stage times and verdict and the run's queue and run
// seconds, and the verdict is passed.
func TestCandidateGateRecordsAPass(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{
		statuses: []forgejo.CommitStatus{status(forgejo.StateSuccess, "ci / gate (push)")},
		runs:     []forgejo.ActionRun{recordRun(sha, "success")},
		jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "success"}},
		log:      recordLogPass,
	}
	at := time.Date(2026, 11, 19, 10, 3, 0, 0, time.UTC)
	var recs []GateRun
	gate := fastGate(client)
	gate.Now = func() time.Time { return at }
	gate.Recorder = func(r GateRun) { recs = append(recs, r) }

	res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err != nil || res.State != CandidatePassed {
		t.Fatalf("Run = state %v err %v; want passed with no error", res.State, res.Err)
	}
	want := GateRun{TS: at, Rig: "gastown", Bead: "gt-abc", SHA: sha, RunID: "7", Runner: "unknown",
		QueueS: 10, RunS: 140, SetupS: 3, LintS: 2, BuildS: 4, UnitWallS: 139, Passed: true}
	if len(recs) != 1 || !reflect.DeepEqual(recs[0], want) {
		t.Fatalf("recorded %+v; want exactly one row %+v", recs, want)
	}
}

// TestCandidateGateRecordsAPassWithFailedLogRead: a passing gate whose job log
// cannot be read still records Passed: the verdict is the gate's.
func TestCandidateGateRecordsAPassWithFailedLogRead(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{
		statuses: []forgejo.CommitStatus{status(forgejo.StateSuccess, "ci / gate (push)")},
		runs:     []forgejo.ActionRun{recordRun(sha, "success")},
		jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "success"}},
		logErr:   errors.New("log unreadable"),
	}
	at := time.Date(2026, 11, 19, 10, 3, 0, 0, time.UTC)
	var recs []GateRun
	gate := fastGate(client)
	gate.Now = func() time.Time { return at }
	gate.Recorder = func(r GateRun) { recs = append(recs, r) }

	res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err != nil || res.State != CandidatePassed {
		t.Fatalf("Run = state %v err %v; want passed with no error", res.State, res.Err)
	}
	want := GateRun{TS: at, Rig: "gastown", Bead: "gt-abc", SHA: sha, RunID: "7", Runner: "unknown",
		QueueS: 10, RunS: 140, Passed: true}
	if len(recs) != 1 || !reflect.DeepEqual(recs[0], want) {
		t.Fatalf("recorded %+v; want exactly one row %+v", recs, want)
	}
}

// TestCandidateGateRecordsAPassWithFailedRunRead: a passing gate whose run cannot
// be read still records Passed, with queue_s and run_s of -1, unmeasured and
// never 0. The verdict is the gate's, and the failed read is logged.
func TestCandidateGateRecordsAPassWithFailedRunRead(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{
		statuses: []forgejo.CommitStatus{status(forgejo.StateSuccess, "ci / gate (push)")},
		runsErr:  errors.New("runs unreadable"),
	}
	at := time.Date(2026, 11, 19, 10, 3, 0, 0, time.UTC)
	var recs []GateRun
	var out strings.Builder
	gate := fastGate(client)
	gate.Now = func() time.Time { return at }
	gate.Out = &out
	gate.Recorder = func(r GateRun) { recs = append(recs, r) }

	res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err != nil || res.State != CandidatePassed {
		t.Fatalf("Run = state %v err %v; want passed with no error: the verdict is the gate's", res.State, res.Err)
	}
	want := GateRun{TS: at, Rig: "gastown", Bead: "gt-abc", SHA: sha, QueueS: -1, RunS: -1, Passed: true}
	if len(recs) != 1 || !reflect.DeepEqual(recs[0], want) {
		t.Fatalf("recorded %+v; want exactly one row %+v", recs, want)
	}
	if !strings.Contains(out.String(), "could not be read for its gate record: runs unreadable") {
		t.Fatalf("output %q; want the failed run read logged", out.String())
	}
}

// TestCandidateGateRecordsARed: a red gate records its row whichever read
// fails, and the verdict stays failed with no error. A log that cannot be read
// leaves its stage times zero; a run that cannot be read is covered by
// TestCandidateGateRecordsFailedRunRead.
func TestCandidateGateRecordsARed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		client     func(sha string) *fakeForgejo
		want       GateRun
		wantLogged string
	}{
		{
			name: "readable log",
			client: func(sha string) *fakeForgejo {
				return &fakeForgejo{runs: []forgejo.ActionRun{recordRun(sha, "failure")},
					jobs: []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}}, log: recordLogRed}
			},
			want: GateRun{RunID: "7", Runner: "unknown", QueueS: 10, RunS: 140, SetupS: 3, LintS: 2, BuildS: 4, UnitWallS: 139, FailedCheck: "unit tier", FailedTestsRead: FailedTestsNoneNamed},
		},
		{
			name: "failed log read",
			client: func(sha string) *fakeForgejo {
				return &fakeForgejo{runs: []forgejo.ActionRun{recordRun(sha, "failure")},
					jobs: []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}}, logErr: errors.New("log unreadable")}
			},
			want:       GateRun{RunID: "7", Runner: "unknown", QueueS: 10, RunS: 140, FailedCheck: "unknown", FailedTestsRead: FailedTestsLogUnreadable},
			wantLogged: "for its gate record: log unreadable",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newLandFixture(t)
			sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
			client := tc.client(sha)
			client.statuses = []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")}
			at := time.Date(2026, 11, 19, 10, 3, 0, 0, time.UTC)
			var recs []GateRun
			var out strings.Builder
			gate := fastGate(client)
			gate.Now = func() time.Time { return at }
			gate.Out = &out
			gate.Recorder = func(r GateRun) { recs = append(recs, r) }

			res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
			if res.Err != nil || res.State != CandidateFailed {
				t.Fatalf("Run = state %v err %v; want failed with no error: the verdict is the work's", res.State, res.Err)
			}
			want := tc.want
			want.TS, want.Rig, want.Bead, want.SHA = at, "gastown", "gt-abc", sha
			if len(recs) != 1 || !reflect.DeepEqual(recs[0], want) {
				t.Fatalf("recorded %+v; want exactly one row %+v", recs, want)
			}
			if tc.wantLogged == "" && strings.Contains(out.String(), "for its gate record") {
				t.Fatalf("output %q; want no read failure logged", out.String())
			}
			if tc.wantLogged != "" && !strings.Contains(out.String(), tc.wantLogged) {
				t.Fatalf("output %q; want the failed read logged: %q", out.String(), tc.wantLogged)
			}
		})
	}
}

// TestCandidateGateRecordsFailedRunRead: a red gate whose run cannot be read
// records queue_s and run_s as -1, unmeasured, never 0: a zero would read as a
// run that started and stopped at once. The failed read is logged and the
// verdict stays failed.
func TestCandidateGateRecordsFailedRunRead(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{
		statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
		runsErr:  errors.New("runs unreadable"),
	}
	at := time.Date(2026, 11, 19, 10, 3, 0, 0, time.UTC)
	var recs []GateRun
	var out strings.Builder
	gate := fastGate(client)
	gate.Now = func() time.Time { return at }
	gate.Out = &out
	gate.Recorder = func(r GateRun) { recs = append(recs, r) }

	res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err != nil || res.State != CandidateFailed {
		t.Fatalf("Run = state %v err %v; want failed with no error: the verdict is the work's", res.State, res.Err)
	}
	want := GateRun{TS: at, Rig: "gastown", Bead: "gt-abc", SHA: sha, QueueS: -1, RunS: -1, FailedCheck: "unknown", FailedTestsRead: FailedTestsLogUnreadable}
	if len(recs) != 1 || !reflect.DeepEqual(recs[0], want) {
		t.Fatalf("recorded %+v; want exactly one row %+v", recs, want)
	}
	if !strings.Contains(out.String(), "could not be read for its gate record: runs unreadable") {
		t.Fatalf("output %q; want the failed run read logged", out.String())
	}
}

// TestCandidateGateRecordsTheRunnerLabel: the row records the first runs_on label
// of the run's first job, and a failed job read records "unknown" and keeps the
// run id.
func TestCandidateGateRecordsTheRunnerLabel(t *testing.T) {
	t.Parallel()
	const sha = "c0ffee"
	tests := []struct {
		name   string
		client *fakeForgejo
		want   string
	}{
		{
			name: "a job on ci-aux records its label",
			client: &fakeForgejo{runs: []forgejo.ActionRun{{ID: 7, CommitSHA: sha}},
				jobs: []forgejo.ActionRunJob{
					{ID: 9, RunID: 7, Name: "gate", RunsOn: []string{"ci-aux", "ci"}},
					{ID: 10, RunID: 7, Name: "other", RunsOn: []string{"other-runner"}},
				},
				log: recordLogPass},
			want: "ci-aux",
		},
		{
			name:   "a failed job read records unknown",
			client: &fakeForgejo{runs: []forgejo.ActionRun{{ID: 7, CommitSHA: sha}}, jobsErr: errors.New("job list unavailable")},
			want:   "unknown",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var recs []GateRun
			gate := fastGate(tc.client)
			gate.Recorder = func(r GateRun) { recs = append(recs, r) }
			gate.record(context.Background(), GateWorkflow{Job: "gate"}, Work{BeadID: "gt-abc"}, CandidateResult{SHA: sha, State: CandidatePassed})
			if len(recs) != 1 || recs[0].Runner != tc.want || recs[0].RunID != "7" {
				t.Fatalf("recorded %+v; want one row with Runner %q and RunID %q", recs, tc.want, "7")
			}
		})
	}
}

// TestGateRunRecordFailedCheck: a passed run records no failed check, a failed run whose log
// names none records "unknown", and a record line written before failed_check still reads.
func TestGateRunRecordFailedCheck(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		state CandidateState
		log   string
		want  string
	}{
		{"passed run records none", CandidatePassed, recordLogRed, ""},
		{"failed run whose log names none", CandidateFailed, "2026-11-19T10:00:00Z lint: golangci-lint run\n", "unknown"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &fakeForgejo{runs: []forgejo.ActionRun{{ID: 7, CommitSHA: "c0ffee"}},
				jobs: []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate"}}, log: tc.log}
			var recs []GateRun
			gate := fastGate(client)
			gate.Recorder = func(r GateRun) { recs = append(recs, r) }
			gate.record(context.Background(), GateWorkflow{Job: "gate"}, Work{BeadID: "b"}, CandidateResult{SHA: "c0ffee", State: tc.state})
			if len(recs) != 1 || recs[0].FailedCheck != tc.want {
				t.Fatalf("recorded %+v; want one row with FailedCheck %q", recs, tc.want)
			}
		})
	}
	town := t.TempDir()
	writeFile(t, town, ".runtime/metrics/gate-runs.jsonl", `{"bead":"gt-old","passed":false}`+"\n")
	if rows, unparsed, err := ReadGateRuns(town); err != nil || unparsed != 0 || len(rows) != 1 || rows[0].Bead != "gt-old" || rows[0].FailedCheck != "" {
		t.Fatalf("ReadGateRuns on a row without failed_check = %+v, unparsed %d, err %v; want FailedCheck empty", rows, unparsed, err)
	}
}

// TestCandidateGateRecordsRunningRuns: the row carries how many of the
// repository's runs were running when the gate run was recorded.
func TestCandidateGateRecordsRunningRuns(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{
		statuses: []forgejo.CommitStatus{status(forgejo.StateSuccess, "ci / gate (push)")},
		runs:     []forgejo.ActionRun{recordRun(sha, "success")},
		running:  []forgejo.ActionRun{{ID: 11}, {ID: 12}, {ID: 13}},
		jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "success"}},
		log:      recordLogPass,
	}
	var recs []GateRun
	gate := fastGate(client)
	gate.Recorder = func(r GateRun) { recs = append(recs, r) }

	res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err != nil || res.State != CandidatePassed {
		t.Fatalf("Run = state %v err %v; want passed with no error", res.State, res.Err)
	}
	if len(recs) != 1 || recs[0].RunningRuns != 3 {
		t.Fatalf("recorded %+v; want one row with running_runs 3", recs)
	}
}

// TestCandidateGateRecordsRunningRunsFails: a running-runs list that fails
// records running_runs -1 and logs the failure, and the verdict stands.
func TestCandidateGateRecordsRunningRunsFails(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	client := &fakeForgejo{
		statuses:   []forgejo.CommitStatus{status(forgejo.StateSuccess, "ci / gate (push)")},
		runs:       []forgejo.ActionRun{recordRun(sha, "success")},
		runningErr: errors.New("running runs unreadable"),
		jobs:       []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "success"}},
		log:        recordLogPass,
	}
	var recs []GateRun
	var out strings.Builder
	gate := fastGate(client)
	gate.Out = &out
	gate.Recorder = func(r GateRun) { recs = append(recs, r) }

	res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if res.Err != nil || res.State != CandidatePassed {
		t.Fatalf("Run = state %v err %v; want passed with no error", res.State, res.Err)
	}
	if len(recs) != 1 || recs[0].RunningRuns != -1 {
		t.Fatalf("recorded %+v; want one row with running_runs -1", recs)
	}
	if !strings.Contains(out.String(), "running runs unreadable") {
		t.Fatalf("output %q; want the failed count logged", out.String())
	}
}

// TestCandidateGateRecordsNoSilence: a wait that ends with no verdict is
// infrastructure, not a finished gate run, so Recorder is not called.
func TestCandidateGateRecordsNoSilence(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
	var calls int
	gate := silenceGate(&fakeForgejo{})
	gate.Recorder = func(GateRun) { calls++ }

	res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
	if !errors.Is(res.Err, ErrCISilence) {
		t.Fatalf("Run error = %v; want ErrCISilence", res.Err)
	}
	if calls != 0 {
		t.Fatalf("Recorder called %d time(s) for a silent gate, want none", calls)
	}
}

// TestCandidateEarlierRun: a candidate's verdict is read by SHA after the
// landing that pushed it deleted the branch. A red the run judged
// is adopted with its job log tail and no push. A pending or absent status is
// held only for a young running run; a stale or queued run, no run,
// an unreadable run, a pass, a failed read, an infrastructure red and a red
// whose run cannot be read are no verdict, so the caller gates afresh.
func TestCandidateEarlierRun(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	wf := GateWorkflow{Name: "ci", Job: "gate"}
	pending := []forgejo.CommitStatus{status(forgejo.StatePending, wf.Context())}
	red := []forgejo.CommitStatus{status(forgejo.StateFailure, wf.Context())}
	refused := errors.New("connection refused")
	now := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	recent := now.Add(-5 * time.Minute).Format(time.RFC3339)
	stale := now.Add(-41 * time.Minute).Format(time.RFC3339)
	running := func(id int64, started string) []forgejo.ActionRun {
		return []forgejo.ActionRun{{ID: id, CommitSHA: sha, Status: forgejo.RunStatusRunning, Started: started}}
	}
	tests := []struct {
		name      string
		client    *fakeForgejo
		wantOK    bool
		wantState CandidateState
		wantTail  string
		wantRunID int64
		// wantErr is the error the result must carry, wrapped; nil means none.
		wantErr error
	}{
		{name: "a red with a job log is the verdict",
			client: &fakeForgejo{statuses: red,
				runs: []forgejo.ActionRun{{ID: 7, CommitSHA: sha, Status: "failure"}},
				jobs: []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}},
				log:  gateJobLog("⭐ Run Main actions/checkout@v4", "make gate", "--- FAIL: TestThing")},
			wantOK: true, wantState: CandidateFailed, wantTail: "--- FAIL: TestThing"},
		{name: "a pending status with a young running run is held",
			client: &fakeForgejo{statuses: pending, runs: running(7, recent)},
			wantOK: true, wantState: CandidateSilent, wantRunID: 7, wantErr: ErrCIStillRunning},
		{name: "a pending status with a running run past the bound is no verdict",
			client: &fakeForgejo{statuses: pending, runs: running(7, stale)}},
		{name: "an absent status with a young running run is held",
			client: &fakeForgejo{runs: running(8, recent)},
			wantOK: true, wantState: CandidateSilent, wantRunID: 8, wantErr: ErrCIStillRunning},
		{name: "an absent status with no run is no verdict",
			client: &fakeForgejo{}},
		{name: "a pending status with a running run started unreadably is no verdict",
			client: &fakeForgejo{statuses: pending, runs: running(9, "")}},
		{name: "a pending status with a waiting run is no verdict",
			client: &fakeForgejo{statuses: pending,
				runs: []forgejo.ActionRun{{ID: 10, CommitSHA: sha, Status: forgejo.RunStatusWaiting, Started: recent}}}},
		{name: "a pending status whose run list fails is no verdict",
			client: &fakeForgejo{statuses: pending, runsErr: refused}},
		{name: "a pass is never adopted",
			client: &fakeForgejo{statuses: []forgejo.CommitStatus{status(forgejo.StateSuccess, wf.Context())}}},
		{name: "a status read that fails is no verdict",
			client: &fakeForgejo{err: refused}, wantErr: refused},
		{name: "a canceled run is infrastructure",
			client:  &fakeForgejo{statuses: red, runs: []forgejo.ActionRun{{ID: 7, CommitSHA: sha, Status: candidateRunCancelled}}},
			wantErr: ErrCISilence},
		{name: "a red whose run cannot be read is no verdict",
			client:  &fakeForgejo{statuses: red, runsErr: refused},
			wantErr: ErrCISilence},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gate := fastGate(tt.client)
			gate.Now = func() time.Time { return now }
			res, ok := gate.earlier(context.Background(), wf, sha)
			if ok != tt.wantOK || res.State != tt.wantState || res.SHA != sha || res.Context != wf.Context() || res.Pushed {
				t.Fatalf("earlier() = %+v, ok %v; want SHA %s as %s, State %v, ok %v, no push",
					res, ok, shortSHA(sha), wf.Context(), tt.wantState, tt.wantOK)
			}
			if tt.wantTail != "" && !strings.Contains(res.Tail, tt.wantTail) {
				t.Fatalf("tail = %q; want the failing job log naming %q", res.Tail, tt.wantTail)
			}
			if !errors.Is(res.Err, tt.wantErr) {
				t.Fatalf("err = %v; want %v", res.Err, tt.wantErr)
			}
			if tt.wantErr == ErrCIStillRunning {
				var still *StillRunningError
				if !errors.As(res.Err, &still) || still.RunID != tt.wantRunID {
					t.Fatalf("err = %v; want a *StillRunningError on %s naming run %d", res.Err, shortSHA(sha), tt.wantRunID)
				}
			}
			if tt.client.polls != 1 {
				t.Fatalf("status reads = %d; want the one read", tt.client.polls)
			}
		})
	}
}

// pushCountingRepo counts the pushes a gate makes through it.
type pushCountingRepo struct {
	Repo
	pushes int
}

func (r *pushCountingRepo) Push(remote, refspec string, force bool) error {
	r.pushes++
	return r.Repo.Push(remote, refspec, force)
}

// TestCandidateRunReadsAnEarlierRun: Run reads a previous attempt's gate from
// Work.PendingGate before pushing: a red or a still-running run is
// returned with no push, and every form earlier() cannot hold pushes afresh.
func TestCandidateRunReadsAnEarlierRun(t *testing.T) {
	t.Parallel()
	const prior = "0123456789abcdef0123456789abcdef01234567"
	now, wf := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC), GateWorkflow{Name: "ci", Job: "gate"}
	at := func(state forgejo.CommitState) forgejo.CommitStatus { return status(state, wf.Context()) }
	pass := func() *fakeForgejo { return &fakeForgejo{statuses: []forgejo.CommitStatus{at(forgejo.StateSuccess)}} }
	red := &fakeForgejo{statuses: []forgejo.CommitStatus{at(forgejo.StateFailure)},
		runs: []forgejo.ActionRun{{ID: 7, CommitSHA: prior, Status: candidateRunFailure}},
		jobs: []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: candidateJobFailure}},
		log:  gateJobLog("⭐ Run Main actions/checkout@v4", "make gate", "--- FAIL: TestThing")}
	// RFC3339 carries whole seconds, so an earlier offset reads past earlier()'s two-window bound.
	running := &fakeForgejo{statuses: []forgejo.CommitStatus{at(forgejo.StatePending)},
		runs: []forgejo.ActionRun{{ID: 8, CommitSHA: prior, Status: forgejo.RunStatusRunning, Started: now.Format(time.RFC3339)}}}
	canceled := &fakeForgejo{statuses: []forgejo.CommitStatus{at(forgejo.StateFailure), at(forgejo.StateSuccess)}, runs: []forgejo.ActionRun{{ID: 7, CommitSHA: prior, Status: candidateRunCancelled}}}
	for _, tt := range []struct {
		name, pending string
		client        *fakeForgejo
		state         CandidateState
		err           error
		tail          string
		pushes, polls int
		least         int // when set, the reads must reach polls instead of equaling it: the wait ends by its window
	}{
		{name: "a red earlier run is the verdict and nothing is pushed", pending: prior, client: red, state: CandidateFailed, tail: "--- FAIL: TestThing", polls: 1},
		{name: "a running earlier run holds the landing and nothing is pushed", pending: prior, client: running, err: ErrCIStillRunning, polls: 1},
		{name: "a passed earlier run is not adopted: one fresh push", pending: prior, client: pass(), state: CandidatePassed, pushes: 1, polls: 2},
		{name: "an errored earlier status read is no verdict: one fresh push", pending: prior, state: CandidatePassed, pushes: 1, polls: 2, client: &fakeForgejo{statuses: []forgejo.CommitStatus{at(forgejo.StateSuccess)}, statusErrs: []error{errors.New("connection refused")}}},
		{name: "a canceled earlier run is infrastructure: one fresh push", pending: prior, client: canceled, state: CandidatePassed, pushes: 1, polls: 2},
		{name: "an absent status with no run is no verdict: one fresh push", pending: prior, client: &fakeForgejo{}, err: ErrCISilence, pushes: 1, polls: 2, least: 2},
		{name: "an empty PendingGate reads no earlier status: a plain run's one push and read", client: pass(), state: CandidatePassed, pushes: 1, polls: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newLandFixture(t)
			sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
			w := f.work
			w.PendingGate = tt.pending
			gate := silenceGate(tt.client)
			gate.Now = func() time.Time { return now }
			repo := &pushCountingRepo{Repo: f.git.Open(f.repo)}
			res := gate.Run(context.Background(), repo, writeGateWorkflow(t, gateWorkflowYAML), w, sha)
			if res.Branch != w.Candidate() || res.State != tt.state || !errors.Is(res.Err, tt.err) {
				t.Fatalf("Run = branch %q state %v err %v; want %q, state %v err %v", res.Branch, res.State, res.Err, w.Candidate(), tt.state, tt.err)
			}
			if tt.tail != "" && !strings.Contains(res.Tail, tt.tail) {
				t.Fatalf("tail = %q; want %q in it", res.Tail, tt.tail)
			}
			if repo.pushes != tt.pushes || (tt.least == 0 && tt.client.polls != tt.polls) || tt.client.polls < tt.least {
				t.Fatalf("pushes = %d, status reads = %d; want %d pushes and %d reads", repo.pushes, tt.client.polls, tt.pushes, tt.polls)
			}
		})
	}
}

// TestCandidateRunNamesStatusStartAndRunner: CandidateRun reports a run's
// status, its Started time and its first job's first runner label; a waiting
// run has no Started yet.
func TestCandidateRunNamesStatusStartAndRunner(t *testing.T) {
	t.Parallel()
	const sha = "abc123"
	started := time.Date(2026, 12, 5, 18, 0, 45, 0, time.UTC)
	tests := []struct {
		name string
		run  forgejo.ActionRun
		want CandidateRun
	}{
		{"a running run", forgejo.ActionRun{ID: 7, CommitSHA: sha, Status: forgejo.RunStatusRunning, Started: started.Format(time.RFC3339)}, CandidateRun{Status: forgejo.RunStatusRunning, Started: started, Runner: "ci-aux"}},
		{"a waiting run has zero Started", forgejo.ActionRun{ID: 7, CommitSHA: sha, Status: forgejo.RunStatusWaiting}, CandidateRun{Status: forgejo.RunStatusWaiting, Runner: "ci-aux"}},
		{"an unparsable Started is zero", forgejo.ActionRun{ID: 7, CommitSHA: sha, Status: forgejo.RunStatusRunning, Started: "2026-12-05 18:00:45"}, CandidateRun{Status: forgejo.RunStatusRunning, Runner: "ci-aux"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakeForgejo{runs: []forgejo.ActionRun{tt.run}, jobs: []forgejo.ActionRunJob{
				{ID: 3, Name: "gate", RunsOn: []string{"ci-aux", "ci"}},
				{ID: 4, Name: "other", RunsOn: []string{"other-runner"}},
			}}
			got, err := fastGate(client).CandidateRun(context.Background(), sha)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("CandidateRun = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestCandidateRunJobReadFailuresAreUnknown: a failed job read or an empty
// runs_on label leaves the runner "unknown" and is no error.
func TestCandidateRunJobReadFailuresAreUnknown(t *testing.T) {
	t.Parallel()
	run := forgejo.ActionRun{ID: 7, CommitSHA: "abc123", Status: forgejo.RunStatusRunning}
	tests := []struct {
		name   string
		client *fakeForgejo
	}{
		{"a failed job read", &fakeForgejo{runs: []forgejo.ActionRun{run}, jobsErr: errors.New("job list unavailable")}},
		{"an empty first label", &fakeForgejo{runs: []forgejo.ActionRun{run}, jobs: []forgejo.ActionRunJob{{ID: 3, Name: "gate", RunsOn: []string{"", "ci-aux"}}}}},
		{"a job with no runs_on", &fakeForgejo{runs: []forgejo.ActionRun{run}, jobs: []forgejo.ActionRunJob{{ID: 3, Name: "gate"}}}},
		{"no jobs", &fakeForgejo{runs: []forgejo.ActionRun{run}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := fastGate(tt.client).CandidateRun(context.Background(), "abc123")
			if err != nil {
				t.Fatalf("CandidateRun error = %v, want nil", err)
			}
			if got.Runner != candidateRunUnknown {
				t.Errorf("Runner = %q, want %q", got.Runner, candidateRunUnknown)
			}
		})
	}
}

// TestCandidateRunRunReadFailureIsTheError: a failed run read is returned as
// the error, and so is a commit no run tested.
func TestCandidateRunRunReadFailureIsTheError(t *testing.T) {
	t.Parallel()
	readErr := errors.New("connection refused")
	if _, err := fastGate(&fakeForgejo{runsErr: readErr}).CandidateRun(context.Background(), "abc123"); !errors.Is(err, readErr) {
		t.Errorf("failed run read: error = %v, want %v", err, readErr)
	}
	if _, err := fastGate(&fakeForgejo{runs: []forgejo.ActionRun{{ID: 7, CommitSHA: "other"}}}).CandidateRun(context.Background(), "abc123"); err == nil {
		t.Error("no run for the commit: error = nil, want an error")
	}
}

// TestCandidateGateRecordsFailedTests: a red run's row carries the failed test its log names,
// an unreadable log says log_unreadable, and a passed row carries none of the three fields.
func TestCandidateGateRecordsFailedTests(t *testing.T) {
	t.Parallel()
	const redLog = "2026-11-19T10:00:00Z " + runnerTaskLine + "\n" +
		"⭐ Run Main actions/checkout@v4\n" +
		"2026-11-19T10:00:09Z gate: unit tier (every package)\n" +
		"2026-11-19T10:01:00Z --- FAIL: TestThing (0.01s)\n2026-11-19T10:01:00Z FAIL\tgithub.com/x/a\t0.2s\n" +
		"2026-11-19T10:02:28Z gate: FAILED at unit tier (Go suite, exit 1) after 139s wall\n"
	tests := []struct {
		name      string
		logErr    error
		wantTests []FailedTest
		wantRead  string
	}{
		{"red run names its test", nil, []FailedTest{{Pkg: "github.com/x/a", Test: "TestThing", OnBase: "unknown", FileChanged: "unknown"}}, FailedTestsNamed},
		{"unreadable log says log_unreadable", errors.New("log unreadable"), nil, FailedTestsLogUnreadable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
			client := &fakeForgejo{
				statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
				runs:     []forgejo.ActionRun{recordRun(sha, "failure")},
				jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}},
				log:      redLog, logErr: tc.logErr,
			}
			var recs []GateRun
			gate := fastGate(client)
			gate.Recorder = func(r GateRun) { recs = append(recs, r) }
			res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
			if res.Err != nil || res.State != CandidateFailed {
				t.Fatalf("Run = state %v err %v; want failed with no error", res.State, res.Err)
			}
			if len(recs) != 1 || !reflect.DeepEqual(recs[0].FailedTests, tc.wantTests) || recs[0].FailedTestsRead != tc.wantRead || recs[0].FailedTestsDropped != 0 {
				t.Fatalf("recorded %+v; want one row with tests %v, read %q", recs, tc.wantTests, tc.wantRead)
			}
		})
	}
	t.Run("passed row carries none", func(t *testing.T) {
		t.Parallel()
		client := &fakeForgejo{runs: []forgejo.ActionRun{{ID: 7, CommitSHA: "c0ffee"}}, jobs: []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate"}}, log: recordLogPass}
		var recs []GateRun
		gate := fastGate(client)
		gate.Recorder = func(r GateRun) { recs = append(recs, r) }
		gate.record(context.Background(), GateWorkflow{Job: "gate"}, Work{BeadID: "b"}, CandidateResult{
			SHA: "c0ffee", State: CandidatePassed,
			FailedTests: []FailedTest{{Pkg: "p", Test: "TestThing"}}, FailedTestsDropped: 2, FailedTestsRead: FailedTestsNamed,
		})
		if len(recs) != 1 || recs[0].FailedTests != nil || recs[0].FailedTestsDropped != 0 || recs[0].FailedTestsRead != "" {
			t.Fatalf("recorded %+v; want one passed row with none of the three failed-test fields", recs)
		}
	})
}

// factsRedLog names TestThing in github.com/x/a, with the step marker the signature table needs.
const factsRedLog = "2026-11-19T10:00:00Z " + runnerTaskLine + "\n" +
	"⭐ Run Main actions/checkout@v4\n" +
	"2026-11-19T10:01:00Z --- FAIL: TestThing (0.01s)\n2026-11-19T10:01:00Z FAIL\tgithub.com/x/a\t0.2s\n" +
	"2026-11-19T10:02:28Z gate: FAILED at unit tier (Go suite, exit 1) after 139s wall\n"

var factsBaseFiles = map[string]string{
	"go.mod":        "module github.com/x/a\n",
	"thing_test.go": "package a\n\nfunc TestThing(t *testing.T) {}\n",
}

// factsRepo resolves ^ to the first parent (gitfake's Rev cannot) and counts Rev calls.
type factsRepo struct {
	Repo
	reads int
}

func (r *factsRepo) Rev(ref string) (string, error) {
	r.reads++
	sha, ok := strings.CutSuffix(ref, "^")
	if !ok {
		return r.Repo.Rev(ref)
	}
	parents, err := r.Repo.Parents(sha)
	if err != nil {
		return "", err
	}
	if len(parents) == 0 {
		return "", fmt.Errorf("%s has no parent", shortSHA(sha))
	}
	return parents[0], nil
}

// TestCandidateGateFillsFailedTestFacts: a red run fills the facts from the gated commit's first parent; failed reads stay unknown; passed or silent runs read nothing.
func TestCandidateGateFillsFailedTestFacts(t *testing.T) {
	t.Parallel()
	red := []FailedTest{{Pkg: "github.com/x/a", Test: "TestThing", OnBase: "yes", FileChanged: "no"}}
	unknown := []FailedTest{{Pkg: "github.com/x/a", Test: "TestThing", OnBase: "unknown", FileChanged: "unknown"}}
	for _, tc := range []struct {
		name, runStatus, log, wantLogged string
		status                           forgejo.CommitState
		branch                           string
		baseFiles                        map[string]string
		pending                          bool
		want                             CandidateState
		wantTests                        []FailedTest
		wantErr                          error
		wantRecorded                     int
		reads                            bool
	}{
		{name: "a red run records the facts against the first parent", runStatus: "failure", log: factsRedLog, status: forgejo.StateFailure, branch: "main", baseFiles: factsBaseFiles, want: CandidateFailed, wantTests: red, wantRecorded: 1, reads: true},
		{name: "a failed Rev leaves both facts unknown", runStatus: "failure", log: factsRedLog, status: forgejo.StateFailure,
			wantLogged: "could not be read for the failed test facts", branch: "candidate-root", want: CandidateFailed, wantTests: unknown, wantRecorded: 1, reads: true},
		{name: "a failed facts read leaves both facts unknown", runStatus: "failure", log: factsRedLog, status: forgejo.StateFailure,
			wantLogged: "failed test facts on", branch: "main", baseFiles: map[string]string{"go.mod": "go 1.24\n"}, want: CandidateFailed, wantTests: unknown, wantRecorded: 1, reads: true},
		{name: "a passed run reads no facts", runStatus: "success", log: recordLogPass, status: forgejo.StateSuccess, branch: "main", want: CandidatePassed, wantRecorded: 1},
		{name: "a silent run reads no facts", runStatus: candidateRunCancelled, log: recordLogRed, status: forgejo.StateFailure, branch: "main", want: CandidateSilent, wantErr: ErrCISilence},
		{name: "an earlier pending red carries the facts", runStatus: "failure", log: factsRedLog, status: forgejo.StateFailure, branch: "main", baseFiles: factsBaseFiles, pending: true, want: CandidateFailed, wantTests: red, reads: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			if tc.baseFiles != nil {
				f.git.Commit(t, f.repo, "main", "base", tc.baseFiles)
			}
			sha := f.git.Commit(t, f.repo, tc.branch, "head", map[string]string{"c.txt": "x\n"})
			w := f.work
			if tc.pending {
				w.PendingGate = sha
			}
			client := &fakeForgejo{
				statuses: []forgejo.CommitStatus{status(tc.status, "ci / gate (push)")},
				runs:     []forgejo.ActionRun{recordRun(sha, tc.runStatus)},
				jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: tc.runStatus}},
				log:      tc.log,
			}
			var recs []GateRun
			var out strings.Builder
			gate := fastGate(client)
			gate.Out, gate.Recorder = &out, func(r GateRun) { recs = append(recs, r) }
			repo := &factsRepo{Repo: f.git.Open(f.repo)}
			res := gate.Run(context.Background(), repo, writeGateWorkflow(t, gateWorkflowYAML), w, sha)
			if res.State != tc.want || !errors.Is(res.Err, tc.wantErr) || !slices.Equal(res.FailedTests, tc.wantTests) ||
				len(recs) != tc.wantRecorded || (len(recs) == 1 && !slices.Equal(recs[0].FailedTests, tc.wantTests)) ||
				(tc.want == CandidateFailed && !strings.Contains(res.Tail, "TestThing")) {
				t.Fatalf("Run = state %v err %v tail %q tests %v recs %+v; want state %v err %v tests %v recs %d",
					res.State, res.Err, res.Tail, res.FailedTests, recs, tc.want, tc.wantErr, tc.wantTests, tc.wantRecorded)
			}
			if !strings.Contains(out.String(), tc.wantLogged) {
				t.Fatalf("log %q; want %q", out.String(), tc.wantLogged)
			}
			if (repo.reads > 0) != tc.reads {
				t.Fatalf("Rev reads = %d; want reads=%v", repo.reads, tc.reads)
			}
			if tc.pending && (res.Branch != w.Candidate() || f.git.Ref(f.origin, "refs/heads/"+w.Candidate()) != "") {
				t.Fatalf("branch %q with origin candidate %q; want the earlier red on %q and no push",
					res.Branch, f.git.Ref(f.origin, "refs/heads/"+w.Candidate()), w.Candidate())
			}
		})
	}
}
