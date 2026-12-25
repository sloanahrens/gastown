package forgejo

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"slices"
	"time"
)

// This file holds the calls the town health probe makes (gt-fn9e6.11): the
// instance's version, which needs no token, and the state of the run queue the
// landing path waits on being picked up.

// ServerVersion is GET /version's body.
type ServerVersion struct {
	Version string `json:"version"`
}

// Version reads the instance's version. It is the unauthenticated liveness
// check: any 2xx answer means the instance the landing path pushes to and
// waits on is up, whatever version it is.
func (c *Client) Version(ctx context.Context) (*ServerVersion, error) {
	var out ServerVersion
	if err := c.call(ctx, http.MethodGet, "/version", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// The two statuses a workflow run carries before a runner picks it up: Forgejo
// reports a run this way until something starts it (Forgejo 16).
const (
	RunStatusWaiting = "waiting"
	RunStatusBlocked = "blocked"
)

// RunStatusRunning is the status of a run a runner has picked up and not
// finished, and JobStatusRunning the status of the job that runner is running:
// the pair that says which run a queue is stalled behind (gt-koxwa).
const (
	RunStatusRunning = "running"
	JobStatusRunning = "running"
)

// The statuses of a run that has stopped, whatever it concluded (gt-akmp9r).
const (
	RunStatusSuccess   = "success"
	RunStatusFailure   = "failure"
	RunStatusCancelled = "cancelled" //nolint:misspell // the status the Forgejo API reports
	RunStatusSkipped   = "skipped"
)

// finishedRunStatuses are the statuses finishedRun accepts.
var finishedRunStatuses = []string{RunStatusSuccess, RunStatusFailure, RunStatusCancelled, RunStatusSkipped}

// finishedRun reports whether run has stopped.
func finishedRun(run ActionRun) bool { return slices.Contains(finishedRunStatuses, run.Status) }

// RunPickup is the oldest workflow run waiting to be picked up: the run queue
// read that answers whether CI is taking work.
//
// The runner listing cannot answer it. Our runner is registered at the
// instance level, so no repository listing contains it, and Forgejo answers
// 403 to the landing bot on the repository runner API — the probe read "none
// online" for a runner that was picking runs up (gt-fn9e6.56). The run queue
// is readable with the same token, and a wait in it is the state an operator
// cares about: work is not moving.
type RunPickup struct {
	// Waiting reports whether a run is waiting to be picked up at all.
	Waiting bool
	// Since is when the oldest waiting run began waiting (see WaitingRun).
	Since time.Time
	// ID is that run's id, for the health line's detail.
	ID int64
}

// waitRunPage bounds one run list request. A stalled queue holds few runs —
// each waiting run is one landing attempt — so the oldest is on the first page
// long before its age crosses the red threshold.
const waitRunPage = 50

// deployHoldWindow is how long an in-flight deploy-group run may hide the runs
// queued behind it; at or over it they age from creation.
const deployHoldWindow = 30 * time.Minute

// healthNowKey carries the clock WaitingRun ages a running run by; unset, the
// system clock is read.
type healthNowKey struct{}

func healthNow(ctx context.Context) time.Time {
	if now, ok := ctx.Value(healthNowKey{}).(func() time.Time); ok && now != nil {
		return now()
	}
	return time.Now()
}

// deployGroupWorkflows are the deploy-<repo> concurrency group's workflows, by base name.
var deployGroupWorkflows = []string{"deploy.yml", "staging.yml", "teardown.yml", "up.yml", "health.yml"}

// deployGroupWorkflow reports whether workflowID is one of deployGroupWorkflows.
func deployGroupWorkflow(workflowID string) bool {
	return slices.Contains(deployGroupWorkflows, path.Base(workflowID))
}

// inFlightRunStatuses are the statuses a started run carries while it holds the
// deploy group: a run between two of its jobs reads waiting or blocked.
var inFlightRunStatuses = []string{RunStatusRunning, RunStatusWaiting, RunStatusBlocked}

// freshDeployRun reports whether a deploy-group run is in flight that started
// under deployHoldWindow ago; a run with no start time cannot show one is.
func freshDeployRun(runs []ActionRun, now time.Time) bool {
	for _, run := range runs {
		if !slices.Contains(inFlightRunStatuses, run.Status) || !deployGroupWorkflow(run.WorkflowID) {
			continue
		}
		started, err := time.Parse(time.RFC3339, run.Started)
		if err == nil && started.After(time.Unix(0, 0)) {
			if age := now.Sub(started); age >= 0 && age < deployHoldWindow {
				return true
			}
		}
	}
	return false
}

// finishedRunPage bounds the finished runs read of each deploy workflow. The
// group runs one at a time, so a full page is expected; only its newest stop is used.
const finishedRunPage = 10

// newestDeployStop is the newest stopped time of a finished deploy-group run in
// runs, zero when there is none. An unreadable stopped time is an error, as an
// unreadable created time is in WaitingRun; the run's age is not guessed past it.
func newestDeployStop(runs []ActionRun) (time.Time, error) {
	var newest time.Time
	for _, run := range runs {
		if !deployGroupWorkflow(run.WorkflowID) || !finishedRun(run) {
			continue
		}
		stopped, err := time.Parse(time.RFC3339, run.Stopped)
		if err != nil {
			return time.Time{}, fmt.Errorf("run %d has an unreadable stopped time %q", run.ID, run.Stopped)
		}
		if stopped.After(newest) {
			newest = stopped
		}
	}
	return newest, nil
}

// finishedPageNewestFirst returns an error when runs are not in strictly
// descending run id order. Forgejo's run list does not document its order (its
// API spec has no sort parameter), and only the first page is read, so an older
// run listed ahead of newer ones could hide the newest stop.
func finishedPageNewestFirst(runs []ActionRun) error {
	for i := 1; i < len(runs); i++ {
		if runs[i].ID >= runs[i-1].ID {
			return fmt.Errorf("finished runs are not newest first: run %d listed after run %d", runs[i].ID, runs[i-1].ID)
		}
	}
	return nil
}

// finishedDeployStop is the newest stopped time of a finished deploy-group run,
// read one workflow at a time so one workflow's page never hides another's. It
// is five list calls, one per deploy workflow, made only when a queued
// deploy-group run is counted; each returns at most finishedRunPage runs.
func (c *Client) finishedDeployStop(ctx context.Context, owner, repo string) (time.Time, error) {
	var newest time.Time
	for _, workflow := range deployGroupWorkflows {
		list, err := c.ListRuns(ctx, owner, repo, RunFilter{
			WorkflowID: workflow, Status: finishedRunStatuses, Page: 1, Limit: finishedRunPage,
		})
		if err != nil {
			return time.Time{}, err
		}
		if err := finishedPageNewestFirst(list.Runs); err != nil {
			return time.Time{}, err
		}
		stop, err := newestDeployStop(list.Runs)
		if err != nil {
			return time.Time{}, err
		}
		if stop.After(newest) {
			newest = stop
		}
	}
	return newest, nil
}

// WaitingRun reads the oldest run waiting to be picked up in owner/repo.
//
// A run is waiting while its status is waiting or blocked and it carries no
// start time: a run a runner has started is not in the queue, whatever its
// status says. A deploy-group run (deploy.yml, staging.yml, teardown.yml,
// up.yml, health.yml — the workflows sharing the deploy-<repo> concurrency
// group) queued behind a deploy-group run that is in flight (running, waiting
// or blocked) and started under 30 minutes ago is not counted as waiting: it
// is taking its turn in that group. A run with no start time, or one started
// 30 minutes or older, hides nothing, so runs behind a hung one age from
// creation. A queued deploy-group run ages from the newest
// stop of a finished deploy-group run when that is later (the group last freed).
func (c *Client) WaitingRun(ctx context.Context, owner, repo string) (RunPickup, error) {
	list, err := c.ListRuns(ctx, owner, repo, RunFilter{
		Status: []string{RunStatusWaiting, RunStatusBlocked},
		Page:   1,
		Limit:  waitRunPage,
	})
	if err != nil {
		return RunPickup{}, err
	}
	hideDeploy := false
	var deployStop time.Time
	for _, run := range list.Runs {
		if !waitingRun(run) || !deployGroupWorkflow(run.WorkflowID) {
			continue
		}
		running, err := c.ListRuns(ctx, owner, repo, RunFilter{
			Status: []string{RunStatusRunning},
			Page:   1,
			Limit:  holdRunPage,
		})
		if err != nil {
			return RunPickup{}, err
		}
		// A full page may hold a deploy run past it: refuse, never read a shorter list.
		if len(running.Runs) >= holdRunPage {
			return RunPickup{}, fmt.Errorf("%d runs in flight fill the page", len(running.Runs))
		}
		// A started run between two jobs reads waiting or blocked and is on
		// the first list, so a full first page may hold one past it: refuse too.
		if len(list.Runs) >= waitRunPage {
			return RunPickup{}, fmt.Errorf("%d runs waiting or blocked fill the page", len(list.Runs))
		}
		// The runs in flight are on the second list.
		hideDeploy = freshDeployRun(slices.Concat(list.Runs, running.Runs), healthNow(ctx))
		if !hideDeploy {
			deployStop, err = c.finishedDeployStop(ctx, owner, repo)
			if err != nil {
				return RunPickup{}, err
			}
		}
		break
	}
	var oldest RunPickup
	for _, run := range list.Runs {
		if !waitingRun(run) {
			continue
		}
		if hideDeploy && deployGroupWorkflow(run.WorkflowID) {
			continue
		}
		created, err := time.Parse(time.RFC3339, run.Created)
		if err != nil {
			return RunPickup{}, fmt.Errorf("run %d has an unreadable created time %q", run.ID, run.Created)
		}
		since := created
		if deployGroupWorkflow(run.WorkflowID) && deployStop.After(created) {
			since = deployStop
		}
		if !oldest.Waiting || since.Before(oldest.Since) {
			oldest = RunPickup{Waiting: true, Since: since, ID: run.ID}
		}
	}
	return oldest, nil
}

// RunHolder is the run a repository's queue is stalled behind and the job of
// it a runner is running: the run an operator cancels to free the runner
// (gt-koxwa).
type RunHolder struct {
	// Found is false when no run is in flight, so nothing holds the runner.
	Found bool
	// Run is the run that has occupied a runner longest.
	Run ActionRun
	// Job is that run's running job, zero when none of its jobs is running.
	Job ActionRunJob
}

// holdRunPage bounds one run list request. A repository has few runs in flight
// at once, so the one holding a runner is on the first page long before it has
// held it for the minutes that raise the escalation.
const holdRunPage = 50

// HoldingRun reads the run holding owner/repo's runner: the run in flight
// whose start is earliest, and the job of it that a runner is running
// (gt-koxwa).
func (c *Client) HoldingRun(ctx context.Context, owner, repo string) (RunHolder, error) {
	list, err := c.ListRuns(ctx, owner, repo, RunFilter{
		Status: []string{RunStatusRunning},
		Limit:  holdRunPage,
	})
	if err != nil {
		return RunHolder{}, err
	}
	run, ok := oldestRunningRun(list.Runs)
	if !ok {
		return RunHolder{}, nil
	}
	jobs, err := c.ListRunJobs(ctx, owner, repo, run.ID)
	if err != nil {
		return RunHolder{}, err
	}
	return RunHolder{Found: true, Run: run, Job: runningJob(jobs)}, nil
}

// oldestRunningRun is the run that has occupied a runner longest, which later
// runs queue behind: the in-flight run whose start is earliest. A run with no
// readable start is not in flight however the list reports its status, and the
// status is checked here too so an instance that ignores the filter cannot
// hand back a finished run.
func oldestRunningRun(runs []ActionRun) (ActionRun, bool) {
	var best ActionRun
	var bestStart time.Time
	for _, run := range runs {
		if run.Status != RunStatusRunning {
			continue
		}
		started, err := time.Parse(time.RFC3339, run.Started)
		if err != nil || !started.After(time.Unix(0, 0)) {
			continue
		}
		if bestStart.IsZero() || started.Before(bestStart) {
			best, bestStart = run, started
		}
	}
	return best, !bestStart.IsZero()
}

// runningJob is the job a runner is running in run, zero when none is: a run
// whose jobs have all ended is not holding a runner.
func runningJob(jobs []ActionRunJob) ActionRunJob {
	for _, job := range jobs {
		if job.Status == JobStatusRunning {
			return job
		}
	}
	return ActionRunJob{}
}

// waitingRun reports whether run is still in the queue. Forgejo sends the zero
// timestamp for a run no runner has started, so a start time that does not
// parse, or that reads as the epoch, is no start.
func waitingRun(run ActionRun) bool {
	if run.Status != RunStatusWaiting && run.Status != RunStatusBlocked {
		return false
	}
	started, err := time.Parse(time.RFC3339, run.Started)
	if err != nil {
		return true
	}
	return !started.After(time.Unix(0, 0))
}
