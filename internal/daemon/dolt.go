package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beadsql"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doltbackup"
	"github.com/steveyegge/gastown/internal/doltpause"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/manifestdata"
	"github.com/steveyegge/gastown/internal/notify"
)

const doltCmdTimeout = 15 * time.Second

// doltPingSlowAfter is the SQL ping time at or above which the health tick
// logs the answer as slow: a stall worth a timeline, below which a healthy
// tick stays silent (gt-lno4d3).
const doltPingSlowAfter = 500 * time.Millisecond

// doltServerStopBudget bounds how long stopLocked waits for the Dolt SQL
// server to exit on its own before sending SIGKILL. It is part of
// ShutdownBudget — the real wall-clock ceiling a daemon restart has to account
// for, not an estimate. The value is named once in manifestdata, which the pod's
// grace period is sized from (gt-99ys4n).
const doltServerStopBudget = manifestdata.DoltStopBudget

// doltServerStopPoll is how often stopLocked checks that the server has exited.
const doltServerStopPoll = 100 * time.Millisecond

// ShutdownBudget is the real wall-clock ceiling on Daemon.shutdown(): its one
// bounded step, the Dolt SQL server's own graceful-stop wait
// (doltServerStopBudget) before it SIGKILLs. Everything else in shutdown is
// in-process and bounded: the one wait is the sandbox seat ends in flight,
// capped at sandboxSeatEndJoinBudget with a seat end that outlives it left to
// the process exit. Shutdown no longer pushes Dolt remotes
// (ADR 0002) or flushes
// OTel telemetry (deleted, gt-s3rec.5), so there is no other step.
//
// This is the actual value a daemon restart must plan around — not an
// estimate — because both restart paths bound the OLD daemon's lifetime by a
// mechanism outside shutdown() itself: `gt daemon restart` under a provisioned
// systemd unit (internal/cmd/daemon_supervisor.go) waits for the old process
// to exit before it starts the new one; the hand path's StopDaemon (daemon.go)
// waits StopWaitBudget, ShutdownBudget plus a small margin, and SIGKILLs a
// daemon that is still running after it. Either way, ShutdownBudget is the
// longest the old process can legitimately take, and it is what
// waitForRestart's poll budget is derived from.
const ShutdownBudget = doltServerStopBudget

// DefaultDoltHealthCheckInterval is how often the dedicated Dolt health check
// ticker fires, independent of the general daemon heartbeat (3 min).
const DefaultDoltHealthCheckInterval = agentconfig.DefaultDoltHealthCheckInterval

// DefaultDoltServerConfig returns the paths and identity of the server the
// daemon manages. The backoff knobs are left unset: the accessors on
// DoltServerConfig hold their defaults, so a daemon.json block that sets one
// is read through them and one that omits it gets the same value here
// (gt-gqftr).
func DefaultDoltServerConfig(townRoot string) *DoltServerConfig {
	return &DoltServerConfig{
		Enabled: false, // Opt-in
		User:    "root",
		DataDir: filepath.Join(townRoot, "dolt"),
		LogFile: filepath.Join(townRoot, "daemon", "dolt-server.log"),
	}
}

// DoltServerStatus represents the current status of the Dolt server.
type DoltServerStatus struct {
	Running   bool      `json:"running"`
	PID       int       `json:"pid,omitempty"`
	Port      int       `json:"port,omitempty"`
	Host      string    `json:"host,omitempty"`
	StartedAt time.Time `json:"started_at,omitempty"`
	Version   string    `json:"version,omitempty"`
	Databases []string  `json:"databases,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// DoltServerManager manages the Dolt SQL server lifecycle.
type DoltServerManager struct {
	config   *DoltServerConfig
	townRoot string
	logger   func(format string, v ...interface{})

	// backupRoot is where the nightly Dolt backups live; empty skips the
	// health check's backup-freshness warning. The daemon sets it.
	backupRoot string

	mu        sync.Mutex
	process   *os.Process
	startedAt time.Time
	lastCheck time.Time

	// Backoff state for restart logic
	currentDelay    time.Duration // Current backoff delay (grows exponentially)
	restartTimes    []time.Time   // Timestamps of recent restarts within window
	lastHealthyTime time.Time     // Last time the server was confirmed healthy
	escalated       bool          // Whether we've already escalated (avoid spamming)
	restarting      bool          // Whether a restart is in progress (guards against concurrent restarts)

	// stopRequested is set by Stop — the daemon leaving — and never cleared:
	// once it is set, a start is the detached server that outlives the daemon
	// Stop exists to prevent (gt-govth). Protected by mu.
	stopRequested bool

	// Identity verification state
	lastIdentityCheck time.Time // Last time we ran the database identity check

	// Health check warnings (Option B throttling for doctor molecule).
	// Populated by checkHealthLocked(), consumed by Daemon.ensureDoltServerRunning().
	lastWarnings []string // Warnings from the most recent health check

	// restartSuppressed, when set and returning true, defers a health-driven
	// restart of a running server: EnsureRunning logs the failure and returns
	// without stopping it. The daemon wires it to "a scheduled_maintenance
	// dolt_gc('--full') is in flight and under its timeout" — a gc holds the
	// server busy for its duration, and a restart mid-gc is the one thing that
	// could turn a slow gc into a damaged store. A dead server is still
	// started: there is nothing in flight to protect. Protected by mu.
	restartSuppressed func() bool

	// pauseLogged is the pause message last logged, "" when not paused, so
	// a pause is logged once per health tick sequence. Protected by mu.
	pauseLogged string

	// notifier sends the manager's alert mail; nil means gt (see notify()).
	notifier notify.Notifier

	// Test hooks (nil = use real implementations; set only in tests)
	healthCheckFn     func() error
	writeProbeCheckFn func() error
	identityCheckFn   func() error // nil = use real VerifyServerDataDir
	startFn           func() error
	runningFn         func() (int, bool)
	stopFn            func()
	sleepFn           func(time.Duration)
	nowFn             func() time.Time
	escalateFn        func(int)
	unhealthyAlertFn  func(error)
	readOnlyAlertFn   func(error)
	crashAlertFn      func(int)
	listDatabasesFn   func() ([]string, error)
	// killImpostersFn replaces doltserver.KillImposters, which signals
	// whatever holds the configured port. A test whose identity check fails
	// must not reach it: under the hermetic harness that port is a Docker
	// container's, held on the host by Docker Desktop (gt-p7zy0).
	killImpostersFn func() error
	// environFn replaces os.Environ as the environment the manager's dolt
	// subprocesses inherit.
	environFn func() []string
	// execCmd runs the manager's dolt client commands (health probe, version,
	// queries); nil runs them for real. The sql-server itself is started, not
	// run to completion, and never goes through it.
	execCmd cmdRunFunc
	// clock times the manager's own waits (see clk()); nil is the real clock.
	clock clockwork.Clock
	// processAliveFn replaces isProcessAlive in stopLocked's wait for the
	// server to exit; nil asks the OS.
	processAliveFn func(*os.Process) bool
	// verifyDoltFn proves a PID is a dolt sql-server serving townRoot before
	// the manager signals it; nil uses doltserver.VerifyTownDoltSQLServerPID.
	verifyDoltFn func(townRoot string, pid int) error
	// portListenerFn names the PID listening on a port (see
	// portListenerPID); nil asks doltserver.
	portListenerFn func(port int) int
	// containerLifecycle, when non-nil, replaces the container-mode lifecycle
	// (doltserver's Start, Stop and IsRunning, which run docker start/stop and
	// a SQL ping). A test sets it to observe the daemon's calls; nil is the
	// real functions.
	containerLifecycle doltContainerLifecycle
}

// doltContainerLifecycle is the lifecycle of a town whose Dolt runs in a
// Docker container (dolt.external_container): internal/doltserver's Start,
// Stop, ContainerRunning and IsRunning, which ask docker and a SQL ping and
// never spawn or signal a host process.
type doltContainerLifecycle interface {
	Start(townRoot string) error
	Stop(townRoot string) error
	// ContainerRunning reports the container's state as docker inspect reports
	// it; a failed read is an error, the state unknown.
	ContainerRunning(townRoot string) (bool, error)
	IsRunning(townRoot string) (bool, int, error)
}

// externalContainer is the Docker container the town's Dolt runs in, "" when
// the daemon manages a host process. An unreadable or unusable
// dolt.external_container is an error: no tick may fall back to starting,
// stopping or signaling a host process the town meant to replace (gt-xeb1x).
func (m *DoltServerManager) externalContainer() (string, error) {
	return doltserver.DefaultConfig(m.townRoot).ExternalContainerSetting()
}

// containerStart starts the town's Dolt container through doltserver.
func (m *DoltServerManager) containerStart(townRoot string) error {
	if m.containerLifecycle != nil {
		return m.containerLifecycle.Start(townRoot)
	}
	return doltserver.Start(townRoot)
}

// containerStop stops the town's Dolt container through doltserver.
func (m *DoltServerManager) containerStop(townRoot string) error {
	if m.containerLifecycle != nil {
		return m.containerLifecycle.Stop(townRoot)
	}
	return doltserver.Stop(townRoot)
}

// containerStateUnknownError marks isRunningWithError's answer when the
// container's docker state could not be read: the daemon knows neither that
// the container is up nor that it is stopped, so no stop or start is safe
// (gt-0v0bg).
type containerStateUnknownError struct{ err error }

func (e *containerStateUnknownError) Error() string { return e.err.Error() }
func (e *containerStateUnknownError) Unwrap() error { return e.err }

// containerRunning reports whether the town's Dolt container is up, as docker
// reports its state. A failed read is an error: the state is unknown, and a
// caller must not act on it (gt-0v0bg).
func (m *DoltServerManager) containerRunning(townRoot string) (bool, error) {
	if m.containerLifecycle != nil {
		return m.containerLifecycle.ContainerRunning(townRoot)
	}
	return doltserver.ContainerRunning(townRoot)
}

// containerIsRunning reports whether the town's Dolt container answers.
func (m *DoltServerManager) containerIsRunning(townRoot string) (bool, error) {
	var (
		running bool
		err     error
	)
	switch {
	case m.containerLifecycle != nil:
		running, _, err = m.containerLifecycle.IsRunning(townRoot)
	default:
		running, _, err = doltserver.IsRunning(townRoot)
	}
	return running, err
}

// clk is the manager's clock: the real one unless a test set another.
func (m *DoltServerManager) clk() clockwork.Clock {
	if m.clock == nil {
		return clockwork.NewRealClock()
	}
	return m.clock
}

// verifyDoltSQLServer proves pid is this town's dolt sql-server (gt-p7zy0,
// gt-l9s6f) through verifyDoltFn, or doltserver's check.
func (m *DoltServerManager) verifyDoltSQLServer(pid int) error {
	if m.verifyDoltFn != nil {
		return m.verifyDoltFn(m.townRoot, pid)
	}
	return doltserver.VerifyTownDoltSQLServerPID(m.townRoot, pid)
}

// environ is the environment the manager's dolt subprocesses start from.
func (m *DoltServerManager) environ() []string {
	if m.environFn != nil {
		return m.environFn()
	}
	return os.Environ()
}

// killImposters evicts a non-town Dolt server from the configured port.
func (m *DoltServerManager) killImposters() error {
	if m.killImpostersFn != nil {
		return m.killImpostersFn()
	}
	return doltserver.KillImposters(m.townRoot)
}

// NewDoltServerManager creates a new Dolt server manager.
func NewDoltServerManager(townRoot string, config *DoltServerConfig, logger func(format string, v ...interface{})) *DoltServerManager {
	if config == nil {
		config = DefaultDoltServerConfig(townRoot)
	}
	config = normalizeDoltServerConfig(townRoot, config)
	return &DoltServerManager{
		config:   config,
		townRoot: townRoot,
		logger:   logger,
	}
}

func normalizeDoltServerConfig(townRoot string, config *DoltServerConfig) *DoltServerConfig {
	if config == nil {
		return nil
	}
	// The endpoint is the town's (config.ResolveDoltEndpoint), never
	// the daemon patrol config's: zero when the town names none (gt-y3pgh.9).
	normalized := *config
	ep, _ := agentconfig.ResolveDoltEndpoint(townRoot)
	normalized.Host = ep.Host
	normalized.Port = ep.Port
	return &normalized
}

func (m *DoltServerManager) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *DoltServerManager) doSleep(d time.Duration) {
	if m.sleepFn != nil {
		m.sleepFn(d)
		return
	}
	m.clk().Sleep(d)
}

// pidFile returns the path to the Dolt server PID file.
// Production (port 3307) uses the canonical "dolt.pid" for compatibility with
// gt dolt start/stop. Other ports get a port-specific name to avoid collisions.
func (m *DoltServerManager) pidFile() string {
	if m.config.Port == 3307 {
		return filepath.Join(m.townRoot, "daemon", "dolt.pid")
	}
	return filepath.Join(m.townRoot, "daemon", fmt.Sprintf("dolt-%d.pid", m.config.Port))
}

// IsEnabled returns whether Dolt server management is enabled.
func (m *DoltServerManager) IsEnabled() bool {
	return m.config != nil && m.config.Enabled
}

// IsExternal returns whether the Dolt server is externally managed.
func (m *DoltServerManager) IsExternal() bool {
	return m.config != nil && m.config.External
}

// isRemote returns true when the daemon's Dolt config points to a non-local server.
func (m *DoltServerManager) isRemote() bool {
	if m.config == nil {
		return false
	}
	return !isLoopbackHost(m.config.Host)
}

// buildDoltSQLCmd constructs a non-interactive dolt sql command that always
// talks to the running SQL server over TCP.
//
// For local servers, this avoids embedded-mode auto-discovery, which can load
// databases relative to cmd.Dir instead of querying the live shared server.
func (m *DoltServerManager) buildDoltSQLCmd(ctx context.Context, args ...string) *exec.Cmd {
	host := m.config.Host
	if host == "" {
		host = "127.0.0.1"
	}
	user := m.config.User
	if user == "" {
		user = "root"
	}

	fullArgs := []string{
		"--host", host,
		"--port", strconv.Itoa(m.config.Port),
		"--user", user,
		"--no-tls",
		"sql",
	}
	fullArgs = append(fullArgs, args...)
	cmd := exec.CommandContext(ctx, "dolt", fullArgs...)
	setSysProcAttr(cmd)

	// Always set cmd.Dir to DataDir — even for remote connections (GH#2537).
	// Without this, dolt auto-creates .doltcfg/privileges.db in $CWD,
	// which accumulates stray privilege files that cause "multiple
	// .doltcfg directories detected" or "Access denied" errors.
	cmd.Dir = m.config.DataDir

	// Always set DOLT_CLI_PASSWORD when explicitly configured.
	// For remote checks, preserve inherited credentials if config omits a
	// password. For local checks, keep forcing the empty-password path so
	// inherited shell credentials cannot make a healthy local server look broken.
	// Strip any inherited DOLT_CLI_PASSWORD from os.Environ() first so the
	// single canonical value we append wins unambiguously — duplicate keys in
	// cmd.Env leak credentials into local checks (tests grep cmd.Env directly).
	base := m.environ()
	env := filterEnvKey(base, "DOLT_CLI_PASSWORD")
	if m.config.Password != "" {
		cmd.Env = append(env, "DOLT_CLI_PASSWORD="+m.config.Password)
	} else if m.isRemote() {
		if inherited, ok := lookupEnvIn(base, "DOLT_CLI_PASSWORD"); ok {
			cmd.Env = append(env, "DOLT_CLI_PASSWORD="+inherited)
		} else {
			cmd.Env = append(env, "DOLT_CLI_PASSWORD=")
		}
	} else {
		cmd.Env = append(env, "DOLT_CLI_PASSWORD=")
	}

	return cmd
}

// lookupEnvIn is os.LookupEnv over env: the last entry for key wins.
func lookupEnvIn(env []string, key string) (string, bool) {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], prefix) {
			return env[i][len(prefix):], true
		}
	}
	return "", false
}

// filterEnvKey returns env with all entries matching "<key>=..." removed.
func filterEnvKey(env []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, e := range env {
		if !strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}
	return out
}

// HealthCheckInterval returns the configured health check interval; an unset
// key gets DefaultDoltHealthCheckInterval through the config accessor.
func (m *DoltServerManager) HealthCheckInterval() time.Duration {
	return m.config.HealthCheckInterval()
}

// Status returns the current status of the Dolt server.
func (m *DoltServerManager) Status() *DoltServerStatus {
	m.mu.Lock()
	defer m.mu.Unlock()

	status := &DoltServerStatus{
		Port: m.config.Port,
		Host: m.config.Host,
	}

	// A container's Dolt has no pid here: its status is the SQL ping's answer
	// (gt-xeb1x). A setting that will not parse is reported, never read as a
	// stopped server.
	if name, err := m.externalContainer(); err != nil {
		status.Error = err.Error()
		return status
	} else if name != "" {
		running, err := m.containerIsRunning(m.townRoot)
		status.Running = running
		if err != nil {
			status.Error = fmt.Sprintf("pinging Dolt container %q: %v", name, err)
		}
		if running {
			if version, err := m.getDoltVersion(); err == nil {
				status.Version = version
			}
			if databases, err := m.listDatabases(); err == nil {
				status.Databases = databases
			}
		}
		return status
	}

	// Check if process is running
	pid, running := m.isRunning()
	status.Running = running

	if running {
		// isRunning's pid on the false path is the crashed server's, which the
		// crash report wants and a status reading does not (gt-ijgck).
		status.PID = pid
		status.StartedAt = m.startedAt

		// Get version
		if version, err := m.getDoltVersion(); err == nil {
			status.Version = version
		}

		// List databases
		if databases, err := m.listDatabases(); err == nil {
			status.Databases = databases
		}
	}

	return status
}

// isRunning reports whether the Dolt server process is running, and on the
// false path what it observed gone: the tracked process's pid, or the pid the
// pid file names, or 0 when the only pid in hand is alive but not answering.
// A container-mode failure (state unknown or ping failed) reads as not running
// here; EnsureRunning is the one caller that also needs the failure, through
// isRunningWithError. Must be called with m.mu held.
func (m *DoltServerManager) isRunning() (int, bool) {
	pid, running, _ := m.isRunningWithError()
	return pid, running
}

// isRunningWithError is isRunning with the container-mode failures: a
// container that is stopped is (0, false, nil); one whose docker state cannot
// be read, or that is up but does not answer its SQL ping, is (0, false, err).
// The error's type is the answer: a *containerStateUnknownError means the
// state is unknown and no action is safe, every other error is a ping failure
// the health tick reports as an incident (gt-0v0bg). Must be called with
// m.mu held.
func (m *DoltServerManager) isRunningWithError() (int, bool, error) {
	if m.runningFn != nil {
		pid, running := m.runningFn()
		return pid, running, nil
	}
	if name, err := m.externalContainer(); err != nil {
		// The paths that act on the answer (EnsureRunning, Stop) read the
		// setting themselves first and refuse, so no acting caller reaches
		// this: the answer carries the failure rather than reading the
		// unreadable setting as a stopped container (gt-0v0bg).
		m.logger("Cannot tell whether Dolt container is running: %v", err)
		return 0, false, err
	} else if name != "" {
		// Read docker's state before the ping: a stopped container has no
		// listener to ping, and a state that cannot be read must not be
		// healed as an unanswering one (gt-0v0bg).
		up, err := m.containerRunning(m.townRoot)
		if err != nil {
			m.logger("Cannot read the state of Dolt container %q: %v", name, err)
			return 0, false, &containerStateUnknownError{err: err}
		}
		if !up {
			return 0, false, nil
		}
		clk := m.clk()
		pingStart := clk.Now()
		running, err := m.containerIsRunning(m.townRoot)
		elapsed := clk.Now().Sub(pingStart)
		if err != nil {
			m.logger("Dolt container %q is up but did not answer its SQL ping after %s: %v", name, elapsed, err)
			return 0, false, err
		}
		if elapsed >= doltPingSlowAfter {
			m.logger("Dolt container %q answered its SQL ping slowly: %s", name, elapsed)
		}
		return 0, running, nil
	}
	pid, running := m.isRunningHost()
	return pid, running, nil
}

// isRunningHost is the host-process half of isRunning. Must be called with
// m.mu held.
func (m *DoltServerManager) isRunningHost() (int, bool) {
	deadPID := 0
	// First check our tracked process
	if m.process != nil {
		if isProcessAlive(m.process) {
			return m.process.Pid, true
		}
		// Process died, clear it
		deadPID = m.process.Pid
		m.process = nil
	}

	// Check PID file with nonce-based ownership verification
	pid, alive, err := verifyPIDOwnership(m.pidFile())
	if err != nil || pid == 0 {
		return deadPID, false
	}

	if !alive {
		// Process not running, clean up stale PID file
		_ = os.Remove(m.pidFile())
		return pid, false
	}

	// Verify it's actually our dolt server by checking port connectivity.
	// More reliable than ps string matching (ZFC fix: gt-utuk).
	if !m.isDoltServerOnPort() {
		// A live pid that misses one dial is a hung or loaded server as often
		// as it is a reused pid. Deleting the pid file of a hung dolt leaves
		// stopLocked with no pid, so it could never be stopped (gt-dicyp):
		// ask who the pid is. This town's dolt is running, just not
		// answering; provably not this town's dolt makes the file stale; an
		// unreadable identity proves nothing, so keep the file and report not
		// running for now. Nothing here reports a crash: this pid is alive, so
		// the only death it can name is the tracked one (gt-ijgck).
		switch err := m.verifyDoltSQLServer(pid); {
		case err == nil:
			m.logger("Dolt server PID %d is alive but not answering on %s:%d", pid, m.config.Host, m.config.Port)
		case doltserver.IsStalePIDFileErr(err):
			_ = os.Remove(m.pidFile())
			return deadPID, false
		default:
			return deadPID, false
		}
	}

	process, err := os.FindProcess(pid)
	if err != nil {
		return deadPID, false
	}
	m.process = process
	return pid, true
}

// isDoltServerOnPort checks if the configured dolt port is accepting connections.
// More reliable than ps string matching for process identity verification.
func (m *DoltServerManager) isDoltServerOnPort() bool {
	addr := net.JoinHostPort(m.config.Host, strconv.Itoa(m.config.Port))
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// SetRestartSuppressor installs the hook that defers health-driven restarts
// (see restartSuppressed).
func (m *DoltServerManager) SetRestartSuppressor(fn func() bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.restartSuppressed = fn
}

// restartHeldLocked reports whether a health-driven restart must be deferred,
// logging why. Caller holds mu.
func (m *DoltServerManager) restartHeldLocked(what string, cause error) bool {
	if m.restartSuppressed == nil || !m.restartSuppressed() {
		return false
	}
	m.logger("Dolt server %s (%v) but a scheduled_maintenance gc is in flight — deferring restart", what, cause)
	return true
}

// paused reports whether the town's Dolt pause marker holds, logging the
// pause once when it starts and once when it ends.
func (m *DoltServerManager) paused() bool {
	marker := doltpause.Current(m.townRoot, m.now())
	m.mu.Lock()
	defer m.mu.Unlock()
	if marker == nil {
		if m.pauseLogged != "" {
			m.logger("Dolt pause lifted; resuming server management")
			m.pauseLogged = ""
		}
		return false
	}
	if msg := marker.Message(); msg != m.pauseLogged {
		m.logger("%s — not starting, probing or restarting the server", msg)
		m.pauseLogged = msg
	}
	return true
}

// EnsureRunning ensures the Dolt server is running.
// If not running, starts it. If running but unhealthy, restarts it.
// Uses exponential backoff and a max-restart cap to avoid crash-looping.
func (m *DoltServerManager) EnsureRunning() error {
	if !m.IsEnabled() {
		return nil
	}

	// A deliberately paused server (GC, backup, operator) is left alone: no
	// health probe, no start, no restart (gt-8z769.2).
	if m.paused() {
		return nil
	}

	if m.IsExternal() {
		// External mode: just check health, don't manage lifecycle
		return m.checkHealth()
	}

	// A town whose Dolt runs in a named container (dolt.external_container) is
	// managed through internal/doltserver's container path: a SQL ping says
	// whether it is up, and start and stop run docker. The setting is read
	// here, before anything acts, so a value that will not parse refuses the
	// tick rather than falling through to a host process (gt-xeb1x).
	containerMode := false
	if name, err := m.externalContainer(); err != nil {
		return err
	} else if name != "" {
		containerMode = true
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Checked under mu: the start this refuses is one that waited for Stop to
	// release the lock (gt-govth).
	if m.stopRequested {
		return nil
	}

	// Another goroutine is already restarting — skip to avoid double-starts
	if m.restarting {
		m.logger("Dolt server restart already in progress, skipping")
		return nil
	}

	pid, running, pingErr := m.isRunningWithError()
	if running {
		// Already running, check health
		m.lastCheck = m.now()
		if err := m.checkHealthLocked(); err != nil {
			m.clearHealthyClock()
			if m.restartHeldLocked("unhealthy", err) {
				return nil
			}
			if m.writeUnhealthySignal("health_check_failed", err.Error()) {
				m.sendUnhealthyAlert(err)
			} else {
				m.logger("Dolt incident already active; suppressing duplicate unhealthy alert")
			}
			if m.restartRefused("is unhealthy") {
				return nil
			}
			m.logger("Dolt server unhealthy: %v, restarting...", err)
			m.stopLocked()
			return m.restartWithBackoff()
		}
		// Check write capability (read-only detection).
		// The health check above only verifies read connectivity.
		// Under concurrent write load, Dolt can enter a persistent read-only
		// state that requires a server restart to clear.
		if err := m.checkWriteHealthLocked(); err != nil {
			m.clearHealthyClock()
			if m.restartHeldLocked("read-only", err) {
				return nil
			}
			if m.writeUnhealthySignal("read_only", err.Error()) {
				m.sendReadOnlyAlert(err)
			} else {
				m.logger("Dolt incident already active; suppressing duplicate read-only alert")
			}
			if m.restartRefused("is read-only") {
				return nil
			}
			m.logger("Dolt server read-only: %v, restarting...", err)
			m.stopLocked()
			return m.restartWithBackoff()
		}
		// Periodic identity check: verify the server is serving the correct databases.
		// Runs every 5 minutes (not every health tick) since imposters are rare.
		// A container's Dolt is not a host process whose argv and data dir prove
		// its identity, so the check does not apply: it reads no host process
		// table, and its failure path would signal whatever holds the port, the
		// container's own proxy (gt-xeb1x).
		const identityCheckInterval = 5 * time.Minute
		now := m.now()
		if !containerMode && now.Sub(m.lastIdentityCheck) >= identityCheckInterval {
			m.lastIdentityCheck = now
			if err := m.checkDatabaseIdentityLocked(); err != nil {
				m.clearHealthyClock()
				if m.restartHeldLocked("identity check failed", err) {
					return nil
				}
				if m.writeUnhealthySignal("imposter_detected", err.Error()) {
					m.sendUnhealthyAlert(fmt.Errorf("identity check: %w", err))
				} else {
					m.logger("Dolt incident already active; suppressing duplicate identity alert")
				}
				if m.restartRefused("failed its identity check") {
					return nil
				}
				m.logger("Dolt server identity check failed: %v, restarting...", err)
				m.stopLocked()
				// Also kill any imposters before restarting
				if killErr := m.killImposters(); killErr != nil {
					m.logger("Warning: failed to kill imposters: %v", killErr)
				}
				// Through doSleep, the seam a unit test replaces, so this
				// pause costs the daemon suite no real time (gt-2nh54).
				m.doSleep(500 * time.Millisecond)
				return m.restartWithBackoff()
			}
		}

		// Server is healthy — clear any stale unhealthy signal and reset backoff
		m.clearUnhealthySignal()
		m.maybeResetBackoff()
		return nil
	}

	// Not running, start it
	if pingErr != nil {
		var stateErr *containerStateUnknownError
		if errors.As(pingErr, &stateErr) {
			// The container's docker state could not be read: whether it is up
			// or down is unknown, so this tick takes no action — no docker
			// stop, no docker start, no restart counted — and the next tick
			// reads the state again. Healing an unknown state could stop a
			// healthy container (gt-0v0bg).
			m.logger("Dolt container state is unknown; taking no action this tick")
			return nil
		}
		// The state read succeeded and says running, but the Dolt does not
		// answer the SQL ping: the failure is an incident of its own, not the
		// stopped container to start below. Report it, then heal it with
		// docker stop and start (gt-0v0bg).
		m.clearHealthyClock()
		if m.restartHeldLocked("not answering its SQL ping", pingErr) {
			return nil
		}
		if m.writeUnhealthySignal("ping_failed", pingErr.Error()) {
			m.sendUnhealthyAlert(pingErr)
		} else {
			m.logger("Dolt incident already active; suppressing duplicate unhealthy alert")
		}
		if m.restartRefused("is not answering its SQL ping") {
			return nil
		}
		m.logger("Dolt container is not answering its SQL ping: %v, restarting...", pingErr)
		m.stopLocked()
		return m.restartWithBackoff()
	}
	if pid > 0 {
		if m.writeUnhealthySignal("server_dead", fmt.Sprintf("PID %d is dead", pid)) {
			m.sendCrashAlert(pid)
		} else {
			m.logger("Dolt incident already active; suppressing duplicate crash alert")
		}
		if m.restartRefused(fmt.Sprintf("PID %d is dead", pid)) {
			return nil
		}
		m.logger("Dolt server PID %d is dead, cleaning up and restarting...", pid)
	}
	return m.restartWithBackoff()
}

// restartRefused reports whether auto_restart is off, logging the restart it
// refuses: the server is left as the check found it, for the operator to
// inspect. Callers raise the health signal and the alert first, so a refusal is
// never a silent one (gt-gqftr).
func (m *DoltServerManager) restartRefused(cause string) bool {
	if m.config.AutoRestartEnabled() {
		return false
	}
	m.logger("Dolt server %s; auto_restart is off, leaving it alone", cause)
	return true
}

// restartWithBackoff attempts to restart the Dolt server with exponential backoff
// and a max-restart cap. If the cap is exceeded, it escalates instead of retrying.
// Must be called with m.mu held.
func (m *DoltServerManager) restartWithBackoff() error {
	now := m.now()

	// Every restart funnels through here — including the dead-PID path, which
	// stops nothing — so the replaced process's healthy clock ends here and not
	// in stopLocked alone (gt-m7a48).
	m.clearHealthyClock()

	// Prune restart times outside the window
	m.pruneRestartTimes(now)

	// Check if we've exceeded the restart cap
	maxRestarts := m.config.MaxRestartsInWindow
	if maxRestarts <= 0 {
		maxRestarts = 5
	}
	if len(m.restartTimes) >= maxRestarts {
		if !m.escalated {
			m.escalated = true
			m.logger("Dolt server restart cap reached (%d restarts in %v), raising an escalation",
				len(m.restartTimes), m.config.RestartWindow())
			m.escalateCrashLoop(len(m.restartTimes))
		}
		return fmt.Errorf("dolt server restart cap exceeded (%d restarts in %v); escalation raised",
			len(m.restartTimes), m.config.RestartWindow())
	}

	// Mark restart in progress to prevent concurrent restarts during backoff sleep
	m.restarting = true
	defer func() { m.restarting = false }()

	// Apply exponential backoff delay
	delay := m.getBackoffDelay()
	if delay > 0 {
		m.logger("Backing off %v before Dolt server restart (attempt %d in window)",
			delay, len(m.restartTimes)+1)
		// Unlock during sleep so we don't hold the mutex during backoff
		m.mu.Unlock()
		m.doSleep(delay)
		m.mu.Lock()

		// The backoff sleep released mu, so a Stop can have landed in it: the
		// entry check in EnsureRunning does not cover this restart (gt-govth).
		if m.stopRequested {
			return nil
		}

		// Re-check after re-acquiring the lock: another goroutine may have
		// started the server while we were sleeping (TOCTOU guard).
		if _, running := m.isRunning(); running {
			m.logger("Dolt server started by another goroutine during backoff, skipping")
			return nil
		}
	}

	// Record this restart attempt
	m.restartTimes = append(m.restartTimes, m.now())

	// Advance the backoff for next time
	m.advanceBackoff()

	return m.startLocked()
}

// getBackoffDelay returns the current backoff delay, which is the configured
// restart delay on the first restart: an unset key waits the default 5s rather
// than restarting with no delay at all (gt-gqftr).
func (m *DoltServerManager) getBackoffDelay() time.Duration {
	if m.currentDelay <= 0 {
		return m.config.RestartDelay()
	}
	return m.currentDelay
}

// advanceBackoff doubles the current delay up to MaxRestartDelay.
func (m *DoltServerManager) advanceBackoff() {
	baseDelay := m.config.RestartDelay()
	maxDelay := m.config.MaxRestartDelay()

	if m.currentDelay <= 0 {
		m.currentDelay = baseDelay
	}
	m.currentDelay *= 2
	if m.currentDelay > maxDelay {
		m.currentDelay = maxDelay
	}
}

// pruneRestartTimes removes restart timestamps outside the configured window.
func (m *DoltServerManager) pruneRestartTimes(now time.Time) {
	cutoff := now.Add(-m.config.RestartWindow())
	pruned := m.restartTimes[:0]
	for _, t := range m.restartTimes {
		if t.After(cutoff) {
			pruned = append(pruned, t)
		}
	}
	m.restartTimes = pruned
}

// clearHealthyClock ends the healthy interval: what maybeResetBackoff measures
// is continuous healthy time of the current process, not of the town, so an
// unhealthy tick, a stop and a restart each start it over (gt-m7a48).
// Must be called with m.mu held.
func (m *DoltServerManager) clearHealthyClock() {
	m.lastHealthyTime = time.Time{}
}

// maybeResetBackoff resets backoff state if the server has been healthy
// for the configured HealthyResetInterval.
// Must be called with m.mu held.
func (m *DoltServerManager) maybeResetBackoff() {
	now := m.now()
	resetInterval := m.config.HealthyResetInterval()

	if m.lastHealthyTime.IsZero() {
		m.lastHealthyTime = now
		return
	}

	if now.Sub(m.lastHealthyTime) >= resetInterval {
		if m.currentDelay > 0 || len(m.restartTimes) > 0 || m.escalated {
			m.logger("Dolt server healthy for %v, resetting backoff state", resetInterval)
			m.currentDelay = 0
			m.restartTimes = nil
			m.escalated = false
		}
		// Reset the healthy timestamp after a successful reset so the next
		// reset interval is measured from now, not from the original detection.
		m.lastHealthyTime = now
	}
}

// escalateCrashLoop raises the Dolt crash-loop as an escalation bead when the
// server has exceeded its restart cap, indicating a systemic issue. The
// escalation bead is the town's alert record; there is no mail recipient for
// it (gt-rwp7z.6). Runs asynchronously to avoid blocking the mutex.
func (m *DoltServerManager) escalateCrashLoop(restartCount int) {
	if m.escalateFn != nil {
		m.escalateFn(restartCount)
		return
	}
	subject := fmt.Sprintf("ESCALATION: Dolt server crash-looping (%d restarts)", restartCount)
	body := fmt.Sprintf(`The Dolt server has restarted %d times within %v and has been capped.

The daemon will NOT restart it again until the backoff window expires or the issue is resolved.

Possible causes:
- Bad configuration
- Corrupt data directory
- Disk full
- Port conflict

Data dir: %s
Log file: %s
Host: %s:%d

Action needed: Investigate and fix the root cause, then restart the daemon or the Dolt server manually.`,
		restartCount, m.config.RestartWindow(),
		m.config.DataDir, m.config.LogFile,
		m.config.Host, m.config.Port)

	logger := m.logger
	n := m.notify()

	go func() {
		raiseDoltAlert(n, "high", "dolt:crash-loop", subject, body, logger)
	}()
}

// sendCrashAlert raises an escalation bead when the Dolt server is found
// dead. This is for single crash detection — distinct from crash-loop
// escalation. Runs asynchronously to avoid blocking.
func (m *DoltServerManager) sendCrashAlert(deadPID int) {
	if m.crashAlertFn != nil {
		m.crashAlertFn(deadPID)
		return
	}
	subject := "ALERT: Dolt server crashed"
	body := fmt.Sprintf(`The Dolt server (PID %d) was found dead. The daemon is restarting it.

Data dir: %s
Log file: %s
Host: %s:%d

Check the log file for crash details. If crashes recur, the daemon will escalate after %d restarts in %v.`,
		deadPID,
		m.config.DataDir, m.config.LogFile,
		m.config.Host, m.config.Port,
		m.config.MaxRestartsInWindow, m.config.RestartWindow())

	logger := m.logger
	n := m.notify()

	go func() {
		raiseDoltAlert(n, "medium", "dolt:crash", subject, body, logger)
	}()
}

// sendUnhealthyAlert raises an escalation bead when the Dolt server fails
// health checks. The server is running but not responding to queries. Runs
// asynchronously.
func (m *DoltServerManager) sendUnhealthyAlert(healthErr error) {
	if m.unhealthyAlertFn != nil {
		m.unhealthyAlertFn(healthErr)
		return
	}
	subject := "ALERT: Dolt server unhealthy"
	body := fmt.Sprintf(`The Dolt server is running but failing health checks. The daemon is restarting it.

Health check error: %v

Data dir: %s
Log file: %s
Host: %s:%d

This may indicate high load, connection exhaustion, or internal server errors.`,
		healthErr,
		m.config.DataDir, m.config.LogFile,
		m.config.Host, m.config.Port)

	logger := m.logger
	n := m.notify()

	go func() {
		raiseDoltAlert(n, "medium", "dolt:unhealthy", subject, body, logger)
	}()
}

// doltAlertTimeout bounds one Dolt alert escalation send.
const doltAlertTimeout = 30 * time.Second

// raiseDoltAlert files a Dolt alert as an escalation bead under a stable
// fingerprint, so a recurring condition upserts onto the one open escalation
// instead of minting a bead per tick (gt-rwp7z.6).
func raiseDoltAlert(n notify.Notifier, severity, alertKey, subject, body string, logger func(format string, v ...interface{})) {
	// A panic here would end the daemon from its own goroutine; log and drop it (gt-34q8yd).
	defer func() {
		if r := recover(); r != nil {
			logger("Warning: Dolt alert %q panicked; the alert was not raised: %s", alertKey, tierSweepScrubCause(fmt.Sprint(r)))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), doltAlertTimeout)
	defer cancel()
	if err := n.Escalate(ctx, notify.Escalation{
		Severity:    severity,
		Description: subject,
		Reason:      body,
		Source:      "daemon:dolt",
		Fingerprint: alertKey,
	}); err != nil {
		logger("Warning: failed to raise Dolt alert %q: %v", alertKey, err)
	}
}

// unhealthySignalFile returns the path to the DOLT_UNHEALTHY signal file.
// Production (port 3307) uses the canonical name; other ports get a suffix
// so multiple instances don't clobber each other's signal files.
func (m *DoltServerManager) unhealthySignalFile() string {
	if m.config.Port == 3307 {
		return filepath.Join(m.townRoot, "daemon", "DOLT_UNHEALTHY")
	}
	return filepath.Join(m.townRoot, "daemon", fmt.Sprintf("DOLT_UNHEALTHY_%d", m.config.Port))
}

// writeUnhealthySignal writes the DOLT_UNHEALTHY signal file.
// This file signals to agents and tools that the Dolt server is degraded.
// It returns true only for the first write in an active incident. Existing
// signal files are preserved so repeated health ticks do not reset the
// incident timestamp or re-trigger diagnostics.
func (m *DoltServerManager) writeUnhealthySignal(reason, detail string) bool {
	signalFile := m.unhealthySignalFile()
	payload := fmt.Sprintf(`{"reason":%q,"detail":%q,"timestamp":%q}`,
		reason, detail, m.now().UTC().Format(time.RFC3339))
	f, err := os.OpenFile(signalFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if os.IsExist(err) {
		return false
	}
	if err != nil {
		m.logger("Warning: failed to write DOLT_UNHEALTHY signal: %v", err)
		return true
	}
	if _, err := f.WriteString(payload); err != nil {
		_ = f.Close()
		_ = os.Remove(signalFile)
		m.logger("Warning: failed to write DOLT_UNHEALTHY signal: %v", err)
		return true
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(signalFile)
		m.logger("Warning: failed to write DOLT_UNHEALTHY signal: %v", err)
		return true
	}
	return true
}

// clearUnhealthySignal removes the DOLT_UNHEALTHY signal file when the server is healthy.
// Must be called with mu held.
func (m *DoltServerManager) clearUnhealthySignal() {
	_ = os.Remove(m.unhealthySignalFile())
}

// IsDoltUnhealthy checks if the DOLT_UNHEALTHY signal file exists.
// This is a package-level function for use by witness patrols and other consumers.
func IsDoltUnhealthy(townRoot string) bool {
	_, err := os.Stat(filepath.Join(townRoot, "daemon", "DOLT_UNHEALTHY"))
	return err == nil
}

// writeDaemonDoltConfig writes a Dolt config.yaml to configPath using the
// daemon's DoltServerConfig. Unlike CLI flags, config.yaml can set
// read_timeout_millis and write_timeout_millis, which prevents CLOSE_WAIT
// accumulation when clients disconnect without completing their SQL sessions.
// knobs carries the log level and the event scheduler, stats and auto-GC
// switches, resolved by doltserver's one reader of them (gt-y3pgh.2).
func writeDaemonDoltConfig(cfg *DoltServerConfig, configPath string, knobs *doltserver.Config) error {
	hostLine := ""
	if cfg.Host != "" {
		hostLine = fmt.Sprintf("\n  host: %s", cfg.Host)
	}
	eventSchedulerLine := "  event_scheduler: \"OFF\"\n"
	if strings.EqualFold(knobs.EventScheduler, "omit") {
		eventSchedulerLine = ""
	} else if strings.TrimSpace(knobs.EventScheduler) != "" {
		eventSchedulerLine = fmt.Sprintf("  event_scheduler: %q\n", strings.ToUpper(strings.TrimSpace(knobs.EventScheduler)))
	}
	systemVariablesBlock := "\nsystem_variables:\n  dolt_stats_enabled: 0\n"
	if strings.EqualFold(knobs.DoltStatsEnabled, "omit") {
		systemVariablesBlock = ""
	} else if strings.TrimSpace(knobs.DoltStatsEnabled) != "" {
		systemVariablesBlock = fmt.Sprintf("\nsystem_variables:\n  dolt_stats_enabled: %s\n", strings.TrimSpace(knobs.DoltStatsEnabled))
	}
	// Non-blocking storage GC bounds the sql-server's RSS (hq-excy9g); on by
	// default. operational.dolt.auto_gc=off (or false/0/disabled) disables it at
	// the next Dolt restart without a source revert+rebuild — the runtime
	// escape hatch. archive_level 0 matches the maintenance gc's
	// --archive-level=0 (gt-k3u2e).
	autoGcBlock := "  auto_gc_behavior:\n    enable: true\n    archive_level: 0\n"
	if vv := strings.ToLower(strings.TrimSpace(knobs.AutoGC)); vv == "off" || vv == "false" || vv == "0" || vv == "disabled" {
		autoGcBlock = "  auto_gc_behavior:\n    enable: false\n    archive_level: 0\n"
	}
	// operational.dolt.log_level overrides the daemon's own info default, as it
	// already does for the CLI path (gt-gbpvx).
	content := fmt.Sprintf(`# Dolt SQL server configuration — managed by Gas Town daemon
# Do not edit manually; overwritten on each daemon-managed server start.

log_level: %s

listener:
  port: %d%s
  read_timeout_millis: 30000
  write_timeout_millis: 30000
  max_connections: 1000

data_dir: %q

behavior:
  dolt_transaction_commit: false
%s%s%s`,
		knobs.LogLevelOrDefault("info"),
		cfg.Port,
		hostLine,
		cfg.DataDir,
		eventSchedulerLine,
		autoGcBlock,
		systemVariablesBlock,
	)
	return os.WriteFile(configPath, []byte(content), 0600)
}

// Start starts the Dolt SQL server.
func (m *DoltServerManager) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.startLocked()
}

// startLocked starts the Dolt server. Must be called with m.mu held.
func (m *DoltServerManager) startLocked() error {
	// Container mode first: the mode picks the implementation, and startFn
	// replaces only the host one. docker start is idempotent, and
	// internal/doltserver waits, bounded, for the SQL ping (gt-xeb1x).
	if name, err := m.externalContainer(); err != nil {
		return err
	} else if name != "" {
		if _, running := m.isRunning(); running {
			m.logger("Dolt server already running, skipping start")
			return nil
		}
		return m.containerStart(m.townRoot)
	}
	if m.startFn != nil {
		return m.startFn()
	}

	// Re-check if the server is already running to close the TOCTOU window.
	// Another goroutine may have started the server while we were waiting
	// for the mutex (via Start()) or during backoff sleep (via restartWithBackoff()).
	if _, running := m.isRunning(); running {
		m.logger("Dolt server already running, skipping start")
		return nil
	}

	// Ensure data directory exists
	if err := os.MkdirAll(m.config.DataDir, 0755); err != nil {
		return fmt.Errorf("creating data directory: %w", err)
	}

	// Check if dolt is installed
	doltPath, err := exec.LookPath("dolt")
	if err != nil {
		return fmt.Errorf("dolt not found in PATH: %w", err)
	}

	// Write config.yaml with timeouts before starting. CLI flags like --port
	// silently override the config file but cannot set timeout fields, so we
	// use --config instead. This prevents CLOSE_WAIT accumulation that occurs
	// when Dolt uses its 8-hour default read/write timeouts. (gt-ch5)
	configPath := filepath.Join(m.config.DataDir, "config.yaml")
	if err := writeDaemonDoltConfig(m.config, configPath, doltserver.DefaultConfig(m.townRoot)); err != nil {
		m.logger("Warning: failed to write Dolt config.yaml: %v", err)
	}

	// Open log file
	logFile, err := os.OpenFile(m.config.LogFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("opening log file: %w", err)
	}

	// Start dolt sql-server as background process
	cmd := doltserver.NewSQLServerCommand(doltPath, m.config.DataDir, configPath)
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	// Detach from this process group so it survives daemon restart
	setSysProcAttr(cmd)

	if err := cmd.Start(); err != nil {
		if closeErr := logFile.Close(); closeErr != nil {
			m.logger("Warning: failed to close dolt log file: %v", closeErr)
		}
		return fmt.Errorf("starting dolt sql-server: %w", err)
	}

	// Don't wait for it - it's a long-running server. exited closes when the
	// child is reaped, so startup can tell "still binding" from "died".
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
		if closeErr := logFile.Close(); closeErr != nil {
			m.logger("Warning: failed to close dolt log file: %v", closeErr)
		}
	}()

	m.process = cmd.Process
	m.startedAt = time.Now()

	// Write PID file with nonce for ownership verification
	if _, err := writePIDFile(m.pidFile(), cmd.Process.Pid); err != nil {
		m.logger("Warning: failed to write PID file: %v", err)
	}

	m.logger("Started Dolt SQL server (PID %d) on %s:%d", cmd.Process.Pid, m.config.Host, m.config.Port)

	// Wait a moment for server to initialize. A dolt that cannot bind exits
	// here, so wake early on exit instead of sleeping through it.
	select {
	case <-exited:
	case <-time.After(500 * time.Millisecond):
	}

	// The port probe below cannot tell our server from a foreign process
	// holding the port (gt-4cu7u), so establish that the process we started
	// is the one that owns it before trusting the probe.
	if err := m.verifyStartedLocked(cmd.Process, exited); err != nil {
		return err
	}

	// Verify it started successfully
	if err := m.checkHealthLocked(); err != nil {
		m.logger("Warning: Dolt server may not be healthy: %v", err)
	}

	return nil
}

// portListenerPID returns the PID listening on port, or 0 when the port is
// free or the listener cannot be identified: portListenerFn's answer when a
// test set one, else doltserver's.
func (m *DoltServerManager) portListenerPID(port int) int {
	if m.portListenerFn != nil {
		return m.portListenerFn(port)
	}
	pid, _ := doltserver.PortHolder(port)
	return pid
}

// verifyStartedLocked confirms the dolt process startLocked just spawned is
// still alive and is not displaced by a different listener on the configured
// port. Either failure means the start did not take: a foreign holder (e.g.
// Docker) makes dolt fail to bind, yet answers the health probe. On failure
// it drops the tracked process and pid file (both name a server that does not
// exist) and returns an error so restartWithBackoff counts the attempt.
// An unidentifiable listener passes: the check fails only on proof.
// Must be called with m.mu held.
func (m *DoltServerManager) verifyStartedLocked(proc *os.Process, exited <-chan struct{}) error {
	var failure error
	select {
	case <-exited:
		failure = fmt.Errorf("dolt sql-server (PID %d) exited during startup; port %d is likely held by another process",
			proc.Pid, m.config.Port)
	default:
		if holder := m.portListenerPID(m.config.Port); holder > 0 && holder != proc.Pid {
			// os.Process refuses to signal a reaped child, so PID reuse is no risk.
			_ = sendKillSignal(proc)
			failure = fmt.Errorf("port %d is held by PID %d, not the dolt sql-server we started (PID %d)",
				m.config.Port, holder, proc.Pid)
		}
	}
	if failure == nil {
		return nil
	}
	m.process = nil
	_ = os.Remove(m.pidFile())
	return failure
}

// Stop stops the Dolt SQL server and keeps it stopped: later EnsureRunning
// calls start nothing (see stopRequested), so a worker racing the shutdown
// cannot leave a server behind that outlives the daemon (gt-govth).
func (m *DoltServerManager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopRequested = true
	if name, err := m.externalContainer(); err != nil {
		return err
	} else if name != "" {
		// docker stop is the container path's whole stop: no pid, no signal.
		return m.containerStop(m.townRoot)
	}
	m.stopLocked()
	return nil
}

// stopLocked stops the Dolt server. Must be called with m.mu held.
func (m *DoltServerManager) stopLocked() {
	m.clearHealthyClock()
	// Container mode first: the mode picks the implementation, and stopFn
	// replaces only the host one. The restart path reaches here without
	// EnsureRunning's check, so the setting is read again (gt-xeb1x).
	if name, err := m.externalContainer(); err != nil {
		m.logger("Not stopping the Dolt container: %v", err)
		return
	} else if name != "" {
		if err := m.containerStop(m.townRoot); err != nil {
			m.logger("Warning: could not stop Dolt container %q: %v", name, err)
		}
		return
	}
	if m.stopFn != nil {
		m.stopFn()
		return
	}
	pid, running := m.isRunning()
	if !running {
		return
	}

	// isRunning trusts the pid file plus "something answers on the port" —
	// neither says what the PID is. Prove it is a dolt sql-server before
	// signaling it (gt-p7zy0), and that it serves THIS town: a reused PID
	// can be another town's dolt (gt-l9s6f).
	if err := m.verifyDoltSQLServer(pid); err != nil {
		m.logger("Not stopping PID %d: %v", pid, err)
		m.process = nil
		// A pid file naming a process that is provably not this town's dolt
		// is stale by definition; left in place it makes every tick see a
		// "running" server it can never stop. Keep it when ps could not read
		// the argv or nothing shows whose server it is.
		if doltserver.IsStalePIDFileErr(err) {
			_ = os.Remove(m.pidFile())
		}
		return
	}

	m.logger("Stopping Dolt SQL server (PID %d)...", pid)

	process, err := os.FindProcess(pid)
	if err != nil {
		return // Already gone
	}

	// Send termination signal for graceful shutdown
	if err := sendTermSignal(process); err != nil {
		m.logger("Warning: failed to send termination signal: %v", err)
	}

	// Wait for graceful shutdown, polling through the whole budget: a server
	// that exits at 8s ends the wait at 8s. A poller that gave up early would
	// leave the select below waiting out the full budget, with m.mu held, for
	// a process that was already gone.
	alive := isProcessAlive
	if m.processAliveFn != nil {
		alive = m.processAliveFn
	}
	done := make(chan struct{})
	quit := make(chan struct{})
	defer close(quit)
	go func() {
		for waited := time.Duration(0); waited < doltServerStopBudget; waited += doltServerStopPoll {
			if !alive(process) {
				close(done)
				return
			}
			select {
			case <-quit:
				return
			default:
			}
			m.clk().Sleep(doltServerStopPoll)
		}
	}()

	select {
	case <-done:
		m.logger("Dolt SQL server stopped gracefully")
	case <-m.clk().After(doltServerStopBudget):
		// Force kill — this budget allows Dolt to flush its append-only journal
		// under load. A SIGKILL mid-journal-write causes corruption requiring
		// dolt fsck to recover.
		m.logger("Dolt SQL server did not stop gracefully after %s, forcing termination", doltServerStopBudget)
		// Re-verify: the PID may have exited and been reused during the wait.
		if err := m.verifyDoltSQLServer(pid); err != nil {
			m.logger("Not force-killing PID %d: %v", pid, err)
		} else {
			_ = sendKillSignal(process)
		}
	}

	// Clean up
	_ = os.Remove(m.pidFile())
	m.process = nil
}

// checkHealth checks if the Dolt server is healthy (can accept connections).
func (m *DoltServerManager) checkHealth() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.checkHealthLocked()
}

// checkHealthLocked checks health. Must be called with m.mu held.
// Performs a connectivity check (SELECT active_branch()) with latency measurement, and logs
// warnings for degraded resource conditions (high latency, high connection count,
// disk usage). Returns an error only if the server is unreachable.
// Warnings are collected in m.lastWarnings, which the daemon reports as a
// failed doctor_dog cycle (reportDoltWarnings).
func (m *DoltServerManager) checkHealthLocked() error {
	m.lastWarnings = nil // Reset warnings each check cycle.

	if m.healthCheckFn != nil {
		return m.healthCheckFn()
	}
	// 1. Connectivity + latency: time a SELECT active_branch()
	// Per Tim Sehn (Dolt CEO): active_branch() is a lightweight probe that
	// won't block behind queued queries, unlike SELECT 1 which goes through
	// the full query executor.
	ctx, cancel := context.WithTimeout(context.Background(), doltCmdTimeout)
	defer cancel()

	start := time.Now()
	cmd := m.buildDoltSQLCmd(ctx, "-q", "SELECT active_branch()")

	if _, stderr, err := runWith(m.execCmd, cmd); err != nil {
		return fmt.Errorf("health check failed: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}

	latency := time.Since(start)
	if latency > 1*time.Second {
		w := fmt.Sprintf("Dolt health check latency %v exceeds 1s threshold — server may be under stress", latency.Round(time.Millisecond))
		m.lastWarnings = append(m.lastWarnings, w)
		m.logger("Warning: %s", w)
	}

	// 2. Connection count (best-effort, non-fatal)
	if w := m.checkConnectionCount(); w != "" {
		m.lastWarnings = append(m.lastWarnings, w)
		m.logger("Warning: %s", w)
	}

	// 3. Disk space (best-effort, non-fatal)
	if w := m.checkDiskUsage(); w != "" {
		m.lastWarnings = append(m.lastWarnings, w)
		m.logger("Warning: %s", w)
	}

	// 4. Database count (best-effort, non-fatal) — orphan detection
	if w := m.checkDatabaseCount(); w != "" {
		m.lastWarnings = append(m.lastWarnings, w)
		m.logger("Warning: %s", w)
	}

	// 5. Backup freshness (best-effort, non-fatal)
	for _, w := range m.checkBackupFreshness() {
		m.lastWarnings = append(m.lastWarnings, w)
		m.logger("Warning: %s", w)
	}

	return nil
}

// LastWarnings returns warnings from the most recent health check.
// The daemon reports them, throttled, as a failed doctor_dog cycle.
func (m *DoltServerManager) LastWarnings() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastWarnings
}

// checkConnectionCount queries the connection count and returns a warning if approaching the limit.
// Non-fatal: failures return empty string.
func (m *DoltServerManager) checkConnectionCount() string {
	ctx, cancel := context.WithTimeout(context.Background(), doltCmdTimeout)
	defer cancel()
	cmd := m.buildDoltSQLCmd(ctx,
		"-r", "csv",
		"-q", "SELECT COUNT(*) AS cnt FROM information_schema.PROCESSLIST",
	)

	output, _, err := runWith(m.execCmd, cmd)
	if err != nil {
		return "" // non-fatal
	}

	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) < 2 {
		return ""
	}
	count, err := strconv.Atoi(strings.TrimSpace(lines[len(lines)-1]))
	if err != nil {
		return ""
	}

	// Use the doltserver package default (50) as a reasonable cap reference
	maxConn := 50
	threshold := (maxConn * 80) / 100
	if count >= threshold {
		return fmt.Sprintf("Dolt connection count %d is at %d%% of max %d — approaching limit",
			count, (count*100)/maxConn, maxConn)
	}
	return ""
}

// checkDiskUsage checks disk usage of the data directory and returns a warning
// if it exceeds 1 GB. Non-fatal: failures return empty string.
func (m *DoltServerManager) checkDiskUsage() string {
	dataDir := m.config.DataDir
	if dataDir == "" {
		return ""
	}

	var total int64
	_ = filepath.Walk(dataDir, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if !info.IsDir() {
			total += info.Size()
		}
		return nil
	})

	const gb = 1024 * 1024 * 1024
	if total > gb {
		return fmt.Sprintf("Dolt data directory %s is %.1f GB", dataDir, float64(total)/float64(gb))
	}
	return ""
}

// checkDatabaseCount queries the database list and returns a warning if the count exceeds
// what's expected based on the data directory contents. Non-fatal: failures return empty string.
// The expected count is derived from subdirectories in the data dir (each is a registered DB).
func (m *DoltServerManager) checkDatabaseCount() string {
	databases, err := m.getDatabases()
	if err != nil {
		return "" // non-fatal
	}

	// Derive expected count from data directory — each subdirectory is a database.
	// This adapts automatically as users add/remove rigs.
	expected := m.countDataDirDatabases()
	if expected == 0 {
		expected = 6 // Fallback if data dir can't be read
	}

	// Allow a small buffer (3) above expected for transient states.
	threshold := expected + 3
	if len(databases) > threshold {
		return fmt.Sprintf("%d databases detected (expected ~%d, threshold %d) — possible orphan/test database accumulation: %v",
			len(databases), expected, threshold, databases)
	}
	return ""
}

// countDataDirDatabases counts subdirectories in the Dolt data directory.
// Each subdirectory corresponds to a registered database.
func (m *DoltServerManager) countDataDirDatabases() int {
	dataDir := m.config.DataDir
	if dataDir == "" {
		return 0
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return 0
	}
	count := 0
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			count++
		}
	}
	return count
}

// checkBackupFreshness warns when the newest nightly backup
// (scheduled_maintenance, gt-8z769.5) is older than doltbackup.StaleAfter.
// No backup root, or no backup yet, is no warning: the first night has not
// run. Non-fatal: failures return nil.
func (m *DoltServerManager) checkBackupFreshness() []string {
	if m.backupRoot == "" {
		return nil
	}
	b, ok, err := doltbackup.Newest(m.backupRoot)
	if err != nil || !ok {
		return nil
	}
	if age := b.Age(time.Now()); age > doltbackup.StaleAfter {
		return []string{fmt.Sprintf("newest Dolt backup %s is %.0f hours old (threshold %.0fh) — the nightly backup in scheduled_maintenance may be failing",
			b.Path, age.Hours(), doltbackup.StaleAfter.Hours())}
	}
	return nil
}

// checkWriteHealthLocked probes the Dolt server's write capability by attempting
// a test write operation. If the server is in read-only mode (e.g., from concurrent
// write contention on the manifest), the write probe will fail with a characteristic
// error. Returns an error only if the server is confirmed read-only.
// Must be called with m.mu held.
func (m *DoltServerManager) checkWriteHealthLocked() error {
	if m.writeProbeCheckFn != nil {
		return m.writeProbeCheckFn()
	}

	// Get a database to test writes against
	databases, err := m.getDatabases()
	if err != nil || len(databases) == 0 {
		return nil // Skip write probe if no databases available
	}

	db := databases[0]

	ctx, cancel := context.WithTimeout(context.Background(), doltCmdTimeout)
	defer cancel()

	// Attempt a write operation to detect read-only mode.
	// CREATE TABLE IF NOT EXISTS is idempotent (safe if table lingers from previous probe).
	// REPLACE INTO always writes a row, testing the storage layer even if the table existed.
	// DROP TABLE IF EXISTS cleans up.
	// If ANY statement triggers "database is read only", the command fails and we detect it.
	query := fmt.Sprintf(
		"USE `%s`; CREATE TABLE IF NOT EXISTS `__gt_health_probe` (v INT PRIMARY KEY); REPLACE INTO `__gt_health_probe` VALUES (1); DROP TABLE IF EXISTS `__gt_health_probe`",
		db,
	)
	cmd := m.buildDoltSQLCmd(ctx, "-q", query)

	output, err := combinedOutputWith(m.execCmd, cmd)
	if err != nil {
		errMsg := strings.TrimSpace(string(output))
		if isReadOnlyError(errMsg) {
			return fmt.Errorf("dolt server is in read-only mode: %s", errMsg)
		}
		// Non-read-only failures: log warning but don't fail health check.
		// These could be transient issues (timeout, lock contention) that
		// don't indicate a persistent read-only state.
		m.logger("Warning: Dolt write probe failed (non-read-only): %v (%s)", err, errMsg)
	}

	return nil
}

// checkDatabaseIdentityLocked verifies the running Dolt server is serving the
// correct databases from the expected data directory. Detects "imposter" servers
// where another process (e.g., bd's embedded Dolt) hijacked the port.
// Must be called with m.mu held.
func (m *DoltServerManager) checkDatabaseIdentityLocked() error {
	if m.identityCheckFn != nil {
		return m.identityCheckFn()
	}

	// Use the doltserver package's verification which checks --data-dir
	// on the process command line and falls back to database comparison.
	identity := doltserver.VerifyServerDataDir(m.townRoot)
	switch {
	case identity.IsFail():
		return fmt.Errorf("server is an imposter (wrong data directory): %w", identity.Err())
	case identity.IsUnknown() && errors.Is(identity.Err(), doltserver.ErrExpectedDatabasesUnreadable):
		// A restart cannot fix an unreadable data directory, so the identity
		// check does not fail on it; the expected-databases check below cannot
		// run either, so say so and stop here.
		m.logger("Dolt identity check skipped: %v", identity.Err())
		return nil
	case identity.IsUnknown():
		return fmt.Errorf("server identity verification failed: %w", identity.Err())
	}

	// Additional check: verify expected databases have data.
	// If the server is serving from the right dir but databases are empty,
	// something else is wrong.
	expectedDBs, fsErr := doltserver.ListDatabases(m.townRoot)
	if fsErr != nil || len(expectedDBs) == 0 {
		return nil // Can't verify further without expected databases
	}

	// Spot-check one database: query for issues or wisps table existence.
	// Agent beads may be in the wisps table after migration, so check both.
	db := expectedDBs[0]
	ctx, cancel := context.WithTimeout(context.Background(), doltCmdTimeout)
	defer cancel()

	// Try issues table first
	issueCount := -1
	query, err := beadsql.TableRowCount(db, "issues").Inline()
	if err != nil {
		return nil // not a name the spot check can read
	}
	cmd := m.buildDoltSQLCmd(ctx, "-r", "csv", "-q", query)
	if output, _, queryErr := runWith(m.execCmd, cmd); queryErr == nil {
		lines := strings.Split(strings.TrimSpace(string(output)), "\n")
		if len(lines) >= 2 {
			if c, err := strconv.Atoi(strings.TrimSpace(lines[len(lines)-1])); err == nil {
				issueCount = c
			}
		}
	}

	// Also try wisps table (may not exist yet)
	wispCount := -1
	wispCtx, wispCancel := context.WithTimeout(context.Background(), doltCmdTimeout)
	defer wispCancel()
	wispQuery, err := beadsql.TableRowCount(db, "wisps").Inline()
	if err != nil {
		return nil
	}
	wispCmd := m.buildDoltSQLCmd(wispCtx, "-r", "csv", "-q", wispQuery)
	if wispOutput, _, wispErr := runWith(m.execCmd, wispCmd); wispErr == nil {
		wispLines := strings.Split(strings.TrimSpace(string(wispOutput)), "\n")
		if len(wispLines) >= 2 {
			if c, err := strconv.Atoi(strings.TrimSpace(wispLines[len(wispLines)-1])); err == nil {
				wispCount = c
			}
		}
	}

	// If neither table exists, that's OK (not all DBs have beads)
	if issueCount < 0 && wispCount < 0 {
		return nil
	}

	// Total across both tables
	totalCount := 0
	if issueCount > 0 {
		totalCount += issueCount
	}
	if wispCount > 0 {
		totalCount += wispCount
	}

	// If we know the filesystem has data but the server returns 0 rows
	// across both tables, this is suspicious.
	if totalCount == 0 {
		dbDir := doltserver.RigDatabaseDir(m.townRoot, db)
		commitDir := filepath.Join(dbDir, ".dolt", "noms")
		if info, err := os.Stat(commitDir); err == nil && info.IsDir() {
			var totalSize int64
			_ = filepath.Walk(dbDir, func(_ string, info os.FileInfo, err error) error {
				if err == nil && !info.IsDir() {
					totalSize += info.Size()
				}
				return nil
			})
			if totalSize > 1024*1024 { // > 1MB
				return fmt.Errorf("database %q has %s on disk but 0 rows in server (issues+wisps) — possible imposter",
					db, formatDiskSize(totalSize))
			}
		}
	}

	return nil
}

// formatDiskSize returns a human-readable size string.
func formatDiskSize(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

// getDatabases returns the list of databases. Uses the test hook if set.
func (m *DoltServerManager) getDatabases() ([]string, error) {
	if m.listDatabasesFn != nil {
		return m.listDatabasesFn()
	}
	return m.listDatabases()
}

// isReadOnlyError checks if an error message indicates a Dolt read-only state.
func isReadOnlyError(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "read only") ||
		strings.Contains(lower, "read-only") ||
		strings.Contains(lower, "readonly")
}

// sendReadOnlyAlert sends an alert when the Dolt server enters read-only mode.
// This is distinct from unhealthy alerts — the server is running and responding
// to reads, but cannot accept writes. Runs asynchronously.
func (m *DoltServerManager) sendReadOnlyAlert(readOnlyErr error) {
	if m.readOnlyAlertFn != nil {
		m.readOnlyAlertFn(readOnlyErr)
		return
	}
	subject := "ALERT: Dolt server entered READ-ONLY mode"
	body := fmt.Sprintf(`The Dolt server is running but has entered read-only mode.
All write operations (beads create, update, close) will fail until the server is restarted.

The daemon is restarting the server automatically.

Error: %v

Data dir: %s
Log file: %s
Host: %s:%d

This typically occurs under heavy concurrent write load when multiple agents
contend for the storage manifest. If it recurs frequently, consider reducing
concurrent polecat count or staggering write-heavy operations.`,
		readOnlyErr,
		m.config.DataDir, m.config.LogFile,
		m.config.Host, m.config.Port)

	logger := m.logger
	n := m.notify()

	go func() {
		raiseDoltAlert(n, "medium", "dolt:read-only", subject, body, logger)
	}()
}

// getDoltVersion returns the Dolt server version.
func (m *DoltServerManager) getDoltVersion() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), doltCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "dolt", "version")
	setSysProcAttr(cmd)
	output, _, err := runWith(m.execCmd, cmd)
	if err != nil {
		return "", err
	}

	// Parse "dolt version X.Y.Z"
	line := strings.TrimSpace(string(output))
	parts := strings.Fields(line)
	if len(parts) >= 3 {
		return parts[2], nil
	}
	return line, nil
}

// listDatabases returns the list of databases in the Dolt server.
// Delegates to doltserver.ListDatabases which caches results and deduplicates
// concurrent queries to avoid the thundering herd problem (GH#2180).
func (m *DoltServerManager) listDatabases() ([]string, error) {
	return doltserver.ListDatabases(m.townRoot)
}
