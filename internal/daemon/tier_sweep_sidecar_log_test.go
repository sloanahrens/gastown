package daemon

import (
	"bytes"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

const logDindAll = `{"delta_nr_throttled":12,"delta_throttled_usec":1500000,"memory_peak":536870912,"memory_events_max":3,"oom_kill":1}`

// TestTierSweepLogDindCgroup pins the line logged from a run's last reading,
// the silence of a run with no sidecar, and the unreadable line for a bad file.
func TestTierSweepLogDindCgroup(t *testing.T) {
	t.Parallel()
	const prefix = "tier_sweep: gastown: run r1 dind cgroup"
	rows := []struct {
		name, body, want string
		asDir            bool
	}{
		{"all fields, the last of two lines", `{"delta_nr_throttled":99,"delta_throttled_usec":99000000,"memory_peak":1}` + "\n" + logDindAll + "\n", prefix + ": throttled 12 periods (1.5s), memory peak 512 MiB, memory.events max 3, oom_kill 1\n", false},
		{"optional fields absent", `{"delta_nr_throttled":1,"delta_throttled_usec":250000}` + "\n", prefix + ": throttled 1 periods (250ms), memory peak unread, memory.events max unread, oom_kill unread\n", false},
		{"missing file", "", "", false},
		{"blank lines", "\n  \n\t\n", "", false},
		{"last line is not JSON", logDindAll + "\nnot json\n", prefix + " unreadable: dind-cgroup.jsonl: last line is not a dind cgroup line\n", false},
		{"a directory where the file belongs", "", "~" + prefix + " unreadable: ", true},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, "dind-cgroup.jsonl")
			if r.asDir {
				mustMkdir(t, path)
			} else if r.body != "" {
				mustWrite(t, path, []byte(r.body))
			}
			var logs bytes.Buffer
			d := &Daemon{logger: log.New(&logs, "", 0)}
			d.tierSweepLogDindCgroup(sweeprunner.Spec{Rig: "gastown", RunID: "r1", OutDir: dir})
			if strings.HasPrefix(r.want, "~") {
				if got := logs.String(); !strings.HasPrefix(got, r.want[1:]) || strings.Count(got, "\n") != 1 {
					t.Fatalf("log = %q, want one line prefixed %q", got, r.want[1:])
				}
			} else if got := logs.String(); got != r.want {
				t.Fatalf("log = %q, want %q", got, r.want)
			}
		})
	}
}

// TestTierSweepRunnerLogsDindCgroup folds a run with a dind reading through
// tierSweepRunnerStageResult and asserts the logged line. Mutation: drop the
// call in tierSweepRunnerStageResult and this goes red.
func TestTierSweepRunnerLogsDindCgroup(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, _ := runnerCycleDaemon(t, now, runnerTestConfig(t), "")
	st := tierSweepStage{tiers: []string{"integration", "race"}, slot: true, rig: "gastown", tested: runnerTestSHA}
	spec, ok, err := d.tierSweepRunnerSpec(st)
	if err != nil || !ok {
		t.Fatalf("spec = %+v, ok = %v, err = %v; want the runner to take the stage", spec, ok, err)
	}
	mustWrite(t, filepath.Join(spec.OutDir, "dind-cgroup.jsonl"), []byte(logDindAll+"\n"))
	var logs bytes.Buffer
	d.logger = log.New(&logs, "", 0)
	d.tierSweepRunnerStageResult(st, spec, runnerTestResult(spec, now), tierSweepLaunch{exitCode: -1}, now)
	want := "tier_sweep: gastown: run " + spec.RunID + " dind cgroup: throttled 12 periods (1.5s), memory peak 512 MiB, memory.events max 3, oom_kill 1\n"
	if !bytes.Contains(logs.Bytes(), []byte(want)) {
		t.Errorf("log missing %q; got:\n%s", want, logs.String())
	}
}
