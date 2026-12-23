package daemon

// disk_maintenance is the town's registry prune: once the daily pass is due it
// plans every maintenance target and, when the mode is apply, applies the plan
// under the polecat-image lock so a delete never races an image push
// (gt-dl4nv.15).
//
// The daily pass is due by the age of its last recorded run, 20 hours, at any
// hour: there is no nightly window (operator ruling 2026-11-23, gt-lkucfk). A
// target may set a cadence of its own and then runs on that interval too, while
// the rest keep the daily pass (gt-z6qre.17). The shared Go cache trim is on the
// same footing: it runs on cache_trim_interval (15m by default), not in the daily
// pass (gt-gg9hv.24.2). Between those runs, a tick reads the disks and trims
// early when the sandbox disk is at or over cache_trim_early_percent, no sooner
// than fifteen minutes after the last trim began (gt-gg9hv.43).
//
// The patrol is opt-in twice over. It runs only when
// daemon.patrols.disk_maintenance.enabled is true, and it changes nothing
// unless mode is "apply": the default is a dry run that logs what a prune would
// delete. A plan that could not read its inputs refuses rather than guessing.
//
// The disk readings, the 80/70 usage alerts and the unreadable alert are in
// disk_maintenance_disks.go; this file owns the schedule, the mode, and the
// pass that plans with the keep those readings decide.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/diskmaint"
	"github.com/steveyegge/gastown/internal/diskmaint/disks"
	"github.com/steveyegge/gastown/internal/diskmaint/registry"
	"github.com/steveyegge/gastown/internal/jobledger"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
	"github.com/steveyegge/gastown/internal/polecatimage"
)

const (
	// diskMaintCheckInterval is how often the daemon asks whether the daily pass
	// is due. Five minutes catches a pass whose gap ran out between ticks without
	// waking the loop for anything else.
	diskMaintCheckInterval = 5 * time.Minute

	// diskMaintenancePatrol is the patrol's name in the shared last-run record:
	// the pass writes its completion here and gt jobs reads it as the same row.
	diskMaintenancePatrol = "disk_maintenance"

	// diskMaintRunTimeout bounds one pass: the reads and deletes are HTTP and
	// one pod listing against the town's own registry, so a pass still running
	// after five minutes is stuck rather than slow.
	diskMaintRunTimeout = 5 * time.Minute

	// diskMaintDefaultKeep is the newest-commit window a pass plans with when
	// no tighter one is decided. It matches the plugin's own registry keep, so
	// a dry run shows what the plugin's prune would delete.
	diskMaintDefaultKeep = 5

	// diskMaintLedgerMaxBytes bounds the ledger before it rotates. A pass
	// appends one short line per target, so a mebibyte holds thousands.
	diskMaintLedgerMaxBytes = 1 << 20

	// DiskMaintLedgerRelPath is the disk maintenance ledger's path under the
	// town root. The writer here and the job list's reader both build it from
	// this one value, so the two cannot name different files.
	DiskMaintLedgerRelPath = ".runtime/diskmaint/ledger.jsonl"

	// diskMaintRegistryContainer is the registry container garbage collect
	// execs into; deploy/k8s/kind/up.sh creates it.
	diskMaintRegistryContainer = "gt-registry"

	// diskMaintKeepEnv is the keep knob gt maint and the plugin read.
	diskMaintKeepEnv = "POLECAT_IMAGE_REGISTRY_KEEP"

	// diskMaintCacheTrimName is the schedule key the cache trim's last run is
	// recorded under. It is not a target name, so it cannot collide with one.
	diskMaintCacheTrimName = "cache_trim"

	// diskMaintSandboxContext is the context the kind bootstrap generates for
	// cluster gt-sbx (deploy/k8s/kind, .runtime/sbx-k8s/kubeconfig). Every
	// cache trim call names it, so no call relies on the kubeconfig's
	// current-context, which the container's derived file does not carry
	// (gt-gg9hv.24.6).
	diskMaintSandboxContext = diskmaint.SandboxContext

	// cacheTrimEarlyMinGap is how long after a trim began before the early check
	// may run another. It counts from the start, so a trim that ran long does not
	// make the next one due the moment it ends (gt-gg9hv.43).
	cacheTrimEarlyMinGap = 15 * time.Minute

	// cacheTrimReadMargin is the minute past a pending claim Job's deadline
	// before its verdict is read: the controller marks the Job failed at the
	// deadline, and the read wants that state (gt-aeovm2).
	cacheTrimReadMargin = time.Minute

	// cacheTrimReadWindow is how long a reached read time keeps the trim due. A
	// claim no pass gets to read (gone from the cluster, or a pass that stops
	// before it) must not leave the trim due on every tick until a restart; past
	// the window the interval decides.
	cacheTrimReadWindow = 15 * time.Minute

	// cacheTrimEarlyReadFailedKey is the allowLog key of the early check's
	// read-failed line, said once per gap (gt-gg9hv.43).
	cacheTrimEarlyReadFailedKey = "cache trim early: sandbox disk read failed"

	// diskMaintBusyAlertEvery is how often a busy tick with no trim due re-reads
	// the disks to apply the alerts. The trim's interval can be hours, and a
	// disk that fills in that time raises its alert too late to leave room above
	// the kubelet's eviction line (gt-gg9hv.53).
	diskMaintBusyAlertEvery = 10 * time.Minute

	// diskMaintAlertOnlyFallbackKey is the key the alert-only pass holds its
	// "another pass holds the turn" line under, at the still-unreadable line's
	// once-an-hour rate. It is not an alert key, so no alert shares its state.
	diskMaintAlertOnlyFallbackKey = "alert_only:fallback"

	// diskMaintLibraryVersionsTimeout bounds one version listing the library seed
	// freshness check asks a registry for, so a slow proxy cannot hold a pass.
	diskMaintLibraryVersionsTimeout = 30 * time.Second
)

// diskMaintSeams are the patrol's outside reads and side effects, replaceable
// in tests through Daemon.diskMaint. Each nil field is the production
// behavior (see diskMaintenanceSeams).
type diskMaintSeams struct {
	// now is the clock the due check and the once-per-gap rule are read by.
	now func() time.Time
	// targets builds the maintenance targets a pass plans; nil is the town's
	// registry, built the way gt maint builds it.
	targets func(ctx context.Context, d *Daemon, mode string) (map[string]diskmaint.Target, error)
	// readDisks reads the disks the alerts and the keep tightening watch; nil
	// is the production read through dfReaders.
	readDisks func(ctx context.Context) []disks.Reading
	// dfReaders replaces the production df command of each named disk, for a
	// test that exercises the production read without launching a program.
	dfReaders map[string]DFReader
	// getenv reads the plugin settings the target is built from.
	getenv func(string) string
	// environ is the daemon's own environment, the source of the few
	// variables the cache trim's kubectl runs with (see cacheTrimKubectlEnv);
	// nil reads the process environment.
	environ func() []string
	// sandboxes reads the town's sandbox profiles, which name the shared cache
	// claims the pass trims and the image each trim Job runs; nil reads the
	// town's settings.
	sandboxes func() (map[string]agentconfig.SandboxProfile, error)
	// homeDir locates the colima docker socket's home.
	homeDir func() (string, error)
	// trim runs the cache trim a due tick asks for in the given mode and
	// reports whether it reached a verdict; nil is d.cacheTrim.
	trim func(ctx context.Context, mode string) bool
	// dispatch runs a pass off the calling goroutine, so a slow registry does
	// not hold the heartbeat. Nil means one goroutine per pass.
	dispatch func(fn func())
	// actionsRepos lists the repositories the Actions retention step plans for;
	// nil is the landing worker's Forgejo repositories (actionsRetentionRepos).
	actionsRepos func() ([]actionsRetentionRepo, error)
	// actionsTokenDir is the directory the landing bot's token is read from by
	// the Actions retention step; nil is the landing worker's configured directory
	// or the default, which fails only when no home directory resolves.
	actionsTokenDir func() (string, error)
	// sweepRunsFS is the filesystem the sweep-runs prune lists and removes
	// through; nil is the operating system's.
	sweepRunsFS sweepRunsFileSystem
	// jobLedger returns the ledger a maintenance job appends its run to; nil is
	// the town's ledger, whose layout the jobledger package owns.
	jobLedger func() (jobRunAppender, error)
	// recordNodeDisk writes a pass's node disk entries into the town's record;
	// nil is recordNodeDisk against the town root.
	recordNodeDisk func(townRoot string, entries map[string]nodeDiskEntry) error
	// nodeDiskFS replaces the directory creation and the write of the node disk
	// record the node readings are recorded through; the zero value is the real ones.
	nodeDiskFS nodeDiskFS
	// runningTasks reads the Actions tasks running in the repositories the
	// landing_infra patrol watches; nil is d.ciEngineRunningTasks (gt-unko5a).
	runningTasks func(ctx context.Context) (map[int64]bool, error)
	// libraryVersions lists the versions a proxy publishes for a module, for the
	// library seed freshness check; nil is cachevol.ListVersions over an http
	// client with a 30-second timeout (gt-6lz6i8).
	libraryVersions func(ctx context.Context, proxy, module string) ([]string, error)
}

// jobRunAppender appends one maintenance job run to the ledger. It is an
// interface so a test can hand a pass one whose Append fails, which a town's
// ledger does not.
type jobRunAppender interface {
	Append(jobledger.Run) error
}

// diskMaintenanceSeams returns d's patrol seams with every unset one filled in
// with its production behavior.
func (d *Daemon) diskMaintenanceSeams() diskMaintSeams {
	s := d.diskMaint
	if s.now == nil {
		s.now = func() time.Time { return d.clk().Now() }
	}
	if s.targets == nil {
		s.targets = func(_ context.Context, d *Daemon, mode string) (map[string]diskmaint.Target, error) {
			return d.diskMaintenanceTargets(mode, s.getenv, s.homeDir)
		}
	}
	if s.getenv == nil {
		s.getenv = os.Getenv
	}
	if s.readDisks == nil {
		s.readDisks = func(ctx context.Context) []disks.Reading {
			return d.diskMaintenanceReadings(ctx, s.now(), s.dfReaders,
				diskMaintKubeconfig(d.config.TownRoot, s.getenv))
		}
	}
	if s.environ == nil {
		s.environ = os.Environ
	}
	if s.sandboxes == nil {
		s.sandboxes = d.sandboxProfiles
	}
	if s.homeDir == nil {
		s.homeDir = os.UserHomeDir
	}
	if s.trim == nil {
		s.trim = d.cacheTrim
	}
	if s.dispatch == nil {
		s.dispatch = func(fn func()) { go fn() }
	}
	if s.actionsRepos == nil {
		s.actionsRepos = d.actionsRetentionRepos
	}
	if s.actionsTokenDir == nil {
		s.actionsTokenDir = func() (string, error) { return landingWorkerConfig(d.patrol()).ForgejoTokenDir() }
	}
	if s.sweepRunsFS == nil {
		s.sweepRunsFS = osSweepRunsFS{}
	}
	if s.jobLedger == nil {
		s.jobLedger = func() (jobRunAppender, error) {
			return jobledger.NewLedger(d.config.TownRoot)
		}
	}
	if s.recordNodeDisk == nil {
		s.recordNodeDisk = recordNodeDisk
	}
	if s.runningTasks == nil {
		s.runningTasks = d.ciEngineRunningTasks
	}
	if s.libraryVersions == nil {
		client := &http.Client{Timeout: diskMaintLibraryVersionsTimeout}
		s.libraryVersions = func(ctx context.Context, proxy, module string) ([]string, error) {
			return cachevol.ListVersions(ctx, client, proxy, module)
		}
	}
	return s
}

// setLibraryKnownKey stores a copy of the version key the library seed's cache
// claim is known to carry; an empty key still counts as set (gt-6lz6i8).
func (d *Daemon) setLibraryKnownKey(key string) {
	d.libraryKnownKeyPtr.Store(&key)
}

// libraryKnownKey reports that key and whether it has been set; false until
// setLibraryKnownKey runs, so an unset key never reads as a set empty one (gt-6lz6i8).
func (d *Daemon) libraryKnownKey() (string, bool) {
	if p := d.libraryKnownKeyPtr.Load(); p != nil {
		return *p, true
	}
	return "", false
}

// setLibraryAttemptedKey stores a copy of the version key the library seed last
// attempted, whatever the outcome; an empty key still counts as set (gt-rft1ax).
func (d *Daemon) setLibraryAttemptedKey(key string) {
	d.libraryAttemptedKeyPtr.Store(&key)
}

// libraryAttemptedKey reports the key the seed last attempted and whether it has
// been set; false until setLibraryAttemptedKey runs, so an unset key never reads
// as a set empty one (gt-rft1ax).
func (d *Daemon) libraryAttemptedKey() (string, bool) {
	if p := d.libraryAttemptedKeyPtr.Load(); p != nil {
		return *p, true
	}
	return "", false
}

// sandboxProfiles reads the town's sandbox profiles: a failed read returns its
// error, and a town that declares none is nil profiles and no error.
func (d *Daemon) sandboxProfiles() (map[string]agentconfig.SandboxProfile, error) {
	ts, err := agentconfig.LoadTownSettings(agentconfig.TownSettingsPath(d.config.TownRoot))
	if err != nil || ts == nil {
		return nil, err
	}
	return ts.Sandboxes, nil
}

// diskMaintenanceSettings returns the patrol's config block, or nil when the
// town declares none.
func diskMaintenanceSettings(cfg *DaemonPatrolConfig) *DiskMaintenanceConfig {
	if cfg == nil || cfg.Patrols == nil {
		return nil
	}
	return cfg.Patrols.DiskMaintenance
}

// diskMaintenanceWindow returns the HH:MM the patrol's window setting names.
// The setting is still accepted and no longer selects anything: the daily pass
// is due by the age of its last run, at any hour (gt-lkucfk). The daemon's
// startup line names it so an operator can see what the town still sets, and
// nothing reads it to decide a run.
func diskMaintenanceWindow(cfg *DaemonPatrolConfig) string {
	if c := diskMaintenanceSettings(cfg); c != nil && c.Window != "" {
		return c.Window
	}
	return agentconfig.DiskMaintenanceDefaultWindow
}

// diskMaintenanceCacheTrimEvery returns the cache trim's cadence: the default
// when the block or its setting is absent, and the refusal for a setting the
// patrol cannot schedule.
func diskMaintenanceCacheTrimEvery(cfg *DaemonPatrolConfig) (time.Duration, error) {
	var settings agentconfig.DiskMaintenanceConfig
	if c := diskMaintenanceSettings(cfg); c != nil {
		settings = *c
	}
	return settings.CacheTrimEvery()
}

// diskMaintenanceCacheTrimEarlyPercent returns the sandbox disk usage at which
// the cache trim runs early: the default when the block or its setting is
// absent, and the refusal for a percent outside the range.
func diskMaintenanceCacheTrimEarlyPercent(cfg *DaemonPatrolConfig) (int, error) {
	var settings agentconfig.DiskMaintenanceConfig
	if c := diskMaintenanceSettings(cfg); c != nil {
		settings = *c
	}
	return settings.CacheTrimEarlyPercentValue()
}

// diskMaintenanceMode returns the pass mode, or the refusal for a mode the
// patrol cannot act on. Decoding refuses one too; this catches a config built
// in code, where the default must not silently become an apply.
func diskMaintenanceMode(cfg *DaemonPatrolConfig) (string, error) {
	raw := ""
	if c := diskMaintenanceSettings(cfg); c != nil {
		raw = c.Mode
	}
	switch raw {
	case "":
		return agentconfig.DiskMaintenanceModeDryRun, nil
	case agentconfig.DiskMaintenanceModeDryRun, agentconfig.DiskMaintenanceModeApply:
		return raw, nil
	}
	return "", fmt.Errorf("patrols.disk_maintenance.mode = %q: use %q or %q",
		raw, agentconfig.DiskMaintenanceModeDryRun, agentconfig.DiskMaintenanceModeApply)
}

// diskMaintenanceModeOrDefault is the mode for a log line, where a config the
// patrol would refuse reads as "invalid" rather than failing the line.
func diskMaintenanceModeOrDefault(cfg *DaemonPatrolConfig) string {
	mode, err := diskMaintenanceMode(cfg)
	if err != nil {
		return "invalid"
	}
	return mode
}

// diskMaintSchedule is the patrol's state between ticks: when each target with
// a cadence of its own last concluded a run, the lines already said, and the
// settings the patrol has already refused to schedule. All of it is in memory,
// as the daily pass's settle marker is, so a restarted daemon runs each target
// once rather than inheriting a deadline it never met.
type diskMaintSchedule struct {
	mu      sync.Mutex
	lastRun map[string]time.Time
	// started is when each trim last began, which the early check's gap counts
	// from (gt-gg9hv.43).
	started map[string]time.Time
	// readAt is when a pending claim Job's verdict may first be read, keyed by
	// trim name and then by claim (namespace/claim), which makes the trim due
	// before its interval runs out (gt-aeovm2). A trim is due once any claim's
	// time is reached, and a conclusion clears only the claim it concluded.
	readAt  map[string]map[string]time.Time
	logged  map[string]time.Time
	refused map[string]bool
}

// lastRunAt is when the named target last concluded a run; the zero time when
// it has none, which reads as due.
func (s *diskMaintSchedule) lastRunAt(name string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastRun[name]
}

// record keeps the time a target concluded a run. The reading loses its
// monotonic side, as a persisted one would: the seam clock carries none, and a
// due-ness subtraction across the two would count awake time only, so a host
// that slept would keep a target waiting past its interval.
func (s *diskMaintSchedule) record(name string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastRun == nil {
		s.lastRun = make(map[string]time.Time)
	}
	s.lastRun[name] = at.Round(0)
}

// cacheTrimDue reports whether the cache trim is due at now: the interval runs
// from the last conclusion, whether the run reached a verdict or failed. A
// failed trim is not retried on a timer: a failed claim is the park's to stop
// (gt-o3jzx7, gt-wkjdql).
func (s *diskMaintSchedule) cacheTrimDue(now time.Time, every time.Duration) bool {
	return s.trimDue(diskMaintCacheTrimName, now, every)
}

// trimDue reports whether the trim named name is due at now: a pending claim
// Job's read time makes it due, and otherwise the interval runs from the last
// conclusion, whether the run reached a verdict or failed, so a failure is tried
// again on the trim's normal cadence and not before (gt-gg9hv.57, gt-euhewc).
// The read time only ever makes the trim due sooner (gt-aeovm2).
func (s *diskMaintSchedule) trimDue(name string, now time.Time, every time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, read := range s.readAt[name] {
		if !read.IsZero() && !now.Before(read) && now.Before(read.Add(cacheTrimReadWindow)) {
			return true
		}
	}
	last := s.lastRun[name]
	return last.IsZero() || now.Sub(last) >= every
}

// recordStart keeps the time the named trim began. It is written before the
// trim runs, so a run that never concludes still counts from its start.
func (s *diskMaintSchedule) recordStart(name string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started == nil {
		s.started = make(map[string]time.Time)
	}
	s.started[name] = at.Round(0)
}

// recordReadAt keeps when the named trim's claim may first have its pending Job
// read, and keeps an earlier time already held for that claim: two pending runs
// of one claim must not push the read past the first Job's deadline. A held time
// the new one is a whole window past is spent, and is replaced (gt-aeovm2).
func (s *diskMaintSchedule) recordReadAt(name, claim string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at = at.Round(0)
	if read, held := s.readAt[name][claim]; held && read.Before(at) && at.Before(read.Add(cacheTrimReadWindow)) {
		return
	}
	if s.readAt == nil {
		s.readAt = make(map[string]map[string]time.Time)
	}
	if s.readAt[name] == nil {
		s.readAt[name] = make(map[string]time.Time)
	}
	s.readAt[name][claim] = at
}

// clearReadAt drops one claim's pending read time under the named trim, once
// that claim's read is spent or its trim concluded without it. Another claim's
// time is left as it was: one claim's conclusion says nothing about a Job a
// different claim has pending. A read that still finds the Job running keeps the
// time, so the verdict is read at the deadline rather than re-recorded from a
// later pass's start (gt-aeovm2).
func (s *diskMaintSchedule) clearReadAt(name, claim string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	reads := s.readAt[name]
	delete(reads, claim)
	if len(reads) == 0 {
		delete(s.readAt, name)
	}
}

// earlyTrimDue reports whether the named trim may run early at now: a run began
// more than gap ago, so two early trims are at least gap apart. A trim with no
// recorded start has no run to be early against, and its interval decides
// (gt-gg9hv.43).
func (s *diskMaintSchedule) earlyTrimDue(name string, now time.Time, gap time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := s.started[name]
	return !start.IsZero() && now.Sub(start) > gap
}

// allowLog reports whether the line key may be logged at now, and remembers
// it: the same line is said once per window, so a trim that fails on every run
// is one line an hour rather than one per run. Entries
// past the window are dropped, so the set holds only the lines it still
// suppresses.
func (s *diskMaintSchedule) allowLog(key string, now time.Time, window time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.logged == nil {
		s.logged = make(map[string]time.Time)
	}
	if last, ok := s.logged[key]; ok && now.Sub(last) < window {
		return false
	}
	for k, at := range s.logged {
		if now.Sub(at) >= window {
			delete(s.logged, k)
		}
	}
	s.logged[key] = now.Round(0)
	return true
}

// firstRefusal reports whether the patrol has yet to report the refusal key
// names, and marks it reported: a setting the patrol cannot schedule is worth
// one line, not one on every five-minute tick.
func (s *diskMaintSchedule) firstRefusal(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused[key] {
		return false
	}
	if s.refused == nil {
		s.refused = make(map[string]bool)
	}
	s.refused[key] = true
	return true
}

// diskMaintDue is the work one tick found: the targets with a cadence of their
// own that are due now, and whether the daily pass's targets are due.
type diskMaintDue struct {
	// interval is the due target names with a cadence of their own, sorted.
	interval []string
	// scheduled is every target name given a cadence, due or not: it runs on
	// that cadence and never on the daily pass.
	scheduled map[string]bool
	// daily is whether the targets without a cadence are due: the daily pass's
	// last recorded run is maintenanceCycleGap old or older (or there is none)
	// and no pass has settled since within the gap.
	daily bool
	// cacheTrim is whether the cache trim's interval is due. It runs at any
	// hour, and the daily pass does not run it.
	cacheTrim bool
}

// empty reports whether this tick has nothing to run.
func (due diskMaintDue) empty() bool {
	return !due.daily && !due.cacheTrim && len(due.interval) == 0
}

// selection returns the built targets this tick runs, sorted. A target with a
// cadence runs only when the cadence is due; the daily pass never reaches it.
func (due diskMaintDue) selection(targets map[string]diskmaint.Target) []string {
	names := make([]string, 0, len(targets))
	for name := range targets {
		if due.daily && !due.scheduled[name] {
			names = append(names, name)
		}
	}
	for _, name := range due.interval {
		if _, built := targets[name]; built {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// diskMaintenanceDue decides what this tick runs. A target with its own cadence
// is due from its own last run and ignores the daily pass; a target without one
// is due with the daily pass: when its last recorded run is maintenanceCycleGap
// old or older, or there is none, whatever the hour (gt-lkucfk).
//
// The errors are settings the patrol cannot act on — a target name it does not
// know, or a cadence it cannot schedule — and a warning that the last-run record
// is unreadable. Decoding refuses the bad settings from the config file, and
// this is the same refusal for a config built in code: the target runs nothing
// rather than quietly on a clock the town never asked for (gt-kdbzb).
func (d *Daemon) diskMaintenanceDue(now time.Time) (diskMaintDue, []error) {
	pc := d.patrol()
	due := diskMaintDue{scheduled: map[string]bool{}}
	var errs []error
	if cfg := diskMaintenanceSettings(pc); cfg != nil {
		for _, name := range slices.Sorted(maps.Keys(cfg.Targets)) {
			// A target given a cadence never runs on the daily pass, whether
			// that cadence is due or unreadable: falling back would run it on a
			// clock the town never asked for.
			if cfg.Targets[name].Interval != "" {
				due.scheduled[name] = true
			}
			every, err := cfg.Cadence(name)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if every == 0 {
				continue // no cadence: the daily pass decides
			}
			if last := d.diskMaintSchedule.lastRunAt(name); last.IsZero() || now.Sub(last) >= every {
				due.interval = append(due.interval, name)
			}
		}
	}
	// The cache trim is due from its own last run at any hour, at the full
	// interval whether that run reached a verdict or failed. A malformed
	// setting is refused and the trim runs nothing, as a target's would
	// (gt-gg9hv.24.2, gt-wkjdql).
	if every, err := diskMaintenanceCacheTrimEvery(pc); err != nil {
		errs = append(errs, err)
	} else if d.diskMaintSchedule.cacheTrimDue(now, every) {
		due.cacheTrim = true
	}
	// The settle marker is in memory, so a pass that refused whole is not
	// repeated for the gap, and a restart may run it once more. A deferred
	// apply never settles, so it stays due on the next tick.
	if !shouldRunMaintenanceCycle(now, d.diskMaintenanceSettledAt()) {
		return due, errs
	}
	// The daily pass is due by the age of its last good run, whatever the clock
	// says. A corrupt record is worth one line and leaves the pass due, as its
	// note says; the once-only dedupe is refuseDiskMaintenance's.
	dec := evaluatePatrolDue(d.config.TownRoot, diskMaintenancePatrol, d.diskMaintenanceRun.last(), now, maintenanceCycleGap)
	if dec.warn != "" {
		errs = append(errs, diskMaintWarning(dec.warn))
	}
	due.daily = dec.due
	return due, errs
}

// runDiskMaintenance is the tick: it finds the targets due and runs them off
// the loop goroutine, whether or not the town is busy: the registry target keeps itself safe with the
// polecat-image lock, and a quiet-town wait starves it (gt-pc65u7). One target
// pass runs at a time: a tick that finds one in flight starts no second, logs
// the targets it found as skipped, and leaves the due decision to a later tick.
// A tick with nothing due still reads the disks for the alerts
// (runDiskMaintenanceAlertOnlyTick).
//
// It runs on the loop goroutine and only reads the schedule: the pass writes
// it when it concludes a target, and a pass that deferred leaves that target
// due so a later tick tries again; the library seed ticks record their times.
func (d *Daemon) runDiskMaintenance() {
	// Ahead of the active check, so the report says so when the patrol is off.
	d.runLibrarySeedBlockedTick()
	d.runLibrarySeedFreshTick()
	if !d.isPatrolActive("disk_maintenance") {
		return
	}
	s := d.diskMaintenanceSeams()
	now := s.now()
	// The CI cache trim is due on its own interval whatever the town is doing, so
	// it is ticked before the targets' due decision (gt-gg9hv.57).
	d.runCICacheTrimTick()
	d.runCIEnginePruneTick()
	d.runSweepRunsPruneTick()

	due, errs := d.diskMaintenanceDue(now)
	for _, err := range errs {
		d.refuseDiskMaintenance(err)
	}

	mode, err := diskMaintenanceMode(d.patrol())
	if err != nil {
		// A mode the patrol cannot act on runs nothing, and that holds for the
		// alert-only pass a tick with nothing due runs: the refusal is reported
		// once rather than on each tick, and the schedule stands.
		d.refuseDiskMaintenance(err)
		return
	}

	if !due.cacheTrim {
		d.runCacheTrimEarlyTick(mode, now)
	}

	if due.empty() {
		d.runDiskMaintenanceAlertOnlyTick(now)
		return
	}

	if !d.diskMaintRunning.CompareAndSwap(false, true) {
		// The targets are what this tick found and are not running, so the line
		// keeps their deferral from reading as a tick that found nothing to do.
		if due.daily || len(due.interval) > 0 {
			d.logger.Printf("disk_maintenance: targets skipped: a target pass is still running")
		}
		// A due trim runs on a pass of its own. With no trim due, the alert-only
		// pass keeps a long target pass in flight from holding the alerts'
		// next reading (gt-vek8mp, gt-q5s5wy).
		if due.cacheTrim {
			d.runDiskMaintenanceTrim(mode)
			return
		}
		if d.diskMaintAlerts.alertOnlyDue(now, diskMaintBusyAlertEvery) {
			d.dispatchDiskMaintenanceAlertOnly()
		}
		return
	}
	s.dispatch(func() {
		defer d.diskMaintRunning.Store(false)
		d.diskMaintenancePass(now, mode, due)
	})
}

// librarySeedBlockedName keys the schedule's last library seed report time.
const librarySeedBlockedName = "library_seed_blocked"

// runLibrarySeedBlockedTick reports library seeding that is configured but
// cannot run, at most once per cache trim interval, patrol on or off. The tick
// reads the town's profiles on the loop goroutine and asks librarySeedBlocked,
// so a town with no cache_libraries dispatches nothing; it dispatches the
// report when the sentence is not empty or when librarySeedBlockedKey is open,
// so a block that has gone is cleared. The report runs off the loop goroutine.
//
// The profiles are the town's own read, not the pass seam: the tick runs on the
// loop goroutine before the patrol is judged, and its read decides whether this
// tick has anything to say.
func (d *Daemon) runLibrarySeedBlockedTick() {
	s := d.diskMaintenanceSeams()
	now := s.now()
	every, err := diskMaintenanceCacheTrimEvery(d.patrol())
	if err != nil {
		every, _ = diskMaintenanceCacheTrimEvery(nil) // the default; the patrol refuses the setting itself
	}
	if last := d.diskMaintSchedule.lastRunAt(librarySeedBlockedName); !last.IsZero() && now.Sub(last) < every {
		return
	}
	profiles, err := d.sandboxProfiles()
	if err != nil {
		d.cacheTrimLogf("disk_maintenance: the sandbox profiles could not be read: %v; library seeding not judged", err)
		return
	}
	mode, err := diskMaintenanceMode(d.patrol())
	if err != nil {
		mode = "invalid"
	}
	blocked := librarySeedBlocked(profiles, d.isPatrolActive("disk_maintenance"), mode)
	if blocked == "" && !d.cacheTrimNoOp.alertOpen(librarySeedBlockedKey) {
		return
	}
	d.diskMaintSchedule.record(librarySeedBlockedName, now)
	s.dispatch(func() {
		ctx, cancel := d.diskMaintenanceContext()
		defer cancel()
		d.reportLibrarySeedBlocked(ctx)
	})
}

const librarySeedFreshName = "library_seed_fresh"
const librarySeedFreshEvery = 2 * time.Minute

// runLibrarySeedFreshTick lists the versions the cache claims' modules publish
// once per librarySeedFreshEvery, so librarySeedFreshCheck makes the cache trim
// due for a listing the claim lacks. The patrol is judged before the profiles
// are read, so an inactive patrol reads nothing; a town with no seeded claim
// dispatches nothing and records no run. A profile read or mode the tick cannot
// use records the attempt and logs once per cadence.
func (d *Daemon) runLibrarySeedFreshTick() {
	s := d.diskMaintenanceSeams()
	now := s.now()
	if last := d.diskMaintSchedule.lastRunAt(librarySeedFreshName); !last.IsZero() && now.Sub(last) < librarySeedFreshEvery {
		return
	}
	if !d.isPatrolActive("disk_maintenance") {
		return
	}
	profiles, err := d.sandboxProfiles()
	if err != nil {
		d.diskMaintSchedule.record(librarySeedFreshName, now)
		d.cacheTrimLogf("disk_maintenance: the sandbox profiles could not be read: %v; library seed freshness not checked", err)
		return
	}
	mode, err := diskMaintenanceMode(d.patrol())
	if err != nil {
		// The pass's refusal names the value; this line leaves it out, so the mode is logged once.
		d.diskMaintSchedule.record(librarySeedFreshName, now)
		d.cacheTrimLogf("disk_maintenance: library seed freshness not checked: patrols.disk_maintenance.mode is not one the patrol can act on")
		return
	}
	// A block (dry run, or any mode but apply, for a profile that asks for a seed) or a trim pass in flight lists nothing.
	if librarySeedBlocked(profiles, true, mode) != "" || d.diskMaintTrimRunning.Load() {
		return
	}
	if claims, _ := librarySeedFreshClaims(profiles); len(claims) == 0 {
		return
	}
	d.diskMaintSchedule.record(librarySeedFreshName, now)
	s.dispatch(func() {
		ctx, cancel := d.diskMaintenanceContext()
		defer cancel()
		d.librarySeedFreshCheck(ctx, profiles)
	})
}

// runDiskMaintenanceAlertOnlyTick is the tick's last case: nothing due, so no
// pass this tick dispatches would read the disks. A busy town can stay busy for
// hours, and the alerts must not wait that long for a reading, so the tick
// reads them through a pass of their own (gt-gg9hv.53).
//
// The spacing is checked before the quiet guard, so a tick inside it costs no
// quiet call, and it is measured from the last application any pass made and
// from the alert-only pass's own last read, so this pass never repeats a
// reading another pass just took or one it took itself.
func (d *Daemon) runDiskMaintenanceAlertOnlyTick(now time.Time) {
	if !d.diskMaintAlerts.alertOnlyDue(now, diskMaintBusyAlertEvery) {
		return
	}
	if quiet, _ := d.maintenance().quiet(d); quiet {
		return // a quiet tick with nothing due has nothing to do
	}
	d.dispatchDiskMaintenanceAlertOnly()
}

// dispatchDiskMaintenanceAlertOnly starts the alert-only pass unless one is
// already in flight, which it leaves alone without a line of its own: a pass in
// flight is not news the tick has to say again (gt-gg9hv.53).
func (d *Daemon) dispatchDiskMaintenanceAlertOnly() {
	if !d.diskMaintAlertOnlyRunning.CompareAndSwap(false, true) {
		return // the alert-only pass is still running
	}
	d.diskMaintenanceSeams().dispatch(func() {
		defer d.diskMaintAlertOnlyRunning.Store(false)
		d.diskMaintenanceAlertOnlyPass()
	})
}

// diskMaintenanceAlertOnlyPass reads the disks and applies the alerts, and
// nothing else: it writes no schedule record, so it can neither spend the
// trim's interval nor delay a target. It waits for the alert turn like a full
// pass; a wait that runs out leaves it reading the disks alone and the alerts
// with the pass that holds the turn, a result it reports once an hour rather
// than on every pass the spacing allows. A read it made without the turn still
// spends its own spacing, because the reading is what the next tick would
// repeat (gt-gg9hv.53).
func (d *Daemon) diskMaintenanceAlertOnlyPass() {
	ctx, cancel := d.diskMaintenanceContext()
	defer cancel()
	now := d.diskMaintenanceSeams().now()
	_, read := d.readAndApplyDiskAlertsLogging(ctx, now, func(err error) {
		if d.diskMaintAlerts.allowHourlyLog(diskMaintAlertOnlyFallbackKey, now) {
			d.logAlertFallback(err)
		}
	})
	if read {
		d.diskMaintAlerts.recordAlertOnlyRead(now)
	}
}

// runDiskMaintenanceTrim is the tick's case with a target pass in flight and
// the cache trim due: the trim runs on a pass of its own, and the targets wait
// for the pass in flight to end. The trim has a guard of its own, so a target
// pass that takes minutes holds no due trim off (gt-gg9hv.48, gt-vek8mp;
// docs/guides/disk-maintenance.md).
func (d *Daemon) runDiskMaintenanceTrim(mode string) {
	if !d.diskMaintTrimRunning.CompareAndSwap(false, true) {
		return // a trim pass is still running
	}
	// The guard is handed back by the trim pass itself the moment its trim ends,
	// and here as well in case the pass never gets that far; once, so a later
	// pass's guard is never cleared by this one.
	release := sync.OnceFunc(func() { d.diskMaintTrimRunning.Store(false) })
	d.diskMaintenanceSeams().dispatch(func() {
		defer release()
		d.runCacheTrimPass(mode, release, false)
	})
}

// runCacheTrimEarlyTick is the early check a tick makes when the cache trim is
// not due: it starts a read of the disks, off the loop goroutine, and the
// sandbox disk's reading in it decides whether the trim runs now
// (gt-gg9hv.43). The tick only asks whether a read is worth making, from the
// schedule and the trim guard, so a tick inside the gap costs no disk read. A
// setting the patrol cannot act on is refused once, and runs nothing early; the
// interval trim is unaffected.
func (d *Daemon) runCacheTrimEarlyTick(mode string, now time.Time) {
	percent, err := diskMaintenanceCacheTrimEarlyPercent(d.patrol())
	if err != nil {
		d.refuseDiskMaintenance(err)
		return
	}
	if d.diskMaintTrimRunning.Load() || !d.diskMaintSchedule.earlyTrimDue(diskMaintCacheTrimName, now, cacheTrimEarlyMinGap) {
		return
	}
	if !d.diskMaintEarlyRunning.CompareAndSwap(false, true) {
		return // a read for an earlier tick is still running
	}
	d.diskMaintenanceSeams().dispatch(func() {
		defer d.diskMaintEarlyRunning.Store(false)
		d.cacheTrimEarly(mode, percent)
	})
}

// cacheTrimEarly reads the sandbox disk and runs the cache trim when the disk is
// at or over percent and the gap has passed. The trim guard is taken before the
// gap is judged again, so a run that began after the tick's read is not
// followed by a second one. A failed or absent reading runs no trim, since the
// patrol must not trim blind: it logs the failure once per gap, and the interval
// trim still runs when it is due.
func (d *Daemon) cacheTrimEarly(mode string, percent int) {
	ctx, cancel := d.diskMaintenanceContext()
	defer cancel()
	s := d.diskMaintenanceSeams()
	used, err := d.sandboxDiskUsedPct(ctx)
	if err != nil {
		if d.diskMaintSchedule.allowLog(cacheTrimEarlyReadFailedKey, s.now(), cacheTrimEarlyMinGap) {
			d.logger.Printf("disk_maintenance: cache trim early: sandbox disk read failed: %v", err)
		}
		return
	}
	if used < float64(percent) {
		return
	}
	if !d.diskMaintTrimRunning.CompareAndSwap(false, true) {
		return // a trim pass is still running
	}
	release := sync.OnceFunc(func() { d.diskMaintTrimRunning.Store(false) })
	defer release()
	if !d.diskMaintSchedule.earlyTrimDue(diskMaintCacheTrimName, s.now(), cacheTrimEarlyMinGap) {
		return
	}
	d.logger.Printf("disk_maintenance: cache trim early: sandbox disk %.0f%% >= %d%%", used, percent)
	d.runCacheTrimPass(mode, release, true)
}

// sandboxDiskUsedPct returns the sandbox disk's used share from the disks the
// patrol reads. It returns the reading's error when that reading failed, and an
// error when the reading is absent: a figure that came with an error is not a
// share.
func (d *Daemon) sandboxDiskUsedPct(ctx context.Context) (float64, error) {
	for _, r := range d.diskMaintenanceSeams().readDisks(ctx) {
		if r.Name == diskMaintDiskColima {
			return r.UsedPct, r.Err
		}
	}
	return 0, errors.New("the sandbox disk is absent from the reading")
}

// runCacheTrimPass is the trim's own pass, the one a busy tick dispatches: the
// disk readings and their alerts, and the trim, side by side. Neither holds the
// other: the trim's guard is handed back as soon as the trim ends, before the
// alerts have, so a notifier that does not answer keeps no later trim off. Its
// caller holds the trim's guard and passes the release that returns it. early
// marks a run the caller has already judged due under that guard, so the
// interval is not checked again.
func (d *Daemon) runCacheTrimPass(mode string, releaseTrim func(), early bool) {
	ctx, cancel := d.diskMaintenanceContext()
	defer cancel()
	if !early && !d.cacheTrimStillDue() {
		releaseTrim() // another pass trimmed between the tick and this run
		return
	}
	var alerts sync.WaitGroup
	alerts.Add(1)
	go func() {
		// Registered first, so it runs last: it recovers a panic that gets past the
		// Done below, which answers the caller. The pass then has no alert read.
		defer d.recoverPatrolPanic("disk_maintenance")
		defer alerts.Done()
		d.readAndApplyDiskAlerts(ctx, d.diskMaintenanceSeams().now())
	}()
	d.diskMaintenanceTrim(ctx, mode)
	releaseTrim()
	alerts.Wait()
}

// cacheTrimStillDue reads the schedule again at run time: a pass carries the
// due set its tick found, and a trim that concluded after that tick (the other
// pass's) has spent the interval, so the trim must not run a second time in it.
func (d *Daemon) cacheTrimStillDue() bool {
	every, err := diskMaintenanceCacheTrimEvery(d.patrol())
	if err != nil {
		d.refuseDiskMaintenance(err) // said once, as the tick does
		return false
	}
	return d.diskMaintSchedule.cacheTrimDue(d.diskMaintenanceSeams().now(), every)
}

// runCacheTrimInPass is the trim inside the combined pass: it tries the trim's
// single-flight guard and, when it wins, runs the trim under it. It reports
// whether this call ran the trim: one already in flight is left to finish, and
// two trim passes never overlap.
func (d *Daemon) runCacheTrimInPass(ctx context.Context, mode string) bool {
	if !d.diskMaintTrimRunning.CompareAndSwap(false, true) {
		return false
	}
	defer d.diskMaintTrimRunning.Store(false)
	if !d.cacheTrimStillDue() {
		return false
	}
	d.diskMaintenanceTrim(ctx, mode)
	return true
}

// diskMaintenanceTrim is the trim and its schedule record: the start the early
// check's gap counts from, then the conclusion at the full interval whatever
// the trim returned. A failed trim is not retried on a timer: a failed claim is
// the park's to stop, and the interval sets when the trim looks again
// (gt-o3jzx7, gt-wkjdql). The caller holds the trim's guard.
func (d *Daemon) diskMaintenanceTrim(ctx context.Context, mode string) {
	s := d.diskMaintenanceSeams()
	d.diskMaintSchedule.recordStart(diskMaintCacheTrimName, s.now())
	s.trim(ctx, mode)
	d.diskMaintSchedule.record(diskMaintCacheTrimName, s.now())
}

// diskMaintWarning is a last-run record the patrol cannot read: the pass still runs on one.
type diskMaintWarning string

func (w diskMaintWarning) Error() string { return string(w) }

// refuseDiskMaintenance reports, once rather than on every tick, a setting the
// patrol cannot act on or a last-run record it cannot read (diskMaintWarning):
// the first runs nothing and says so, and the second runs the pass, so its line
// names the reason alone.
func (d *Daemon) refuseDiskMaintenance(err error) {
	if !d.diskMaintSchedule.firstRefusal(err.Error()) {
		return
	}
	var warning diskMaintWarning
	if errors.As(err, &warning) {
		d.logger.Printf("disk_maintenance: %v", err)
	} else {
		d.logger.Printf("disk_maintenance: not running: %v", err)
	}
}

// settleDiskMaintenanceWindow records that the due pass is over, so the next
// tick does not repeat it; the once-per-gap wait is measured from here. It
// records no last run: a pass that refused whole (concludeDiskMaintenance) was
// settled without running, and gt jobs must not read it as run.
func (d *Daemon) settleDiskMaintenanceWindow(now time.Time) {
	d.diskMaintSettled.Store(now.UnixNano())
}

// recordDiskMaintenanceRun records the daily pass as a last run, so gt jobs
// reads its row as run rather than never_run (gt-27erxa).
//
// The rule, for every path: the row is written only when at least one target
// completed its work, meaning its plan was built and not refused and, in apply
// mode, its apply finished without an error (in a dry run the plan is the work).
// A target whose plan could not be built, a target whose plan refused, a target
// whose apply failed or deferred, and a pass whose every target did one of
// those record nothing, and the log says so (reportDiskMaintenanceNoRun). The
// reason is what gt jobs reads the row for: a last-run row holds a time and no
// outcome, and it is read for freshness (never_run, then overdue past the
// cadence). A refused or failed pass written into it would clear that alarm and
// hide a job that keeps failing, while an unrecorded one leaves the row never_run
// or overdue, which is the loud signal a failing job must give. The failure
// itself is in the log lines of the target.
func (d *Daemon) recordDiskMaintenanceRun(now time.Time) {
	d.recordPatrolRun(&d.diskMaintenanceRun, diskMaintenancePatrol, now)
}

// diskMaintenanceSettledAt is when the patrol last settled a due pass; the zero
// time when it has none, which reads as due.
func (d *Daemon) diskMaintenanceSettledAt() time.Time {
	if at := d.diskMaintSettled.Load(); at != 0 {
		return time.Unix(0, at)
	}
	return time.Time{}
}

// diskMaintenancePass plans the due targets and, in apply mode, applies the
// plans it just built. A target is settled by anything its run reaches a
// conclusion about — a kept plan, a refused one, a failed read — and left due
// when an apply deferred, so the next tick retries once the push holding the
// lock is done.
//
// The pass reads two clocks and keeps them apart. now is the tick's instant,
// when the due decision was taken: the policy and the alerts are read at it.
// Every instant the pass stores — the trim's next due, a target's last run,
// the pass's settle — is a clock read taken when the run it reports was
// reached, because a run that takes minutes must not shorten the wait before
// the next one (gt-ummt9). The tick's now is never stored as a conclusion.
func (d *Daemon) diskMaintenancePass(now time.Time, mode string, due diskMaintDue) {
	ctx, cancel := d.diskMaintenanceContext()
	defer cancel()
	s := d.diskMaintenanceSeams()

	// The disk alerts are an alarm rather than a change, so they are read and
	// raised before anything that can refuse the plan: a disk too full to keep
	// pruning, or a keep the patrol cannot decide, must not silence them.
	// The cache trim is independent of the targets and of the alerts: it runs
	// beside the alert application, so a notifier that takes its time holds the
	// trim off nothing and the trim holds no alert off (gt-gg9hv.48).
	var trimmed sync.WaitGroup
	if due.cacheTrim {
		trimmed.Add(1)
		go func() {
			// Registered first, so it runs last: it recovers a panic that gets past the
			// Done below, which answers the caller. The pass then has no trim.
			defer d.recoverPatrolPanic("disk_maintenance")
			defer trimmed.Done()
			d.runCacheTrimInPass(ctx, mode)
		}()
	}
	readings, ok := d.readAndApplyDiskAlerts(ctx, now)
	trimmed.Wait()
	if !ok {
		return // the pass ended before its turn; the targets stay due
	}
	// The sandbox entry is the busiest node's share: diskMaintSandboxDisk takes
	// the highest-used node of the cluster, so a cluster with several nodes hides
	// the others, and the record names no node (gt-cya9c0). It is written here,
	// once after the pass has taken its readings, not in the read seam the early
	// cache-trim tick shares.
	s.recordSandboxDiskReading(d.config.TownRoot, readings, now, d.logger.Printf)

	if !due.daily && len(due.interval) == 0 {
		return // only the cache trim was due, and it has run
	}

	keep, err := diskMaintenanceKeep(s.getenv, readings)
	if err != nil {
		d.logger.Printf("disk_maintenance: not running: %v", err)
		d.concludeDiskMaintenance(s.now(), due)
		return
	}
	targets, err := s.targets(ctx, d, mode)
	if err != nil {
		d.logger.Printf("disk_maintenance: the targets could not be built: %v", err)
		d.concludeDiskMaintenance(s.now(), due)
		return
	}
	if len(targets) == 0 {
		d.logger.Printf("disk_maintenance: no maintenance target publishes here; nothing to do")
		d.concludeDiskMaintenance(s.now(), due)
		return
	}
	for _, name := range due.interval {
		if _, built := targets[name]; built {
			continue
		}
		// A cadence set for a target this build does not produce runs nothing.
		// Saying so once keeps it from looking like a run that keeps failing,
		// and recording it means the patrol looks again per interval, not per
		// tick.
		if d.diskMaintSchedule.firstRefusal("absent:" + name) {
			d.logger.Printf("disk_maintenance: %s: this build has no such target; its interval runs nothing", name)
		}
		d.diskMaintSchedule.record(name, s.now())
	}

	apply := mode == agentconfig.DiskMaintenanceModeApply
	policy := diskmaint.Policy{Keep: keep, Apply: apply, Now: now}
	deferred := false
	results := map[diskMaintTargetResult]int{}
	for _, name := range due.selection(targets) {
		result := d.diskMaintenanceTarget(ctx, name, targets[name], policy, apply)
		results[result]++
		if result == diskMaintTargetDeferred {
			deferred = true
			continue
		}
		if due.scheduled[name] {
			d.diskMaintSchedule.record(name, s.now())
		}
	}
	if deferred {
		d.logger.Printf("disk_maintenance: apply deferred; the pass stays due for another try")
		return
	}
	if due.daily {
		// The Actions retention step runs once per daily pass, after the targets
		// have concluded. A deferred pass returns above and leaves it to the
		// retry, so a held lock never repeats the listing (gt-573420).
		d.runActionsRetention(s.now(), apply)
		concluded := s.now()
		d.settleDiskMaintenanceWindow(concluded)
		if ran := results[diskMaintTargetRan]; ran > 0 {
			d.recordDiskMaintenanceRun(concluded)
			// The row says the pass ran; the counts say how many targets did not,
			// so a target that refuses every day shows while its neighbor keeps
			// the row fresh.
			d.logger.Printf("disk_maintenance: daily pass recorded: %d ran, %d refused, %d plans could not be built, %d applies failed",
				ran, results[diskMaintTargetRefused], results[diskMaintTargetPlanFailed], results[diskMaintTargetFailed])
		} else {
			d.logger.Printf("disk_maintenance: daily pass not recorded as a run: no target completed its work (%d refused, %d plans could not be built, %d applies failed)",
				results[diskMaintTargetRefused], results[diskMaintTargetPlanFailed], results[diskMaintTargetFailed])
		}
	}
}

// concludeDiskMaintenance settles the targets due this tick without running
// them, for a pass that refused whole: a failed read concludes a run as a plan
// does, and retrying it on every tick would be a line and a build apiece.
// concluded is the instant the pass reached its refusal, and the pass's settle
// and every record it writes name that one instant.
func (d *Daemon) concludeDiskMaintenance(concluded time.Time, due diskMaintDue) {
	if due.daily {
		d.settleDiskMaintenanceWindow(concluded)
	}
	for _, name := range due.interval {
		d.diskMaintSchedule.record(name, concluded)
	}
}

// diskMaintTargetResult is how one target's turn in a pass ended.
type diskMaintTargetResult int

const (
	// diskMaintTargetRan: the plan was built and not refused and, in apply mode,
	// the apply finished without an error. It is the only result that counts as
	// the target having run (recordDiskMaintenanceRun).
	diskMaintTargetRan diskMaintTargetResult = iota
	// diskMaintTargetRefused: the plan refused, because it could not check its inputs.
	diskMaintTargetRefused
	// diskMaintTargetPlanFailed: the plan could not be built.
	diskMaintTargetPlanFailed
	// diskMaintTargetFailed: the apply returned an error.
	diskMaintTargetFailed
	// diskMaintTargetDeferred: the apply deferred; the pass stays due for a retry.
	diskMaintTargetDeferred
)

// diskMaintenanceTarget plans one target and, in apply mode, applies the plan.
// It reports how the target's turn ended.
func (d *Daemon) diskMaintenanceTarget(ctx context.Context, name string, target diskmaint.Target, policy diskmaint.Policy, apply bool) diskMaintTargetResult {
	plan, err := target.Plan(ctx, policy)
	if err != nil {
		d.logger.Printf("disk_maintenance: %s: the plan could not be built: %v", name, err)
		return diskMaintTargetPlanFailed
	}
	if plan.Refused != "" {
		// A refused plan is an alarm in both modes: it means the run could not
		// check its inputs, not that the registry was clean.
		d.logger.Printf("disk_maintenance: %s: refused: %s", name, plan.Refused)
		return diskMaintTargetRefused
	}
	if !apply {
		d.logger.Printf("disk_maintenance: %s dry_run: %d to delete, %d kept", name, len(plan.Actions), len(plan.Kept))
		return diskMaintTargetRan
	}
	result, err := target.Apply(ctx, plan)
	switch {
	case result.Deferred != "":
		d.logger.Printf("disk_maintenance: %s apply deferred: %s", name, result.Deferred)
		return diskMaintTargetDeferred
	case err != nil:
		d.logger.Printf("disk_maintenance: %s apply failed: %v (%d deleted, %d failed)", name, err, len(result.Done), len(result.Failed))
		return diskMaintTargetFailed
	default:
		d.logger.Printf("disk_maintenance: %s apply: deleted %d of %d, freed %d bytes",
			name, len(result.Done), len(plan.Actions), result.BytesFreed)
	}
	return diskMaintTargetRan
}

// diskMaintenanceContext bounds one pass and stops its reads when the daemon
// shuts down. The caller must cancel it: that is what releases the timer.
func (d *Daemon) diskMaintenanceContext() (context.Context, context.CancelFunc) {
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, diskMaintRunTimeout)
}

// diskMaintenanceKeep returns the keep count this pass plans with: the
// configured window, tightened when a disk is nearly full. A disk that could
// not be read refuses the count, because a keep decided without it would be a
// guess (disks.KeepFor); the refusal is reported and no count is applied.
func diskMaintenanceKeep(getenv func(string) string, readings []disks.Reading) (int, error) {
	base, err := diskMaintKeep(getenv)
	if err != nil {
		return 0, err
	}
	keep, err := disks.KeepFor(readings, base).Count()
	if err != nil {
		return 0, fmt.Errorf("refusing the plan: %w", err)
	}
	return keep, nil
}

// diskMaintKeep reads the keep window the registry prune uses. A value that is
// not a whole number of images is an error rather than the default, because a
// plan built on a different window would delete what the plugin keeps.
func diskMaintKeep(get func(string) string) (int, error) {
	value := get(diskMaintKeepEnv)
	if value == "" {
		return diskMaintDefaultKeep, nil
	}
	keep, err := strconv.Atoi(value)
	if err != nil || keep < 1 {
		return 0, fmt.Errorf("%s=%s is not a whole number of images to keep", diskMaintKeepEnv, value)
	}
	return keep, nil
}

// diskMaintenanceTargets builds the town's maintenance targets from the same
// settings the polecat-image plugin reads, so the patrol and the plugin agree
// on the registry, the lock and the ledger. A town that publishes nothing has
// no registry to prune and gets no target.
//
// gt maint builds this target too (maintTargets in internal/cmd/maint.go).
// internal/cmd imports this package, so the patrol cannot call it: change one
// builder and change the other.
//
// Only an apply may create the ledger directory: a dry run must leave the disk
// as it found it.
func (d *Daemon) diskMaintenanceTargets(mode string, getenv func(string) string, homeDir func() (string, error)) (map[string]diskmaint.Target, error) {
	town := d.config.TownRoot
	cfg, err := polecatimage.ConfigFromEnv(func(key string) string {
		if key == "POLECAT_IMAGE_TOWN_ROOT" {
			return town
		}
		return getenv(key)
	})
	if err != nil {
		return nil, err
	}
	if cfg.Registry == "" {
		return map[string]diskmaint.Target{}, nil
	}
	if strings.Contains(cfg.Registry, "/") {
		// The value once named the sandbox records directory, so a path here is
		// that old setting, and a URL is a scheme this reader adds itself.
		return nil, errors.New("POLECAT_IMAGE_REGISTRY is not a host:port; the registry address is host:port, and the sandbox records are POLECAT_IMAGE_SANDBOX_RECORDS")
	}
	home, err := homeDir()
	if err != nil {
		return nil, fmt.Errorf("cannot locate the colima docker socket: %w", err)
	}
	regCfg, err := d.diskMaintRegistryConfig(mode, cfg, home, getenv)
	if err != nil {
		return nil, err
	}
	return map[string]diskmaint.Target{"registry": registry.NewTarget(regCfg)}, nil
}

// diskMaintRegistryConfig is the registry target's configuration. Its in-use
// read names the cluster through the kubeconfig diskMaintKubeconfig picks and
// the context every cluster call names, so the two readers agree on which
// cluster they see.
func (d *Daemon) diskMaintRegistryConfig(mode string, cfg polecatimage.Config, home string, getenv func(string) string) (registry.Config, error) {
	town := d.config.TownRoot
	ledgerPath := filepath.Join(town, DiskMaintLedgerRelPath)
	ledgerDir := filepath.Dir(ledgerPath)
	if mode == agentconfig.DiskMaintenanceModeApply {
		if err := os.MkdirAll(ledgerDir, 0o755); err != nil {
			return registry.Config{}, fmt.Errorf("creating the maintenance ledger directory: %w", err)
		}
	}
	gate := &diskMaintPushGate{
		cfg: cfg,
		out: d.diskMaintenanceOut(),
		now: func() time.Time { return d.clk().Now() },
	}
	regCfg := registry.Config{
		Base:         agentconfig.ImageRegistryBase(cfg.Registry),
		Kubeconfig:   diskMaintKubeconfig(town, getenv),
		Context:      diskMaintSandboxContext,
		RecordsDir:   cfg.SandboxRecords,
		DockerHost:   "unix://" + filepath.Join(home, ".colima", "gt-sbx", "docker.sock"),
		Container:    diskMaintRegistryContainer,
		Keep:         diskMaintDefaultKeep,
		Installed:    diskMaintInstalled(func() string { return (&polecatimage.Run{Cfg: cfg}).InstalledCommit() }),
		PushInFlight: gate.pushInFlight,
		Lock:         gate.withLock,
		Run:          d.diskMaintRunner,
		Ledger:       diskmaint.NewLedger(ledgerPath, diskMaintLedgerMaxBytes),
	}
	if containerMode(getenv) {
		regCfg.CollectUnavailable = diskMaintCollectUnavailable
	}
	return regCfg, nil
}

// diskMaintCollectUnavailable is why the container's registry target records a
// collect as skipped: the container has no engine socket to the registry, and
// no job runs the registry's garbage collect until one is given a home.
const diskMaintCollectUnavailable = "no job runs the registry's garbage collect until one is given a home, and this container cannot reach the registry"

// diskMaintHostKubeconfig is the town's sandbox kubeconfig, relative to the
// town root: the file the host reads the sandbox cluster through. The container
// reads the file agentconfig.ContainerKubeconfigFile derives instead.
const diskMaintHostKubeconfig = ".runtime/sbx-k8s/kubeconfig"

// diskMaintKubeconfig is the kubeconfig the patrol reads the sandbox cluster
// through, under townRoot. In container mode (see containerMode) that is the
// container's derived file; anywhere else it is the host's.
func diskMaintKubeconfig(townRoot string, getenv func(string) string) string {
	if containerMode(getenv) {
		return agentconfig.ContainerKubeconfigFile(townRoot)
	}
	return filepath.Join(townRoot, filepath.FromSlash(diskMaintHostKubeconfig))
}

// diskMaintenanceOut is where the plugin lock's log lines go.
func (d *Daemon) diskMaintenanceOut() io.Writer {
	if d.logger == nil {
		return io.Discard
	}
	return d.logger.Writer()
}

// diskMaintInstalled turns a `gt version` reader into the target's installed
// commit. A build that names none is an error, so the plan refuses rather than
// keeping tags for a commit it guessed.
func diskMaintInstalled(read func() string) func() (string, error) {
	return func() (string, error) {
		commit := read()
		if commit == "" {
			return "", errors.New("gt version names no commit")
		}
		return commit, nil
	}
}

// diskMaintRunner runs one program for a maintenance target through the
// daemon's exec seam, so the unit tier never launches kubectl, docker or gt. A
// failure carries the program's last stderr line, never its whole output.
func (d *Daemon) diskMaintRunner(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: a fixed program and a target's validated refs
	cmd.Env = append(os.Environ(), env...)
	stdout, stderr, err := d.runCmd(cmd)
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %s", name, err, lastLine(string(stderr)))
	}
	return stdout, nil
}

// diskMaintPushGate answers the registry target's two questions about the
// plugin lock. A push holds that lock, so possessing it proves no push is
// writing and the garbage collect may run; without it the answer is "a push
// may be" and the collect is skipped rather than guessed. The flag is atomic
// because the apply's delete loop reads it while the lock's callback writes it.
type diskMaintPushGate struct {
	cfg  polecatimage.Config
	out  io.Writer
	now  func() time.Time
	held atomic.Bool
}

// pushInFlight reports whether a push may hold the registry; only the holder
// of the lock can answer that no push does.
func (g *diskMaintPushGate) pushInFlight() bool { return !g.held.Load() }

// withLock runs fn under the plugin lock, reporting a held lock as the
// registry's deferral so the apply leaves the registry alone and says why.
//
// held tracks the lock itself, so it falls as soon as WithLock has released
// it: a flag left set after the release would answer "no push is writing" for
// every call the pass makes afterwards, including ones where a push has since
// started.
func (g *diskMaintPushGate) withLock(ctx context.Context, fn func(context.Context) error) error {
	err := polecatimage.WithLock(ctx, g.cfg, polecatimage.WithLockOptions{Out: g.out, Now: g.now}, func(ctx context.Context) error {
		g.held.Store(true)
		// The release is the defer's, not the next line's: the flag must fall
		// even when the body fails or panics, and it must fall before
		// WithLock's own Cleanup gives the lock away.
		defer g.held.Store(false)
		return fn(ctx)
	})
	if errors.Is(err, polecatimage.ErrLockHeld) {
		return fmt.Errorf("%w: %w", registry.ErrDeferred, err)
	}
	return err
}
