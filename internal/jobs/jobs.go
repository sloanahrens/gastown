// Package jobs lists the town's maintenance jobs: every daemon step, the jobs
// the daemon runs inside one (the Dolt gc), and each node's disk reading, with
// the last completion, the outcome, the cadence, the due time and whether it is
// overdue. The list is read-only. It reads the daemon's patrol config, the
// town's and rigs' plugin definitions, last-run record, maintenance state,
// update history, node disk record, disk maintenance ledger and run ledger, and
// it writes nothing, contacts no running daemon and runs no bd.
package jobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/jobledger"
	"github.com/steveyegge/gastown/internal/plugin"
)

// State is where a job stands against its cadence.
type State string

const (
	// StateNeverRun: the job has a cadence but no last-run entry.
	StateNeverRun State = "never_run"
	// StateOverdue: the time since the last run is past the cadence plus its grace.
	StateOverdue State = "overdue"
	// StateOK: the last run is within the cadence plus its grace.
	StateOK State = "ok"
	// StateNoCadence: nothing is due, because the job has no interval. It is
	// shown amber, never green.
	StateNoCadence State = "no_cadence"
	// StateOff: nothing is due, because the daemon would not run the job (see
	// stepOff). The row keeps its last run.
	StateOff State = "off"
	// StateUnknown: the job's inputs cannot be read, the last-run record is
	// unreadable or corrupt, or its interval is not a Go duration. It is an
	// error row, never ok.
	StateUnknown State = "unknown"
)

// Outcome is how a job's last run ended. The empty outcome means no run is
// recorded, so nothing says how it ended.
type Outcome string

const (
	// OutcomeOK: the run finished its work.
	OutcomeOK Outcome = "ok"
	// OutcomeFailed: the run stopped with an error, or its source cannot be read.
	OutcomeFailed Outcome = "failed"
	// OutcomeRefused: the run declined to act, as its guard requires.
	OutcomeRefused Outcome = "refused"
	// OutcomeDeferred: the run found its window busy and left the work for later.
	OutcomeDeferred Outcome = "deferred"
)

// minGrace is the least slack an overdue check allows past the cadence.
const minGrace = 10 * time.Minute

// Job is one maintenance job as the list shows it.
type Job struct {
	Name   string `json:"name"`
	Family string `json:"family,omitempty"`
	// About is the one sentence the dashboard shows on hover: what the job does,
	// empty for a name the table does not know.
	About string `json:"about,omitempty"`
	// Kind is the daemon step kind the job belongs to: a job that runs inside a
	// patrol, like the Dolt gc, carries that patrol's kind.
	Kind config.DaemonStepKind `json:"kind,omitempty"`
	// LastRun is the job's last completion, nil when none is recorded or the
	// job's own reader cannot read it.
	LastRun *time.Time `json:"last_run,omitempty"`
	// Cadence is the interval from the daemon's patrol config, zero when the
	// job has none. JSON omits it: it is a Go duration, and no reader of the
	// array reads it.
	Cadence time.Duration `json:"-"`
	// Due is when the job is next due: the newest run's own next-due time when
	// the ledger recorded one, else LastRun plus the cadence, the newest run's
	// own duration and the grace. Nil when nothing says when the job is due.
	Due   *time.Time `json:"due,omitempty"`
	State State      `json:"state"`
	// Outcome is how the last run ended, empty when no run is recorded or the
	// row's reader has no outcome for it.
	Outcome Outcome `json:"outcome,omitempty"`
	// Error is the text of a definition the row could not read, empty when its
	// inputs were read. A row with an error reads unknown and failed.
	Error string `json:"error,omitempty"`
	// Stats are the row's headline numbers, keyed by the name the dashboard
	// reads (duration_ms, databases, reclaimed_bytes): the row's own reader's,
	// with the newest ledger run's laid over them. Nil when neither has any.
	Stats map[string]int64 `json:"stats,omitempty"`
	// Runs are the job's newest runs from the run ledger, oldest first, at most
	// ledgerRunCap. Nil when the ledger holds none.
	Runs []jobledger.Run `json:"runs,omitempty"`
	// Source names the config the cadence was read from, empty when the
	// cadence is not read from a config file.
	Source string `json:"source,omitempty"`
	// off is set when the daemon would not run the step (see stepOff): nothing
	// is due, so the row reads off with no due time. It is not printed.
	off bool
}

// Options are the list's inputs that do not come from the town root.
type Options struct {
	// Getenv answers the environment the list reads: whether it describes the
	// container daemon (daemon.ContainerModeFromEnv). Nil reads os.Getenv.
	Getenv func(string) string
	// StartedAt is the daemon's start time; nil reads the daemon's state file.
	StartedAt func(townRoot string) time.Time
	// diskmaintFS is the filesystem the disk maintenance ledger is read
	// through, rooted at the town root. A nil field reads the town root itself;
	// a test hands it an fstest.MapFS, which cannot be written.
	diskmaintFS fs.FS
	// pluginReadDir lists a plugin directory; nil reads os.ReadDir. A test
	// injects one that fails on a path so an unlistable directory needs no
	// chmod.
	pluginReadDir func(string) ([]os.DirEntry, error)
}

// diskmaintLedgerFS returns the filesystem the disk maintenance ledger is read
// through: the caller's when it named one, else the town root's.
func (o Options) diskmaintLedgerFS(townRoot string) fs.FS {
	if o.diskmaintFS != nil {
		return o.diskmaintFS
	}
	return os.DirFS(townRoot)
}

// daemonStart is the daemon's start time: the seam, else the state file or zero.
func (o Options) daemonStart(townRoot string) time.Time {
	if o.StartedAt != nil {
		return o.StartedAt(townRoot)
	}
	if st, err := daemon.LoadState(townRoot); err == nil {
		return st.StartedAt
	}
	return time.Time{}
}

// List returns one Job per daemon step in config.DaemonSteps except the retired
// refinery, main_branch_test, rebuild_hm, rebuild_om and town_state_backup, then the Dolt gc row
// when the daemon has recorded one, one per node in the node disk record, one per target in the
// disk maintenance ledger, and the registry prune's row once the run ledger
// holds one of its runs, all judged at now. A row named in the run ledger takes
// its newest run's outcome, stats and time and its recent runs from there. An
// unreadable patrol config is an error, because no cadence can be trusted, as is
// an empty town root. An unreadable last-run record, update history, maintenance
// state, node disk record, disk maintenance ledger or run ledger is not: its
// rows come back as StateUnknown. A patrol config that parses as JSON but that
// the daemon cannot decode (an undeclared key, say) is not an error: it adds one
// failed patrol_config row, and no step reads off from it. An unparseable
// cooldown duration or a plugin.md that cannot be loaded on a plugin, an
// unreadable rigs registry or an unlistable plugins directory is not an error
// either: it adds a failed row (the plugin's own row, rigs_config or
// plugins:<dir>) with its error text, and every other row is listed as usual.
func List(townRoot string, opts Options, now time.Time) ([]Job, error) {
	return list(townRoot, opts, config.DaemonSteps(), now)
}

// retiredStepName is the retired refinery patrol, which the list leaves out.
const retiredStepName = "refinery"

// retiredMainBranchStepName is the retired main_branch_test patrol, which the list leaves out.
const retiredMainBranchStepName = "main_branch_test"

// retiredRebuildHMStepName is the retired rebuild_hm patrol, which the list leaves out.
const retiredRebuildHMStepName = "rebuild_hm"

// retiredRebuildOMStepName is the retired rebuild_om patrol, which the list leaves out.
const retiredRebuildOMStepName = "rebuild_om"

// calendarCadences are the cadences of the patrols that decide by the calendar.
var calendarCadences = map[string]time.Duration{
	"image_pin_layers":      daemon.ImagePinLayersInterval,
	"rework_numbers":        daemon.ReworkNumbersInterval,
	"scheduled_maintenance": daemon.ScheduledMaintenanceInterval,
}

// list is List over the given steps, so a test can name its own.
func list(townRoot string, opts Options, steps []config.DaemonStep, now time.Time) ([]Job, error) {
	cadences, source, err := readCadences(townRoot)
	if err != nil {
		return nil, err
	}
	cfg, cfgErr := daemon.ReadPatrolConfig(townRoot)
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	container := daemon.ContainerModeFromEnv(getenv)
	pluginCads, pluginProblems := readPluginCadences(townRoot, opts.pluginReadDir, cfg, container)
	start := opts.daemonStart(townRoot)
	runs, runErr := readLastRuns(townRoot)
	history, historyErr := updateHistory(townRoot)

	jobs := make([]Job, 0, len(steps))
	for _, s := range steps {
		// The nightly town-state backup is the duty:town_state row, so the
		// periodic town_state_backup patrol never gets a row of its own, whether
		// or not its config block is set.
		if slices.Contains([]string{retiredStepName, retiredMainBranchStepName, retiredRebuildHMStepName, retiredRebuildOMStepName, "town_state_backup"}, s.Name) {
			continue
		}
		off := patrolOff(cadences, s.Name)
		// A config nobody could decode turns no step off: each reads off by its
		// own entry alone, and the patrol_config row says why.
		if cfgErr == nil {
			off = off || stepOff(cfg, s, container)
		}
		j := Job{Name: s.Name, Kind: s.Kind, Source: source, off: off}
		cadence, cadErr := cadenceOf(cadences, s.Name)
		// A patrol config entry for the name wins; otherwise a cooldown
		// plugin's gate duration plus script timeout sets the cadence.
		if _, inConfig := cadences[s.Name]; !inConfig {
			if pc, ok := pluginCads[s.Name]; ok {
				cadence, cadErr = pc.duration, pc.err != nil
				if pc.err != nil {
					j.Error = pc.err.Error()
					j.Outcome = OutcomeFailed
				}
			}
		}
		j.Cadence = cadence
		if s.Name == "cluster_drift" && cadence == 0 && !cadErr {
			// The drift patrol's cadence is a constant in the daemon, not a
			// config key: the list reads that constant, so a patrol that
			// stopped running reads overdue rather than no_cadence.
			j.Cadence = daemon.ClusterDriftInterval
		}
		if c, ok := calendarCadences[s.Name]; ok && cadence == 0 && !cadErr {
			// A calendar patrol with no interval in config reads the constant.
			j.Cadence = c
		}
		if d, ok := daemon.PatrolDefaultInterval(s.Name); ok && cadence == 0 && !cadErr {
			// A self-timed patrol with no interval in config reads its code
			// default, so its row judges the runs it records.
			j.Cadence = d
		}
		if s.Name == updateJobName {
			// The update patrol records its runs in history.jsonl, so that
			// file, not the daemon's last-run record, says when it last ran.
			j.Cadence = nightlyCadence
			j.Source = ""
			j.State = applyUpdateRun(&j, history, historyErr, now)
		} else {
			if at, ok := runs[s.Name]; runErr == nil && ok && !at.IsZero() {
				j.LastRun = &at
			}
			j.State = stateOf(j, runErr != nil, cadErr, now)
		}
		jobs = append(jobs, j)
	}
	if cfgErr != nil {
		jobs = append(jobs, Job{Name: patrolConfigRow, Kind: config.DaemonStepPatrol, Source: source, State: StateUnknown, Outcome: OutcomeFailed})
	}
	for _, p := range pluginProblems {
		jobs = append(jobs, Job{Name: p.name, Kind: config.DaemonStepPatrol, Source: p.source, State: StateUnknown, Outcome: OutcomeFailed, Error: p.err})
	}
	jobs = append(jobs, doltGCRows(townRoot, now)...)
	jobs = append(jobs, dutyRows(townRoot, now)...)
	jobs = foldNightlyBackups(jobs)
	jobs = append(jobs, doltArchiveRows(townRoot, now)...)
	jobs = append(jobs, nodeDiskRows(townRoot, now)...)
	jobs = append(jobs, diskmaintRows(opts.diskmaintLedgerFS(townRoot), now)...)
	jobs = append(jobs, registryPruneRows(townRoot, now)...)
	if jobs, err = withLedger(townRoot, jobs, now); err != nil {
		return nil, err
	}
	for i := range jobs {
		jobs[i].Family = familyOf(jobs[i].Name)
		jobs[i].About = aboutOf(jobs[i].Name)
		jobs[i] = quietAfterStart(jobs[i], start, now)
	}
	return jobs, nil
}

// ledgerRunCap is how many of a job's runs the list carries.
const ledgerRunCap = 5

// withLedger fills the rows from the town's run ledger. A row the ledger names
// takes its newest run's outcome, stats and time, the run's own next-due time
// when it recorded one, and its newest runs. The ledger is read once per row, so
// a ledger file that cannot be read marks the row whose read failed unknown.
func withLedger(townRoot string, rows []Job, now time.Time) ([]Job, error) {
	ledger, err := jobledger.NewLedger(townRoot)
	if err != nil {
		// The only town root the ledger refuses is the empty one, which no
		// town supplies: a caller error, not a row no reader can vouch for.
		return nil, err
	}
	for i := range rows {
		rows[i] = ledgerRow(rows[i], ledger, now)
	}
	return rows, nil
}

// ledgerRow applies the ledger to one row. A read error marks the row unknown.
// A job with no run keeps the state its own reader gave it and gains a computed
// due time. A run's own next-due time becomes the row's due time and judges the
// job in place of its cadence, except a row its own reader left unknown: a run
// cannot repair that. A failed outcome from either source stays failed, and the
// run's stats join the reader's rather than replace them.
func ledgerRow(j Job, ledger *jobledger.Ledger, now time.Time) Job {
	runs, err := ledger.Tail(j.Name, ledgerRunCap)
	if err != nil {
		j.State = StateUnknown
		return j
	}
	if len(runs) == 0 {
		if !j.off {
			j.Due = dueOf(j)
		}
		return j
	}
	// Tail returns the runs oldest first, so the newest is the last.
	newest := runs[len(runs)-1]
	j.Runs = runs
	if at := runTime(newest); at != nil {
		j.LastRun = at
	}
	if j.Outcome != OutcomeFailed {
		// A row whose own reader reported a failure keeps it: a clean run in
		// the ledger does not repair an input the reader could not read.
		j.Outcome = ledgerOutcome(newest.Outcome)
	}
	j.Stats = mergeStats(j.Stats, newest.Stats)
	if j.off {
		// The patrol is turned off in its config, so nothing is due whatever
		// the run recorded; the run still supplies the last run and its outcome.
		j.Due = nil
		if j.State != StateUnknown {
			j.State = StateOff
		}
		return j
	}
	if newest.NextDue != nil {
		due := *newest.NextDue
		j.Due = &due
		if j.State != StateUnknown {
			j.State = stateAtDue(due, now)
		}
		return j
	}
	j.Due = dueOf(j)
	if j.Cadence > 0 && j.State != StateUnknown {
		// The run replaced the time the row was judged on, so judge it again;
		// a cadence that could not be read left the row unknown, and a run with
		// no next-due time cannot repair that.
		j.State = stateOf(j, false, false, now)
	}
	return j
}

// mergeStats returns the row's stats with the run's figures laid over them: a
// key the run recorded wins, and a key only the row's reader has stays.
func mergeStats(row, run map[string]int64) map[string]int64 {
	if len(run) == 0 {
		return row
	}
	out := maps.Clone(row)
	if out == nil {
		out = make(map[string]int64, len(run))
	}
	maps.Copy(out, run)
	return out
}

// runTime is when a run finished, else when it started: nil when it recorded
// neither.
func runTime(r jobledger.Run) *time.Time {
	at := r.EndedAt
	if at.IsZero() {
		at = r.StartedAt
	}
	if at.IsZero() {
		return nil
	}
	return &at
}

// ledgerOutcome maps a run's outcome to the row's. The empty string is a run
// that recorded no outcome; any other string this list does not know is
// failed, because a run whose outcome cannot be read did not succeed.
func ledgerOutcome(s string) Outcome {
	switch Outcome(s) {
	case OutcomeOK, OutcomeFailed, OutcomeRefused, OutcomeDeferred:
		return Outcome(s)
	case "":
		return ""
	}
	return OutcomeFailed
}

// graceOf is the slack an overdue check allows past the cadence.
func graceOf(cadence time.Duration) time.Duration {
	return max(cadence/4, minGrace)
}

// Grace is graceOf for the daemon's job-overdue collector, which cannot import
// this package to call it.
func Grace(cadence time.Duration) time.Duration {
	return graceOf(cadence)
}

// statsDuration is the run duration a stats map records: its duration_ms stat,
// or zero when it records none or a value that is not positive.
func statsDuration(stats map[string]int64) time.Duration {
	ms := stats["duration_ms"]
	if ms <= 0 {
		return 0
	}
	return time.Duration(ms) * time.Millisecond
}

// runAllowance is the extra time a row earns on top of its cadence: the longest
// duration among its own stat and its newest runs, capped at one cadence so an
// absurd duration cannot hold the job out of overdue for ever. Taking the
// longest, not the newest, stops a short run reporting a job overdue while a
// long earlier run's next cycle may still be going.
func runAllowance(j Job) time.Duration {
	longest := statsDuration(j.Stats)
	for _, r := range j.Runs {
		longest = max(longest, statsDuration(r.Stats))
	}
	return min(longest, j.Cadence)
}

// dueOf is when a row is due by its cadence: its last run plus the cadence,
// the newest run's allowance and the grace. Nil when the row has no last run
// or no cadence.
func dueOf(j Job) *time.Time {
	if j.LastRun == nil || j.Cadence <= 0 {
		return nil
	}
	due := j.LastRun.Add(j.Cadence + runAllowance(j) + graceOf(j.Cadence))
	return &due
}

// stateAtDue judges a job by a due time it recorded itself: ok until that time
// passes, overdue after it.
func stateAtDue(due, now time.Time) State {
	if now.After(due) {
		return StateOverdue
	}
	return StateOK
}

// doltGCName is the job list's row for the Dolt gc, which runs inside the
// scheduled_maintenance patrol (internal/daemon/maintenance_gc.go).
const doltGCName = "dolt_gc"

// doltGCRows returns the dolt_gc row, or none when the daemon has written no
// maintenance state: with no state file no gc is recorded. A state file that
// exists but cannot be read is a failed row, never a clean one. The row's last
// run is the newest gc across databases and its stat the total reclaimed. A
// total of zero leaves the stat out, whether no gc measured a figure or the
// measured figures net to zero, so a measured zero and no figure look alike.
func doltGCRows(townRoot string, now time.Time) []Job {
	lastGC, reclaimed, err := daemon.ReadMaintenanceGC(townRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	j := Job{
		Name:    doltGCName,
		Kind:    config.DaemonStepPatrol,
		Cadence: daemon.MaintenanceGCCadence,
	}
	if err != nil {
		j.Outcome = OutcomeFailed
		j.State = StateUnknown
		return []Job{j}
	}
	if !lastGC.IsZero() {
		j.LastRun = &lastGC
		j.Outcome = OutcomeOK
	}
	if reclaimed != 0 {
		j.Stats = map[string]int64{"reclaimed_bytes": reclaimed}
	}
	j.State = stateOf(j, false, false, now)
	return []Job{j}
}

// stateOf judges one job against the same allowance dueOf computes with: the
// cadence, the newest run's allowance and the grace. An unreadable last-run
// record or an unreadable interval makes the row unknown before anything else
// is tried, so a broken input never shows as a clean state.
func stateOf(j Job, runsUnreadable, cadenceUnreadable bool, now time.Time) State {
	switch {
	case runsUnreadable, cadenceUnreadable:
		return StateUnknown
	case j.off:
		// A patrol turned off in its config has nothing due, however long ago
		// it last ran: the row reads off and keeps that run.
		return StateOff
	case j.Cadence == 0:
		return StateNoCadence
	case j.LastRun == nil:
		return StateNeverRun
	}
	grace := graceOf(j.Cadence)
	if now.Sub(*j.LastRun) > j.Cadence+runAllowance(j)+grace {
		return StateOverdue
	}
	return StateOK
}

// quietAfterStart reads an overdue row ok when the shared ticker rule quiets it.
func quietAfterStart(j Job, start, now time.Time) Job {
	if j.State == StateOverdue && j.LastRun != nil &&
		daemon.TickerQuietAfterStart(j.Name, *j.LastRun, j.Outcome == OutcomeFailed, j.Cadence, graceOf(j.Cadence), start, now) {
		j.State = StateOK
	}
	return j
}

// cadenceEntry is one patrol's entry in the patrol config: its interval as
// the file wrote it, its enabled flag, or bad when the entry does not parse or
// its enabled value is not a JSON boolean.
type cadenceEntry struct {
	interval *string
	// enabled is the entry's enabled value: nil when the entry writes no
	// enabled key, which the daemon reads as on.
	enabled *bool
	bad     bool
}

// parseEnabled reads a patrol entry's enabled value. No value at all means the
// entry writes no enabled key: nil, which the daemon reads as on. true or false
// is that boolean. Any other JSON value, null included, is not a boolean and
// reports the value as unreadable.
func parseEnabled(raw json.RawMessage) (*bool, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	var on *bool
	if err := json.Unmarshal(raw, &on); err != nil || on == nil {
		return nil, false
	}
	return on, true
}

// patrolOff reports whether a patrol's entry turns it off: an enabled key that
// says false. An entry with no enabled key, one that says true, or a bad entry
// is not off here; a bad entry's row reads unknown.
func patrolOff(cadences map[string]cadenceEntry, name string) bool {
	e, ok := cadences[name]
	return ok && e.enabled != nil && !*e.enabled
}

// stepOff reports whether the daemon would not run a step: an opt-in patrol
// with no block, or a patrol its config turns off. A name container_off lists
// is off only in container mode, the daemon's offInContainer rule: the launchd
// daemon runs it.
func stepOff(cfg *daemon.DaemonPatrolConfig, s config.DaemonStep, container bool) bool {
	if s.Kind == config.DaemonStepPatrol && !daemon.IsPatrolEnabled(cfg, s.Name) {
		return true
	}
	return container && slices.Contains(cfg.ContainerOff(), s.Name)
}

// diskMaintenanceName is the patrol whose interval may be the word
// config.DiskMaintenanceIntervalDaily: the daemon reads that word only for this
// patrol, and parses every other patrol's interval as a Go duration.
const diskMaintenanceName = "disk_maintenance"

// cadenceOf returns a name's cadence. An entry with no interval, or with an
// interval of zero, has cadence zero. The disk_maintenance patrol's interval
// may be the word config.DiskMaintenanceIntervalDaily, which the daemon reads
// as a day, so it is 24h here. Any other interval that is not a Go duration, or
// is negative, reports unreadable; the daily word on any other patrol is one of
// those, because the daemon parses that patrol's interval as a duration.
func cadenceOf(cadences map[string]cadenceEntry, name string) (time.Duration, bool) {
	e, ok := cadences[name]
	switch {
	case !ok:
		return 0, false
	case e.bad:
		return 0, true
	case e.interval == nil || *e.interval == "":
		return 0, false
	case name == diskMaintenanceName && *e.interval == config.DiskMaintenanceIntervalDaily:
		return 24 * time.Hour, false
	}
	d, err := time.ParseDuration(*e.interval)
	if err != nil || d < 0 {
		return 0, true
	}
	return d, false
}

// readCadences reads the daemon's patrol table, each patrol's raw entry by
// name, through config.CheckJSONFileParses so the two-file section rule
// applies. source names the file it came from, empty when the town has no
// patrol config. A patrol config that does not parse is an error.
func readCadences(townRoot string) (cadences map[string]cadenceEntry, source string, err error) {
	path := config.DaemonPatrolConfigPath(townRoot)
	// A map target declares every key, so the read takes the patrol table
	// without caring which keys a patrol's typed config has.
	var doc map[string]json.RawMessage
	if err := config.CheckJSONFileParses(path, &doc); err != nil {
		return nil, "", fmt.Errorf("read daemon patrol config: %w", err)
	}
	if doc == nil {
		return nil, "", nil
	}
	source = config.SourcePathRel(townRoot, path)

	var patrols map[string]json.RawMessage
	if raw, ok := doc["patrols"]; ok {
		if err := json.Unmarshal(raw, &patrols); err != nil {
			return nil, source, fmt.Errorf("read daemon patrol config %s: patrols is not an object: %w", source, err)
		}
	}
	cadences = make(map[string]cadenceEntry, len(patrols))
	for name, raw := range patrols {
		var entry struct {
			Interval *string         `json:"interval"`
			Enabled  json.RawMessage `json:"enabled"`
		}
		// A null entry decodes to the zero entry with no error: JSON null
		// leaves a struct untouched. It has no interval and no enabled key,
		// which is how the daemon reads it, so its row reads no_cadence. A
		// string or other non-object entry fails to decode, so the entry is
		// bad and its row reads unknown.
		if err := json.Unmarshal(raw, &entry); err != nil {
			cadences[name] = cadenceEntry{bad: true}
			continue
		}
		enabled, ok := parseEnabled(entry.Enabled)
		if !ok {
			// An enabled value that is not a JSON boolean leaves the row's
			// on/off state unreadable, so the entry is bad and its row unknown.
			cadences[name] = cadenceEntry{bad: true}
			continue
		}
		cadences[name] = cadenceEntry{interval: entry.Interval, enabled: enabled}
	}
	return cadences, source, nil
}

// rigsConfigRow names the row for a rigs registry the list cannot read.
const rigsConfigRow = "rigs_config"

// pluginProblem is one definition the list could not read, shown as its own
// unknown failed row beside the steps.
type pluginProblem struct {
	name   string
	source string
	err    string
}

// pluginCadence is a cooldown plugin's cadence: its gate duration plus its
// script timeout, because the daemon records the run when it ends. err is set
// when the duration does not parse or is negative, or when the plugin has
// nothing the daemon can run, so the row reads unknown and failed with that
// text.
type pluginCadence struct {
	duration time.Duration
	err      error
}

// readPluginCadences reads every cooldown plugin the scanner finds under the
// town and the rigs in its registry. A step with no plugin.md or another gate
// type has no entry, and so does a runnable zero-duration plugin; an
// unparseable or negative duration is that plugin's error. A loaded cooldown
// plugin the daemon has nothing to run is that error too, unless container
// mode turns the plugin off. A plugin.md the scanner could not load is that
// step's error, keyed by its directory name. A rigs registry or plugins
// directory that cannot be read is its own problem, and the plugins it would
// hold are not read.
func readPluginCadences(townRoot string, readDir func(string) ([]os.DirEntry, error), cfg *daemon.DaemonPatrolConfig, container bool) (map[string]pluginCadence, []pluginProblem) {
	var problems []pluginProblem
	rigsPath := constants.MayorRigsPath(townRoot)
	rigs, err := config.LoadRigsConfigOrEmpty(rigsPath)
	var rigNames []string
	if err != nil {
		problems = append(problems, pluginProblem{
			name:   rigsConfigRow,
			source: config.SourcePathRel(townRoot, rigsPath),
			err:    fmt.Sprintf("read rigs config: %v", err),
		})
	} else {
		rigNames = slices.Sorted(maps.Keys(rigs.Rigs))
	}
	scanner := plugin.NewScanner(townRoot, rigNames)
	scanner.ReadDir = readDir
	plugins, unlisted, failed := scanner.DiscoverAllWithErrors()
	for _, u := range unlisted {
		rel, err := filepath.Rel(townRoot, u.Dir)
		if err != nil {
			rel = u.Dir
		}
		problems = append(problems, pluginProblem{
			name: "plugins:" + filepath.ToSlash(rel),
			err:  u.Err.Error(),
		})
	}
	loaded := make(map[string]bool, len(plugins))
	out := make(map[string]pluginCadence, len(plugins))
	for _, p := range plugins {
		loaded[p.Name] = true
		if p.Gate == nil || p.Gate.Type != plugin.GateCooldown {
			continue
		}
		d, err := time.ParseDuration(p.Gate.Duration)
		if err != nil {
			out[p.Name] = pluginCadence{err: fmt.Errorf("plugin %s: gate duration %q: %w", p.Name, p.Gate.Duration, err)}
			continue
		}
		if d < 0 {
			out[p.Name] = pluginCadence{err: fmt.Errorf("plugin %s: gate duration %q is negative", p.Name, p.Gate.Duration)}
			continue
		}
		if !p.Runnable() && !(container && slices.Contains(cfg.ContainerOff(), p.Name)) {
			out[p.Name] = pluginCadence{err: fmt.Errorf("plugin %s: not runnable: the daemon has nothing to run", p.Name)}
			continue
		}
		if d == 0 {
			continue
		}
		timeout := plugin.DefaultScriptTimeout
		if p.Execution != nil && p.Execution.Timeout != "" {
			if t, err := time.ParseDuration(p.Execution.Timeout); err == nil && t > 0 {
				timeout = t
			}
		}
		out[p.Name] = pluginCadence{duration: d + timeout}
	}
	for _, f := range failed {
		if name := filepath.Base(f.Dir); !loaded[name] {
			out[name] = pluginCadence{err: f.Err}
		}
	}
	return out, problems
}

// readLastRuns reads the daemon's last-run record. A missing record is no
// record, as the daemon reads it, so every cadenced job is never_run. An
// unreadable or corrupt record is returned as an error for the caller to mark.
func readLastRuns(townRoot string) (map[string]time.Time, error) {
	runs, err := daemon.ReadPatrolLastRuns(townRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return runs, err
}
