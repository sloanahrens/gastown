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

// Page bounds for the scheduled-run walk: a page of newer push runs can hide the scheduled run.
const (
	scheduleRunPage  = 50
	maxSchedulePages = 4
)

// postLandScheduleRecord is the newest scheduled run judged; its errors are the last read's and filing's.
type postLandScheduleRecord struct {
	RunID     int64  `json:"run_id"`
	Status    string `json:"status"`
	Commit    string `json:"commit"`
	URL       string `json:"url"`
	ReadError string `json:"read_error,omitempty"`
	FileError string `json:"file_error,omitempty"`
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
	// heldReadErr is the state file's read error. The file is not overwritten: its
	// run id is unknown, and a fresh record would judge the newest run again.
	heldReadErr string
	// unsaved is the record a failed write left; it stands in for the file.
	unsaved *postLandScheduleRecord
}

// newPostLandSchedulePoll is a rig's ScheduledPoll; the Forgejo client is read on each call.
func (d *Daemon) newPostLandSchedulePoll(rig, owner, repo string, beads landworker.RedMainBeads) func(context.Context) {
	j := &postLandSchedule{
		rig: rig, owner: owner, repo: repo, beads: beads,
		path: postLandScheduleStatePath(d.config.TownRoot, rig),
		now:  time.Now, write: atomicfile.EnsureDirAndWriteJSON, logf: d.logger.Printf,
	}
	return func(ctx context.Context) {
		if api := d.postLandIntegrationRunners.client(rig); api != nil {
			j.poll(ctx, api)
		}
	}
}

func postLandScheduleStatePath(townRoot, rigName string) string {
	return filepath.Join(filepath.Dir(PostLandIntegrationStatePath(townRoot, rigName)), rigName+"+integration-schedule.json")
}

// poll reads the runs at most once an interval and judges the newest finished scheduled run above the recorded id.
func (j *postLandSchedule) poll(ctx context.Context, api postLandIntegrationLogAPI) {
	now := j.now()
	if !j.lastRead.IsZero() && now.Sub(j.lastRead) < postLandScheduleInterval {
		return
	}
	j.lastRead = now
	rec, err := j.load()
	if err != nil {
		j.heldReadErr = err.Error()
		j.logf("reading the scheduled state: %v; judging no scheduled run", err)
		return
	}
	j.heldReadErr = ""
	run, ok, err := newestFinishedScheduleRun(ctx, api, j.owner, j.repo)
	if err != nil {
		j.logf("listing the %s runs: %v; keeping run %d", postLandIntegrationWorkflowID, err, rec.RunID)
		rec.ReadError = err.Error()
		j.save(rec)
		return
	}
	next := rec
	next.ReadError = ""
	if ok && run.ID > rec.RunID {
		judged, err := j.judge(ctx, api, run)
		if err != nil {
			next = rec
			next.ReadError, next.FileError = "", ""
			var fe scheduleFileError
			if errors.As(err, &fe) {
				next.FileError = fe.Error()
			} else {
				next.ReadError = err.Error()
			}
			j.logf("scheduled run %d not judged: %v; keeping run %d", run.ID, err, rec.RunID)
			j.save(next)
			return
		}
		next = judged
	}
	if next != rec || j.unsaved != nil {
		j.save(next)
	}
}

// scheduleFileError is a run left unjudged because filing its finding failed.
type scheduleFileError struct {
	run forgejo.ActionRun
	err error
}

func (e scheduleFileError) Error() string {
	return fmt.Sprintf("run %d (%s): %v", e.run.ID, landworker.SanitizeStatusText(e.run.HTMLURL), e.err)
}

// judge files a failed run's findings or greens a passing run's log, returning the run's record.
// A success log read error or a failed filing returns an error, so the run is retried.
func (j *postLandSchedule) judge(ctx context.Context, api postLandIntegrationLogAPI, run forgejo.ActionRun) (postLandScheduleRecord, error) {
	pl := landworker.PostLand{Commit: run.CommitSHA, Target: "main"}
	red := &landworker.IntegrationRed{Rig: j.rig, Beads: j.beads, Logf: j.logf}
	switch run.Status {
	case forgejo.RunStatusSuccess, forgejo.RunStatusFailure:
		log, logErr := postLandIntegrationRunLog(ctx, api, j.owner, j.repo, run.ID, run.CommitSHA)
		red.Log = func(context.Context, landworker.PostLand) (string, error) { return log, logErr }
		if run.Status == forgejo.RunStatusSuccess {
			if logErr != nil {
				return postLandScheduleRecord{}, fmt.Errorf("reading the log of run %d: %w", run.ID, logErr)
			}
			red.Green(ctx, "", pl, landworker.PostLandResult{})
		} else {
			findings := landworker.IntegrationFindings(j.rig, run.CommitSHA, log, logErr)
			for i := range findings {
				findings[i].Detail += "\n" + landworker.SanitizeStatusText(run.HTMLURL) + failedTestLines(log)
			}
			if err := red.File(pl, findings); err != nil {
				return postLandScheduleRecord{}, scheduleFileError{run: run, err: err}
			}
		}
	default:
		j.logf("scheduled run %d ended %s: nothing to file", run.ID, run.Status)
	}
	return postLandScheduleRecord{RunID: run.ID, Status: run.Status, Commit: run.CommitSHA, URL: run.HTMLURL}, nil
}

// newestFinishedScheduleRun reads newest-first pages until a finished scheduled run, a short page, or the page cap.
func newestFinishedScheduleRun(ctx context.Context, api postLandIntegrationLogAPI, owner, repo string) (forgejo.ActionRun, bool, error) {
	var newest forgejo.ActionRun
	found := false
	for page := 1; page <= maxSchedulePages; page++ {
		list, err := api.ListRuns(ctx, owner, repo, forgejo.RunFilter{WorkflowID: postLandIntegrationWorkflowID, Page: page, Limit: scheduleRunPage})
		if err != nil {
			return forgejo.ActionRun{}, false, err
		}
		if list == nil {
			return forgejo.ActionRun{}, false, errors.New("the client returned no list")
		}
		if run, ok := newestScheduleRun(list.Runs); ok && (!found || run.ID > newest.ID) {
			newest, found = run, true
		}
		if found || len(list.Runs) < scheduleRunPage {
			break
		}
	}
	return newest, found, nil
}

// newestScheduleRun is the highest-id finished run the schedule started; a push run is never one.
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

// failedTestLines is "\n" and the package and test of each go test -json fail event, at most 20.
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
		b.WriteString("\n" + landworker.SanitizeStatusText(ev.Package+" "+ev.Test))
	}
	return b.String()
}

// load returns the held record, else the state file's; a missing file is the zero record.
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

// save writes rec; a failed write is logged and held in memory so this process does not re-judge.
func (j *postLandSchedule) save(rec postLandScheduleRecord) {
	if err := j.write(j.path, rec); err != nil {
		j.logf("writing the scheduled state: %v; holding run %d in memory", err, rec.RunID)
		j.unsaved = &rec
		return
	}
	j.unsaved = nil
}
