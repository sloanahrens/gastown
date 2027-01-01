package jobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/jobledger"
	"github.com/steveyegge/gastown/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.HermeticMain(m))
}

var testNow = time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

// writeFile creates path and its parents under the test's own directory.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeMayorDaemon writes mayor/daemon.json with the given patrols JSON.
func writeMayorDaemon(t *testing.T, root, patrols string) {
	t.Helper()
	writeFile(t, filepath.Join(root, "mayor", "daemon.json"),
		`{"type":"daemon-patrol-config","version":1,"patrols":`+patrols+`}`)
}

// writeLastRun writes the daemon's last-run record with one entry per name.
func writeLastRun(t *testing.T, root string, at map[string]time.Time) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"last_run": at})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "daemon", "patrol_last_run.json"), string(data))
}

func TestJobsState(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		patrols  string     // mayor/daemon.json patrols object
		lastRun  *time.Time // nil: no last-run entry for the job
		runsFile string     // raw last-run file; overrides lastRun when set
		runsDir  bool       // the last-run record's path is a directory
		want     State
	}{
		{
			name:    "never run with a cadence",
			patrols: `{"job":{"interval":"1h"}}`,
			want:    StateNeverRun,
		},
		{
			name:    "overdue just past the bound",
			patrols: `{"job":{"interval":"1h"}}`,
			lastRun: ptrTime(testNow.Add(-(time.Hour + 15*time.Minute + time.Second))),
			want:    StateOverdue,
		},
		{
			name:    "ok just inside the bound",
			patrols: `{"job":{"interval":"1h"}}`,
			lastRun: ptrTime(testNow.Add(-(time.Hour + 15*time.Minute))),
			want:    StateOK,
		},
		{
			name:    "ok inside the ten-minute floor for a short cadence",
			patrols: `{"job":{"interval":"5m"}}`,
			lastRun: ptrTime(testNow.Add(-15 * time.Minute)),
			want:    StateOK,
		},
		{
			name:    "overdue just past the ten-minute floor for a short cadence",
			patrols: `{"job":{"interval":"5m"}}`,
			lastRun: ptrTime(testNow.Add(-(15*time.Minute + time.Second))),
			want:    StateOverdue,
		},
		{
			name:    "ok within the cadence",
			patrols: `{"job":{"interval":"1h"}}`,
			lastRun: ptrTime(testNow.Add(-10 * time.Minute)),
			want:    StateOK,
		},
		{
			name:    "no cadence is never ok, even with a run recorded",
			patrols: `{"job":{"enabled":true}}`,
			lastRun: ptrTime(testNow.Add(-time.Hour)),
			want:    StateNoCadence,
		},
		{
			name:     "unreadable last-run file is unknown",
			patrols:  `{"job":{"interval":"1h"}}`,
			runsFile: `{"last_run":`,
			want:     StateUnknown,
		},
		{
			name:    "last-run record that is a directory is unknown",
			patrols: `{"job":{"interval":"1h"}}`,
			runsDir: true,
			want:    StateUnknown,
		},
		{
			name:    "the daily word on a patrol other than disk_maintenance is unknown",
			patrols: `{"job":{"interval":"daily"}}`,
			want:    StateUnknown,
		},
		{
			name:    "interval that is not a Go duration is unknown",
			patrols: `{"job":{"interval":"banana"}}`,
			want:    StateUnknown,
		},
		{
			name:    "negative interval is unknown",
			patrols: `{"job":{"interval":"-1h"}}`,
			want:    StateUnknown,
		},
		{
			name:    "negative interval under an hour is unknown",
			patrols: `{"job":{"interval":"-5m"}}`,
			want:    StateUnknown,
		},
		{
			name:    "patrol entry that is not an object is unknown",
			patrols: `{"job":"1h"}`,
			want:    StateUnknown,
		},
		{
			name:    "enabled null is unknown, never ok",
			patrols: `{"job":{"interval":"1h","enabled":null}}`,
			lastRun: ptrTime(testNow.Add(-time.Minute)),
			want:    StateUnknown,
		},
		{
			name:    "enabled that is a string is unknown",
			patrols: `{"job":{"interval":"1h","enabled":"false"}}`,
			lastRun: ptrTime(testNow.Add(-time.Minute)),
			want:    StateUnknown,
		},
		{
			name:    "enabled that is a number is unknown",
			patrols: `{"job":{"interval":"1h","enabled":1}}`,
			lastRun: ptrTime(testNow.Add(-time.Minute)),
			want:    StateUnknown,
		},
		{
			name:    "enabled that is an object is unknown",
			patrols: `{"job":{"interval":"1h","enabled":{}}}`,
			lastRun: ptrTime(testNow.Add(-time.Minute)),
			want:    StateUnknown,
		},
		{
			name:    "enabled that is an array is unknown",
			patrols: `{"job":{"interval":"1h","enabled":[]}}`,
			lastRun: ptrTime(testNow.Add(-time.Minute)),
			want:    StateUnknown,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeMayorDaemon(t, root, c.patrols)
			switch {
			case c.runsDir:
				if err := os.MkdirAll(filepath.Join(root, "daemon", "patrol_last_run.json"), 0o755); err != nil {
					t.Fatal(err)
				}
			case c.runsFile != "":
				writeFile(t, filepath.Join(root, "daemon", "patrol_last_run.json"), c.runsFile)
			case c.lastRun != nil:
				writeLastRun(t, root, map[string]time.Time{"job": *c.lastRun})
			}

			job := jobsRow(t, root, Options{}, []config.DaemonStep{{Name: "job", Kind: config.DaemonStepPatrol}}, "job")
			if job.State != c.want {
				t.Errorf("State = %q, want %q", job.State, c.want)
			}
		})
	}
}

// TestJobsGrace: Grace is graceOf, the cadence's quarter floored at minGrace.
func TestJobsGrace(t *testing.T) {
	t.Parallel()
	for cadence, want := range map[time.Duration]time.Duration{
		30 * time.Minute: 10 * time.Minute,
		4 * time.Hour:    time.Hour,
	} {
		if got := Grace(cadence); got != want || got != graceOf(cadence) {
			t.Errorf("Grace(%s) = %s, want %s (graceOf %s)", cadence, got, want, graceOf(cadence))
		}
	}
}

// TestJobsNullPatrolEntry is om minor gt-tqda8p: a null patrol entry decodes
// to the zero entry, which is how the daemon reads it, so its row reads
// no_cadence; a string entry is not an object, fails to decode, and its row
// reads unknown.
func TestJobsNullPatrolEntry(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		patrols string
		want    State
	}{
		{
			name:    "a null patrol entry reads no_cadence",
			patrols: `{"job":null}`,
			want:    StateNoCadence,
		},
		{
			name:    "a string patrol entry reads unknown",
			patrols: `{"job":"1h"}`,
			want:    StateUnknown,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeMayorDaemon(t, root, c.patrols)
			job := jobsRow(t, root, Options{}, []config.DaemonStep{{Name: "job", Kind: config.DaemonStepPatrol}}, "job")
			if job.State != c.want {
				t.Errorf("State = %q, want %q", job.State, c.want)
			}
		})
	}
}

// TestJobsLastRunIsADirectory is om minor gt-tqda8p: a last-run record whose
// path is a directory is a read error, not a missing record, so every cadenced
// job row reads unknown; a missing record would leave them never_run.
func TestJobsLastRunIsADirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeMayorDaemon(t, root, `{"hourly":{"interval":"1h"},"frequent":{"interval":"5m"},"session":{"interval":"2h"}}`)
	steps := []config.DaemonStep{
		{Name: "hourly", Kind: config.DaemonStepPatrol},
		{Name: "frequent", Kind: config.DaemonStepPatrol},
		{Name: "session", Kind: config.DaemonStepPatrol},
	}
	if err := os.MkdirAll(filepath.Join(root, "daemon", "patrol_last_run.json"), 0o755); err != nil {
		t.Fatal(err)
	}

	jobs, err := list(root, Options{}, steps, testNow)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, s := range steps {
		j, ok := findJob(jobs, s.Name)
		if !ok {
			t.Errorf("no %q row", s.Name)
			continue
		}
		if j.Cadence == 0 {
			t.Errorf("%s: Cadence = 0, want the configured interval", s.Name)
		}
		if j.State != StateUnknown {
			t.Errorf("%s: State = %q, want unknown for an unreadable last-run record", s.Name, j.State)
		}
	}
}

// TestJobsDisabledPatrolIsNotOverdue is bead gt-378vji: a patrol whose config
// entry says enabled false has nothing due, however old its last run, and keeps
// that run on the row; the same entry with enabled true or with no enabled key
// is judged by its cadence as before.
func TestJobsDisabledPatrolIsNotOverdue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		patrols string
		want    State
	}{
		{
			name:    "enabled false with a 19-day-old run is off",
			patrols: `{"job":{"interval":"1h","enabled":false}}`,
			want:    StateOff,
		},
		{
			name:    "enabled true with a 19-day-old run is overdue",
			patrols: `{"job":{"interval":"1h","enabled":true}}`,
			want:    StateOverdue,
		},
		{
			name:    "no enabled key with a 19-day-old run is overdue",
			patrols: `{"job":{"interval":"1h"}}`,
			want:    StateOverdue,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeMayorDaemon(t, root, c.patrols)
			lastRun := testNow.Add(-19 * 24 * time.Hour)
			writeLastRun(t, root, map[string]time.Time{"job": lastRun})

			job := jobsRow(t, root, Options{}, []config.DaemonStep{{Name: "job", Kind: config.DaemonStepPatrol}}, "job")
			if job.State != c.want {
				t.Errorf("State = %q, want %q", job.State, c.want)
			}
			if job.LastRun == nil || !job.LastRun.Equal(lastRun) {
				t.Errorf("LastRun = %v, want the recorded run %v kept on the row", job.LastRun, lastRun)
			}
			if c.want == StateOff && job.Due != nil {
				t.Errorf("Due = %v, want none: nothing is due for a patrol turned off", *job.Due)
			}
		})
	}
}

// TestJobsPluginCadence is bead gt-o8ok33: a cooldown plugin's row takes its
// cadence from its plugin.md gate duration plus its script timeout, so a plugin
// that stopped running reads overdue like a patrol. No plugin.md or another
// gate type stays no_cadence, container_off stays off, a patrol config entry
// wins, and a duration that does not parse reads unknown and failed with its
// error text. A cooldown plugin with no last-run entry reads never_run, and one
// the daemon has nothing to run reads unknown and failed naming it.
func TestJobsPluginCadence(t *testing.T) {
	t.Parallel()
	md := func(gate, duration string) string {
		return fmt.Sprintf("+++\nname = \"p\"\n[gate]\ntype = %q\nduration = %q\n[execution]\ntype = \"script\"\ntimeout = \"15m\"\n+++\n", gate, duration)
	}
	// noRunSh rows ship no run.sh, so the daemon has nothing to run.
	cases := []struct {
		name, md, patrols, off, rig string
		container, noRunSh          bool
		ago, cadence                time.Duration
		want                        State
		wantOutcome                 Outcome
		wantErr                     string
		noLastRun                   bool
	}{
		{"overdue past duration plus timeout plus grace", md("cooldown", "60m"), "{}", "[]", "", false, false, 94 * time.Minute, 75 * time.Minute, StateOverdue, "", "", false},
		{"ok inside duration plus timeout plus grace", md("cooldown", "60m"), "{}", "[]", "", false, false, 90 * time.Minute, 75 * time.Minute, StateOK, "", "", false},
		{"no timeout uses the 10m default", "+++\nname = \"p\"\n[gate]\ntype = \"cooldown\"\nduration = \"60m\"\n[execution]\ntype = \"script\"\n+++\n", "{}", "[]", "", false, false, 88 * time.Minute, 70 * time.Minute, StateOverdue, "", "", false},
		{"no plugin.md stays no_cadence", "", "{}", "[]", "", false, false, 94 * time.Minute, 0, StateNoCadence, "", "", false},
		{"another gate type stays no_cadence", md("cron", "60m"), "{}", "[]", "", false, false, 94 * time.Minute, 0, StateNoCadence, "", "", false},
		{"plugin in container_off stays off", md("cooldown", "60m"), "{}", `["p"]`, "", true, false, 94 * time.Minute, 75 * time.Minute, StateOff, "", "", false},
		{"plugin with nothing to run in container_off stays off", md("cooldown", "60m"), "{}", `["p"]`, "", true, true, 94 * time.Minute, 75 * time.Minute, StateOff, "", "", false},
		{"patrol config interval wins", md("cooldown", "60m"), `{"p":{"interval":"2h"}}`, "[]", "", false, false, 94 * time.Minute, 2 * time.Hour, StateOK, "", "", false},
		{"unparseable duration reads unknown and failed", md("cooldown", "banana"), "{}", "[]", "", false, false, 94 * time.Minute, 0, StateUnknown, OutcomeFailed, "gate duration", false},
		{"negative duration reads unknown and failed", md("cooldown", "-10m"), "{}", "[]", "", false, false, 94 * time.Minute, 0, StateUnknown, OutcomeFailed, "negative", false},
		{"rig plugin is read", md("cooldown", "60m"), "{}", "[]", "rig", false, false, 94 * time.Minute, 75 * time.Minute, StateOverdue, "", "", false},
		{"a cooldown plugin that never ran reads never_run", md("cooldown", "60m"), "{}", "[]", "", false, false, 0, 75 * time.Minute, StateNeverRun, "", "", true},
		{"a cooldown plugin with nothing to run reads unknown and failed", md("cooldown", "60m"), "{}", "[]", "", false, true, 0, 0, StateUnknown, OutcomeFailed, "plugin p: not runnable: the daemon has nothing to run", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "mayor", "daemon.json"),
				`{"type":"daemon-patrol-config","version":1,"container_off":`+c.off+`,"patrols":`+c.patrols+`}`)
			dir := "."
			if c.rig != "" {
				dir = c.rig
				writeFile(t, filepath.Join(root, "mayor", "rigs.json"), `{"version":1,"rigs":{"rig":{}}}`)
			}
			if c.md != "" {
				pluginDir := filepath.Join(root, dir, "plugins", "p")
				writeFile(t, filepath.Join(pluginDir, "plugin.md"), c.md)
				if !c.noRunSh {
					writeFile(t, filepath.Join(pluginDir, "run.sh"), "exit 0\n")
				}
			}
			if !c.noLastRun {
				writeLastRun(t, root, map[string]time.Time{"p": testNow.Add(-c.ago)})
			}
			job := jobsRow(t, root, Options{Getenv: containerEnv(c.container)}, []config.DaemonStep{{Name: "p", Kind: config.DaemonStepPlugin}}, "p")
			if job.Cadence != c.cadence || job.State != c.want || job.Outcome != c.wantOutcome || !strings.Contains(job.Error, c.wantErr) || (c.wantErr == "" && job.Error != "") {
				t.Errorf("Cadence = %v, State = %q, Outcome = %q, Error = %q; want %v, %q, %q, error containing %q",
					job.Cadence, job.State, job.Outcome, job.Error, c.cadence, c.want, c.wantOutcome, c.wantErr)
			}
		})
	}
}

// TestJobsPluginCadenceUnreadable is bead gt-o8ok33: an unlistable town or rig
// plugins directory (forced through the injected reader), an unparseable
// plugin.md or an unreadable rigs.json gives one unknown failed
// row with its error text; List returns no error and the other rows hold.
func TestJobsPluginCadenceUnreadable(t *testing.T) {
	t.Parallel()
	denied := errors.New("directory denied")
	cases := []struct {
		name, rigsJSON, failDir, wantRow, wantErr, md string
	}{
		{"unlistable town plugins directory", "", "plugins", "plugins:plugins", denied.Error(), ""},
		{"unlistable rig plugins directory", `{"version":1,"rigs":{"rig":{}}}`, "rig/plugins", "plugins:rig/plugins", denied.Error(), ""},
		{"unparseable plugin.md", "", "", "app-promote", "missing TOML frontmatter", "+++\nname = \"app-promote\"\n[gate"},
		{"unreadable rigs.json", `{"version":1,"rigs":{`, "", rigsConfigRow, "read rigs config", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "mayor", "daemon.json"),
				`{"type":"daemon-patrol-config","version":1,"patrols":{"landing_infra":{"interval":"1h"}}}`)
			writeLastRun(t, root, map[string]time.Time{"landing_infra": testNow.Add(-2 * time.Hour)})
			if c.rigsJSON != "" {
				writeFile(t, filepath.Join(root, "mayor", "rigs.json"), c.rigsJSON)
			}
			if c.md != "" {
				writeFile(t, filepath.Join(root, "plugins", "app-promote", "plugin.md"), c.md)
			}
			opts := Options{Getenv: containerEnv(false)}
			if c.failDir != "" {
				dir := filepath.Join(root, c.failDir)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				opts.pluginReadDir = func(dir string) ([]os.DirEntry, error) {
					if dir == filepath.Join(root, c.failDir) {
						return nil, denied
					}
					return os.ReadDir(dir)
				}
			}
			rows, err := List(root, opts, testNow)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			row, ok := findJob(rows, c.wantRow)
			if !ok || row.State != StateUnknown || row.Outcome != OutcomeFailed || !strings.Contains(row.Error, c.wantErr) {
				t.Errorf("%q = %+v (found %t); want unknown, failed, error containing %q", c.wantRow, row, ok, c.wantErr)
			}
			other, ok := findJob(rows, "landing_infra")
			if !ok || other.State != StateOverdue || other.Outcome != "" || other.Error != "" {
				t.Errorf("landing_infra = %+v (found %t); want overdue and untouched", other, ok)
			}
		})
	}
}

// TestJobsDisabledPatrolIgnoresRunDue is bead gt-378vji: a run the ledger holds
// for a patrol turned off supplies the row's last run, but its own next-due time
// does not judge the row, which stays off with nothing due.
func TestJobsDisabledPatrolIgnoresRunDue(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeMayorDaemon(t, root, `{"job":{"interval":"1h","enabled":false}}`)
	due := testNow.Add(-5 * time.Minute)
	appendLedgerRuns(t, root, jobledger.Run{
		Job:       "job",
		StartedAt: testNow.Add(-11 * time.Minute),
		EndedAt:   testNow.Add(-10 * time.Minute),
		Outcome:   "ok",
		NextDue:   &due,
	})

	job := jobsRow(t, root, Options{}, []config.DaemonStep{{Name: "job", Kind: config.DaemonStepPatrol}}, "job")
	if job.State != StateOff {
		t.Errorf("State = %q, want off: the patrol is off, so the run's next-due time does not judge it", job.State)
	}
	if job.Due != nil {
		t.Errorf("Due = %v, want none for a patrol turned off", *job.Due)
	}
	if job.LastRun == nil || !job.LastRun.Equal(testNow.Add(-10*time.Minute)) {
		t.Errorf("LastRun = %v, want the ledger run's end kept on the row", job.LastRun)
	}
}

// TestStateOfSwitchedOffPatrol is bead gt-0v6xqw: a patrol whose config entry
// says enabled false reads off and keeps its last run. An enabled patrol with no
// interval still reads no_cadence, and an unreadable input still reads unknown,
// whether or not the patrol is off.
func TestStateOfSwitchedOffPatrol(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		patrols  string
		lastRun  *time.Time // nil: no last-run entry for the job
		runsFile string     // raw last-run file; overrides lastRun when set
		runsDir  bool       // the last-run record's path is a directory
		want     State
	}{
		{
			name:    "off with a 19-day-old run is off",
			patrols: `{"job":{"interval":"1h","enabled":false}}`,
			lastRun: ptrTime(testNow.Add(-19 * 24 * time.Hour)),
			want:    StateOff,
		},
		{
			name:    "off with no run is off",
			patrols: `{"job":{"interval":"1h","enabled":false}}`,
			want:    StateOff,
		},
		{
			name:    "off with no interval is off",
			patrols: `{"job":{"enabled":false}}`,
			want:    StateOff,
		},
		{
			name:    "enabled with no interval is no_cadence",
			patrols: `{"job":{"enabled":true}}`,
			lastRun: ptrTime(testNow.Add(-time.Hour)),
			want:    StateNoCadence,
		},
		{
			name:     "off with an unreadable last-run file is unknown",
			patrols:  `{"job":{"interval":"1h","enabled":false}}`,
			runsFile: `{"last_run":`,
			want:     StateUnknown,
		},
		{
			name:    "off with a last-run record that is a directory is unknown",
			patrols: `{"job":{"interval":"1h","enabled":false}}`,
			runsDir: true,
			want:    StateUnknown,
		},
		{
			name:    "off with an interval that is not a Go duration is unknown",
			patrols: `{"job":{"interval":"banana","enabled":false}}`,
			want:    StateUnknown,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeMayorDaemon(t, root, c.patrols)
			switch {
			case c.runsDir:
				if err := os.MkdirAll(filepath.Join(root, "daemon", "patrol_last_run.json"), 0o755); err != nil {
					t.Fatal(err)
				}
			case c.runsFile != "":
				writeFile(t, filepath.Join(root, "daemon", "patrol_last_run.json"), c.runsFile)
			case c.lastRun != nil:
				writeLastRun(t, root, map[string]time.Time{"job": *c.lastRun})
			}

			job := jobsRow(t, root, Options{}, []config.DaemonStep{{Name: "job", Kind: config.DaemonStepPatrol}}, "job")
			if job.State != c.want {
				t.Errorf("State = %q, want %q", job.State, c.want)
			}
			if c.lastRun != nil && (job.LastRun == nil || !job.LastRun.Equal(*c.lastRun)) {
				t.Errorf("LastRun = %v, want the recorded run %v kept on the row", job.LastRun, *c.lastRun)
			}
		})
	}
}

// containerEnv answers the environment of the town's container daemon when
// container is set, and an environment with no container marker otherwise.
func containerEnv(container bool) func(string) string {
	return func(key string) string {
		if container && key == config.ContainerModeEnv {
			return config.SupervisorContainer
		}
		return ""
	}
}

// TestJobsNotRunByTheDaemonReadsOff is bead gt-iarp2q: a step the daemon would
// not run reads off and keeps its last run, whether its patrol is opt-in with
// no block or off in its config. A name container_off lists reads off only in
// container mode, where the daemon skips it, not in the launchd daemon.
func TestJobsNotRunByTheDaemonReadsOff(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, patrols, containerOff, step string
		kind                              config.DaemonStepKind
		container                         bool
		want                              State
	}{
		{"opt-in patrol with no block", `{}`, "", "findings_filer", config.DaemonStepPatrol, false, StateOff},
		{"opt-in patrol enabled true", `{"findings_filer":{"interval":"1h","enabled":true}}`, "", "findings_filer", config.DaemonStepPatrol, false, StateOverdue},
		{"default-on patrol with no block", `{}`, "", "landing_infra", config.DaemonStepPatrol, false, StateNoCadence},
		{"enabled false", `{"findings_filer":{"interval":"1h","enabled":false}}`, "", "findings_filer", config.DaemonStepPatrol, false, StateOff},
		{"plugin in container_off, container mode", `{}`, `"polecat-image"`, "polecat-image", config.DaemonStepPlugin, true, StateOff},
		{"plugin in container_off, outside container mode", `{}`, `"polecat-image"`, "polecat-image", config.DaemonStepPlugin, false, StateNoCadence},
		{"plugin not in container_off, container mode", `{}`, `"polecat-image"`, "hm-sync", config.DaemonStepPlugin, true, StateNoCadence},
		{"patrol in container_off, container mode", `{"findings_filer":{"interval":"1h","enabled":true}}`, `"findings_filer"`, "findings_filer", config.DaemonStepPatrol, true, StateOff},
		{"patrol in container_off, outside container mode", `{"findings_filer":{"interval":"1h","enabled":true}}`, `"findings_filer"`, "findings_filer", config.DaemonStepPatrol, false, StateOverdue},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "mayor", "daemon.json"),
				`{"type":"daemon-patrol-config","version":1,"container_off":[`+c.containerOff+`],"patrols":`+c.patrols+`}`)
			lastRun := testNow.Add(-19 * 24 * time.Hour)
			writeLastRun(t, root, map[string]time.Time{c.step: lastRun})
			job := jobsRow(t, root, Options{Getenv: containerEnv(c.container)}, []config.DaemonStep{{Name: c.step, Kind: c.kind}}, c.step)
			if job.State != c.want || job.LastRun == nil || !job.LastRun.Equal(lastRun) {
				t.Errorf("State = %q, LastRun = %v, want %q with the run %v kept", job.State, job.LastRun, c.want, lastRun)
			}
		})
	}
}

// TestJobsUnreadablePatrolConfig is bead gt-rwc3lr: a patrol config the daemon
// cannot decode gives one failed patrol_config row naming the file, and no row
// reads off from it. An absent or valid config gives no such row.
func TestJobsUnreadablePatrolConfig(t *testing.T) {
	t.Parallel()
	hermetic := Options{Getenv: containerEnv(false)}
	t.Run("undeclared key under patrols", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeMayorDaemon(t, root, `{"polecat-image":{"interval":"1h"},"findings_filer":{"interval":"1h","enabled":true}}`)
		writeLastRun(t, root, map[string]time.Time{"findings_filer": testNow.Add(-19 * 24 * time.Hour)})
		rows, err := List(root, hermetic, testNow)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		row, ok := findJob(rows, patrolConfigRow)
		if !ok || row.State != StateUnknown || row.Outcome != OutcomeFailed || row.Source != "mayor/daemon.json" {
			t.Errorf("%s = %+v, want one unknown failed row naming mayor/daemon.json", patrolConfigRow, row)
		}
		for _, j := range rows {
			if j.State == StateOff || (j.Name == "findings_filer" && j.State != StateOverdue) {
				t.Errorf("%s reads %q from the unreadable config, want overdue for findings_filer and no off", j.Name, j.State)
			}
		}
	})
	t.Run("valid config", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeMayorDaemon(t, root, `{"findings_filer":{"interval":"1h","enabled":true}}`)
		rows, err := List(root, hermetic, testNow)
		if _, ok := findJob(rows, patrolConfigRow); err != nil || ok {
			t.Errorf("valid config: err %v, %s row %t, want no error and no row", err, patrolConfigRow, ok)
		}
	})
	t.Run("no config", func(t *testing.T) {
		t.Parallel()
		rows, err := List(t.TempDir(), hermetic, testNow)
		findings, _ := findJob(rows, "findings_filer")
		if _, ok := findJob(rows, patrolConfigRow); err != nil || ok || findings.State != StateOff {
			t.Errorf("no config: err %v, %s row %t, findings_filer %q, want no error, no row, and off", err, patrolConfigRow, ok, findings.State)
		}
	})
	t.Run("invalid JSON", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "mayor", "daemon.json"), `{"polecat-image":`)
		rows, err := List(root, hermetic, testNow)
		if _, ok := findJob(rows, patrolConfigRow); err == nil || ok {
			t.Errorf("invalid JSON: err %v, %s row %t, want the list's error and no row", err, patrolConfigRow, ok)
		}
	})
	// daemon.ReadPatrolConfig refuses a settings/config.json it cannot read, so
	// the list shows the failed row rather than a silent no-config read.
	for _, c := range []struct{ name, body string }{
		{"settings not a JSON object", `[]`},
		{"settings invalid JSON", `{"daemon":`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, config.TownSettingsPath(root), c.body)
			rows, err := List(root, hermetic, testNow)
			row, ok := findJob(rows, patrolConfigRow)
			if err != nil || !ok || row.State != StateUnknown || row.Outcome != OutcomeFailed {
				t.Errorf("%s: err %v, %s = %+v, want no error and one unknown failed row", c.name, err, patrolConfigRow, row)
			}
			for _, j := range rows {
				if j.State == StateOff {
					t.Errorf("%s reads %s off from the unreadable settings file, want no off row", c.name, j.Name)
				}
			}
		})
	}
}

// TestJobsClusterDriftHasTheBuiltInCadence is bead gt-sik4mh: the cluster_drift
// row takes the drift patrol's 15 minute cadence when the config names no
// interval, so a stopped patrol reads overdue instead of no_cadence. A config
// interval still wins, an unreadable entry still reads unknown, and another
// step gains no cadence from it.
func TestJobsClusterDriftHasTheBuiltInCadence(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, step, patrols string
		lastRun             *time.Time // nil: no last-run entry for the step
		wantCadence         time.Duration
		wantState           State
	}{
		{"built-in cadence with no run reads never_run", "cluster_drift", `{"cluster_drift":{"enabled":true}}`, nil, daemon.ClusterDriftInterval, StateNeverRun},
		{"a run five minutes ago reads ok", "cluster_drift", `{"cluster_drift":{"enabled":true}}`, ptrTime(testNow.Add(-5 * time.Minute)), daemon.ClusterDriftInterval, StateOK},
		{"a run two hours ago reads overdue", "cluster_drift", `{"cluster_drift":{"enabled":true}}`, ptrTime(testNow.Add(-2 * time.Hour)), daemon.ClusterDriftInterval, StateOverdue},
		{"disabled reads off", "cluster_drift", `{"cluster_drift":{"enabled":false}}`, nil, daemon.ClusterDriftInterval, StateOff},
		{"a config interval wins", "cluster_drift", `{"cluster_drift":{"enabled":true,"interval":"1h"}}`, nil, time.Hour, StateNeverRun},
		{"an unreadable entry reads unknown", "cluster_drift", `{"cluster_drift":"x"}`, nil, 0, StateUnknown},
		{"another step with no interval gains no cadence", "doctor_dog", `{"doctor_dog":{"enabled":true}}`, nil, 0, StateNoCadence},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeMayorDaemon(t, root, c.patrols)
			if c.lastRun != nil {
				writeLastRun(t, root, map[string]time.Time{c.step: *c.lastRun})
			}
			job := jobsRow(t, root, Options{}, []config.DaemonStep{{Name: c.step, Kind: config.DaemonStepPatrol}}, c.step)
			if job.Cadence != c.wantCadence {
				t.Errorf("Cadence = %v, want %v", job.Cadence, c.wantCadence)
			}
			if job.State != c.wantState {
				t.Errorf("State = %q, want %q", job.State, c.wantState)
			}
		})
	}
}

// TestJobsCalendarPatrolsHaveTheBuiltInCadence is bead gt-jm5yhz: a calendar
// patrol reads its daemon constant as cadence, so a stopped one reads overdue,
// not no_cadence. A config interval still wins, and a switched-off patrol reads off.
func TestJobsCalendarPatrolsHaveTheBuiltInCadence(t *testing.T) {
	t.Parallel()
	type row struct {
		name, patrols string // patrols formats the patrol's name as %[1]q
		ago, cadence  time.Duration
		state         State
	}
	steps := []struct {
		name           string
		interval       time.Duration
		configInterval bool // only this block declares an interval
	}{
		{"image_pin_layers", daemon.ImagePinLayersInterval, false},
		{"rework_numbers", daemon.ReworkNumbersInterval, false},
		{"scheduled_maintenance", daemon.ScheduledMaintenanceInterval, true},
	}
	for _, s := range steps {
		rows := []row{
			{"ok", `{%[1]q:{"enabled":true}}`, 2 * time.Hour, s.interval, StateOK},
			{"overdue", `{%[1]q:{"enabled":true}}`, 2 * s.interval, s.interval, StateOverdue},
			{"off", `{%[1]q:{"enabled":false}}`, 2 * time.Hour, s.interval, StateOff},
		}
		if s.configInterval {
			rows = append(rows, row{"config_interval_wins", `{%[1]q:{"enabled":true,"interval":"1h"}}`, 2 * time.Hour, time.Hour, StateOverdue})
		}
		for _, c := range rows {
			t.Run(s.name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				writeMayorDaemon(t, root, fmt.Sprintf(c.patrols, s.name))
				writeLastRun(t, root, map[string]time.Time{s.name: testNow.Add(-c.ago)})
				job := jobsRow(t, root, Options{}, []config.DaemonStep{{Name: s.name, Kind: config.DaemonStepPatrol}}, s.name)
				if job.Cadence != c.cadence || job.State != c.state {
					t.Errorf("Cadence = %v, State = %q; want %v, %q", job.Cadence, job.State, c.cadence, c.state)
				}
			})
		}
	}
}

// TestJobsPatrolDefaultIntervalIsTheCadence is bead gt-pg7m5h: a self-timed
// patrol with no config interval reads its code default as cadence. A config
// interval still wins, and a name the default does not carry reads no_cadence.
func TestJobsPatrolDefaultIntervalIsTheCadence(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"reconciler", "image_pins", "om_lessons", "events_prune", "git_hygiene", "outbox_poll"} {
		interval, ok := daemon.PatrolDefaultInterval(name)
		if !ok {
			t.Fatalf("%s has no code-default interval", name)
		}
		rows := []struct {
			name, patrols string
			ago           time.Duration
			state         State
		}{
			{"ok", `{%[1]q:{"enabled":true}}`, interval / 2, StateOK},
			{"overdue", `{%[1]q:{"enabled":true}}`, 4 * interval, StateOverdue},
			{"off", `{%[1]q:{"enabled":false}}`, 4 * interval, StateOff},
		}
		for _, c := range rows {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				writeMayorDaemon(t, root, fmt.Sprintf(c.patrols, name))
				writeLastRun(t, root, map[string]time.Time{name: testNow.Add(-c.ago)})
				job := jobsRow(t, root, Options{}, []config.DaemonStep{{Name: name, Kind: config.DaemonStepPatrol}}, name)
				if job.Cadence != interval || job.State != c.state {
					t.Errorf("Cadence = %v, State = %q; want %v, %q", job.Cadence, job.State, interval, c.state)
				}
			})
		}
	}
	cases := []struct {
		name, step, patrols string
		wantCadence         time.Duration
		wantState           State
	}{
		{"a config interval wins", "reconciler", `{"reconciler":{"enabled":true,"interval":"1h"}}`, time.Hour, StateNeverRun},
		{"a patrol the default does not name reads no_cadence", "doctor_dog", `{"doctor_dog":{"enabled":true}}`, 0, StateNoCadence},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeMayorDaemon(t, root, c.patrols)
			job := jobsRow(t, root, Options{}, []config.DaemonStep{{Name: c.step, Kind: config.DaemonStepPatrol}}, c.step)
			if job.Cadence != c.wantCadence || job.State != c.wantState {
				t.Errorf("Cadence = %v, State = %q; want %v, %q", job.Cadence, job.State, c.wantCadence, c.wantState)
			}
		})
	}
}

func TestJobsRowPerStep(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	jobs, err := List(root, Options{}, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	steps := config.DaemonSteps()
	// The unlisted steps stay in the schema but make no row, so the live steps
	// and the unknown node disk row make the list.
	unlisted := []string{retiredStepName, retiredMainBranchStepName, retiredRebuildHMStepName, retiredRebuildOMStepName, "town_state_backup"}
	live := make([]config.DaemonStep, 0, len(steps))
	for _, s := range steps {
		if !slices.Contains(unlisted, s.Name) {
			live = append(live, s)
		}
	}
	if len(jobs) != len(live)+1 {
		t.Fatalf("got %d rows, want %d live step rows plus the node_disk row", len(jobs), len(live)+1)
	}
	for i, s := range live {
		if jobs[i].Name != s.Name || jobs[i].Kind != s.Kind {
			t.Errorf("row %d = %s (%s), want %s (%s)", i, jobs[i].Name, jobs[i].Kind, s.Name, s.Kind)
		}
	}
	if _, ok := findJob(jobs, nodeDiskJobName); !ok {
		t.Errorf("no %q row in %d rows", nodeDiskJobName, len(jobs))
	}
	if _, ok := findJob(jobs, doltGCName); ok {
		t.Errorf("dolt_gc row present, want none without maintenance state")
	}
}

// TestListLeavesOutTheRetiredMainBranchTest: the retired main_branch_test patrol
// makes no row, and it has neither a family nor a hover sentence.
func TestListLeavesOutTheRetiredMainBranchTest(t *testing.T) {
	t.Parallel()
	rows, err := List(t.TempDir(), Options{}, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if _, ok := findJob(rows, retiredMainBranchStepName); ok {
		t.Errorf("the list has a %q row, want none: the step is retired", retiredMainBranchStepName)
	}
	if got := familyOf(retiredMainBranchStepName); got != familyOther {
		t.Errorf("familyOf(%q) = %q, want %q", retiredMainBranchStepName, got, familyOther)
	}
	if got := aboutOf(retiredMainBranchStepName); got != "" {
		t.Errorf("aboutOf(%q) = %q, want no sentence", retiredMainBranchStepName, got)
	}
}

// TestListLeavesOutTheRetiredRebuildHM: the retired rebuild_hm patrol makes no
// row, and it has neither a family nor a hover sentence.
func TestListLeavesOutTheRetiredRebuildHM(t *testing.T) {
	t.Parallel()
	rows, err := List(t.TempDir(), Options{}, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if _, ok := findJob(rows, retiredRebuildHMStepName); ok {
		t.Errorf("the list has a %q row, want none: the step is retired", retiredRebuildHMStepName)
	}
	if got := familyOf(retiredRebuildHMStepName); got != familyOther {
		t.Errorf("familyOf(%q) = %q, want %q", retiredRebuildHMStepName, got, familyOther)
	}
	if got := aboutOf(retiredRebuildHMStepName); got != "" {
		t.Errorf("aboutOf(%q) = %q, want no sentence", retiredRebuildHMStepName, got)
	}
}

// TestListLeavesOutTheRetiredRebuildOM: the retired rebuild_om patrol makes no
// row, and it has neither a family nor a hover sentence.
func TestListLeavesOutTheRetiredRebuildOM(t *testing.T) {
	t.Parallel()
	rows, err := List(t.TempDir(), Options{}, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if _, ok := findJob(rows, retiredRebuildOMStepName); ok {
		t.Errorf("the list has a %q row, want none: the step is retired", retiredRebuildOMStepName)
	}
	if got := familyOf(retiredRebuildOMStepName); got != familyOther {
		t.Errorf("familyOf(%q) = %q, want %q", retiredRebuildOMStepName, got, familyOther)
	}
	if got := aboutOf(retiredRebuildOMStepName); got != "" {
		t.Errorf("aboutOf(%q) = %q, want no sentence", retiredRebuildOMStepName, got)
	}
}

// TestListLeavesOutTheRetiredRefinery is bead gt-vaj9q8: the retired refinery
// makes no row though the schema keeps it, and every other step has its row.
func TestListLeavesOutTheRetiredRefinery(t *testing.T) {
	t.Parallel()
	rows, err := List(t.TempDir(), Options{}, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if _, ok := findJob(rows, retiredStepName); ok {
		t.Errorf("the list has a %q row, want none: the step is retired", retiredStepName)
	}
	unlistedSteps := []string{retiredStepName, retiredMainBranchStepName, retiredRebuildHMStepName, retiredRebuildOMStepName, "town_state_backup"}
	unlisted, live := 0, 0
	for _, s := range config.DaemonSteps() {
		if slices.Contains(unlistedSteps, s.Name) {
			unlisted++
			if _, ok := findJob(rows, s.Name); ok {
				t.Errorf("the list has a %q row, want none: the step makes no row", s.Name)
			}
			continue
		}
		live++
		if _, ok := findJob(rows, s.Name); !ok {
			t.Errorf("no %q row: every step that still runs keeps its row", s.Name)
		}
	}
	if unlisted != len(unlistedSteps) || live == 0 {
		t.Fatalf("config.DaemonSteps names %d unlisted and %d live steps, want every unlisted step among the steps", unlisted, live)
	}
}

// TestJobsListLeavesOutBackupRows: the nightly Dolt backup has no row of its own,
// and the periodic town_state_backup patrol makes none either, since the nightly
// town-state backup is the duty:town_state row.
func TestJobsListLeavesOutBackupRows(t *testing.T) {
	t.Parallel()
	rows, err := List(t.TempDir(), Options{}, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, name := range []string{"dolt_backup", "town_state_backup"} {
		if _, ok := findJob(rows, name); ok {
			t.Errorf("the list has a %q row, want none", name)
		}
	}
}

func TestJobsCadenceFromSectionOverFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// The daemon section of settings/config.json is the host the daemon reads,
	// so its 2h interval wins over the leftover mayor/daemon.json's 1h.
	writeMayorDaemon(t, root, `{"job":{"interval":"1h"}}`)
	writeFile(t, filepath.Join(root, "settings", "config.json"),
		`{"daemon":{"type":"daemon-patrol-config","version":1,"patrols":{"job":{"interval":"2h"}}}}`)
	writeLastRun(t, root, map[string]time.Time{"job": testNow.Add(-90 * time.Minute)})

	jobs, err := list(root, Options{}, []config.DaemonStep{{Name: "job", Kind: config.DaemonStepPatrol}}, testNow)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if jobs[0].Cadence != 2*time.Hour {
		t.Errorf("Cadence = %v, want 2h from the section", jobs[0].Cadence)
	}
	if want := `settings/config.json (section "daemon")`; jobs[0].Source != want {
		t.Errorf("Source = %q, want %q", jobs[0].Source, want)
	}
	if jobs[0].State != StateOK {
		t.Errorf("State = %q, want ok under the 2h cadence", jobs[0].State)
	}
}

func TestJobsCadenceDailyWord(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		lastRun *time.Time
		want    State
	}{
		{name: "no last run is never_run", want: StateNeverRun},
		{name: "last run 2h ago is ok", lastRun: ptrTime(testNow.Add(-2 * time.Hour)), want: StateOK},
		// A day's grace is a quarter of it, 6h, so the bound is 30h; the
		// overdue row sits a minute past it.
		{name: "last run past the day and its grace is overdue", lastRun: ptrTime(testNow.Add(-(30*time.Hour + time.Minute))), want: StateOverdue},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeMayorDaemon(t, root, `{"disk_maintenance":{"interval":"daily","enabled":true}}`)
			if c.lastRun != nil {
				writeLastRun(t, root, map[string]time.Time{diskMaintenanceName: *c.lastRun})
			}
			step := []config.DaemonStep{{Name: diskMaintenanceName, Kind: config.DaemonStepPatrol}}
			job := jobsRow(t, root, Options{}, step, diskMaintenanceName)
			if job.Cadence != 24*time.Hour {
				t.Errorf("Cadence = %v, want 24h for the daily word", job.Cadence)
			}
			if job.State != c.want {
				t.Errorf("State = %q, want %q", job.State, c.want)
			}
		})
	}
}

func TestJobsUnreadablePatrolConfigIsError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
	}{
		{name: "corrupt JSON", body: `{"patrols":`},
		{name: "patrols is not an object", body: `{"patrols":"1h"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "mayor", "daemon.json"), c.body)

			if _, err := List(root, Options{}, testNow); err == nil {
				t.Fatal("List returned no error for an unreadable patrol config")
			}
		})
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

// findJob returns the row named name.
func findJob(jobs []Job, name string) (Job, bool) {
	for _, j := range jobs {
		if j.Name == name {
			return j, true
		}
	}
	return Job{}, false
}

// appendLedgerRuns writes runs to the town's run ledger in the order given.
func appendLedgerRuns(t *testing.T, root string, runs ...jobledger.Run) {
	t.Helper()
	ledger, err := jobledger.NewLedger(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if err := ledger.Append(r); err != nil {
			t.Fatal(err)
		}
	}
}

// TestJobsLedgerSource is bead gt-pqgbd7: a job named in the run ledger takes
// its newest run's outcome, stats and time, the run's own next-due time (in
// place of the cadence's) and its newest five runs, and the array carries them.
func TestJobsLedgerSource(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeMayorDaemon(t, root, `{"job":{"interval":"1h"}}`)

	// Five older runs, then the newest. The newest is due five minutes ago,
	// while the cadence alone would put it due in 1h05m: only the run's own
	// next-due time makes the row overdue.
	older := make([]jobledger.Run, 0, 5)
	for i := range 5 {
		started := testNow.Add(-6*time.Hour + time.Duration(i)*30*time.Minute)
		older = append(older, jobledger.Run{
			Job:       "job",
			StartedAt: started,
			EndedAt:   started.Add(time.Minute),
			Outcome:   "ok",
			Stats:     map[string]int64{"bytes_freed": int64(i)},
		})
	}
	due := testNow.Add(-5 * time.Minute)
	newest := jobledger.Run{
		Job:       "job",
		StartedAt: testNow.Add(-11 * time.Minute),
		EndedAt:   testNow.Add(-10 * time.Minute),
		Outcome:   "failed",
		Stats:     map[string]int64{"bytes_freed": 4242, "trimmed_files": 7},
		NextDue:   &due,
	}
	appendLedgerRuns(t, root, append(older, newest)...)

	jobs, err := list(root, Options{}, []config.DaemonStep{{Name: "job", Kind: config.DaemonStepPatrol}}, testNow)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	row := jobs[0]

	if row.LastRun == nil || !row.LastRun.Equal(newest.EndedAt) {
		t.Errorf("LastRun = %v, want the newest run's end %v", row.LastRun, newest.EndedAt)
	}
	if row.Outcome != OutcomeFailed {
		t.Errorf("Outcome = %q, want failed from the newest run", row.Outcome)
	}
	if got := row.Stats["bytes_freed"]; got != 4242 {
		t.Errorf("Stats[bytes_freed] = %d, want 4242", got)
	}
	if got := row.Stats["trimmed_files"]; got != 7 {
		t.Errorf("Stats[trimmed_files] = %d, want 7", got)
	}
	if row.Due == nil || !row.Due.Equal(due) {
		t.Errorf("Due = %v, want the run's next due %v", row.Due, due)
	}
	if row.State != StateOverdue {
		t.Errorf("State = %q, want overdue by the run's own due time", row.State)
	}
	if len(row.Runs) != ledgerRunCap {
		t.Fatalf("got %d runs, want the newest %d", len(row.Runs), ledgerRunCap)
	}
	if got := row.Runs[0].Stats["bytes_freed"]; got != 1 {
		t.Errorf("Runs[0].bytes_freed = %d, want 1: the oldest of the newest five", got)
	}
	if got := row.Runs[len(row.Runs)-1]; got.Outcome != "failed" || got.Stats["bytes_freed"] != 4242 {
		t.Errorf("newest carried run = %+v, want the failed 4242 run last", got)
	}

	// The array gt jobs --json prints carries the same five runs and the due
	// time under the keys the dashboard reads.
	data, err := json.Marshal(jobs)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var report []struct {
		Name    string           `json:"name"`
		State   string           `json:"state"`
		Outcome string           `json:"outcome"`
		LastRun *time.Time       `json:"last_run"`
		Due     *time.Time       `json:"due"`
		Stats   map[string]int64 `json:"stats"`
		Runs    []jobledger.Run  `json:"runs"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(report) != len(jobs) {
		t.Fatalf("JSON holds %d rows, want %d", len(report), len(jobs))
	}
	got := report[0]
	if got.Name != "job" || got.State != "overdue" || got.Outcome != "failed" {
		t.Errorf("JSON row = %+v, want job/overdue/failed", got)
	}
	if len(got.Runs) != ledgerRunCap {
		t.Errorf("JSON runs = %d, want %d", len(got.Runs), ledgerRunCap)
	}
	if got.Due == nil || !got.Due.Equal(due) {
		t.Errorf("JSON due = %v, want %v", got.Due, due)
	}
}

// TestJobsLedgerSourceUnreadable is bead gt-pqgbd7: a ledger that exists but
// cannot be read gives the job State unknown, never ok.
func TestJobsLedgerSourceUnreadable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeMayorDaemon(t, root, `{"job":{"interval":"1h"}}`)
	// A directory where the live ledger file belongs: the ledger is there, but
	// every read of it fails.
	if err := os.MkdirAll(filepath.Join(root, ".runtime", "jobs", "runs.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}

	jobs, err := list(root, Options{}, []config.DaemonStep{{Name: "job", Kind: config.DaemonStepPatrol}}, testNow)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if jobs[0].State != StateUnknown {
		t.Errorf("State = %q, want unknown for an unreadable ledger", jobs[0].State)
	}
}

// TestJobsLedgerSourceKeepsUnknown is bead gt-pqgbd7 rework: a run that records
// its own next-due time does not judge a row its own reader could not read. The
// Dolt gc's state file does not parse, so the row is unknown; the ledger's clean
// run with a future due time must leave it unknown and failed.
func TestJobsLedgerSourceKeepsUnknown(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "daemon", "maintenance_state.json"), `{"last_gc":`)
	due := testNow.Add(time.Hour)
	appendLedgerRuns(t, root, jobledger.Run{
		Job:       doltGCName,
		StartedAt: testNow.Add(-2 * time.Minute),
		EndedAt:   testNow.Add(-time.Minute),
		Outcome:   "ok",
		NextDue:   &due,
	})

	jobs, err := List(root, Options{}, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	row, ok := findJob(jobs, doltGCName)
	if !ok {
		t.Fatalf("no %q row in %d rows", doltGCName, len(jobs))
	}
	if row.State != StateUnknown {
		t.Errorf("State = %q, want unknown: the state file does not parse, so a clean run cannot judge the row", row.State)
	}
	if row.Outcome != OutcomeFailed {
		t.Errorf("Outcome = %q, want failed: the clean run does not repair the unreadable state file", row.Outcome)
	}
	if row.Due == nil || !row.Due.Equal(due) {
		t.Errorf("Due = %v, want the run's recorded due time %v: a fact even though the row stays unknown", row.Due, due)
	}
	if len(row.Runs) != 1 {
		t.Errorf("got %d runs, want the run the ledger holds", len(row.Runs))
	}
}

// TestJobsLedgerSourceKeepsFailedOutcome is bead gt-pqgbd7 rework: a node whose
// probe failed keeps its failed outcome, its figures and its own state when the
// ledger holds a clean run under the row's name.
func TestJobsLedgerSourceKeepsFailedOutcome(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	readAt := testNow.Add(-5 * time.Minute)
	writeNodeDiskRecord(t, root, `{"nodes":{"colima-gt-control":`+
		`{"used_percent":91,"read_at":"`+readAt.Format(time.RFC3339)+`","error":"df: no such file or directory"}}}`)
	name := "node_disk:colima-gt-control"
	appendLedgerRuns(t, root, jobledger.Run{
		Job:       name,
		StartedAt: testNow.Add(-2 * time.Minute),
		EndedAt:   testNow.Add(-time.Minute),
		Outcome:   "ok",
	})

	jobs, err := List(root, Options{}, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	rows := nodeDiskRowsNamed(jobs, name)
	if len(rows) != 1 {
		t.Fatalf("got %d rows named %q, want one: %+v", len(rows), name, jobs)
	}
	row := rows[0]
	if row.Outcome != OutcomeFailed {
		t.Errorf("Outcome = %q, want failed: the row's own reader reported the failed probe", row.Outcome)
	}
	if got := row.Stats["used_percent"]; got != 91 {
		t.Errorf("Stats[used_percent] = %d, want the reader's 91 kept beside the run's figures", got)
	}
	if row.State != StateOK {
		t.Errorf("State = %q, want ok: the reading is fresh, so the row's own state stands", row.State)
	}
}

// TestJobsLedgerSourceMergesStats is bead gt-pqgbd7 rework: a run's stats join
// the row's, so a figure only the reader recorded survives and a key both record
// takes the run's value.
func TestJobsLedgerSourceMergesStats(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	readAt := testNow.Add(-5 * time.Minute)
	writeNodeDiskRecord(t, root, `{"nodes":{"colima-gt-control":`+
		`{"used_percent":91,"used_bytes":1000,"read_at":"`+readAt.Format(time.RFC3339)+`"}}}`)
	name := "node_disk:colima-gt-control"
	appendLedgerRuns(t, root, jobledger.Run{
		Job:       name,
		StartedAt: testNow.Add(-2 * time.Minute),
		EndedAt:   testNow.Add(-time.Minute),
		Outcome:   "ok",
		Stats:     map[string]int64{"used_percent": 80, "databases": 3},
	})

	jobs, err := List(root, Options{}, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	rows := nodeDiskRowsNamed(jobs, name)
	if len(rows) != 1 {
		t.Fatalf("got %d rows named %q, want one: %+v", len(rows), name, jobs)
	}
	row := rows[0]
	if got := row.Stats["used_percent"]; got != 80 {
		t.Errorf("Stats[used_percent] = %d, want the run's 80 on the shared key", got)
	}
	if got := row.Stats["used_bytes"]; got != 1000 {
		t.Errorf("Stats[used_bytes] = %d, want the reader's 1000, which the run does not carry", got)
	}
	if got := row.Stats["databases"]; got != 3 {
		t.Errorf("Stats[databases] = %d, want the run's 3", got)
	}
}

// TestJobsEmptyTownRoot is bead gt-pqgbd7 rework: the one town root the ledger
// refuses is the empty one, which no row can be read from, so the list is an
// error rather than rows no reader can vouch for.
func TestJobsEmptyTownRoot(t *testing.T) {
	t.Parallel()
	if _, err := List("", Options{}, testNow); err == nil {
		t.Fatal("List returned no error for an empty town root")
	}
}

// builtInCadenceSteps are the steps whose built-in cadence the loop leaves
// alone: update carries one today and a later bead adds cluster_drift's.
var builtInCadenceSteps = map[string]bool{updateJobName: true, "cluster_drift": true}

// defaultCadenceSteps are the self-timed patrols whose code default is their
// cadence when the config names no interval, with the default and
// the state a town with no config reads. The opt-in patrols are off; events_prune
// and git_hygiene default on, so with no run recorded they read never_run.
var defaultCadenceSteps = map[string]struct {
	cadence time.Duration
	state   State
}{
	"reconciler":   {5 * time.Minute, StateOff},
	"image_pins":   {30 * time.Minute, StateOff},
	"om_lessons":   {168 * time.Hour, StateOff},
	"events_prune": {time.Hour, StateNeverRun},
	"git_hygiene":  {12 * time.Hour, StateNeverRun},
	"outbox_poll":  {10 * time.Minute, StateOff},
}

// TestJobsNoPatrolConfig is a town with neither mayor/daemon.json nor
// settings/config.json: no step reads a cadence from a file, so each step row
// has an empty Source and reads no_cadence. The update patrol is one
// exception: its nightly cadence is built in, so with no run recorded it reads
// never_run. The six defaultCadenceSteps read their code default as cadence
// and read off or never_run, as their enabled default says. cluster_drift gets
// a last-run record and a built-in cadence from a later bead, which asserts
// that row itself, so the loop leaves it alone here.
func TestJobsNoPatrolConfig(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	jobs, err := List(root, Options{}, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	unlisted := []string{retiredStepName, retiredMainBranchStepName, retiredRebuildHMStepName, retiredRebuildOMStepName, "town_state_backup"}
	for _, s := range config.DaemonSteps() {
		if slices.Contains(unlisted, s.Name) {
			if _, ok := findJob(jobs, s.Name); ok {
				t.Errorf("the list has a %q row, want none: the step makes no row", s.Name)
			}
			continue
		}
		j, ok := findJob(jobs, s.Name)
		if !ok {
			t.Errorf("no %q row", s.Name)
			continue
		}
		if j.Source != "" {
			t.Errorf("%s: Source = %q, want empty", s.Name, j.Source)
		}
		if s.Name == updateJobName {
			if j.Cadence != nightlyCadence {
				t.Errorf("%s: Cadence = %v, want built-in %v", s.Name, j.Cadence, nightlyCadence)
			}
			if j.State != StateNeverRun {
				t.Errorf("%s: State = %q, want never_run", s.Name, j.State)
			}
		}
		if d, ok := defaultCadenceSteps[s.Name]; ok {
			if j.Cadence != d.cadence {
				t.Errorf("%s: Cadence = %v, want default %v", s.Name, j.Cadence, d.cadence)
			}
			if j.State != d.state {
				t.Errorf("%s: State = %q, want %q", s.Name, j.State, d.state)
			}
			continue
		}
		if builtInCadenceSteps[s.Name] {
			// cluster_drift reads no_cadence today; a later bead gives it a
			// last-run record and a built-in cadence and asserts its own row.
			continue
		}
		want := StateNoCadence
		if s.Kind == config.DaemonStepPatrol && !daemon.IsPatrolEnabled(nil, s.Name) {
			want = StateOff // an opt-in patrol with no block
		}
		if j.State != want {
			t.Errorf("%s: State = %q, want %q", s.Name, j.State, want)
		}
	}
}

func TestJobsDoltGC(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		state         string // maintenance_state.json body; empty means no file
		wantRow       bool
		wantLastRun   *time.Time
		wantReclaimed int64
		wantOutcome   Outcome
		wantState     State
	}{
		{
			name: "newest gc is the last run and the reclaimed bytes are the sum",
			state: `{"last_gc":{"hq":"2026-11-19T10:00:00Z","gt":"2026-11-19T11:00:00Z"},` +
				`"reclaimed_bytes":{"hq":1024,"gt":2048}}`,
			wantRow:       true,
			wantLastRun:   ptrTime(time.Date(2026, 11, 19, 11, 0, 0, 0, time.UTC)),
			wantReclaimed: 3072,
			wantOutcome:   OutcomeOK,
			wantState:     StateOK,
		},
		{
			name:        "state file that does not parse is failed and unknown",
			state:       `{"last_gc":`,
			wantRow:     true,
			wantOutcome: OutcomeFailed,
			wantState:   StateUnknown,
		},
		{
			name: "no state file is no row",
		},
		{
			name:        "a state file the daemon never writes (no last_gc) is failed and unknown, not never-run",
			state:       `{"consecutive_deferred_windows":0}`,
			wantRow:     true,
			wantOutcome: OutcomeFailed,
			wantState:   StateUnknown,
		},
		{
			name:        "state file with no gc recorded has no last run",
			state:       `{"consecutive_deferred_windows":0,"last_gc":{}}`,
			wantRow:     true,
			wantOutcome: "",
			wantState:   StateNeverRun,
		},
		{
			name: "a gc that measured no figure has its last run and no reclaimed stat",
			state: `{"last_gc":{"hq":"2026-11-19T10:00:00Z"},` +
				`"reclaimed_bytes":{}}`,
			wantRow:     true,
			wantLastRun: ptrTime(time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)),
			wantOutcome: OutcomeOK,
			wantState:   StateOK,
		},
		{
			name: "figures that sum to zero have no reclaimed stat",
			state: `{"last_gc":{"hq":"2026-11-19T10:00:00Z","gt":"2026-11-19T11:00:00Z"},` +
				`"reclaimed_bytes":{"hq":1024,"gt":-1024}}`,
			wantRow:     true,
			wantLastRun: ptrTime(time.Date(2026, 11, 19, 11, 0, 0, 0, time.UTC)),
			wantOutcome: OutcomeOK,
			wantState:   StateOK,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			if c.state != "" {
				writeFile(t, filepath.Join(root, "daemon", "maintenance_state.json"), c.state)
			}

			jobs, err := List(root, Options{}, testNow)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			row, ok := findJob(jobs, doltGCName)
			if ok != c.wantRow {
				t.Fatalf("dolt_gc row present = %v, want %v", ok, c.wantRow)
			}
			if !c.wantRow {
				return
			}
			switch {
			case c.wantLastRun == nil && row.LastRun != nil:
				t.Errorf("LastRun = %v, want none", *row.LastRun)
			case c.wantLastRun != nil && (row.LastRun == nil || !row.LastRun.Equal(*c.wantLastRun)):
				t.Errorf("LastRun = %v, want %v", row.LastRun, *c.wantLastRun)
			}
			if got := row.Stats["reclaimed_bytes"]; got != c.wantReclaimed {
				t.Errorf("Stats[reclaimed_bytes] = %d, want %d", got, c.wantReclaimed)
			}
			if _, has := row.Stats["reclaimed_bytes"]; has != (c.wantReclaimed != 0) {
				t.Errorf("Stats[reclaimed_bytes] present = %v, want %v: a zero total has no stat", has, c.wantReclaimed != 0)
			}
			if row.Outcome != c.wantOutcome {
				t.Errorf("Outcome = %q, want %q", row.Outcome, c.wantOutcome)
			}
			if row.State != c.wantState {
				t.Errorf("State = %q, want %q", row.State, c.wantState)
			}
			if row.Cadence != daemon.MaintenanceGCCadence {
				t.Errorf("Cadence = %v, want the gc's weekly cadence %v", row.Cadence, daemon.MaintenanceGCCadence)
			}
		})
	}
}

func TestJobsDoltGCOverdue(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// The newest gc finished a minute past the gc cadence and its grace, so the
	// row is overdue.
	lastGC := testNow.Add(-(daemon.MaintenanceGCCadence + graceOf(daemon.MaintenanceGCCadence) + time.Minute))
	writeFile(t, filepath.Join(root, "daemon", "maintenance_state.json"),
		`{"last_gc":{"hq":"`+lastGC.Format(time.RFC3339)+`"}}`)

	jobs, err := List(root, Options{}, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	row, ok := findJob(jobs, doltGCName)
	if !ok {
		t.Fatalf("no %q row in %d rows", doltGCName, len(jobs))
	}
	if row.LastRun == nil || !row.LastRun.Equal(lastGC) {
		t.Errorf("LastRun = %v, want the newest gc %v", row.LastRun, lastGC)
	}
	if row.State != StateOverdue {
		t.Errorf("State = %q, want overdue for a gc past the cadence %v plus grace %v",
			row.State, daemon.MaintenanceGCCadence, graceOf(daemon.MaintenanceGCCadence))
	}
}

// TestJobDueAllowsTheRunDuration is bead gt-sn4eru: a job is due only after its
// cadence, its newest run's own duration and the grace, so a 30-minute job
// whose run takes 19 minutes is not overdue while that run's next cycle is
// still running. A row that records no duration keeps the cadence-plus-grace
// allowance it had before.
func TestJobDueAllowsTheRunDuration(t *testing.T) {
	t.Parallel()
	const (
		cadence = 30 * time.Minute
		run     = 19 * time.Minute
		grace   = 10 * time.Minute // max(cadence/4, 10m)
	)
	end := testNow.Add(-time.Hour)
	cases := []struct {
		name    string
		stats   map[string]int64 // the newest run's stats
		after   time.Duration    // how long after the run's end the row is judged
		wantDue time.Duration    // allowance past the run's end
		want    State
	}{
		{
			name:    "a 19-minute run is ok at the cadence plus the run duration",
			stats:   map[string]int64{"duration_ms": run.Milliseconds()},
			after:   cadence + run,
			wantDue: cadence + run + grace,
			want:    StateOK,
		},
		{
			name:    "a 19-minute run is ok just before the allowance ends",
			stats:   map[string]int64{"duration_ms": run.Milliseconds()},
			after:   cadence + run + grace - time.Minute,
			wantDue: cadence + run + grace,
			want:    StateOK,
		},
		{
			name:    "a 19-minute run is overdue past the allowance",
			stats:   map[string]int64{"duration_ms": run.Milliseconds()},
			after:   cadence + run + grace + time.Minute,
			wantDue: cadence + run + grace,
			want:    StateOverdue,
		},
		{
			name:    "no duration stat is ok within the cadence plus grace",
			after:   cadence + grace,
			wantDue: cadence + grace,
			want:    StateOK,
		},
		{
			name:    "no duration stat is overdue past the cadence plus grace",
			after:   cadence + grace + time.Minute,
			wantDue: cadence + grace,
			want:    StateOverdue,
		},
		{
			name:    "a negative duration stat is no allowance, never a shorter one",
			stats:   map[string]int64{"duration_ms": -run.Milliseconds()},
			after:   cadence + grace + time.Minute,
			wantDue: cadence + grace,
			want:    StateOverdue,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeMayorDaemon(t, root, `{"job":{"interval":"30m"}}`)
			appendLedgerRuns(t, root, jobledger.Run{
				Job:       "job",
				StartedAt: end.Add(-run),
				EndedAt:   end,
				Outcome:   "ok",
				Stats:     c.stats,
			})

			jobs, err := list(root, Options{}, []config.DaemonStep{
				{Name: "job", Kind: config.DaemonStepPatrol},
			}, end.Add(c.after))
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			row := jobs[0]
			if want := end.Add(c.wantDue); row.Due == nil || !row.Due.Equal(want) {
				t.Errorf("Due = %v, want %v", row.Due, want)
			}
			if row.State != c.want {
				t.Errorf("State = %q, want %q", row.State, c.want)
			}
		})
	}
}

// TestJobDueCapsTheRunDurationAtTheCadence is bead gt-utcevt: the extra time a
// row earns for its newest run is that run's duration, capped at one cadence.
// A run reporting ten cadences earns one cadence, so an absurd duration cannot
// hold the job out of overdue for ever; a run shorter than the cadence still
// earns exactly its duration.
func TestJobDueCapsTheRunDurationAtTheCadence(t *testing.T) {
	t.Parallel()
	const (
		cadence = 30 * time.Minute
		grace   = 10 * time.Minute // max(cadence/4, 10m)
	)
	end := testNow.Add(-time.Hour)
	cases := []struct {
		name    string
		run     time.Duration // the newest run's reported duration
		after   time.Duration // how long after the run's end the row is judged
		wantDue time.Duration // allowance past the run's end
		want    State
	}{
		{
			name:    "a run of ten cadences earns one cadence",
			run:     10 * cadence,
			after:   cadence + cadence + grace,
			wantDue: cadence + cadence + grace,
			want:    StateOK,
		},
		{
			name:    "a run of ten cadences is overdue one cadence past the cap",
			run:     10 * cadence,
			after:   cadence + cadence + grace + time.Minute,
			wantDue: cadence + cadence + grace,
			want:    StateOverdue,
		},
		{
			name:    "a run just over the cadence earns one cadence",
			run:     cadence + time.Minute,
			after:   cadence + cadence + grace,
			wantDue: cadence + cadence + grace,
			want:    StateOK,
		},
		{
			name:    "a run shorter than the cadence earns exactly its duration",
			run:     19 * time.Minute,
			after:   cadence + 19*time.Minute + grace,
			wantDue: cadence + 19*time.Minute + grace,
			want:    StateOK,
		},
		{
			name:    "a run shorter than the cadence is overdue past its duration",
			run:     19 * time.Minute,
			after:   cadence + 19*time.Minute + grace + time.Minute,
			wantDue: cadence + 19*time.Minute + grace,
			want:    StateOverdue,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeMayorDaemon(t, root, `{"job":{"interval":"30m"}}`)
			appendLedgerRuns(t, root, jobledger.Run{
				Job:       "job",
				StartedAt: end.Add(-c.run),
				EndedAt:   end,
				Outcome:   "ok",
				Stats:     map[string]int64{"duration_ms": c.run.Milliseconds()},
			})

			jobs, err := list(root, Options{}, []config.DaemonStep{
				{Name: "job", Kind: config.DaemonStepPatrol},
			}, end.Add(c.after))
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			row := jobs[0]
			if want := end.Add(c.wantDue); row.Due == nil || !row.Due.Equal(want) {
				t.Errorf("Due = %v, want %v", row.Due, want)
			}
			if row.State != c.want {
				t.Errorf("State = %q, want %q", row.State, c.want)
			}
		})
	}
}

// TestJobDueKeepsALedgerNextDue is bead gt-4i2sdl: a run that records its own
// next-due time is judged on that time, exactly, so the run-duration allowance
// never moves it. The run below takes 19 minutes and states next due five
// minutes after it ends, while its 30-minute cadence would put the row due 54
// minutes later and the allowance on top of the recorded time 19 minutes later.
// The row is due at the recorded time and nowhere else.
func TestJobDueKeepsALedgerNextDue(t *testing.T) {
	t.Parallel()
	const run = 19 * time.Minute
	end := testNow.Add(-time.Hour)
	nextDue := end.Add(5 * time.Minute)
	cases := []struct {
		name string
		// after is how long past the recorded next-due time the row is judged:
		// negative before it, zero at it, positive after it.
		after time.Duration
		want  State
	}{
		{name: "ok before the run's own next due time", after: -time.Minute, want: StateOK},
		{name: "ok at the run's own next due time", after: 0, want: StateOK},
		{name: "overdue a minute after the run's own next due time", after: time.Minute, want: StateOverdue},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeMayorDaemon(t, root, `{"job":{"interval":"30m"}}`)
			due := nextDue
			appendLedgerRuns(t, root, jobledger.Run{
				Job:       "job",
				StartedAt: end.Add(-run),
				EndedAt:   end,
				Outcome:   "ok",
				Stats:     map[string]int64{"duration_ms": run.Milliseconds()},
				NextDue:   &due,
			})

			jobs, err := list(root, Options{}, []config.DaemonStep{
				{Name: "job", Kind: config.DaemonStepPatrol},
			}, nextDue.Add(c.after))
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			row := jobs[0]
			if row.Due == nil || !row.Due.Equal(nextDue) {
				t.Errorf("Due = %v, want the run's recorded next due %v: the allowance does not move a recorded time", row.Due, nextDue)
			}
			if row.State != c.want {
				t.Errorf("State = %q, want %q", row.State, c.want)
			}
		})
	}
}

// TestJobsTierSweepAllowance is bead gt-aylg3l: the tier_sweep row has the
// same run-duration allowance every other ledger row has. The sweep's cycles
// start 31 to 35 minutes after the last completion and take 12 to 28 minutes,
// so a cycle is still running when cadence plus grace runs out and the alert
// flaps. A run that recorded a 20-minute duration is not overdue until 30 + 20
// + 10 = 60 minutes after it ended, while a row whose run recorded no duration
// keeps the 30 + 10 = 40 minute limit.
func TestJobsTierSweepAllowance(t *testing.T) {
	t.Parallel()
	const (
		cadence = 30 * time.Minute
		run     = 20 * time.Minute
		grace   = 10 * time.Minute // max(cadence/4, 10m)
	)
	end := testNow.Add(-time.Hour)
	cases := []struct {
		name    string
		stats   map[string]int64 // the run's stats
		after   time.Duration    // how long after the run's end the row is judged
		wantDue time.Duration    // allowance past the run's end
		want    State
	}{
		{
			name:    "a 20-minute run is not overdue 55 minutes after it ends",
			stats:   map[string]int64{"duration_ms": run.Milliseconds()},
			after:   55 * time.Minute,
			wantDue: cadence + run + grace,
			want:    StateOK,
		},
		{
			name:    "a 20-minute run is overdue 65 minutes after it ends",
			stats:   map[string]int64{"duration_ms": run.Milliseconds()},
			after:   65 * time.Minute,
			wantDue: cadence + run + grace,
			want:    StateOverdue,
		},
		{
			name:    "a run with no duration is overdue 45 minutes after it ends",
			after:   45 * time.Minute,
			wantDue: cadence + grace,
			want:    StateOverdue,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeMayorDaemon(t, root, `{"tier_sweep":{"interval":"30m","enabled":true}}`)
			appendLedgerRuns(t, root, jobledger.Run{
				Job:       "tier_sweep",
				StartedAt: end.Add(-run),
				EndedAt:   end,
				Outcome:   "ok",
				Stats:     c.stats,
			})

			jobs, err := List(root, Options{}, end.Add(c.after))
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			row, ok := findJob(jobs, "tier_sweep")
			if !ok {
				t.Fatalf("no tier_sweep row in %d rows", len(jobs))
			}
			if want := end.Add(c.wantDue); row.Due == nil || !row.Due.Equal(want) {
				t.Errorf("Due = %v, want %v", row.Due, want)
			}
			if row.State != c.want {
				t.Errorf("State = %q, want %q", row.State, c.want)
			}
		})
	}
}

// TestJobDueAllowsTheLongestRecentRun is bead gt-monfpo: a row earns its
// longest recent run as allowance, not only its newest, so a job is not overdue
// while a long run's next cycle may still be going. The longest is capped at
// one cadence; a missing or non-positive duration adds nothing.
func TestJobDueAllowsTheLongestRecentRun(t *testing.T) {
	t.Parallel()
	const (
		cadence = 30 * time.Minute
		grace   = 10 * time.Minute // max(cadence/4, 10m)
	)
	end := testNow.Add(-time.Hour)
	cases := []struct {
		name    string
		runs    []time.Duration // each run's duration, oldest first; zero records none
		after   time.Duration   // how long after the newest run's end the row is judged
		wantDue time.Duration   // allowance past the newest run's end
		want    State
	}{
		{
			name:    "a 17-minute run then a 4-minute run is ok 50 minutes after the newest",
			runs:    []time.Duration{17 * time.Minute, 4 * time.Minute},
			after:   50 * time.Minute,
			wantDue: cadence + 17*time.Minute + grace,
			want:    StateOK,
		},
		{
			name:    "that row is overdue past its longest allowance",
			runs:    []time.Duration{17 * time.Minute, 4 * time.Minute},
			after:   cadence + 17*time.Minute + grace + time.Minute,
			wantDue: cadence + 17*time.Minute + grace,
			want:    StateOverdue,
		},
		{
			name:    "a 45-minute run is capped at one cadence",
			runs:    []time.Duration{45 * time.Minute, 4 * time.Minute},
			after:   cadence + cadence + grace + time.Minute,
			wantDue: cadence + cadence + grace,
			want:    StateOverdue,
		},
		{
			name:    "a missing and a negative duration earn no allowance",
			runs:    []time.Duration{-19 * time.Minute, 0},
			after:   cadence + grace + time.Minute,
			wantDue: cadence + grace,
			want:    StateOverdue,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeMayorDaemon(t, root, `{"job":{"interval":"30m"}}`)
			runs := make([]jobledger.Run, len(c.runs))
			for i, d := range c.runs {
				at := end.Add(time.Duration(i-len(c.runs)+1) * time.Hour)
				runs[i] = jobledger.Run{Job: "job", StartedAt: at.Add(-time.Minute), EndedAt: at, Outcome: "ok"}
				if d != 0 {
					runs[i].Stats = map[string]int64{"duration_ms": d.Milliseconds()}
				}
			}
			appendLedgerRuns(t, root, runs...)
			jobs, err := list(root, Options{}, []config.DaemonStep{{Name: "job", Kind: config.DaemonStepPatrol}}, end.Add(c.after))
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			if want := end.Add(c.wantDue); jobs[0].Due == nil || !jobs[0].Due.Equal(want) {
				t.Errorf("Due = %v, want %v", jobs[0].Due, want)
			}
			if jobs[0].State != c.want {
				t.Errorf("State = %q, want %q", jobs[0].State, c.want)
			}
		})
	}
}

// TestJobsTickerQuietAfterStart: a ticker job reads ok in the post-restart window.
func TestJobsTickerQuietAfterStart(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, job, outcome  string
		lastRun, start, now time.Time // a zero start: no daemon start
		want                State
	}{
		{name: "inside the window reads ok", job: "image_pins", lastRun: testNow.Add(-40 * time.Minute), start: testNow.Add(-17 * time.Minute), now: testNow, want: StateOK},
		{name: "inside the window, past the cadence, reads ok", job: "image_pins", lastRun: testNow.Add(-45 * time.Minute), start: testNow.Add(-17 * time.Minute), now: testNow, want: StateOK},
		{name: "just past start plus cadence plus grace reads overdue", job: "image_pins", lastRun: testNow.Add(-45 * time.Minute), start: testNow.Add(-17 * time.Minute), now: testNow.Add(23*time.Minute + time.Second), want: StateOverdue},
		{name: "a failed run reads overdue", job: "image_pins", outcome: "failed", lastRun: testNow.Add(-45 * time.Minute), start: testNow.Add(-17 * time.Minute), now: testNow, want: StateOverdue},
		{name: "a zero start reads overdue", job: "image_pins", lastRun: testNow.Add(-45 * time.Minute), now: testNow, want: StateOverdue},
		{name: "a restart loop reads overdue", job: "image_pins", lastRun: testNow.Add(-71 * time.Minute), start: testNow.Add(-5 * time.Minute), now: testNow, want: StateOverdue},
		{name: "a job outside the table reads overdue", job: "unlisted_patrol", lastRun: testNow.Add(-45 * time.Minute), start: testNow.Add(-17 * time.Minute), now: testNow, want: StateOverdue},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeMayorDaemon(t, root, `{"`+c.job+`":{"interval":"30m","enabled":true}}`)
			writeLastRun(t, root, map[string]time.Time{c.job: c.lastRun})
			appendLedgerRuns(t, root, jobledger.Run{Job: c.job, StartedAt: c.lastRun.Add(-time.Minute), EndedAt: c.lastRun, Outcome: c.outcome})
			opts := Options{Getenv: containerEnv(false), StartedAt: func(string) time.Time { return c.start }}
			jobs, err := list(root, opts, []config.DaemonStep{{Name: c.job, Kind: config.DaemonStepPatrol}}, c.now)
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			job, _ := findJob(jobs, c.job) // a missing row reads "", which fails the want
			if job.State != c.want {
				t.Errorf("State = %q, want %q", job.State, c.want)
			}
		})
	}
}
