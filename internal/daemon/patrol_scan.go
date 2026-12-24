package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/liveness"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/polecat/spans"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// Patrol scan tick (gt-4k3fj.6, ADR 0005).
//
// Every interval (default 2m) the daemon scans each rig with
// internal/patrolscan: a confirmed-dead polecat holding unfinished, unheld
// work is restarted through the supervisor; the work molecule of a polecat
// that no longer exists is closed; stranded work is reported once per window.
// This file is the host: it implements patrolscan.Env over tmux, the intent
// records, the liveness function, the bd CLI (ADR 0001) and git. Off unless
// patrols.patrol_scan.enabled is true.

const (
	// patrolScanBdTimeout bounds one bd call the tick makes.
	patrolScanBdTimeout = 30 * time.Second

	// patrolScanRestartTimeout bounds one `gt session restart`: it stops a
	// session, creates one and waits for the agent to come up.
	patrolScanRestartTimeout = 3 * time.Minute
)

// patrolScanInterval returns the configured interval, or 2m. The parse lives in
// config so the sandbox hold check reads the same interval (gt-yck7hz).
func patrolScanInterval(config *DaemonPatrolConfig) time.Duration {
	return agentconfig.PatrolScanInterval(config)
}

func patrolScanConfig(config *DaemonPatrolConfig) *PatrolScanConfig {
	if config == nil || config.Patrols == nil {
		return nil
	}
	return config.Patrols.PatrolScan
}

// PatrolScanDeadSamples is the dead-sample count the patrol acts on for a
// patrol config: patrols.patrol_scan.dead_samples, or the compiled default
// when the block is absent. The roster and the health line read it so the
// three confirm a death at the same count (gt-4rxdi).
func PatrolScanDeadSamples(config *DaemonPatrolConfig) int {
	if c := patrolScanConfig(config); c != nil && c.DeadSamples > 0 {
		return c.DeadSamples
	}
	return patrolscan.DefaultDeadSamples
}

// patrolScanOptions builds the scanner options from config. op is the operator
// identities the town settings name, so the hold rule reserves a bead assigned
// to one of them; opErr is the read that failed, which holds every assigned
// bead instead (gt-ywuip).
func patrolScanOptions(config *DaemonPatrolConfig, op *agentconfig.OperatorConfig, opErr error, now func() time.Time) patrolscan.Options {
	o := patrolscan.Options{
		HoldReason: func(w patrolscan.Work) string {
			if reason := dispatch.DispatchHoldFields(w.Status, w.Labels, w.Assignee, w.Design, w.Notes, op); reason != "" {
				return reason
			}
			// The settings could not be read, so no assignee can be shown to be
			// an agent's rather than the operator's. Unknown denies: the tick
			// holds the bead instead of possibly restarting the operator's own
			// work (gt-ywuip).
			if opErr != nil && strings.TrimSpace(w.Assignee) != "" {
				return "assignee " + strings.TrimSpace(w.Assignee) + " may be the operator's: the operator identities cannot be read from the town settings"
			}
			return ""
		},
		IsRefusal: func(err error) bool {
			return errors.Is(err, supervisor.ErrRefused) || errors.Is(err, errReapRefused)
		},
		DoneCloseGrace: polecatDoneCloseGrace,
		Now:            now,
	}
	if c := patrolScanConfig(config); c != nil {
		o.DeadSamples = c.DeadSamples
		if d, err := time.ParseDuration(c.ReportWindow); err == nil && d > 0 {
			o.ReportWindow = d
		}
		if wc := c.WorktreeCleanup; wc.IsEnabled() {
			o.Reap = &patrolscan.ReapOptions{
				DryRun:      wc.IsDryRun(),
				Grace:       wc.Grace(),
				ParkedGrace: wc.ParkedGrace(),
				MaxPerTick:  wc.Cap(),
			}
		}
	}
	return o
}

// patrolScanRunOptions is the tick's options: the config-derived ones plus
// the readings that need the host.
func (d *Daemon) patrolScanRunOptions(env *patrolScanHost) patrolscan.Options {
	op, opErr := env.operatorIdentities()
	opts := patrolScanOptions(d.patrol(), op, opErr, d.clk().Now)
	// The pool's cap, read here rather than in patrolScanOptions: it needs the
	// host's tmux reading, and it is the same cap a sling answers to
	// (gt-02tcp).
	opts.SeatCap = env.seatCap
	// The crash detector's own read of a seat's last done, so the tick and the
	// detector agree on a turn whose bead has not closed yet (gt-iwgbd).
	opts.DoneAge = env.doneAge
	// The stand-in for an unreadable ledger file outlives the tick: it is the daemon's.
	opts.MemoryLedger = d.patrolScanMemoryLedger()
	return opts
}

// patrolScanActiveForRig reports whether the tick owns polecat recovery in
// rigName: the patrol is on and the rig is in its rigs list (or the list is
// empty).
func (d *Daemon) patrolScanActiveForRig(rigName string) bool {
	if !d.isPatrolActive("patrol_scan") {
		return false
	}
	rigs := GetPatrolRigs(d.patrol(), "patrol_scan")
	if len(rigs) == 0 {
		return true
	}
	for _, r := range rigs {
		if r == rigName {
			return true
		}
	}
	return false
}

// triggerPatrolScan starts one tick on its own goroutine unless one is
// already running. It reports whether a tick started.
func (d *Daemon) triggerPatrolScan() bool {
	if !d.patrolScanRunning.CompareAndSwap(false, true) {
		d.logger.Printf("patrol_scan: previous tick still running, skipping")
		return false
	}
	d.patrolScanCycles.Add(1)
	go func() {
		defer d.patrolScanCycles.Done()
		defer d.patrolScanRunning.Store(false)
		defer d.recoverPatrolPanic("patrol_scan")
		d.runPatrolScan()
	}()
	return true
}

// runPatrolScan scans every rig the tick covers, one rig at a time: restarts
// are serialized so a mass death cannot raise a burst of sessions at once.
func (d *Daemon) runPatrolScan() {
	d.runPatrolScanOn(&patrolScanHost{d: d, gateCheck: d.patrolScanGateRunner})
}

// runPatrolScanOn is runPatrolScan against env, the host the tick reads through.
func (d *Daemon) runPatrolScanOn(env *patrolScanHost) {
	if !d.isPatrolActive("patrol_scan") || d.config == nil {
		return
	}
	ledger := patrolscan.NewFileLedger(patrolscan.LedgerPath(d.config.TownRoot), 7*24*time.Hour)
	scanner := patrolscan.New(env, ledger, d.patrolScanRunOptions(env))
	rigs := d.getPatrolRigs("patrol_scan")
	// The run is dated when the pass began, not when it ended: the record is
	// what the next pass's due check counts from, so recording the end would
	// add the whole pass to the interval every time.
	started := d.clk().Now()
	for _, rigName := range rigs {
		if d.ctx != nil && d.ctx.Err() != nil {
			return
		}
		// Read each slung seat's agent record before the tick judges the rig's
		// seats, so a turn that ended is recorded before the seat can be slung
		// again (gt-0e4kqg).
		d.readSlungSeats(env, rigName)
		report := scanner.Tick(rigName)
		d.holdPatrolRestartRuns(rigName, report)
		d.endPatrolRestartScan(rigName)
		for _, line := range report.Lines() {
			d.logger.Printf("patrol_scan: %s", line)
		}
		d.reapAlertsIfEnabled(rigName, report, ledger)
	}
	d.nudgeClosedEscalations(env, rigs)
	checks := d.patrolScanTimerGates(env, rigs)
	ghChecks := d.patrolScanGHGates(env, rigs)
	checks.attempted += ghChecks.attempted
	checks.answered += ghChecks.answered
	// The scans and gate checks are done, so record the run before the
	// housekeeping tail: a daemon restart during the tail must not lose a run
	// that did the tick's work (gt-obqc4k). gt jobs reads the row as never_run
	// until one is (gt-xittvy); the early returns above, and a tick whose every
	// gate check failed, are not runs. The tail still runs for a failed tick.
	if checks.allFailed() {
		d.logger.Printf("patrol_scan: every gate check failed; not recording the run")
	} else {
		d.recordPatrolRun(&d.patrolScanRun, "patrol_scan", started)
	}
	d.patrolScanRogueBD()
	env.patrolScanSandboxRecords()
	env.dropMovedOnKeptSeats()
}

// gateCheckTally counts the gate checks one tick attempted and how many
// databases answered; a tick where none answered is not a run (gt-xittvy).
type gateCheckTally struct{ attempted, answered int }

func (t *gateCheckTally) add(answered bool) {
	t.attempted++
	if answered {
		t.answered++
	}
}

func (t gateCheckTally) allFailed() bool { return t.attempted > 0 && t.answered == 0 }

// patrolScanTimerGates resolves elapsed timer gates in the town database and
// in each scanned rig's (the deacon's gate-evaluation step and the witness's
// check-timer-gates step). `bd gate check` resolves a timer gate whose
// timeout has passed; it never escalates one.
func (d *Daemon) patrolScanTimerGates(h *patrolScanHost, rigs []string) gateCheckTally {
	return d.patrolScanGateCheck(h, rigs, "timer")
}

// ghGateInterval is how often the tick evaluates GitHub gates. A check with a
// gh gate open shells out to `gh` over the network, so it runs on its own slow
// cadence rather than on the two-minute tick; with none open it is one query
// per database.
const ghGateInterval = time.Hour

// patrolScanGHGates evaluates the GitHub gates (gh:run, gh:pr). The deacon's
// gate-evaluation step deferred them to a separate step that never existed, so
// before this no step in any patrol evaluated one (gt-4k3fj.6.2). It resolves
// a gate whose run succeeded and leaves a failed one open; the tick sends no
// mail, so escalation stays the operator's.
//
// Each database keeps its own last run. bd reads one database per call, so a
// database whose check failed has had none of its gates evaluated and stays due
// for the next tick, while one that answered spends its hour. A single record
// for all of them either held the failed database's gates for the interval or,
// to avoid that, re-ran every database's `gh` check on each tick for as long
// as one stayed down (gt-oyrav, gt-kp9fo, gt-96bsu).
func (d *Daemon) patrolScanGHGates(h *patrolScanHost, rigs []string) gateCheckTally {
	now := d.clk().Now()
	var checks gateCheckTally
	for _, rigName := range append([]string{""}, rigs...) {
		patrol := ghGatesPatrol(rigName)
		mem := d.ghGatesRunMemory(patrol)
		if due := evaluatePatrolDue(d.config.TownRoot, patrol, mem.last(), now, ghGateInterval); !due.due {
			continue
		}
		answered := d.patrolScanGateCheckDB(h, rigName, "gh")
		checks.add(answered)
		if !answered {
			d.logger.Printf("patrol_scan: %s: gh gates: the gate check failed; not recording the run", gateCheckWhere(rigName))
			continue
		}
		d.recordPatrolRun(mem, patrol, now)
	}
	return checks
}

// ghGatesRunMemory returns the in-memory last-run time of one database's gh
// gate check, keyed as its persisted record is.
func (d *Daemon) ghGatesRunMemory(patrol string) *patrolLastRunMemory {
	mem, _ := d.ghGatesRun.LoadOrStore(patrol, &patrolLastRunMemory{})
	return mem.(*patrolLastRunMemory)
}

// ghGatesPatrol is the last-run key for one database's gh gate check ("" is the
// town's). The town keeps the key the check had when one record covered every
// database, so an upgrade does not re-run an hour already spent.
func ghGatesPatrol(rigName string) string {
	if rigName == "" {
		return "patrol_scan_gh_gates"
	}
	return "patrol_scan_gh_gates:" + rigName
}

// gateCheckWhere names a gate-check database in the log.
func gateCheckWhere(rigName string) string {
	if rigName == "" {
		return "town"
	}
	return rigName
}

// patrolScanGateCheck runs `bd gate check --type=<gateType>` over the town
// database and each scanned rig's. Every database is checked even when an
// earlier one failed; the tally says which answered.
func (d *Daemon) patrolScanGateCheck(h *patrolScanHost, rigs []string, gateType string) gateCheckTally {
	var checks gateCheckTally
	for _, rigName := range append([]string{""}, rigs...) {
		checks.add(d.patrolScanGateCheckDB(h, rigName, gateType))
	}
	return checks
}

// patrolScanGateCheckDB runs the gate check over one database ("" is the
// town's), logging what bd resolved. It reports whether bd answered: a database
// whose call failed has had none of its gates evaluated.
func (d *Daemon) patrolScanGateCheckDB(h *patrolScanHost, rigName, gateType string) bool {
	where := gateCheckWhere(rigName)
	line, err := h.gateCheckReport(rigName, gateType)
	if err != nil {
		d.logger.Printf("patrol_scan: %s: %s gate check failed: %v", where, gateType, err)
		return false
	}
	if line != "" {
		d.logger.Printf("patrol_scan: %s: %s gates: %s", where, gateType, line)
	}
	return true
}

// rogueBDInterval is how often the rogue bd walk runs: rare event, bounded
// walk, persisted cadence so daemon restarts do not re-run it.
const rogueBDInterval = time.Hour

// patrolScanRogueBD runs the rogue bd check when it is due (the deacon's
// rogue-bd-check step). Findings are neutralized and escalated to the
// operator; an inconclusive walk is escalated too, never logged as clean.
func (d *Daemon) patrolScanRogueBD() {
	now := d.clk().Now()
	if due := evaluatePatrolDue(d.config.TownRoot, "patrol_scan_rogue_bd", d.rogueBDRun.last(), now, rogueBDInterval); !due.due {
		return
	}
	r := patrolscan.CheckRogueBD(patrolscan.RogueBDAggregates(d.config.TownRoot), patrolscan.RogueBDOptions{
		PathDirs:      filepath.SplitList(os.Getenv("PATH")),
		IsBuildOutput: gitIgnoredBDBuildOutput,
	})
	d.recordPatrolRun(&d.rogueBDRun, "patrol_scan_rogue_bd", now)
	if r.Clean() {
		d.logger.Printf("patrol_scan: rogue bd check: clean (%d candidate(s), all build output)", len(r.Candidates))
		return
	}
	for _, f := range r.Findings() {
		line := fmt.Sprintf("rogue bd %s: %s (%s)", f.Path, f.Verdict, f.Detail)
		d.logger.Printf("patrol_scan: %s", line)
		d.escalateAlert("rogue-bd:"+f.Path, "patrol-scan", line+". A bd inside an agent worktree can migrate a production database; find who put it there.")
	}
	if len(r.WalkErrors) > 0 {
		line := fmt.Sprintf("rogue bd check INCONCLUSIVE: %d unreadable path(s), first: %s", len(r.WalkErrors), r.WalkErrors[0])
		d.logger.Printf("patrol_scan: %s", line)
		d.escalateAlert("rogue-bd:inconclusive", "patrol-scan", line)
	}
}

// gitIgnoredBDBuildOutput reports whether path is the git-ignored build
// output of a worktree that carries cmd/bd (the beads repo's own `make
// build`), which is by design (gt-5zsc). Any git failure, including a file
// outside a worktree, is an error: the candidate is then left alone and
// escalated as unclassified, never neutralized on a guess.
func gitIgnoredBDBuildOutput(path string) (bool, error) {
	dir := filepath.Dir(path)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	top, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return false, fmt.Errorf("git rev-parse in %s: %w", dir, err)
	}
	root := strings.TrimSpace(string(top))
	if !bdSourceTree(root) {
		return false, nil
	}
	err = exec.CommandContext(ctx, "git", "-C", dir, "check-ignore", "-q", path).Run()
	if err == nil {
		return true, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return false, nil // exit 1 is git's "not ignored" answer, not a failure
	}
	return false, fmt.Errorf("git check-ignore %s: %w", path, err)
}

// bdSourceTree reports whether root carries the bd source directory. A stat
// that fails for any reason reads as "carries it": the caller then asks git
// whether the binary is ignored build output, so an unreadable tree can only
// make a candidate by-design or unknown, never a false finding.
func bdSourceTree(root string) bool {
	fi, err := os.Stat(filepath.Join(root, "cmd", "bd"))
	return err != nil && !errors.Is(err, os.ErrNotExist) || err == nil && fi.IsDir()
}

// patrolScanHost implements patrolscan.Env for the daemon.
type patrolScanHost struct {
	d *Daemon
	// cleanupSandbox is session.CleanupSandboxWith over the real deleter when
	// nil: a seam for the unit tier, which has no gateway.
	cleanupSandbox func(townRoot, sessionName string) error
	// listOriginBranches is polecat.ListOriginPolecatBranches when nil: a seam
	// for the unit tier, which cannot start git.
	listOriginBranches func(rigRoot string) ([]string, error)
	// openRecoveryBeads is the routed bd client when nil: a seam for the unit
	// tier, which cannot start bd.
	openRecoveryBeads func(env []string) beads.Client
	// openHandBackRecord is handBackRecordFor(h.town()) when nil: a seam for the
	// unit tier, which needs a record whose write fails.
	openHandBackRecord func(townRoot string) (*handBackRecord, error)
	// gitState is polecat.ProbeLiveGitState when nil: a seam for the unit
	// tier, which cannot start git.
	gitState func(worktreePath string) polecat.LiveGitState
	// gateCheck is one database's `bd gate check --type=<gateType>` when nil:
	// a seam for the unit tier, which cannot start bd.
	gateCheck func(rig, gateType string) (string, error)
	// reapBatches caches each rig's check-recovery-batch for the life of this
	// host, which is one tick: the reap pass asks for a verdict on every
	// session-less seat, and one bulk sweep must answer them all.
	reapBatches map[string]reapBatch
	// reapClaims caches each rig's non-terminal bead listing for this tick:
	// every seat with a branch asks whether a bead claims it, and one
	// listing answers them all.
	reapClaims map[string]reapClaim
	// seatFacts reads a seat's intent-record facts when nil: seatfacts.Read. A
	// seam for the unit tier, which supplies a record rather than writing one
	// into a town.
	seatFacts func(townRoot string, s intent.Seat) (seatfacts.Facts, error)
	// clearClaim gives a dead seat's claim on a bead back when nil:
	// intent.ClearClaim. A seam so the unit tier can drive the failed clear,
	// which a town's filesystem need not produce (gt-a8zb60).
	clearClaim func(townRoot string, s intent.Seat, bead, actor string, now time.Time) (bool, error)
	// sandboxExists asks the gateway whether it has a sandbox called name when
	// nil: a seam for the unit tier, which has no gateway.
	sandboxExists func(gateway, name string) (bool, error)
	// removeSandboxRecord is session.CleanupSandboxWith(nil, ...) when nil: a
	// seam for the unit tier's removal failure.
	removeSandboxRecord func(townRoot, name string) error
	// removeKeptSeat is removeKeptSandboxSeat when nil: a test sets it to make a
	// kept record's removal fail without relying on file permissions (a root
	// process ignores them).
	removeKeptSeat func(townRoot, rig, name string) error
	// removeSeatIntent is intent.Remove when nil: a test sets it to fail an orphan's
	// record removal and counts its calls over two passes (gt-m4h07i).
	removeSeatIntent func(townRoot string, s intent.Seat) error
	// removeSandboxSeatDirs is polecat.RemoveSandboxSeatHostDirs when nil: the
	// step that ends a finished sandbox seat, a seam for the unit tier, which
	// cannot start git (gt-sefzt). It reports whether any directory was
	// deleted, so a removal that fails halfway is logged as one.
	removeSandboxSeatDirs func(rigPath, rigName, name string) (bool, error)
	// sandboxStatus asks a gateway for a sandbox's phase when nil:
	// session.GatewaySandboxPhase. A seat end reads an errored sandbox through it
	// (gt-jhoi1).
	sandboxStatus func(gateway, name string) (sandbox.Status, error)
	// podOOMRun runs one `kubectl` argv when nil: the real command, which the
	// caller bounds. A seam for the unit tier, which starts no process (gt-g6dpyl).
	podOOMRun func(argv []string) ([]byte, error)
	// podOOMGetenv reads the environment that picks the pod read's kubeconfig
	// when nil: os.Getenv (gt-g6dpyl).
	podOOMGetenv func(string) string
	// podOOMReads counts the seat pod read requests this host has answered (gt-bn9vu8).
	podOOMReads int
	// sandboxDeleter deletes a sandbox and its record when nil:
	// session.SandboxDeleter. A seat end removes an errored sandbox through it.
	sandboxDeleter func(townRoot string, rec session.SandboxRecord) error
	// sandboxSubmittedDeleter deletes a submitted seat's sandbox and record when
	// nil: session.SandboxDeleterStoppingOnCopyFailure, which stops on a failed
	// transcript copy. A seam for the unit tier, which has no gateway (gt-6lzzae).
	sandboxSubmittedDeleter func(townRoot string, rec session.SandboxRecord) error
	// sandboxOutboxCopy copies a sandbox seat's outbox files to the host when
	// nil: session.CopySandboxSeatOutbox. The seat end runs it before it deletes
	// the sandbox holding them, and a copy that fails keeps the seat
	// (gt-c6tofd). A seam for the unit tier, which has no gateway to copy from.
	sandboxOutboxCopy func(townRoot string, rec session.SandboxRecord) error
	// noSandboxDeleterLinked stands in for a binary that linked no record
	// deleter, so session.SandboxDeleter is nil. It is false in every binary
	// that imports session, whose init installs the hook; the unit tier sets it
	// to drive the record pass's refusal, which nothing else can reach
	// (gt-vyo6o0).
	noSandboxDeleterLinked bool
	// sandboxEndedMarker asks a held sandbox whether its ended marker is set
	// when nil: session.SandboxEndedMarkerPresent. A seam for the unit tier,
	// which has no gateway to exec in (gt-yck7hz).
	sandboxEndedMarker func(gateway, name string) (bool, error)
	// readEscalations reads the rig's escalations when nil: h.PolecatEscalations (gt-08u2ka).
	readEscalations func(rig string) ([]patrolscan.Escalation, error)
	// sandboxSeatLock takes a polecat's seat lock when nil:
	// polecat.WithSandboxSeatLock. The record pass holds it around a held
	// sandbox's delete, so it cannot race the landing's own end on one record
	// (gt-0vb2fy). A seam for a lock that is busy, which the unit tier cannot
	// wait out.
	sandboxSeatLock func(rigPath, name string, fn func() error) error
	// writePendingSeatEnd is writePendingSandboxSeatEnd when nil: it records a
	// seat kept for the jev_rules ask so a later pass offers its end again
	// (gt-381oj). A seam for the write that fails, which a town's filesystem
	// need not produce.
	writePendingSeatEnd func(townRoot, rig, name string, landing sandboxSeatLanding) error
	// landedTurnEnd is recordLandedTurnEnd when nil: it records a landed
	// file-mode seat's finished turn. A seam for the write that fails, which a
	// town's filesystem need not produce (gt-an1h38).
	landedTurnEnd func(townRoot string, seat intent.Seat, beadID string, now time.Time) error
	// setCleanupStatus is intent.SetCleanupStatus when nil: it records the clean
	// status a rejected seat's end leaves on its intent record (gt-e60dy6). A
	// seam for the write that fails, which a town's filesystem need not produce.
	setCleanupStatus func(townRoot string, s intent.Seat, status, actor string, now time.Time) error
	// keptSeatWrite is writeKeptSandboxSeat when nil: it records the gateway keep
	// of a seat, so the tally's alarm is raised when the write fails (gt-7h38pd).
	// A seam for the write that fails, which a town's filesystem need not produce.
	keptSeatWrite func(townRoot, rig, name string, rec keptSandboxSeatRecord) error
	// seatUsage is the seam of the work usage record a sandbox seat's end
	// writes (sandbox_seat_usage.go). Its zero value reads no transcripts: the
	// production seat end wires the lister (sandboxSeatEnder).
	seatUsage seatUsageHook
	// sandboxRecordBudget is the records one record pass may check, each a tmux
	// probe and, unless a live session answers, a gateway question: 20
	// (sandboxRecordsPerTick) when zero. A seam so the bound test writes few
	// records.
	sandboxRecordBudget int
	// asks is the tick's one budget of gateway questions, set when the record
	// pass starts; the record walk and the kept-record drop pass draw on it.
	asks *gatewayAskBudget
	// sandboxRecordRead is session.ReadSandboxRecord when nil: a seam so a row can
	// write a sandbox record between the drop pass's two reads of it.
	sandboxRecordRead func(townRoot, name string) (session.SandboxRecord, bool, error)
	// unrecordedLogged is set once the census has listed the polecats that
	// record no agent. The host lives one tick (patrol_scan.go), so each tick
	// logs them once however many restarts ask.
	unrecordedLogged bool
	// polecatDirCap reads a rig's polecat directory cap when nil:
	// polecatDirCapFor, the same number a sling admits against. A seam for the
	// unit tier, whose temp town carries no rig registry (gt-xlazq).
	polecatDirCap func(rigName string) (int, error)
}

var _ patrolscan.Env = (*patrolScanHost)(nil)
var _ patrolscan.TrimEnv = (*patrolScanHost)(nil)

func (h *patrolScanHost) town() string { return h.d.config.TownRoot }

// operatorIdentities reads the operator identities the town settings name, so
// the hold rule reserves a bead assigned to one (gt-ywuip). A read that fails
// is returned as the error, so the hold rule can fail closed instead of
// treating the failed read as an empty list; the error is logged once here, per
// tick, and the tick does not stop for it.
func (h *patrolScanHost) operatorIdentities() (*agentconfig.OperatorConfig, error) {
	op, err := agentconfig.LoadOperatorConfig(h.town())
	if err != nil {
		if h.d.logger != nil {
			h.d.logger.Printf("patrol_scan: could not read operator.names from the town settings (%v); every assigned bead is held", err)
		}
		return nil, err
	}
	return op, nil
}

func (h *patrolScanHost) seat(rig, name string) supervisor.Seat {
	return supervisor.SeatIn(h.d.prefixRegistry(), rig, constants.RolePolecat, name)
}

func (h *patrolScanHost) sessionName(rig, name string) string {
	return session.PolecatSessionName(h.d.prefixRegistry().PrefixForRig(rig), name)
}

// OutboxResultPending answers whether the seat's sandbox holds an unapplied outbox result (gt-nsn0is).
func (h *patrolScanHost) OutboxResultPending(rig, name string) (bool, error) {
	sessionName := h.sessionName(rig, name)
	rec, sandboxed, err := h.d.readSandboxRecordFor(h.town(), sessionName)
	if err != nil || !sandboxed {
		return false, err
	}
	probe := h.d.sandboxOutboxResultPresent
	if probe == nil {
		probe = session.SandboxOutboxResultPresent
	}
	present, err := probe(rec.Gateway, sessionName)
	return present && err == nil, err
}

// MoveOutboxAside moves the seat's leftover sandbox outbox aside under tag, raising a failed read of the seat's sandbox record or a failed move under the seat's own "#aside" key, apart from its apply failure (gt-w13oi1, gt-d786r0, gt-mxum24).
func (h *patrolScanHost) MoveOutboxAside(rig, name, tag string) error {
	sessionName := h.sessionName(rig, name)
	seat := rig + "/" + name + "#aside"
	rec, sandboxed, err := h.d.readSandboxRecordFor(h.town(), sessionName)
	if err != nil {
		h.d.noteOutboxApplyFailed(rig, seat, tag, "the seat's sandbox record could not be read, so its leftover outbox result was not moved aside")
		return err
	}
	if !sandboxed {
		return nil
	}
	move := h.d.sandboxOutboxMoveAside
	if move == nil {
		move = session.SandboxOutboxMoveAside
	}
	if err := move(rec.Gateway, sessionName, tag); err != nil {
		h.d.noteOutboxApplyFailed(rig, seat, tag, "the leftover outbox result could not be moved aside before the seat's resume: "+err.Error())
		return err
	}
	h.d.clearOutboxApplyFailed(seat)
	return nil
}

func (h *patrolScanHost) Polecats(rig string) ([]string, error) {
	names, err := listPolecatWorktrees(filepath.Join(h.town(), rig, "polecats"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // a rig with no polecats directory has no polecats
	}
	return names, err
}

func (h *patrolScanHost) Intent(rig, name string) (intent.Record, error) {
	return intent.Read(h.town(), supervisor.IntentSeat(h.seat(rig, name)))
}

// recordLandedTurn records a landed file-mode seat's finished turn through
// landedTurnEnd when set, recordLandedTurnEnd when nil, and returns the error
// unchanged (gt-an1h38).
func (h *patrolScanHost) recordLandedTurn(rig, name, beadID string) error {
	write := h.landedTurnEnd
	if write == nil {
		write = recordLandedTurnEnd
	}
	return write(h.town(), supervisor.IntentSeat(h.seat(rig, name)), beadID, h.d.clk().Now())
}

func (h *patrolScanHost) Assess(rig, name string) liveness.Result {
	return h.d.assessSeat(h.seat(rig, name), liveness.Input{})
}

// CloseDeadSpan ends the attempt a confirmed-dead seat left open on bead at at
// (patrolscan.SpanEnv). The span log is the town's JSONL under .runtime, so the
// write costs no bd call, and a seat with no open attempt writes nothing.
//
// bead and seat reach a log filename only inside spans, whose validateBead
// keeps a bead id a single path component and whose End rejects an empty seat.
func (h *patrolScanHost) CloseDeadSpan(bead, seat string, reason spans.Reason, at time.Time) error {
	_, err := spans.New(spans.DefaultDir(h.town()), nil).EndOpen(bead, seat, reason, at)
	return err
}

// The patrol closes a dead seat's span through SpanEnv, an optional extension
// of Env: a host that stops implementing it would otherwise fail the cast and
// silently leave every dead attempt open.
var _ patrolscan.SpanEnv = (*patrolScanHost)(nil)

// The patrol moves a stopped seat's leftover outbox aside through
// OutboxAsideEnv, an optional extension of Env: a host that stops implementing
// it would fail the scanner's cast and silently leave the seat skipped behind a
// pending result nothing applies.
var _ patrolscan.OutboxAsideEnv = (*patrolScanHost)(nil)

// readBeads is the read-only client for rig's database (pinned), or routed
// from the town root for rig "" or a rig with no directory.
func (h *patrolScanHost) readBeads(rig string) workBeadReader {
	env := bdReadOnlyRoutingEnv(h.town())
	if rig != "" {
		env = h.d.workBeadsEnv(rig)
	}
	return h.d.workBeads(env, patrolScanBdTimeout)
}

// gateCheckReport runs one database's gate check for gateType through the
// beads seam, or through the unit tier's substituted check.
func (h *patrolScanHost) gateCheckReport(rig, gateType string) (string, error) {
	if h.gateCheck != nil {
		return h.gateCheck(rig, gateType)
	}
	return h.gateCheckBeads(rig).GateCheck(gateType)
}

// gateCheckBeads is the mutating bd client for one database's gate check:
// pinned to rig's database, or routed from the town root for rig "" or a rig
// with no directory.
func (h *patrolScanHost) gateCheckBeads(rig string) beads.Client {
	return beads.NewPlain(h.town(), gateCheckEnv(h.town(), rig), beads.WithBin(h.d.bdPathOrDefault())).WithTimeout(patrolScanBdTimeout).WithProcessGroup()
}

// gateCheckEnv is the environment of one database's gate check: pinned to the
// rig's own database when rig names one under townRoot, and routed from the
// town root otherwise (rig "" or a rig with no directory).
func gateCheckEnv(townRoot, rig string) []string {
	env := bdMutationRoutingEnv(townRoot)
	if rig != "" {
		if rigDir := beads.GetRigDirForName(townRoot, rig); rigDir != "" {
			base := agentconfig.NormalizeConfiguredDoltEnv(os.Environ(), townRoot)
			env = beads.BuildMutationPinnedBDEnv(base, beads.ResolveBeadsDir(rigDir))
		}
	}
	return env
}

// issueWork is the slice of a work bead the tick reads.
func issueWork(is *beads.Issue) patrolscan.Work {
	w := patrolscan.Work{ID: is.ID, Status: is.Status, Assignee: is.Assignee, Labels: is.Labels, Design: is.Design, Notes: is.Notes}
	if t, err := time.Parse(time.RFC3339, is.UpdatedAt); err == nil {
		w.UpdatedAt = t
	}
	if f := beads.ParseAttachmentFields(&beads.Issue{Description: is.Description}); f != nil {
		w.AttachedMolecule = f.AttachedMolecule
	}
	return w
}

// listByStatus lists the rig's beads in the given statuses, optionally for
// one assignee. Any failed status makes the whole answer an error: the
// failed status may be the one holding the work.
func (h *patrolScanHost) listByStatus(rig, assignee string, statuses ...string) ([]*beads.Issue, error) {
	var all []*beads.Issue
	for _, status := range statuses {
		batch, err := h.readBeads(rig).List(beads.ListOptions{Status: status, Assignee: assignee, Priority: -1})
		if err != nil {
			return nil, err
		}
		all = append(all, batch...)
	}
	return all, nil
}

// AssignedWork reads the seat's live work bead, most specific status first.
// `open` is an assigned status, so it is read too: an open-assigned bead is
// still the seat's live work (gt-74cbe).
func (h *patrolScanHost) AssignedWork(rig, name string) (*patrolscan.Work, error) {
	issues, err := h.listByStatus(rig, rig+"/polecats/"+name, "hooked", "in_progress", "open")
	if err != nil {
		return nil, err
	}
	for _, is := range issues {
		if is.ID != "" {
			w := issueWork(is)
			return &w, nil
		}
	}
	return nil, nil
}

// WorkBead reads one work bead by ID. A bead bd says is not found is gone,
// not an unknown: the seat's record outlived it, and nothing is waiting to
// land (gt-xs1ni).
func (h *patrolScanHost) WorkBead(rig, id string) (*patrolscan.Work, error) {
	issue, err := h.readBeads(rig).Show(id)
	if errors.Is(err, beads.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if issue == nil {
		return nil, nil
	}
	w := issueWork(issue)
	return &w, nil
}

// BlockingDeps reads the bead's unresolved blocking dependencies through the
// dispatcher's own admission rule (sling.Admit and spec's blocked check both
// ask beads.UnresolvedBlockerIDs), so the tick releases a seat for exactly the
// edges a sling would refuse the bead over. The tick's own work read named the
// bead on this reader, so a Show that cannot answer — not found included — is
// an inconsistent read, not proof of an unblocked bead: it is returned as an
// error so the tick acts on nothing rather than resuming a blocked seat
// (gt-otb5m3 rework).
func (h *patrolScanHost) BlockingDeps(rig, id string) ([]patrolscan.WorkRef, error) {
	issue, err := h.readBeads(rig).Show(id)
	if err != nil {
		return nil, fmt.Errorf("bd show %s: %w", id, err)
	}
	if issue == nil {
		return nil, fmt.Errorf("bd show %s: no issue", id)
	}
	open := make(map[string]bool)
	for _, blockerID := range beads.UnresolvedBlockerIDs(issue.Dependencies) {
		open[blockerID] = true
	}
	if len(open) == 0 {
		return nil, nil
	}
	out := make([]patrolscan.WorkRef, 0, len(open))
	for _, dep := range issue.Dependencies {
		blockerID := beads.ExtractIssueID(dep.ID)
		if !open[blockerID] {
			continue
		}
		delete(open, blockerID) // one entry per blocker, however many edges name it
		out = append(out, patrolscan.WorkRef{ID: blockerID, Status: dep.Status})
	}
	return out, nil
}

// ClearSubmission ends the seat's submitted wait once its work bead is no
// longer submitted (the landing was pulled for rework, or a human took it):
// the record goes to stop and the ordinary path decides what the seat needs.
func (h *patrolScanHost) ClearSubmission(rig, name, workBead string) (bool, error) {
	return intent.ClearLanded(h.town(), supervisor.IntentSeat(h.seat(rig, name)), workBead, patrolscan.Actor, h.d.clk().Now())
}

// AgentRecord reads the polecat's agent record: the state, the exit type, the
// cleanup status and the last source issue. One record answers all of them,
// since they are one record of how the last turn ended.
//
// It first brings the seat's intent record up to its TURN END note
// (ingestSeatTurnEnd, gt-ril4va) and reads that record: an unreadable one
// returns its error, since a seat whose record cannot be read is not a free
// seat (gt-4g762z). When the record's facts can build the record they are the
// answer (agentRecordFromFacts, gt-o3ab78). A silent record is logged and
// answers the empty record with a nil error: the agent beads are deleted
// town-wide, so no bead is read (gt-a58nn4), and an empty State is unknown.
// The hook comes from the record alone, so a record that names no hook names
// none (gt-3wo8n6, gt-q23arx).
func (h *patrolScanHost) AgentRecord(rig, name string) (patrolscan.AgentRecord, error) {
	h.ingestSeatTurnEnd(rig, name)
	seat := supervisor.IntentSeat(h.seat(rig, name))
	facts, err := h.seatFactsReader()(h.town(), seat)
	if err != nil {
		return patrolscan.AgentRecord{}, fmt.Errorf("read the intent record of %s: %w", seat, err)
	}
	if rec, ok := agentRecordFromFacts(facts); ok {
		return rec, nil
	}
	if h.d.logger != nil {
		h.d.logger.Printf("patrol_scan: %s/%s: intent record silent (%s); no agent bead is read",
			rig, name, seatfacts.Silence(facts))
	}
	return patrolscan.AgentRecord{}, nil
}

// seatFactsReader is seatfacts.Read unless a test substituted a fake: the unit
// tier supplies the record instead of writing one into a town.
func (h *patrolScanHost) seatFactsReader() func(string, intent.Seat) (seatfacts.Facts, error) {
	if h.seatFacts != nil {
		return h.seatFacts
	}
	return seatfacts.Read
}

// PolecatEscalations reads the escalations the rig's polecat seats raised, open
// and closed, from the town database: notify.Raise files every escalation
// there (escalationBeads), whatever rig the raiser belongs to, so one read
// answers for every rig. A record another role raised is dropped here, and the
// mail carriers routed for an escalation (gt:message, which outlives it) are
// not escalations at all (IsEscalationRecord).
func (h *patrolScanHost) PolecatEscalations(rig string) ([]patrolscan.Escalation, error) {
	issues, err := h.d.escalationBeads().List(beads.ListOptions{
		Label: "gt:escalation", Status: "all", IncludeInfra: true, Priority: -1,
	})
	if err != nil {
		return nil, fmt.Errorf("bd list escalations: %w", err)
	}
	prefix := rig + "/polecats/"
	out := make([]patrolscan.Escalation, 0, len(issues))
	for _, is := range issues {
		if !beads.IsEscalationRecord(is) {
			continue
		}
		fields := beads.ParseEscalationFields(is.Description)
		if !strings.HasPrefix(strings.TrimSpace(fields.EscalatedBy), prefix) {
			continue
		}
		out = append(out, patrolscan.Escalation{
			ID:          is.ID,
			EscalatedBy: fields.EscalatedBy,
			Title:       is.Title,
			RelatedBead: fields.RelatedBead,
			Open:        !beads.IssueStatus(is.Status).IsTerminal(),
			CloseReason: is.CloseReason,
			CreatedAt:   beads.ParseIssueTime(is.CreatedAt),
			ClosedAt:    beads.ParseIssueTime(is.ClosedAt),
		})
	}
	return out, nil
}

// GitState measures the seat's worktree with the live probe: the same three
// facts the reuse verdict reads, measured now, since a recorded cleanup_status
// says what the turn that ended saw, not what the worktree holds today.
//
// The probe runs in the seat's git worktree, resolved the same way the reuse
// verdict and the checkpoint dog resolve it. Probing the polecats/<name>
// container instead — which is not a git worktree — never answered, so a seat
// whose escalation had been resolved could not reach the clean verdict and
// stayed DEGRADED (gt-okk50).
//
// A sandbox seat's work lives in its sandbox, so the host worktree is a stale
// leftover whose commits read as unpushed: the gateway's answer decides instead
// (polecat.SandboxSeatGitState, gt-b4waf). The host worktree is not resolved
// for such a seat, since a nuked seat has none.
//
// When that classification cannot be made (the agent bead or the town settings
// cannot be read), the seat is unknown rather than probed: a sandbox seat misread
// as a host seat can read clean from its stale worktree, and clearing it on that
// guess is the fail-open case. The error keeps the exit unclear until a later
// patrol can classify the seat.
func (h *patrolScanHost) GitState(rig, name string) (patrolscan.GitState, error) {
	seat, sandboxed, err := h.openshellSeat(rig, name)
	if err != nil {
		return patrolscan.GitState{}, fmt.Errorf("telling a sandbox seat from a host seat: %w", err)
	}
	var st polecat.LiveGitState
	if sandboxed {
		sessionName := h.sessionName(rig, name)
		exists, existsErr := h.sandboxStillExists(seat.gateway, sessionName)
		st = polecat.SandboxSeatGitState("", exists, existsErr, sessionName)
	} else {
		polecatsDir := filepath.Join(h.town(), rig, "polecats")
		path := resolvePolecatWorktree(polecatsDir, name, rig)
		if path == "" {
			return patrolscan.GitState{}, fmt.Errorf("no git worktree for polecat %s: tried %s",
				name, strings.Join(polecatWorktreeCandidates(polecatsDir, name, rig), ", "))
		}
		st = h.gitProbe()(path)
	}
	if st.Source != polecat.GitStateSourceLive {
		reason := st.FailedReason
		if reason == "" {
			reason = "the probe did not answer"
		}
		return patrolscan.GitState{}, errors.New(reason)
	}
	return patrolscan.GitState{
		Branch:          st.Branch,
		Dirty:           st.Dirty,
		StashCount:      st.StashCount,
		UnpushedCommits: st.UnpushedCommits,
	}, nil
}

// gitProbe is polecat.ProbeLiveGitState unless a test substituted one: the
// live probe runs git, which the unit tier cannot start.
func (h *patrolScanHost) gitProbe() func(string) polecat.LiveGitState {
	if h.gitState != nil {
		return h.gitState
	}
	return polecat.ProbeLiveGitState
}

// ClearStuckExit clears a seat's finished stuck exit and reports whether it
// did. The intent record alone decides: it answers false unless the record
// reads TurnState stuck with the exit the tick decided on (ESCALATED or
// DEFERRED), so a seat a fresh sling or a human has since taken is left
// alone. An unreadable record is an error, never a false answer: it is not a
// free seat.
func (h *patrolScanHost) ClearStuckExit(rig, name, wantExit string) (bool, error) {
	seat := supervisor.IntentSeat(h.seat(rig, name))
	facts, err := h.seatFactsReader()(h.town(), seat)
	if err != nil {
		return false, fmt.Errorf("read the intent record of %s: %w", seat, err)
	}
	if !strings.EqualFold(strings.TrimSpace(facts.TurnState), "stuck") ||
		!strings.EqualFold(strings.TrimSpace(facts.ExitType), strings.TrimSpace(wantExit)) {
		return false, nil
	}
	if err := intent.ClearTurnEnd(h.town(), seat, wantExit, patrolscan.Actor, h.d.clk().Now()); err != nil {
		return false, fmt.Errorf("clearing the intent record of %s: %w", seat, err)
	}
	return true, nil
}

func (h *patrolScanHost) Heartbeat(rig, name string) *patrolscan.Heartbeat {
	hb := polecat.ReadSessionHeartbeat(h.town(), h.sessionName(rig, name))
	if hb == nil {
		return nil
	}
	return &patrolscan.Heartbeat{State: string(hb.State), At: hb.Timestamp}
}

// Restart restarts a seat through the supervisor and records how the attempt
// ended for the seat's patrol-restart run (gt-6hhp8).
func (h *patrolScanHost) Restart(rig, name, reason string) error {
	err := h.d.sup().Restart(h.seat(rig, name), reason, patrolscan.Actor)
	h.d.notePatrolRestart(rig, name, err)
	return err
}

// EscalatedRestartFailed counts one failed restart of a seat the scan resumed
// on its closed escalation, for bead, and returns how many in a row have
// failed for that bead (gt-wia9ff). From the third failure one alert names the
// seat and the last failure, while this process holds none open for the seat;
// a raise the town refuses is logged and tried by the next failure.
func (h *patrolScanHost) EscalatedRestartFailed(rig, name, bead, cause string) int {
	d := h.d
	key := patrolRestartKey(rig, name)
	d.patrolRestartFailsMu.Lock()
	if d.patrolRestartEscalated == nil {
		d.patrolRestartEscalated = map[string]int{}
	}
	d.patrolRestartEscalated[key+"|"+bead]++
	n := d.patrolRestartEscalated[key+"|"+bead]
	raise := n >= 3 && !d.patrolRestartEscalatedRaised[key]
	d.patrolRestartFailsMu.Unlock()
	if !raise {
		return n
	}
	if err := d.escalateAlertErr(patrolRestartEscalatedKey(rig, name), "patrol-restart", fmt.Sprintf(
		"%s/%s: the patrol scan could not resume the seat on its closed escalation, %d restarts in a row failed; the last failure: %s",
		rig, name, n, cause)); err != nil {
		d.logger.Printf("patrol scan: the alert for %s/%s on bead %s was not raised: %v", rig, name, bead, err)
		return n
	}
	d.patrolRestartFailsMu.Lock()
	if d.patrolRestartEscalatedRaised == nil {
		d.patrolRestartEscalatedRaised = map[string]bool{}
	}
	d.patrolRestartEscalatedRaised[key] = true
	// A failure this process raised an alert for owes the seat's clear (see
	// notePatrolRestart).
	delete(d.patrolRestartCleared, key)
	d.patrolRestartFailsMu.Unlock()
	return n
}

// patrolRestartFailure is one seat's run of consecutive failed patrol-scan
// restarts: the cause they share and how many scans ended on it.
type patrolRestartFailure struct {
	cause string
	scans int
}

// patrolRestartDiverged marks a failed patrol restart whose cause is a refused
// push of a branch that diverged from origin. The restart's child reports its
// failure as text only, so restartPolecatSession sets this where it reads that
// text, and notePatrolRestart decides on the type rather than on the text
// (gt-qoqxzi). Its text is the failure the executor built, unchanged, so an
// alert names the cause the child gave.
type patrolRestartDiverged struct{ err error }

func (e *patrolRestartDiverged) Error() string { return e.err.Error() }
func (e *patrolRestartDiverged) Unwrap() error { return e.err }

// patrolRestartChildDiverged reports whether a failed restart's child error
// block names a branch that diverged from origin. A failure can mention
// session.BranchDivergedMarker without being the divergence, so the match also
// requires the word "branch" two fields before the marker: the shape
// session.BranchDivergedError renders is "branch <ref> <marker>", and a git ref
// holds no whitespace (gt-qoqxzi).
func patrolRestartChildDiverged(childErr string) bool {
	for {
		before, rest, ok := strings.Cut(childErr, session.BranchDivergedMarker)
		if !ok {
			return false
		}
		if fields := strings.Fields(before); len(fields) >= 2 && fields[len(fields)-2] == "branch" {
			return true
		}
		childErr = rest
	}
}

// patrolRestartKey is the alert key a seat's repeated restart failure is
// filed under. One key per seat, so a condition that lasts across many
// scans leaves one open escalation behind, as the stable keys of the other
// patrol readers do (gt-vwry).
func patrolRestartKey(rig, name string) string {
	return "patrol-restart:" + rig + "/" + name
}

// patrolRestartEscalatedKey is the alert key a seat's failed restarts on its
// closed escalation are filed under: one key per seat (gt-wia9ff).
func patrolRestartEscalatedKey(rig, name string) string {
	return "patrol-restart-escalated:" + rig + "/" + name
}

// notePatrolRestart records how one patrol scan's restart attempt ended for a
// seat and escalates a seat whose restart has failed with the same cause on
// two consecutive scans, naming the seat and the cause (gt-6hhp8). A failure
// holding a patrolRestartDiverged escalates on its first failed scan
// (gt-mqxa26).
//
// The alert clears on the first restart that succeeds, and only that clears
// it: a cause that changes is a different failure and is escalated again from
// its own second scan. The success also ends the seat's run of failed restarts
// on its closed escalation, and clears the alert that run raised, if this
// process raised one; an earlier process's alert stays open (gt-wia9ff).
// A refusal is an attempt that started nothing, so it neither starts nor ends
// a run, and the supervisor escalates its own refusals under their own keys.
//
// A success clears the seat's key unless this process has already cleared it
// and has seen no failed restart of the seat since. The alert lives in the
// town, so one raised before a daemon restart is still open while the memory
// of it is gone: the first success of a new process clears it whether or not
// this process raised it (gt-eu4ij). A failure is the only way this process
// raises an alert, so a failure forgets the clear. The key names the seat, so
// the clear closes no other seat's alert, and notify.Clear documents that a key
// with nothing open under it clears with no error. A clear the town refuses is
// not remembered, so the next success tries it again (gt-7tz5f).
func (d *Daemon) notePatrolRestart(rig, name string, err error) {
	var diverged *patrolRestartDiverged
	divergedRestart := errors.As(err, &diverged)
	key := patrolRestartKey(rig, name)
	d.patrolRestartFailsMu.Lock()
	if d.patrolRestartTried == nil {
		d.patrolRestartTried = map[string]bool{}
	}
	d.patrolRestartTried[key] = true
	if err == nil {
		delete(d.patrolRestartFails, key)
		// The "|" ends the seat's name, so a seat named goose2 keeps its
		// counts when goose succeeds (gt-wia9ff).
		for countKey := range d.patrolRestartEscalated {
			if strings.HasPrefix(countKey, key+"|") {
				delete(d.patrolRestartEscalated, countKey)
			}
		}
		owed := !d.patrolRestartCleared[key]
		// Only an escalated alert this process raised is named (gt-wia9ff).
		keys := []string{key}
		if d.patrolRestartEscalatedRaised[key] {
			keys = append(keys, patrolRestartEscalatedKey(rig, name))
		}
		d.patrolRestartFailsMu.Unlock()
		if !owed || d.clearAlertsErr("restarting "+rig+"/"+name+" succeeded again", keys...) != nil {
			return
		}
		d.patrolRestartFailsMu.Lock()
		if d.patrolRestartCleared == nil {
			d.patrolRestartCleared = map[string]bool{}
		}
		d.patrolRestartCleared[key] = true
		delete(d.patrolRestartEscalatedRaised, key)
		d.patrolRestartFailsMu.Unlock()
		return
	}
	if errors.Is(err, supervisor.ErrRefused) {
		d.patrolRestartFailsMu.Unlock()
		return
	}

	cause := err.Error()
	if d.patrolRestartFails == nil {
		d.patrolRestartFails = map[string]patrolRestartFailure{}
	}
	last := d.patrolRestartFails[key]
	if last.cause == cause {
		last.scans++
	} else {
		last = patrolRestartFailure{cause: cause, scans: 1}
	}
	d.patrolRestartFails[key] = last
	// A diverged branch is escalated on its first failed scan: the seat cannot
	// land until someone reads the two heads, and a second scan may never come
	// (gt-mqxa26). Any other cause waits for its second scan.
	threshold := 2
	if divergedRestart {
		threshold = 1
	}
	escalate := last.scans == threshold
	delete(d.patrolRestartCleared, key)
	d.patrolRestartFailsMu.Unlock()

	if !escalate {
		return
	}
	if last.scans == 1 {
		// A cause escalated on its first failed scan has no run of consecutive
		// scans to name (gt-qoqxzi).
		d.escalateAlert(key, "patrol-restart", fmt.Sprintf(
			"%s/%s: the patrol scan could not restart the seat: %s", rig, name, cause))
		return
	}
	d.escalateAlert(key, "patrol-restart", fmt.Sprintf(
		"%s/%s: the patrol scan could not restart the seat on %d consecutive scans, same cause: %s",
		rig, name, last.scans, cause))
}

// holdPatrolRestartRuns keeps the run of each seat the scan found waiting for
// its dead samples. Such a seat is still down, so a scan that did not restart
// it has not ended its run (gt-p6ykpu). It marks the seat tried, as an attempt
// does. It creates no run and changes no count: a seat with no run is skipped,
// and a finding that is not a seat, or is not waiting, is skipped too.
func (d *Daemon) holdPatrolRestartRuns(rig string, report patrolscan.Report) {
	d.patrolRestartFailsMu.Lock()
	defer d.patrolRestartFailsMu.Unlock()
	for _, f := range report.Findings {
		if f.Kind != "seat" || f.Outcome != patrolscan.OutcomeWaiting {
			continue
		}
		key := patrolRestartKey(rig, f.Subject)
		if _, ok := d.patrolRestartFails[key]; !ok {
			continue
		}
		if d.patrolRestartTried == nil {
			d.patrolRestartTried = map[string]bool{}
		}
		d.patrolRestartTried[key] = true
	}
}

// endPatrolRestartScan closes one rig's patrol scan for the restart runs. A
// run counts consecutive scans, so a seat of the rig whose restart the scan
// did not try breaks its run: the seat recovered, or was not a restart this
// scan. A seat the scan found waiting for its dead samples is still down, so
// its run survives through holdPatrolRestartRuns (gt-p6ykpu). An open alert
// stays open until a restart succeeds (gt-6hhp8). The tried set then starts
// over for the next scan.
func (d *Daemon) endPatrolRestartScan(rig string) {
	prefix := patrolRestartKey(rig, "")
	d.patrolRestartFailsMu.Lock()
	defer d.patrolRestartFailsMu.Unlock()
	for key := range d.patrolRestartFails {
		if strings.HasPrefix(key, prefix) && !d.patrolRestartTried[key] {
			delete(d.patrolRestartFails, key)
		}
	}
	clear(d.patrolRestartTried)
}

// Kill stops a stalled seat's live session through the supervisor's
// automatic-path kill, which refuses a parked or frozen seat and an e-stop
// (gt-9p99w).
//
// A sandboxed seat's session lives in its sandbox, so once the kill succeeded the
// sandbox and its registry record are deleted too; left behind they keep the seat
// looking occupied. A host seat has no record and nothing more happens.
func (h *patrolScanHost) Kill(rig, name, reason string) error {
	if err := h.d.sup().Kill(h.seat(rig, name), reason, patrolscan.Actor); err != nil {
		return err
	}
	if err := h.sandboxCleanupFunc()(h.town(), h.sessionName(rig, name)); err != nil {
		// The session is stopped, so the release now owes its sandbox removal
		// and its retire to stop. The dead-seat check finishes both, because
		// the next tick never reaches the sandbox otherwise (FinishStalledRelease).
		// The debt is written to the seat's record, so a daemon restart keeps it.
		err = fmt.Errorf("killed the session, but removing the sandbox of %s/%s failed: %w", rig, name, err)
		if mErr := intent.MarkSandboxOwed(h.town(), supervisor.IntentSeat(h.seat(rig, name)), true, patrolscan.Actor, h.d.clk().Now()); mErr != nil {
			return errors.Join(err, fmt.Errorf("recording the owed sandbox removal of %s/%s: %w", rig, name, mErr))
		}
		return err
	}
	return nil
}

// StalledReleaseOwed reports whether a stalled release of the seat still owes
// its sandbox removal. A record that cannot be read is an error, never a "no":
// the dead-seat check reads that as unknown rather than skipping the debt.
func (h *patrolScanHost) StalledReleaseOwed(rig, name string) (bool, error) {
	rec, err := intent.Read(h.town(), supervisor.IntentSeat(h.seat(rig, name)))
	if err != nil {
		return false, err
	}
	return rec.SandboxOwed, nil
}

// FinishStalledRelease completes a stalled seat's release that stopped the
// session but failed to remove its sandbox: it retries the removal and then
// retires the seat to stop, the two steps a release that went through runs in
// order. Call it only for a seat StalledReleaseOwed reports. The owed mark
// clears only once the retire has gone through, so a failure on either step is
// retried on the next dead-seat check; the removal and the retire are both
// idempotent for a seat that already has neither.
func (h *patrolScanHost) FinishStalledRelease(rig, name string) error {
	if err := h.sandboxCleanupFunc()(h.town(), h.sessionName(rig, name)); err != nil {
		return fmt.Errorf("retrying the sandbox removal of %s/%s: %w", rig, name, err)
	}
	if _, err := h.MarkIdle(rig, name); err != nil {
		return fmt.Errorf("retiring %s/%s to stop after its sandbox removal: %w", rig, name, err)
	}
	if err := intent.MarkSandboxOwed(h.town(), supervisor.IntentSeat(h.seat(rig, name)), false, patrolscan.Actor, h.d.clk().Now()); err != nil {
		return fmt.Errorf("clearing the owed sandbox removal of %s/%s: %w", rig, name, err)
	}
	return nil
}

// sandboxCleanupFunc is the sandbox removal a kill runs: session.CleanupSandboxWith
// over the real deleter unless a test substituted one.
func (h *patrolScanHost) sandboxCleanupFunc() func(townRoot, sessionName string) error {
	if h.cleanupSandbox != nil {
		return h.cleanupSandbox
	}
	return func(townRoot, sessionName string) error {
		return session.CleanupSandboxWith(session.SandboxDeleter, townRoot, sessionName)
	}
}

// MarkIdle retires a polecat seat's record to stop once its session is gone
// and it holds no work, so the record stops asking for a session that nothing
// will start (gt-613vw).
func (h *patrolScanHost) MarkIdle(rig, name string) (bool, error) {
	return intent.MarkIdle(h.town(), supervisor.IntentSeat(h.seat(rig, name)), patrolscan.Actor, h.d.clk().Now())
}

// MarkSubmitted brings a seat's record up to the gt:ready-to-land label its
// work bead carries, for a gt done whose record write was lost: the seat is
// mid-landing, and a record that still says run reports it dead for the whole
// of the landing (gt-2z8k1).
func (h *patrolScanHost) MarkSubmitted(rig, name, workBead string) error {
	return intent.MarkSubmitted(h.town(), supervisor.IntentSeat(h.seat(rig, name)), workBead, patrolscan.Actor, h.d.clk().Now())
}

// ReviveCooldown implements patrolscan.Env (gt-k6t2b3): when the patrol last
// revived the seat for bead, the zero time when it never has.
func (h *patrolScanHost) ReviveCooldown(rig, name, bead string) (time.Time, error) {
	rec, err := intent.Read(h.town(), supervisor.IntentSeat(h.seat(rig, name)))
	if err != nil {
		return time.Time{}, err
	}
	return rec.Revived[bead], nil
}

// MarkRevived records the cooldown stamp of a revival. The scan writes it
// before it restarts, so a restart is never taken without its stamp.
func (h *patrolScanHost) MarkRevived(rig, name, bead string, at time.Time) error {
	return intent.RecordRevived(h.town(), supervisor.IntentSeat(h.seat(rig, name)), bead, at)
}

// doneAge answers patrolscan.Options.DoneAge from the event log, through the
// read the daemon's crash detector uses.
func (h *patrolScanHost) doneAge(rig, name, workBead string, now time.Time) (time.Duration, bool) {
	return h.d.seatLastDoneAge(rig, name, workBead, now)
}

// ActiveWork lists the rig's assigned work beads for the orphan and held-wisp
// passes. The statuses it reads, and why `open` is one of them, are the
// patrolscan.Env contract's (gt-gnqmu).
func (h *patrolScanHost) ActiveWork(rig string) ([]patrolscan.Work, error) {
	issues, err := h.listByStatus(rig, "", "hooked", "in_progress", "open")
	if err != nil {
		return nil, err
	}
	out := make([]patrolscan.Work, 0, len(issues))
	for _, is := range issues {
		out = append(out, issueWork(is))
	}
	return out, nil
}

func (h *patrolScanHost) PolecatDirExists(rig, name string) (bool, error) {
	_, err := os.Stat(filepath.Join(h.town(), rig, "polecats", name))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func (h *patrolScanHost) SessionExists(rig, name string) (bool, error) {
	return h.d.tmux.HasSession(h.sessionName(rig, name))
}

// MoleculeStatus reads a molecule root's status. A root bd says is not found
// was reaped, which the patrolscan.Env contract reports as "" with no error.
func (h *patrolScanHost) MoleculeStatus(id string) (string, error) {
	issue, err := h.readBeads("").Show(id)
	if errors.Is(err, beads.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if issue == nil {
		return "", nil
	}
	return issue.Status, nil
}

// leakedWispStatuses are the statuses of a wisp that is not closed. The
// work-bead reads never ask for pinned, which holds most of the leaks.
var leakedWispStatuses = []string{"open", "in_progress", "pinned", "hooked"}

// LeakedWisps lists the rig's non-closed wisps, from the wisps table (bd
// query, which also reports each wisp's parent). Any failed status makes the
// whole answer an error: the failed status may be the one holding the leak.
// A wisp whose created_at does not parse comes back with a zero CreatedAt,
// which the pass reads as an unknown age.
func (h *patrolScanHost) LeakedWisps(rig string) ([]patrolscan.Wisp, error) {
	var out []patrolscan.Wisp
	seen := map[string]bool{}
	for _, status := range leakedWispStatuses {
		batch, err := h.readBeads(rig).List(beads.ListOptions{Status: status, Ephemeral: true, Priority: -1})
		if err != nil {
			return nil, fmt.Errorf("listing %s wisps: %w", status, err)
		}
		for _, is := range batch {
			if is == nil || is.ID == "" || seen[is.ID] {
				continue
			}
			seen[is.ID] = true
			w := patrolscan.Wisp{ID: is.ID, Status: is.Status, Assignee: is.Assignee, Parent: is.Parent}
			if t, err := time.Parse(time.RFC3339, is.CreatedAt); err == nil {
				w.CreatedAt = t
			}
			out = append(out, w)
		}
	}
	return out, nil
}

// WispStatus reads the status of the wisp or bead id names. A bead bd says is
// not found is gone, not an unknown: the root a leaked step names was reaped.
func (h *patrolScanHost) WispStatus(id string) (string, error) {
	issue, err := h.readBeads("").Show(id)
	if errors.Is(err, beads.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if issue == nil {
		return "", nil
	}
	return issue.Status, nil
}

// RootWork reads the work beads a molecule root's blocks edges point at,
// from the dependencies bd show reports for the root, each with the status bd
// reports for that bead. A root bd says does not exist has none: it was
// reaped between the listing and this read.
func (h *patrolScanHost) RootWork(root string) ([]patrolscan.WorkRef, error) {
	issue, err := h.readBeads("").Show(root)
	if errors.Is(err, beads.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if issue == nil {
		return nil, nil
	}
	var out []patrolscan.WorkRef
	for _, dep := range issue.Dependencies {
		if dep.DependencyType == "blocks" {
			out = append(out, patrolscan.WorkRef{ID: dep.ID, Status: dep.Status})
		}
	}
	return out, nil
}

// CloseMolecule force-closes the molecule root and every step wisp under it,
// deepest first. The children are read with `bd show --children`, which sees
// the parent-child edges of a bonded ephemeral molecule (gt-43t7,
// gt-22hdp.36). A failed read closes nothing.
func (h *patrolScanHost) CloseMolecule(id, reason string) (int, error) {
	ctx, cancel := context.WithTimeout(h.d.ctxOrBackground(), 2*patrolScanBdTimeout)
	defer cancel()
	tree, err := beads.WispTree(ctx, h.town(), bdReadOnlyRoutingEnv(h.town()), id)
	if err != nil {
		return 0, err
	}
	return beads.CloseWispTree(ctx, h.town(), bdMutationRoutingEnv(h.town()), reason, tree)
}

// Comment appends a comment written by the tick to a bead.
func (h *patrolScanHost) Comment(beadID, text string) error {
	if err := h.recoveryBeads().AddCommentAs(beadID, patrolscan.Actor, text); err != nil {
		return fmt.Errorf("bd comments add %s: %w", beadID, err)
	}
	return nil
}

// restartPolecatSession is the supervisor's restart executor for polecat
// seats: `gt session restart <rig>/<name> --force`, which stops any session
// the seat has and starts a fresh one in the preserved worktree. It runs
// only after the supervisor's guards passed. The daemon never restarts a
// polecat outside the patrol_scan tick, so a restart for a rig the tick does
// not cover is declined. A failure whose child error block reads as a branch
// that diverged from origin is returned as a patrolRestartDiverged, which the
// patrol escalates on its first scan (gt-mqxa26).
func (d *Daemon) restartPolecatSession(seat supervisor.Seat) error {
	if !d.patrolScanActiveForRig(seat.Rig) {
		return fmt.Errorf("%w: patrol_scan does not cover rig %s", supervisor.ErrDeclined, seat.Rig)
	}
	if d.gtPath == "" {
		return fmt.Errorf("%w: no gt binary resolved", errNoDaemonStarter)
	}
	ctx, cancel := context.WithTimeout(d.ctxOrBackground(), patrolScanRestartTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.gtPath, "session", "restart", seat.Rig+"/"+seat.Name, //nolint:gosec // G204: gtPath resolved at daemon init
		"--force", "--requested-by", patrolscan.Actor)
	cmd.Dir = d.config.TownRoot
	cmd.Env = daemonGTEnv(os.Environ())
	out, err := d.combinedOutput(cmd)
	if err != nil {
		cause := childErrorLine(string(out))
		failure := fmt.Errorf("gt session restart %s/%s: %w: %s", seat.Rig, seat.Name, err, cause)
		if patrolRestartChildDiverged(cause) {
			return &patrolRestartDiverged{err: failure}
		}
		return failure
	}
	return nil
}

// childErrorLine is the reason a failed gt child gave: the text after
// "Error:" on the last line carrying it, through the lines that follow it up
// to the usage block or a blank line. cobra prints the child's own error that
// way and follows it with its usage block, whose last line describes a flag
// rather than the failure (gt-6hhp8). An error that spans lines, such as a git
// refusal, is joined with " | " so the log line carries all of it (gt-0361s2).
//
// When no line carries "Error:", the last line printed before the usage
// block is the best the output offers, and failing that the last line of all.
func childErrorLine(out string) string {
	lines := strings.Split(out, "\n")
	usage := -1
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if rest, ok := strings.CutPrefix(line, "Error:"); ok {
			if rest = strings.TrimSpace(rest); rest != "" {
				return errorBlock(lines[i:])
			}
		}
		if usage < 0 && strings.HasPrefix(line, "Usage:") {
			usage = i
		}
	}
	if usage > 0 {
		for i := usage - 1; i >= 0; i-- {
			if line := strings.TrimSpace(lines[i]); line != "" {
				return line
			}
		}
	}
	return lastLine(out)
}

// errorBlock is a child's error block: its "Error:" line (first) and the lines
// after it, up to the first blank line or the usage block cobra prints last.
// A blank line ends the error's paragraph, so output the child prints after it
// is not logged as the cause. The non-empty lines are joined with " | ".
func errorBlock(block []string) string {
	var parts []string
	for i, line := range block {
		line = strings.TrimSpace(line)
		if i == 0 {
			line = strings.TrimSpace(strings.TrimPrefix(line, "Error:"))
		}
		if strings.HasPrefix(line, "Usage:") {
			break
		}
		if line == "" {
			break
		}
		parts = append(parts, line)
	}
	return strings.Join(parts, " | ")
}

// ctxOrBackground returns the daemon context, or Background for a Daemon
// built as a struct literal.
func (d *Daemon) ctxOrBackground() context.Context {
	if d.ctx != nil {
		return d.ctx
	}
	return context.Background()
}

// bdPathOrDefault returns the resolved bd binary, or "bd".
func (d *Daemon) bdPathOrDefault() string {
	if d.bdPath != "" {
		return d.bdPath
	}
	return "bd"
}

// patrolScanMemoryLedger is the in-process ledger the patrol scan marks in when its ledger file
// cannot be read, made once per daemon.
func (d *Daemon) patrolScanMemoryLedger() *patrolscan.MemoryLedger {
	d.patrolScanMemoryOnce.Do(func() { d.patrolScanMemory = patrolscan.NewMemoryLedger() })
	return d.patrolScanMemory
}
