package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/doltbackup"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/exectax"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/hoststat"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landings"
	"github.com/steveyegge/gastown/internal/landworker"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/slot"
	"github.com/steveyegge/gastown/internal/townconfig"
	"github.com/steveyegge/gastown/internal/townhealth"
)

// townHealthTimeout bounds one health computation; each bd read inside it
// has its own shorter bound.
const (
	townHealthTimeout   = 2 * time.Minute
	townHealthBDTimeout = 30 * time.Second
	// execTaxProbeTimeout bounds the probe's ten execs, so a hung exec is
	// an UNKNOWN field rather than a heartbeat that never finishes.
	execTaxProbeTimeout = 30 * time.Second
)

// writeTownHealth is the heartbeat's last step (gt-s3rec.2): it computes the
// town health report from the daemon's own records and live probes and
// writes it to the one health file gt status --line reads. It runs under the
// e-stop too: health is upkeep, and an e-stopped town still wants its line.
func (d *Daemon) writeTownHealth() {
	op := d.loadOperationalConfig()
	th, stale, err := op.GetHealthSettings().Resolve()
	if err != nil {
		// The config field reports the broken block; the computation still
		// runs on the defaults rather than leaving the file to go stale.
		th, stale = townhealth.DefaultThresholds(), townhealth.DefaultStaleAfter
	}
	// The patrol's own death threshold, so the health line calls a seat dead
	// at the count the patrol acts on (gt-4rxdi).
	th.DeadSamples = PatrolScanDeadSamples(d.patrol())
	src := &healthSources{d: d, evidence: th.SeatEvidence}
	if d.townHealthSources != nil {
		d.townHealthSources(src)
	}
	// The transition notice compares against the report the last tick left
	// on disk, so it is read before this tick replaces it.
	prevReport := d.previousHealth()
	ctx, cancel := context.WithTimeout(context.Background(), townHealthTimeout)
	defer cancel()
	r := townhealth.Compute(ctx, src.inputs(d.clk().Now(), th, d.lastTownHealth))
	// One line per change of the exec-tax verdict, not one per beat: the
	// tax is a property of the daemon's context, and a daemon that has it
	// is restarted, not repeated (gt-2ycne.1).
	prev, now := execTaxState(d.lastTownHealth, th), execTaxState(&r, th)
	if line := exectax.Transition(prev, now); line != "" {
		d.logger.Println(line)
	}
	d.lastTownHealth = &r
	if err := townhealth.Write(d.config.TownRoot, r); err != nil {
		d.logger.Printf("townhealth: writing %s: %v", townhealth.Path(d.config.TownRoot), err)
		return
	}
	line := townhealth.Line(r, r.At, stale)
	d.logger.Printf("townhealth: %s", line)
	d.notifyHealthTransition(prevReport, r, line)
}

// healthSources answers townhealth's sources from the daemon's records and
// clients. Each probe is a field so tests replace the ones that reach
// outside the town directory.
type healthSources struct {
	d *Daemon
	// evidence is how fresh a seat's liveness sample must be for the seat
	// to be judged.
	evidence time.Duration
	now      time.Time

	ping    func() (time.Duration, error)
	execTax func(ctx context.Context) (time.Duration, error)
	// load1 reads the host's one-minute load average and core count, which
	// corroborate a slow exec probe (gt-v50sn); nil reads the host.
	load1      func(context.Context) (townhealth.HostLoad, error)
	backupRoot func() (string, error)
	slots      func() (slot.Report, error)
	dispatch   func() (townhealth.DispatchRecord, error)
	// landingInfra reads the landing_infra probe's last observation; nil
	// reads the daemon's own state.
	landingInfra func() townhealth.LandingInfraReport
	// behind counts the commits between a rig's last promoted commit and its
	// green main; nil reads the rig's repository.
	behind func(rigName, promoted, green string) (int, error)
	// sweepState reads one rig's tier sweep record; nil reads the town root's
	// (gt-1q2qhb).
	sweepState func(rig string) (tierSweepState, error)
	// sweepRigs lists the rigs a tier sweep cycle covers; nil reads the
	// daemon's patrol setting and known rigs (gt-zme5gu).
	sweepRigs func() []string
}

// sweptRigs is the rigs the tier sweep covers: the field when set, otherwise
// the daemon's patrol setting. A stopped patrol, or no daemon, sweeps nothing.
func (s *healthSources) sweptRigs() []string {
	if s.sweepRigs != nil {
		return s.sweepRigs()
	}
	if s.d == nil || !s.d.isPatrolActive("tier_sweep") {
		return nil
	}
	return tierSweepRigs(s.d.patrol(), s.d.getKnownRigs())
}

// Sweep reports the town-wide tier sweep as one record over every swept rig
// (gt-zme5gu): the records merge, so one red rig reddens the town and one
// unread rig makes it unknown, which is never green. No swept rig is unknown
// too, not a known zero.
func (s *healthSources) Sweep() (townhealth.SweepRecord, error) {
	rigs := s.sweptRigs()
	recs := make([]townhealth.SweepRecord, 0, len(rigs))
	for _, rig := range rigs {
		recs = append(recs, sweepRecordOf(s.readSweepState(rig)))
	}
	return combineSweepRecords(recs), nil
}

// readSweepState reads one rig's tier sweep record through the field when one
// is set, and otherwise from the town root (gt-1q2qhb).
func (s *healthSources) readSweepState(rig string) (tierSweepState, error) {
	if s.sweepState != nil {
		return s.sweepState(rig)
	}
	return readTierSweepState(s.townRoot(), rig)
}

// sweepRecordOf turns one rig's tier sweep state into the townhealth
// evaluator's record. An unread record is unknown, which is never green;
// otherwise it carries the red cycle count and the time of the last fully
// green cycle (gt-ffs6cx).
func sweepRecordOf(st tierSweepState, err error) townhealth.SweepRecord {
	if err != nil {
		return townhealth.SweepRecord{}
	}
	return townhealth.SweepRecord{Known: true, RedCycles: st.RedCycles, LastGreenAt: st.LastGreenAt}
}

// combineSweepRecords merges the swept rigs' records into the one the health
// line reports (gt-gm0ek2): the largest RedCycles, the oldest LastGreenAt (zero
// if any rig has none), and unknown if any rig is unread or the slice is empty.
func combineSweepRecords(recs []townhealth.SweepRecord) townhealth.SweepRecord {
	if len(recs) == 0 {
		return townhealth.SweepRecord{}
	}
	var redCycles int
	var lastGreen time.Time
	var noGreen bool
	for _, rec := range recs {
		if !rec.Known {
			return townhealth.SweepRecord{}
		}
		redCycles = max(redCycles, rec.RedCycles)
		if rec.LastGreenAt.IsZero() {
			noGreen = true
		} else if lastGreen.IsZero() || rec.LastGreenAt.Before(lastGreen) {
			lastGreen = rec.LastGreenAt
		}
	}
	if noGreen {
		lastGreen = time.Time{}
	}
	return townhealth.SweepRecord{Known: true, RedCycles: redCycles, LastGreenAt: lastGreen}
}

// execTaxState is what a report said about the exec tax, for the transition
// log. A nil report, or one from before the probe measured, is unknown.
func execTaxState(r *townhealth.Report, th townhealth.Thresholds) exectax.State {
	if r == nil {
		return exectax.State{}
	}
	return exectax.StateOf(r.ExecTaxMS, th.ExecTax.Red)
}

func (s *healthSources) inputs(now time.Time, th townhealth.Thresholds, prev *townhealth.Report) townhealth.Inputs {
	s.now = now
	return townhealth.Inputs{
		LandingPaused: s.d.landingPausedReason(),
		LandingPasses: s.d.landingPassCount(),
		// A source with no daemon counted no passes, so the report reads them
		// unknown instead of as a known quiet town (gt-184ka0).
		PassesUnknown: s.d == nil,
		Now:           now, Thresholds: th, Prev: prev, DaemonStarted: s.daemonStarted(),
		Dolt: s, ExecTax: s, Load: s, Heartbeat: s, Ticks: s, Landings: s, Escalations: s, Slots: s,
		Backups: s, Mains: s, Promotions: s, Config: s, NeedsHuman: s, Seats: s, Dispatch: s,
		LandingInfra: s,
	}
}

// LandingInfra answers townhealth's forgejo and runner fields (gt-fn9e6.11):
// what the landing_infra probe last observed about the Forgejo instance the
// landing path uses and the rigs' CI runners. A town where no rig lands
// through Forgejo reports nothing, and the fields are absent.
func (s *healthSources) LandingInfra() townhealth.LandingInfraReport {
	if s.landingInfra != nil {
		return s.landingInfra()
	}
	if s.d == nil {
		return townhealth.LandingInfraReport{}
	}
	return s.d.landingInfra.report()
}

// daemonStarted is when this daemon process began, from the state file it
// writes at startup. The dispatch field compares it to the health window to
// tell a daemon too young to have ticked from one that has gone silent
// (gt-xiw7o). A missing or unreadable state is an unknown start.
func (s *healthSources) daemonStarted() time.Time {
	if s.d == nil || s.d.config == nil {
		return time.Time{}
	}
	st, err := LoadState(s.d.config.TownRoot)
	if err != nil {
		return time.Time{}
	}
	return st.StartedAt
}

// Dispatch answers townhealth's dispatcher field: the spec_dispatch patrol
// switch, the operator hold that parks every automatic dispatcher, the seat
// settings that park this one alone, and the ticks the ticker recorded
// (gt-xiw7o, gt-jdnab).
func (s *healthSources) Dispatch() (townhealth.DispatchRecord, error) {
	if s.dispatch != nil {
		return s.dispatch()
	}
	rec := townhealth.DispatchRecord{Active: s.d.isPatrolActive("spec_dispatch")}
	if s.d.config != nil {
		rec.Hold = dispatch.OperatorHold(s.d.config.TownRoot)
		rec.RedHold, rec.RigRedHold = redHoldKindsLines(s.d.config.TownRoot)
	}
	// A parked ticker records no tick, so the field would otherwise read it
	// as a dispatcher gone silent (spec_seats.go, gt-jdnab).
	rec.Parked = s.d.specSeats.parked()
	rec.Ticks = s.d.dispatchTickRecords()
	// A lifted hold leaves no tick: the stored return time reads the gap (gt-w61yng).
	if held := s.d.specDispatchHeldAt.Load(); held != nil {
		rec.HeldAt = *held
	}
	return rec, nil
}

// redHoldKindsLines names the reasons the red hold file stands for, in the
// file's order and comma separated, split by scope (gt-k2jghp). When any
// reason holds the whole town, town names every reason's label -- a rig label
// names its rig, so none is lost from the health line -- and rig is "". When
// every reason names a rig, town is "" and rig names their labels. No file is
// "", and a file that cannot be read or parsed is "unreadable" with no rig:
// the reasons cannot be shown, and an empty string would read as no hold at all.
func redHoldKindsLines(townRoot string) (town, rig string) {
	rec, err := dispatch.ReadRedHold(townRoot)
	if err != nil {
		return "unreadable", ""
	}
	labels := make([]string, len(rec.Reasons))
	townHolds := false
	for i, r := range rec.Reasons {
		labels[i] = r.Label()
		if r.Rig == "" {
			townHolds = true
		}
	}
	if townHolds {
		return strings.Join(labels, ", "), ""
	}
	return "", strings.Join(labels, ", ")
}

func (s *healthSources) townRoot() string { return s.d.config.TownRoot }

func (s *healthSources) Ping(ctx context.Context) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if s.ping != nil {
		return s.ping()
	}
	return doltserver.MeasureQueryLatency(s.townRoot())
}

// ExecTax measures the daemon's own process tree, which is where the landing
// gate runs: a daemon whose tree pays a macOS scan per new executable makes
// every landing's gate pay it too (gt-2ycne.1).
func (s *healthSources) ExecTax(ctx context.Context) (time.Duration, error) {
	if s.execTax != nil {
		return s.execTax(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, execTaxProbeTimeout)
	defer cancel()
	res, err := exectax.Probe(ctx, exectax.Options{})
	if err != nil {
		return 0, err
	}
	return res.Median, nil
}

// Load1 reads the host's busyness, so the exec-tax field can tell a
// saturated host from a taxed program tree and the host field can show the
// readings beside the load average (gt-v50sn, gt-auiji). One hoststat sample
// supplies the CPU idle and Dolt readings and the load average, which falls
// back to sysctl when the sample parses none.
func (s *healthSources) Load1(ctx context.Context) (townhealth.HostLoad, error) {
	if s.load1 != nil {
		return s.load1(ctx)
	}
	r := hoststat.Sample(ctx)
	h := townhealth.HostLoad{Cores: runtime.NumCPU(), CPUIdle: r.CPUIdle, DoltCores: r.DoltCores}
	if r.Load1 != nil {
		h.Average = *r.Load1
	} else {
		h.Average = EstimateLoad1()
	}
	return h, nil
}

func (s *healthSources) Heartbeat() (townhealth.HeartbeatRecord, error) {
	st, err := LoadState(s.townRoot())
	if err != nil {
		return townhealth.HeartbeatRecord{}, err
	}
	return townhealth.HeartbeatRecord{At: st.LastHeartbeat, Count: st.HeartbeatCount}, nil
}

// Ticks lists the enabled patrols whose last run the daemon persists
// (patrol_last_run.json, gt-ima2), each with its run interval. A patrol whose
// pass marker cannot be dated (in flight, with the daemon start unknown) comes
// back as a tick with Err, so every other patrol's tick is still reported;
// only a record that cannot be read at all ends the whole call (gt-gg176y).
func (s *healthSources) Ticks() ([]townhealth.Tick, error) {
	cfg := s.d.patrol()
	pruneEvery, _ := eventsPruneSettings(cfg)
	all := []struct {
		name     string
		interval time.Duration
	}{
		{"jsonl_git_backup", jsonlGitBackupInterval(cfg)},
		{"wisp_reaper", wispReaperInterval(cfg)},
		{"compactor_dog", compactorDogInterval(cfg)},
		{"checkpoint_dog", checkpointDogInterval(cfg)},
		{"overrun_guard", overrunGuardInterval(cfg)},
		{"git_hygiene", gitHygieneInterval(cfg)},
		{"events_prune", pruneEvery},
		{"reconciler", reconcilerInterval(cfg)},
	}
	// IsPatrolEnabled has no reconciler case, so a town with no reconciler block
	// reads the patrol as active. Only a block that enables it lists the tick: an
	// absent block would show a tick that never fires (gt-v71maj).
	reconcilerOn := cfg != nil && cfg.Patrols != nil && cfg.Patrols.Reconciler != nil && cfg.Patrols.Reconciler.Enabled
	// One read of the record serves every patrol. A missing file is an empty
	// record: no run recorded and no pass in flight.
	rec, err := readPatrolLastRunFile(s.townRoot())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		// No patrol was judged this read, so none is known to be UNKNOWN: the
		// set the dedupe keeps starts over, and a patrol that is UNKNOWN again
		// once the record reads is logged again (gt-l5ct9a).
		s.d.ticksUnknown = nil
		return nil, err
	}
	started := s.daemonStarted()
	var out []townhealth.Tick
	var unknown []string
	for _, p := range all {
		if !s.d.isPatrolActive(p.name) || (p.name == "reconciler" && !reconcilerOn) {
			continue
		}
		tick := townhealth.Tick{Name: p.name, Interval: p.interval, LastFired: rec.LastRun[p.name]}
		running, err := runningSinceOf(rec, p.name, started)
		if err != nil {
			tick.Err = err
			unknown = append(unknown, p.name)
		} else {
			tick.RunningSince = running
		}
		out = append(out, tick)
	}
	s.logUnknownTicks(unknown)
	return out, nil
}

// logUnknownTicks logs one line for each patrol whose tick entered the UNKNOWN
// state since the previous read, naming the patrol. The daemon keeps the set
// the last read found, so a pass in flight that stays undatable is logged once
// rather than on every heartbeat (gt-gg176y).
func (s *healthSources) logUnknownTicks(patrols []string) {
	prev := s.d.ticksUnknown
	now := make(map[string]bool, len(patrols))
	for _, p := range patrols {
		now[p] = true
		if !prev[p] && s.d.logger != nil {
			s.d.logger.Printf("health ticks: %s: a pass is in flight and the daemon start is unknown; its tick is UNKNOWN", p)
		}
	}
	s.d.ticksUnknown = now
}

// landingRigs are the rigs a landing worker serves; none when it is off.
func (s *healthSources) landingRigs() []string {
	if !s.d.isPatrolActive("landing_worker") {
		return nil
	}
	return landingWorkerRigs(s.d.patrol(), s.d.getKnownRigs())
}

func (s *healthSources) Landings(ctx context.Context, since time.Time) ([]townhealth.RigLandings, error) {
	var out []townhealth.RigLandings
	for _, rig := range s.landingRigs() {
		rl := townhealth.RigLandings{Rig: rig}
		if err := ctx.Err(); err != nil {
			rl.Err = err
			out = append(out, rl)
			continue
		}
		rl.Landed, rl.Err = s.landingCount(rig, since)
		if rl.Err == nil {
			rl.Pending, rl.Oldest, rl.OldestBead, rl.Err = s.pendingLandings(rig)
		}
		if rl.Err == nil {
			rl.Failing, rl.Err = s.failingLandings(rig)
		}
		out = append(out, rl)
	}
	return out, nil
}

// landingCount reads a rig's landings file and counts how many landed at or
// after since.
func (s *healthSources) landingCount(rig string, since time.Time) (int, error) {
	path, err := landings.Path(s.townRoot(), rig)
	if err != nil {
		return 0, err
	}
	recs, _, err := (&landings.Reader{Path: path}).ReadNew()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range recs {
		if !r.LandedAt.Before(since) {
			n++
		}
	}
	return n, nil
}

// failingLandings reads the rig's backoff snapshot, the landing worker's own
// record of the landings that keep failing. A rig the worker has never
// written for has nothing failing, not an unreadable field, so the file's
// absence is not an error (gt-fn9e6.44).
func (s *healthSources) failingLandings(rig string) ([]townhealth.FailingLanding, error) {
	path, err := landings.BackoffPath(s.townRoot(), rig)
	if err != nil {
		return nil, err
	}
	st, err := landings.ReadBackoff(path)
	if err != nil {
		return nil, err
	}
	out := make([]townhealth.FailingLanding, 0, len(st.Beads))
	for _, b := range st.Beads {
		out = append(out, townhealth.FailingLanding{
			Bead: b.Bead, Stage: b.Stage, Failures: b.Failures, NextTry: b.NextTry, Error: b.Error,
		})
	}
	return out, nil
}

// pendingLandings counts rig's actionable ready-to-land beads and finds the
// oldest submission among them by land.SubmittedAt, the same clock the ready
// queue orders by: the READY TO LAND block's own time, else the bead's last
// update (gt-m36as). A bead whose time cannot be read is counted but never
// named, so an unreadable stamp cannot move the age or the bead the health
// field reports.
func (s *healthSources) pendingLandings(rig string) (int, time.Time, string, error) {
	issues, err := s.actionableBeads(rig, land.LabelReadyToLand)
	if err != nil {
		return 0, time.Time{}, "", err
	}
	n := 0
	var oldest time.Time
	var bead string
	for _, is := range issues {
		n++
		t := land.SubmittedAt(is)
		if t.IsZero() {
			continue
		}
		if oldest.IsZero() || t.Before(oldest) {
			oldest, bead = t, is.ID
		}
	}
	return n, oldest, bead, nil
}

// actionableBeads lists rig's beads carrying label that are still actionable.
//
// Actionable is beads.IsActionable, not non-closed: a deferred bead is parked
// by the operator, so counting it holds a field at a constant and hides the
// beads that do need attention (gt-tk2xd).
func (s *healthSources) actionableBeads(rig, label string) ([]*beads.Issue, error) {
	return s.actionableOf(rig, beads.ListOptions{Label: label, Priority: -1})
}

// actionableBeadsAny is actionableBeads for the beads carrying at least one of
// labels, in one read (gt-5nq22).
func (s *healthSources) actionableBeadsAny(rig string, labels []string) ([]*beads.Issue, error) {
	return s.actionableOf(rig, beads.ListOptions{LabelsAny: labels, Priority: -1})
}

func (s *healthSources) actionableOf(rig string, opts beads.ListOptions) ([]*beads.Issue, error) {
	issues, err := s.d.workBeads(s.d.workBeadsEnv(rig), townHealthBDTimeout).List(opts)
	if err != nil {
		return nil, err
	}
	var out []*beads.Issue
	for _, is := range issues {
		if is == nil || !beads.IssueStatus(strings.TrimSpace(is.Status)).IsActionable() {
			continue
		}
		out = append(out, is)
	}
	return out, nil
}

// OldestEscalation reads the town's open escalations the way `gt escalate list`
// reads them: both bead planes, minus the mail carriers routed for each
// escalation. A carrier carries gt:escalation and outlives the escalation it
// delivered, so counting one ages the field past every row the display path
// shows (gt-9k2bx).
//
// The read is pinned to the town database, where notify.Raise files every
// escalation.
//
// An escalation acked needed-human waits on a person, so the overseer beat
// already leaves it alone (gt-okd3d1) and this field must agree: it is still
// listed by `gt escalate list`, the attention queue and the dashboard, but its
// age does not age the town's health (gt-6ycqqe).
func (s *healthSources) OldestEscalation(ctx context.Context) (time.Time, bool, error) {
	issues, err := listOpenEscalations(ctx, s.d.escalationBeads())
	if err != nil {
		return time.Time{}, false, err
	}
	waiting, err := attention.WaitingOnHuman(s.d.config.TownRoot)
	if err != nil {
		return time.Time{}, false, err
	}
	var oldest time.Time
	for _, is := range issues {
		if waiting["esc:"+is.ID] {
			continue
		}
		t, err := time.Parse(time.RFC3339, is.CreatedAt)
		if err != nil {
			return time.Time{}, false, fmt.Errorf("escalation %s: created_at %q: %w", is.ID, is.CreatedAt, err)
		}
		if oldest.IsZero() || t.Before(oldest) {
			oldest = t
		}
	}
	return oldest, !oldest.IsZero(), nil
}

// escalationBeads is the client the town's escalation records are read
// through: the town database, read-only and pinned, where notify.Raise files
// every escalation.
func (d *Daemon) escalationBeads() workBeadReader {
	env := bdReadOnlyPinnedEnv(beads.ResolveBeadsDir(d.config.TownRoot))
	return d.workBeads(env, townHealthBDTimeout)
}

// listOpenEscalations lists the town's open escalation records from bd: both
// bead planes, minus the mail carriers routed for each escalation. A carrier
// carries gt:escalation and outlives the escalation it delivered, so counting
// one ages the field past every row the display path shows (gt-9k2bx).
//
// OldestEscalation (the town-health field) and the attention queue's
// escalation collector both read through this, so `gt status --line`, `gt
// attention` and `gt escalate list` agree on which beads are escalations.
func listOpenEscalations(ctx context.Context, bd workBeadReader) ([]*beads.Issue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	issues, err := bd.List(beads.ListOptions{
		Label: "gt:escalation", Status: "open", IncludeInfra: true, Priority: -1,
	})
	if err != nil {
		return nil, err
	}
	var out []*beads.Issue
	for _, is := range issues {
		if beads.IsEscalationRecord(is) {
			out = append(out, is)
		}
	}
	return out, nil
}

func (s *healthSources) SlotHolders() ([]townhealth.SlotHolder, error) {
	var rep slot.Report
	var err error
	if s.slots != nil {
		rep, err = s.slots()
	} else {
		pool := slot.PoolFromConfig(s.d.loadOperationalConfig().GetContainerGateConfig())
		rep, err = slot.StatusPoolLocksOnly(s.townRoot(), pool)
	}
	if err != nil {
		return nil, err
	}
	var out []townhealth.SlotHolder
	for _, st := range rep.Slots {
		if !st.Held {
			continue
		}
		h := townhealth.SlotHolder{Name: fmt.Sprintf("slot%d", st.Index)}
		if st.Owner != nil {
			h.Since = st.Owner.AcquiredAt
			if st.Owner.Role != "" {
				h.Name = st.Owner.Role
			}
		}
		if st.Name != "" {
			h.Name = st.Name
		}
		out = append(out, h)
	}
	return out, nil
}

func (s *healthSources) NewestBackup() (time.Time, bool, error) {
	rootFn := s.backupRoot
	if rootFn == nil {
		rootFn = doltbackup.DefaultRoot
	}
	root, err := rootFn()
	if err != nil {
		return time.Time{}, false, err
	}
	// doltbackup.List reads a missing root as having no backups, which would
	// show a dead backup mount as "none". Only a readable root can be empty.
	if _, err := os.ReadDir(root); err != nil {
		return time.Time{}, false, fmt.Errorf("backup root %s not readable: %w", root, err)
	}
	b, ok, err := doltbackup.Newest(root)
	if err != nil || !ok {
		return time.Time{}, ok, err
	}
	return b.Manifest.Finished, true, nil
}

func (s *healthSources) Mains() ([]townhealth.RigMain, error) {
	var out []townhealth.RigMain
	for _, rig := range s.landingRigs() {
		rigPath := filepath.Join(s.townRoot(), rig)
		st, err := fileMainState{path: RedMainStatePath(s.townRoot(), rig)}.Load()
		// Read through the landing worker's own readers, so the field reports
		// the check that worker would use, settings change and all
		// (gt-fn9e6.34, gt-gg9hv.7.2).
		postLandCtx, configErr := rigPostLandStatusContextErr(rigPath)
		if configErr != nil {
			// A settings file that is present but unreadable is not "no
			// setting": the field cannot say which check decides, so this
			// rig reads UNKNOWN rather than n/a or green. Joined with the
			// state-file error, so a rig whose state file is also unreadable
			// reports both reasons rather than the config error alone.
			err = errors.Join(err, fmt.Errorf("reading merge_queue.post_land_status_context: %w", configErr))
		}
		postLand := townhealth.PostLandCheck{
			Context: postLandCtx,
			Command: rigPostLandCommand(rigPath),
		}
		// A status context gets its verdict only from a workflow that posts it
		// on the rig's main. A rig whose workflows post it on no push reads
		// UNKNOWN with the reason at this read; a rig whose workflows post it
		// for some pushes keeps its verdict and carries a note (gt-gg9hv.7.4).
		var note string
		if postLand.Context != "" {
			verdict, why, werr := postLandWorkflowVerdict(s.d.gitAt, rigPath, postLand.Context)
			switch {
			case werr != nil:
				err = errors.Join(err, werr)
			case verdict == landworker.DoesNotPost:
				err = errors.Join(err, errors.New(why))
			case verdict == landworker.PostsForSomeCommits:
				note = why
			}
		}
		// Only a rig with no verdict reads its landings file: the record
		// decides NEW against UNKNOWN, while a recorded verdict answers the
		// field on its own.
		var landed bool
		if st.LastRun == "" {
			var landErr error
			landed, landErr = s.hasLandingRecord(rig)
			if landErr != nil {
				// A landings file that cannot be read leaves the field
				// UNKNOWN rather than passing as a rig that never landed
				// (gt-30ehe8).
				err = errors.Join(err, landErr)
			}
		}
		out = append(out, townhealth.RigMain{
			Rig: rig, LastRun: st.LastRun, LastGreen: st.LastGreen, LastGreenAt: st.LastGreenAt,
			PostLand: postLand, PostLandNote: note, Landed: landed, Err: err,
		})
	}
	return out, nil
}

// postLandWorkflowDir is the directory a rig's workflow files live in. Only the
// files directly in it are read as workflows; a file in a subdirectory is not.
const postLandWorkflowDir = ".forgejo/workflows"

// postLandWorkflowVerdict is the matcher's verdict for a rig's post-land status
// context, read from the workflow files on the rig's main in the repository the
// rig already holds. why is the matcher's reason, and names the context. Nothing
// is fetched: a repository that cannot be read is an error, never a rig with no
// workflows.
func postLandWorkflowVerdict(open func(dir string) daemonGit, rigPath, statusContext string) (landworker.PostVerdict, string, error) {
	repoDir := constants.RigBareRepoPath(rigPath)
	if _, err := os.Stat(repoDir); err != nil {
		return landworker.DoesNotPost, "", fmt.Errorf("reading the workflows that post %q: rig repository: %w", statusContext, err)
	}
	branch, err := rigDefaultBranch(rigPath)
	if err != nil {
		return landworker.DoesNotPost, "", fmt.Errorf("reading the workflows that post %q: %w", statusContext, err)
	}
	files, err := readWorkflowFiles(open, repoDir, "refs/remotes/origin/"+branch)
	if err != nil {
		return landworker.DoesNotPost, "", fmt.Errorf("reading the workflows that post %q: %w", statusContext, err)
	}
	verdict, why := landworker.WorkflowsPostContext(files, statusContext)
	return verdict, why, nil
}

// readWorkflowFiles reads the workflow files directly under postLandWorkflowDir
// at ref, in the repository at repoDir, through open. One file that cannot be
// read fails the whole read: a partial set would judge the rig on the files that
// happened to read.
func readWorkflowFiles(open func(dir string) daemonGit, repoDir, ref string) (map[string][]byte, error) {
	g := open(repoDir)
	blobs, err := g.TreeFileBlobs(ref)
	if err != nil {
		return nil, fmt.Errorf("listing %s in %s: %w", ref, repoDir, err)
	}
	files := make(map[string][]byte)
	for file := range blobs {
		if path.Dir(file) != postLandWorkflowDir {
			continue
		}
		data, err := g.ShowFileAtRev(ref, file)
		if err != nil {
			return nil, fmt.Errorf("reading %s at %s: %w", file, ref, err)
		}
		files[file] = []byte(data)
	}
	return files, nil
}

// hasLandingRecord reports whether the landing worker has a record of any
// landing for the rig, read from the append-only file the landing count reads.
// A missing file, or one holding no complete line, is no landing yet; any
// complete line, parseable or not, is one, so a corrupt record never passes as
// a rig that never landed (gt-30ehe8).
func (s *healthSources) hasLandingRecord(rig string) (bool, error) {
	path, err := landings.Path(s.townRoot(), rig)
	if err != nil {
		return false, err
	}
	recs, bad, err := (&landings.Reader{Path: path}).ReadNew()
	if err != nil {
		return false, fmt.Errorf("reading landings file: %w", err)
	}
	return len(recs) > 0 || len(bad) > 0, nil
}

// Promotions answers townhealth's promote field (gt-fn9e6.39): every landing
// rig that names a promote_target, read from the promotion record the red-main
// owner writes beside the rig's main verdict. The lag is counted in the rig's
// repository instead of from GitHub, so the field reports where the two mains
// stand without reaching the network at all.
func (s *healthSources) Promotions() ([]townhealth.RigPromotion, error) {
	var out []townhealth.RigPromotion
	for _, rigName := range s.landingRigs() {
		cfg := rig.ResolveForgejoConfigIn(s.d.repoFileOpener(), s.townRoot(), rigName)
		if cfg == nil || cfg.PromoteTarget == "" {
			continue
		}
		p := townhealth.RigPromotion{Rig: rigName, ReleaseDriven: cfg.PromoteVia == config.PromoteViaAppPromote}
		st, err := fileMainState{path: RedMainStatePath(s.townRoot(), rigName)}.Load()
		if err != nil {
			p.Err = err
			out = append(out, p)
			continue
		}
		p.LastPromoted, p.Green, p.GreenAt = st.LastPromoted, st.LastGreen, st.LastGreenAt
		p.LastError, p.Diverged = st.LastError, st.GitHubDiverged != nil
		if st.GitHubDiverged != nil {
			p.DivergedTip = st.GitHubDiverged.RemoteMain
		}
		if p.LastPromoted != "" && p.Green != "" && p.Green != p.LastPromoted && !p.Diverged {
			behind, err := s.promoteBehind(rigName, p.LastPromoted, p.Green)
			if err != nil {
				p.Err = err
				out = append(out, p)
				continue
			}
			p.Behind = behind
		}
		out = append(out, p)
	}
	return out, nil
}

// promoteBehind counts the commits between the commit a rig last promoted and
// its green main, read in the rig's own repository.
func (s *healthSources) promoteBehind(rigName, promoted, green string) (int, error) {
	if s.behind != nil {
		return s.behind(rigName, promoted, green)
	}
	return git.NewGit(constants.RigBareRepoPath(filepath.Join(s.townRoot(), rigName))).CommitsAhead(promoted, green)
}

// Validate loads the town config kernel and resolves the health block.
func (s *healthSources) Validate() error {
	town, err := townconfig.Load(s.townRoot())
	if err != nil {
		return err
	}
	_, _, err = town.Operational().GetHealthSettings().Resolve()
	return err
}

// NeedsHuman counts the landing rigs' beads Land refused on a policy only the
// person behind them can lift, one entry per person label (gt:needs-overseer,
// gt:needs-operator, and the old gt:needs-human until it is retired), so the
// health line names the person who must act (gt-slmaz). A bead carrying two of
// the labels counts once, under the first one, so the counts sum to the beads
// waiting.
func (s *healthSources) NeedsHuman(ctx context.Context) ([]townhealth.PersonWait, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	labels := []struct{ field, label string }{
		{townhealth.FieldNeedsOverseer, land.LabelNeedsOverseer},
		{townhealth.FieldNeedsOperator, land.LabelNeedsOperator},
		{townhealth.FieldNeedsHuman, land.LabelNeedsHuman},
	}
	waits := make(map[string]*townhealth.PersonWait, len(labels))
	for _, l := range labels {
		waits[l.field] = &townhealth.PersonWait{Label: l.field}
	}
	for _, rig := range s.landingRigs() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// One read of the rig's three labels, then each bead is counted once, under
		// the first of the labels (in the order above) that it carries.
		names := make([]string, 0, len(labels))
		for _, l := range labels {
			names = append(names, l.label)
		}
		rigIssues, err := s.actionableBeadsAny(rig, names)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rig, err)
		}
		counted := map[string]bool{}
		for _, l := range labels {
			for _, is := range rigIssues {
				if !beads.HasLabel(is, l.label) || counted[is.ID] {
					continue
				}
				counted[is.ID] = true
				w := waits[l.field]
				w.Count++
				if t, err := time.Parse(time.RFC3339, is.CreatedAt); err == nil && (w.Oldest.IsZero() || t.Before(w.Oldest)) {
					w.Oldest = t
				}
			}
		}
	}
	out := make([]townhealth.PersonWait, 0, len(labels))
	for _, l := range labels {
		out = append(out, *waits[l.field])
	}
	return out, nil
}

// seatHome returns the directory a seat's agent lives in, and whether this
// walk knows that mapping. It tells a seat that exists from a record that
// outlived one, so the walk drops a record whose seat is gone rather than
// reporting it dead forever (gt-u7voe).
//
// Only the polecat role is mapped: a polecat's directory is created and
// destroyed with the seat, so its absence is decisive, where a witness or
// refinery directory belongs to the rig and a rig missing one is a problem
// this field must not report by dropping the seat.
func seatHome(townRoot, rig, stem string) (string, bool) {
	role, name, named := strings.Cut(stem, ".")
	if !named || rig == "" || role != constants.RolePolecat {
		return "", false
	}
	return filepath.Join(townRoot, rig, "polecats", name), true
}

// Seats reads every intent record under .runtime/agents, skipping the records
// of seats whose directory is gone. Only seats the daemon is sampling (a
// liveness sample fresher than the evidence window) carry stall evidence; a
// frozen seat is listed whatever its sample.
func (s *healthSources) Seats() ([]townhealth.Seat, error) {
	dir := filepath.Join(constants.TownRuntimePath(s.townRoot()), "agents")
	var out []townhealth.Seat
	err := filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && path == dir {
				return filepath.SkipDir
			}
			return err
		}
		if e.IsDir() || filepath.Ext(path) != ".json" {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		rig := filepath.Dir(rel)
		if rig == "." {
			rig = ""
		}
		stem := strings.TrimSuffix(filepath.Base(rel), ".json")
		if home, known := seatHome(s.townRoot(), rig, stem); known {
			if _, serr := os.Stat(home); serr != nil {
				return nil // the seat is gone; the record outlived it
			}
		}
		name := strings.Replace(stem, ".", "/", 1)
		rec, rerr := intent.ReadPath(path)
		if rerr != nil {
			return fmt.Errorf("%s: %w", rel, rerr)
		}
		seat := townhealth.Seat{Rig: rig, Name: name, Run: rec.EffectiveDesired() == intent.DesiredRun, Frozen: rec.Frozen}
		if p := rec.Progress; p != nil {
			seat.Sampled, seat.Changed, seat.DeadSamples = p.SampledAt, p.ChangedAt, p.DeadSamples
		}
		sampling := !seat.Sampled.IsZero() && (s.evidence <= 0 || s.now.Sub(seat.Sampled) < s.evidence)
		if seat.Frozen || (seat.Run && sampling) {
			out = append(out, seat)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rig+"/"+out[i].Name < out[j].Rig+"/"+out[j].Name })
	return out, nil
}
