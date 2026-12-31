package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/landworker"
)

// postLandScheduleInterval is the least time between two reads of a rig's runs.
const postLandScheduleInterval = 5 * time.Minute

// postLandScheduleRecord is the newest scheduled run a rig's judge has judged.
// ReadError is the last read's error, "" when that read succeeded.
type postLandScheduleRecord struct {
	RunID     int64  `json:"run_id"`
	Status    string `json:"status"`
	Commit    string `json:"commit"`
	URL       string `json:"url"`
	ReadError string `json:"read_error,omitempty"`
}

// postLandSchedule judges a rig's newest finished scheduled run once per run id.
type postLandSchedule struct {
	rig, owner, repo string
	beads            landworker.RedMainBeads
	path             string
	now              func() time.Time
	write            func(path string, v any) error
	logf             func(format string, args ...any)
	lastRead         time.Time
	// unsaved is the record a failed write left; it stands in for the file.
	unsaved *postLandScheduleRecord
}

// newPostLandSchedulePoll is a rig's ScheduledPoll. The Forgejo client is read
// on each call, so one recorded after the worker starts is used.
func (d *Daemon) newPostLandSchedulePoll(rig, owner, repo string, beads landworker.RedMainBeads) func(context.Context) {
	j := &postLandSchedule{
		rig: rig, owner: owner, repo: repo, beads: beads,
		path: filepath.Join(d.config.TownRoot, ".runtime", "red-main", rig+"+schedule.json"),
		now:  time.Now, write: atomicfile.EnsureDirAndWriteJSON, logf: d.logger.Printf,
	}
	return func(ctx context.Context) {
		if api := d.postLandIntegrationRunners.client(rig); api != nil {
			j.poll(ctx, api)
		}
	}
}

// poll reads the runs unless the last read was under an interval ago, and judges
// the newest finished scheduled run when its id is above the recorded one.
func (j *postLandSchedule) poll(ctx context.Context, api postLandIntegrationLogAPI) {
	now := j.now()
	if !j.lastRead.IsZero() && now.Sub(j.lastRead) < postLandScheduleInterval {
		return
	}
	j.lastRead = now
	rec, err := j.load()
	if err != nil {
		j.logf("reading the scheduled state: %v; judging no scheduled run", err)
		return
	}
	list, err := api.ListRuns(ctx, j.owner, j.repo, forgejo.RunFilter{WorkflowID: postLandIntegrationWorkflowID, Page: 1, Limit: 20})
	if err == nil && list == nil {
		err = errors.New("the client returned no list")
	}
	if err != nil {
		j.logf("listing the %s runs: %v; keeping run %d", postLandIntegrationWorkflowID, err, rec.RunID)
		rec.ReadError = err.Error()
		j.save(rec)
		return
	}
	next := rec
	next.ReadError = ""
	if run, ok := newestScheduleRun(list.Runs); ok && run.ID > rec.RunID {
		next = j.judge(ctx, api, run)
	}
	if next != rec || j.unsaved != nil {
		j.save(next)
	}
}

// judge files a failed run's findings, or closes the beads a passing run's log
// shows passing, and returns the record of the run.
func (j *postLandSchedule) judge(ctx context.Context, api postLandIntegrationLogAPI, run forgejo.ActionRun) postLandScheduleRecord {
	pl := landworker.PostLand{Commit: run.CommitSHA, Target: "main"}
	red := &landworker.IntegrationRed{Rig: j.rig, Beads: j.beads, Log: postLandIntegrationLog(api, j.owner, j.repo), Logf: j.logf}
	switch run.Status {
	case forgejo.RunStatusSuccess:
		red.Green(ctx, "", pl, landworker.PostLandResult{})
	case forgejo.RunStatusFailure:
		log, err := postLandIntegrationRunLog(ctx, api, j.owner, j.repo, run.ID, run.CommitSHA)
		findings := landworker.IntegrationFindings(j.rig, run.CommitSHA, log, err)
		for i := range findings {
			findings[i].Detail += "\n" + run.HTMLURL + failedTestLines(log)
		}
		red.File(pl, findings)
	default:
		j.logf("scheduled run %d ended %s: nothing to file", run.ID, run.Status)
	}
	return postLandScheduleRecord{RunID: run.ID, Status: run.Status, Commit: run.CommitSHA, URL: run.HTMLURL}
}

// newestScheduleRun is the highest-id run the schedule started that has
// finished; a push run is never one.
func newestScheduleRun(runs []forgejo.ActionRun) (forgejo.ActionRun, bool) {
	unfinished := []string{forgejo.RunStatusWaiting, forgejo.RunStatusRunning, forgejo.RunStatusBlocked}
	var newest forgejo.ActionRun
	found := false
	for _, run := range runs {
		if run.TriggerEvent != "schedule" || slices.Contains(unfinished, run.Status) {
			continue
		}
		if !found || run.ID > newest.ID {
			newest, found = run, true
		}
	}
	return newest, found
}

// failedTestLines is "\n" and the package and test of each go test -json fail
// event in log, after its timestamp, at most 20 of them.
func failedTestLines(log string) string {
	var b strings.Builder
	n := 0
	for _, line := range strings.Split(log, "\n") {
		var ev struct{ Action, Package, Test string }
		i := strings.IndexByte(line, '{')
		if i < 0 || json.Unmarshal([]byte(line[i:]), &ev) != nil || ev.Action != "fail" || n == 20 {
			continue
		}
		n++
		b.WriteString("\n" + strings.TrimSpace(ev.Package+" "+ev.Test))
	}
	return b.String()
}

// load returns the held record, else the state file's, which is the zero record
// when there is no file. An unreadable or unparsable file is an error.
func (j *postLandSchedule) load() (postLandScheduleRecord, error) {
	if j.unsaved != nil {
		return *j.unsaved, nil
	}
	var rec postLandScheduleRecord
	data, err := os.ReadFile(j.path)
	if errors.Is(err, os.ErrNotExist) {
		return rec, nil
	}
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return postLandScheduleRecord{}, fmt.Errorf("parsing %s: %w", j.path, err)
	}
	return rec, nil
}

// save writes rec. A failed write is logged and rec is held in memory, so this
// process does not judge the run again.
func (j *postLandSchedule) save(rec postLandScheduleRecord) {
	if err := j.write(j.path, rec); err != nil {
		j.logf("writing the scheduled state: %v; holding run %d in memory", err, rec.RunID)
		j.unsaved = &rec
		return
	}
	j.unsaved = nil
}
