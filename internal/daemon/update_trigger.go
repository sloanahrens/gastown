package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/steveyegge/gastown/internal/buildsrc"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/update"
	"github.com/steveyegge/gastown/internal/version"
)

const (
	// updateHeartbeatFresh is how recent a running run's heartbeat must be for
	// the trigger to read the run as in progress. The job refreshes it every 15
	// seconds, so three minutes of silence is a dead run, not a slow step.
	updateHeartbeatFresh = 3 * time.Minute

	// updateLaunchSuppression is how long after a launch the trigger stays
	// quiet: the job takes a few seconds to write its first state, and a
	// heartbeat inside that gap must not start a second run.
	updateLaunchSuppression = 5 * time.Minute

	// updateLandingRecords bounds the landing records read to decide whether
	// anything waits to deploy; it must exceed redHoldBehind, or the behind-main
	// hold could never fire. Older landings are not read.
	updateLandingRecords = redHoldBehind + 50

	// updateRemoteTimeout bounds the ls-remote the failed-run hold makes for
	// main's tip. The read waits on the update check, so an origin that does
	// not answer costs this much of one check; a read that outlasts it is an
	// unknown tip.
	updateRemoteTimeout = 10 * time.Second

	// updateRemoteBackoff is how long a failed main-tip read keeps the hold
	// from calling ls-remote again. An unreachable origin fails the same way
	// every time, so the hold reads main as unknown from the remembered
	// failure until the backoff ends, and the outage costs one read per window
	// rather than one per heartbeat.
	updateRemoteBackoff = 5 * time.Minute
)

// updateTriggerState is the trigger's state between heartbeats: the launch
// seam, when this daemon last launched the job, when a launch was last
// refused, the commit a failed pod launch parked, and the settings error it
// last logged.
type updateTriggerState struct {
	mu sync.Mutex
	// launch starts the update job from the heartbeat's update block. New
	// wires it to (*Daemon).launchUpdate, the detached `gt update --from-daemon`
	// child; a test replaces it to watch the decision without starting a
	// process. Nil (a Daemon built without New) refuses to launch rather than
	// start one implicitly. Set before the heartbeat runs, never after.
	launch func(ctx context.Context, reason string) error
	// launchedAt is the clock reading of the last launch this daemon started.
	launchedAt time.Time
	// refusedAt is the clock reading of the last launch the launcher refused.
	// A refused launch waits out updateLaunchSuppression, as a launched one
	// does, so a broken launcher is not retried on every heartbeat.
	refusedAt time.Time
	// configErr is the last settings error printed, so an unchanged broken
	// config logs once rather than once per heartbeat.
	configErr string
	// notDueReason is the last not-due reason printed, so a hold that stands
	// logs once rather than once per heartbeat.
	notDueReason string
	// notDueAt is when notDueReason was last noted, zero when none has been.
	notDueAt time.Time
	// ledgerErr is the last image-ledger read error printed, so a damaged
	// record logs once rather than once per heartbeat.
	ledgerErr string
	// refusedCommit and refusedReason are the pair the last readable image
	// record named as refused, with the reason it gave. A damaged record
	// leaves them in force, so an unreadable read neither drops the
	// refused-pair hold nor blocks a newer pair (gt-naf038).
	refusedCommit string
	refusedReason string
	// remoteFailedAt is the clock reading of the last failed main-tip read,
	// zero when the last read succeeded or none has run. While now is inside
	// updateRemoteBackoff of it, the hold makes no new read and reads main as
	// unknown from the remembered failure (gt-jhep9).
	remoteFailedAt time.Time
	// offLog logs the pod's off-switch line once per start (see triggerUpdate).
	offLog logLatch
	// jobParkedSHA is the commit whose pod launch last failed and was parked, and
	// jobParkedWhy the failure it was parked for; both empty when none is parked.
	// A park ends only on a newer pair-ready commit, an update Job for the commit
	// appearing in the cluster, or a daemon restart (update_job.go).
	jobParkedSHA string
	jobParkedWhy string
	// jobExistsFor is the sha whose update Job this daemon knows the cluster
	// holds, from a create that succeeded or answered AlreadyExists. The roll for
	// that pair ran already, so it is reported not due rather than started again
	// every suppression window (gt-hxicqb).
	jobExistsFor string
	// jobBound overrides updateJobCreateTimeout for a test that shortens the
	// create's deadline; zero is the constant. Set before the heartbeat runs.
	jobBound time.Duration
	// jobOutstanding is closed when the last create the daemon abandoned returns;
	// nil until one is abandoned.
	jobOutstanding chan struct{}
	// pendingVerdictBound overrides updatePendingVerdictBound for a test that
	// shortens the wait on a pending main verdict; zero is the constant. Set before
	// the heartbeat runs.
	pendingVerdictBound time.Duration
}

// triggerUpdate is the heartbeat's update block: decide whether an update is
// due and, when it is, launch `gt update --from-daemon` without waiting for
// it. The daemon never runs the update itself; the job outlives the daemon
// because an install makes the daemon restart. The job's alerts run first,
// before the enabled check: a hand-started run can die with the feature off.
func (d *Daemon) triggerUpdate() {
	now := d.clk().Now()
	d.checkUpdateAlerts(now)
	settings, ok := d.updateSettings()
	if !ok || !settings.Enabled {
		if ok && d.podMode {
			// A pod starts no roll until the switch is on, and says so once per
			// start, so an operator who expects a roll can see why none starts.
			d.updateTrigger.offLog.logf(d.logger.Printf, "update-off", "update: off in this pod (patrols.update.enabled is false); no update Job is created")
		}
		return
	}

	facts, err := d.updateFacts(now)
	if err != nil {
		// An unreadable fact is unknown, not absent: a launch would be a
		// decision made without it, so this heartbeat does not launch.
		d.logger.Printf("update: cannot decide whether an update is due: %v; not launching", err)
		return
	}

	due, reason := updateDue(now, settings, facts)
	if !due {
		// Name the hold, so an operator can see why updates have stopped
		// rather than only when one starts.
		d.noteUpdateNotDue(reason)
		return
	}
	if d.podMode {
		// A pod's roll is the Job, gated on a pair-ready commit, and never the child.
		// Pod mode wins over container mode: a child started here is the one the
		// pod's replacement takes down, so none starts even with container mode set.
		d.triggerPodUpdate(now, settings, reason, facts)
		return
	}
	d.clearUpdateNotDue()
	if d.updateRefusedRecently(now) {
		return
	}
	d.logger.Printf("update: due (%s); launching gt update", reason)

	launch := d.updateTrigger.launch
	if launch == nil {
		d.logger.Printf("update: no launcher is wired into this daemon; not launching")
		return
	}
	// A context of its own: the child must outlive the daemon's cancellation
	// when the install restarts it.
	if err := launch(context.Background(), reason); err != nil {
		d.logger.Printf("update: launch failed: %v; not retrying for %s", err, updateLaunchSuppression)
		d.noteUpdateRefusal(now)
		return
	}
	d.noteUpdateLaunch(now)
}

// updateSettings parses the daemon.patrols.update block. An absent block gives
// the defaults, which leave the trigger off. A block that does not parse is
// logged once per distinct message and read as off, so the heartbeat never
// launches on settings it could not understand.
func (d *Daemon) updateSettings() (config.UpdateSettings, bool) {
	pc := d.patrol()
	var updateCfg *config.UpdateConfig
	if pc != nil && pc.Patrols != nil {
		updateCfg = pc.Patrols.Update
	}
	settings, err := updateCfg.Settings()
	if err != nil {
		d.noteUpdateConfigError(err.Error())
		return config.UpdateSettings{}, false
	}
	d.clearUpdateConfigError()
	return settings, true
}

// noteUpdateConfigError logs a settings error once per distinct message.
func (d *Daemon) noteUpdateConfigError(msg string) {
	d.updateTrigger.mu.Lock()
	seen := d.updateTrigger.configErr == msg
	if !seen {
		d.updateTrigger.configErr = msg
	}
	d.updateTrigger.mu.Unlock()
	if !seen {
		d.logger.Printf("update: config error: %s; the trigger stays off until it parses", msg)
	}
}

// clearUpdateConfigError forgets the last settings error once the block parses
// again, so a later recurrence is reported.
func (d *Daemon) clearUpdateConfigError() {
	d.updateTrigger.mu.Lock()
	d.updateTrigger.configErr = ""
	d.updateTrigger.mu.Unlock()
}

// noteUpdateNotDue logs a not-due reason once per distinct value, so a hold
// that stands is visible without one line per heartbeat.
func (d *Daemon) noteUpdateNotDue(reason string) {
	d.updateTrigger.mu.Lock()
	seen := d.updateTrigger.notDueReason == reason
	d.updateTrigger.notDueAt = d.clk().Now()
	if !seen {
		d.updateTrigger.notDueReason = reason
	}
	d.updateTrigger.mu.Unlock()
	if !seen {
		d.logger.Printf("update: not due — %s", reason)
	}
}

// clearUpdateNotDue forgets the last not-due reason once a run is due, so a
// later hold on the same reason is reported again.
func (d *Daemon) clearUpdateNotDue() {
	d.updateTrigger.mu.Lock()
	d.updateTrigger.notDueReason = ""
	d.updateTrigger.notDueAt = time.Time{}
	d.updateTrigger.mu.Unlock()
}

// noteUpdateLedgerUnreadable logs a damaged image record once per distinct
// message, so the outage is visible without one line per heartbeat
// (gt-naf038).
func (d *Daemon) noteUpdateLedgerUnreadable(msg string) {
	d.updateTrigger.mu.Lock()
	seen := d.updateTrigger.ledgerErr == msg
	if !seen {
		d.updateTrigger.ledgerErr = msg
	}
	d.updateTrigger.mu.Unlock()
	if !seen {
		d.logger.Printf("update: the image ledger could not be read: %s; deciding without the refused-pair hold", msg)
	}
}

// clearUpdateLedgerUnreadable forgets the ledger error once the record reads
// again, so a later recurrence is reported.
func (d *Daemon) clearUpdateLedgerUnreadable() {
	d.updateTrigger.mu.Lock()
	d.updateTrigger.ledgerErr = ""
	d.updateTrigger.mu.Unlock()
}

// imageRefusal is the pair the last readable image record named as refused,
// with the reason it gave; both empty when that record named none, or when no
// record has read.
func (d *Daemon) imageRefusal() (commit, reason string) {
	d.updateTrigger.mu.Lock()
	defer d.updateTrigger.mu.Unlock()
	return d.updateTrigger.refusedCommit, d.updateTrigger.refusedReason
}

// noteImageRefusal keeps the refusal a readable image record names, replacing
// the one remembered before it: a record that names no refusal forgets the
// remembered pair, so a pair a later install cleared is due again.
func (d *Daemon) noteImageRefusal(commit, reason string) {
	d.updateTrigger.mu.Lock()
	d.updateTrigger.refusedCommit, d.updateTrigger.refusedReason = commit, reason
	d.updateTrigger.mu.Unlock()
}

// noteUpdateLaunch records the launch so the next heartbeat waits out
// updateLaunchSuppression before deciding again.
func (d *Daemon) noteUpdateLaunch(now time.Time) {
	d.updateTrigger.mu.Lock()
	d.updateTrigger.launchedAt = now
	d.updateTrigger.mu.Unlock()
}

// noteUpdateRefusal records a launch the launcher refused, so the next
// heartbeats wait out updateLaunchSuppression before trying again.
func (d *Daemon) noteUpdateRefusal(now time.Time) {
	d.updateTrigger.mu.Lock()
	d.updateTrigger.refusedAt = now
	d.updateTrigger.mu.Unlock()
}

// updateRefusedRecently reports whether the launcher refused a launch within
// updateLaunchSuppression of now.
func (d *Daemon) updateRefusedRecently(now time.Time) bool {
	d.updateTrigger.mu.Lock()
	defer d.updateTrigger.mu.Unlock()
	refused := d.updateTrigger.refusedAt
	return !refused.IsZero() && now.Sub(refused) < updateLaunchSuppression
}

// lastUpdateLaunch is when this daemon last started the job, zero when it has
// not.
func (d *Daemon) lastUpdateLaunch() time.Time {
	d.updateTrigger.mu.Lock()
	defer d.updateTrigger.mu.Unlock()
	return d.updateTrigger.launchedAt
}

// updateFacts gathers what the due check knows, from the same sources the
// rebuild_gt cycle reads: the update job's state file, the pending-install
// marker, the installed build's staleness against main, the image ledger the
// update command writes, and the landing records of the rig whose checkout the
// binary is built from. An unreadable source is an error, never an empty value,
// except the image ledger, whose hold survives a damaged read (gt-naf038).
func (d *Daemon) updateFacts(now time.Time) (UpdateFacts, error) {
	facts := UpdateFacts{Standby: d.standbyReason(now)}

	store := update.Store{Dir: update.Dir(d.config.TownRoot)}
	st, err := store.Read()
	switch {
	case err == nil:
		if !knownUpdateOutcome(st.Outcome) {
			// An outcome no run writes is unreadable: read as ok it would launch a run.
			return facts, fmt.Errorf("the update state's outcome %q is not a run outcome", st.Outcome)
		}
		facts.LastStarted, facts.LastEnded = st.StartedAt, st.EndedAt
		facts.LastOutcome, facts.LastTarget = st.Outcome, st.Target.SHA
		if st.Outcome == update.OutcomeRunning &&
			!st.HeartbeatAt.IsZero() && now.Sub(st.HeartbeatAt) < updateHeartbeatFresh {
			facts.Running = true
		}
	case errors.Is(err, update.ErrNoState):
		// No run has written state; both times stay zero.
	default:
		return facts, err
	}

	// A launch inside the suppression window is a run the state file does not
	// show yet. The clock is the one this daemon recorded, not the file's.
	if launched := d.lastUpdateLaunch(); !launched.IsZero() && now.Sub(launched) < updateLaunchSuppression {
		facts.Running = true
	}

	pending, err := d.rebuildGTPendingStore().Pending(now)
	if err != nil {
		return facts, fmt.Errorf("read the pending-install marker: %w", err)
	}
	facts.InstallPending = pending != nil

	repoRoot, err := version.GetRepoRootForTown(d.config.TownRoot)
	if err != nil {
		// No gt source checkout: there is no binary for an install to move,
		// which is how rebuild_gt's own cycle reads the same town. Main's sha
		// is not read on this path, so record the missing checkout rather than
		// leave MainSHA empty for the failed-run hold to read as unknown
		// (gt-fj9n1).
		facts.SourceMissing = true
		return facts, nil
	}
	info, ok := d.rebuildGTStale(repoRoot)
	if !ok {
		return facts, errors.New("the installed build's staleness could not be read")
	}
	facts.MainSHA = strings.TrimSpace(info.RepoCommit)
	if facts.LastOutcome == update.OutcomeFailed || facts.LastOutcome == update.OutcomeAborted {
		// The checkout's own origin/main ref lags main until something fetches,
		// and a run that fails before the installer never fetches. The hold
		// compares the failed run's target with the tip the run itself reads, so
		// the same failed run cannot restart (gt-tb5vx).
		facts.MainSHA = d.updateRemoteMainSHA(now, d.config.TownRoot)
	}

	// The image ledger holds the pair a pre-swap check refused, read through the
	// ledger the update command writes so the patrol and the run agree on the
	// record. A missing file is the ledger's empty record, no refusal. A file
	// that cannot be read cannot show whether the target is the refused pair,
	// so the hold stays where the last readable record left it: dropping it
	// would launch a pair that record refused, and holding every target would
	// stall a newer pair that is due (gt-naf038). A daemon whose first read
	// fails has no refusal to keep, so the decision goes on the facts that
	// read, and the run's pre-swap check refuses a bad pair before any swap.
	rec, err := update.FileImageLedger{Dir: update.Dir(d.config.TownRoot)}.Read()
	if err != nil {
		d.noteUpdateLedgerUnreadable(err.Error())
	} else {
		d.clearUpdateLedgerUnreadable()
		d.noteImageRefusal(rec.Refused.Commit, rec.RefusedReason)
	}
	facts.RefusedCommit, facts.RefusedReason = d.imageRefusal()

	facts.MainMoved = info.IsStale

	// A manual rollback leaves the running commit an ancestor of the target
	// the last run set out to install, and the held roll must wait until main
	// moves past that target (gt-6tn87m). The fact is gathered before the stale
	// early return so a not-stale pair still gets it; only an ok outcome fills
	// it, since a failed or aborted run is never a rollback.
	if facts.LastOutcome == update.OutcomeOK {
		facts.RunningBehindLastTarget = d.updateRunningBehindLastTarget(repoRoot, info.BinaryCommit, facts.LastTarget)
	}

	if !info.IsStale {
		return facts, nil
	}

	waiting, err := d.updateLandingsWaiting(repoRoot, info.BinaryCommit)
	if err != nil {
		return facts, err
	}
	facts.Waiting = waiting
	return facts, nil
}

// updateRunningBehindLastTarget reports whether installed is a strict ancestor
// of target, the commit the last run set out to install: a manual rollback
// leaves the running build behind that target. Two names of one commit, whole
// or abbreviated, are not behind each other and need no read (gt-eaffja). A
// blank commit and a failed read both log one line naming the two commits and
// read false, so an unreadable check is never silent. The read goes through the
// daemon's git seam: a unit test runs no git.
func (d *Daemon) updateRunningBehindLastTarget(repoRoot, installed, target string) bool {
	if installed == "" || target == "" {
		d.logger.Printf("update: cannot tell whether the running commit is behind the last roll's target: installed %q, target %q", installed, target)
		return false
	}
	if installed == target || version.SameCommit(installed, target) {
		return false
	}
	behind, err := d.gitAt(repoRoot).IsAncestor(installed, target)
	if err != nil {
		d.logger.Printf("update: cannot compare the running commit %s with the last roll's target %s: %v; the rollback hold is off", installed, target, err)
		return false
	}
	return behind
}

// updateRemoteMainSHA reads main's tip from origin the way the run does, through
// the rig's bare repository under townRoot, bounded by updateRemoteTimeout. A
// failed read returns empty, which the hold reads as an unknown main: it holds
// and names the by-hand command rather than comparing against a ref it cannot
// trust. A failure starts updateRemoteBackoff, so a read inside it makes no
// ls-remote call and leaves main unknown from the remembered failure. The outage
// is logged when it starts and its recovery when a read answers again, not on
// every heartbeat.
func (d *Daemon) updateRemoteMainSHA(now time.Time, townRoot string) string {
	if d.updateRemoteInBackoff(now) {
		return ""
	}
	run := d.updateRemoteRun
	if run == nil {
		run = update.ExecRun
	}
	ctx, cancel := context.WithTimeout(context.Background(), updateRemoteTimeout)
	defer cancel()
	sha, err := update.RemoteMainSHA(ctx, run, constants.RigBareRepoPath(filepath.Join(townRoot, "gastown")))
	if err != nil {
		d.noteRemoteMainFailure(now, err)
		return ""
	}
	d.noteRemoteMainRecovered()
	return sha
}

// updateRemoteInBackoff reports whether the last main-tip read failed inside
// updateRemoteBackoff, so this read is skipped and main stays unknown.
func (d *Daemon) updateRemoteInBackoff(now time.Time) bool {
	d.updateTrigger.mu.Lock()
	defer d.updateTrigger.mu.Unlock()
	failedAt := d.updateTrigger.remoteFailedAt
	return !failedAt.IsZero() && now.Sub(failedAt) < updateRemoteBackoff
}

// noteRemoteMainFailure remembers a failed main-tip read and logs it when it
// starts an outage; a failure that continues the outage stays quiet.
func (d *Daemon) noteRemoteMainFailure(now time.Time, err error) {
	d.updateTrigger.mu.Lock()
	first := d.updateTrigger.remoteFailedAt.IsZero()
	d.updateTrigger.remoteFailedAt = now
	d.updateTrigger.mu.Unlock()
	if first {
		d.logger.Printf("update: cannot read main's tip from origin: %v; the failed-run hold reads main as unknown until a read succeeds", err)
	}
}

// noteRemoteMainRecovered clears the remembered failure after a read succeeds
// and logs the recovery once, so the operator sees the tip is known again.
func (d *Daemon) noteRemoteMainRecovered() {
	d.updateTrigger.mu.Lock()
	failed := !d.updateTrigger.remoteFailedAt.IsZero()
	d.updateTrigger.remoteFailedAt = time.Time{}
	d.updateTrigger.mu.Unlock()
	if failed {
		d.logger.Printf("update: main's tip reads from origin again; the failed-run hold compares against it")
	}
}

// knownUpdateOutcome reports whether o is one a run writes to its state file.
func knownUpdateOutcome(o update.Outcome) bool {
	switch o {
	case update.OutcomeRunning, update.OutcomeOK, update.OutcomePartial,
		update.OutcomeAborted, update.OutcomeFailed, update.OutcomeInterrupted:
		return true
	}
	return false
}

// updateLandingsWaiting counts the landings recorded on the rig whose checkout
// the binary is built from that the installed build does not contain: the ones
// waiting to deploy. The walk starts at the newest record and stops at the
// first landing the build contains, because every older one is in the build
// too. A landing the checkout has not fetched yet is waiting as well: the build
// is made from the checkout, so it cannot contain a commit the checkout lacks.
func (d *Daemon) updateLandingsWaiting(repoRoot, binaryCommit string) (int, error) {
	if strings.TrimSpace(binaryCommit) == "" {
		return 0, errors.New("the installed build's commit is unknown, so no landing can be shown to be deployed")
	}
	file, err := land.RigLandingsFile(d.config.TownRoot, d.updateSourceRig(repoRoot))
	if err != nil {
		return 0, err
	}
	recs, err := file.Recent(updateLandingRecords)
	if err != nil {
		return 0, err
	}

	repo := d.gitAt(repoRoot)
	waiting := 0
	for i := len(recs) - 1; i >= 0; i-- {
		sha := strings.TrimSpace(recs[i].LandedCommit)
		if sha == "" {
			continue
		}
		// Only an install fetches the checkout, so a landing made after the last
		// fetch is a commit it does not know. The installed build is built from
		// the checkout, so that landing cannot be in it: it is waiting to deploy.
		known, err := repo.HasObject(sha)
		if err != nil {
			return 0, fmt.Errorf("read whether landing %s is known to the checkout: %w", sha, err)
		}
		if !known {
			waiting++
			continue
		}
		deployed, err := repo.IsAncestor(sha, binaryCommit)
		if err != nil {
			return 0, fmt.Errorf("read whether landing %s is in the installed build: %w", sha, err)
		}
		if deployed {
			break
		}
		waiting++
	}
	return waiting, nil
}

// updateSourceRig is the rig whose checkout repoRoot is: the checkout's own
// directory name when it is a build checkout, else the rig directory holding
// it. Empty when repoRoot is not under a rig.
func (d *Daemon) updateSourceRig(repoRoot string) string {
	// A build checkout is <town>/.runtime/build-src/<rig>; its first segment
	// under the town is the base directory, not the rig.
	if buildsrc.IsBuildCheckout(repoRoot) {
		return filepath.Base(filepath.Clean(repoRoot))
	}
	rel, err := filepath.Rel(filepath.Clean(d.config.TownRoot), filepath.Clean(repoRoot))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	if i := strings.IndexRune(rel, filepath.Separator); i >= 0 {
		rel = rel[:i]
	}
	return rel
}

// updateProcessStarter starts a prepared update command and hands back the
// wait that reaps it. Production is startUpdateProcess; a test injects its own
// so it can prove the wait runs off the heartbeat without a child process.
type updateProcessStarter func(cmd *exec.Cmd) (wait func(), err error)

// startUpdateProcess starts cmd and returns the wait that reaps it. The exit
// status is the job's own record (its state file and history), so the wait
// only reaps.
func startUpdateProcess(cmd *exec.Cmd) (func(), error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() { _ = cmd.Wait() }, nil
}

// launchUpdate starts `gt update --from-daemon` as a detached child and
// returns at once. The child's output goes to a launch log under the update
// directory. The child is waited on from a goroutine of its own, so an exited
// job is reaped rather than left a zombie, and the wait never holds the
// heartbeat; Setsid already detached it, so an install restarting this daemon
// does not take the job down with the daemon's session.
func (d *Daemon) launchUpdate(ctx context.Context, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd, logFile, err := buildUpdateLaunch(d.config.TownRoot, d.clk().Now(), os.Executable)
	if err != nil {
		return err
	}
	defer func() { _ = logFile.Close() }()
	starter := d.updateStarter
	if starter == nil {
		starter = startUpdateProcess
	}
	wait, err := starter(cmd)
	if err != nil {
		return err
	}
	go wait()
	return nil
}

// buildUpdateLaunch builds, but does not start, the detached update command:
// executable's binary with `update --from-daemon`, its output going to a new
// launch log under the update directory. The caller closes the log file after
// Start; the child holds its own copy of the descriptor. Production passes
// os.Executable; a test passes its own to drive the failure path.
//
// Setsid puts the child in a session of its own, so an install restarting the
// daemon does not take the job down with the daemon's session and process
// group. No daemon helper sets it (util.SetDetachedProcessGroup sets Setpgid);
// the job needs the stronger detachment.
func buildUpdateLaunch(townRoot string, now time.Time, executable func() (string, error)) (*exec.Cmd, *os.File, error) {
	exe, err := executable()
	if err != nil {
		return nil, nil, fmt.Errorf("locate the daemon executable: %w", err)
	}
	dir := update.Dir(townRoot)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create the update directory %s: %w", dir, err)
	}
	path := filepath.Join(dir, "launch-"+now.UTC().Format("20060102T150405Z")+".log")
	logFile, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("open the launch log %s: %w", path, err)
	}
	cmd := exec.Command(exe, "update", "--from-daemon") //nolint:gosec // G204: this binary, fixed arguments
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, logFile, nil
}
