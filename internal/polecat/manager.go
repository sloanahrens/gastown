// Liftoff test: 2026-02-08T14:00:00

package polecat

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/gofrs/flock"

	"github.com/steveyegge/gastown/internal/agentpause"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/runtime"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/seattoken"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/templates"
	"github.com/steveyegge/gastown/internal/tmux"
	"github.com/steveyegge/gastown/internal/util"
)

// Retry constants for Dolt operations (matching hook update pattern in sling.go).
const (
	doltMaxRetries  = 10
	doltBaseBackoff = 500 * time.Millisecond
	doltBackoffMax  = 30 * time.Second
	setupCmdTimeout = 30 * time.Minute

	// doltStateRetries is a reduced retry count for SetAgentStateWithRetry.
	// Agent state is a monitoring concern, not a correctness requirement (see
	// comment on SetAgentStateWithRetry). 10 retries with exponential backoff
	// wastes ~2 minutes on persistent failures, blocking `gt sling` for no
	// benefit since the caller already treats errors as warn-only.
	// 3 retries (total backoff ~3.5s) is sufficient to ride out transient
	// Dolt hiccups without punishing interactive workflows.
	doltStateRetries = 3
)

// clk is m.clock, or the real clock when none was set.
func (m *Manager) clk() clockwork.Clock {
	if m.clock == nil {
		return clockwork.NewRealClock()
	}
	return m.clock
}

// doltBackoff calculates exponential backoff with ±25% jitter for a given attempt (1-indexed).
// Formula: base * 2^(attempt-1) * (1 ± 25% random), capped at doltBackoffMax.
func doltBackoff(attempt int) time.Duration {
	backoff := doltBaseBackoff
	for i := 1; i < attempt; i++ {
		backoff *= 2
		if backoff > doltBackoffMax {
			backoff = doltBackoffMax
			break
		}
	}
	// Apply ±25% jitter
	jitter := 1.0 + (rand.Float64()-0.5)*0.5 // range [0.75, 1.25]
	result := time.Duration(float64(backoff) * jitter)
	if result > doltBackoffMax {
		result = doltBackoffMax
	}
	return result
}

// isDoltOptimisticLockError returns true if the error is an optimistic lock / serialization failure.
// These indicate transient write conflicts from concurrent Dolt operations — worth retrying.
func isDoltOptimisticLockError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "optimistic lock") ||
		strings.Contains(msg, "serialization failure") ||
		strings.Contains(msg, "lock wait timeout") ||
		strings.Contains(msg, "try restarting transaction") ||
		strings.Contains(msg, "database is read only") ||
		strings.Contains(msg, "cannot update manifest")
}

// isDoltConfigError returns true if the error indicates a configuration or initialization
// problem rather than a transient failure. Config errors should NOT be retried because
// they will fail identically on every attempt, wasting ~3 minutes in the retry loop.
// See gt-2ra: polecat spawn hang when Dolt DB not initialized.
func isDoltConfigError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not initialized") ||
		strings.Contains(msg, "no such table") ||
		strings.Contains(msg, "table not found") ||
		strings.Contains(msg, "issue_prefix") ||
		strings.Contains(msg, "no database") ||
		strings.Contains(msg, "database not found") ||
		strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "circuit breaker") ||
		strings.Contains(msg, "server appears down") ||
		strings.Contains(msg, "server down") ||
		strings.Contains(msg, "server is not running") ||
		strings.Contains(msg, "server may not be running") ||
		strings.Contains(msg, "configure custom types") ||
		strings.Contains(msg, "identity mismatch") ||
		strings.Contains(msg, "unknown database")
}

// Common errors
var (
	ErrPolecatExists      = errors.New("polecat already exists")
	ErrPolecatNotFound    = errors.New("polecat not found")
	ErrHasChanges         = errors.New("polecat has uncommitted changes")
	ErrHasUncommittedWork = errors.New("polecat has uncommitted work")
	ErrShellInWorktree    = errors.New("shell working directory is inside polecat worktree")
	ErrDoltUnhealthy      = errors.New("dolt health check failed")
	ErrDoltAtCapacity     = errors.New("dolt server at connection capacity")
	ErrDiskSpaceLow       = errors.New("insufficient disk space")

	// ErrBranchHeld reports a refusal to put a worktree on a branch another
	// worktree of the same repo has checked out (gt-0kk2).
	ErrBranchHeld = errors.New("branch checked out in another worktree")
)

// UncommittedWorkError provides details about uncommitted work.
type UncommittedWorkError struct {
	PolecatName string
	Status      *git.UncommittedWorkStatus
}

func (e *UncommittedWorkError) Error() string {
	return fmt.Sprintf("polecat %s has uncommitted work: %s", e.PolecatName, e.Status.String())
}

func (e *UncommittedWorkError) Unwrap() error {
	return ErrHasUncommittedWork
}

// UnjudgedWorkError reports a worktree whose work could not be judged preserved:
// nothing compared the branch with what the remote holds, so the discard paths
// refuse it as work no remote may have (gt-gy5ro).
type UnjudgedWorkError struct {
	PolecatName string
	// Cause is the probe's error, one wrapping git.ErrComparisonUnjudgeable.
	Cause error
}

func (e *UnjudgedWorkError) Error() string {
	return fmt.Sprintf("polecat %s: no branch comparison could be judged, so its worktree may hold work that is on no remote: %v", e.PolecatName, e.Cause)
}

func (e *UnjudgedWorkError) Unwrap() error {
	return e.Cause
}

// Manager handles polecat lifecycle.
type Manager struct {
	rig *rig.Rig
	git gitRepo
	// gits opens git on other directories: worktrees, the repo base,
	// branch holders. Its zero value opens *git.Git.
	gits  gitOpener
	beads polecatBeads
	// agentBD is beads scoped to agent beads: rig-local first, with the
	// dual-scope resolution the agent-bead free functions route through
	// (gt-8we). Its reads and writes go through beads.Client helpers.
	agentBD  beads.Client
	namePool *NamePool
	// tmux is nil when the caller has no tmux; NewManager never stores a
	// typed-nil *tmux.Tmux here, so the nil checks below stay meaningful.
	tmux     sessionProbe
	townRoot string // Computed once at construction; used by agentBeadID for deterministic IDs
	// agentMemo is the agent beads one sling's reuse step has read, open only
	// between ShareAgentBeadReads and its end func; nil reads bd every time.
	// It is set, read and cleared without a shared lock, so it is atomic.
	agentMemo atomic.Pointer[agentBeadMemo]
	// sessionReader answers the manager's has-session reads once a sling sets
	// it (SetSessionProbes); nil asks this manager's own tmux client.
	sessionReader atomic.Pointer[sessionReaderSlot]
	// spawnGraceWindow is the window a dispatched-but-not-yet-live polecat is
	// read as spawning rather than stalled (see SpawnGrace). Resolved once at
	// construction from the town's witness thresholds.
	spawnGraceWindow time.Duration
	// afterNamedReserved, when set, runs once AddNamedWithOptions has
	// reserved the name and released the pool lock, before the worktree is
	// built: the window a concurrent allocation would otherwise race into.
	afterNamedReserved func(name string)
	// afterPoolNameAllocated, when set, runs for each name AllocateAndAdd
	// draws from the pool, before it takes the per-polecat lock: the window a
	// create that does not use the pool lock races into (gt-dziey).
	afterPoolNameAllocated func(name string)
	// beforePolecatLock, when set, runs as lockPolecat is about to wait on a
	// polecat's lock, so a test can see a caller reach the wait.
	beforePolecatLock func(name string)
	// seatPickAttempt, when set, runs once per LockSeatPick after the lock
	// directory exists and before the flock is taken, so a test can see a
	// caller reach the seat-pick lock while it is still free.
	seatPickAttempt func()
	// getwd is the process working directory the shell check compares against
	// the worktree; nil means os.Getwd. A test sets it instead of moving the
	// whole process with a chdir.
	getwd func() (string, error)
	// now is the clock buildBranchName stamps branch names with; nil means
	// time.Now. A test sets it to fix the millisecond.
	now func() time.Time
	// stamps is the sequence branch-name stamps come from; nil means the
	// process-wide sequence. A test sets its own so it never moves the shared one.
	stamps *branchStampClock
	// clock paces the Dolt retry backoff; nil is the real clock.
	clock clockwork.Clock
	// recoverReadOnly restarts a read-only Dolt server; nil means
	// doltserver.RecoverReadOnly. A test sets it so no real server is touched.
	recoverReadOnly func(townRoot string) error
	// seatRevoker ends a removed seat's tracker tokens; nil means
	// hostSeatRevoker, which holds the town's admin credential. A test sets a
	// fake so no tracker is asked.
	seatRevoker func(ctx context.Context, townRoot, actor string) error
	// warn reports a credential that outlived its seat; nil is
	// style.PrintWarning. A test records what a removal said.
	warn func(format string, args ...any)
	// diskSpace reports the free space at a path; nil means
	// util.CheckDiskSpace.
	diskSpace func(path string) (util.DiskSpaceLevel, string, error)
	// runSetup runs setup_command's shell; nil runs it for real
	// (runSetupProcess). Tests record the call instead.
	runSetup setupRunner
	// setupTimeout, when positive, bounds one setup_command run; zero means
	// setupCmdTimeout. Tests set it so the timeout path takes milliseconds
	// instead of half an hour.
	setupTimeout time.Duration
	// prefixes maps the rig to its session prefix; nil gives
	// session.DefaultPrefix.
	prefixes *session.PrefixRegistry
	// cleanupKill ends a polecat's session in the allocation, reuse and
	// repair paths; nil kills it through tmux (see SetCleanup).
	cleanupKill func(name, reason string) error
	// PriorTurn, when set, is called once by ReuseIdlePolecat before the seat
	// is claimed for its new work: the claim replaces the slung bead, and the
	// prior turn's TURN END note is found through that bead, so the turn must
	// be ingested first (gt-5rqwba, gt-wbokd1). A fresh allocation has no
	// prior turn and does not call it. Nil does nothing.
	PriorTurn func(seat intent.Seat)
	// sandboxDeleter stands in for the linked openshell deleter in the
	// sandbox cleanup the kill path runs, so a test never shells out to the
	// sandbox CLI; nil means the linked one.
	sandboxDeleter func(townRoot string, rec session.SandboxRecord) error
	// sandboxPusher stands in for the linked openshell pusher in the push the
	// kill path makes before it deletes a sandbox, so a test never shells out
	// to the sandbox CLI; nil means the linked one (gt-fxwtw).
	sandboxPusher func(townRoot string, rec session.SandboxRecord) error
	// sandboxSeat stands in for the sandbox probe the reuse gate asks about a
	// sandbox seat's git state, so a test never asks a gateway; nil means the
	// town's own seat map and gateway (gt-qq6rg).
	sandboxSeat SandboxSeatProbe
	// sandboxSeatDefault is the town's own probe, built on the first question
	// so one Manager reads the seat map once rather than per polecat.
	sandboxSeatDefault SandboxSeatProbe
	sandboxSeatOnce    sync.Once
}

// SetCleanup routes the session kills the manager does as housekeeping
// through fn: the supervisor's logged Cleanup (gt-4k3fj.4.1). They are a
// lingering session of a name being handed out again, an idle session of a
// polecat being reused or repaired for new work, and an orphan session whose
// polecat directory is gone. Each clears the way for a dispatch the caller
// already decided on (gt sling, which an e-stop refuses up front), and none
// ends a seat's running work, so they are Cleanup (logged, unrefused) rather
// than a refusable Kill.
func (m *Manager) SetCleanup(fn func(name, reason string) error) {
	m.cleanupKill = fn
}

// killSession ends the session of the rig's polecat name through the cleanup
// hook, or through tmux without one.
func (m *Manager) killSession(name, reason string) error {
	var err error
	if m.cleanupKill != nil {
		err = m.cleanupKill(name, reason)
	} else if m.tmux != nil {
		err = m.tmux.KillSessionWithProcesses(m.sessionName(name))
	}
	// A sandboxed polecat's session was killed inside its sandbox (the kill
	// is routed); the sandbox itself goes with it, along with its registry
	// record, whether or not the kill succeeded: a sandbox whose tmux is
	// already gone must still be deleted. A host session has no record and
	// this is a no-op.
	if m.townRoot != "" {
		if cerr := m.removeKilledSandbox(m.sessionName(name)); cerr != nil {
			err = errors.Join(err, fmt.Errorf("polecat %s: %w", name, cerr))
		}
	}
	return err
}

// removeKilledSandbox pushes the work a killed sandboxed session committed,
// then deletes the sandbox it ran in and its registry record (gt-fxwtw). A
// host session has no record and nothing happens.
//
// The push comes first because the sandbox's clone is the only copy of commits
// the seat never pushed, the rule gt session stop already follows (gt-hwpfq). A
// push that is refused, or a record that cannot be read, keeps the sandbox and
// its record so those commits survive for the operator to recover.
func (m *Manager) removeKilledSandbox(sessionID string) error {
	rec, sandboxed, rerr := session.ReadSandboxRecord(m.townRoot, sessionID)
	if rerr != nil {
		return fmt.Errorf("cannot tell whether %s ran in a sandbox: %w", sessionID, rerr)
	}
	if sandboxed {
		pusher := sandboxPusherOrLinked(m.sandboxPusher, session.SandboxPusher)
		// A sandbox already gone has no commits left to lose, so it is not a
		// refused push.
		if perr := pusher(m.townRoot, rec); perr != nil && !errors.Is(perr, session.ErrNothingToPush) {
			return fmt.Errorf("keeping its sandbox so its commits survive, their push was refused: %w", perr)
		}
	}
	if cerr := session.CleanupSandboxWith(sandboxDeleterOrLinked(m.sandboxDeleter), m.townRoot, sessionID); cerr != nil {
		return fmt.Errorf("removing its sandbox: %w", cerr)
	}
	return nil
}

// sandboxDeleterOrLinked is the deleter a cleanup runs: the one a test
// injected, else the openshell backend's link-time hook.
func sandboxDeleterOrLinked(deleter func(townRoot string, rec session.SandboxRecord) error) func(townRoot string, rec session.SandboxRecord) error {
	if deleter != nil {
		return deleter
	}
	return session.SandboxDeleter
}

// sessionProbe is the tmux surface a Manager uses: session existence, the
// kill, and the liveness probes behind isSessionProcessDead. *tmux.Tmux
// provides it.
type sessionProbe interface {
	HasSession(name string) (bool, error)
	KillSessionWithProcesses(name string) error
	IsAgentAliveChecked(session string) (bool, error)
	GetPanePID(target string) (string, error)
}

var _ sessionProbe = (*tmux.Tmux)(nil)

// NewManager creates a new polecat manager. prefixes names its polecats'
// sessions.
func NewManager(r *rig.Rig, g *git.Git, t *tmux.Tmux, prefixes *session.PrefixRegistry) *Manager {
	var probe sessionProbe
	if t != nil {
		probe = t
	}
	var repo gitRepo
	if g != nil {
		repo = g
	}
	m := newManager(r, repo, probe, nil)
	m.prefixes = prefixes
	return m
}

// NewManagerWithObserver is NewManager whose own git handles — the worktrees,
// the repo base and the rig config reads it opens — call observe once per git
// process, as git.Git.WithRunObserver does. The sling passes its trace's
// counter so the calls that reuse, repair and session start make are counted on
// the step that made them (gt-74tzuk). A nil observe counts nothing.
func NewManagerWithObserver(r *rig.Rig, g *git.Git, t *tmux.Tmux, prefixes *session.PrefixRegistry, observe func()) *Manager {
	m := NewManager(r, g, t, prefixes)
	m.gits = m.gits.withObserver(observe)
	return m
}

// NewManagerWithStore is NewManager over an injected bead database: nil store
// is bd, and a store answers the work-bead and agent-bead reads alike, so a
// unit test can run a real Manager without starting bd.
func NewManagerWithStore(r *rig.Rig, g *git.Git, t *tmux.Tmux, prefixes *session.PrefixRegistry, store Store) *Manager {
	if store == nil {
		return NewManager(r, g, t, prefixes)
	}
	var repo gitRepo
	if g != nil {
		repo = g
	}
	var probe sessionProbe
	if t != nil {
		probe = t
	}
	m := newManager(r, repo, probe, func(beadsSite) polecatStore { return store })
	m.prefixes = prefixes
	return m
}

// sessionName is the tmux session name of the rig's polecat name.
func (m *Manager) sessionName(name string) string {
	return session.PolecatSessionName(m.prefixes.PrefixForRig(m.rig.Name), name)
}

// newManager is NewManager with its collaborators injected: tmux answers the
// session probes (nil for none), and open, when non-nil, opens the bead store
// instead of bd.
func newManager(r *rig.Rig, g gitRepo, t sessionProbe, open func(beadsSite) polecatStore) *Manager {
	// Use the resolved beads directory to find where bd commands should run.
	// For tracked beads: rig/.beads/redirect -> mayor/rig/.beads, so use mayor/rig
	// For local beads: rig/.beads is the database, so use rig root
	resolvedBeads := beads.ResolveBeadsDir(r.Path)
	beadsPath := filepath.Dir(resolvedBeads) // Get the directory containing .beads

	// Compute town root once for deterministic use across all Manager methods.
	// Rig path is always filepath.Join(townRoot, rigName), so filepath.Dir is correct
	// and avoids the non-determinism of workspace.Find which can fail or resolve
	// differently depending on call-site context (gt-lph).
	townRoot := filepath.Dir(r.Path)

	// Try to load rig settings for namepool config
	settingsPath := filepath.Join(r.Path, "settings", "config.json")
	var pool *NamePool

	settings, err := config.LoadRigSettings(settingsPath)
	if err == nil && settings.Namepool != nil {
		// If style is set but not built-in and no explicit names, resolve custom theme
		names := settings.Namepool.Names
		if !namepoolNamesWin(settings.Namepool) && settings.Namepool.Style != "" && !IsBuiltinTheme(settings.Namepool.Style) {
			if resolved, rErr := ResolveThemeNames(townRoot, settings.Namepool.Style); rErr == nil {
				names = resolved
			}
		}
		pool = NewNamePoolWithConfig(
			r.Path,
			r.Name,
			settings.Namepool.Style,
			names,
			settings.Namepool.MaxBeforeNumbering,
		)
	} else {
		// Fallback: check rig-level config.json for polecat_names
		// (pool-init and gt rig config write namepool config here). A
		// config.json that does not decode is reported rather than read as
		// "no names configured" (gt-w8dw5).
		rigCfg, rcErr := rig.LoadRigConfigIfPresent(r.Path)
		if rcErr != nil {
			rig.WarnRigConfigOnce(r.Path, rcErr)
		}
		if rigCfg != nil && len(rigCfg.PolecatNames) > 0 {
			pool = NewNamePoolWithConfig(r.Path, r.Name, "", rigCfg.PolecatNames, 0)
		} else {
			pool = NewNamePool(r.Path, r.Name)
		}
	}

	// Set town root for custom theme resolution in themeNames()
	pool.SetTownRoot(townRoot)

	_ = pool.Load() // non-fatal: state file may not exist for new rigs

	// Spawn grace, resolved once: the window the Witness uses before it will
	// call a starting session stalled (gt-yteq). Reading it here keeps state
	// derivation from re-reading town settings per polecat in List().
	spawnGraceWindow := config.LoadOperationalConfig(townRoot).GetRecoveryConfig().HeartbeatStartupGraceD()

	store, agents := openPolecatBeads(open, beadsSite{workDir: beadsPath, beadsDir: resolvedBeads})

	return &Manager{
		rig:              r,
		git:              g,
		beads:            store,
		agentBD:          agents,
		namePool:         pool,
		tmux:             t,
		townRoot:         townRoot,
		spawnGraceWindow: spawnGraceWindow,
	}
}

// GetNamePool returns the manager's name pool for external use (e.g., pool init).
func (m *Manager) GetNamePool() *NamePool {
	return m.namePool
}

// SetNameAvoider installs avoid as the pool's view of names the draw must not
// take, nil to clear it: AllocateName and AllocateAndAdd skip a name avoid
// reports true, leaving it free and unbound. It is memory only and not saved.
func (m *Manager) SetNameAvoider(avoid func(string) bool) {
	m.namePool.setNameAvoider(avoid)
}

// lockPolecat acquires an exclusive file lock for a specific polecat.
// This prevents concurrent gt processes from racing on the same polecat's
// filesystem operations (Add, Remove, RepairWorktree).
// Caller must defer fl.Unlock().
func (m *Manager) lockPolecat(name string) (*flock.Flock, error) {
	lockDir := filepath.Join(m.rig.Path, ".runtime", "locks")
	if err := os.MkdirAll(lockDir, 0755); err != nil {
		return nil, fmt.Errorf("creating lock dir: %w", err)
	}
	lockPath := polecatLockPath(m.rig.Path, name)
	fl := flock.New(lockPath)
	if m.beforePolecatLock != nil {
		m.beforePolecatLock(name)
	}
	if err := fl.Lock(); err != nil {
		return nil, fmt.Errorf("acquiring polecat lock for %s: %w", name, err)
	}
	return fl, nil
}

// lockPool acquires an exclusive file lock for name pool operations.
// This prevents concurrent gt processes from racing on AllocateName/ReconcilePool.
// Caller must defer fl.Unlock().
func (m *Manager) lockPool() (*flock.Flock, error) {
	lockDir := filepath.Join(m.rig.Path, ".runtime", "locks")
	if err := os.MkdirAll(lockDir, 0755); err != nil {
		return nil, fmt.Errorf("creating lock dir: %w", err)
	}
	lockPath := filepath.Join(lockDir, "polecat-pool.lock")
	fl := flock.New(lockPath)
	if err := fl.Lock(); err != nil {
		return nil, fmt.Errorf("acquiring pool lock: %w", err)
	}
	return fl, nil
}

// LockSeatPick takes the rig's seat-pick lock, blocking while another process holds it.
func (m *Manager) LockSeatPick() (unlock func(), err error) {
	lockDir := filepath.Join(m.rig.Path, ".runtime", "locks")
	if err = os.MkdirAll(lockDir, 0755); err != nil {
		return nil, fmt.Errorf("creating lock dir: %w", err)
	}
	fl := flock.New(filepath.Join(lockDir, "seat-pick.lock"))
	if m.seatPickAttempt != nil {
		m.seatPickAttempt()
	}
	if err = fl.Lock(); err != nil {
		return nil, fmt.Errorf("acquiring seat-pick lock: %w", err)
	}
	return func() {
		if err := fl.Unlock(); err != nil {
			m.warnf("releasing seat-pick lock: %v", err)
		}
	}, nil
}

// CheckDoltHealth verifies that the Dolt database is reachable before spawning.
// Returns an error if Dolt exists but is unhealthy after retries.
// Returns nil if beads is not configured (test/setup environments).
// If read-only errors persist after retries, attempts server recovery (gt-chx92).
// Fails fast on configuration/initialization errors (gt-2ra).
func (m *Manager) CheckDoltHealth() error {
	var lastErr error
	for attempt := 1; attempt <= doltMaxRetries; attempt++ {
		// Use a lightweight beads operation to verify Dolt is responsive
		_, err := m.beads.Show("__health_check_nonexistent__")
		// Only bd's own not-found answer proves the DB responded. The text
		// "not found" is also what Dolt prints for a missing database or
		// table, which isDoltConfigError must catch below.
		if err == nil || errors.Is(err, beads.ErrNotFound) {
			return nil
		}
		// Optimistic lock errors mean Dolt is alive but busy with concurrent writes.
		// A read-only server matches that predicate too ("cannot update manifest:
		// database is read only") but is not healthy: it falls through to the
		// retries and the recovery below instead of passing the check.
		if !doltserver.IsReadOnlyError(err.Error()) && isDoltOptimisticLockError(err) {
			return nil
		}
		// If beads isn't configured at all, skip the health check
		if strings.Contains(err.Error(), "does not exist") || errors.Is(err, beads.ErrNotInstalled) {
			return nil
		}
		// Fail fast on config/init errors — retrying won't help (gt-2ra, gas-tc4)
		if isDoltConfigError(err) {
			return fmt.Errorf("%w: %v\n\nRecovery: run 'gt doctor' to see the failing check, then 'gt doctor fix <check>' to repair just that one.\n"+
				"If that doesn't help, try: bd init --force --server", ErrDoltUnhealthy, err)
		}
		lastErr = err
		if attempt < doltMaxRetries {
			backoff := doltBackoff(attempt)
			style.PrintWarning("Dolt health check attempt %d failed, retrying in %v...", attempt, backoff)
			m.clk().Sleep(backoff)
		}
	}

	// If the persistent failure looks like read-only, attempt server recovery
	// before giving up. This is the gt-level recovery path (gt-chx92).
	if lastErr != nil && doltserver.IsReadOnlyError(lastErr.Error()) {
		recoverFn := m.recoverReadOnly
		if recoverFn == nil {
			recoverFn = doltserver.RecoverReadOnly
		}
		if recoverErr := recoverFn(m.townRoot); recoverErr == nil {
			// Recovery succeeded — verify health once more
			_, err := m.beads.Show("__health_check_nonexistent__")
			if err == nil || errors.Is(err, beads.ErrNotFound) {
				return nil
			}
		}
	}

	return fmt.Errorf("%w: %v\n\nRecovery: run 'gt doctor' to see the failing check, then 'gt doctor fix <check>' to repair just that one (or 'gt dolt status' for server health)", ErrDoltUnhealthy, lastErr)
}

// CheckDoltServerCapacity verifies the Dolt server has capacity for new connections.
// This is an admission control gate: if the server is near its max_connections limit,
// spawning another polecat (which will make many bd calls) could overwhelm it.
// Returns nil if capacity is available, ErrDoltAtCapacity if the server is overloaded.
// Fails closed if the check errors — a server that can't report capacity is likely
// already under stress (gt-lfc0d).
func (m *Manager) CheckDoltServerCapacity() error {
	// NOTE: Prior to gt-lph, this method called workspace.Find to locate townRoot,
	// which could fail and silently skip the capacity check (return nil). Now that
	// m.townRoot is computed deterministically at Manager construction, errors from
	// HasConnectionCapacity always propagate — this is intentional. A server that
	// can't report capacity is likely under stress, and silently passing was a
	// latent bug that allowed connection storms under load (gt-lfc0d).
	hasCapacity, active, err := doltserver.HasConnectionCapacity(m.townRoot)
	if err != nil {
		// Fail closed: if we can't check capacity, the server may be overloaded.
		// Proceeding optimistically caused read-only mode under load (gt-lfc0d).
		return fmt.Errorf("%w: capacity check failed: %v", ErrDoltAtCapacity, err)
	}

	if !hasCapacity {
		return fmt.Errorf("%w: %d active connections (server near limit)", ErrDoltAtCapacity, active)
	}

	return nil
}

// createAgentBeadWithRetry claims the seat on its intent record, then wraps
// beads.CreateOrReopenAgentBead with retry logic for its agent bead.
//
// The claim comes first, in the one write that names the agent and the hook
// bead, so the seat is taken from the moment it is allocated and never handed
// out unclaimed (gt-wbokd1). It runs inside the locks the caller already
// holds: the polecat's own lock on every path, and the sling's seat-pick lock
// on the reuse path, so no new lock is taken. A fresh name is reserved by its
// directory. A claim that cannot be written fails the allocation, and the
// record is read back so a held seat is refused rather than handed out
// unclaimed; a failed agent bead write after the claim gives it back.
//
// A blank agent or hook bead claims nothing: the record is left as it is, so a
// sling that names neither does not clear the previous session's submitted
// work waiting to land (gt-wbokd1).
//
// For transient Dolt failures (server exists but write fails), retries with backoff
// and fails hard — a polecat without an agent bead is untrackable.
// If beads is not configured (no .beads directory), warns and returns nil
// since this indicates a test/setup environment, not a Dolt failure; the claim
// stays, the intent record being the only tracking there is.
// Fails fast on configuration/initialization errors (gt-2ra) — these are not
// transient and retrying them wastes ~3 minutes for identical failures.
func (m *Manager) createAgentBeadWithRetry(name string, fields *beads.AgentFields) error {
	seat := intentSeat(m.rig.Name, name)
	agent, bead := strings.TrimSpace(fields.Agent), strings.TrimSpace(fields.HookBead)
	// A claim needs both: with either blank there is no seat to take, and
	// RecordClaim would rewrite the record and drop work waiting to land.
	claimed := agent != "" && bead != ""
	if claimed {
		if err := intent.RecordClaim(m.townRoot, seat, agent, bead, "gt sling", m.clk().Now()); err != nil {
			return fmt.Errorf("claiming seat %s: %w", seat, err)
		}
		if err := m.requireClaim(seat, bead); err != nil {
			return err
		}
	}
	agentID := m.agentBeadID(name)
	var lastErr error
	for attempt := 1; attempt <= doltMaxRetries; attempt++ {
		_, err := beads.CreateOrReopenAgentBead(m.agentBeads(), agentID, agentID, fields)
		if err == nil {
			return nil
		}
		lastErr = err
		// If beads directory doesn't exist, this is a test/setup env — warn only
		if strings.Contains(err.Error(), "does not exist") || errors.Is(err, beads.ErrNotInstalled) {
			style.PrintWarning("could not create agent bead (beads not configured): %v", err)
			return nil
		}
		// Fail fast on config/init errors — retrying won't help (gt-2ra)
		if isDoltConfigError(err) {
			return m.giveBackClaim(seat, bead, claimed,
				fmt.Errorf("agent bead creation failed (DB not initialized — not retrying): %w", err))
		}
		if attempt < doltMaxRetries {
			backoff := doltBackoff(attempt)
			style.PrintWarning("agent bead creation attempt %d failed, retrying in %v: %v", attempt, backoff, err)
			m.clk().Sleep(backoff)
		}
	}
	return m.giveBackClaim(seat, bead, claimed,
		fmt.Errorf("creating agent bead after %d attempts: %w", doltMaxRetries, lastErr))
}

// requireClaim reads the seat's record back after the claim and refuses the
// allocation unless the record names bead as its slung bead (gt-wbokd1).
// RecordClaim does not report a held record — markSlung leaves it unrecorded
// and returns nil — so without this read a held seat would be handed out
// unclaimed. The refusal names the seat and, for a held record, its hold
// reason; an unreadable record reads as held and is refused the same way.
func (m *Manager) requireClaim(seat intent.Seat, bead string) error {
	rec, err := intent.Read(m.townRoot, seat)
	if err == nil && rec.SlungBead == bead {
		return nil
	}
	reason := rec.HoldReason()
	if reason == "" {
		reason = "the record does not name " + bead
	}
	return fmt.Errorf("claiming seat %s: the claim for %s was not recorded: %s", seat, bead, reason)
}

// giveBackClaim clears the claim a failed agent bead write leaves on the seat's
// record and returns the write's error (gt-wbokd1). Nothing was claimed when
// the allocation named no agent or bead, so there is nothing to clear. A clear
// that fails is warned about, naming the seat; the allocation still fails on
// the bead write, the cause.
func (m *Manager) giveBackClaim(seat intent.Seat, bead string, claimed bool, cause error) error {
	if !claimed {
		return cause
	}
	if _, err := intent.ClearClaim(m.townRoot, seat, bead, "gt sling", m.clk().Now()); err != nil {
		m.warnf("could not give back the claim on seat %s: %v", seat, err)
	}
	return cause
}

// agentBeads is the Manager's Client handle on its bead database: the one
// openPolecatBeads opened with dual-scope agent-bead resolution (gt-8we).
// Every caller passes it to a beads.Client free function; the agent-bead
// scope it carries changes per-ID resolution only, so a List-based read (the
// merge-request scan) answers the same question through it.
func (m *Manager) agentBeads() beads.Client {
	return m.agentBD
}

func (m *Manager) resetAgentBeadForReuse(agentID, reason string) error {
	return beads.ResetAgentBeadForReuse(m.agentBeads(), agentID, reason)
}

// SetAgentStateWithRetry wraps SetAgentState with retry logic.
// Returns an error after exhausting retries, but callers may choose to warn
// rather than fail — e.g., in StartSession where the tmux session is already
// running and failing hard would orphan it. Agent state is a monitoring
// concern, not a correctness requirement.
// Fails fast on configuration/initialization errors (gt-2ra).
func (m *Manager) SetAgentStateWithRetry(name string, state string) error {
	var lastErr error
	for attempt := 1; attempt <= doltStateRetries; attempt++ {
		err := m.SetAgentState(name, state)
		if err == nil {
			return nil
		}
		lastErr = err
		// Fail fast on config/init errors — retrying won't help (gt-2ra)
		if isDoltConfigError(err) {
			return fmt.Errorf("setting agent state failed (DB not initialized — not retrying): %w", err)
		}
		if attempt < doltStateRetries {
			backoff := doltBackoff(attempt)
			style.PrintWarning("SetAgentState attempt %d failed, retrying in %v: %v", attempt, backoff, err)
			m.clk().Sleep(backoff)
		}
	}
	return fmt.Errorf("setting agent state after %d attempts: %w", doltStateRetries, lastErr)
}

// assigneeID returns the beads assignee identifier for a polecat.
// Format: "rig/polecats/polecatName" (e.g., "gastown/polecats/Toast")
func (m *Manager) assigneeID(name string) string {
	return fmt.Sprintf("%s/polecats/%s", m.rig.Name, name)
}

// agentBeadID returns the agent bead ID for a polecat.
// Format: "<prefix>-<rig>-polecat-<name>" (e.g., "gt-gastown-polecat-Toast", "bd-beads-polecat-obsidian")
// The prefix is looked up from routes.jsonl to support rigs with custom prefixes.
// Uses the town root computed at Manager construction for deterministic IDs
// regardless of call site (gt-lph).
func (m *Manager) agentBeadID(name string) string {
	prefix := beads.GetPrefixForRig(m.townRoot, m.rig.Name)
	return beads.PolecatBeadIDWithPrefix(prefix, m.rig.Name, name)
}

// getCleanupStatusFromBead reads a seat's cleanup status from its intent
// record, else its agent bead (nil fields on a failed read), else CleanupUnknown.
// batch, if non-nil and populated, is consulted before falling back to a
// per-polecat bd call — see beadsBatch.
// ZFC #10: This is the ZFC-compliant way to check if removal is safe.
func (m *Manager) getCleanupStatusFromBead(name string, batch *beadsBatch) CleanupStatus {
	agentID := m.agentBeadID(name)
	_, beadFields, lookupErr := m.lookupAgentBead(agentID, batch)
	if lookupErr != nil {
		beadFields = nil
	}
	fields, err := m.SeatFields(name, beadFields)
	if err != nil || fields == nil || fields.CleanupStatus == "" {
		return CleanupUnknown
	}
	return CleanupStatus(fields.CleanupStatus)
}

// checkCleanupStatus validates the cleanup status against removal safety rules.
// Returns an error if removal should be blocked based on the status.
// force=true: allow has_uncommitted and has_unpushed, block has_stash
// force=false: block all non-clean statuses
func (m *Manager) checkCleanupStatus(name string, status CleanupStatus, force bool) error {
	// Clean status is always safe
	if status.IsSafe() {
		return nil
	}

	// With force, uncommitted changes can be bypassed
	if force && status.CanForceRemove() {
		return nil
	}

	// Map status to appropriate error
	switch status {
	case CleanupUncommitted:
		return &UncommittedWorkError{
			PolecatName: name,
			Status:      &git.UncommittedWorkStatus{HasUncommittedChanges: true},
		}
	case CleanupStash:
		return &UncommittedWorkError{
			PolecatName: name,
			Status:      &git.UncommittedWorkStatus{StashCount: 1},
		}
	case CleanupUnpushed:
		return &UncommittedWorkError{
			PolecatName: name,
			Status:      &git.UncommittedWorkStatus{UnpushedCommits: 1},
		}
	default:
		// Unknown status - be conservative and block
		return &UncommittedWorkError{
			PolecatName: name,
			Status:      &git.UncommittedWorkStatus{HasUncommittedChanges: true},
		}
	}
}

// probeReportsWork reads a CheckUncommittedWork probe for a caller that must
// not read the worktree as clean: the facts the probe gathered are not clean by
// clean's reading, or the probe could not judge what the remote already holds
// (git.ErrComparisonUnjudgeable), which leaves the unpushed-commit count unknown
// and so reads as work no remote has (gt-gy5ro). A probe that failed any other
// way returns no status at all, and a status that was never gathered has no
// facts to judge.
func probeReportsWork(status *git.UncommittedWorkStatus, err error, clean func(*git.UncommittedWorkStatus) bool) bool {
	if errors.Is(err, git.ErrComparisonUnjudgeable) {
		return true
	}
	return err == nil && !clean(status)
}

// workRefusal names why a probe that probeReportsWork reported refuses to
// discard the worktree: an unjudged comparison says so itself, since the facts
// it could not gather are exactly what it cannot describe.
func workRefusal(name string, status *git.UncommittedWorkStatus, err error) error {
	if errors.Is(err, git.ErrComparisonUnjudgeable) {
		return &UnjudgedWorkError{PolecatName: name, Cause: err}
	}
	return &UncommittedWorkError{PolecatName: name, Status: status}
}

// repoBase returns the git directory and Git object to use for worktree operations:
// the rig's shared bare repo (.repo.git). The bare repo architecture allows all
// worktrees (refinery, polecats) to share branch visibility.
func (m *Manager) repoBase() (gitRepo, error) {
	bareRepoPath := constants.RigBareRepoPath(m.rig.Path)
	if info, err := os.Stat(bareRepoPath); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("no .repo.git under %s", m.rig.Path)
	}
	return m.gits.OpenDir(bareRepoPath, ""), nil
}

// polecatDir returns the parent directory for a polecat.
// This is polecats/<name>/ - the polecat's home directory.
func (m *Manager) polecatDir(name string) string {
	return filepath.Join(m.rig.Path, "polecats", name)
}

// pendingPath returns the path of the allocation reservation marker for a name.
// Written inside the pool lock by AllocateName; removed by AddWithOptions after
// the polecat directory is created. Prevents concurrent processes from allocating
// the same name during the window between pool save and directory creation.
func (m *Manager) pendingPath(name string) string {
	return filepath.Join(m.rig.Path, "polecats", name+".pending")
}

// clonePath returns the path where the git worktree lives.
// New structure: polecats/<name>/<rigname>/ - gives LLMs recognizable repo context.
// Falls back to old structure: polecats/<name>/ for backward compatibility.
func (m *Manager) clonePath(name string) string {
	// New structure: polecats/<name>/<rigname>/
	newPath := filepath.Join(m.rig.Path, "polecats", name, m.rig.Name)
	if info, err := os.Stat(newPath); err == nil && info.IsDir() {
		return newPath
	}

	// Old structure: polecats/<name>/ (backward compat)
	oldPath := filepath.Join(m.rig.Path, "polecats", name)
	if info, err := os.Stat(oldPath); err == nil && info.IsDir() {
		// Check if this is actually a git worktree (has .git file or dir)
		gitPath := filepath.Join(oldPath, ".git")
		if _, err := os.Stat(gitPath); err == nil {
			return oldPath
		}
	}

	// Default to new structure for new polecats
	return newPath
}

// ClonePath returns the path to a polecat's git worktree.
func (m *Manager) ClonePath(name string) string {
	return m.clonePath(name)
}

// exists checks if a polecat exists.
func (m *Manager) exists(name string) bool {
	_, err := os.Stat(m.polecatDir(name))
	return err == nil
}

// AddOptions configures polecat creation.
type AddOptions struct {
	HookBead   string // Bead ID to set as hook_bead at spawn time (atomic assignment)
	Agent      string // Agent the seat is spawned on; written to the agent bead with HookBead so the dashboard names it after the session ends
	BaseBranch string // Override base branch for worktree (e.g., "origin/integration/gt-epic")
	// ResumeBranch reuses an existing branch (typically a PR head) instead of a
	// fresh polecat/<name>/<bead>+<ts> branch (gh#3602). A branch under this seat's
	// own prefix (polecat/<name>/) IS the polecat's branch; another seat's branch only
	// starts it, the seat getting a branch of its own because the per-seat push rule
	// refuses a push to it (gt-8d2lv3). Excludes BaseBranch; empty: fresh branch.
	ResumeBranch string
	// AllowRecovery reuses a seat the workstate gate reads as NEEDS_RECOVERY,
	// for a dispatch that resumes the very branch that work is on (gt-lid6d):
	// a rejected bead goes back to the polecat that built it, and the commits
	// the gate refuses on are that attempt, not new work. Only a seat that is
	// not working and holds no hook for another bead qualifies, and a parked
	// seat is still refused. The zero value keeps the gate's verdict.
	AllowRecovery bool
	// AvoidNames is the pool names this allocation must not draw: each one's
	// gateway sandbox is in a terminal failure phase, so a session started on
	// it dies before the seat exists (gt-zapy97). Only the draw is affected;
	// a named allocation still creates exactly its own name.
	AvoidNames []string
}

// Add creates a new polecat as a git worktree from the repo base.
// Uses the shared bare repo (.repo.git).
// This is much faster than a full clone and shares objects with all worktrees.
// buildBranchName creates a branch name using the configured template or default format.
// Supported template variables:
// - {user}: git config user.name
// - {year}: current year (YY format)
// - {month}: current month (MM format)
// - {name}: polecat name
// - {issue}: issue ID (without prefix)
// - {description}: sanitized issue title
// - {timestamp}: unique timestamp
//
// If no template is configured or template is empty, uses default format:
// - polecat/{name}/{issue}+{timestamp} when issue is available
// - polecat/{name}-{timestamp} otherwise
func (m *Manager) buildBranchName(name, issue string) string {
	template := m.rig.GetStringConfig("polecat_branch_template")
	clock := m.now
	if clock == nil {
		clock = time.Now
	}
	stamps := m.stamps
	if stamps == nil {
		stamps = processBranchStamps
	}

	// No template configured - use default behavior for backward compatibility
	if template == "" {
		return FormatGeneratedBranchName(name, issue, stamps.next(clock))
	}

	// Build template variables
	vars := make(map[string]string)

	// {user} - from git config user.name
	if userName, err := m.git.ConfigGet("user.name"); err == nil && userName != "" {
		vars["{user}"] = userName
	} else {
		vars["{user}"] = "unknown"
	}

	// {year} and {month}
	now := clock()
	vars["{year}"] = now.Format("06")  // YY format
	vars["{month}"] = now.Format("01") // MM format

	// {name}
	vars["{name}"] = name

	// {timestamp}
	vars["{timestamp}"] = stamps.next(clock)

	// {issue} - issue ID without prefix
	if issue != "" {
		// Strip prefix (e.g., "gt-123" -> "123")
		if idx := strings.Index(issue, "-"); idx >= 0 {
			vars["{issue}"] = issue[idx+1:]
		} else {
			vars["{issue}"] = issue
		}
	} else {
		vars["{issue}"] = ""
	}

	// {description} - try to get from beads if issue is set
	if issue != "" {
		if issueData, err := m.beads.Show(issue); err == nil && issueData.Title != "" {
			// Sanitize title for branch name: lowercase, replace spaces/special chars with hyphens
			desc := strings.ToLower(issueData.Title)
			desc = strings.Map(func(r rune) rune {
				if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
					return r
				}
				return '-'
			}, desc)
			// Remove consecutive hyphens and trim
			desc = strings.Trim(desc, "-")
			for strings.Contains(desc, "--") {
				desc = strings.ReplaceAll(desc, "--", "-")
			}
			// Limit length to keep branch names reasonable
			if len(desc) > 40 {
				desc = desc[:40]
			}
			vars["{description}"] = desc
		} else {
			vars["{description}"] = ""
		}
	} else {
		vars["{description}"] = ""
	}

	// Replace all variables in template
	result := template
	for key, value := range vars {
		result = strings.ReplaceAll(result, key, value)
	}

	// Clean up any remaining empty segments (e.g., "adam///" -> "adam")
	parts := strings.Split(result, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			cleanParts = append(cleanParts, part)
		}
	}
	result = strings.Join(cleanParts, "/")

	return result
}

// Polecat state is derived from beads assignee field, not state.json.
//
// Branch naming: Each polecat run gets a unique branch (polecat/<name>-<timestamp>).
// This prevents drift issues from stale branches and ensures a clean starting state.
// Old branches are ephemeral and never pushed to origin.
func (m *Manager) Add(name string) (*Polecat, error) {
	return m.AddWithOptions(name, AddOptions{})
}

// AllocateAndAdd atomically allocates a name and creates a polecat.
// This eliminates the TOCTOU race between AllocateName and AddWithOptions
// (GH#2215) by holding the pool lock through directory creation, ensuring
// no concurrent process can allocate the same name.
//
// The git processes one allocate starts, and how many of each, are pinned by
// TestIntegrationAllocateAndAddGitProcesses in
// allocate_budget_integration_test.go, whose table is the one place the counts
// are stated.
func (m *Manager) AllocateAndAdd(opts AddOptions) (string, *Polecat, error) {
	name, p, err := m.allocateAndAddPoolLocked(opts)
	// The pruned worktree entries are git work, run after the lock is back: a
	// spawn holds the pool lock for the count-and-claim only, so the other
	// spawns of the rig do not wait out a git call of this one (gt-vaivp).
	m.pruneWorktrees()
	return name, p, err
}

// allocateAndAddPoolLocked is AllocateAndAdd under the pool lock, which it
// releases before returning.
func (m *Manager) allocateAndAddPoolLocked(opts AddOptions) (string, *Polecat, error) {
	// Hold pool lock across allocation + directory creation to close the
	// race window where a concurrent AllocateName could miss the pending
	// marker and reallocate the same name.
	poolLock, err := m.lockPool()
	if err != nil {
		return "", nil, err
	}

	m.reconcilePoolInternal()

	// A name whose gateway sandbox is stale cannot take a sling, so it is
	// marked in use after the reconcile that rebuilds InUse from the
	// directories: Allocate then draws the next free name, and the mark is
	// gone with the next reconcile (gt-zapy97). An overflow name never comes
	// back, so only a themed or seat-listed name is affected.
	for _, name := range opts.AvoidNames {
		m.namePool.MarkInUse(name)
	}

	// A drawn name can already be a polecat created outside the pool: the
	// manual add path (gt polecat add → AddWithOptions) takes only the
	// per-polecat lock, so it lands between the reconcile above and the
	// per-polecat lock below, unseen by that reconcile. MkdirAll then succeeds
	// on the directory it made, hiding the collision until the rollback path
	// RemoveAll's it. Re-check under the per-polecat lock and draw another
	// name instead (gt-dziey).
	//
	// Retries terminate: Allocate marks the name in use and reconcile does not
	// run again here, so each attempt consumes a distinct name.
	const allocationAttempts = 3
	var (
		name        string
		polecatLock *flock.Flock
		polecatDir  string
	)
	for attempt := 0; ; attempt++ {
		if name, err = m.namePool.Allocate(); err != nil {
			_ = poolLock.Unlock()
			return "", nil, err
		}

		if err := m.namePool.Save(); err != nil {
			_ = poolLock.Unlock()
			return "", nil, fmt.Errorf("saving pool state: %w", err)
		}

		if m.afterPoolNameAllocated != nil {
			m.afterPoolNameAllocated(name)
		}

		// Acquire per-polecat lock while still holding pool lock
		if polecatLock, err = m.lockPolecat(name); err != nil {
			_ = poolLock.Unlock()
			return "", nil, err
		}

		polecatDir = m.polecatDir(name)
		if !m.exists(name) {
			break
		}

		_ = polecatLock.Unlock()
		if attempt+1 >= allocationAttempts {
			_ = poolLock.Unlock()
			return "", nil, fmt.Errorf("allocating a polecat name: %d names drawn are each already a polecat created outside the pool", allocationAttempts)
		}
	}

	// Create polecat directory while holding both locks
	if err := os.MkdirAll(polecatDir, 0755); err != nil {
		_ = polecatLock.Unlock()
		_ = poolLock.Unlock()
		return "", nil, fmt.Errorf("creating polecat dir: %w", err)
	}

	// Kill any lingering tmux session for this name (gt-pqf9x)
	if m.tmux != nil {
		if alive, _ := m.hasSession(m.sessionName(name)); alive {
			_ = m.killSession(name, "polecat allocate: lingering session of a reallocated name")
		}
	}

	// Clear any heartbeat left behind by a previous incarnation of this name
	// (gt-5mkr). Without this, the idle reaper reads the PREVIOUS incarnation's
	// stale timestamp/state (e.g. state=exiting from hours ago) against the new
	// session and reaps it within one tick of the session starting, even though
	// the new incarnation hasn't written its own heartbeat yet.
	sessionName := m.sessionName(name)
	RemoveSessionHeartbeat(m.townRoot, sessionName)

	// Directory exists — pool lock can be released. No concurrent AllocateName
	// can reallocate this name because reconcilePoolInternal will see the directory.
	_ = poolLock.Unlock()

	// Continue with the rest of AddWithOptions under the polecat lock only.
	// addWithOptionsLocked expects the polecat directory to already exist
	// and the polecat lock to be held by the caller.
	p, err := m.addWithOptionsLocked(name, opts, polecatDir)
	_ = polecatLock.Unlock()
	if err != nil {
		return "", nil, err
	}
	return name, p, nil
}

// AddNamedWithOptions creates a polecat by an operator-chosen name (gt sling
// <bead> <rig>/<name> --create, gt-2w4f9). It reserves the name the way
// AllocateAndAdd does — directory created under the pool lock — so a
// concurrent AllocateAndAdd cannot be handed the same name mid-build and tear
// the new polecat down on its own error path. The name must pass
// ValidatePoolName; an existing polecat of that name is ErrPolecatExists.
func (m *Manager) AddNamedWithOptions(name string, opts AddOptions) (*Polecat, error) {
	if err := ValidatePoolName(name); err != nil {
		return nil, fmt.Errorf("invalid polecat name: %w", err)
	}

	poolLock, err := m.lockPool()
	if err != nil {
		return nil, err
	}
	if m.exists(name) {
		_ = poolLock.Unlock()
		return nil, ErrPolecatExists
	}
	polecatLock, err := m.lockPolecat(name)
	if err != nil {
		_ = poolLock.Unlock()
		return nil, err
	}
	// Re-check under the polecat lock: a holder that created it in between.
	if m.exists(name) {
		_ = polecatLock.Unlock()
		_ = poolLock.Unlock()
		return nil, ErrPolecatExists
	}
	polecatDir := m.polecatDir(name)
	if err := os.MkdirAll(polecatDir, 0755); err != nil {
		_ = polecatLock.Unlock()
		_ = poolLock.Unlock()
		return nil, fmt.Errorf("creating polecat dir: %w", err)
	}
	m.namePool.MarkInUse(name)
	_ = m.namePool.Save() // the directory is the reservation; the pool file is a cache

	// Same fresh-incarnation hygiene as AllocateAndAdd (gt-pqf9x, gt-5mkr).
	sessionName := m.sessionName(name)
	if m.tmux != nil {
		if alive, _ := m.hasSession(sessionName); alive {
			_ = m.killSession(name, "polecat add: lingering session of a reallocated name")
		}
	}
	RemoveSessionHeartbeat(m.townRoot, sessionName)

	// The directory now reserves the name: reconcilePoolInternal sees it.
	_ = poolLock.Unlock()
	if m.afterNamedReserved != nil {
		m.afterNamedReserved(name)
	}

	p, err := m.addWithOptionsLocked(name, opts, polecatDir)
	_ = polecatLock.Unlock()
	return p, err
}

// resumeFetchTimeout bounds the fetch of a resume branch. That fetch carries a
// whole branch's history, not the small targeted query git.RemoteQueryTimeout
// bounds, so a slow link must not cut it at the remote-query bound (gt-nh02an).
const resumeFetchTimeout = 2 * time.Minute

// addWithOptionsLocked performs the expensive parts of polecat creation
// (worktree, beads, settings) after the directory has been created.
// Caller MUST hold the polecat lock and have already created polecatDir.
func (m *Manager) addWithOptionsLocked(name string, opts AddOptions, polecatDir string) (_ *Polecat, retErr error) {

	// Pre-check: Verify sufficient disk space before expensive worktree creation.
	if level, msg, err := m.checkDiskSpace(m.rig.Path); err == nil && level == util.DiskSpaceCritical {
		return nil, fmt.Errorf("%w: %s", ErrDiskSpaceLow, msg)
	}

	clonePath := filepath.Join(polecatDir, m.rig.Name)
	branchName := opts.ResumeBranch
	if branchName == "" {
		branchName = m.buildBranchName(name, opts.HookBead)
	}

	// Track resources created for rollback on error.
	var worktreeCreated bool
	cleanupOnError := func() {
		aid := m.agentBeadID(name)
		_ = m.resetAgentBeadForReuse(aid, "spawn rollback")

		if worktreeCreated {
			if rg, repoErr := m.repoBase(); repoErr == nil {
				_ = rg.WorktreeRemove(clonePath, true)
			}
		}

		_ = os.RemoveAll(polecatDir)

		m.namePool.Release(name)
		_ = m.namePool.Save()
	}

	repoGit, err := m.repoBase()
	if err != nil {
		cleanupOnError()
		return nil, fmt.Errorf("finding repo base: %w", err)
	}

	if err := repoGit.Fetch("origin"); err != nil {
		style.PrintWarning("could not fetch origin: %v", err)
	}

	if opts.ResumeBranch != "" {
		// Resume an existing branch (gh#3602): fetch its latest tip, then attach the
		// worktree directly to it.
		if err := m.claimBranch(repoGit, opts.ResumeBranch, opts.HookBead); err != nil {
			cleanupOnError()
			return nil, fmt.Errorf("creating worktree on existing branch %s: %w", opts.ResumeBranch, err)
		}
		if err := repoGit.FetchBranchWithTimeout("origin", opts.ResumeBranch, resumeFetchTimeout); err != nil {
			// Offline is a supported resume: continue from the refs already here.
			style.PrintWarning("could not fetch resume branch %s: %v", opts.ResumeBranch, err)
		}
		if err := repoGit.WorktreeAddExistingForce(clonePath, opts.ResumeBranch); err != nil {
			cleanupOnError()
			return nil, fmt.Errorf("creating worktree on existing branch %s: %w", opts.ResumeBranch, err)
		}
		worktreeCreated = true
		if err := m.advanceResumeBranch(clonePath, opts.ResumeBranch); err != nil {
			cleanupOnError()
			return nil, err
		}
		branchName, err = m.ownBranchForResume(clonePath, name, opts.ResumeBranch, opts.HookBead)
		if err != nil {
			cleanupOnError()
			return nil, err
		}
	} else {
		var startPoint string
		if opts.BaseBranch != "" {
			startPoint = opts.BaseBranch
		} else {
			startPoint = fmt.Sprintf("origin/%s", m.rig.DefaultBranch())
		}

		// The worktree add fails on a missing start point, so the ref is checked
		// only to name that failure, not on every allocate (gt-dwpx1j).
		if err := repoGit.WorktreeAddFromRef(clonePath, branchName, startPoint); err != nil {
			cleanupOnError()
			exists, refErr := repoGit.RefExists(startPoint)
			if refErr != nil {
				return nil, fmt.Errorf("creating worktree from %s: %w (checking the ref afterwards failed too: %v)", startPoint, err, refErr)
			}
			if !exists {
				return nil, fmt.Errorf("configured default_branch not found as %s in bare repo\n\n"+
					"Possible causes:\n"+
					"  - Branch doesn't exist on the remote (create it there first)\n"+
					"  - default_branch is misconfigured (check %s/config.json)\n"+
					"  - Bare repo fetch failed (try: git -C %s fetch origin)\n\n"+
					"Run 'gt doctor' to diagnose.",
					startPoint, m.rig.Path, filepath.Join(m.rig.Path, ".repo.git"))
			}
			return nil, fmt.Errorf("creating worktree from %s: %w", startPoint, err)
		}
		worktreeCreated = true
	}

	// With no base the start point is origin/<default>, a remote-tracking ref, and
	// the worktree add above already recorded it as the branch's upstream: the
	// pin would write the same two values again (gt-gol613).
	if opts.BaseBranch != "" {
		pinBranchUpstream(repoGit, branchName, m.branchBaseRef(opts.BaseBranch))
	}

	// Provision CLAUDE.md with gt done instructions (same as AddWithOptions path).
	lockedRigName := filepath.Base(m.rig.Path)
	if _, err := templates.CreatePolecatCLAUDEmd(clonePath, lockedRigName, name); err != nil {
		style.PrintWarning("could not provision polecat CLAUDE.md: %v", err)
	}

	if err := m.setupSharedBeads(clonePath); err != nil {
		cleanupOnError()
		return nil, fmt.Errorf("setting up shared beads: %w (polecat cannot submit MRs without shared beads)", err)
	}

	if err := beads.ProvisionPrimeMDForWorktree(clonePath); err != nil {
		style.PrintWarning("could not provision PRIME.md: %v", err)
	}

	if err := rig.CopyOverlay(m.rig.Path, clonePath); err != nil {
		style.PrintWarning("could not copy overlay files: %v", err)
	}

	if err := m.ensureLocalExcludes(clonePath); err != nil {
		style.PrintWarning("could not update local git excludes: %v", err)
	}

	polecatSettingsDir := config.RoleSettingsDir("polecat", m.rig.Path)
	if err := runtime.EnsureSettingsForRole(polecatSettingsDir, clonePath, "polecat"); err != nil {
		style.PrintWarning("could not install runtime settings: %v", err)
	}

	if err := rig.RunSetupHooks(m.rig.Path, clonePath); err != nil {
		style.PrintWarning("could not run setup hooks: %v", err)
	}
	if err := m.runSetupCommand(clonePath); err != nil {
		cleanupOnError()
		return nil, err
	}

	if err = m.createAgentBeadWithRetry(name, &beads.AgentFields{
		RoleType:   "polecat",
		Rig:        m.rig.Name,
		AgentState: "spawning",
		HookBead:   opts.HookBead,
		Agent:      opts.Agent,
	}); err != nil {
		cleanupOnError()
		return nil, fmt.Errorf("agent bead required for polecat tracking: %w", err)
	}

	now := time.Now()
	polecat := &Polecat{
		Name:      name,
		Rig:       m.rig.Name,
		State:     StateWorking,
		ClonePath: clonePath,
		Branch:    branchName,
		CreatedAt: now,
		UpdatedAt: now,
	}

	return polecat, nil
}

// AddWithOptions creates a new polecat with the specified options.
// This allows setting hook_bead atomically at creation time, avoiding
// cross-beads routing issues when slinging work to new polecats.
//
// Unlike the pool paths (AllocateAndAdd, AddNamedWithOptions) this one takes
// only the per-polecat lock: the caller named the polecat, so there is no name
// to draw from the pool. Every creation path takes that lock before MkdirAll,
// and AllocateAndAdd re-checks existence under it, so a name is either free
// here or already built (gt-dziey).
func (m *Manager) AddWithOptions(name string, opts AddOptions) (_ *Polecat, retErr error) {
	// Acquire per-polecat file lock to prevent concurrent Add/Remove/Repair races
	fl, err := m.lockPolecat(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fl.Unlock() }()

	if m.exists(name) {
		return nil, ErrPolecatExists
	}

	// Pre-check: Verify sufficient disk space before creating worktree.
	// Spawning a polecat creates a git worktree, copies overlay files, and writes
	// beads state — all requiring disk I/O. If the disk is nearly full, fail early
	// with a clear message rather than leaving a half-created polecat.
	// See: disk-space-resilience — 5 polecats died silently on disk exhaustion.
	if level, msg, err := m.checkDiskSpace(m.rig.Path); err == nil && level == util.DiskSpaceCritical {
		return nil, fmt.Errorf("%w: %s", ErrDiskSpaceLow, msg)
	}

	// New structure: polecats/<name>/<rigname>/ for LLM ergonomics
	// The polecat's home dir is polecats/<name>/, worktree is polecats/<name>/<rigname>/
	polecatDir := m.polecatDir(name)
	clonePath := filepath.Join(polecatDir, m.rig.Name)

	// Build branch name using configured template or default format.
	// When resuming (gh#3602) the resume branch stands in until it is known
	// whether it is this seat's own; a fresh name is built only if it is not.
	branchName := opts.ResumeBranch
	if branchName == "" {
		branchName = m.buildBranchName(name, opts.HookBead)
	}

	// Create polecat directory (polecats/<name>/)
	if err := os.MkdirAll(polecatDir, 0755); err != nil {
		return nil, fmt.Errorf("creating polecat dir: %w", err)
	}

	// Directory created — remove the allocation reservation marker.
	// reconcilePoolInternal will now find the directory directly and treat the
	// name as in-use without needing the .pending file.
	_ = os.Remove(m.pendingPath(name))

	// Track resources created for rollback on error.
	// AddWithOptions creates several resources in sequence (directory, worktree,
	// agent bead); on failure, all created resources must be cleaned up to prevent
	// leaking names, orphaning beads, or leaving stale worktree registrations.
	// See: gt-2vs22
	var worktreeCreated bool
	cleanupOnError := func() {
		// Best-effort reset of agent bead (may have been partially created
		// by a failed createAgentBeadWithRetry)
		aid := m.agentBeadID(name)
		_ = m.resetAgentBeadForReuse(aid, "spawn rollback")

		// Remove git worktree registration if worktree was successfully added.
		// Must happen before directory removal so git can clean up properly.
		if worktreeCreated {
			if rg, repoErr := m.repoBase(); repoErr == nil {
				_ = rg.WorktreeRemove(clonePath, true)
			}
		}

		// Remove polecat directory
		_ = os.RemoveAll(polecatDir)

		// Release name back to pool so it can be reallocated immediately
		// rather than waiting for the next reconcile cycle.
		m.namePool.Release(name)
		_ = m.namePool.Save()
	}

	// Get the repo base (the shared bare repo)
	repoGit, err := m.repoBase()
	if err != nil {
		cleanupOnError()
		return nil, fmt.Errorf("finding repo base: %w", err)
	}

	// Fetch latest from origin to ensure worktree starts from up-to-date code
	if err := repoGit.Fetch("origin"); err != nil {
		// Non-fatal - proceed with potentially stale code
		style.PrintWarning("could not fetch origin: %v", err)
	}

	if opts.ResumeBranch != "" {
		// Resume an existing branch (gh#3602): fetch its latest tip, then attach the
		// worktree directly to it.
		if err := m.claimBranch(repoGit, opts.ResumeBranch, opts.HookBead); err != nil {
			cleanupOnError()
			return nil, fmt.Errorf("creating worktree on existing branch %s: %w", opts.ResumeBranch, err)
		}
		if err := repoGit.FetchBranch("origin", opts.ResumeBranch); err != nil {
			style.PrintWarning("could not fetch resume branch %s: %v", opts.ResumeBranch, err)
		}
		if err := repoGit.WorktreeAddExistingForce(clonePath, opts.ResumeBranch); err != nil {
			cleanupOnError()
			return nil, fmt.Errorf("creating worktree on existing branch %s: %w", opts.ResumeBranch, err)
		}
		worktreeCreated = true
		if err := m.advanceResumeBranch(clonePath, opts.ResumeBranch); err != nil {
			cleanupOnError()
			return nil, err
		}
		branchName, err = m.ownBranchForResume(clonePath, name, opts.ResumeBranch, opts.HookBead)
		if err != nil {
			cleanupOnError()
			return nil, err
		}
	} else {
		// Determine the start point for the new worktree
		var startPoint string
		if opts.BaseBranch != "" {
			startPoint = opts.BaseBranch
		} else {
			startPoint = fmt.Sprintf("origin/%s", m.rig.DefaultBranch())
		}

		// Validate that startPoint ref exists before attempting worktree creation
		if exists, err := repoGit.RefExists(startPoint); err != nil {
			cleanupOnError()
			return nil, fmt.Errorf("checking ref %s: %w", startPoint, err)
		} else if !exists {
			cleanupOnError()
			return nil, fmt.Errorf("configured default_branch not found as %s in bare repo\n\n"+
				"Possible causes:\n"+
				"  - Branch doesn't exist on the remote (create it there first)\n"+
				"  - default_branch is misconfigured (check %s/config.json)\n"+
				"  - Bare repo fetch failed (try: git -C %s fetch origin)\n\n"+
				"Run 'gt doctor' to diagnose.",
				startPoint, m.rig.Path, filepath.Join(m.rig.Path, ".repo.git"))
		}

		// Always create fresh branch - unique name guarantees no collision
		// git worktree add -b polecat/<name>-<timestamp> <path> <startpoint>
		// Worktree goes in polecats/<name>/<rigname>/ for LLM ergonomics
		if err := repoGit.WorktreeAddFromRef(clonePath, branchName, startPoint); err != nil {
			cleanupOnError()
			return nil, fmt.Errorf("creating worktree from %s: %w", startPoint, err)
		}
		worktreeCreated = true
	}

	pinBranchUpstream(repoGit, branchName, m.branchBaseRef(opts.BaseBranch))

	// Provision CLAUDE.md with gt done instructions and lifecycle context.
	// This is the primary mechanism for polecats to learn about completion —
	// the file persists across compaction and session restarts (unlike ephemeral
	// gt prime output which scrolls past and gets lost).
	rigName := filepath.Base(m.rig.Path)
	if _, err := templates.CreatePolecatCLAUDEmd(clonePath, rigName, name); err != nil {
		// Non-fatal — polecat can still learn via gt prime hook
		style.PrintWarning("could not provision polecat CLAUDE.md: %v", err)
	}

	// Set up shared beads: polecat uses rig's .beads via redirect file.
	// This eliminates git sync overhead - all polecats share one database.
	// Fatal: without shared beads, gt done writes MR beads to a local .beads/
	// that the Refinery never reads, causing the merge queue to stay empty.
	if err := m.setupSharedBeads(clonePath); err != nil {
		cleanupOnError()
		return nil, fmt.Errorf("setting up shared beads: %w (polecat cannot submit MRs without shared beads)", err)
	}

	// Provision PRIME.md with Gas Town context for this worker.
	// This is the fallback if SessionStart hook fails - ensures polecats
	// always have GUPP and essential Gas Town context.
	if err := beads.ProvisionPrimeMDForWorktree(clonePath); err != nil {
		// Non-fatal - polecat can still work via hook, warn but don't fail
		style.PrintWarning("could not provision PRIME.md: %v", err)
	}

	// Copy overlay files from .runtime/overlay/ to polecat root.
	// This allows services to have .env and other config files at their root.
	if err := rig.CopyOverlay(m.rig.Path, clonePath); err != nil {
		// Non-fatal - log warning but continue
		style.PrintWarning("could not copy overlay files: %v", err)
	}

	// Keep worktree runtime ignores local so the tracked tree stays clean.
	if err := m.ensureLocalExcludes(clonePath); err != nil {
		style.PrintWarning("could not update local git excludes: %v", err)
	}

	// Install runtime settings in the shared polecats parent directory.
	// Settings are passed to Claude Code via --settings flag.
	polecatSettingsDir := config.RoleSettingsDir("polecat", m.rig.Path)
	if err := runtime.EnsureSettingsForRole(polecatSettingsDir, clonePath, "polecat"); err != nil {
		// Non-fatal - log warning but continue
		style.PrintWarning("could not install runtime settings: %v", err)
	}

	// Run setup hooks from .runtime/setup-hooks/.
	// These hooks can inject local git config, copy secrets, or perform other setup tasks.
	if err := rig.RunSetupHooks(m.rig.Path, clonePath); err != nil {
		// Non-fatal - log warning but continue
		style.PrintWarning("could not run setup hooks: %v", err)
	}
	if err := m.runSetupCommand(clonePath); err != nil {
		cleanupOnError()
		return nil, err
	}

	// NOTE: Slash commands (.claude/commands/) are provisioned at town level by gt install.
	// All agents inherit them via Claude's directory traversal - no per-workspace copies needed.

	// Create or reopen agent bead for ZFC compliance (self-report state).
	// State starts as "spawning" - will be updated to "working" when Claude starts.
	// HookBead is set atomically at creation time if provided (avoids cross-beads routing issues).
	// Uses CreateOrReopenAgentBead to handle re-spawning with same name (GH #332).
	// Retries with backoff — a polecat without an agent bead is untrackable (gt-94llt7).
	if err = m.createAgentBeadWithRetry(name, &beads.AgentFields{
		RoleType:   "polecat",
		Rig:        m.rig.Name,
		AgentState: "spawning",
		HookBead:   opts.HookBead, // Set atomically at spawn time
		Agent:      opts.Agent,
	}); err != nil {
		// Hard fail — an untrackable polecat is worse than no polecat
		cleanupOnError()
		return nil, fmt.Errorf("agent bead required for polecat tracking: %w", err)
	}

	// Return polecat with working state (transient model: polecats are spawned with work)
	// State is derived from beads, not stored in state.json
	now := time.Now()
	polecat := &Polecat{
		Name:      name,
		Rig:       m.rig.Name,
		State:     StateWorking, // Transient model: polecat spawns with work
		ClonePath: clonePath,
		Branch:    branchName,
		CreatedAt: now,
		UpdatedAt: now,
	}

	return polecat, nil
}

// RemoveOptions controls Manager.RemoveWithOptions.
type RemoveOptions struct {
	// Force bypasses the uncommitted-changes and unpushed-commit checks.
	Force bool
	// Nuclear bypasses every safety check, including stashes.
	Nuclear bool
	// SelfNuke bypasses the cwd-in-worktree check, for a polecat deleting its
	// own worktree.
	SelfNuke bool
	// Judged carries the surviving-work verdict the caller already reached for
	// a bead, keyed by bead id. unassignWorkBeads replays it instead of asking
	// again, so one removal cannot act on a different answer than the caller's
	// pre-removal decision did (gt-kud90).
	Judged map[string]SurvivalVerdict
}

// Remove deletes a polecat worktree, blocking on uncommitted or unpushed work
// unless force is set.
func (m *Manager) Remove(name string, force bool) error {
	return m.RemoveWithOptions(name, RemoveOptions{Force: force})
}

// RemoveWithOptions deletes a polecat worktree with explicit control over
// safety checks.
//
// ZFC #10: Uses cleanup_status from agent bead if available (polecat self-report),
// falls back to git check for backward compatibility.
func (m *Manager) RemoveWithOptions(name string, opts RemoveOptions) (retErr error) {
	// Acquire per-polecat file lock to prevent concurrent Remove races
	fl, err := m.lockPolecat(name)
	if err != nil {
		return err
	}
	defer func() { _ = fl.Unlock() }()

	return m.removeWithOptionsLocked(name, opts)
}

// CheckShellOutsideWorktree refuses (ErrShellInWorktree) when this process's
// working directory is inside the polecat's worktree, which removing would
// leave the caller's shell in a deleted directory. It fails closed when the
// paths cannot be resolved. A polecat deleting its own worktree (gt done)
// skips it through RemoveOptions.SelfNuke: its session is killed right after,
// so the broken shell is harmless.
// See: https://github.com/steveyegge/gastown/issues/942
func (m *Manager) CheckShellOutsideWorktree(name string) error {
	getwd := m.getwd
	if getwd == nil {
		getwd = os.Getwd
	}
	cwd, cwdErr := getwd()
	if cwdErr != nil {
		return nil
	}
	cwdAbs, absErr1 := filepath.Abs(cwd)
	cloneAbs, absErr2 := filepath.Abs(m.clonePath(name))
	polecatAbs, absErr3 := filepath.Abs(m.polecatDir(name))
	if absErr1 != nil || absErr2 != nil || absErr3 != nil {
		return fmt.Errorf("cannot verify shell safety: failed to resolve paths")
	}
	if pathWithin(cwdAbs, cloneAbs) || pathWithin(cwdAbs, polecatAbs) {
		return fmt.Errorf("%w: your shell is in %s\n\nPlease cd elsewhere first, then retry:\n  cd ~/gt\n  gt polecat nuke %s/%s --force",
			ErrShellInWorktree, cwd, m.rig.Name, name)
	}
	return nil
}

// advanceResumeBranch moves a resumed branch to the origin tip the resume just
// fetched. WorktreeAddExistingForce attaches to whatever local branch already
// exists, which can sit behind origin/<branch>: the polecat would start on that
// stale tip and its push would be rejected non-fast-forward. clonePath is the
// worktree already on the branch.
//
// Only a local tip that origin already contains moves. A local branch holding
// commits origin lacks is left alone with a warning, since resetting would
// discard them.
func (m *Manager) advanceResumeBranch(clonePath, branch string) error {
	g := m.gits.Open(clonePath)
	remoteRef := "origin/" + branch
	if exists, err := g.RefExists(remoteRef); err != nil || !exists {
		return nil // the fetch found nothing newer to move to
	}
	contained, err := g.IsAncestor("HEAD", remoteRef)
	if err != nil {
		return fmt.Errorf("comparing resume branch %s with %s: %w", branch, remoteRef, err)
	}
	if !contained {
		style.PrintWarning("resume branch %s has local commits not on %s; leaving it at its local tip", branch, remoteRef)
		return nil
	}
	// reset --hard, not checkout -B: the repair path's old worktree still holds
	// the branch, and checkout -B refuses a branch another worktree has.
	if err := g.ResetHard(remoteRef); err != nil {
		return fmt.Errorf("moving resume branch %s to %s: %w", branch, remoteRef, err)
	}
	return nil
}

// ownBranchForResume puts a seat that resumes another seat's branch on a branch
// of its own (gt-8d2lv3), since the per-seat push rule refuses a push to a
// branch named for another seat — polecat/<name>/<issue> with the slash, so
// polecat/<name>2/ is another seat's, and the issue-less polecat/<name>-<stamp>
// (gt-4ozhi8). The own branch is created at HEAD (the resume tip), keeping local
// commits origin lacks; a failure names both branches with no fallback. It stays
// one helper for the repair and reuse paths (gt-l0jhla).
func (m *Manager) ownBranchForResume(clonePath, name, resumeBranch, hookBead string) (string, error) {
	if meta, ok := ParseBranchName(resumeBranch); ok && meta.Polecat == name {
		return resumeBranch, nil
	}
	own := m.buildBranchName(name, hookBead)
	if err := m.gits.Open(clonePath).CheckoutNewBranch(own, "HEAD"); err != nil {
		return "", fmt.Errorf("creating own branch %s at the tip of resume branch %s: %w", own, resumeBranch, err)
	}
	return own, nil
}

// pathWithin reports whether path is dir or lies under it. Both are absolute
// and clean. The match stops at a path separator, so polecats/51 is not
// inside polecats/5.
func pathWithin(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

func (m *Manager) removeWithOptionsLocked(name string, opts RemoveOptions) error {
	if !m.exists(name) {
		return ErrPolecatNotFound
	}

	// Clone path is where the git worktree lives (new or old structure)
	clonePath := m.clonePath(name)
	// Polecat dir is the parent directory (polecats/<name>/)
	polecatDir := m.polecatDir(name)

	// Check for uncommitted work unless bypassed
	if !opts.Nuclear {
		// ZFC #10: First try to read cleanup_status from agent bead
		// This is the ZFC-compliant path - trust what the polecat reported
		cleanupStatus := m.getCleanupStatusFromBead(name, nil)

		if cleanupStatus != CleanupUnknown {
			// ZFC path: Use polecat's self-reported status
			if err := m.checkCleanupStatus(name, cleanupStatus, opts.Force); err != nil {
				return err
			}
		} else {
			// Fallback path: Check git directly (for polecats that haven't reported yet)
			polecatGit := m.gits.Open(clonePath)
			status, err := polecatGit.CheckUncommittedWork()
			if probeReportsWork(status, err, (*git.UncommittedWorkStatus).Clean) {
				switch {
				case !opts.Force:
					return workRefusal(name, status, err)
				case status != nil && status.StashCount > 0:
					// Force mode: bypass uncommitted changes, unpushed commits
					// and an unjudged comparison (the operator accepts losing
					// work no remote has). Only stashes still block: they are
					// intentional work-in-progress, and the probe gathered them
					// even when the comparison failed.
					return &UncommittedWorkError{PolecatName: name, Status: status}
				}
			}
		}
	}

	// A refused removal must change nothing, so the shell check runs before the
	// agent bead is reset and the work beads are released: otherwise a refusal
	// leaves a "nuked" agent bead and an open, unassigned work bead that can be
	// redispatched while the worktree is still on disk.
	if !opts.SelfNuke {
		if err := m.CheckShellOutsideWorktree(name); err != nil {
			return err
		}
	}

	// Reset agent bead FIRST, before any filesystem operations.
	// This prevents a race where a concurrent sling allocates the same name,
	// sets hook_bead, and then has it cleared by this cleanup. By resetting
	// the agent bead first (clearing fields, setting agent_state="nuked"),
	// concurrent slings see a clean bead and CreateOrReopenAgentBead can
	// simply update it without needing close/reopen (which fails on Dolt).
	// See gt-14b8o: close/reopen cycle breaks on Dolt backend.
	agentID := m.agentBeadID(name)
	if err := m.resetAgentBeadForReuse(agentID, "polecat removed"); err != nil {
		// Only log if not "not found" - it's ok if it doesn't exist
		if !errors.Is(err, beads.ErrNotFound) {
			style.PrintWarning("could not reset agent bead %s: %v", agentID, err)
		}
	}

	// Unassign any work beads still pointing at this polecat (gt-e4u1).
	// Without this, beads remain assigned to a ghost polecat (status in_progress,
	// assignee set) after removal, permanently stuck with no one working on them.
	m.unassignWorkBeads(name, opts.Judged)

	// Best-effort: Push the polecat's branch to remote before removing the worktree.
	// This preserves committed work that hasn't been pushed yet — without this,
	// nuking a stalled polecat (e.g., after disk space recovery) permanently loses
	// any commits on the branch. The push is non-blocking: failures are warnings,
	// not errors, so nuke still proceeds. See: disk-space-resilience.
	polecatGit := m.gits.Open(clonePath)
	if branch, brErr := polecatGit.CurrentBranch(); brErr == nil && branch != "" {
		pushed, unpushedCount, checkErr := polecatGit.BranchPushedToRemote(branch, "origin")
		if checkErr == nil && !pushed && unpushedCount > 0 {
			if pushErr := polecatGit.Push("origin", branch, false); pushErr != nil {
				style.PrintWarning("could not push branch %s before removal (%d unpushed commit(s)): %v",
					branch, unpushedCount, pushErr)
				style.PrintWarning("WORK AT RISK: branch %s has %d unpushed commit(s) in worktree %s",
					branch, unpushedCount, clonePath)
			}
		}
	}

	// Get repo base to remove the worktree properly
	repoGit, err := m.repoBase()
	if err != nil {
		// Fall back to direct removal if repo base not found: with no .repo.git
		// there is no repository to prune worktree entries from.
		if rmErr := os.RemoveAll(polecatDir); rmErr != nil {
			return rmErr
		}
		m.releaseSeat(name)
		return nil
	}

	// Try to remove as a worktree first (use force flag for worktree removal too)
	if err := repoGit.WorktreeRemove(clonePath, opts.Force); err != nil {
		// Fall back to direct removal if worktree removal fails
		// (e.g., if this is an old-style clone, not a worktree)
		if removeErr := os.RemoveAll(clonePath); removeErr != nil {
			return fmt.Errorf("removing clone path: %w", removeErr)
		}
	} else {
		// GT-1L3MY9: git worktree remove may leave untracked directories behind.
		// Clean up any leftover files (overlay files, .beads/, setup hook outputs, etc.)
		// Use RemoveAll to handle non-empty directories with untracked files.
		_ = os.RemoveAll(clonePath)
	}

	// Also remove the parent polecat directory
	// (for new structure: polecats/<name>/ contains only polecats/<name>/<rigname>/)
	if polecatDir != clonePath {
		// GT-1L3MY9: Clean up any orphaned files at polecat level.
		// Use RemoveAll to handle non-empty directories with leftover files.
		_ = os.RemoveAll(polecatDir)
	}

	// Prune any stale worktree entries (non-fatal: cleanup only)
	_ = repoGit.WorktreePrune()

	// Verify removal succeeded (fixes #618)
	// The above removal attempts may fail silently on permissions, symlinks, or busy files
	if err := verifyRemovalComplete(polecatDir, clonePath); err != nil {
		// Log warning but don't fail - the polecat is effectively "removed" from Gas Town's perspective
		style.PrintWarning("incomplete removal for %s: %v", name, err)
	}

	// Release name back to pool if it's a pooled name (non-fatal: state file update)
	m.namePool.Release(name)
	_ = m.namePool.Save()

	m.releaseSeat(name)

	return nil
}

// releaseSeat clears what outlives a removed polecat's directory: its intent
// record and its tracker credentials. It is a no-op while the polecat
// directory is still on disk, since a removal that failed part way left a seat
// that may still be restarted with both.
func (m *Manager) releaseSeat(name string) {
	if _, err := os.Stat(m.polecatDir(name)); err == nil {
		return
	}
	m.clearIntentRecord(name)
	m.revokeSeatTokens(name)
}

// intentSeat is a polecat's seat as the intent record knows it: the agent role,
// <rig>/polecat.<name>.
func intentSeat(rigName, name string) intent.Seat {
	return intent.Seat{Rig: rigName, Role: constants.RolePolecat, Name: name}
}

// trackerSeat is the same seat as the tracker and bd's BD_ACTOR know it: the
// worktree directory, <rig>/polecats/<name>. It and intentSeat are two
// spellings of one polecat, never one seat seen twice.
func trackerSeat(rigName, name string) intent.Seat {
	return intent.Seat{Rig: rigName, Role: constants.DirPolecats, Name: name}
}

// clearIntentRecord deletes the removed polecat's intent record, which would
// otherwise keep townhealth reporting the seat as dead forever with no session
// left to revive (gt-u7voe).
func (m *Manager) clearIntentRecord(name string) {
	if err := intent.Remove(m.townRoot, intentSeat(m.rig.Name, name)); err != nil {
		// The seat itself is already gone; a record that could not be deleted
		// is worth saying out loud, but not worth failing the removal for.
		m.warnf("could not remove intent record for %s: %v", name, err)
	}
}

// seatRevokeTimeout bounds the tracker call a removal makes once the worktree
// is gone. The client retries a failed call, and a tracker that never answers
// must not hold gt polecat nuke, gt shutdown or a spawn rollback open
// (gt-p85pw.85).
const seatRevokeTimeout = 10 * time.Second

// revokeSeatTokens takes away what let the polecat authenticate as a tracker
// actor: its token file, then its live tokens. Both failures are reported and
// neither refuses the removal — the seat is already gone, and a credential
// that outlived it is not a reason to keep the worktree (gt-p85pw.85). A rig
// on Dolt has issued no token, so there is nothing to revoke.
func (m *Manager) revokeSeatTokens(name string) {
	seat := trackerSeat(m.rig.Name, name)
	if err := seattoken.New(m.townRoot).Remove(seat); err != nil {
		m.warnf("could not remove the token file of seat %s: %v", seat, err)
	}
	backend, err := m.rigBackend()
	if err != nil {
		m.warnf("could not tell which store holds the beads of rig %s, so the tracker tokens of seat %s were not revoked: %v", m.rig.Name, seat, err)
		return
	}
	if backend != beads.BackendTracker {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), seatRevokeTimeout)
	defer cancel()
	revoke := m.seatRevoker
	if revoke == nil {
		revoke = hostSeatRevoker
	}
	if err := revoke(ctx, m.townRoot, seat.String()); err != nil {
		m.warnf("could not revoke the tracker tokens of seat %s: %v", seat, err)
	}
}

// hostSeatRevoker ends actor's tracker tokens on the town's admin credential,
// the one a seat never holds.
func hostSeatRevoker(ctx context.Context, townRoot, actor string) error {
	revoker, err := seattoken.NewHostRevoker(townRoot)
	if err != nil {
		return err
	}
	return revoker.Revoke(ctx, actor)
}

// rigBackend reports the store this rig's beads live in, from the town's route
// table. It mirrors the lookup internal/beads/backend makes when it opens the
// rig, and fails closed wherever that lookup could not place the rig: an
// unreadable table, a route naming an unknown backend, and a beads directory no
// route names are all errors. The caller then says it could not tell instead of
// leaving a tracker seat's live token in place in silence (gt-p85pw.85). A
// route that names no backend is on Dolt, the default backend.Open applies.
func (m *Manager) rigBackend() (string, error) {
	beadsDir := filepath.Join(m.townRoot, ".beads")
	routes, err := beads.LoadRoutes(beadsDir)
	if err != nil {
		return "", err
	}
	want := beads.ResolveBeadsDir(m.rig.Path)
	for _, r := range routes {
		if !sameBeadsDir(filepath.Join(m.townRoot, r.Path, ".beads"), want) {
			continue
		}
		switch name := r.BackendName(); name {
		case beads.BackendDolt, beads.BackendTracker:
			return name, nil
		default:
			return "", fmt.Errorf("the route for %s names the backend %q, which is neither %q nor %q",
				r.Prefix, name, beads.BackendDolt, beads.BackendTracker)
		}
	}
	return "", fmt.Errorf("no route in %s names the beads of rig %s", filepath.Join(beadsDir, beads.RoutesFileName), m.rig.Name)
}

// sameBeadsDir reports whether a and b name the same beads directory. Symlinks
// are resolved as well as cleaned, so a town reached through a symlinked root
// (a macOS temp dir, for one) still matches the route's own path.
func sameBeadsDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, ea := filepath.EvalSymlinks(a)
	rb, eb := filepath.EvalSymlinks(b)
	return ea == nil && eb == nil && ra == rb
}

// warnf reports a failure the caller carries on past; nil warn is style.PrintWarning.
func (m *Manager) warnf(format string, args ...any) {
	if m.warn != nil {
		m.warn(format, args...)
		return
	}
	style.PrintWarning(format, args...)
}

// ReclaimBrokenIdlePolecat removes a structurally broken idle sandbox before any
// new hook is attached. It deliberately uses the normal non-force removal path.
func (m *Manager) ReclaimBrokenIdlePolecat(name string) (retErr error) {

	fl, err := m.lockPolecat(name)
	if err != nil {
		return err
	}
	defer func() { _ = fl.Unlock() }()

	if !m.exists(name) {
		return ErrPolecatNotFound
	}

	// The seat's fields come from its agent bead, or from its intent record
	// when that bead is lost (gt-9cglrh): a silent record keeps today's
	// refusal, an unreadable one refuses by naming itself before the load;
	// a failed lookup refuses after the load and worktree checks, as before.
	agentID := m.agentBeadID(name)
	agentIssue, fields, lookupErr := beads.GetAgentBead(m.agentBeads(), agentID)
	if lookupErr == nil && (agentIssue == nil || fields == nil) {
		seatFields, seatErr := m.SeatFields(name, nil)
		if seatErr != nil {
			return fmt.Errorf("not safe to reclaim: seat_record: %w", seatErr)
		}
		if seatFields == nil {
			return fmt.Errorf("not safe to reclaim: agent_bead=%s missing", agentID)
		}
		fields = seatFields
	}

	current, err := m.loadFromBeads(name, nil)
	if err != nil {
		return err
	}
	// A done seat with no active issue is settled too, once its record answers it (gt-t2vwit).
	if (current.State != StateIdle && current.State != StateDone) || current.Issue != "" {
		return fmt.Errorf("not a clean idle polecat: state=%s issue=%s", current.State, current.Issue)
	}

	if err := verifyWorktreeExists(m.gits, current.ClonePath); err == nil {
		return fmt.Errorf("worktree is healthy: %s", current.ClonePath)
	} else if !IsStructuralWorktreeError(err) {
		return fmt.Errorf("worktree check did not prove structural damage: %w", err)
	}

	if lookupErr != nil {
		return fmt.Errorf("not safe to reclaim: agent_bead=%s lookup_error: %w", agentID, lookupErr)
	}

	// The seat's work bead comes from its intent record, which outlives the
	// agent bead's mirror of it (gt-vlzitq). A record that cannot be read
	// leaves the hook unverified, so the reclaim is refused rather than
	// falling back to the bead.
	facts, factsErr := seatfacts.Read(m.townRoot, intentSeat(m.rig.Name, name))
	hookBead, err := seatWorkBead(facts, factsErr, fields)
	if err != nil {
		return fmt.Errorf("not safe to reclaim: work_bead: %w", err)
	}
	if blocker := brokenIdleReclaimAgentBlocker(fields, hookBead, true); blocker != "" {
		return fmt.Errorf("not safe to reclaim: %s", blocker)
	}
	if blocker := m.brokenIdleReclaimSessionBlocker(name); blocker != "" {
		return fmt.Errorf("not safe to reclaim: %s", blocker)
	}
	issues, err := m.beads.ListByAssignee(m.assigneeID(name))
	if err != nil {
		return fmt.Errorf("not safe to reclaim: assigned_work lookup_error: %w", err)
	}
	if work := activeWorkBeadsForCleanup(issues); len(work) > 0 {
		return fmt.Errorf("not safe to reclaim: assigned_work=%s status=%s", work[0].ID, work[0].Status)
	}
	if blocker := brokenIdleReclaimDispositionBlocker(m.WorkstateDispositionForPolecat(name, current.State, current.Issue)); blocker != "" {
		return fmt.Errorf("not safe to reclaim: %s", blocker)
	}
	mr, mrErr := beads.FindMRForBranch(m.agentBeads(), fields.Branch)
	if blocker := brokenIdleReclaimMRBlocker(fields.Branch, mr, mrErr); blocker != "" {
		return fmt.Errorf("not safe to reclaim: %s", blocker)
	}

	return m.removeWithOptionsLocked(name, RemoveOptions{})
}

// verifyRemovalComplete checks that polecat directories were actually removed.
// If they still exist, it attempts more aggressive cleanup and returns an error
// describing what couldn't be removed.
func verifyRemovalComplete(polecatDir, clonePath string) error {
	var remaining []string

	// Check if clone path still exists
	if _, err := os.Stat(clonePath); err == nil {
		// Try one more aggressive removal
		if removeErr := forceRemoveDir(clonePath); removeErr != nil {
			remaining = append(remaining, clonePath)
		}
	}

	// Check if polecat dir still exists (and is different from clone path)
	if polecatDir != clonePath {
		if _, err := os.Stat(polecatDir); err == nil {
			if removeErr := forceRemoveDir(polecatDir); removeErr != nil {
				remaining = append(remaining, polecatDir)
			}
		}
	}

	if len(remaining) > 0 {
		return fmt.Errorf("directories still exist after removal: %v", remaining)
	}
	return nil
}

// forceRemoveDir attempts aggressive removal of a directory.
// It handles permission issues by making files writable before removal.
func forceRemoveDir(dir string) error {
	// First try normal removal
	if err := os.RemoveAll(dir); err == nil {
		return nil
	}

	// Walk the directory and make everything writable, then try again
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // Continue on error
		}
		// Make writable (0755 for dirs, 0644 for files)
		if d.IsDir() {
			//nolint:gosec // Controlled cleanup of a path inside the allocated polecat directory.
			_ = os.Chmod(path, 0755)
		} else {
			//nolint:gosec // Controlled cleanup of a path inside the allocated polecat directory.
			_ = os.Chmod(path, 0644)
		}
		return nil
	})

	// Try removal again after fixing permissions
	return os.RemoveAll(dir)
}

// AllocateName allocates a name from the name pool.
// Returns a themed pooled name (furiosa, nux, etc.) if available,
// otherwise returns an overflow name (just a number like "51").
// The rig prefix is added by SessionName to create full session names like "gt-<rig>-51".
// After allocation, kills any lingering tmux session for the name (gt-pqf9x)
// to prevent "session already running" errors when reusing names from dead polecats.
func (m *Manager) AllocateName() (string, error) {
	name, err := m.allocateNamePoolLocked()
	// The pruned worktree entries are git work, run after the lock is back:
	// the lock is held for the count-and-claim only (gt-vaivp).
	m.pruneWorktrees()
	return name, err
}

// allocateNamePoolLocked is AllocateName under the pool lock, which it releases
// before returning.
func (m *Manager) allocateNamePoolLocked() (string, error) {
	// Acquire pool lock to prevent concurrent allocations from racing
	fl, err := m.lockPool()
	if err != nil {
		return "", err
	}
	defer func() { _ = fl.Unlock() }()

	// Reconcile without re-acquiring the pool lock
	m.reconcilePoolInternal()

	name, err := m.namePool.Allocate()
	if err != nil {
		return "", err
	}

	if err := m.namePool.Save(); err != nil {
		return "", fmt.Errorf("saving pool state: %w", err)
	}

	// Write a reservation marker inside the pool lock scope.
	// This closes the TOCTOU window between pool save and directory creation:
	// reconcilePoolInternal uses directories as the source of truth for in-use
	// names, so a concurrent process calling AllocateName (after this lock is
	// released but before AddWithOptions creates the directory) would see the
	// name as available and reallocate it. The marker acts as a stand-in
	// directory until AddWithOptions removes it after os.MkdirAll succeeds.
	// Stale markers (process crashed before AddWithOptions) are cleaned up by
	// cleanupOrphanPolecatState after pendingMaxAge.
	if err := os.MkdirAll(filepath.Join(m.rig.Path, "polecats"), 0755); err != nil {
		return "", fmt.Errorf("creating polecats dir for reservation marker: %w", err)
	}
	if err := os.WriteFile(m.pendingPath(name), []byte(fmt.Sprintf("%d", os.Getpid())), 0644); err != nil {
		return "", fmt.Errorf("writing reservation marker: %w", err)
	}

	// Kill any lingering tmux session for this name (gt-pqf9x).
	// ReconcilePool kills sessions for names without directories, but a name
	// can be allocated after its directory was cleaned up while the tmux session
	// lingers (race between cleanup and allocation). This extra check ensures
	// no stale session blocks the new polecat's session creation.
	if m.tmux != nil {
		if alive, _ := m.hasSession(m.sessionName(name)); alive {
			_ = m.killSession(name, "polecat reserve: lingering session of a reallocated name")
		}
	}

	return name, nil
}

// ReleaseName releases a name back to the pool.
// This is called when a polecat is removed.
func (m *Manager) ReleaseName(name string) {
	m.namePool.Release(name)
	_ = m.namePool.Save() // non-fatal: state file update
}

// RepairWorktree repairs a stale polecat by removing it and creating a fresh worktree.
// This is NOT for normal operation - it handles reconciliation when AllocateName
// returns a name that unexpectedly already exists (stale state recovery).
//
// The polecat starts with the latest code from origin/<default-branch>.
// The name is preserved (not released to pool) since we're repairing immediately.
// force controls whether to bypass uncommitted changes check.
//
// Branch naming: Each repair gets a unique branch (polecat/<name>-<timestamp>).
// Old branches are left for garbage collection - they're never pushed to origin.
func (m *Manager) RepairWorktree(name string, force bool) (*Polecat, error) {
	return m.RepairWorktreeWithOptions(name, force, AddOptions{})
}

// removeFailedRepairWorktree tears down a repaired worktree that a failure
// after the old clone was removed left at newClonePath, and polecatDir with it,
// so m.exists(name) does not keep reporting a polecat whose clone is gone
// (gt-34z9v). Best-effort: every caller is already returning the error.
func removeFailedRepairWorktree(g gitRepo, polecatDir, newClonePath string) {
	_ = g.WorktreeRemove(newClonePath, true)
	_ = os.RemoveAll(newClonePath)
	_ = os.RemoveAll(polecatDir)
}

// RepairWorktreeWithOptions repairs a stale polecat and creates a fresh worktree with options.
// This is NOT for normal operation - see RepairWorktree for context.
// Allows setting hook_bead atomically at repair time.
// After repair, uses new structure: polecats/<name>/<rigname>/
func (m *Manager) RepairWorktreeWithOptions(name string, force bool, opts AddOptions) (*Polecat, error) {
	// Acquire per-polecat file lock to prevent concurrent Repair/Remove races
	fl, err := m.lockPolecat(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fl.Unlock() }()

	if !m.exists(name) {
		return nil, ErrPolecatNotFound
	}

	// Get the old clone path (may be old or new structure)
	oldClonePath := m.clonePath(name)
	polecatGit := m.gits.Open(oldClonePath)

	// New clone path uses new structure
	polecatDir := m.polecatDir(name)
	newClonePath := filepath.Join(polecatDir, m.rig.Name)

	// Get the repo base (the shared bare repo)
	repoGit, err := m.repoBase()
	if err != nil {
		return nil, fmt.Errorf("finding repo base: %w", err)
	}

	// Check for uncommitted work unless forced. An unjudged comparison refuses
	// the repair too: this path replaces the worktree, and a count it could not
	// read is work no remote may have (gt-gy5ro).
	if !force {
		status, err := polecatGit.CheckUncommittedWork()
		if probeReportsWork(status, err, (*git.UncommittedWorkStatus).Clean) {
			return nil, workRefusal(name, status, err)
		}
	}

	// Fetch latest from origin to ensure we have fresh commits (non-fatal: may be offline)
	_ = repoGit.Fetch("origin")

	// Ensure polecat directory exists for new structure
	if err := os.MkdirAll(polecatDir, 0755); err != nil {
		return nil, fmt.Errorf("creating polecat dir: %w", err)
	}

	// Build branch name. When resuming (gh#3602) the resume branch stands in
	// until it is known whether it is this seat's own; a fresh name is built
	// only if it is not.
	branchName := opts.ResumeBranch
	if branchName == "" {
		branchName = m.buildBranchName(name, opts.HookBead)
	}

	tmpClonePath := newClonePath + ".repair-tmp"
	if oldClonePath == polecatDir {
		// Legacy layout: the old clone is polecatDir itself, and removing it
		// below would take a temp worktree inside it along. Stage the repair
		// beside polecatDir, under a dot name List skips.
		tmpClonePath = filepath.Join(filepath.Dir(polecatDir), "."+name+".repair-tmp")
	}
	_ = os.RemoveAll(tmpClonePath) // clean up any leftover temp dir

	if opts.ResumeBranch != "" {
		// Resume an existing branch: fetch and attach the temp worktree directly to
		// the named branch instead of creating a fresh polecat/<name>/<bead>+<ts>.
		// The worktree being repaired is exempt — it holds the branch now and is
		// removed once the temp worktree is up (gt-0kk2).
		if err := m.claimBranch(repoGit, opts.ResumeBranch, opts.HookBead, oldClonePath); err != nil {
			return nil, fmt.Errorf("repairing polecat %s: %w", name, err)
		}
		if err := repoGit.FetchBranch("origin", opts.ResumeBranch); err != nil {
			style.PrintWarning("could not fetch resume branch %s: %v", opts.ResumeBranch, err)
		}
		if err := repoGit.WorktreeAddExistingForce(tmpClonePath, opts.ResumeBranch); err != nil {
			return nil, fmt.Errorf("creating fresh worktree on existing branch %s: %w", opts.ResumeBranch, err)
		}
		if err := m.advanceResumeBranch(tmpClonePath, opts.ResumeBranch); err != nil {
			_ = repoGit.WorktreeRemove(tmpClonePath, true)
			_ = os.RemoveAll(tmpClonePath)
			return nil, err
		}
		branchName, err = m.ownBranchForResume(tmpClonePath, name, opts.ResumeBranch, opts.HookBead)
		if err != nil {
			_ = repoGit.WorktreeRemove(tmpClonePath, true)
			_ = os.RemoveAll(tmpClonePath)
			return nil, err
		}
	} else {
		// Determine the start point for the new worktree
		var startPoint string
		if opts.BaseBranch != "" {
			startPoint = opts.BaseBranch
		} else {
			startPoint = fmt.Sprintf("origin/%s", m.rig.DefaultBranch())
		}

		// Validate that startPoint ref exists before attempting worktree creation
		if exists, err := repoGit.RefExists(startPoint); err != nil {
			return nil, fmt.Errorf("checking ref %s: %w", startPoint, err)
		} else if !exists {
			return nil, fmt.Errorf("configured default_branch not found as %s in bare repo\n\n"+
				"Possible causes:\n"+
				"  - Branch doesn't exist on the remote (create it there first)\n"+
				"  - default_branch is misconfigured (check %s/config.json)\n"+
				"  - Bare repo fetch failed (try: git -C %s fetch origin)\n\n"+
				"Run 'gt doctor' to diagnose.",
				startPoint, m.rig.Path, filepath.Join(m.rig.Path, ".repo.git"))
		}

		// Create fresh worktree to a temporary path first, so we can roll back if it fails.
		// This prevents destroying the old worktree before the new one is confirmed working.
		if err := repoGit.WorktreeAddFromRef(tmpClonePath, branchName, startPoint); err != nil {
			return nil, fmt.Errorf("creating fresh worktree from %s: %w", startPoint, err)
		}
	}

	pinBranchUpstream(repoGit, branchName, m.branchBaseRef(opts.BaseBranch))

	// New worktree created successfully — now safe to remove old worktree and reset bead.
	// Kill the existing session first: its cwd is about to disappear, and leaving
	// a live idle session around makes SessionManager.Start return ErrSessionRunning
	// instead of creating a fresh session for the repaired worktree.
	if err := m.killExistingPolecatSession(name, "repair"); err != nil {
		_ = repoGit.WorktreeRemove(tmpClonePath, true)
		_ = os.RemoveAll(tmpClonePath)
		return nil, err
	}

	// Remove old worktree. The bead is not reset until the replacement is in
	// place, so a failed repair does not clear the hook with no clone behind it
	// (gt-34z9v).
	if err := repoGit.WorktreeRemove(oldClonePath, true); err != nil {
		// Fall back to direct removal
		if removeErr := os.RemoveAll(oldClonePath); removeErr != nil {
			// Clean up temp worktree before returning
			_ = repoGit.WorktreeRemove(tmpClonePath, true)
			_ = os.RemoveAll(tmpClonePath)
			return nil, fmt.Errorf("removing old clone path: %w", removeErr)
		}
	}

	// Prune stale worktree entries (non-fatal: cleanup only)
	_ = repoGit.WorktreePrune()

	// Move temp worktree to final location using git worktree move.
	// os.Rename breaks worktrees: the .git file and registry gitdir still
	// reference the old temp path, leaving a broken worktree. (GH#2056)
	// Removing a legacy clone removed polecatDir with it; the move needs it back.
	moveErr := os.MkdirAll(polecatDir, 0755)
	if moveErr == nil {
		moveErr = repoGit.WorktreeMove(tmpClonePath, newClonePath)
	}
	if err := moveErr; err != nil {
		// The old clone is already gone, so remove polecatDir with the temp
		// worktree rather than leave a clone-less polecat behind.
		removeFailedRepairWorktree(repoGit, polecatDir, newClonePath)
		_ = repoGit.WorktreeRemove(tmpClonePath, true)
		_ = os.RemoveAll(tmpClonePath)
		return nil, fmt.Errorf("moving repaired worktree to final path: %w", err)
	}

	// Reset the agent bead only now that the worktree is at its final path: the
	// failure paths below remove polecatDir, so a cleared bead always has no
	// clone-less polecatDir beside it (gt-34z9v).
	// NOTE: We use ResetAgentBeadForReuse to avoid the close/reopen cycle
	// that fails on Dolt backend (gt-14b8o).
	agentID := m.agentBeadID(name)
	if err := m.resetAgentBeadForReuse(agentID, "polecat repair"); err != nil {
		if !errors.Is(err, beads.ErrNotFound) {
			style.PrintWarning("could not reset old agent bead %s: %v", agentID, err)
		}
	}

	// Provision CLAUDE.md (same as spawn path — repair creates a fresh worktree).
	repairRigName := filepath.Base(m.rig.Path)
	if _, err := templates.CreatePolecatCLAUDEmd(newClonePath, repairRigName, name); err != nil {
		style.PrintWarning("could not provision polecat CLAUDE.md during repair: %v", err)
	}

	// Set up shared beads — fatal during repair too, same reason as spawn.
	if err := m.setupSharedBeads(newClonePath); err != nil {
		removeFailedRepairWorktree(repoGit, polecatDir, newClonePath)
		return nil, fmt.Errorf("setting up shared beads after repair: %w (polecat cannot submit MRs without shared beads)", err)
	}

	// Copy overlay files from .runtime/overlay/ to polecat root.
	if err := rig.CopyOverlay(m.rig.Path, newClonePath); err != nil {
		style.PrintWarning("could not copy overlay files: %v", err)
	}

	// Keep worktree runtime ignores local so the tracked tree stays clean.
	if err := m.ensureLocalExcludes(newClonePath); err != nil {
		style.PrintWarning("could not update local git excludes: %v", err)
	}

	// NOTE: Slash commands inherited from town level - no per-workspace copies needed.
	if err := m.runSetupCommand(newClonePath); err != nil {
		removeFailedRepairWorktree(repoGit, polecatDir, newClonePath)
		return nil, err
	}

	// Create or reopen agent bead for ZFC compliance
	// HookBead is set atomically at recreation time if provided.
	// Uses CreateOrReopenAgentBead to handle re-spawning with same name (GH #332).
	// Retries with backoff — a polecat without an agent bead is untrackable (gt-94llt7).
	if err = m.createAgentBeadWithRetry(name, &beads.AgentFields{
		RoleType:   "polecat",
		Rig:        m.rig.Name,
		AgentState: "spawning",
		HookBead:   opts.HookBead, // Set atomically at spawn time
		Agent:      opts.Agent,
	}); err != nil {
		// Hard fail — clean up the new worktree since we can't track this polecat.
		// removeFailedRepairWorktree also drops polecatDir to prevent a limbo
		// state where m.exists(name) returns true but no valid worktree exists
		// (gt-34z9v).
		removeFailedRepairWorktree(repoGit, polecatDir, newClonePath)
		return nil, fmt.Errorf("agent bead required for polecat tracking: %w", err)
	}

	// Return fresh polecat in working state (transient model: polecats are spawned with work)
	now := time.Now()
	return &Polecat{
		Name:      name,
		Rig:       m.rig.Name,
		State:     StateWorking,
		ClonePath: newClonePath,
		Branch:    branchName,
		CreatedAt: now,
		UpdatedAt: now,
	}, nil
}

// ReuseIdlePolecat prepares an idle polecat for new work using branch-only operations.
// Unlike RepairWorktreeWithOptions, this does NOT create/remove git worktrees.
// It simply creates a fresh branch on the existing worktree, which eliminates the
// ~5s overhead of worktree creation.
//
// Steps:
//  1. Verify polecat exists and worktree is accessible
//  2. Fetch latest from origin
//  3. Create fresh branch: git checkout -b <branch> <startPoint>. A resume of
//     another seat's branch is checked out as a branch of this seat's own at
//     that branch's origin tip (gt-4ozhi8).
//  4. Reset agent bead and set hook_bead atomically
//  5. Return polecat in working state
func (m *Manager) ReuseIdlePolecat(name string, opts AddOptions) (*Polecat, error) {
	// Acquire per-polecat file lock to prevent concurrent reuse/remove races
	fl, err := m.lockPolecat(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fl.Unlock() }()
	// The seat listing read this seat's agent bead before the lock, so the memo
	// may hold a copy from before another sling's claim. Drop it here, under the
	// lock and before the first read below, so the claim check sees the claim
	// (gt-8pks9o).
	m.forgetAgentBead(m.agentBeadID(name))
	// The reuse reads the bead before it writes it (createAgentBeadWithRetry
	// below); forget that read when the reuse returns, so a later read in the
	// sling sees the write.
	defer m.forgetAgentBead(m.agentBeadID(name))

	if !m.exists(name) {
		return nil, ErrPolecatNotFound
	}
	// A parked polecat is refused before anything below touches it — the
	// idle-session kill included (gt-0r29l).
	if reason, parked := m.parkedReuseBlocker(name); parked {
		return nil, fmt.Errorf("%w: %w: %s", ErrPolecatNeedsRecovery, ErrPolecatParked, reason)
	}
	current, err := m.loadFromBeads(name, nil)
	if err != nil {
		return nil, err
	}
	if current.Issue == "" {
		switch current.State {
		case StateWorking, StateStalled, StateReviewNeeded:
			current.State = StateIdle
		}
	}
	if current.State == StateIdle {
		// A live session with no active work is a dead prompt, not preserved work.
		// Clear it before evaluating reuse so recovery-blocked idle slots don't
		// continue consuming capacity.
		if err := m.killExistingPolecatSession(name, "reuse"); err != nil {
			return nil, err
		}
	}
	if decision := m.reuseDecisionForPolecat(name, current.State); !decision.Reusable {
		if !reworkResumeAllowed(opts, current) {
			return nil, fmt.Errorf("%w: %s", ErrPolecatNeedsRecovery, decision.Reason)
		}
		// The gate refused on work that is this dispatch's own starting
		// point; say so once, since the seat's recorded state still reads
		// NEEDS_RECOVERY to every other reader.
		style.PrintWarning("reusing %s for a rework resume on %s despite %s", name, opts.ResumeBranch, decision.Reason)
	}

	// Get worktree path (must already exist for reuse)
	clonePath := m.clonePath(name)
	if _, err := os.Stat(clonePath); err != nil {
		return nil, fmt.Errorf("idle polecat worktree not found at %s: %w", clonePath, err)
	}

	// hq-x0v7v: per-bead target/ clean hook.
	// Rust polecats accumulate huge target/ dirs (30-50 GB each) when reused
	// across many beads; the dipgt daemon has hit 100% disk twice from this.
	// Policy is per-town config (polecat.target_clean_policy). target/ is
	// gitignored, so the subsequent reset/clean below won't touch it on its own.
	// Errors are logged as warnings — reuse must not fail because a cleanup did.
	{
		policy := m.targetCleanPolicy()
		polecatDir := m.polecatDir(name)
		msg, err := RunTargetCleanHook(polecatDir, clonePath, policy)
		if err != nil {
			style.PrintWarning("target-clean hook for %s: %v", name, err)
		} else if msg != "" {
			fmt.Println(msg)
		}
	}

	polecatGit := m.gits.Open(clonePath)

	// Fetch latest from origin once, on the bare repository. A worktree shares
	// that repository's object store and remote-tracking refs, so a second fetch
	// in the worktree brings nothing new. Non-fatal: may be offline. Only a
	// missing bare repository falls back to the worktree, its own only handle.
	// Name the repository this fetch really uses: when the bare repo is
	// missing, the fallback below is the worktree, and a warning that said
	// "bare repo" would point at the wrong one.
	fetchRepo, err := m.repoBase()
	fetchRepoName := "the bare repo"
	if err != nil {
		fetchRepo = polecatGit
		fetchRepoName = "the worktree"
	}
	fetchErr := fetchRepo.Fetch("origin")
	if fetchErr != nil {
		m.warnf("could not fetch origin for polecat %s: %v", name, fetchErr)
	}

	// Determine the start point for the new branch.
	// When resuming an existing branch (gh#3602), the start point IS that branch's
	// remote tip — we want HEAD on the named branch, not on a detached fresh ref.
	var startPoint string
	switch {
	case opts.ResumeBranch != "":
		// Fetch the resume branch directly so origin/<branch> is up-to-date even
		// on shallow / single-branch reference clones. Skipped when the full fetch
		// already left it in place; a failed full fetch proves nothing, so it does
		// not count as having fetched the branch.
		present, refErr := fetchRepo.RefExists("origin/" + opts.ResumeBranch)
		if fetchErr != nil || refErr != nil || !present {
			if err := fetchRepo.FetchBranch("origin", opts.ResumeBranch); err != nil {
				m.warnf("could not fetch resume branch %s on %s: %v", opts.ResumeBranch, fetchRepoName, err)
			}
		}
		startPoint = "origin/" + opts.ResumeBranch
	case opts.BaseBranch != "":
		startPoint = opts.BaseBranch
	default:
		startPoint = fmt.Sprintf("origin/%s", m.rig.DefaultBranch())
	}

	// Validate that startPoint ref exists
	if exists, err := polecatGit.RefExists(startPoint); err != nil {
		return nil, fmt.Errorf("checking ref %s: %w", startPoint, err)
	} else if !exists {
		return nil, fmt.Errorf("start point %s not found — fall back to full repair", startPoint)
	}

	// Resolve the branch name before touching the worktree: the guard below needs
	// it, and a refusal is only honest while nothing has been mutated. When
	// resuming, the resume branch stands in until it is known whether it is this
	// seat's own; a fresh name is built only if it is not (gt-4ozhi8).
	branchName := opts.ResumeBranch
	if branchName == "" {
		branchName = m.buildBranchName(name, opts.HookBead)
	}

	// gt-0kk2: this worktree must not end up on a branch another worktree holds.
	if err := m.claimBranch(polecatGit, branchName, opts.HookBead, clonePath); err != nil {
		return nil, fmt.Errorf("refusing to reuse %s: %w\n"+
			"That polecat is working on the branch — resume it there, or reap it if it is dead; "+
			"to start this bead elsewhere anyway, dispatch it on a fresh branch (omit --branch)",
			name, err)
	}

	// GH#2536: clean state left by a previous dispatch — uncommitted changes,
	// untracked files, an old dog/alpha-* branch — by resetting to the start point
	// rather than HEAD, so a start point with different content cannot fail on
	// local changes.
	//
	// Detach first: reset --hard moves whatever branch is checked out, and in a
	// shared .repo.git that is a ref this polecat does not own (gt-0kk2).
	if err := polecatGit.CheckoutDetachForce("HEAD"); err != nil {
		return nil, fmt.Errorf("detaching HEAD to clean worktree for reuse: %w", err)
	}
	// A resumed seat's own branch is cut at HEAD below; a reset the reuse cannot
	// confirm is a refusal, never a branch off a tip the resume did not name.
	if err := polecatGit.ResetHard(startPoint); err != nil {
		return nil, fmt.Errorf("resetting worktree to %s for reuse: %w", startPoint, err)
	}
	_ = polecatGit.CleanForce()

	// Re-provision CLAUDE.md after reset — git reset --hard restores the tracked
	// version (which lacks gt done instructions), and git clean -f removes any
	// untracked CLAUDE.md we previously wrote. Without this, reused polecats
	// lose all lifecycle instructions and never call gt done.
	reuseRigName := filepath.Base(m.rig.Path)
	if _, err := templates.CreatePolecatCLAUDEmd(clonePath, reuseRigName, name); err != nil {
		style.PrintWarning("could not re-provision polecat CLAUDE.md on reuse: %v", err)
	}

	// The claim above judged the resume branch; the seat itself takes a branch
	// of its own at that branch's origin tip unless the resume branch is its
	// own, cut at HEAD (the start point) and checked out by the helper (gt-4ozhi8).
	if opts.ResumeBranch != "" {
		branchName, err = m.ownBranchForResume(clonePath, name, opts.ResumeBranch, opts.HookBead)
		if err != nil {
			return nil, err
		}
	}
	if opts.ResumeBranch != "" && branchName == opts.ResumeBranch {
		// CheckoutResetBranch (`git checkout -B`) creates or resets the branch to
		// the start point. Use this instead of CheckoutNewBranch because the local
		// branch may already exist from a prior run on this idle polecat.
		if err := polecatGit.CheckoutResetBranch(branchName, startPoint); err != nil {
			return nil, fmt.Errorf("checking out resume branch %s from %s: %w", branchName, startPoint, err)
		}
	} else if opts.ResumeBranch == "" {
		if err := polecatGit.CheckoutNewBranch(branchName, startPoint); err != nil {
			// checkout -b fails if branch already exists or other edge case.
			// Fall back to: checkout start point, then create branch.
			_ = polecatGit.Checkout(startPoint)
			if err2 := polecatGit.CheckoutNewBranch(branchName, startPoint); err2 != nil {
				return nil, fmt.Errorf("creating branch %s from %s (retry after cleanup): %w", branchName, startPoint, err2)
			}
		}
	}

	// The sandbox is re-pointed at branchName; its upstream is re-pinned rather
	// than left as whatever a previous life of this branch inherited.
	pinBranchUpstream(polecatGit, branchName, m.branchBaseRef(opts.BaseBranch))

	// Verify the worktree is actually on the expected branch
	if actual, err := polecatGit.CurrentBranch(); err == nil && actual != branchName {
		return nil, fmt.Errorf("branch mismatch after checkout: expected %s, got %s", branchName, actual)
	}

	if err := m.runSetupCommand(clonePath); err != nil {
		_ = polecatGit.ResetHard(startPoint)
		_ = polecatGit.CleanForce()
		return nil, err
	}

	// The claim in createAgentBeadWithRetry below replaces the slung bead the
	// prior turn's TURN END note is found through, so the prior turn is
	// ingested first, on this reuse path only (a fresh name has no prior turn)
	// (gt-5rqwba, gt-wbokd1).
	if m.PriorTurn != nil {
		m.PriorTurn(intentSeat(m.rig.Name, name))
	}

	// Create or reopen the agent bead with hook_bead set atomically. The reopen
	// rewrites the whole description (agent_state=spawning, hook_bead, and no
	// completion metadata, cleanup_status or active_mr from the last run), so
	// the bead needs no separate reset write first: one Dolt commit, not
	// reset, rewrite and a state sync.
	if err = m.createAgentBeadWithRetry(name, &beads.AgentFields{
		RoleType:   "polecat",
		Rig:        m.rig.Name,
		AgentState: "spawning",
		HookBead:   opts.HookBead,
		Agent:      opts.Agent,
	}); err != nil {
		return nil, fmt.Errorf("agent bead required for polecat tracking: %w", err)
	}

	now := time.Now()
	return &Polecat{
		Name:      name,
		Rig:       m.rig.Name,
		State:     StateWorking,
		ClonePath: clonePath,
		Branch:    branchName,
		CreatedAt: now,
		UpdatedAt: now,
	}, nil
}

// PeekNamedReuse reports what ReuseIdlePolecat would decide for this named
// polecat — reuse it, or stop with this refusal — without any of the gate's
// side effects. A named sling stops on the reuse gate rather than letting the
// pool substitute another polecat (gt-2w4f9), and `gt sling --dry-run` prints
// the route a live sling would take, so its preview reads this instead of
// assuming reuse (gt-yxc7m).
//
// It mirrors the gate's checks in the gate's own order — exists, park marker,
// workstate verdict, worktree — and stops where the gate starts to mutate: no
// session is killed, nothing is fetched or reset, and the branch is left
// unprobed because claimBranch may hand a releasable holder's checkout back.
// The verdict is exact for the causes the gate refuses on, and silent about
// the ones only the live probe settles (a missing start point, a branch
// another worktree holds).
//
// heldIssue is the work the polecat holds, for the caller's refusal hint; it
// is returned alongside a refusal too.
func (m *Manager) PeekNamedReuse(name string) (heldIssue string, err error) {
	if !m.exists(name) {
		return "", ErrPolecatNotFound
	}
	if reason, parked := m.parkedReuseBlocker(name); parked {
		return "", fmt.Errorf("%w: %w: %s", ErrPolecatNeedsRecovery, ErrPolecatParked, reason)
	}
	current, err := m.loadFromBeads(name, nil)
	if err != nil {
		return "", err
	}
	// The gate's normalization, mirrored: a sessionless polecat with no hook is
	// idle whatever state its last life left recorded.
	if current.Issue == "" {
		switch current.State {
		case StateWorking, StateStalled, StateReviewNeeded:
			current.State = StateIdle
		}
	}
	if decision := m.reuseDecisionForPolecat(name, current.State); !decision.Reusable {
		return current.Issue, fmt.Errorf("%w: %s", ErrPolecatNeedsRecovery, decision.Reason)
	}
	clonePath := m.clonePath(name)
	if _, statErr := os.Stat(clonePath); statErr != nil {
		return current.Issue, fmt.Errorf("idle polecat worktree not found at %s: %w", clonePath, statErr)
	}
	return current.Issue, nil
}

// heldByOtherWorktree returns ErrBranchHeld when branch is checked out in a
// worktree other than the paths named in exempt. Polecat worktrees share one
// .repo.git, so a branch held elsewhere is that polecat's live HEAD and not a
// free name to switch to. An unreadable worktree list refuses too: "cannot tell"
// must not read as "free" (gt-0kk2).
//
// A registration whose directory is gone is not a holder, and is pruned before
// this returns: git itself still counts it. `worktree add` of such a branch
// fails on every git version checked (2.42, 2.50), and `checkout` fails on
// 2.50 though not on 2.42, so calling the branch free while leaving the
// registration made the caller's next step fail (gt-22hdp.39).
func heldByOtherWorktree(g gitRepo, branch string, exempt ...string) error {
	if branch == "" {
		return nil
	}
	worktrees, err := g.WorktreeList()
	if err != nil {
		return fmt.Errorf("%w: cannot tell whether %s is checked out elsewhere: %v",
			ErrBranchHeld, branch, err)
	}
	var deleted string
	for _, wt := range worktrees {
		if wt.Branch != branch {
			continue
		}
		if _, err := os.Stat(wt.Path); errors.Is(err, fs.ErrNotExist) {
			// A deleted worktree keeps its registration, branch line and all. No
			// directory means no HEAD there to conflict with (gt-0kk2).
			deleted = wt.Path
			continue
		}
		if slices.ContainsFunc(exempt, func(p string) bool { return sameWorktreePath(wt.Path, p) }) {
			continue
		}
		return &branchHeldError{branch: branch, holder: wt.Path}
	}
	if deleted != "" {
		if err := g.WorktreePrune(); err != nil {
			return fmt.Errorf("%w: %s is registered to deleted worktree %s, and pruning that registration failed: %v",
				ErrBranchHeld, branch, deleted, err)
		}
	}
	return nil
}

// branchHeldError is the ErrBranchHeld refusal that names the worktree holding
// the branch, so a caller can look at that holder before giving up (gt-l9td),
// and the command that takes the branch off it, so the caller can act on the
// refusal instead of guessing (gt-g3dgx).
type branchHeldError struct {
	branch string
	holder string
}

func (e *branchHeldError) Error() string {
	return fmt.Sprintf("%s: %s is already checked out at %s\nrelease it with: %s",
		ErrBranchHeld, e.branch, e.holder, releaseBranchCommand(e.holder))
}

// releaseBranchCommand is the command that detaches the worktree at holder,
// freeing the branch it checked out. A detach keeps the files, the index and
// the commits that worktree holds; it refuses rather than overwrite local
// changes, so the command cannot destroy the holder's work.
func releaseBranchCommand(holder string) string {
	return "git -C " + config.ShellQuote(holder) + " checkout --detach"
}

func (e *branchHeldError) Unwrap() error { return ErrBranchHeld }

// claimBranch is heldByOtherWorktree for a resume of bead's branch: when the
// holder is an unreaped polecat of this rig with nothing to lose, its checkout
// of the branch is released instead of refused. Two holders qualify: an idle one
// whose reuse gate reads as reusable, and a stalled one (session dead, work
// still hooked) that holds this same bead. Either way a live git probe has
// established the holder has no dirty tree and no commit on the branch that is
// not preserved on origin or an MR target, so the holder's checkout guards
// nothing and the branch ref survives its detach. Any other holder, or any
// doubt about this one, still refuses (gt-l9td, gt-70m1).
func (m *Manager) claimBranch(g gitRepo, branch, bead string, exempt ...string) error {
	err := heldByOtherWorktree(g, branch, exempt...)
	var held *branchHeldError
	if !errors.As(err, &held) {
		return err
	}
	if releaseErr := m.releaseHolder(held.holder, branch, bead); releaseErr != nil {
		return fmt.Errorf("%w\n(holder not released: %v)", err, releaseErr)
	}
	return heldByOtherWorktree(g, branch, exempt...)
}

// releaseHolder detaches HEAD in the worktree at holderPath, provided it is a
// polecat of this rig that is sessionless and either idle and reusable, or
// stalled on bead itself. It takes the holder's lock without waiting: a holder
// being reused or reaped right now is not releasable, and waiting on it while
// the caller holds its own lock could deadlock two polecats resuming each
// other's branches.
func (m *Manager) releaseHolder(holderPath, branch, bead string) error {
	name := m.polecatNameForWorktree(holderPath)
	if name == "" {
		return fmt.Errorf("%s is not a polecat worktree of this rig", holderPath)
	}

	lockDir := filepath.Join(m.rig.Path, ".runtime", "locks")
	if err := os.MkdirAll(lockDir, 0755); err != nil {
		return fmt.Errorf("creating lock dir: %w", err)
	}
	fl := flock.New(filepath.Join(lockDir, fmt.Sprintf("polecat-%s.lock", name)))
	locked, err := fl.TryLock()
	if err != nil {
		return fmt.Errorf("locking polecat %s: %w", name, err)
	}
	if !locked {
		return fmt.Errorf("polecat %s is busy", name)
	}
	defer func() { _ = fl.Unlock() }()

	current, err := m.loadFromBeads(name, nil)
	if err != nil {
		return fmt.Errorf("reading polecat %s: %w", name, err)
	}
	if current.State != StateIdle && current.State != StateStalled {
		return fmt.Errorf("polecat %s is %s, not idle or stalled", name, current.State)
	}
	if m.tmux != nil {
		sessionName := m.sessionName(name)
		running, err := m.hasSession(sessionName)
		if err != nil {
			return fmt.Errorf("cannot tell whether polecat %s has a session: %w", name, err)
		}
		if running {
			return fmt.Errorf("polecat %s still has a session", name)
		}
	}
	if current.State == StateStalled {
		if err := m.stalledHolderReleasable(name, current, branch, bead); err != nil {
			return err
		}
	} else if decision := m.reuseDecisionForPolecat(name, current.State); !decision.Reusable {
		return fmt.Errorf("polecat %s is not reusable: %s", name, decision.Reason)
	}
	if err := m.gits.Open(holderPath).CheckoutDetachForce("HEAD"); err != nil {
		return fmt.Errorf("detaching polecat %s: %w", name, err)
	}
	return nil
}

// stalledHolderReleasable says whether a stalled polecat's checkout of branch
// may be released for the sling of bead (gt-70m1). It keys on the whole
// (rig, polecat, bead, branch) tuple: the polecat is this rig's, found from the
// worktree that holds the branch and not from a name, and the work it still has
// hooked must be bead itself, so a stalled polecat on other work is never
// disturbed. What it has on disk is then read live, as for an idle holder. The
// lifecycle and hook checks that make a stalled polecat unreusable are skipped:
// the resume takes over exactly that work.
func (m *Manager) stalledHolderReleasable(name string, current *Polecat, branch, bead string) error {
	if bead == "" || current.Issue != bead {
		return fmt.Errorf("polecat %s is stalled on %q, not %q", name, current.Issue, bead)
	}
	if current.Branch != branch {
		return fmt.Errorf("polecat %s is on %q, not %q", name, current.Branch, branch)
	}
	in := m.workstateInputForPolecat(name, StateStalled, current.Issue)
	switch {
	case in.GitCheckFailed:
		return fmt.Errorf("polecat %s: cannot read its git state", name)
	case in.GitDirty:
		return fmt.Errorf("polecat %s has uncommitted changes", name)
	case in.StashCount > 0:
		return fmt.Errorf("polecat %s has stashed work", name)
	case in.UnpushedCommits > 0:
		return fmt.Errorf("polecat %s has commits not preserved on origin", name)
	}
	return nil
}

// polecatNameForWorktree returns the name of this rig's polecat whose worktree
// is at path, or "" when path is not one.
func (m *Manager) polecatNameForWorktree(path string) string {
	// git reports the physical path, and the rig path may be a logical one.
	polecatsDir := filepath.Join(m.rig.Path, "polecats")
	if resolved, err := filepath.EvalSymlinks(polecatsDir); err == nil {
		polecatsDir = resolved
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	rel, err := filepath.Rel(polecatsDir, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return ""
	}
	name := strings.Split(rel, string(filepath.Separator))[0]
	if name == "" || !m.exists(name) || !sameWorktreePath(m.clonePath(name), path) {
		return ""
	}
	return name
}

// killExistingPolecatSession clears an existing tmux session before reusing or
// repairing its worktree. The next SessionManager.Start call will create a fresh
// session with the current hook and startup prompt.
func (m *Manager) killExistingPolecatSession(name, action string) error {
	if m.tmux == nil {
		return nil
	}

	sessionName := m.sessionName(name)
	running, err := m.hasSession(sessionName)
	if err != nil || !running {
		return nil
	}
	if err := m.killSession(name, "polecat "+action+": clear the existing session"); err != nil {
		return fmt.Errorf("killing existing session %s for %s: %w", sessionName, action, err)
	}

	// Remove stale heartbeat so SessionManager.Start doesn't see leftover data.
	townRoot := filepath.Dir(m.rig.Path)
	RemoveSessionHeartbeat(townRoot, sessionName)
	return nil
}

// ReconcilePool derives pool InUse state from existing polecat directories and active sessions.
// This implements ZFC: InUse is discovered from filesystem and tmux, not tracked separately.
// Called before each allocation to ensure InUse reflects reality.
//
// In addition to directory checks, this also kills orphaned tmux sessions
// (sessions without directories are broken).
func (m *Manager) ReconcilePool() {
	m.reconcilePoolLocked()
	// The pruned worktree entries are git work, run after the lock is back:
	// the lock is held for the count-and-claim only (gt-vaivp).
	m.pruneWorktrees()
}

// reconcilePoolLocked is ReconcilePool under the pool lock. The unlock is
// deferred, so a panic inside the reconcile still releases the lock.
func (m *Manager) reconcilePoolLocked() {
	fl, err := m.lockPool()
	if err != nil {
		return
	}
	defer func() { _ = fl.Unlock() }()
	m.reconcilePoolInternal()
}

// reconcilePoolInternal performs pool reconciliation without acquiring the pool lock.
// Called by ReconcilePool, allocateAndAddPoolLocked and allocateNamePoolLocked,
// which all hold it.
//
// It reads the polecats directory, and nothing else: the names a directory
// holds are the pool's in-use set, and List() would load every polecat's bead
// state and session for names reconcile never reads. That read used to run
// inside the pool lock every spawn takes, where a rig of a dozen polecats spent
// another sling's wait on beats it did not need (gt-vaivp).
//
// The directory is the whole in-use set, so a read that failed for any reason
// but its absence returns before the pool is overwritten: reconciled from an
// empty set, the next spawn hands a live polecat's name to a new one
// (gt-vaivp).
func (m *Manager) reconcilePoolInternal() {
	var namesWithDirs []string

	// Include names with pending reservation markers.
	// A .pending file means AllocateName has claimed the name but AddWithOptions
	// hasn't created the directory yet. Without this, Reconcile would see no
	// directory and treat the name as available, causing a duplicate allocation.
	polecatsDir := filepath.Join(m.rig.Path, "polecats")
	entries, err := os.ReadDir(polecatsDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		// A directory that is absent holds no polecat, so an empty set is its
		// answer; any other failure has one this read cannot see, and the pool
		// keeps the in-use set it has.
		return
	}
	for _, e := range entries {
		switch {
		case e.IsDir() && !strings.HasPrefix(e.Name(), "."):
			namesWithDirs = append(namesWithDirs, e.Name())
		case !e.IsDir() && strings.HasSuffix(e.Name(), ".pending"):
			namesWithDirs = append(namesWithDirs, strings.TrimSuffix(e.Name(), ".pending"))
		}
	}

	// Get names with tmux sessions
	var namesWithSessions []string
	if m.tmux != nil {
		// The probe list comes from the seat and binding records too, so an
		// unresolved theme does not hide an orphan session (gt-pno1e6). Allocate
		// refuses while the theme stays unresolved, so no name is drawn meanwhile;
		// the directories above still hold the names already in use.
		for _, name := range m.namePool.SessionProbeNames() {
			sessionName := m.sessionName(name)
			hasSession, _ := m.hasSession(sessionName)
			if hasSession {
				namesWithSessions = append(namesWithSessions, name)
			}
		}
	}

	m.ReconcilePoolWith(namesWithDirs, namesWithSessions)
}

// pruneWorktrees drops git worktree entries whose directories are gone. It runs
// after the pool lock is released, never inside it: it is a git subprocess, and
// a lock that spans it makes every other spawn of the rig wait on git rather
// than on the count-and-claim the lock is for (gt-vaivp).
func (m *Manager) pruneWorktrees() {
	repoGit, err := m.repoBase()
	if err != nil {
		return
	}
	_ = repoGit.WorktreePrune()
}

// ReconcilePoolWith reconciles the name pool given lists of names from different sources.
// This is the testable core of ReconcilePool.
//
// - namesWithDirs: names that have existing worktree directories (in use)
// - namesWithSessions: names that have tmux sessions
//
// Names with sessions but no directories are orphans and their sessions are killed.
// Only namesWithDirs are marked as in-use for allocation.
func (m *Manager) ReconcilePoolWith(namesWithDirs, namesWithSessions []string) {
	dirSet := make(map[string]bool)
	for _, name := range namesWithDirs {
		dirSet[name] = true
	}

	// Kill orphaned sessions only. Directory-backed sessions are lifecycle-owned by
	// their polecat/witness paths; allocation must never reap unrelated workers.
	// - No directory: orphan session, always kill (worktree was removed but tmux lingered)
	// Use KillSessionWithProcesses to ensure all descendant processes are killed.
	if m.tmux != nil {
		townRoot := filepath.Dir(m.rig.Path)
		for _, name := range namesWithSessions {
			sessionName := m.sessionName(name)
			if !dirSet[name] {
				// Orphan: session exists but no directory
				_ = m.killSession(name, "polecat reconcile: orphan session without a directory")
				RemoveSessionHeartbeat(townRoot, sessionName)
			}
		}
	}

	m.namePool.Reconcile(namesWithDirs)
	// Note: No Save() needed - InUse is transient state, only OverflowNext is persisted

	// Clean up orphaned polecat state (fixes #698)
	m.cleanupOrphanPolecatState()
}

// isSessionProcessDead checks if a polecat session's agent has exited.
//
// Uses heartbeat-based liveness detection (gt-qjtq): checks whether the session's
// heartbeat file has been updated recently. Polecat sessions touch their heartbeat
// via gt commands (gt prime, gt hook, bd show, etc.) which run frequently during
// normal operation. A stale heartbeat is only suspect because long-running tool
// calls can keep a live agent from touching gt/bd for several minutes.
//
// Falls back to PID signal probing when no heartbeat file exists (backward
// compatibility for sessions started before heartbeat support was added).
//
// Returns true only when we can confirm the process is dead, not on transient
// failures (gt-kncti: permission denied false positives).
func isSessionProcessDead(t sessionProbe, sessionName string, townRoot string) bool {
	return isSessionProcessDeadWith(t, sessionName, townRoot, session.IsSandboxed)
}

// isSessionProcessDeadWith is isSessionProcessDead with the sandbox registry
// read injected. A sandboxed session's pane pid is a pid in its sandbox, so a
// host Signal(0) on it answers for some other host process or none: for such a
// session (or one the registry cannot be read for) the pane pid being present is
// the evidence, and the host signal is not sent.
func isSessionProcessDeadWith(t sessionProbe, sessionName string, townRoot string, sandboxed func(townRoot, session string) (bool, error)) bool {
	// Primary: heartbeat-based liveness check (gt-qjtq ZFC fix).
	if townRoot != "" {
		stale, exists := IsSessionHeartbeatStale(townRoot, sessionName)
		if exists {
			if !stale {
				return false
			}
			if t == nil {
				return false
			}
			alive, err := t.IsAgentAliveChecked(sessionName)
			if err != nil {
				return false
			}
			return !alive
		}
		// No heartbeat file — fall through to PID-based check for backward compatibility.
	}
	if t == nil {
		return false
	}

	// Fallback: PID signal probing (legacy, for sessions without heartbeat support).
	pidStr, err := t.GetPanePID(sessionName)
	if err != nil {
		// Tmux query failed — could be permission denied, server busy, etc.
		// Don't assume dead; let a future cycle retry.
		return false
	}
	if pidStr == "" {
		// No PID means no process — session is dead.
		return true
	}
	pid, err := strconv.Atoi(pidStr)
	if err != nil {
		// Got a non-numeric PID — shouldn't happen, but don't kill.
		return false
	}
	// Without a town root there is no registry to consult, so the session
	// cannot be shown to be a host session: do not signal it.
	if townRoot == "" {
		return false
	}
	if on, err := sandboxed(townRoot, sessionName); err != nil || on {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return true
	}
	// On Unix, Signal(0) checks if process exists without sending a signal
	if err := p.Signal(syscall.Signal(0)); err != nil {
		return true
	}
	return false
}

// pendingMaxAge is how long a .pending reservation marker may exist before
// it is considered stale. gt sling completes in seconds, so 5 minutes is
// a conservative bound that avoids false positives on slow machines.
const pendingMaxAge = 5 * time.Minute

// cleanupOrphanPolecatState removes partial/broken polecat state during allocation.
// This handles the race condition where worktree creation fails mid-way, leaving:
// - Empty polecat directories without .git
// - Directories with invalid/corrupt .git files
// - Stale git worktree registrations
// - Stale .pending reservation markers (gt sling crashed before AddWithOptions)
func (m *Manager) cleanupOrphanPolecatState() {
	polecatsDir := filepath.Join(m.rig.Path, "polecats")

	entries, err := os.ReadDir(polecatsDir)
	if err != nil {
		return // polecats dir doesn't exist, nothing to clean
	}

	for _, entry := range entries {
		// Clean up stale allocation reservation markers.
		// A .pending file older than pendingMaxAge means gt sling crashed after
		// AllocateName but before AddWithOptions created the directory. Remove it
		// so the name can be reallocated on the next reconcile.
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".pending") {
			info, err := entry.Info()
			if err == nil && time.Since(info.ModTime()) > pendingMaxAge {
				_ = os.Remove(filepath.Join(polecatsDir, entry.Name()))
			}
			continue
		}

		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}

		name := entry.Name()
		polecatDir := filepath.Join(polecatsDir, name)

		// Only remove truly partial spawn artifacts here. Named polecats with any
		// agent/work/session evidence must go through the locked reclaim path.
		clonePath := m.clonePath(name)
		gitPath := filepath.Join(clonePath, ".git")

		if _, err := os.Stat(clonePath); os.IsNotExist(err) {
			_ = m.removePartialOrphanPolecatDir(name, polecatDir)
			continue
		}
		if _, err := os.Stat(gitPath); os.IsNotExist(err) {
			_ = m.removePartialOrphanPolecatDir(name, polecatDir)
			continue
		}
	}
}

func (m *Manager) removePartialOrphanPolecatDir(name, polecatDir string) error {
	fl, err := m.lockPolecat(name)
	if err != nil {
		return err
	}
	defer func() { _ = fl.Unlock() }()

	if blocker := m.brokenIdleReclaimSessionBlocker(name); blocker != "" {
		return fmt.Errorf("not safe to remove partial orphan: %s", blocker)
	}

	// A seat whose intent record states a finished turn holds work the
	// directory cannot prove gone, so refuse before reading the agent bead.
	// An unreadable record is returned, never read as a free seat (gt-hbrg6i).
	facts, readErr := seatfacts.Read(m.townRoot, intentSeat(m.rig.Name, name))
	blocker, answered, err := orphanSeatFactsBlocker(facts, readErr)
	if err != nil {
		return err
	}
	if answered {
		return fmt.Errorf("not safe to remove partial orphan: %s", blocker)
	}

	agentID := m.agentBeadID(name)
	agentIssue, fields, err := beads.GetAgentBead(m.agentBeads(), agentID)
	if err == nil && (agentIssue != nil || fields != nil) {
		return fmt.Errorf("not safe to remove partial orphan: agent_bead=%s exists", agentID)
	}
	if err != nil && !errors.Is(err, beads.ErrNotFound) {
		return err
	}

	issues, err := m.beads.ListByAssignee(m.assigneeID(name))
	if err != nil {
		return err
	}
	if work := activeWorkBeadsForCleanup(issues); len(work) > 0 {
		return fmt.Errorf("not safe to remove partial orphan: assigned_work=%s status=%s", work[0].ID, work[0].Status)
	}

	return os.RemoveAll(polecatDir)
}

// PoolStatus returns information about the name pool.
func (m *Manager) PoolStatus() (active int, names []string) {
	return m.namePool.ActiveCount(), m.namePool.ActiveNames()
}

// List returns all polecats in the rig.
// Loads polecat state in parallel to avoid sequential bd subprocess overhead.
func (m *Manager) List() ([]*Polecat, error) {
	polecatsDir := filepath.Join(m.rig.Path, "polecats")

	entries, err := os.ReadDir(polecatsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading polecats dir: %w", err)
	}

	// Filter to valid directories first
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		names = append(names, entry.Name())
	}

	// Fetch the rig-wide bd state ONCE (see beadsBatch) instead of letting
	// each polecat's loadFromBeads below issue its own hooked/assigned/
	// agent-bead query (gt-ls4u).
	batch := m.loadBeadsBatch()

	// Load all polecats in parallel — the remaining per-polecat work
	// (git branch/worktree checks, tmux session state) is independent per
	// polecat; beads queries are now served from batch above.
	results := make([]*Polecat, len(names))
	recordErrs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func(idx int, name string) {
			defer wg.Done()
			if !m.exists(name) {
				return // Skip invalid polecats (leaves nil in results)
			}
			// The record's own read error is kept; other load errors skip (gt-t2vwit).
			if _, err := seatfacts.Read(m.townRoot, intentSeat(m.rig.Name, name)); err != nil {
				recordErrs[idx] = err
				return
			}
			p, err := m.loadFromBeads(name, batch)
			if err != nil {
				return // Skip invalid polecats (leaves nil in results)
			}
			results[idx] = p
		}(i, name)
	}
	wg.Wait()

	// An unreadable seat record fails the listing; the first in seat order wins.
	for _, err := range recordErrs {
		if err != nil {
			return nil, err
		}
	}

	// Compact — remove nil entries from failed Gets
	polecats := make([]*Polecat, 0, len(results))
	for _, p := range results {
		if p != nil {
			polecats = append(polecats, p)
		}
	}

	return polecats, nil
}

// FindIdlePolecat returns the first idle polecat in the rig, or nil if none.
// Idle means no hook, no active session, and no pending completion/MR cleanup state.
func (m *Manager) FindIdlePolecat() (*Polecat, error) {
	idle, err := m.IdlePolecats()
	if err != nil {
		return nil, err
	}
	for p := range idle {
		return p, nil
	}
	return nil, nil
}

// IdlePolecats reads the rig once and yields each polecat FindIdlePolecat would
// accept, in the order List reads them. The reuse verdict (git probes, bead
// reads) is taken as each seat is reached, so a caller that stops at the first
// pays for one. A sling that loses its seat to a concurrent sling between this
// read and its own ReuseIdlePolecat, which re-checks under the per-polecat lock,
// takes the next seat from the same read instead of reading the rig again.
func (m *Manager) IdlePolecats() (iter.Seq[*Polecat], error) {
	polecats, err := m.List()
	if err != nil {
		return nil, err
	}
	return func(yield func(*Polecat) bool) {
		for _, p := range polecats {
			if p.State.IsReuseEligible() && m.reuseDecisionForPolecat(p.Name, p.State).Reusable {
				if !yield(p) {
					return
				}
			}
		}
	}, nil
}

// parkedReuseBlocker reports whether the polecat carries an agentpause marker
// (gt agent pause, gt session stop) and, if so, the refusal reason. A parked
// slot is never handed new work: its marker mutes every crash scanner, so a
// reused session would run unwatched (gt-0r29l). Reuse never clears the
// marker — undoing an operator's park is for gt session start / gt agent
// resume. PauseGate fails closed, so an unreadable marker also blocks reuse,
// and the reason then carries the read error so a corrupt marker file is not
// mistaken for an operator's park.
func (m *Manager) parkedReuseBlocker(name string) (string, bool) {
	return ParkedReuseBlocker(m.townRoot, m.rig.Name, name)
}

// ParkedReuseBlocker is parkedReuseBlocker for callers that have no Manager —
// the list and capacity projections — so every surface reads the marker the
// same way and reports the same reason.
func ParkedReuseBlocker(townRoot, rigName, name string) (string, bool) {
	paused, st, err := agentpause.PauseGate(townRoot, rigName, constants.RolePolecat, name)
	if !paused {
		return "", false
	}
	if err != nil {
		return "parked (pause marker unreadable: " + err.Error() + ")", true
	}
	return "parked (" + agentpause.Reason(st) + ")", true
}

// ReuseDecisionForPolecat exposes the same reuse verdict used by FindIdlePolecat
// so admission planning cannot drift from the destructive reuse gate.
func (m *Manager) ReuseDecisionForPolecat(name string, state State) SlotReuseDecision {
	return m.reuseDecisionForPolecat(name, state)
}

// WorkstateDispositionForPolecat exposes the canonical lifecycle disposition
// used by reuse, recovery, list, witness, and scheduler capacity projections.
func (m *Manager) WorkstateDispositionForPolecat(name string, state State, issue string) WorkstateDisposition {
	return DecideWorkstate(m.workstateInputForPolecat(name, state, issue))
}

// reworkResumeAllowed reports whether a reuse the workstate gate refused may
// still be taken, because the dispatch resumes the branch the seat's rejected
// work is already on (gt-lid6d, AddOptions.AllowRecovery).
//
// The gate's verdict is not wrong for this case, only beside the point: it
// reads the seat's unmerged commits and its still-set hook as work in
// flight, and for a rework both are the attempt being handed back. What the
// exemption must not do is displace work that is genuinely in flight, so it
// is fenced by three facts the gate would otherwise have supplied:
//
//   - the seat must be standing on exactly the branch being resumed. This is
//     the strongest of the three and the one that closes a race the other two
//     cannot: a concurrent sling that has reused this seat but not yet hooked
//     its bead leaves it with no Issue to see, and its own branch is already
//     checked out, so only the branch tells the two dispatches apart;
//   - the seat must not be working;
//   - its hook must be free or the bead being slung. A parked seat never
//     reaches here — ReuseIdlePolecat refuses parks before the gate.
//
// current.Branch is the live worktree HEAD, read under the same per-polecat
// lock as the reuse itself, so all three are re-checked against a seat no
// other reuse can be inside.
func reworkResumeAllowed(opts AddOptions, current *Polecat) bool {
	if !opts.AllowRecovery || opts.ResumeBranch == "" {
		return false
	}
	if current.Branch != opts.ResumeBranch {
		return false
	}
	if current.State == StateWorking {
		return false
	}
	if current.Issue != "" && current.Issue != opts.HookBead {
		return false
	}
	return true
}

func (m *Manager) reuseDecisionForPolecat(name string, state State) SlotReuseDecision {
	if reason, parked := m.parkedReuseBlocker(name); parked {
		return SlotReuseDecision{Reusable: false, Reason: reason}
	}
	d := m.WorkstateDispositionForPolecat(name, state, "")
	return SlotReuseDecision{Reusable: d.Reusable, Reason: d.Reason}
}

// seatLandingRecorded reports whether polecat name's submitted work is recorded
// as landed (gt-jhz3t0). An unreadable intent record or landing log reads as
// not landed, so the seat keeps counting toward capacity: a count that cannot
// be read holds the seat rather than freeing it. That answer is not silent: a
// seat held because nobody could read its record is something an operator has
// to look at, so each read failure is warned about (gt-ap2y66).
func (m *Manager) seatLandingRecorded(name string) bool {
	rec, err := intent.Read(m.townRoot, intentSeat(m.rig.Name, name))
	if err != nil {
		m.warnf("could not read seat %s's intent record, so its landing is unknown and the seat stays counted: %v", name, err)
		return false
	}
	landed, err := SubmissionLanded(m.townRoot, m.rig.Name, rec)
	if err != nil {
		m.warnf("could not read seat %s's landing record, so its landing is unknown and the seat stays counted: %v", name, err)
		return false
	}
	return landed
}

func (m *Manager) workstateInputForPolecat(name string, state State, issue string) WorkstateInput {
	facts := WorkstateFacts{State: state, CleanupStatus: CleanupUnknown, HookBeadSafe: true}
	// Fold the record in before the hook is classified, whether or not the
	// agent bead answers: the record names the bead a lost bead still holds
	// (gt-r6dlhx). An unreadable record fails closed as an unreadable bead
	// does, and takes no hook from the bead either.
	seatFacts, seatReadErr := seatfacts.Read(m.townRoot, intentSeat(m.rig.Name, name))
	if folded, foldErr := workstateFactsFromSeat(facts, seatFacts, seatReadErr); foldErr != nil {
		facts.GitCheckFailed = true
	} else {
		facts = folded
	}
	agentID := m.agentBeadID(name)
	activeMR := ""
	sourceHint := issue
	_, beadFields, beadErr := m.readAgentBead(agentID) // nil fields on a failed read
	if beadErr != nil {
		facts.GitCheckFailed = true
	}
	// The record's cleanup status, last work bead, agent and sandbox-record
	// branch answer over the bead's fields; an unreadable record trusts none.
	// The host measurement then runs on the unjudged seat, which GitCheckFailed
	// holds whatever it finds.
	fields, seatFieldsErr := m.SeatFields(name, beadFields)
	if seatFieldsErr != nil {
		facts.GitCheckFailed = true
		fields = nil
	}
	if fields != nil {
		// gt-ui2x: set only when the bead itself was read, so it is not the
		// unread-default case ResolveIgnoreCleanupStatus keeps failing closed.
		facts.AgentBeadRead = beadErr == nil && beadFields != nil
		// A fold that names no hook leaves it to the agent bead's mirror.
		if facts.HookBead == "" && seatReadErr == nil {
			facts.HookBead = fields.HookBead
		}
		facts.PushFailed = fields.PushFailed
		facts.MRFailed = fields.MRFailed
		facts.ActiveMR = fields.ActiveMR
		activeMR = fields.ActiveMR
		if sourceHint == "" {
			sourceHint = fields.LastSourceIssue
		}
		if fields.CleanupStatus != "" {
			facts.CleanupStatus = CleanupStatus(fields.CleanupStatus)
		}
	}
	hookDisposition := m.hookBeadSafeForWorkstate(facts.HookBead)
	facts.HookBeadSafe = hookDisposition.Safe
	facts.HookBeadTerminal = hookDisposition.Terminal
	facts.HookBeadSubmitted = hookDisposition.Submitted
	if facts.HookBeadSubmitted || facts.State == StateSubmitted {
		facts.LandingRecorded = m.seatLandingRecorded(name)
	}
	if sourceHint == "" {
		sourceHint = facts.HookBead
	}
	clonePath := m.clonePath(name)
	// gt-2h6: a structurally gone worktree can never self-report a fresh
	// CleanupStatus again, so a missing/unknown status must not permanently
	// veto reclaiming this slot. See ResolveIgnoreCleanupStatus.
	facts.WorktreeStructurallyMissing = IsStructuralWorktreeError(verifyWorktreeExists(m.gits, clonePath))
	// A running sandbox seat's host worktree is a stale leftover whose commits
	// read as unpushed, so its git facts are the gateway's answer and nothing
	// on the host clone is measured (gt-qq6rg.1). The gateway's Live answer
	// means the sandbox is gone: the host worktree is then what survives, and
	// it is judged in place (gt-zgoo3).
	sandboxLive, sandboxed := m.sandboxSeatState(fields, name)
	var targetRefs []string
	if sandboxed {
		gone := sandboxLive.Source == GitStateSourceLive
		sandboxLive = sandboxSeatHostGitState(m.gits, sandboxLive, clonePath, m.rig.Path, strings.TrimSpace(fields.Branch))
		applySandboxSeatFacts(&facts, sandboxLive, fields)
		if gone {
			// A gone seat's bead may record no branch; the host judgement above
			// resolved the one the sandbox pushed, so the lost-work check asks
			// origin about that branch (gt-kc7nt2).
			m.applySandboxLostWorkFacts(&facts, SandboxSeatFieldsWithBranch(fields, sandboxLive), sourceHint, name)
		}
	} else {
		targetRefs = m.measureHostWorktreeFacts(&facts, fields, clonePath)
	}
	// gt-7kr: missing/unknown cleanup_status must fail closed to NEEDS_RECOVERY,
	// never be silently promoted to clean. A narrow local git check (no dirty
	// files, no stash, no unpushed commits) is not proof of safety by itself —
	// it says nothing about a live session or a still-hooked bead, and a false
	// clear here authorizes destructive cleanup on real, at-risk work. Do not
	// reintroduce a gitSafe-implies-clean shortcut for CleanupUnknown. This
	// snapshot is consumed both by AssessActiveMR below and, identically
	// re-derived from the same finalized facts, inside NewWorkstateInput.
	gitSafe := facts.GitSafe()
	sourceTerminal := sourceHint != "" && m.assignedBeadTerminal(sourceHint)
	if activeMR != "" {
		// The landed probe is lazy: it runs only for an active_mr that already
		// looks gone or closed and is still blocking (gt-wprt). This is the
		// reuse gate the directory allocator (FindIdlePolecat) decides on, so a
		// pointer left in that state refuses every new spawn once the rig is at
		// its directory cap.
		assessment := AssessActiveMRWithLandedEvidence(m.agentBeads(), ActiveMRInput{ActiveMR: activeMR, SourceIssueHint: sourceHint, RequireGitSafe: true, GitSafe: gitSafe},
			func() LandedEvidence {
				if sandboxed {
					return LandedEvidence{} // the host clone says nothing about what a sandbox pushed
				}
				return activeMRLandedEvidence(facts, m.gits, clonePath, facts.Branch)
			})
		if assessment.Pending {
			facts.ActiveMRBlocker = assessment.Reason
		}
		if assessment.SourceTerminal {
			sourceTerminal = true
		}
	}
	facts.ActiveMRSourceTerminal = sourceTerminal
	workIssue := issue
	if workIssue == "" {
		workIssue = sourceHint
	}
	facts.MQCheckRequired = facts.Branch != ""
	if !sandboxed {
		// A sandbox seat has no host commits to count, so HasSubmittableWork
		// stays false and no MR is demanded of it: a gone sandbox reads clean,
		// and whether its bead lost work is the recovery verdict's question
		// (gt-qq6rg), not this gate's.
		facts.HasSubmittableWork = hasSubmittableWorkForWorkstate(m.gits.Open(clonePath), targetRefs)
	}
	facts.AssignedBeadTerminal = m.assignedBeadTerminal(workIssue)
	facts.MQNotRequired = m.mqNotRequiredSource(workIssue)
	if facts.MQCheckRequired && facts.HasSubmittableWork && !facts.AssignedBeadTerminal && !facts.MQNotRequired {
		mr, err := m.beads.FindMRForBranchAny(facts.Branch)
		if err != nil {
			facts.MQLookupFailed = true
		} else {
			facts.MRSubmitted = mr != nil
		}
	}
	return NewWorkstateInput(facts)
}

// measureHostWorktreeFacts overlays the reuse gate's live git facts onto facts,
// measured on the host worktree at clonePath, and returns the MR target refs
// the later submittable-work check needs.
func (m *Manager) measureHostWorktreeFacts(facts *WorkstateFacts, fields *beads.AgentFields, clonePath string) []string {
	g := m.gits.Open(clonePath)
	// claude-41j.1 D9: this is the reuse gate's live probe, and it is the
	// primary source for the verdict — the recorded cleanup_status is demoted
	// to a hint (RecordedCleanupBlocks). Label the facts so the verdict and
	// every reporter can say the git answer was measured, not recalled.
	// It measures the same three facts as ProbeLiveGitState, then overlays MR
	// target refs onto UnpushedCommits, so the count here can only be lower
	// (less likely to block) than the list path's standalone probe.
	// NOTE: this probe deliberately does NOT require IsWorktreeRoot, unlike
	// ProbeLiveGitState. This path is also the reclaim gate for structurally
	// broken polecats, whose whole point is that the worktree is gone or
	// broken and there is nothing of its own left to measure (gt-2h6). Making
	// an absent worktree a hard git failure here would permanently strand the
	// slot, which is the bug gt-2h6 fixed; the structural-absence hatch
	// (facts.WorktreeStructurallyMissing, below) is what carries those cases.
	// The cost is that a broken worktree can measure the enclosing rig repo
	// instead, so this probe's git facts are only as good as its callers'
	// other evidence — listing, which has no such hatch, probes through
	// ProbeLiveGitState and refuses to measure a non-worktree at all.
	facts.GitStateSource = GitStateSourceLive
	branch, branchErr := g.CurrentBranch()
	if branchErr != nil {
		facts.GitCheckFailed = true
		facts.GitStateSource = GitStateSourceUnknown
	} else {
		facts.Branch = branch
	}
	targetRefs, targetRefLookupFailed := m.reuseTargetRefs(fields, branch)
	if targetRefLookupFailed {
		facts.MQLookupFailed = true
	}
	// Leave GitCheckFailedReason unset on a failed probe: the classifier's own
	// "git_state=unknown" fallback is load-bearing here.
	// brokenIdleReclaimDispositionBlocker (reclaim.go) reclaims a structurally
	// broken idle polecat only when the disposition's single blocker is exactly
	// "git_state=unknown", so a richer reason string would read to that gate as
	// a *different* blocker and strand the slot. The detailed reason belongs to
	// the list path (ProbeLiveGitState), which has no such gate.
	// An unjudged comparison (git.ErrComparisonUnjudgeable) needs no
	// probeReportsWork reading here, unlike the discard guards: it is an error,
	// so it takes the else branch and fails the git check, the stricter of the
	// two outcomes (gt-gy5ro).
	if status, err := g.CheckUncommittedWork(); err == nil {
		facts.GitDirty = !status.CleanExcludingRuntimeAndIndexSkew(g)
		facts.StashCount = status.StashCount
		facts.UnpushedCommits = status.UnpushedCommits
	} else {
		facts.GitCheckFailed = true
		facts.GitStateSource = GitStateSourceUnknown
	}
	if branch != "" {
		if preservation, err := g.BranchPreservationStatus(branch, "origin", targetRefs); err == nil {
			facts.UnpushedCommits = preservation.UnpreservedPatchCount
		} else {
			facts.GitCheckFailed = true
			facts.GitStateSource = GitStateSourceUnknown
		}
	}
	// The reuse gate must clear a landed seat for the same reason check-recovery
	// does, or it refuses a seat the reaper will not remove and nobody reuses
	// (gt-jol0i).
	ApplyWorkLanded(facts, g, m.beads, m.rig.Path, facts.HookBead, facts.Branch)
	return targetRefs
}

// hookBeadSafeForWorkstate answers the reuse gate's hook question from the
// bead's live state, through the same ClassifyHookBead policy the recovery
// report and the nuke gate use (gt-eqiid). The lookup stays here because this
// package owns its beads handle.
func (m *Manager) hookBeadSafeForWorkstate(hookBead string) HookBeadDisposition {
	if hookBead == "" {
		return HookBeadDisposition{Safe: true}
	}
	issue, err := m.beads.Show(hookBead)
	return ClassifyHookBead(hookBead, issue, err)
}

func (m *Manager) assignedBeadTerminal(issueID string) bool {
	if issueID == "" {
		return false
	}
	issue, err := m.beads.Show(issueID)
	return err == nil && issue != nil && beads.IssueStatus(issue.Status).IsTerminal()
}

func (m *Manager) mqNotRequiredSource(issueID string) bool {
	if issueID == "" {
		return false
	}
	issue, err := m.beads.Show(issueID)
	if err != nil || issue == nil {
		return false
	}
	attachment := beads.ParseAttachmentFields(issue)
	if attachment == nil {
		return false
	}
	return attachment.NoMerge || attachment.ReviewOnly || strings.EqualFold(strings.TrimSpace(attachment.MergeStrategy), "local")
}

func hasSubmittableWorkForWorkstate(g gitRepo, targetRefs []string) bool {
	branch, _ := g.CurrentBranch()
	status, err := g.BranchTargetStatus(branch, "origin", targetRefs)
	return err == nil && status.UnpreservedPatchCount > 0
}

func (m *Manager) reuseTargetRefs(fields *beads.AgentFields, branch string) ([]string, bool) {
	if fields == nil {
		return nil, false
	}
	var refs []string
	lookupFailed := false
	if fields.ActiveMR != "" {
		if issue, err := m.beads.Show(fields.ActiveMR); err == nil {
			if mrFields := beads.ParseMRFields(issue); mrFields != nil && mrFields.Target != "" {
				refs = append(refs, mrFields.Target)
			}
		} else if !errors.Is(err, beads.ErrNotFound) {
			lookupFailed = true
		}
	}
	if branch != "" {
		if issue, err := m.beads.FindMRForBranchAny(branch); err == nil {
			if mrFields := beads.ParseMRFields(issue); mrFields != nil && mrFields.Target != "" {
				refs = append(refs, mrFields.Target)
			}
		} else if !errors.Is(err, beads.ErrNotFound) {
			lookupFailed = true
		}
	}
	if fields.LastSourceIssue != "" && fields.LastSourceIssue != fields.HookBead {
		if issue, err := m.beads.Show(fields.LastSourceIssue); err == nil {
			refs = append(refs, attachmentTargetRefs(issue)...)
		} else {
			lookupFailed = true
		}
	}
	if fields.HookBead != "" {
		if issue, err := m.beads.Show(fields.HookBead); err == nil {
			refs = append(refs, attachmentTargetRefs(issue)...)
		} else {
			lookupFailed = true
		}
	}
	return uniqueRefs(refs), lookupFailed
}

func attachmentTargetRefs(issue *beads.Issue) []string {
	attachment := beads.ParseAttachmentFields(issue)
	if attachment == nil {
		return nil
	}
	var refs []string
	appendBaseBranchRefs(&refs, attachment.FormulaVars)
	for _, value := range attachment.AttachedVars {
		appendBaseBranchRefs(&refs, value)
	}
	return refs
}

func appendBaseBranchRefs(refs *[]string, vars string) {
	for _, line := range strings.Split(vars, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.TrimSpace(key) != "base_branch" {
			continue
		}
		if value = strings.TrimSpace(value); value != "" {
			*refs = append(*refs, value)
		}
	}
}

func uniqueRefs(values []string) []string {
	seen := make(map[string]bool, len(values))
	var out []string
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// Get returns a specific polecat by name.
// State is derived from active work beads/assignment first, with tmux liveness
// used only to distinguish working from stalled when work exists. A live session
// without an active issue is not work; it is reusable idle only after clean
// cleanup status, otherwise it needs recovery review.
func (m *Manager) Get(name string) (*Polecat, error) {
	if !m.exists(name) {
		return nil, ErrPolecatNotFound
	}

	return m.loadFromBeads(name, nil)
}

// SetState updates a polecat's state.
// In the beads model, state is derived from issue status:
// - StateWorking: issue status set to in_progress
// SetAgentState updates the agent bead's agent_state field.
// This is called after a polecat session successfully starts to transition
// from "spawning" to "working", keeping the agent bead's status accurate.
// Valid states: "spawning", "working", "done", "stuck", "idle"
func (m *Manager) SetAgentState(name string, state string) error {
	agentID := m.agentBeadID(name)
	// ForAgentBead: dual-scope agent-bead resolution (rig-local first,
	// legacy town fallback — gt-8we).
	return beads.UpdateAgentState(m.agentBeads(), agentID, state)
}

// - StateDone: assignee cleared from issue (polecat ready for cleanup)
// - StateStuck: issue status set to blocked (if supported)
// If beads is not available, this is a no-op.
func (m *Manager) SetState(name string, state State) error {
	if !m.exists(name) {
		return ErrPolecatNotFound
	}

	// Find the issue assigned to this polecat
	assignee := m.assigneeID(name)
	issue, err := m.beads.GetAssignedIssue(assignee)
	if err != nil {
		// If beads is not available, treat as no-op (state can't be changed)
		return nil
	}

	switch state {
	case StateWorking:
		// Set issue to in_progress if there is one.
		// Skip if status is "hooked" — sling sets this, and changing it here causes
		// merge conflicts when gt done runs. The polecat should claim work via gt prime,
		// not have sling change status during spawn (gt-zecmc).
		if issue != nil && issue.Status != beads.StatusHooked {
			status := "in_progress"
			if err := m.beads.Update(issue.ID, beads.UpdateOptions{Status: &status}); err != nil {
				return fmt.Errorf("setting issue status: %w", err)
			}
		}
	case StateDone:
		// Clear assignment when done (polecat ready for cleanup)
		if issue != nil {
			empty := ""
			if err := m.beads.Update(issue.ID, beads.UpdateOptions{Assignee: &empty}); err != nil {
				return fmt.Errorf("clearing assignee: %w", err)
			}
		}
	case StateStuck:
		// Mark issue as blocked if supported, otherwise just note in issue
		if issue != nil {
			// For now, just keep the assignment - the issue's blocked_by would indicate stuck
			// We could add a status="blocked" here if beads supports it
		}
	}

	return nil
}

// AssignIssue assigns an issue to a polecat by setting the issue's assignee in beads.
func (m *Manager) AssignIssue(name, issue string) error {
	if !m.exists(name) {
		return ErrPolecatNotFound
	}

	// Set the issue's assignee to this polecat
	assignee := m.assigneeID(name)
	status := "in_progress"
	if err := m.beads.Update(issue, beads.UpdateOptions{
		Assignee: &assignee,
		Status:   &status,
	}); err != nil {
		return fmt.Errorf("setting issue assignee: %w", err)
	}

	return nil
}

// ClearIssue removes the issue assignment from a polecat.
// In the transient model, this transitions to Done state for cleanup.
// This clears the assignee from the currently assigned issue in beads.
// If beads is not available, this is a no-op.
func (m *Manager) ClearIssue(name string) error {
	if !m.exists(name) {
		return ErrPolecatNotFound
	}

	// Find the issue assigned to this polecat
	assignee := m.assigneeID(name)
	issue, err := m.beads.GetAssignedIssue(assignee)
	if err != nil {
		// If beads is not available, treat as no-op
		return nil
	}

	if issue == nil {
		// No issue assigned, nothing to clear
		return nil
	}

	// Clear the assignee from the issue
	empty := ""
	if err := m.beads.Update(issue.ID, beads.UpdateOptions{
		Assignee: &empty,
	}); err != nil {
		return fmt.Errorf("clearing issue assignee: %w", err)
	}

	return nil
}

// unassignWorkBeads finds all active work beads assigned to a polecat and resets them
// to status=open with an empty assignee, so they can be picked up by another polecat.
// This must be called during polecat removal to prevent orphaned beads (gt-e4u1).
// Agent beads are skipped (handled separately by ResetAgentBeadForReuse).
// Errors are logged as warnings but do not block removal.
//
// A bead whose work survives on a polecat branch (WorkSurvival) stays hooked:
// releasing it would let a re-sling start a fresh polecat from main over that
// work (gt-ibt8, gt-da2x). When survival cannot be determined the bead also
// stays hooked, with a warning — except for a rig with no git repo, which has
// no branch to protect. The release itself is the guarded compare-and-release
// (--if-assignee), so a bead re-slung meanwhile is left with its new owner.
//
// judged holds verdicts the caller reached before removal, keyed by bead id;
// those beads are replayed rather than asked about again (RemoveOptions.Judged).
func (m *Manager) unassignWorkBeads(name string, judged map[string]SurvivalVerdict) {
	assignee := m.assigneeID(name)
	issues, err := m.beads.ListByAssignee(assignee)
	if err != nil {
		style.PrintWarning("could not list assigned beads for %s: %v", name, err)
		return
	}
	work := activeWorkBeadsForCleanup(issues)
	if len(work) == 0 {
		return
	}

	// One origin listing for every bead being released: each per-issue lookup is
	// its own ls-remote, and an unreachable remote costs the full query timeout
	// (see ListOriginPolecatBranches).
	originBranches, originErr := listOriginPolecatBranches(m.gits, m.rig.Path)
	survival, survivalErr := newWorkSurvival(m.gits, m.rig.Path, git.RemoteQueryTimeout)

	for _, issue := range work {
		// Submitted for landing: the landing worker owns the bead until it
		// lands or hands it back, and releasing it here would put it back in
		// front of automatic dispatch within a minute (gt-v4ssj.2).
		if IsSubmittedWork(issue) {
			fmt.Printf("  Keeping %s assigned to %s: submitted for landing\n", issue.ID, assignee)
			continue
		}
		verdict, ok := judged[issue.ID]
		if !ok {
			verdict = survivalVerdictFor(survival, survivalErr, issue.ID)
		}
		if keep, why := keepForSurvivingWork(verdict, issue.ID); keep {
			fmt.Printf("  Keeping %s hooked to %s: %s\n", issue.ID, assignee, why)
			continue
		}
		// Record the assignment before clearing it. Without this the bead
		// keeps no trace of the polecat being removed, and the branch that
		// polecat left on origin is unreachable from the bead — the same
		// blind spot gt-zd7c fixes on the re-sling path. A failed listing
		// stays nil so the record says "(unknown)", not "none": the
		// difference between "go look in git" and "stop looking".
		var branches []string
		if originErr == nil {
			branches = MatchSurvivingBranches(originBranches, issue.ID)
		}
		if err := m.beads.RecordReassignment(issue.ID, assignee, "", name, branches); err != nil {
			style.PrintWarning("could not record assignment of bead %s to %s: %v", issue.ID, name, err)
		}
		if _, err := m.beads.ReleaseIfAssignee(issue.ID, assignee); err != nil {
			style.PrintWarning("could not unassign bead %s from %s: %v", issue.ID, name, err)
		}
	}
}

// survivalVerdictFor asks one bead's survival question, folding a
// predicate-level failure into the verdict so callers classify one value.
func survivalVerdictFor(w *WorkSurvival, wErr error, issueID string) SurvivalVerdict {
	if wErr != nil {
		return VerdictFrom("", wErr)
	}
	branch, err := w.ForIssue(issueID)
	return VerdictFrom(branch, err)
}

// keepForSurvivingWork decides whether a removed polecat's work bead must stay
// hooked because its work survives, returning the reason when it must.
func keepForSurvivingWork(v SurvivalVerdict, issueID string) (bool, string) {
	switch {
	case v.Unknown():
		return true, fmt.Sprintf("could not check for surviving work: %v", v.Err)
	case v.SurvivesOn() != "":
		return true, fmt.Sprintf("work survives on %s (resume with gt sling %s <rig> --branch %s)", v.SurvivesOn(), issueID, v.SurvivesOn())
	}
	return false, ""
}

func activeWorkBeadsForCleanup(issues []*beads.Issue) []*beads.Issue {
	activeStatuses := map[string]bool{
		"open":             true,
		"in_progress":      true,
		beads.StatusHooked: true,
	}
	var work []*beads.Issue
	for _, issue := range issues {
		if issue == nil || !activeStatuses[issue.Status] {
			continue
		}
		// Skip agent beads — handled by ResetAgentBeadForReuse.
		if beads.IsAgentBead(issue) {
			continue
		}
		// Skip protected beads (standing orders, role defs, etc.) — they should
		// retain status and assignee across polecat lifecycles.
		if beads.IsProtectedBead(issue) {
			continue
		}
		work = append(work, issue)
	}
	return work
}

// beadsBatch holds rig-wide beads query results fetched ONCE per List() call
// and reused across every polecat, instead of each polecat's loadFromBeads
// issuing its own hooked/assigned/agent-bead bd subprocess. On an N-polecat
// pool this collapses up to 3*N concurrent bd processes down to 3 total
// (gt-ls4u: measured 18 concurrent 'bd list --json --status=all' calls plus
// one 'bd show <agent-id>' per polecat during a single gt sling dispatch —
// 1234% CPU, host idle 0% for the duration).
//
// Each field degrades independently: a failed query leaves that map nil, and
// the lookupX helpers below fall back to the original per-polecat bd call
// for just that piece of data — a single failed batch query cannot make
// every polecat look idle/available, nor can it fail List() outright.
type beadsBatch struct {
	hookedByAssignee   map[string]*beads.Issue // status=hooked, keyed by assignee (nil = query failed)
	assignedByAssignee map[string]*beads.Issue // GetAssignedIssue's precedence result, keyed by assignee (nil = query failed)
	// agentBeadsByID is keyed by gt:agent bead ID (nil = query failed). Known
	// drift from the per-polecat path it replaces: it's sourced from
	// ListAgentBeads(), which lists open-only (bd list's default status
	// filter) rather than GetAgentBead's Show()-by-ID lookup, which finds a
	// bead regardless of status. A polecat whose agent bead has been closed
	// (e.g. mid-decommission) looks up as "no agent bead" here instead of
	// returning the closed bead's fields. Not fixed by widening
	// ListAgentBeads to --all: it's a shared helper used by several other
	// callers (mail resolution, capacity, doctor checks) that want
	// open-agent-beads-only semantics.
	agentBeadsByID map[string]*beads.Issue
}

// loadBeadsBatch issues the rig-wide queries loadFromBeads would otherwise
// repeat once per polecat. Never returns an error — each query fails
// independently into a nil map, handled by the lookupX fallbacks.
func (m *Manager) loadBeadsBatch() *beadsBatch {
	batch := &beadsBatch{}

	if hooked, err := m.beads.List(beads.ListOptions{Status: beads.StatusHooked, Priority: -1}); err == nil {
		batch.hookedByAssignee = make(map[string]*beads.Issue, len(hooked))
		for _, issue := range hooked {
			if issue.Assignee == "" {
				continue
			}
			if _, exists := batch.hookedByAssignee[issue.Assignee]; !exists {
				batch.hookedByAssignee[issue.Assignee] = issue
			}
		}
	}

	// Same status set GetAssignedIssue itself filters to (open/in_progress/
	// hooked) — via ListIssueStatuses' single "bd query" with an OR
	// expression rather than GetAssignedIssue's per-assignee "status=all"
	// full-table scan.
	if assigned, err := m.beads.ListIssueStatuses(beads.StatusOpen, beads.StatusInProgress, beads.IssueStatusHooked); err == nil {
		byAssignee := make(map[string][]*beads.Issue, len(assigned))
		for _, issue := range assigned {
			if issue.Assignee == "" {
				continue
			}
			byAssignee[issue.Assignee] = append(byAssignee[issue.Assignee], issue)
		}
		batch.assignedByAssignee = make(map[string]*beads.Issue, len(byAssignee))
		for assignee, issues := range byAssignee {
			// Same precedence as Beads.GetAssignedIssue: open > in_progress > hooked,
			// and within a status tier, the FIRST matching issue in list order
			// (not the last — a prior version of this loop didn't break the inner
			// range, so it kept overwriting down to the last match instead).
			for _, status := range []string{string(beads.StatusOpen), string(beads.StatusInProgress), beads.StatusHooked} {
				for _, issue := range issues {
					if issue.Status == status {
						batch.assignedByAssignee[assignee] = issue
						break
					}
				}
				if batch.assignedByAssignee[assignee] != nil {
					break
				}
			}
		}
	}

	if agentBeadsByID, err := beads.ListAgentBeads(m.agentBeads()); err == nil {
		batch.agentBeadsByID = agentBeadsByID
	}

	return batch
}

// lookupHooked returns the first status=hooked issue assigned to assignee,
// preferring batch data (see beadsBatch) over a per-polecat bd call.
func (m *Manager) lookupHooked(assignee string, batch *beadsBatch) (*beads.Issue, error) {
	if batch != nil && batch.hookedByAssignee != nil {
		return batch.hookedByAssignee[assignee], nil
	}
	hookedBeads, err := m.beads.List(beads.ListOptions{Status: beads.StatusHooked, Assignee: assignee, Priority: -1})
	if err != nil || len(hookedBeads) == 0 {
		return nil, err
	}
	return hookedBeads[0], nil
}

// lookupAgentBead returns the agent bead and its parsed fields for agentID,
// preferring batch data (see beadsBatch) over a per-polecat bd call.
func (m *Manager) lookupAgentBead(agentID string, batch *beadsBatch) (*beads.Issue, *beads.AgentFields, error) { //nolint:unparam // the issue is part of the lookup API; current callers only need the fields
	if batch != nil && batch.agentBeadsByID != nil {
		issue, ok := batch.agentBeadsByID[agentID]
		if !ok || issue == nil {
			return nil, nil, nil
		}
		fields := beads.ParseAgentFields(issue.Description)
		fields.AgentState = beads.ResolveAgentState(issue.Description, issue.AgentState)
		return issue, fields, nil
	}
	return m.readAgentBead(agentID)
}

// lookupAssignedIssue returns GetAssignedIssue's result for assignee,
// preferring batch data (see beadsBatch) over a per-polecat bd call.
func (m *Manager) lookupAssignedIssue(assignee string, batch *beadsBatch) (*beads.Issue, error) {
	if batch != nil && batch.assignedByAssignee != nil {
		return batch.assignedByAssignee[assignee], nil
	}
	return m.beads.GetAssignedIssue(assignee)
}

// loadFromBeads gets polecat info from hooked work beads + beads assignee field + tmux session state.
// batch, if non-nil, supplies pre-fetched rig-wide query results (see
// beadsBatch) so List() can load every polecat without a per-polecat bd
// fan-out; pass nil for a single-polecat lookup (e.g. Get).
// State derivation priority:
//  1. Work bead status=hooked + assignee=<polecat> → working (authoritative source)
//  2. Legacy agent hook_bead that still points to a currently hooked bead for this assignee
//     → working (compatibility fallback during migration)
//  3. Issue assigned via beads assignee (open/in_progress/hooked) → working
//  4. The intent record's open sling, or an agent bead spawning with a
//     hook_bead not yet hooked, with no assigned issue → spawning (the sling's
//     claim, gt-lgcwd6). The record's claim owns the seat while its sling is
//     open; the agent bead decides for every other record.
//  5. Live session without active issue + clean cleanup → idle
//  6. Live session without active issue + non-clean/unknown cleanup → review-needed
//  7. Beads query failure + live/dead session → review-needed/stalled fallback
//
// Every "work assigned but no live session" outcome is spawning inside the
// spawn grace and stalled after it (see sessionDownState) — the agent bead and
// the record are loaded up front so all of those sites decide from the same
// facts.
func (m *Manager) loadFromBeads(name string, batch *beadsBatch) (*Polecat, error) {
	// Use clonePath which handles both new (polecats/<name>/<rigname>/)
	// and old (polecats/<name>/) structures
	clonePath := m.clonePath(name)

	// Get actual branch from worktree (branches are now timestamped)
	polecatGit := m.gits.Open(clonePath)
	branchName, err := polecatGit.CurrentBranch()
	if err != nil {
		// Fall back to old format if we can't read the branch
		branchName = fmt.Sprintf("polecat/%s", name)
	}

	assignee := m.assigneeID(name)

	// Cross-check tmux session liveness once for use in state derivation below.
	// When a tmux session has died (e.g., due to disk space exhaustion or OOM),
	// beads may still report the polecat as "working" because the bead state was
	// never updated. Without this check, `gt polecat list` shows zombies as working.
	// See: disk-space-resilience — all 5 polecats appeared "working" after sessions died.
	//
	// With no tmux client and no reader installed, we cannot determine session
	// state, so we must NOT assume the session is dead — default to alive.
	sessionRunning, sessionStale := m.polecatSessionState(name)
	sessionDead := m.tmux != nil && (!sessionRunning || sessionStale)

	// Agent bead, loaded up front: its agent_state and update time are what
	// tell a dispatch that is still starting up (spawning, touched inside the
	// grace window) from a session that died mid-work (gt-yteq). batch-aware,
	// so List() still issues one rig-wide query rather than one per polecat.
	agentID := m.agentBeadID(name)
	agentIssue, beadFields, agentErr := m.lookupAgentBead(agentID, batch)
	if agentErr != nil {
		beadFields = nil
	}
	var agentStateRaw string
	if beadFields != nil {
		agentStateRaw = beadFields.AgentState
	}
	spawning := SpawnGrace(agentStateRaw, AgentBeadUpdatedAt(agentIssue), time.Now(), m.spawnGraceWindow)

	// The hook fallback, the done state and the claim come from the seat's
	// intent record when it answers, else the agent bead; the spawn grace above
	// keeps the bead's own state and update time unless the record names an
	// open sling. A record that cannot be read is an error, never an idle seat.
	rec, err := intent.Read(m.townRoot, intentSeat(m.rig.Name, name))
	if err != nil {
		return nil, fmt.Errorf("seat %s: %w", intentSeat(m.rig.Name, name), err)
	}
	fields, err := m.SeatFields(name, beadFields)
	if err != nil {
		return nil, err
	}
	// A sling claims the seat in the record at allocation, before it writes the
	// agent bead. While that sling is open (SlungBead set, no turn state, no
	// turn end) the record, not the bead, owns the claim and the spawn grace, so
	// a second sling cannot take a seat whose agent bead is missing or silent
	// (gt-lgcwd6, gt-yteq). Any other record leaves the bead to decide.
	claim := ""
	if rec.SlungBead != "" && rec.TurnState == "" && rec.TurnEndedAt.IsZero() {
		spawning = !sessionRunning && m.spawnGraceWindow > 0 && !rec.SlungAt.IsZero() &&
			m.clk().Now().Sub(rec.SlungAt) < m.spawnGraceWindow
		if spawning {
			claim = rec.SlungBead
		}
	} else {
		claim = freshClaim(spawning, fields)
	}

	// Primary source: the work bead itself (status=hooked + assignee).
	// This is the direct-tracking model introduced in hq-l6mm5.
	hookedIssue, hookedErr := m.lookupHooked(assignee, batch)
	if hookedErr == nil && hookedIssue != nil {
		state := StateWorking
		if sessionDead {
			state = sessionDownState(spawning, hookedIssue)
		}
		return &Polecat{
			Name:      name,
			Rig:       m.rig.Name,
			State:     state,
			ClonePath: clonePath,
			Branch:    branchName,
			Issue:     hookedIssue.ID,
		}, nil
	}

	// Compatibility fallback: if legacy hook_bead is still set, only trust it when
	// it resolves to a currently hooked bead for this assignee. This avoids stale
	// issue reporting when hook_bead diverges from the work bead state.
	if agentErr == nil && fields != nil && fields.HookBead != "" {
		if hookIssue, err := m.beads.Show(fields.HookBead); err == nil &&
			isCurrentHookedIssueForAssignee(hookIssue, assignee) {
			state := StateWorking
			if sessionDead {
				state = sessionDownState(spawning, hookIssue)
			}
			return &Polecat{
				Name:      name,
				Rig:       m.rig.Name,
				State:     state,
				ClonePath: clonePath,
				Branch:    branchName,
				Issue:     fields.HookBead,
			}, nil
		}
	}

	// Fallback: Query beads for assigned issue (for polecats without agent beads
	// or with empty hook_bead)
	issue, beadsErr := m.lookupAssignedIssue(assignee, batch)
	if beadsErr != nil {
		// A fresh claim on the record or the agent bead wins over the fallback
		// below. The claim was read without the failed query, and a sling's
		// claim must hold the seat through a Dolt or bd outage, else a second
		// sling takes it (gt-lgcwd6). Past the spawn grace the claim reads none
		// and the fallback decides as before.
		if claim != "" {
			return &Polecat{
				Name:      name,
				Rig:       m.rig.Name,
				State:     StateSpawning,
				ClonePath: clonePath,
				Branch:    branchName,
				Issue:     claim,
			}, nil
		}
		// If beads query fails, cross-check tmux session state.
		// Avoid synthesizing working with no issue when we cannot verify active work.
		state := StateWorking
		if sessionDead {
			state = sessionDownState(spawning, nil)
		} else if sessionRunning {
			state = StateReviewNeeded
		}
		return &Polecat{
			Name:      name,
			Rig:       m.rig.Name,
			State:     state,
			ClonePath: clonePath,
			Branch:    branchName,
		}, nil
	}

	// Persistent model: only an active issue means working. A live tmux session
	// without active work is only idle if cleanup is explicitly clean; otherwise
	// keep it non-reusable for recovery instead of reporting working with Issue:none.
	issueID := ""
	if issue != nil {
		issueID = issue.ID
	}

	agentState := StateIdle
	if agentErr == nil && fields != nil {
		switch beads.AgentState(strings.TrimSpace(fields.AgentState)) {
		case beads.AgentStateDone:
			agentState = StateDone
		}
	}

	// The claim is evidence of a taken seat: a sling writes the record, then
	// spawning + hook_bead on the agent bead, before it hooks the work bead, and
	// in that gap the seat read idle, so a second sling took the seat the first
	// had been given (gt-lgcwd6). Past the spawn grace the claim is stale and
	// proves nothing.
	if issueID == "" && claim != "" {
		return &Polecat{
			Name:      name,
			Rig:       m.rig.Name,
			State:     StateSpawning,
			ClonePath: clonePath,
			Branch:    branchName,
			Issue:     claim,
		}, nil
	}

	state := agentState
	if issueID != "" {
		state = StateWorking
		if sessionDead {
			state = sessionDownState(spawning, issue)
		}
	} else if agentState == StateIdle && sessionRunning && !sessionStale && !m.getCleanupStatusFromBead(name, batch).IsSafe() {
		state = StateReviewNeeded
	}

	return &Polecat{
		Name:      name,
		Rig:       m.rig.Name,
		State:     state,
		ClonePath: clonePath,
		Branch:    branchName,
		Issue:     issueID,
	}, nil
}

// freshClaim is the work bead the agent bead's claim names while the claim is
// fresh, and "" when there is none. A sling writes spawning + hook_bead before
// it hooks the work bead, so a spawning agent bead inside the spawn grace
// (spawning, from SpawnGrace) with a hook_bead is a seat already taken
// (gt-lgcwd6); past the grace the claim is stale and proves nothing.
func freshClaim(spawning bool, fields *beads.AgentFields) string {
	if !spawning || fields == nil {
		return ""
	}
	return fields.HookBead
}

func (m *Manager) polecatSessionState(name string) (running bool, stale bool) {
	// With neither a client nor a reader there is nothing to ask; with a reader
	// alone it is the one asker, and a client alone is asked as before.
	if m.tmux == nil && m.sessionReader.Load() == nil {
		return false, false
	}

	sessionName := m.sessionName(name)
	running, err := m.hasSession(sessionName)
	if err != nil || !running {
		return false, false
	}
	if m.tmux == nil {
		// The reader answered running, and there is no client to judge the
		// process behind the session.
		return true, false
	}

	return true, isSessionProcessDead(m.tmux, sessionName, filepath.Dir(m.rig.Path))
}

func isCurrentHookedIssueForAssignee(issue *beads.Issue, assignee string) bool {
	return issue != nil &&
		issue.Status == beads.StatusHooked &&
		issue.Assignee == assignee
}

// setupSharedBeads creates a redirect file so the polecat uses the rig's shared .beads database.
// This eliminates the need for git sync between polecat clones - all polecats share one database.
// Also propagates beads git config (role, issue_prefix) so bd commands work without warnings.
func (m *Manager) setupSharedBeads(clonePath string) error {
	townRoot := filepath.Dir(m.rig.Path)
	if err := beads.SetupRedirect(townRoot, clonePath); err != nil {
		return err
	}

	// Propagate beads git config to the worktree so bd commands in polecat
	// sessions don't warn about missing role/prefix.
	g := m.gits.Open(clonePath)
	prefix := beads.GetPrefixForRig(townRoot, m.rig.Name)
	if prefix != "" {
		_ = g.ConfigSet("beads.issue-prefix", prefix)
	}
	_ = g.ConfigSet("beads.role", "contributor")

	return nil
}

func (m *Manager) resolveSetupCommand(worktreePath string) string { //nolint:unparam // worktreePath kept for the repo-committed settings lookup the tests exercise
	if result := m.rig.GetConfigWithSource("setup_command"); result.Source != rig.SourceNone && result.Source != rig.SourceSystem {
		if result.Source == rig.SourceBlocked {
			return ""
		}
		if setup, ok := result.Value.(string); ok && strings.TrimSpace(setup) != "" {
			return strings.TrimSpace(setup)
		}
	}

	// Resolved across rig root -> repo -> rig-local (gt-egiv), the same
	// precedence every gate-command call site must use. The repo tier is read
	// through the manager's opener, so a unit test's rig reads its fixture repo.
	mq := rig.ResolveMergeQueueConfigIn(m.gits.RepoFile, m.townRoot, m.rig.Name)
	if mq == nil {
		return ""
	}
	return strings.TrimSpace(mq.SetupCommand)
}

func (m *Manager) runSetupCommand(worktreePath string) error {
	setupCmd := m.resolveSetupCommand(worktreePath)
	if setupCmd == "" {
		return nil
	}

	timeout := setupCmdTimeout
	if m.setupTimeout > 0 {
		timeout = m.setupTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	shell, args := setupShellCommand(setupCmd)
	env := []string{
		fmt.Sprintf("GT_WORKTREE_PATH=%s", worktreePath),
		fmt.Sprintf("GT_RIG_PATH=%s", m.rig.Path),
	}
	run := m.runSetup
	if run == nil {
		run = runSetupProcess
	}

	fmt.Println("Running setup_command...")
	if err := run(ctx, worktreePath, env, shell, args...); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("setup_command timed out after %s", timeout)
		}
		return fmt.Errorf("setup_command failed: %w", err)
	}
	fmt.Println("Ran setup_command")
	return nil
}

// setupRunner runs a setup_command's shell in dir with env added to the
// process's own, until it exits or ctx is done.
type setupRunner func(ctx context.Context, dir string, env []string, name string, args ...string) error

// runSetupProcess is the real setupRunner: the shell runs in its own process
// group, so a timeout kills everything it started, with its output on ours.
func runSetupProcess(ctx context.Context, dir string, env []string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // setup_command is operator-controlled rig configuration.
	util.SetProcessGroup(cmd)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), env...)
	return cmd.Run()
}

func setupShellCommand(command string) (string, []string) {
	if os.PathSeparator == '\\' {
		return "cmd", []string{"/C", command}
	}

	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	return shell, []string{"-c", command}
}

// StaleBranchPlan sorts a rig's local polecat/* branches into what gc keeps
// because a live polecat uses it, what it keeps because deleting it would lose
// work, and what it deletes.
type StaleBranchPlan struct {
	InUse     []string
	Preserved []PreservedBranch
	Delete    []string
}

// PreservedBranch is an orphan branch gc leaves alone, and why.
type PreservedBranch struct {
	Name   string
	Reason string
}

// PlanStaleBranches classifies every local polecat branch without deleting
// anything, so `gt polecat gc --dry-run` and the real run agree.
//
// An orphan branch is deleted only when it holds no commit absent from the
// base branches and from its own pushed origin copy (WorkSurvival): that ref
// can be the only copy of work a hooked bead still points at (gt-429ue). When
// that cannot be determined the branch is kept.
func (m *Manager) PlanStaleBranches() (*StaleBranchPlan, error) {
	repoGit, err := m.repoBase()
	if err != nil {
		return nil, fmt.Errorf("finding repo base: %w", err)
	}

	branches, err := repoGit.ListBranches("polecat/*")
	if err != nil {
		return nil, fmt.Errorf("listing branches: %w", err)
	}

	plan := &StaleBranchPlan{}
	if len(branches) == 0 {
		return plan, nil
	}

	polecats, err := m.List()
	if err != nil {
		return nil, fmt.Errorf("listing polecats: %w", err)
	}

	// Build set of current polecat branches (from actual polecat objects)
	currentBranches := make(map[string]bool)
	for _, p := range polecats {
		currentBranches[p.Branch] = true
	}

	var survival *WorkSurvival
	var survivalErr error
	for _, branch := range branches {
		if currentBranches[branch] {
			plan.InUse = append(plan.InUse, branch)
			continue
		}
		if survival == nil && survivalErr == nil {
			survival, survivalErr = newWorkSurvival(m.gits, m.rig.Path, git.RemoteQueryTimeout)
		}
		if survivalErr != nil {
			plan.Preserved = append(plan.Preserved, PreservedBranch{branch, fmt.Sprintf("could not check for unpushed commits: %v", survivalErr)})
			continue
		}
		holds, err := survival.LocalBranchHoldsUnpushedWork(branch)
		switch {
		case err != nil:
			plan.Preserved = append(plan.Preserved, PreservedBranch{branch, fmt.Sprintf("could not check for unpushed commits: %v", err)})
		case holds:
			plan.Preserved = append(plan.Preserved, PreservedBranch{branch, "has commits that are not on a base branch or on its pushed copy"})
		default:
			plan.Delete = append(plan.Delete, branch)
		}
	}
	return plan, nil
}

// CleanupStaleBranches removes orphaned polecat branches that are no longer in
// use and hold no unpushed work (see PlanStaleBranches); branches it keeps for
// that reason are reported on stdout. Returns the number of branches deleted.
func (m *Manager) CleanupStaleBranches() (int, error) {
	plan, err := m.PlanStaleBranches()
	if err != nil {
		return 0, err
	}
	if len(plan.Delete) == 0 && len(plan.Preserved) == 0 {
		return 0, nil
	}

	repoGit, err := m.repoBase()
	if err != nil {
		return 0, fmt.Errorf("finding repo base: %w", err)
	}
	for _, p := range plan.Preserved {
		fmt.Printf("  Keeping %s: %s\n", p.Name, p.Reason)
	}

	deleted := 0
	for _, branch := range plan.Delete {
		// The plan found no unpushed work, so -D only skips git's own
		// merged-into-HEAD test, which squash and rebase merges fail.
		if err := repoGit.DeleteBranch(branch, true); err != nil {
			// Log but continue - non-fatal
			style.PrintWarning("could not delete branch %s: %v", branch, err)
			continue
		}
		deleted++
	}

	return deleted, nil
}

// StalenessInfo contains details about a polecat's staleness.
type StalenessInfo struct {
	Name               string
	CommitsBehind      int    // How many commits behind origin/main
	HasActiveSession   bool   // Whether tmux session is running
	HasUncommittedWork bool   // Whether there's uncommitted or unpushed work
	AgentState         string // From agent bead (empty if no bead)
	IsStale            bool   // Overall assessment: safe to clean up
	Reason             string // Why it's considered stale (or not)

	// MarkerPaused and PausedReason come from agentpause.PauseGate, not the
	// agent bead: the bead's agent_state=paused is a display mirror that can
	// go stale or fail to sync, so cleanup consults the same marker file
	// every restart scanner does (gt-ahik).
	MarkerPaused bool
	PausedReason string
}

// DetectStalePolecats identifies polecats that are candidates for cleanup.
// A polecat is considered stale if:
// - No active tmux session AND
// - Either: way behind main (>threshold commits) OR no agent bead/activity
// - Has no uncommitted work that could be lost
//
// threshold: minimum commits behind main to consider "way behind" (e.g., 20)
func (m *Manager) DetectStalePolecats(threshold int) ([]*StalenessInfo, error) {
	polecats, err := m.List()
	if err != nil {
		return nil, fmt.Errorf("listing polecats: %w", err)
	}

	if len(polecats) == 0 {
		return nil, nil
	}

	// Get default branch from rig config
	defaultBranch := m.rig.DefaultBranch()

	var results []*StalenessInfo
	for _, p := range polecats {
		info := &StalenessInfo{
			Name: p.Name,
		}

		// Check for active tmux session
		// Session name follows pattern: gt-<rig>-<polecat>
		sessionName := m.sessionName(p.Name)
		info.HasActiveSession = m.hasActiveSession(sessionName)

		// Check how far behind main
		polecatGit := m.gits.Open(p.ClonePath)
		info.CommitsBehind = countCommitsBehind(polecatGit, defaultBranch)

		// Check for uncommitted work (excluding .beads/ files which are synced across worktrees).
		// A comparison that could not be judged counts as work: the count is
		// unknown, and this flag is what keeps a cleanup candidate out of the
		// reaper's list (gt-gy5ro).
		status, err := polecatGit.CheckUncommittedWork()
		if probeReportsWork(status, err, (*git.UncommittedWorkStatus).CleanExcludingBeads) {
			info.HasUncommittedWork = true
		}

		// A record that names a turn state, or is slung and still working,
		// answers the seat's state itself: a stuck or awaiting-gate turn, or a
		// live sling, protects it. A record naming only a work bead answers
		// done with no turn state, so it keeps the agent bead's state, which
		// protects an awaiting-gate seat from cleanup; a silent record does
		// too. An unreadable record is returned, never read as a free seat
		// (gt-gbtpjw).
		facts, readErr := seatfacts.Read(m.townRoot, intentSeat(m.rig.Name, p.Name))
		if readErr != nil {
			return nil, readErr
		}
		fields, answered := AgentFieldsFromFacts(facts)
		if facts.TurnState != "" || (answered && fields.AgentState == string(beads.AgentStateWorking)) {
			info.AgentState = fields.AgentState
		} else {
			agentID := m.agentBeadID(p.Name)
			_, beadFields, berr := beads.GetAgentBead(m.agentBeads(), agentID)
			if berr == nil && beadFields != nil {
				info.AgentState = beadFields.AgentState
			}
		}

		// Pause gate (gt-ahik): the marker file, not the bead mirror, is the
		// only source of truth for "is this agent paused". A bead write that
		// failed at pause time must not leave the polecat looking abandoned.
		if paused, pst, perr := agentpause.PauseGate(m.townRoot, m.rig.Name, constants.RolePolecat, p.Name); paused {
			info.MarkerPaused = true
			info.PausedReason = agentpause.Reason(pst)
			_ = perr // fail-closed already folded into `paused`; nothing else to do here
		}

		// Determine staleness
		info.IsStale, info.Reason = assessStaleness(info, threshold)
		results = append(results, info)
	}

	return results, nil
}

func (m *Manager) checkDiskSpace(path string) (util.DiskSpaceLevel, string, error) {
	if m.diskSpace != nil {
		return m.diskSpace(path)
	}
	return util.CheckDiskSpace(path)
}

func (m *Manager) ensureLocalExcludes(worktreePath string) error {
	return rig.EnsureLocalExcludePatternsIn(worktreePath, m.gits.Open(worktreePath))
}

// hasActiveSession asks the manager's tmux whether sessionName exists, or
// the default tmux server when the manager has none.
func (m *Manager) hasActiveSession(sessionName string) bool {
	if m.tmux != nil {
		running, err := m.hasSession(sessionName)
		return err == nil && running
	}
	return checkTmuxSession(sessionName)
}

// checkTmuxSession checks if a tmux session exists.
func checkTmuxSession(sessionName string) bool {
	// Use has-session command which returns 0 if session exists
	cmd := tmux.BuildCommand("has-session", "-t", sessionName)
	return cmd.Run() == nil
}

// countCommitsBehind counts how many commits a worktree is behind origin/<defaultBranch>.
func countCommitsBehind(g gitRepo, defaultBranch string) int {
	// Use rev-list to count commits: origin/main..HEAD shows commits ahead,
	// HEAD..origin/main shows commits behind
	remoteBranch := "origin/" + defaultBranch
	count, err := g.CountCommitsBehind(remoteBranch)
	if err != nil {
		return 0 // Can't determine, assume not behind
	}
	return count
}

// assessStaleness determines if a polecat should be cleaned up.
// Per gt-zecmc: uses tmux state (HasActiveSession) rather than agent_state
// since observable states (running, done, idle) are no longer recorded in beads.
func assessStaleness(info *StalenessInfo, threshold int) (bool, string) {
	// Never clean up if there's uncommitted work
	if info.HasUncommittedWork {
		return false, "has uncommitted work"
	}

	// If session is active, not stale (tmux is source of truth for liveness)
	if info.HasActiveSession {
		return false, "session active"
	}

	// No active session - this polecat is a cleanup candidate
	// Check for reasons to keep it:

	// Sanctioned pause (gt-ahik): checked via the marker file, ahead of the
	// bead mirror below — a paused polecat with a dead session looks exactly
	// like an ordinary stale one to every other check here.
	if info.MarkerPaused {
		return false, fmt.Sprintf("paused (%s)", info.PausedReason)
	}

	// Check for non-observable states that indicate intentional pause
	// (stuck, awaiting-gate are still stored in beads per gt-zecmc)
	if beads.AgentState(info.AgentState).ProtectsFromCleanup() {
		return false, fmt.Sprintf("agent_state=%s (intentional pause)", info.AgentState)
	}

	// No session and way behind main = stale
	if info.CommitsBehind >= threshold {
		return true, fmt.Sprintf("%d commits behind main, no active session", info.CommitsBehind)
	}

	// No session and no agent bead = abandoned, clean up
	if info.AgentState == "" {
		return true, "no agent bead, no active session"
	}

	// No session but has agent bead without special state = clean up
	// (The session is the source of truth for liveness)
	return true, "no active session"
}
