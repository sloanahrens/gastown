package jobs

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/update"
)

// updateStep is the daemon step the update row comes from.
var updateStep = []config.DaemonStep{{Name: updateJobName, Kind: config.DaemonStepPatrol}}

// writeUpdateHistory writes raw history.jsonl lines under the town's update
// state directory.
func writeUpdateHistory(t *testing.T, root, lines string) {
	t.Helper()
	writeFile(t, filepath.Join(update.Dir(root), "history.jsonl"), lines)
}

// jobsRow lists the jobs over steps and returns the one named name.
func jobsRow(t *testing.T, townRoot string, opts Options, steps []config.DaemonStep, name string) Job {
	t.Helper()
	rows, err := list(townRoot, opts, steps, testNow)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, j := range rows {
		if j.Name == name {
			return j
		}
	}
	t.Fatalf("no %q row in %d rows", name, len(rows))
	return Job{}
}

func TestJobsUpdateRow(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		history      string
		wantLastRun  time.Time
		wantOutcome  Outcome
		wantDuration int64
	}{
		{
			name: "finished run",
			history: `{"v":1,"run_id":"r1","outcome":"ok","ended_at":"2026-11-19T11:00:00Z",` +
				`"durations_ms":{"plan":100,"install":250}}` + "\n",
			wantLastRun:  time.Date(2026, 11, 19, 11, 0, 0, 0, time.UTC),
			wantOutcome:  OutcomeOK,
			wantDuration: 350,
		},
		{
			name: "failed newest run after an older ok run",
			history: `{"v":1,"run_id":"r1","outcome":"ok","ended_at":"2026-11-18T11:00:00Z",` +
				`"durations_ms":{"plan":100}}` + "\n" +
				`{"v":1,"run_id":"r2","outcome":"failed","ended_at":"2026-11-19T11:30:00Z",` +
				`"durations_ms":{"verify":42,"install":8}}` + "\n",
			wantLastRun:  time.Date(2026, 11, 19, 11, 30, 0, 0, time.UTC),
			wantOutcome:  OutcomeFailed,
			wantDuration: 50,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeUpdateHistory(t, root, c.history)

			j := jobsRow(t, root, Options{}, updateStep, updateJobName)
			if j.LastRun == nil || !j.LastRun.Equal(c.wantLastRun) {
				t.Errorf("LastRun = %v, want %v", j.LastRun, c.wantLastRun)
			}
			if j.Outcome != c.wantOutcome {
				t.Errorf("Outcome = %q, want %q", j.Outcome, c.wantOutcome)
			}
			if got := j.Stats["duration_ms"]; got != c.wantDuration {
				t.Errorf("Stats[duration_ms] = %d, want %d", got, c.wantDuration)
			}
			if j.State != StateOK {
				t.Errorf("State = %q, want ok for a run inside the nightly cadence", j.State)
			}
			if j.Cadence != nightlyCadence || j.Source != "" {
				t.Errorf("Cadence = %v, Source = %q, want %v from the nightly rule and no config source", j.Cadence, j.Source, nightlyCadence)
			}
		})
	}

	t.Run("empty history", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()

		j := jobsRow(t, root, Options{}, updateStep, updateJobName)
		if j.LastRun != nil {
			t.Errorf("LastRun = %v, want none for an empty history", j.LastRun)
		}
		if j.Outcome != "" {
			t.Errorf("Outcome = %q, want empty", j.Outcome)
		}
		if j.Stats != nil {
			t.Errorf("Stats = %v, want nil", j.Stats)
		}
		if j.State != StateNeverRun {
			t.Errorf("State = %q, want never_run", j.State)
		}
	})
}

func TestJobsUpdateRowOutcomeMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		outcome update.Outcome
		want    Outcome
	}{
		{update.OutcomeOK, OutcomeOK},
		{update.OutcomeRunning, OutcomeFailed},
		{update.OutcomePartial, OutcomeFailed},
		{update.OutcomeAborted, OutcomeFailed},
		{update.OutcomeFailed, OutcomeFailed},
		{update.OutcomeInterrupted, OutcomeFailed},
		{update.Outcome("not-an-outcome"), OutcomeFailed},
	}
	for _, c := range cases {
		t.Run(string(c.outcome), func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeUpdateHistory(t, root, fmt.Sprintf(
				`{"v":1,"run_id":"r1","outcome":%q,"ended_at":"2026-11-19T11:00:00Z","durations_ms":{}}`+"\n",
				c.outcome))

			j := jobsRow(t, root, Options{}, updateStep, updateJobName)
			if j.Outcome != c.want {
				t.Errorf("Outcome = %q, want %q for update outcome %q", j.Outcome, c.want, c.outcome)
			}
		})
	}
}

func TestJobsUpdateRowUnreadableHistory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// A directory where the history file belongs opens but cannot be read.
	if err := os.MkdirAll(filepath.Join(update.Dir(root), "history.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}

	j := jobsRow(t, root, Options{}, updateStep, updateJobName)
	if j.State != StateUnknown {
		t.Errorf("State = %q, want unknown for an unreadable history", j.State)
	}
	if j.LastRun != nil || j.Outcome != "" {
		t.Errorf("LastRun = %v, Outcome = %q, want neither for an unreadable history", j.LastRun, j.Outcome)
	}
}

func TestJobsUpdateRowCorruptHistory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// Every complete line is unreadable: nothing says whether the file is a
	// history of failed runs or junk, so the row is unknown, never never_run.
	writeUpdateHistory(t, root, "not json at all\n"+`{"v":2,"run_id":"r1"}`+"\n")

	j := jobsRow(t, root, Options{}, updateStep, updateJobName)
	if j.State != StateUnknown {
		t.Errorf("State = %q, want unknown for a history no line of which parses", j.State)
	}
	if j.LastRun != nil || j.Outcome != "" {
		t.Errorf("LastRun = %v, Outcome = %q, want neither for a corrupt history", j.LastRun, j.Outcome)
	}
}

func TestJobsUpdateRowWithoutEndTime(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeUpdateHistory(t, root, `{"v":1,"run_id":"r1","outcome":"ok","durations_ms":{"plan":100}}`+"\n")

	j := jobsRow(t, root, Options{}, updateStep, updateJobName)
	if j.State != StateUnknown {
		t.Errorf("State = %q, want unknown for a run with no end time", j.State)
	}
	if j.LastRun != nil {
		t.Errorf("LastRun = %v, want none for a run with no end time", j.LastRun)
	}
}
