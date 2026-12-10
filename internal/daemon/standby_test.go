package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/estop"
	"github.com/steveyegge/gastown/internal/landworker"
	"github.com/steveyegge/gastown/internal/reconcile"
	"github.com/steveyegge/gastown/internal/ring/ringtest"
)

// standbyKey is the key the Ring is minted and checked under in these tests.
// The town's settings name it as ${GT_RING_KEY}, which resolves through the
// daemon's getenv seam (withStandbyRingKey), so no test reads the process
// environment.
var standbyKey = []byte("standby-ring-key")

// standbyTestNow is the fixed hour these cases run on: the Ring record and the
// daemon's clock both read it, so they do not shift with the wall clock.
var standbyTestNow = time.Date(2026, 10, 31, 15, 0, 0, 0, time.UTC)

// withStandbyRingKey writes a town settings file that names the Ring key and
// gives d the environment that resolves it.
func withStandbyRingKey(t *testing.T, d *Daemon) {
	t.Helper()
	path := config.TownSettingsPath(d.config.TownRoot)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	settings := `{"type":"town-settings","version":1,"ring":{"key":"${GT_RING_KEY}"}}`
	if err := os.WriteFile(path, []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	d.getenv = func(name string) string {
		if name == "GT_RING_KEY" {
			return string(standbyKey)
		}
		return ""
	}
}

// standbyCondition is one way the town stands by, put in place on the
// daemon's town at now.
type standbyCondition struct {
	name string
	set  func(t *testing.T, d *Daemon, now time.Time)
}

// standbyConditions are the two holds the daemon's background work reads: a
// Waned Ring and the town ESTOP.
var standbyConditions = []standbyCondition{
	{"waned Ring", func(t *testing.T, d *Daemon, now time.Time) {
		withStandbyRingKey(t, d)
		ringtest.Waned(t, d.config.TownRoot, standbyKey, now)
	}},
	{"town ESTOP", func(t *testing.T, d *Daemon, _ time.Time) {
		if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
			t.Fatal(err)
		}
	}},
}

// standbyHeartbeat is a daemon whose heartbeat records the steps it would run
// instead of running them, on a clock fixed at now. The lines it logs are
// returned too.
func standbyHeartbeat(t *testing.T, now time.Time) (*Daemon, *[]string, func() []string) {
	t.Helper()
	d := upgradeTestDaemon(t)
	d.clock = clockwork.NewFakeClockAt(now)
	logger, lines := lineLogger()
	d.logger = logger
	var ran []string
	d.seams.heartbeatStep = func(_ *Daemon, step heartbeatStep) { ran = append(ran, step.name) }
	return d, &ran, lines
}

// standbyStepNames lists the heartbeat steps, the lifecycle ones or the rest,
// in the order the heartbeat runs them.
func standbyStepNames(lifecycle bool) []string {
	var names []string
	for _, s := range heartbeatSteps {
		if s.lifecycle == lifecycle {
			names = append(names, s.name)
		}
	}
	return names
}

// A Waned Ring and the town ESTOP skip the lifecycle steps and run the rest; a
// Valid Ring, a Ring-less town and the hold file alone run every step. The
// hold file is the drain's own brake and must not stop the heartbeat's
// lifecycle steps (gt-6mlik.6).
func TestStandbyHeartbeat(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		set       func(t *testing.T, d *Daemon)
		lifecycle bool
	}{
		{"waned Ring skips the lifecycle steps", func(t *testing.T, d *Daemon) {
			withStandbyRingKey(t, d)
			ringtest.Waned(t, d.config.TownRoot, standbyKey, now)
		}, false},
		{"town ESTOP skips the lifecycle steps", func(t *testing.T, d *Daemon) {
			if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"valid Ring runs every step", func(t *testing.T, d *Daemon) {
			withStandbyRingKey(t, d)
			ringtest.Valid(t, d.config.TownRoot, standbyKey, now)
		}, true},
		{"no ring section runs every step", func(t *testing.T, d *Daemon) {
			withStandbyRingKey(t, d)
		}, true},
		{"hold file alone runs every step", func(t *testing.T, d *Daemon) {
			writeOperatorHold(t, d.config.TownRoot)
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, ran, _ := standbyHeartbeat(t, now)
			tc.set(t, d)

			d.heartbeat(&State{})

			want := allHeartbeatStepNames()
			if !tc.lifecycle {
				want = standbyStepNames(false)
			}
			if !slices.Equal(*ran, want) {
				t.Errorf("steps run = %v, want %v", *ran, want)
			}
		})
	}
}

// allHeartbeatStepNames lists every heartbeat step in the order it runs.
func allHeartbeatStepNames() []string {
	names := make([]string, 0, len(heartbeatSteps))
	for _, s := range heartbeatSteps {
		names = append(names, s.name)
	}
	return names
}

// The standby is logged once when it appears and once when it lifts, over a
// Ring that wanes and is then renewed.
func TestStandbyHeartbeatLogsOnceAsTheRingWanesAndRenews(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	d, _, lines := standbyHeartbeat(t, now)
	withStandbyRingKey(t, d)

	ringtest.Waned(t, d.config.TownRoot, standbyKey, now)
	for i := 0; i < 3; i++ {
		d.heartbeat(&State{})
	}
	if n := countContaining(lines(), "heartbeat: standing by", "the Ring waned at"); n != 1 {
		t.Errorf("waned Ring logged %d times over 3 ticks, want once; log: %v", n, lines())
	}

	ringtest.Valid(t, d.config.TownRoot, standbyKey, now)
	for i := 0; i < 3; i++ {
		d.heartbeat(&State{})
	}
	if n := countContaining(lines(), "heartbeat: standby lifted"); n != 1 {
		t.Errorf("standby lift logged %d times over 3 ticks, want once; log: %v", n, lines())
	}
}

// The tier sweep site logs its standby once when it appears and once when it
// lifts, over a Ring that wanes and is then renewed (gt-6mlik.6).
func TestStandbyTierSweepLogsOnceAsTheRingWanesAndRenews(t *testing.T) {
	t.Parallel()
	now := standbyTestNow
	d, rec, _, logs := newTierSweepDaemon(t, now, "gastown")
	rec.green()
	tierCycleStarts(d)
	withStandbyRingKey(t, d)

	ringtest.Waned(t, d.config.TownRoot, standbyKey, now)
	for i := 0; i < 3; i++ {
		d.triggerTierSweep()
	}
	if n := strings.Count(logs.String(), "tier_sweep: standing by"); n != 1 {
		t.Errorf("waned Ring logged %d times over 3 triggers, want once; log: %s", n, logs.String())
	}

	ringtest.Valid(t, d.config.TownRoot, standbyKey, now)
	for i := 0; i < 3; i++ {
		d.triggerTierSweep()
	}
	waitTierSweepIdle(t, d)
	if n := strings.Count(logs.String(), "tier_sweep: standby lifted"); n != 1 {
		t.Errorf("standby lift logged %d times over 3 triggers, want once; log: %s", n, logs.String())
	}
}

// The scheduled maintenance site logs its standby once when it appears and
// once when it lifts, over a Ring that wanes and is then renewed. Each tick
// carries a request, so each reaches the site; a town with no databases to back
// up leaves the window unconsumed.
func TestStandbyMaintenanceLogsOnceAsTheRingWanesAndRenews(t *testing.T) {
	t.Parallel()
	d, logs := gcTestDaemon(t)
	withGCFakes(t, d)
	d.patrolConfig = gcModeConfig()
	d.maint.now = func() time.Time { return gcTestNow }
	withStandbyRingKey(t, d)

	ringtest.Waned(t, d.config.TownRoot, standbyKey, gcTestNow)
	for i := 0; i < 3; i++ {
		standbyRequestTick(t, d)
	}
	if n := strings.Count(logs.String(), "scheduled_maintenance: standing by"); n != 1 {
		t.Errorf("waned Ring logged %d times over 3 ticks, want once; log: %s", n, logs.String())
	}

	ringtest.Valid(t, d.config.TownRoot, standbyKey, gcTestNow)
	for i := 0; i < 3; i++ {
		standbyRequestTick(t, d)
	}
	if n := strings.Count(logs.String(), "scheduled_maintenance: standby lifted"); n != 1 {
		t.Errorf("standby lift logged %d times over 3 ticks, want once; log: %s", n, logs.String())
	}
}

// A standby backup whose database discovery fails says so: the backup does
// not run, and the error is logged rather than dropped.
func TestStandbyBackupLogsDiscoveryFailure(t *testing.T) {
	t.Parallel()
	d, logs := gcTestDaemon(t)
	f := withGCFakes(t, d)
	d.patrolConfig = gcModeConfig()
	d.maint.now = func() time.Time { return gcTestNow }
	d.maint.gcDatabases = func(string) ([]string, error) { return nil, errors.New("dolt is not answering") }
	if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
		t.Fatal(err)
	}

	standbyRequestTick(t, d)

	if len(f.backupCalls) != 0 {
		t.Errorf("a backup ran with no databases discovered: %v", f.backupCalls)
	}
	if n := countContaining(strings.Split(strings.TrimSpace(logs.String()), "\n"), "standby backup", "dolt is not answering"); n != 1 {
		t.Errorf("the discovery failure was logged %d times, want once; log: %s", n, logs.String())
	}
}

// tierCycleStarts makes d's cycle record that it started: the first seam a
// cycle reads origin/main through (on both the due and the early path) counts
// the call, and the worktree seam is stubbed so no real checkout is taken.
func tierCycleStarts(d *Daemon) *int {
	started := new(int)
	d.tierSweepSeams.mainSHA = func(context.Context, string) (string, error) {
		*started++
		return "abc123", nil
	}
	d.tierSweepSeams.worktree = func(context.Context, string, string, string) (func(), error) { return func() {}, nil }
	return started
}

// Under each standby the tier sweep starts no cycle and creates no bead; with
// none of them a due cycle starts.
func TestStandbyTierSweep(t *testing.T) {
	t.Parallel()
	now := standbyTestNow
	for _, c := range standbyConditions {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, rec, bd, _ := newTierSweepDaemon(t, now, "gastown")
			rec.green()
			started := tierCycleStarts(d)
			c.set(t, d, now)

			d.triggerTierSweep()
			waitTierSweepIdle(t, d)

			if *started != 0 {
				t.Errorf("a cycle started under %s: origin/main read %d time(s)", c.name, *started)
			}
			if len(rec.stages) != 0 {
				t.Errorf("stages ran under %s: %+v", c.name, rec.stages)
			}
			if len(bd.created) != 0 {
				t.Errorf("beads created under %s: %+v", c.name, bd.created)
			}
		})
	}

	t.Run("no standby starts a due cycle", func(t *testing.T) {
		t.Parallel()
		d, rec, _, _ := newTierSweepDaemon(t, now, "gastown")
		rec.green()
		started := tierCycleStarts(d)

		d.triggerTierSweep()
		waitTierSweepIdle(t, d)

		if *started == 0 {
			t.Fatal("a due cycle with no standby did not start")
		}
	})
}

// Under each standby neither a requested cycle's gc starts, and a gc already
// running is not interrupted.
func TestStandbyMaintenanceGC(t *testing.T) {
	t.Parallel()
	for _, c := range standbyConditions {
		t.Run("requested gc under "+c.name, func(t *testing.T) {
			t.Parallel()
			d, _ := gcTestDaemon(t)
			f := withGCFakes(t, d)
			f.sizes = map[string]gcMeasure{"gt": {633 * mib, 0}, "hq": {631 * mib, 0}}
			d.patrolConfig = gcModeConfig()
			d.maint.now = func() time.Time { return gcTestNow }
			c.set(t, d, gcTestNow)

			standbyRequestTick(t, d)

			if len(f.gcCalls) != 0 {
				t.Errorf("requested gc ran under %s: %v", c.name, f.gcCalls)
			}
			if len(f.backupCalls) != 2 {
				t.Errorf("standby backup under %s = %v, want gt and hq", c.name, f.backupCalls)
			}
			// The window is consumed by its backup: the next tick takes no second one.
			d.runScheduledMaintenance()
			if len(f.backupCalls) != 2 {
				t.Errorf("second tick in the window backed up again under %s: %v", c.name, f.backupCalls)
			}
		})

		t.Run("running gc is not interrupted under "+c.name, func(t *testing.T) {
			t.Parallel()
			d, _ := gcTestDaemon(t)
			f := withGCFakes(t, d)
			f.sizes = map[string]gcMeasure{"hq": {631 * mib, 0}}
			d.patrolConfig = gcModeConfig()
			d.maint.now = func() time.Time { return gcTestNow }
			c.set(t, d, gcTestNow)
			d.maintenanceGCRunning.Store(true)

			standbyRequestTick(t, d)

			if !d.maintenanceGCRunning.Load() {
				t.Errorf("the running gc was cleared under %s", c.name)
			}
			if len(f.gcCalls) != 0 {
				t.Errorf("a second gc started under %s: %v", c.name, f.gcCalls)
			}
		})
	}
}

// TestStandbyBackupRunsWithNoWindowConfigured: a requested cycle under a
// standby takes the backup whether or not the retired window key is set.
func TestStandbyBackupRunsWithNoWindowConfigured(t *testing.T) {
	t.Parallel()
	for _, c := range standbyConditions {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, _ := gcTestDaemon(t)
			f := withGCFakes(t, d)
			f.sizes = map[string]gcMeasure{"gt": {633 * mib, 0}, "hq": {631 * mib, 0}}
			d.patrolConfig = gcModeConfig()
			d.patrolConfig.Patrols.ScheduledMaintenance.Window = ""
			d.maint.now = func() time.Time { return gcTestNow }
			c.set(t, d, gcTestNow)
			standbyRequestTick(t, d)
			if len(f.gcCalls) != 0 {
				t.Errorf("gc ran under %s with no window: %v", c.name, f.gcCalls)
			}
			if got := strings.Join(f.backupCalls, ","); got != "gt,hq" {
				t.Errorf("standby backup under %s = %v, want gt and hq", c.name, f.backupCalls)
			}
		})
	}
}

// The lifecycle flags are pinned to today's set, and the Dolt step and the
// landing worker read no standby check.
func TestStandbyExceptions(t *testing.T) {
	t.Parallel()
	wantLifecycle := []string{
		"ghost-sessions", "plugins", "polecat-health", "idle-reap", "orphan-processes", "sandbox-request",
		"dispatch", "spec-split", "rebuild-gt", "update", "rebuild-om", "rebuild-hm", "jev-dedupe", "jev-attention",
		"jev-landing", "jev-submission", "jev-drift", "jev-logtriage", "jev-rework", "jev-omclass",
		"jev-dispatch", "jev-thrash", "jev-rules", "jev-conflict", "jev-progress",
		"jev-stale", "jev-notes", "jev-scorecard",
	}
	if got := standbyStepNames(true); !slices.Equal(got, wantLifecycle) {
		t.Errorf("lifecycle steps = %v, want %v", got, wantLifecycle)
	}

	t.Run("dolt supervision runs under a waned Ring", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
		d, ran, _ := standbyHeartbeat(t, now)
		withStandbyRingKey(t, d)
		ringtest.Waned(t, d.config.TownRoot, standbyKey, now)

		d.heartbeat(&State{})

		if !slices.Contains(*ran, "dolt") {
			t.Errorf("dolt supervision did not run under a waned Ring: %v", *ran)
		}
	})

	t.Run("landing worker passes run under a waned Ring", func(t *testing.T) {
		t.Parallel()
		now := standbyTestNow
		d, _, _ := landingDrainDaemon(t)
		d.clock = clockwork.NewFakeClockAt(now)
		withStandbyRingKey(t, d)
		ringtest.Waned(t, d.config.TownRoot, standbyKey, now)
		var passes atomic.Int32
		pass := func(context.Context) landworker.Report {
			passes.Add(1)
			return landworker.Report{}
		}

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		// The loop stops when d.ctx is canceled, so the test owns that context
		// and joins the goroutine it started instead of leaving it running past
		// the test (the hour interval is abandoned with the context).
		loopCtx, stopLoop := context.WithCancel(d.ctx)
		d.ctx = loopCtx
		loopDone := make(chan struct{})
		go func() {
			defer close(loopDone)
			d.landingWorkerLoop("gastown", time.Hour, pass)
		}()
		defer func() {
			stopLoop()
			select {
			case <-loopDone:
			case <-ctx.Done():
				t.Error("the landing worker loop did not stop after its context was canceled")
			}
		}()

		for passes.Load() == 0 {
			if ctx.Err() != nil {
				t.Fatal("the landing worker ran no pass under a waned Ring")
			}
			runtime.Gosched()
		}
	})
}

// The operator's dispatch hold file parks dispatch only: the tier sweep starts
// its due cycle under it and logs no standby (gt-5cl4i). A waned Ring and the
// town ESTOP still stand it by (TestStandbyTierSweep).
func TestTierSweepIgnoresTheDispatchHoldFile(t *testing.T) {
	t.Parallel()
	tierSweepRunsUnderTheDispatchHoldFile(t)
}

// The operator's dispatch hold file parks dispatch only: a due maintenance
// cycle runs its archive, backup and gc under it (gt-5cl4i). A waned Ring and
// the town ESTOP still stand them by (TestStandbyMaintenanceGC).
func TestScheduledMaintenanceIgnoresTheDispatchHoldFile(t *testing.T) {
	t.Parallel()
	t.Run("the due cycle runs", func(t *testing.T) {
		t.Parallel()
		maintenanceCycleRunsUnderTheDispatchHoldFile(t)
	})
}

// The operator's dispatch hold file parks dispatch only: no daemon background
// job reads it (gt-5cl4i). Under it alone the heartbeat, the tier sweep and the
// due maintenance cycle all run.
func TestStandbyDaemonJobsIgnoreTheDispatchHoldFile(t *testing.T) {
	t.Parallel()
	t.Run("the heartbeat runs every step", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
		d, ran, _ := standbyHeartbeat(t, now)
		writeOperatorHold(t, d.config.TownRoot)

		d.heartbeat(&State{})

		if !slices.Equal(*ran, allHeartbeatStepNames()) {
			t.Errorf("the dispatch hold file held heartbeat steps: %v", *ran)
		}
	})
	t.Run("the tier sweep runs", func(t *testing.T) {
		t.Parallel()
		tierSweepRunsUnderTheDispatchHoldFile(t)
	})
	t.Run("the due cycle runs", func(t *testing.T) {
		t.Parallel()
		maintenanceCycleRunsUnderTheDispatchHoldFile(t)
	})
}

// tierSweepRunsUnderTheDispatchHoldFile proves a due tier sweep cycle starts
// and logs no standby with the hold file present.
func tierSweepRunsUnderTheDispatchHoldFile(t *testing.T) {
	t.Helper()
	d, rec, _, logs := newTierSweepDaemon(t, standbyTestNow, "gastown")
	rec.green()
	started := tierCycleStarts(d)
	writeOperatorHold(t, d.config.TownRoot)

	d.triggerTierSweep()
	waitTierSweepIdle(t, d)

	if *started == 0 {
		t.Fatal("the dispatch hold file stood the tier sweep by: no cycle started")
	}
	if n := strings.Count(logs.String(), "tier_sweep: standing by"); n != 0 {
		t.Errorf("the tier sweep logged a standby under the dispatch hold file %d time(s): %s", n, logs.String())
	}
}

// maintenanceCycleRunsUnderTheDispatchHoldFile proves a due maintenance
// cycle runs its archive, backup and gc with the hold file present.
func maintenanceCycleRunsUnderTheDispatchHoldFile(t *testing.T) {
	t.Helper()
	d, logs := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.sizes = map[string]gcMeasure{"gt": {633 * mib, 0}, "hq": {631 * mib, 0}}
	d.patrolConfig = gcModeConfig()
	d.patrolConfig.Patrols.ScheduledMaintenance.ArchiveDir = t.TempDir()
	d.maint.now = func() time.Time { return gcTestNow }
	var archived []string
	d.maint.archiveRead = func(_ context.Context, _ *Daemon, db string, _ map[string]struct{}) ([]archiveCommit, error) {
		archived = append(archived, db)
		return nil, nil
	}
	d.maint.archiveEventsRead = func(context.Context, *Daemon, string, string) (archiveEvents, error) {
		return archiveEvents{}, nil
	}
	writeOperatorHold(t, d.config.TownRoot)

	dueCycleTick(t, d)

	if len(archived) != 2 {
		t.Errorf("archive read %v, want gt and hq", archived)
	}
	if len(f.backupCalls) != 2 {
		t.Errorf("cycle backup calls = %v, want gt and hq", f.backupCalls)
	}
	if got := strings.Join(f.gcCalls, ","); got != "gt,hq" {
		t.Errorf("cycle gc calls = %s, want gt,hq", got)
	}
	if strings.Contains(logs.String(), "standing by") {
		t.Errorf("the cycle logged a standby under the dispatch hold file: %s", logs.String())
	}
}

// TestStandbyBackupArchivesOnALocalServer: under a standby the night's backup
// still runs, and it takes the history archive first on a local server too,
// since the archive reads over SQL and the gc that normally calls it is held
// (gt-il6fuf). No gc runs.
func TestStandbyBackupArchivesOnALocalServer(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.sizes = map[string]gcMeasure{"gt": {633 * mib, 0}}
	dir := t.TempDir()
	d.patrolConfig = archiveConfig(dir)
	commits := []archiveCommit{
		{Hash: "h1", Committer: "gastown/crew/overseer", Date: gcTestNow.Add(-time.Hour), Message: "first"},
	}
	withArchiveFakes(d, f, map[string][]archiveCommit{"gt": commits}, nil)
	if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
		t.Fatal(err)
	}

	standbyRequestTick(t, d)

	want := [][]string{
		archiveCSVHeader,
		{"h1", "gastown/crew/overseer", commits[0].Date.UTC().Format(time.RFC3339), "first"},
	}
	if got := readArchiveCSV(t, archiveFile(dir, "gt")); !csvRowsEqual(got, want) {
		t.Errorf("archive rows = %v\nwant %v", got, want)
	}
	if strings.Join(f.backupCalls, ",") != "gt" {
		t.Errorf("backup calls = %v, want gt", f.backupCalls)
	}
	if len(f.gcCalls) != 0 {
		t.Errorf("gc calls = %v under a standby, want none", f.gcCalls)
	}
	archiveAt, backupAt := slices.Index(f.events, "archive gt"), slices.Index(f.events, "backup gt")
	if archiveAt < 0 || backupAt < 0 || archiveAt > backupAt {
		t.Errorf("events = %v; want the archive of gt before its backup", f.events)
	}
}

// TestStandbyBackupArchiveFailureEscalatesAndStillBacksUp: a history archive
// that cannot run on an external server is raised, and the backup behind it
// still runs, since the backup does not depend on the archive (gt-il6fuf).
func TestStandbyBackupArchiveFailureEscalatesAndStillBacksUp(t *testing.T) {
	t.Parallel()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	f.serverDBs = []string{"gt", "hq"}
	d.maint.gcExternal = func(*Daemon) (bool, string) { return true, "Dolt server is externally managed" }
	d.patrolConfig = archiveConfig("relative/archive") // refused: not absolute
	d.maint.archiveRead = func(context.Context, *Daemon, string, map[string]struct{}) ([]archiveCommit, error) {
		t.Error("the dolt_log read ran with a relative archive_dir")
		return nil, nil
	}
	if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
		t.Fatal(err)
	}

	standbyRequestTick(t, d)

	if len(f.escalations) != 1 || !strings.Contains(f.escalations[0], "maintenance.archive_dir") {
		t.Errorf("escalations = %v, want one naming maintenance.archive_dir", f.escalations)
	}
	if got := strings.Join(f.backupCalls, ","); got != "gt,hq" {
		t.Errorf("backup calls = %v, want gt,hq: an archive failure must not stop the backup", f.backupCalls)
	}
	if len(f.gcCalls) != 0 {
		t.Errorf("gc calls = %v under a standby, want none", f.gcCalls)
	}
}

// reconcilerStandbyDaemon is a daemon with a live reconciler and the backup duty recorded, on cfg.
func reconcilerStandbyDaemon(t *testing.T, cfg *DaemonPatrolConfig) (*Daemon, *gcFakes, *bytes.Buffer) {
	t.Helper()
	d, logs := gcTestDaemon(t)
	f := withGCFakes(t, d)
	d.patrolConfig = cfg
	live := false
	cfg.Patrols.Reconciler = &config.ReconcilerConfig{Enabled: true, Shadow: &live}
	seedDutyRecord(t, d.config.TownRoot, gcTestNow)
	return d, f, logs
}

// TestStandbyReconcilerBackupArchivesOnALocalServer: a reconciler-started
// backup under a standby archives first on a local server too, and runs no gc (gt-il6fuf, gt-gtv2j5).
func TestStandbyReconcilerBackupArchivesOnALocalServer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d, f, _ := reconcilerStandbyDaemon(t, archiveConfig(dir))
	f.sizes = map[string]gcMeasure{"gt": {633 * mib, 0}}
	withArchiveFakes(d, f, map[string][]archiveCommit{"gt": {{Hash: "h1", Committer: "gastown/crew/overseer", Date: gcTestNow.Add(-time.Hour), Message: "first"}}}, nil)
	if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
		t.Fatal(err)
	}
	d.reconcilerStartCycle(gcTestNow, []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}})
	want := [][]string{archiveCSVHeader, {"h1", "gastown/crew/overseer", gcTestNow.Add(-time.Hour).UTC().Format(time.RFC3339), "first"}}
	if got := readArchiveCSV(t, archiveFile(dir, "gt")); !csvRowsEqual(got, want) {
		t.Errorf("archive rows = %v\nwant %v", got, want)
	}
	if strings.Join(f.backupCalls, ",") != "gt" {
		t.Errorf("backup calls = %v, want gt", f.backupCalls)
	}
	if len(f.gcCalls) != 0 {
		t.Errorf("gc calls = %v under a standby, want none", f.gcCalls)
	}
	archiveAt, backupAt := slices.Index(f.events, "archive gt"), slices.Index(f.events, "backup gt")
	if archiveAt < 0 || backupAt < 0 || archiveAt > backupAt {
		t.Errorf("events = %v; want the archive of gt before its backup", f.events)
	}
}

// TestStandbyReconcilerBackupArchiveFailureEscalatesAndStillBacksUp: a relative
// archive_dir is raised once, and the backup behind it still runs (gt-il6fuf, gt-gtv2j5).
func TestStandbyReconcilerBackupArchiveFailureEscalatesAndStillBacksUp(t *testing.T) {
	t.Parallel()
	d, f, _ := reconcilerStandbyDaemon(t, archiveConfig("relative/archive")) // refused: not absolute
	f.serverDBs = []string{"gt", "hq"}
	d.maint.gcExternal = func(*Daemon) (bool, string) { return true, "Dolt server is externally managed" }
	d.maint.archiveRead = func(context.Context, *Daemon, string, map[string]struct{}) ([]archiveCommit, error) {
		t.Error("the dolt_log read ran with a relative archive_dir")
		return nil, nil
	}
	if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
		t.Fatal(err)
	}
	d.reconcilerStartCycle(gcTestNow, []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}})
	if len(f.escalations) != 1 || !strings.Contains(f.escalations[0], "maintenance.archive_dir") {
		t.Errorf("escalations = %v, want one naming maintenance.archive_dir", f.escalations)
	}
	if got := strings.Join(f.backupCalls, ","); got != "gt,hq" {
		t.Errorf("backup calls = %v, want gt,hq: an archive failure must not stop the backup", f.backupCalls)
	}
	if len(f.gcCalls) != 0 {
		t.Errorf("gc calls = %v under a standby, want none", f.gcCalls)
	}
}

// TestStandbyReconcilerBackupRunsWithNoWindowConfigured: each standby backs up with no window and no gc.
func TestStandbyReconcilerBackupRunsWithNoWindowConfigured(t *testing.T) {
	t.Parallel()
	for _, c := range standbyConditions {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, f, _ := reconcilerStandbyDaemon(t, gcModeConfig())
			f.sizes = map[string]gcMeasure{"gt": {633 * mib, 0}, "hq": {631 * mib, 0}}
			d.patrolConfig.Patrols.ScheduledMaintenance.Window = ""
			c.set(t, d, gcTestNow)
			d.reconcilerStartCycle(gcTestNow, []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}})
			if len(f.gcCalls) != 0 {
				t.Errorf("gc ran under %s with no window: %v", c.name, f.gcCalls)
			}
			if got := strings.Join(f.backupCalls, ","); got != "gt,hq" {
				t.Errorf("standby backup under %s = %v, want gt and hq", c.name, f.backupCalls)
			}
		})
	}
}

// TestStandbyReconcilerBackupDiscoveryFailureIsLoggedOnce: a local discovery
// failure runs no backup, raises no escalation, and logs the cycle-list error once (gt-jgtk0c, gt-gtv2j5).
func TestStandbyReconcilerBackupDiscoveryFailureIsLoggedOnce(t *testing.T) {
	t.Parallel()
	d, f, logs := reconcilerStandbyDaemon(t, gcModeConfig())
	d.maint.gcDatabases = func(string) ([]string, error) { return nil, errors.New("dolt is not answering") }
	if err := estop.Activate(d.config.TownRoot, estop.TriggerManual, "drill"); err != nil {
		t.Fatal(err)
	}
	d.reconcilerStartCycle(gcTestNow, []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}})
	if len(f.backupCalls) != 0 {
		t.Errorf("a backup ran with no databases discovered: %v", f.backupCalls)
	}
	if len(f.escalations) != 0 {
		t.Errorf("escalations = %v, want none: a local server's failed list is only logged", f.escalations)
	}
	if n := countContaining(strings.Split(strings.TrimSpace(logs.String()), "\n"), "reconciler: no maintenance cycle: listing the databases", "dolt is not answering"); n != 1 {
		t.Errorf("the discovery failure was logged %d times, want once; log: %s", n, logs.String())
	}
}

// TestStandbyReconcilerRunningGCIsNotInterrupted: a reconciler start under a
// standby with a gc already running returns false, leaves the flag held and
// starts no gc and no backup, so a running cycle is not doubled (gt-yv9alf).
func TestStandbyReconcilerRunningGCIsNotInterrupted(t *testing.T) {
	t.Parallel()
	for _, c := range standbyConditions {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, _ := gcTestDaemon(t)
			f := withGCFakes(t, d)
			d.patrolConfig = gcModeConfig()
			live := false
			d.patrolConfig.Patrols.Reconciler = &config.ReconcilerConfig{Enabled: true, Shadow: &live}
			d.maint.now = func() time.Time { return gcTestNow }
			c.set(t, d, gcTestNow)
			d.maintenanceGCRunning.Store(true)

			started := d.reconcilerStartCycle(gcTestNow, []reconcile.Observation{{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}})

			if started {
				t.Errorf("a cycle started under %s with a gc already running", c.name)
			}
			if !d.maintenanceGCRunning.Load() {
				t.Errorf("the running gc was cleared under %s", c.name)
			}
			if len(f.gcCalls) != 0 {
				t.Errorf("a second gc started under %s: %v", c.name, f.gcCalls)
			}
			if len(f.backupCalls) != 0 {
				t.Errorf("a backup started under %s with a gc already running: %v", c.name, f.backupCalls)
			}
		})
	}
}
