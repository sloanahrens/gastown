// Package doltserver manages the Dolt SQL server for Gas Town.
//
// The Dolt server provides multi-client access to beads databases,
// avoiding the single-writer limitation of embedded Dolt mode.
//
// Server configuration:
//   - Port: 3307 (avoids conflict with MySQL on 3306)
//   - User: root (default Dolt user, no password for localhost)
//   - Data directory: ~/gt/.dolt-data/ (contains all rig databases)
//
// Each rig (hq, gastown, beads) has its own database subdirectory:
//
//	~/gt/.dolt-data/
//	├── hq/        # Town beads (hq-*)
//	├── gastown/   # Gastown rig (gt-*)
//	├── beads/     # Beads rig (bd-*)
//	└── ...        # Other rigs
//
// Usage:
//
//	gt dolt start           # Start the server
//	gt dolt stop            # Stop the server
//	gt dolt status          # Check server status
//	gt dolt logs            # View server logs
//	gt dolt sql             # Open SQL shell
//	gt dolt init-rig <name> # Initialize a new rig database
package doltserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"

	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/gofrs/flock"
	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/beads"
	configpkg "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/doltcred"
	"github.com/steveyegge/gastown/internal/doltpause"
	"github.com/steveyegge/gastown/internal/guard"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/townconfig"
	"github.com/steveyegge/gastown/internal/util"
)

// EnsureDoltIdentity configures dolt global identity (user.name, user.email)
// if not already set. Copies values from git config as a sensible default.
// dolt init requires an identity. InitRig calls this itself before it makes
// the rig directory, so a rig add does not depend on gt install having run it.
// gt install's preflight also calls it, and it must run before Start.
func (h *host) EnsureDoltIdentity() error {
	// Check each field independently to avoid creating duplicates with --add.
	// Distinguish "key not found" (exit code 1, empty output) from dolt crashes.
	needName, err := h.doltConfigMissing("user.name")
	if err != nil {
		return fmt.Errorf("probing dolt user.name: %w", err)
	}
	needEmail, err := h.doltConfigMissing("user.email")
	if err != nil {
		return fmt.Errorf("probing dolt user.email: %w", err)
	}

	if !needName && !needEmail {
		return nil // already configured
	}

	// Copy missing fields from git global config.
	// We read --global only (not repo-local) to avoid silently persisting
	// a repo-scoped override into dolt's permanent global config.
	if needName {
		nameCmd := exec.Command("git", "config", "--global", "user.name")
		setProcessGroup(nameCmd)
		gitName, err := h.exec(nameCmd)
		if err != nil || len(bytes.TrimSpace(gitName)) == 0 {
			return fmt.Errorf("dolt identity not configured and git user.name not available; run: dolt config --global --add user.name \"Your Name\"")
		}
		if err := h.setDoltGlobalConfig("user.name", strings.TrimSpace(string(gitName))); err != nil {
			return fmt.Errorf("failed to set dolt user.name: %w", err)
		}
	}

	if needEmail {
		emailCmd := exec.Command("git", "config", "--global", "user.email")
		setProcessGroup(emailCmd)
		gitEmail, err := h.exec(emailCmd)
		if err != nil || len(bytes.TrimSpace(gitEmail)) == 0 {
			return fmt.Errorf("dolt identity not configured and git user.email not available; run: dolt config --global --add user.email \"you@example.com\"")
		}
		if err := h.setDoltGlobalConfig("user.email", strings.TrimSpace(string(gitEmail))); err != nil {
			return fmt.Errorf("failed to set dolt user.email: %w", err)
		}
	}

	return nil
}

// EnsureDoltIdentity is (*host).EnsureDoltIdentity on the real machine.
func EnsureDoltIdentity() error {
	return std.EnsureDoltIdentity()
}

// doltConfigMissing checks whether a dolt global config key is unset.
// Returns (true, nil) for missing keys, (false, nil) for present keys,
// and (false, error) when dolt itself fails unexpectedly.
func (h *host) doltConfigMissing(key string) (bool, error) {
	cmd := exec.Command("dolt", "config", "--global", "--get", key)
	setProcessGroup(cmd)
	out, err := h.exec(cmd)
	if err == nil {
		// Command succeeded — key exists if output is non-empty
		return len(bytes.TrimSpace(out)) == 0, nil
	}
	// dolt config --get exits 1 for missing keys with no stderr.
	// Any other failure (crash, permission error) is unexpected.
	if exitCode(err) == 1 {
		return true, nil // key not found — expected
	}
	return false, fmt.Errorf("dolt config --global --get %s: %w", key, err)
}

// setDoltGlobalConfig idempotently sets a dolt global config key.
// Uses --unset then --add to avoid duplicate entries from repeated calls.
func (h *host) setDoltGlobalConfig(key, value string) error {
	// Remove existing value (ignore error — key may not exist yet)
	unsetCmd := exec.Command("dolt", "config", "--global", "--unset", key)
	setProcessGroup(unsetCmd)
	_, _ = h.exec(unsetCmd)
	addCmd := exec.Command("dolt", "config", "--global", "--add", key, value)
	setProcessGroup(addCmd)
	_, err := h.exec(addCmd)
	return err
}

// Default configuration
const (
	DefaultPort = 3307
	DefaultUser = "root" // Default Dolt user (no password for local access)

	// unreadableCredentialUser is the reserved user UserDSN names when the town's
	// credential file cannot be read: no server has it, so a caller that never
	// checks CredentialError fails to connect instead of connecting as root.
	unreadableCredentialUser = "credential-unreadable" //nolint:gosec // G101: a reserved sentinel user name, not a credential
	DefaultMaxConnections    = 1000                    // Dolt default; no reason to limit below (Tim Sehn confirmed 1k is fine)

	defaultDoltSQLServerGoMemLimit = "16GiB"
	defaultDoltSQLServerGOGC       = "50"

	// DefaultReadTimeoutMs is the server-side timeout for reading a complete request from a client.
	// Controls how long Dolt waits for a client to send a query on an idle connection.
	// Prevents CLOSE_WAIT accumulation from abandoned connections: when a client times out
	// and closes its end, Dolt will detect the dead connection within this window.
	// 5 minutes matches the compactor GC timeout (compactorGCTimeout) so GC ops complete
	// before the connection is considered stale.
	DefaultReadTimeoutMs = 5 * 60 * 1000 // 5 minutes in milliseconds

	// DefaultWriteTimeoutMs is the server-side timeout for writing a response back to a client.
	// When a client closes its TCP connection while a query is running (e.g. compactor GC),
	// Dolt detects the dead connection within this timeout rather than holding CLOSE_WAIT
	// for Dolt's default 8 hours. Set to match compactor GC timeout.
	DefaultWriteTimeoutMs = 5 * 60 * 1000 // 5 minutes in milliseconds

	// DefaultWaitTimeoutSec is how long Dolt keeps an idle session alive before
	// closing it. Dolt's MySQL-compat default is 28800s (8 hours). Under Gas
	// Town load (mayor + deacon + witness + refinery + N polecats, each polling
	// through short-lived `bd` processes), those processes leak connections
	// faster than the
	// default timeout reclaims them, leading to a death spiral at the 1000-
	// connection cap. 30s is aggressive but matches the documented workaround
	// in gh-3623 and is far longer than any healthy bd query takes.
	// Override with operational.dolt.wait_timeout.
	DefaultWaitTimeoutSec = 30

	// DefaultTimeZone is the MySQL `time_zone` server variable, set after
	// startup. UTC keeps server-side `NOW()`/`CURRENT_TIMESTAMP` consistent
	// with Go-side `h.clockNow().UTC()` writes. Without this, columns populated
	// by SQL (e.g. `closed_at = NOW()` in reaper.go) and columns populated
	// by Go drivers disagree by the host TZ offset, breaking age comparisons
	// in ad-hoc queries. The reaper itself binds Go-side UTC values so its
	// math is unaffected, but humans triaging via `dolt sql` get misled.
	// See hq-57jr8.
	// Override with operational.dolt.time_zone; set to empty to skip the override.
	DefaultTimeZone = "+00:00"

	// doltAutoGCArchiveLevel is the auto_gc_behavior archive_level written in both
	// branches of the managed config. 0 is Dolt's legacy chunk format; archive level
	// 1 applies zStandard dictionary compression during gc. Measured on a restored
	// gt backup (1.65 GB, 29,957 commits) with Dolt 2.3.2 (gt-hs4j3): a gc at
	// level 1 peaked at 19.0 GiB (22.6 GiB with --full), the same gc at level 0
	// peaked at 7.7 GiB (7.1 GiB with --full), both in 22 to 25 seconds, and the
	// old generation at level 0 is about 30% larger (1.18 GB against 0.90 GB).
	doltAutoGCArchiveLevel = 0
)

// metadataMu provides per-path mutexes for EnsureMetadata goroutine synchronization.
// flock is inter-process only and cannot reliably synchronize goroutines within the
// same process (the same process may acquire the same flock twice without blocking).
var metadataMu sync.Map // map[string]*sync.Mutex

// getMetadataMu returns a mutex for the given metadata file path, creating one if needed.
func getMetadataMu(path string) *sync.Mutex {
	mu, _ := metadataMu.LoadOrStore(path, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// Config holds Dolt server configuration.
type Config struct {
	// TownRoot is the Gas Town workspace root.
	TownRoot string

	// Host is the Dolt server hostname or IP.
	// Empty means localhost (backward-compatible default).
	Host string

	// Port is the MySQL protocol port.
	Port int

	// User is the MySQL user name.
	User string

	// Password is the MySQL password, resolved from the town's
	// operational.dolt.password reference (gt-y3pgh.2.4).
	// Empty means no password (backward-compatible default for local access).
	Password string

	// DataDir is the root directory containing all rig databases.
	// Each subdirectory is a separate database that will be served.
	DataDir string

	// LogFile is the path to the server log file.
	LogFile string

	// PidFile is the path to the PID file.
	PidFile string

	// MaxConnections is the maximum number of simultaneous connections the server will accept.
	// Set to 0 to use the Dolt default (1000). Gas Town defaults to 50 to prevent
	// connection storms during mass polecat slings.
	MaxConnections int

	// ReadTimeoutMs is the server-side read timeout in milliseconds.
	// Controls how long Dolt waits for a client to send a request on an idle connection.
	// Prevents abandoned connections from staying in CLOSE_WAIT indefinitely.
	// Set to 0 to use Dolt's default (28800000 = 8 hours — strongly discouraged).
	ReadTimeoutMs int

	// WriteTimeoutMs is the server-side write timeout in milliseconds.
	// Controls how long Dolt waits to write response data back to a client.
	// When a client closes its TCP connection while a query is running, Dolt
	// detects the dead connection within WriteTimeoutMs instead of holding it
	// open for up to 8 hours (Dolt default).
	// Must be >= the longest expected query (e.g., compactor GC at 5 minutes).
	// Set to 0 to use Dolt's default (28800000 = 8 hours — strongly discouraged).
	WriteTimeoutMs int

	// WaitTimeoutSec is the idle-session timeout (MySQL `wait_timeout` server
	// variable) in seconds. Set after the server is reachable via
	// `SET GLOBAL wait_timeout = N`. See gh-3623.
	// Set to 0 to skip the override and let Dolt use its 8-hour default.
	WaitTimeoutSec int

	// TimeZone is the MySQL `time_zone` server variable, set via
	// `SET GLOBAL time_zone = '...'` after the server is reachable. Empty
	// string skips the override and lets Dolt inherit the host TZ.
	// See hq-57jr8 and DefaultTimeZone.
	TimeZone string

	// LogLevel is the Dolt server log level (trace, debug, info, warning, error, fatal).
	// Default is "warning" to suppress connection open/close noise. Set
	// operational.dolt.log_level to info (or debug) for diagnostics.
	// LogLevelOrDefault reads it when the setting supplied it.
	LogLevel string

	// logLevelSet records that operational.dolt.log_level supplied LogLevel,
	// rather than LogLevel holding the "warning" default above. The
	// daemon-managed server writes its own default of info, so it must tell an
	// unset key from one set to the CLI default (gt-gbpvx). Only a level
	// LogLevelSetting accepted reaches this assignment (gt-it0zt).
	logLevelSet bool

	// EventScheduler controls Dolt's MySQL event scheduler in managed config.
	// Default is OFF for Gas Town: background SQL events are not part of normal
	// beads operation and add hidden work during outage recovery.
	EventScheduler string

	// DoltStatsEnabled controls the dolt_stats_enabled system variable in managed
	// config. Default is "0" to avoid background stats workers during high-churn
	// agent workloads. Set to "omit" to leave the variable out of config.yaml.
	DoltStatsEnabled string

	// AutoGC controls Dolt's non-blocking storage GC (auto_gc_behavior) in managed
	// config. Default "on" keeps the sql-server's RSS bounded (hq-excy9g). Set to
	// "off" (or false/0/disabled), typically via operational.dolt.auto_gc, to
	// disable it without a source revert+rebuild — a runtime escape hatch.
	AutoGC string

	// ExternalContainer is the Docker container that runs this town's Dolt
	// server (town.json dolt.external_container), "" when gt manages a host
	// process. Set, the server is somebody else's process: gt starts and stops
	// the container with docker and reads its health from a SQL ping, and no
	// path writes a pid file, spawns dolt sql-server or signals a pid
	// (gt-xeb1x). Read it through ExternalContainerSetting, which carries a
	// setting that would not parse.
	ExternalContainer string

	// externalContainerErr is the parse failure of a set but unusable
	// dolt.external_container; ExternalContainer stays empty in that case.
	externalContainerErr error

	// credential is the credential the town's settings/dolt-credentials file
	// holds, read only for a town whose operational.dolt sets neither user nor
	// password. The password stays a Secret here: UserDSN reveals it at the
	// point of use, and nothing prints it.
	credential doltcred.Credential

	// credentialErr is why that file could not be read, carried so a caller
	// refuses instead of connecting as the default user with no password.
	credentialErr error

	// lookupHost resolves Host for IsRemote; nil is net.LookupHost.
	lookupHost func(string) ([]string, error)
}

// ExternalContainerSetting returns the Docker container this town's Dolt runs
// in, "" when gt manages a host process. A set but unusable
// dolt.external_container is an error: a caller must never read it as unset and
// fall back to spawning or signaling a host process.
func (c *Config) ExternalContainerSetting() (string, error) {
	if c == nil {
		return "", nil
	}
	if c.externalContainerErr != nil {
		return "", c.externalContainerErr
	}
	return c.ExternalContainer, nil
}

// CredentialError returns the failure reading the town's Dolt credential file,
// or nil when no file was read or it read cleanly. A caller that builds a DSN
// from UserDSN must refuse on it: a credential file the town cannot read must
// never leave the client connecting as the default user with no password.
func (c *Config) CredentialError() error {
	if c == nil {
		return nil
	}
	return c.credentialErr
}

// ErrNoEndpoint: the town names no Dolt endpoint, neither in mayor/town.json
// nor in a managed .dolt-data/config.yaml.
var ErrNoEndpoint = errors.New("town has no Dolt endpoint: mayor/town.json has no \"dolt\" port and .dolt-data/config.yaml is absent; set one with: gt config set dolt.port <port>")

// DefaultConfig returns the town's Dolt server configuration.
//
// Host and Port are the town's endpoint (config.ResolveDoltEndpoint); Port
// is 0 when the town has none.
//
// The server tunables (user, log level, idle-session timeout, time zone,
// event scheduler, stats, auto-GC) and the password are settings facts read
// from the town's operational.dolt config (gt-y3pgh.2.3, .2.4). The password
// is a ${VAR} reference into settings/daemon.env, never an environment
// variable of this process (config.ResolveDoltPassword). A town that sets
// neither user nor password may hold both in the settings directory's
// credential file instead; UserDSN carries them and CredentialError reports a
// file that cannot be read.
func (h *host) DefaultConfig(townRoot string) *Config {
	daemonDir := filepath.Join(townRoot, "daemon")
	config := &Config{
		TownRoot:         townRoot,
		User:             DefaultUser,
		DataDir:          filepath.Join(townRoot, ".dolt-data"),
		LogFile:          filepath.Join(daemonDir, "dolt.log"),
		PidFile:          filepath.Join(daemonDir, "dolt.pid"),
		MaxConnections:   DefaultMaxConnections,
		ReadTimeoutMs:    DefaultReadTimeoutMs,
		WriteTimeoutMs:   DefaultWriteTimeoutMs,
		WaitTimeoutSec:   DefaultWaitTimeoutSec,
		TimeZone:         DefaultTimeZone,
		LogLevel:         "warning",
		EventScheduler:   "OFF",
		DoltStatsEnabled: "0",
		AutoGC:           "on",
		lookupHost:       h.lookupHost,
	}

	// Town settings (settings/config.json operational.dolt) override the
	// defaults above. A negative wait_timeout disables the idle-session
	// override; a present-but-empty time_zone skips the post-start SET GLOBAL
	// and lets Dolt inherit the host TZ.
	doltCfg := configpkg.LoadOperationalConfig(townRoot).GetDoltConfig()
	if n, ok := doltCfg.WaitTimeoutSecSetting(); ok {
		config.WaitTimeoutSec = n
	}
	if v, ok := doltCfg.TimeZoneSetting(); ok {
		config.TimeZone = v
	}

	// The endpoint is the town's config, never the environment (gt-y3pgh.3).
	// A town without one gets port 0, which nothing listens on and Start
	// refuses: there is no fallback to DefaultPort.
	ep, _ := h.resolveDoltEndpoint(townRoot)
	config.Host, config.Port = ep.Host, ep.Port
	// A town that names a container for its Dolt manages no host process
	// (gt-xeb1x). A name that does not parse is carried as an error so every
	// caller refuses instead of falling back to one.
	if name, err := ep.ParseExternalContainer(); err != nil {
		config.externalContainerErr = err
	} else {
		config.ExternalContainer = name
	}
	if scheduler, ok := doltCfg.EventSchedulerSetting(); ok {
		config.EventScheduler = scheduler
	}
	if stats, ok := doltCfg.StatsEnabledSetting(); ok {
		config.DoltStatsEnabled = stats
	}
	if autoGc, ok := doltCfg.AutoGCSetting(); ok {
		config.AutoGC = autoGc
	}

	user, userSet := doltCfg.UserSetting()
	if userSet {
		config.User = user
	}
	// The password is the same kind of settings fact: operational.dolt.password
	// holds a ${VAR} reference resolved from settings/daemon.env (the process
	// environment is the fallback). A town that sets nothing has none.
	config.Password = configpkg.ResolveDoltPassword(townRoot, doltCfg)
	// A town that sets neither user nor password may keep its credential in
	// the settings directory's file instead. An explicit setting wins and the
	// file is not read then; an absent file leaves the default user and no
	// password. The file's values reach the DSN through UserDSN alone.
	_, passwordSet := doltCfg.PasswordSetting()
	if !userSet && !passwordSet {
		cred, err := readTownCredential(townRoot)
		if err != nil {
			config.credentialErr = err
		} else {
			config.credential = cred
		}
	}
	if ll, ok := doltCfg.LogLevelSetting(); ok {
		config.LogLevel = ll
		config.logLevelSet = true
	}

	return config
}

// DefaultConfig is (*host).DefaultConfig on the real machine.
func DefaultConfig(townRoot string) *Config {
	return std.DefaultConfig(townRoot)
}

// LogLevelOrDefault returns the town's configured Dolt log level, or def when
// operational.dolt.log_level is unset. def is the caller's own default: the
// daemon-managed server has always written info, where the CLI path writes this
// config's warning default (gt-gbpvx).
func (c *Config) LogLevelOrDefault(def string) string {
	if c == nil || !c.logLevelSet {
		return def
	}
	return c.LogLevel
}

// IsRemote returns true when the config points to a non-local Dolt server.
// Empty host, "127.0.0.1", "localhost", "::1", and "[::1]" are all considered local.
// Hostnames that resolve to a loopback address are also treated as local.
func (c *Config) IsRemote() bool {
	switch strings.ToLower(c.Host) {
	case "", "127.0.0.1", "localhost", "::1", "[::1]":
		return false
	}
	// Resolve hostname and check if it points to loopback.
	lookup := net.LookupHost
	if c.lookupHost != nil {
		lookup = c.lookupHost
	}
	addrs, err := lookup(c.Host)
	if err != nil {
		return true
	}
	for _, addr := range addrs {
		if ip := net.ParseIP(addr); ip != nil && ip.IsLoopback() {
			return false
		}
	}
	return true
}

// SQLArgs returns the dolt CLI flags needed to connect to a remote server.
// Returns nil for local servers (dolt auto-detects the running local server).
func (c *Config) SQLArgs() []string {
	if !c.IsRemote() {
		return nil
	}
	return []string{
		"--host", c.Host,
		"--port", strconv.Itoa(c.Port),
		"--user", c.User,
		"--no-tls",
	}
}

// UserDSN returns the user[:password] portion of a MySQL DSN. Every Go
// connection to the town's Dolt builds its DSN from it, so the password rule
// lives here alone. The driver's own formatter writes it, so the user and
// password are laid out the way mysql.ParseDSN reads them back. An empty User
// is the default user: a bare ":password" would otherwise reach a caller that
// reads an empty user part as root with no password.
//
// The town's credential file supplies the user and password when no explicit
// operational.dolt setting does; its password is revealed here, at the point
// of use, and nowhere else. A caller must check CredentialError first: an
// unreadable file makes this name a user no server has, so a caller that
// skips that check fails to connect instead of connecting as the default user.
func (c *Config) UserDSN() string {
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd = c.User, c.Password
	if c.credential.User != "" {
		cfg.User = c.credential.User
	}
	if password := c.credential.Password.Reveal(); password != "" {
		cfg.Passwd = password
	}
	if cfg.User == "" {
		cfg.User = DefaultUser
	}
	if c.credentialErr != nil {
		// Fail closed: a credential file the town cannot read must never leave a
		// caller that skips CredentialError connecting as the default user.
		cfg.User, cfg.Passwd = unreadableCredentialUser, ""
	}
	return strings.TrimSuffix(strings.TrimSuffix(cfg.FormatDSN(), "/"), "@")
}

// EffectiveHost returns the configured host, defaulting to "127.0.0.1" when empty.
func (c *Config) EffectiveHost() string {
	if c.Host == "" {
		return "127.0.0.1"
	}
	return c.Host
}

// HostPort returns "host:port", defaulting host to "127.0.0.1" when empty.
// IPv6 literals are bracketed ("[::1]:3307") so the port is unambiguous.
func (c *Config) HostPort() string {
	host := c.Host
	if host == "" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, strconv.Itoa(c.Port))
}

// tcpDSN returns the MySQL DSN for a connection that selects no database. The
// address comes from HostPort, so an IPv6 host stays bracketed.
//
// A town whose credential file cannot be read gets the credential error and no
// DSN: a connection built anyway would fall back to the default user with no
// password.
func (c *Config) tcpDSN() (string, error) {
	if err := c.CredentialError(); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s@tcp(%s)/", c.UserDSN(), c.HostPort()), nil
}

// buildDoltSQLCmd constructs a non-interactive dolt sql command that always
// talks to the running SQL server over TCP.
//
// For local servers, this avoids embedded-mode auto-discovery, which can load
// databases relative to cmd.Dir instead of querying the live shared server.
func (h *host) buildDoltSQLCmd(ctx context.Context, config *Config, args ...string) *exec.Cmd {
	fullArgs := make([]string, 0, 8+len(args))
	fullArgs = append(fullArgs,
		"--host", config.EffectiveHost(),
		"--port", strconv.Itoa(config.Port),
		"--user", config.User,
		"--no-tls",
		"sql",
	)
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, "dolt", fullArgs...)

	// GH#2537: Always set cmd.Dir to prevent dolt from creating stray
	// .doltcfg/privileges.db files in the caller's CWD. Even TCP client
	// connections can trigger .doltcfg creation if CWD is uncontrolled.
	setClientDir(cmd, config)
	setProcessGroup(cmd)

	// Always set DOLT_CLI_PASSWORD to suppress interactive prompts.
	// When empty, dolt connects without a password, which is the local default.
	cmd.Env = append(h.environ(), "DOLT_CLI_PASSWORD="+config.Password)

	return cmd
}

// NewSQLServerCommand constructs the managed dolt sql-server process command.
func NewSQLServerCommand(doltPath, dataDir, configPath string) *exec.Cmd {
	cmd := exec.Command(doltPath, "sql-server", "--config", configPath)
	cmd.Dir = dataDir
	cmd.Env = doltSQLServerEnv(cmd.Environ())
	return cmd
}

func doltSQLServerEnv(env []string) []string {
	return doltSQLServerEnvForGOOS(env, runtime.GOOS)
}

func doltSQLServerEnvForGOOS(env []string, goos string) []string {
	out := append([]string(nil), env...)
	out = appendEnvDefault(out, "GOMEMLIMIT", defaultDoltSQLServerGoMemLimit, goos)
	out = appendEnvDefault(out, "GOGC", defaultDoltSQLServerGOGC, goos)
	return out
}

func appendEnvDefault(env []string, key, value, goos string) []string {
	for _, entry := range env {
		entryKey, _, ok := strings.Cut(entry, "=")
		if ok && envKeyMatches(entryKey, key, goos) {
			return env
		}
	}
	return append(env, key+"="+value)
}

func envKeyMatches(entryKey, key, goos string) bool {
	if goos == "windows" {
		return strings.EqualFold(entryKey, key)
	}
	return entryKey == key
}

// RigDatabaseDir returns the database directory for a specific rig.
func (h *host) RigDatabaseDir(townRoot, rigName string) string {
	config := h.DefaultConfig(townRoot)
	return filepath.Join(config.DataDir, rigName)
}

// RigDatabaseDir is (*host).RigDatabaseDir on the real machine.
func RigDatabaseDir(townRoot, rigName string) string {
	return std.RigDatabaseDir(townRoot, rigName)
}

// State represents the Dolt server's runtime state.
type State struct {
	// Running indicates if the server is running.
	Running bool `json:"running"`

	// PID is the process ID of the server.
	PID int `json:"pid"`

	// Port is the port the server is listening on.
	Port int `json:"port"`

	// StartedAt is when the server started.
	StartedAt time.Time `json:"started_at"`

	// DataDir is the data directory containing all rig databases.
	DataDir string `json:"data_dir"`

	// Databases is the list of available databases (rig names).
	Databases []string `json:"databases,omitempty"`
}

// SQLServerInfo is Dolt's own runtime metadata from .dolt/sql-server.info.
type SQLServerInfo struct {
	PID      int
	Port     int
	ServerID string
	Path     string
}

// StateFile returns the path to the state file.
func StateFile(townRoot string) string {
	return filepath.Join(townRoot, "daemon", "dolt-state.json")
}

func sqlServerInfoPath(config *Config) string {
	return filepath.Join(config.DataDir, ".dolt", "sql-server.info")
}

// SQLServerInfoPath returns the Dolt-managed sql-server.info path for a town.
func (h *host) SQLServerInfoPath(townRoot string) string {
	return sqlServerInfoPath(h.DefaultConfig(townRoot))
}

// SQLServerInfoPath is (*host).SQLServerInfoPath on the real machine.
func SQLServerInfoPath(townRoot string) string {
	return std.SQLServerInfoPath(townRoot)
}

// ReadSQLServerInfo reads Dolt's own sql-server.info metadata for a town.
func (h *host) ReadSQLServerInfo(townRoot string) (*SQLServerInfo, error) {
	return readSQLServerInfo(h.DefaultConfig(townRoot))
}

// ReadSQLServerInfo is (*host).ReadSQLServerInfo on the real machine.
func ReadSQLServerInfo(townRoot string) (*SQLServerInfo, error) {
	return std.ReadSQLServerInfo(townRoot)
}

func readSQLServerInfo(config *Config) (*SQLServerInfo, error) {
	path := sqlServerInfoPath(config)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	parts := strings.SplitN(strings.TrimSpace(string(data)), ":", 3)
	if len(parts) < 2 {
		return nil, fmt.Errorf("malformed sql-server.info at %s", path)
	}
	pid, err := strconv.Atoi(parts[0])
	if err != nil {
		return nil, fmt.Errorf("malformed sql-server.info PID at %s: %w", path, err)
	}
	port, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, fmt.Errorf("malformed sql-server.info port at %s: %w", path, err)
	}
	info := &SQLServerInfo{
		PID:  pid,
		Port: port,
		Path: path,
	}
	if len(parts) > 2 {
		info.ServerID = parts[2]
	}
	return info, nil
}

// LoadState loads Dolt server state from disk.
func LoadState(townRoot string) (*State, error) {
	stateFile := StateFile(townRoot)
	data, err := os.ReadFile(stateFile)
	if err != nil {
		if os.IsNotExist(err) {
			return &State{}, nil
		}
		return nil, err
	}

	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

// SaveState saves Dolt server state to disk using atomic write.
func SaveState(townRoot string, state *State) error {
	stateFile := StateFile(townRoot)

	// Ensure daemon directory exists
	if err := os.MkdirAll(filepath.Dir(stateFile), 0755); err != nil {
		return err
	}

	return atomicfile.WriteJSON(stateFile, state)
}

func (h *host) refreshPIDStateFromLiveInfo(townRoot string, config *Config, pid int) (bool, error) {
	if pid <= 0 || config == nil || config.IsRemote() {
		return false, nil
	}

	changed := false
	if data, err := os.ReadFile(config.PidFile); err != nil || strings.TrimSpace(string(data)) != strconv.Itoa(pid) {
		if err := os.MkdirAll(filepath.Dir(config.PidFile), 0755); err != nil {
			return changed, err
		}
		if err := atomicfile.WriteFile(config.PidFile, []byte(strconv.Itoa(pid)+"\n"), 0644); err != nil {
			return changed, err
		}
		changed = true
	}

	state, err := LoadState(townRoot)
	if err != nil {
		return changed, err
	}
	if state == nil {
		state = &State{}
	}
	if state.PID != pid || !state.Running || state.Port != config.Port || state.DataDir != config.DataDir {
		state.PID = pid
		state.Running = true
		state.Port = config.Port
		state.DataDir = config.DataDir
		if state.StartedAt.IsZero() {
			state.StartedAt = h.clockNow()
		}
		if err := SaveState(townRoot, state); err != nil {
			return changed, err
		}
		changed = true
	}

	return changed, nil
}

// countDoltDatabases counts the number of Dolt database directories in dataDir.
// Each subdirectory containing a .dolt directory is considered a database.
// Returns at least 1 so the caller never divides by zero.
func countDoltDatabases(dataDir string) int {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return 1
	}
	count := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		// A Dolt database directory contains a .dolt subdirectory.
		if _, statErr := os.Stat(filepath.Join(dataDir, e.Name(), ".dolt")); statErr == nil {
			count++
		}
	}
	if count < 1 {
		return 1
	}
	return count
}

// IsRunning checks if a Dolt server is running for the given town.

// Returns (running, pid, error).
// Checks both PID file AND port to detect externally-started servers.
// For remote servers, skips PID/port scan and just does TCP reachability.
func (h *host) IsRunning(townRoot string) (bool, int, error) {
	config := h.DefaultConfig(townRoot)

	// A Dolt gt runs in a Docker container (dolt.external_container) is not
	// this host's process: only its listener can answer, so a SQL ping is the
	// status. No pid file is read or removed, no ps lookup runs, and no pid is
	// returned (gt-xeb1x). A failed ping is returned rather than folded into
	// "not running": the failure reaches the caller as itself instead of being
	// presented as a stopped container (gt-0v0bg). A caller that only reports
	// status (gt dolt status) reads that error as "not running" itself; the
	// daemon's health tick raises it as an incident.
	if name, err := config.ExternalContainerSetting(); err != nil {
		return false, 0, err
	} else if name != "" {
		if pingErr := h.pingSQL(config); pingErr != nil {
			return false, 0, pingErr
		}
		return true, 0, nil
	}

	// Remote server: no local PID/process to check — just TCP reachability.
	if config.IsRemote() {
		if err := h.dialTCP(config.HostPort(), 2*time.Second); err != nil {
			return false, 0, nil
		}
		return true, 0, nil
	}

	// Prefer Dolt's own runtime metadata when present. During daemon restarts,
	// daemon/dolt-state.json and daemon/dolt.pid can lag behind the live
	// sql-server process, but .dolt/sql-server.info is written by Dolt itself.
	if info, err := readSQLServerInfo(config); err == nil && info.Port == config.Port && info.PID > 0 {
		if h.processAlive(info.PID) && h.isDoltServerOnPort(config.Port) && h.doltProcessMatchesTown(townRoot, info.PID, config) {
			_, _ = h.refreshPIDStateFromLiveInfo(townRoot, config, info.PID)
			return true, info.PID, nil
		}
	}

	// First check PID file
	data, err := os.ReadFile(config.PidFile)
	if err == nil {
		pidStr := strings.TrimSpace(string(data))
		pid, err := strconv.Atoi(pidStr)
		if err == nil {
			// Check if process is alive
			if h.processAlive(pid) {
				// Verify it's actually serving on the expected port.
				// More reliable than ps string matching (ZFC fix: gt-utuk).
				if h.isDoltServerOnPort(config.Port) {
					if h.doltProcessMatchesTown(townRoot, pid, config) {
						_, _ = h.refreshPIDStateFromLiveInfo(townRoot, config, pid)
						return true, pid, nil
					}
					// Port served by a different town's Dolt — fall through to stale cleanup
				}
			}
		}
		// PID file is stale, clean it up
		_ = os.Remove(config.PidFile)
	}

	// No valid PID file - check if port is in use by dolt anyway.
	// This catches externally-started dolt servers.
	pid := h.findDoltServerOnPort(config.Port)
	if pid > 0 && h.doltProcessMatchesTown(townRoot, pid, config) {
		_, _ = h.refreshPIDStateFromLiveInfo(townRoot, config, pid)
		return true, pid, nil
	}

	// Last resort: TCP reachability check. This handles Docker containers,
	// externally-restarted servers (e.g., dolt restarted outside of gt),
	// and other setups where no local dolt process is visible via lsof/ss
	// (e.g., the port is forwarded by a Docker proxy).
	// We always check, even on the default port 3307, so that gt rig add
	// succeeds when dolt is live regardless of how it was started.
	if err := h.dialTCP(config.HostPort(), 2*time.Second); err == nil {
		return true, 0, nil
	}

	return false, 0, nil
}

// IsRunning is (*host).IsRunning on the real machine.
func IsRunning(townRoot string) (bool, int, error) {
	return std.IsRunning(townRoot)
}

// CheckServerReachable verifies the Dolt server is actually accepting TCP connections.
// This catches the case where a process exists but the server hasn't finished starting,
// or the PID file is stale and the port is not actually listening.
// Returns nil if reachable, error describing the problem otherwise.
func (h *host) CheckServerReachable(townRoot string) error {
	config := h.DefaultConfig(townRoot)
	addr := config.HostPort()
	if err := h.dialTCP(addr, 2*time.Second); err != nil {
		hint := ""
		if !config.IsRemote() {
			hint = "\n\nStart with: gt dolt start"
		}
		return doltpause.Explain(townRoot, h.clockNow(),
			fmt.Errorf("Dolt server not reachable at %s: %w%s", addr, err, hint))
	}
	return nil
}

// CheckServerReachable is (*host).CheckServerReachable on the real machine.
func CheckServerReachable(townRoot string) error {
	return std.CheckServerReachable(townRoot)
}

// WaitForReady polls for the Dolt server to become reachable (TCP connection
// succeeds) within the given timeout. Returns nil if the server is reachable
// or if no server-mode metadata is configured (nothing to wait for).
// Returns an error if the timeout expires before the server is reachable.
//
// This is used by gt up to ensure the Dolt server is ready before starting
// agents (witnesses, refineries) that depend on beads database access.
// Without this, agents race the Dolt server startup and get "connection refused".
func (h *host) WaitForReady(townRoot string, timeout time.Duration) error {
	// Check if any rig is configured for server mode.
	// If not, there's no Dolt server to wait for.
	if len(HasServerModeMetadata(townRoot)) == 0 {
		return nil
	}

	// A paused server is not coming up on its own; say so now rather than
	// after the whole timeout (gt-8z769.2).
	if p := doltpause.Current(townRoot, h.clockNow()); p != nil {
		return &doltpause.Error{Marker: *p}
	}

	config := h.DefaultConfig(townRoot)
	if config.Port == 0 {
		return ErrNoEndpoint
	}
	addr := config.HostPort()
	deadline := h.clockNow().Add(timeout)
	interval := 100 * time.Millisecond

	for {
		remaining := deadline.Sub(h.clockNow())
		if remaining <= 0 {
			break
		}
		dialTimeout := 1 * time.Second
		if remaining < dialTimeout {
			dialTimeout = remaining
		}
		if err := h.dialTCP(addr, dialTimeout); err == nil {
			return nil
		}
		remaining = deadline.Sub(h.clockNow())
		if remaining <= 0 {
			break
		}
		if interval > remaining {
			interval = remaining
		}
		h.wait(interval)
		// Exponential backoff capped at 500ms
		if interval < 500*time.Millisecond {
			interval = interval * 2
			if interval > 500*time.Millisecond {
				interval = 500 * time.Millisecond
			}
		}
	}

	return doltpause.Explain(townRoot, h.clockNow(),
		fmt.Errorf("Dolt server not ready at %s after %v", addr, timeout))
}

// WaitForReady is (*host).WaitForReady on the real machine.
func WaitForReady(townRoot string, timeout time.Duration) error {
	return std.WaitForReady(townRoot, timeout)
}

// HasServerModeMetadata checks whether any rig has metadata.json configured for
// Dolt server mode. Returns the list of rig names configured for server mode.
// This is used to detect the split-brain risk: if metadata says "server" but
// the server isn't running, bd commands may silently create isolated databases.
func HasServerModeMetadata(townRoot string) []string {
	var serverRigs []string

	// Check town-level beads (hq)
	townBeadsDir := filepath.Join(townRoot, ".beads")
	if hasServerMode(townBeadsDir) {
		serverRigs = append(serverRigs, "hq")
	}

	// Check rig-level beads
	rigs, err := registeredRigs(townRoot)
	if err != nil {
		return serverRigs
	}

	for rigName := range rigs {
		beadsDir := FindRigBeadsDir(townRoot, rigName)
		if beadsDir != "" && hasServerMode(beadsDir) {
			serverRigs = append(serverRigs, rigName)
		}
	}

	return serverRigs
}

// hasServerMode reads metadata.json and returns true if dolt_mode is "server".
func hasServerMode(beadsDir string) bool {
	metadataPath := filepath.Join(beadsDir, "metadata.json")
	data, err := os.ReadFile(metadataPath)
	if err != nil {
		return false
	}
	var metadata struct {
		DoltMode string `json:"dolt_mode"`
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return false
	}
	return metadata.DoltMode == "server"
}

// CheckPortConflict checks if the configured port is occupied by another town's Dolt.
// Returns (conflicting PID, conflicting data-dir) if a foreign Dolt holds the port,
// or (0, "") if the port is free or used by this town's own Dolt.
func (h *host) CheckPortConflict(townRoot string) (int, string) {
	cfg := h.DefaultConfig(townRoot)
	if cfg.IsRemote() {
		return 0, ""
	}
	pid := h.findDoltServerOnPort(cfg.Port)
	if pid <= 0 {
		return 0, ""
	}
	if h.doltProcessMatchesTown(townRoot, pid, cfg) {
		return 0, ""
	}
	return pid, h.doltProcessOwnerPath(townRoot, pid)
}

// CheckPortConflict is (*host).CheckPortConflict on the real machine.
func CheckPortConflict(townRoot string) (int, string) {
	return std.CheckPortConflict(townRoot)
}

// findDoltServerOnPort finds a process listening on the given port.
// Returns the PID or 0 if not found.
// Does not verify process identity via ps string matching (ZFC fix: gt-utuk).
//
// Tries lsof first (macOS and most Linux), then ss (iproute2) as a fallback
// for Linux systems where lsof is not installed.
func (h *host) findDoltServerOnPort(port int) int {
	// Try lsof — preferred when available (cross-platform).
	// Without -sTCP:LISTEN, lsof returns client PIDs (e.g., gt daemon) first,
	// which aren't dolt processes — causing false negatives.
	if output, err := h.probe("lsof", "-i", fmt.Sprintf(":%d", port), "-sTCP:LISTEN", "-t"); err == nil {
		lines := strings.Split(strings.TrimSpace(string(output)), "\n")
		if len(lines) > 0 && lines[0] != "" {
			if pid, err := strconv.Atoi(lines[0]); err == nil {
				return pid
			}
		}
	}

	// Fall back to ss (iproute2) — standard on modern Linux, no extra packages needed.
	// Example output line: LISTEN 0 128 *:3307 *:* users:(("dolt",pid=12345,fd=7))
	if output, err := h.probe("ss", "-tlnp", fmt.Sprintf("sport = :%d", port)); err == nil {
		for _, line := range strings.Split(string(output), "\n") {
			if idx := strings.Index(line, "pid="); idx >= 0 {
				rest := line[idx+4:]
				if end := strings.IndexAny(rest, ",)"); end > 0 {
					if pid, err := strconv.Atoi(rest[:end]); err == nil && pid > 0 {
						return pid
					}
				}
			}
		}
	}

	return 0
}

// DoltListener represents a Dolt process listening on a TCP port.
type DoltListener struct {
	PID  int
	Port int
	// PPID is the parent process ID. A hermetic test server keeps its
	// spawning parent alive for its whole life, so PPID reflects that
	// parent right up until the parent exits. A production server is
	// started via a short-lived `gt dolt start` invocation that exits
	// immediately, so its PPID becomes 1 (reparented to init) within
	// moments of starting by design — PPID is only meaningful for
	// distinguishing genuinely leaked test servers from live ones, and
	// only once the production listener has already been excluded by
	// port (see IsOrphaned, FindZombieServers, gt-vzxq).
	PPID int
}

// IsOrphaned reports whether the listener's owning process has been
// reparented to init (PPID == 1), meaning its original parent died without
// cleaning it up and nothing else ever will. This is the correct signal for
// "genuinely leaked" — NOT "any Dolt server on a port we didn't expect".
// A hermetic test server on an ephemeral port with a live parent is normal,
// expected infrastructure, not an orphan (gt-vzxq).
func (l DoltListener) IsOrphaned() bool {
	return l.PPID == 1
}

// FindAllDoltListeners discovers all Dolt processes with TCP listeners using lsof.
// Uses process binary name matching (-c dolt) instead of command-line string matching
// (pgrep -f), avoiding fragile ps/pgrep pattern coupling (ZFC fix: gt-fj87).
// The -a flag is critical: without it, lsof ORs -c and -i selections, matching ANY
// process with TCP listeners (not just dolt). With -a, selections are ANDed (fix: gt-lzdp).
func (h *host) FindAllDoltListeners() []DoltListener {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "lsof", "-a", "-c", "dolt", "-sTCP:LISTEN", "-i", "TCP", "-n", "-P", "-F", "pRn")
	setProcessGroup(cmd)
	output, err := h.exec(cmd)
	if err != nil {
		return nil
	}

	// Parse lsof -F output. Lines are field-prefixed:
	//   p<PID>     — process ID
	//   R<PPID>    — parent process ID
	//   n<addr>    — network name (e.g., "*:3307" or "127.0.0.1:3307")
	var listeners []DoltListener
	var currentPID, currentPPID int
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if len(line) == 0 {
			continue
		}
		switch line[0] {
		case 'p':
			pid, err := strconv.Atoi(line[1:])
			if err == nil {
				currentPID = pid
				currentPPID = 0
			}
		case 'R':
			ppid, err := strconv.Atoi(line[1:])
			if err == nil {
				currentPPID = ppid
			}
		case 'n':
			if currentPID == 0 {
				continue
			}
			// Extract port from address like "*:3307" or "127.0.0.1:3307"
			addr := line[1:]
			if idx := strings.LastIndex(addr, ":"); idx >= 0 {
				port, err := strconv.Atoi(addr[idx+1:])
				if err == nil {
					// Deduplicate: same PID can have multiple FDs on same port
					dup := false
					for _, l := range listeners {
						if l.PID == currentPID && l.Port == port {
							dup = true
							break
						}
					}
					if !dup {
						listeners = append(listeners, DoltListener{PID: currentPID, Port: port, PPID: currentPPID})
					}
				}
			}
		}
	}
	return listeners
}

// FindAllDoltListeners is (*host).FindAllDoltListeners on the real machine.
func FindAllDoltListeners() []DoltListener {
	return std.FindAllDoltListeners()
}

// isDoltServerOnPort checks if a dolt server is accepting connections on the given port.
// More reliable than ps string matching for process identity verification (ZFC fix: gt-utuk).
func (h *host) isDoltServerOnPort(port int) bool {
	return h.dialTCP(net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 2*time.Second) == nil
}

// getServerDataDir returns the data directory for the Dolt server associated with townRoot.
// Reads from the persisted state file instead of parsing ps command output
// (ZFC fix: gt-utuk — eliminates fragile ps string matching).
// Returns empty string if the state file is missing or the PID doesn't match.
func getServerDataDir(townRoot string, pid int) string {
	state, err := LoadState(townRoot)
	if err != nil {
		return ""
	}
	// Only trust the state if the PID matches or we don't know the PID
	if state.PID == pid || pid == 0 {
		return state.DataDir
	}
	// PID mismatch — state is stale or belongs to a different server
	return ""
}

func getDoltFlagFromArgs(args []string, flag string) string {
	for i, arg := range args {
		if arg == flag && i+1 < len(args) {
			return args[i+1]
		}
		prefix := flag + "="
		if strings.HasPrefix(arg, prefix) {
			return strings.TrimPrefix(arg, prefix)
		}
	}
	return ""
}

func (h *host) getProcessArgs(pid int) []string {
	if runtime.GOOS == "windows" {
		return nil
	}
	cmd := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "args=")
	setProcessGroup(cmd)
	out, err := h.exec(cmd)
	if err != nil {
		return nil
	}
	return strings.Fields(strings.TrimSpace(string(out)))
}

func (h *host) getProcessCWD(pid int) string {
	switch runtime.GOOS {
	case "linux":
		cwd, err := h.readLink(filepath.Join("/proc", strconv.Itoa(pid), "cwd"))
		if err == nil {
			return cwd
		}
	case "darwin":
		cmd := exec.Command("lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn")
		setProcessGroup(cmd)
		out, err := h.exec(cmd)
		if err == nil {
			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				if strings.HasPrefix(line, "n") {
					return strings.TrimPrefix(line, "n")
				}
			}
		}
	}
	return ""
}

func (h *host) resolveProcessPath(pid int, path string) string {
	if path == "" {
		return ""
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	if cwd := h.getProcessCWD(pid); cwd != "" {
		return filepath.Clean(filepath.Join(cwd, path))
	}
	return filepath.Clean(path)
}

// GetDoltDataDirFromProcess reads the --data-dir flag value from the running
// process's command-line arguments. This is structural (reading a well-defined
// CLI flag), not heuristic string matching. Used as a tiebreaker when the
// state-file based check is inconclusive (e.g. PID reuse across towns).
//
// Supported on macOS and Linux via POSIX ps. Returns empty string on Windows
// (not supported) or on any error.
func (h *host) GetDoltDataDirFromProcess(pid int) string {
	return h.resolveProcessPath(pid, getDoltFlagFromArgs(h.getProcessArgs(pid), "--data-dir"))
}

// GetDoltDataDirFromProcess is (*host).GetDoltDataDirFromProcess on the real machine.
func GetDoltDataDirFromProcess(pid int) string {
	return std.GetDoltDataDirFromProcess(pid)
}

// getDoltConfigPathFromProcess reads the --config flag value from the running
// process's command-line arguments. Gas Town starts Dolt via --config, so this
// is the primary ownership signal when --data-dir is absent.
func (h *host) getDoltConfigPathFromProcess(pid int) string {
	return h.resolveProcessPath(pid, getDoltFlagFromArgs(h.getProcessArgs(pid), "--config"))
}

func doltProcessMatchesTownPaths(expectedDataDir, actualDataDir, actualConfigPath, actualCWD, stateDataDir string) bool {
	expectedDir, _ := filepath.Abs(expectedDataDir)
	if actualDataDir != "" {
		actualDir, _ := filepath.Abs(actualDataDir)
		return actualDir == expectedDir
	}
	if actualConfigPath != "" {
		expectedConfig, _ := filepath.Abs(filepath.Join(expectedDir, "config.yaml"))
		actualConfig, _ := filepath.Abs(actualConfigPath)
		return actualConfig == expectedConfig
	}
	if actualCWD != "" {
		absCWD, _ := filepath.Abs(actualCWD)
		return absCWD == expectedDir || absCWD == filepath.Dir(expectedDir)
	}
	if stateDataDir != "" {
		actualDir, _ := filepath.Abs(stateDataDir)
		return actualDir == expectedDir
	}
	return false
}

func (h *host) doltProcessMatchesTown(townRoot string, pid int, config *Config) bool {
	return doltProcessMatchesTownPaths(
		config.DataDir,
		h.GetDoltDataDirFromProcess(pid),
		h.getDoltConfigPathFromProcess(pid),
		h.getProcessCWD(pid),
		getServerDataDir(townRoot, pid),
	)
}

func doltProcessOwnerPathFromEvidence(actualDataDir, actualConfigPath, actualCWD, stateDataDir string) string {
	switch {
	case actualDataDir != "":
		return actualDataDir
	case actualConfigPath != "":
		return actualConfigPath
	case actualCWD != "":
		return actualCWD
	default:
		return stateDataDir
	}
}

func (h *host) doltProcessOwnerPath(townRoot string, pid int) string {
	return doltProcessOwnerPathFromEvidence(
		h.GetDoltDataDirFromProcess(pid),
		h.getDoltConfigPathFromProcess(pid),
		h.getProcessCWD(pid),
		getServerDataDir(townRoot, pid),
	)
}

// ErrExpectedDatabasesUnreadable means VerifyServerDataDir could not list the
// databases this town expects (an unreadable data directory), so the
// served-databases comparison never ran. It is Unknown, not Pass — a caller
// that carries on anyway, as the daemon and Start do because a restart cannot
// fix an unreadable directory, decides that at its own call site.
var ErrExpectedDatabasesUnreadable = errors.New("expected databases could not be listed")

// VerifyServerDataDir checks whether the running Dolt server is serving the
// expected databases from the correct data directory. Returns guard.Result:
// Pass when the server is legitimate (serving databases from config.DataDir,
// or the town expects none to compare), Fail when it is an imposter (started
// from a different data directory with different/empty databases), Unknown
// when the check could not run — the server is not running, its databases
// could not be queried, or the expected ones could not be listed (wrapping
// ErrExpectedDatabasesUnreadable). gt-udrrw, gt-bfale.
func (h *host) VerifyServerDataDir(townRoot string) guard.Result {
	config := h.DefaultConfig(townRoot)

	// First check: inspect the state file for data-dir (ZFC fix: gt-utuk).
	running, pid, err := h.IsRunning(townRoot)
	if err != nil {
		return guard.Unknown(fmt.Errorf("checking whether server is running: %w", err))
	}
	if !running {
		return guard.Unknown(fmt.Errorf("server not running"))
	}

	ownerPath := h.doltProcessOwnerPath(townRoot, pid)
	if ownerPath != "" {
		expectedDir, _ := filepath.Abs(config.DataDir)
		if !h.doltProcessMatchesTown(townRoot, pid, config) {
			return guard.Fail(fmt.Sprintf("server ownership mismatch: expected %s, got %s (PID %d)", expectedDir, ownerPath, pid))
		}
		return guard.Pass()
	}

	// No state file or PID mismatch — check served databases
	fsDatabases, fsErr := h.ListDatabases(townRoot)
	if fsErr != nil {
		return guard.Unknown(fmt.Errorf("%w: %w", ErrExpectedDatabasesUnreadable, fsErr))
	}
	if len(fsDatabases) == 0 {
		// Nothing expected, so nothing to compare the server against.
		return guard.Pass()
	}

	served, _, verifyErr := h.VerifyDatabases(townRoot)
	if verifyErr != nil {
		return guard.Unknown(fmt.Errorf("could not query server databases: %w", verifyErr))
	}

	// If the server is serving none of our expected databases, it's an imposter
	servedSet := make(map[string]bool, len(served))
	for _, db := range served {
		servedSet[strings.ToLower(db)] = true
	}
	matchCount := 0
	for _, db := range fsDatabases {
		if servedSet[strings.ToLower(db)] {
			matchCount++
		}
	}
	if matchCount == 0 {
		return guard.Fail(fmt.Sprintf("server serves none of the expected %d databases — likely an imposter", len(fsDatabases)))
	}

	return guard.Pass()
}

// VerifyServerDataDir is (*host).VerifyServerDataDir on the real machine.
func VerifyServerDataDir(townRoot string) guard.Result {
	return std.VerifyServerDataDir(townRoot)
}

// KillImposters finds and kills any dolt sql-server process on the configured
// port that is NOT serving from the expected data directory. This handles the
// case where another tool (e.g., bd) launched its own embedded Dolt server
// from a different directory, hijacking the port.
func (h *host) KillImposters(townRoot string) error {
	config := h.DefaultConfig(townRoot)
	// A container's port is held by the container's own forward, not by an
	// imposter, and a container town has no host process for gt to signal at
	// all (gt-xeb1x). Refusing here covers every caller of this function.
	if name, err := config.ExternalContainerSetting(); err != nil {
		return err
	} else if name != "" {
		return fmt.Errorf("dolt.external_container = %q: the port is held by the container's own forward, and gt never signals a process it did not start", name)
	}
	pid := h.findDoltServerOnPort(config.Port)
	if pid == 0 {
		return nil // No server on port
	}

	// Our own server: nothing to do, and nothing is signaled, so this check
	// needs no identity proof (and ps failing on it is not an error).
	if h.doltProcessMatchesTown(townRoot, pid, config) {
		return nil
	}

	// Any other port holder is only a candidate: never signal it before
	// proving it is a dolt sql-server. On macOS Docker Desktop's
	// com.docker.backend holds every published container port, so a test
	// pointed at a Dolt container port found — and SIGTERMed — Docker itself
	// (gt-p7zy0). A holder that is not provably dolt (Docker fronting a
	// containerized Dolt, say) is skipped with a warning, not an error: there
	// is no imposter we can act on, and `gt down` must not report a failure.
	if err := h.VerifyDoltSQLServerPID(pid); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: port %d holder PID %d is not a verified dolt sql-server, skipping imposter check: %v\n", config.Port, pid, err)
		return nil
	}

	owner := h.doltProcessOwnerPath(townRoot, pid)
	expectedDir, _ := filepath.Abs(config.DataDir)
	fmt.Fprintf(os.Stderr, "Killing imposter dolt sql-server (PID %d, data-dir: %q, expected: %s)\n",
		pid, owner, expectedDir)

	// Graceful termination first.
	if err := h.signalProcess(pid, syscall.SIGTERM); err != nil {
		return fmt.Errorf("sending termination signal to imposter PID %d: %w", pid, err)
	}

	// Wait for graceful shutdown
	for i := 0; i < 10; i++ {
		h.wait(500 * time.Millisecond)
		if !h.processAlive(pid) {
			// Clean up PID file if it pointed to the imposter
			_ = os.Remove(config.PidFile)
			return nil
		}
	}

	// Force kill — re-verified: the PID may have exited and been reused
	// during the wait.
	if err := h.killVerifiedDolt(pid); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: not force-killing PID %d: %v\n", pid, err)
	}
	h.wait(100 * time.Millisecond)
	_ = os.Remove(config.PidFile)

	return nil
}

// KillImposters is (*host).KillImposters on the real machine.
func KillImposters(townRoot string) error {
	return std.KillImposters(townRoot)
}

// containsPathBoundary checks whether line contains path as a complete path
// (not a prefix of a longer path). The character after the match must be a
// path separator, whitespace, or end-of-string.
func containsPathBoundary(line, path string) bool {
	if path == "" {
		return false
	}
	for start := 0; start < len(line); {
		idx := strings.Index(line[start:], path)
		if idx < 0 {
			return false
		}
		end := start + idx + len(path)
		if end >= len(line) {
			return true
		}
		c := line[end]
		if c == filepath.Separator || c == ' ' || c == '\t' {
			return true
		}
		start = start + idx + 1
	}
	return false
}

// FindIdleMonitorProcesses finds "bd dolt idle-monitor" processes scoped to
// this town. Matches by town root path in process args, or by the town's
// configured Dolt port. It is side-effect free so callers can use it for dry-run
// and shutdown verification without duplicating the matching rules.
func (h *host) FindIdleMonitorProcesses(townRoot string) []int {
	absRoot, _ := filepath.Abs(townRoot)
	if absRoot == "" {
		return nil
	}

	psCmd := exec.Command("ps", "-eo", "pid,args")
	setProcessGroup(psCmd)
	output, err := h.exec(psCmd)
	if err != nil {
		return nil
	}

	config := h.DefaultConfig(townRoot)
	return findIdleMonitorProcessesFromPS(string(output), townRoot, absRoot, config.Port)
}

// FindIdleMonitorProcesses is (*host).FindIdleMonitorProcesses on the real machine.
func FindIdleMonitorProcesses(townRoot string) []int {
	return std.FindIdleMonitorProcesses(townRoot)
}

func findIdleMonitorProcessesFromPS(output, townRoot, absRoot string, port int) []int {
	portStr := strconv.Itoa(port)
	var pids []int
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if !strings.Contains(line, "idle-monitor") {
			continue
		}
		if !strings.Contains(line, "dolt") {
			continue
		}
		// Scope to this town: match by path in args using path-boundary check
		// to avoid false matches on sibling paths (e.g., /tmp/gt matching /tmp/gt-old)
		matchesTown := containsPathBoundary(line, absRoot) || containsPathBoundary(line, townRoot)
		if !matchesTown {
			// Check for --port <portStr> as a discrete argument to avoid
			// false matches on PIDs or other numeric substrings
			args := strings.Fields(line)
			for i, arg := range args {
				if (arg == "--port" || arg == "-p") && i+1 < len(args) && args[i+1] == portStr {
					matchesTown = true
					break
				}
				if arg == "--port="+portStr {
					matchesTown = true
					break
				}
			}
		}
		if !matchesTown {
			continue
		}

		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if filepath.Base(fields[1]) == "grep" {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid <= 0 {
			continue
		}
		pids = append(pids, pid)
	}
	return pids
}

// StopIdleMonitors finds and terminates "bd dolt idle-monitor" processes
// associated with this town. These background processes auto-spawn rogue
// Dolt servers from per-rig .beads/dolt/ directories when the canonical
// server is unreachable, creating a race condition during restart.
func (h *host) StopIdleMonitors(townRoot string) int {
	stopped := 0
	for _, pid := range h.FindIdleMonitorProcesses(townRoot) {
		if err := h.signalProcess(pid, syscall.SIGKILL); err != nil {
			continue
		}

		// Wait briefly for termination
		for i := 0; i < 5; i++ {
			h.wait(100 * time.Millisecond)
			if !h.processAlive(pid) {
				break // Process exited
			}
			if i == 4 {
				_ = h.signalProcess(pid, syscall.SIGKILL)
			}
		}
		stopped++
	}

	return stopped
}

// StopIdleMonitors is (*host).StopIdleMonitors on the real machine.
func StopIdleMonitors(townRoot string) int {
	return std.StopIdleMonitors(townRoot)
}

// ReapOwnedTestServers terminates dolt sql-server processes that are provably
// owned by townRoot. This is intentionally narrower than operational cleanup:
// tests must never kill production Dolt by port or broad process pattern.
func (h *host) ReapOwnedTestServers(townRoot string) (int, error) {
	absRoot, err := filepath.Abs(townRoot)
	if err != nil {
		return 0, fmt.Errorf("resolving town root: %w", err)
	}
	absTemp, err := filepath.Abs(os.TempDir())
	if err != nil {
		return 0, fmt.Errorf("resolving temp dir: %w", err)
	}
	rel, err := filepath.Rel(absTemp, absRoot)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return 0, fmt.Errorf("refusing to reap Dolt outside temp dir: %s", absRoot)
	}

	config := h.DefaultConfig(absRoot)
	candidates := h.ownedDoltTestServerCandidates(absRoot, config)
	stopped := 0
	for _, pid := range candidates {
		if pid <= 0 || pid == os.Getpid() || !h.processAlive(pid) {
			continue
		}
		if !h.isDoltSQLServerProcess(pid) {
			continue
		}
		if !h.doltProcessMatchesTown(absRoot, pid, config) {
			continue
		}
		if err := h.signalProcess(pid, syscall.SIGTERM); err != nil {
			return stopped, fmt.Errorf("terminating owned Dolt PID %d: %w", pid, err)
		}
		for i := 0; i < 20; i++ {
			h.wait(100 * time.Millisecond)
			if !h.processAlive(pid) {
				stopped++
				break
			}
		}
		if h.processAlive(pid) {
			// Re-verified: the PID may have exited and been reused during
			// the wait (gt-p7zy0), and re-proved to be this town's (gt-l9s6f).
			_ = h.killTownDolt(absRoot, pid)
			h.wait(100 * time.Millisecond)
			stopped++
		}
	}

	return stopped, nil
}

// ReapOwnedTestServers is (*host).ReapOwnedTestServers on the real machine.
func ReapOwnedTestServers(townRoot string) (int, error) {
	return std.ReapOwnedTestServers(townRoot)
}

func (h *host) ownedDoltTestServerCandidates(townRoot string, config *Config) []int {
	seen := map[int]bool{}
	var pids []int
	add := func(pid int) {
		if pid <= 0 || seen[pid] {
			return
		}
		seen[pid] = true
		pids = append(pids, pid)
	}

	if data, err := os.ReadFile(config.PidFile); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			add(pid)
		}
	}
	if info, err := readSQLServerInfo(config); err == nil {
		add(info.PID)
	}
	for _, pid := range findOwnedDoltTestServerCandidatesFromPS(h.processList(), townRoot, config.DataDir) {
		add(pid)
	}
	return pids
}

func (h *host) processList() string {
	cmd := exec.Command("ps", "-eo", "pid,args")
	setProcessGroup(cmd)
	out, err := h.exec(cmd)
	if err != nil {
		return ""
	}
	return string(out)
}

func findOwnedDoltTestServerCandidatesFromPS(output, townRoot, dataDir string) []int {
	absRoot, _ := filepath.Abs(townRoot)
	absDataDir, _ := filepath.Abs(dataDir)
	var pids []int
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, "sql-server") || !strings.Contains(line, "dolt") {
			continue
		}
		if !containsPathBoundary(line, absRoot) && !containsPathBoundary(line, absDataDir) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid <= 0 {
			continue
		}
		if util.IsDoltSQLServerArgs(fields[1:]) {
			pids = append(pids, pid)
		}
	}
	return pids
}

func (h *host) isDoltSQLServerProcess(pid int) bool {
	return util.IsDoltSQLServerArgs(h.ProcessArgs(pid))
}

// ProcessArgs returns pid's argv as ps(1) reports it, or nil if it cannot be
// read (no such process, ps missing, Windows).
//
// Command-line matching was removed from state inference on purpose (ZFC
// rules 1 and 4, gt-utuk): whether a server is running is decided by flocks,
// nonced pid files and port probes, never by ps strings. This is a different
// use. It is a safety gate in front of a signal to a PID we did not start —
// one read from a pid file or found on a port — and the only cheap way to
// know what that PID is now (gt-p7zy0). Do not remove it in a ZFC sweep.
func (h *host) ProcessArgs(pid int) []string {
	return h.getProcessArgs(pid)
}

// ProcessArgs is (*host).ProcessArgs on the real machine.
func ProcessArgs(pid int) []string {
	return std.ProcessArgs(pid)
}

// ProcessCWD returns pid's working directory, or "" if it cannot be read (no
// such process, lsof missing, Windows). Like ProcessArgs it is evidence for a
// pre-signal identity check — here, which town a process belongs to.
func (h *host) ProcessCWD(pid int) string {
	return h.getProcessCWD(pid)
}

// ProcessCWD is (*host).ProcessCWD on the real machine.
func ProcessCWD(pid int) string {
	return std.ProcessCWD(pid)
}

// ErrNotDoltSQLServer means the PID's argv was read and it is not a dolt
// sql-server: a pid file naming it is stale by definition.
var ErrNotDoltSQLServer = errors.New("not a dolt sql-server")

// ErrIdentityUnverified means the PID's argv could not be read, so nothing is
// known about it either way.
var ErrIdentityUnverified = errors.New("process identity could not be verified")

// VerifyDoltSQLServerPID returns nil only when pid is a running dolt
// sql-server. Every path that signals a PID it did not start itself — one read
// from a pid file, or found listening on a port — must call this first, and
// again right before any SIGKILL escalation: a port can be held by anything
// (Docker Desktop's com.docker.backend holds every published container port
// on macOS), and a pid file can outlive its process and name a reused PID
// (gt-p7zy0). On Windows there is no ps(1) and no argv to check; callers keep
// their previous behavior there.
func (h *host) VerifyDoltSQLServerPID(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("invalid PID %d: %w", pid, ErrIdentityUnverified)
	}
	if pid == os.Getpid() {
		return fmt.Errorf("PID %d is this process: %w", pid, ErrNotDoltSQLServer)
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	args := h.ProcessArgs(pid)
	if len(args) == 0 {
		return fmt.Errorf("cannot read the command line of PID %d: %w", pid, ErrIdentityUnverified)
	}
	if !util.IsDoltSQLServerArgs(args) {
		return fmt.Errorf("PID %d (command: %q): %w", pid, strings.Join(args, " "), ErrNotDoltSQLServer)
	}
	return nil
}

// VerifyDoltSQLServerPID is (*host).VerifyDoltSQLServerPID on the real machine.
func VerifyDoltSQLServerPID(pid int) error {
	return std.VerifyDoltSQLServerPID(pid)
}

// ErrOtherTownDolt means pid is a dolt sql-server whose data dir, config or
// working directory names a different town's: a pid file naming it is stale
// for this town, and this town must not signal it (gt-l9s6f).
var ErrOtherTownDolt = errors.New("dolt sql-server belongs to another town")

// VerifyTownDoltSQLServerPID returns nil only when pid is a running dolt
// sql-server serving townRoot's data directory. VerifyDoltSQLServerPID proves
// "some dolt"; a PID reused by another town's dolt passes that, and signaling
// it would take down a server this town does not own. Use this wherever the
// PID came from this town's own state (its pid file, IsRunning) and the intent
// is to stop THIS town's server.
//
// Paths that act on whatever holds this town's port (evictPortSquatter, the
// imposter kill in KillImposters) keep VerifyDoltSQLServerPID: a foreign dolt
// on our port is what they exist to remove.
//
// Ownership uses the same evidence as IsRunning (doltProcessMatchesTown:
// --data-dir, then --config, then cwd, then the state file). A dolt with none
// of it readable is ErrIdentityUnverified, not ErrOtherTownDolt: nothing shows
// it is foreign. Like VerifyDoltSQLServerPID it does nothing extra on Windows,
// where there is no argv or cwd to read.
func (h *host) VerifyTownDoltSQLServerPID(townRoot string, pid int) error {
	if err := h.VerifyDoltSQLServerPID(pid); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	config := h.DefaultConfig(townRoot)
	owner := h.doltProcessOwnerPath(townRoot, pid)
	if owner == "" {
		return fmt.Errorf("cannot tell which town PID %d serves (no readable data-dir, config or cwd): %w", pid, ErrIdentityUnverified)
	}
	if !h.doltProcessMatchesTown(townRoot, pid, config) {
		return fmt.Errorf("PID %d serves %s, not %s: %w", pid, owner, config.DataDir, ErrOtherTownDolt)
	}
	return nil
}

// VerifyTownDoltSQLServerPID is (*host).VerifyTownDoltSQLServerPID on the real machine.
func VerifyTownDoltSQLServerPID(townRoot string, pid int) error {
	return std.VerifyTownDoltSQLServerPID(townRoot, pid)
}

// IsStalePIDFileErr reports whether a Verify*DoltSQLServerPID error proves the
// pid file that named the PID is stale for this town: the PID is not dolt, or
// is another town's dolt. ErrIdentityUnverified is not proof of anything.
func IsStalePIDFileErr(err error) bool {
	return errors.Is(err, ErrNotDoltSQLServer) || errors.Is(err, ErrOtherTownDolt)
}

// killVerifiedDolt SIGKILLs pid only if it is still a verified dolt
// sql-server at this moment. Used for every force-kill so neither a first
// SIGKILL nor an escalation after a wait can land on a reused PID.
func (h *host) killVerifiedDolt(pid int) error {
	return h.killVerified(pid, h.VerifyDoltSQLServerPID(pid))
}

// killTownDolt is killVerifiedDolt for a PID that must be this town's own
// server (VerifyTownDoltSQLServerPID).
func (h *host) killTownDolt(townRoot string, pid int) error {
	return h.killVerified(pid, h.VerifyTownDoltSQLServerPID(townRoot, pid))
}

func (h *host) killVerified(pid int, verifyErr error) error {
	if verifyErr != nil {
		return verifyErr
	}
	return h.signalProcess(pid, syscall.SIGKILL)
}

// stopOrphanedServer stops a server IsRunning reported whose data directory
// is gone, and reports whether it is gone afterwards. When Stop refuses or
// fails it force-kills — but only a verified dolt of this town. A PID that is
// not this town's dolt means the pid file is stale: it is removed and nothing
// is signaled (gt-p7zy0, gt-l9s6f). A kill that leaves the process alive is
// not a stop.
func (h *host) stopOrphanedServer(townRoot string, pid int) bool {
	if stopErr := h.Stop(townRoot); stopErr == nil {
		return true
	}
	if pid <= 0 {
		return false
	}
	if err := h.killTownDolt(townRoot, pid); err != nil {
		h.warnf("Warning: not force-killing PID %d: %v\n", pid, err)
		if IsStalePIDFileErr(err) {
			_ = os.Remove(h.DefaultConfig(townRoot).PidFile)
		}
		return false
	}
	h.wait(100 * time.Millisecond)
	return !h.processAlive(pid)
}

// evictPortSquatter force-kills a dolt holding port that IsRunning did not
// claim for this town. Anything not provably dolt is left alone, and the
// start then fails on the busy port with a clear message (gt-p7zy0).
// Returns the PID it acted on, or 0.
func (h *host) evictPortSquatter(port int) int {
	squatterPID := h.findDoltServerOnPort(port)
	if squatterPID <= 0 {
		return 0
	}
	if err := h.VerifyDoltSQLServerPID(squatterPID); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: port %d is held by PID %d, not killing it: %v\n", port, squatterPID, err)
		return 0
	}
	fmt.Fprintf(os.Stderr, "Warning: port %d held by unowned dolt process (PID %d) — killing before start\n", port, squatterPID)
	_ = h.killVerifiedDolt(squatterPID)
	if err := h.waitForPortRelease(port, 5*time.Second); err != nil {
		// Kill didn't work, try again — re-verified inside killVerifiedDolt.
		_ = h.killVerifiedDolt(squatterPID)
		if err := h.waitForPortRelease(port, 3*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: port %d still occupied after killing PID %d: %v\n", port, squatterPID, err)
		}
	}
	return squatterPID
}

// CheckPortAvailable verifies that a TCP port is free for use as a Dolt server.
// Returns a user-friendly error if the port is already in use.
func (h *host) CheckPortAvailable(port int) error {
	return h.checkPortAvailable(port)
}

// CheckPortAvailable is (*host).CheckPortAvailable on the real machine.
func CheckPortAvailable(port int) error {
	return std.CheckPortAvailable(port)
}

// PortHolder returns the PID and data directory of the process holding port.
// Returns (0, "") if the port is free or the holder cannot be identified.
// Note: data directory is only available when townRoot context is known;
// without it, returns PID only (ZFC fix: gt-utuk).
func (h *host) PortHolder(port int) (pid int, dataDir string) {
	pid = h.findDoltServerOnPort(port)
	if pid <= 0 {
		return 0, ""
	}
	if dataDir = h.GetDoltDataDirFromProcess(pid); dataDir != "" {
		return pid, dataDir
	}
	if configPath := h.getDoltConfigPathFromProcess(pid); configPath != "" {
		if filepath.Base(configPath) == "config.yaml" {
			return pid, filepath.Dir(configPath)
		}
		return pid, configPath
	}
	if cwd := h.getProcessCWD(pid); cwd != "" {
		return pid, cwd
	}
	return pid, ""
}

// PortHolder is (*host).PortHolder on the real machine.
func PortHolder(port int) (pid int, dataDir string) {
	return std.PortHolder(port)
}

// FindFreePort returns the first free TCP port at or above startFrom.
// Returns 0 if no free port is found within 100 attempts.
func (h *host) FindFreePort(startFrom int) int {
	for port := startFrom; port < startFrom+100; port++ {
		if h.portFree(port) == nil {
			return port
		}
	}
	return 0
}

// FindFreePort is (*host).FindFreePort on the real machine.
func FindFreePort(startFrom int) int {
	return std.FindFreePort(startFrom)
}

func (h *host) checkPortAvailable(port int) error {
	if err := h.portFree(port); err != nil {
		// Try to identify who holds the port
		detail := ""
		if pid := h.findDoltServerOnPort(port); pid > 0 {
			detail = fmt.Sprintf("\nPort is held by PID %d", pid)
		}
		return fmt.Errorf("port %d is already in use.%s\n"+
			"If you're running multiple Gas Town instances, each needs a unique Dolt port.\n"+
			"Set the town's port with:\n"+
			"  gt config set dolt.port <port>", port, detail)
	}
	return nil
}

// waitForPortRelease polls until the given port is free or the timeout expires.
// Used after killing an imposter to ensure the port is available before starting
// the canonical server, avoiding the race where a dying process still holds the port.
func (h *host) waitForPortRelease(port int, timeout time.Duration) error {
	deadline := h.clockNow().Add(timeout)
	for h.clockNow().Before(deadline) {
		if h.portFree(port) == nil {
			return nil
		}
		h.wait(250 * time.Millisecond)
	}
	return fmt.Errorf("port %d not released within %s", port, timeout)
}

// writeServerConfig writes a managed Dolt config.yaml from the Config struct.
// This ensures all required settings (especially connection timeouts) are always
// present when the server starts. The file is overwritten on each start to prevent
// configuration drift, atomically, so a reader never sees a partial file.
func writeServerConfig(config *Config, configPath string) error {
	// Build the listener host entry. Omit it when empty to use Dolt's default
	// (binds to all interfaces), which is the backward-compatible behavior.
	hostLine := ""
	if config.Host != "" {
		hostLine = fmt.Sprintf("\n  host: %s", config.Host)
	}

	// Build timeout entries. Omit when 0 to use Dolt's defaults (not recommended).
	readTimeoutLine := ""
	if config.ReadTimeoutMs > 0 {
		readTimeoutLine = fmt.Sprintf("\n  read_timeout_millis: %d", config.ReadTimeoutMs)
	}
	writeTimeoutLine := ""
	if config.WriteTimeoutMs > 0 {
		writeTimeoutLine = fmt.Sprintf("\n  write_timeout_millis: %d", config.WriteTimeoutMs)
	}

	maxConnLine := ""
	if config.MaxConnections > 0 {
		maxConnLine = fmt.Sprintf("\n  max_connections: %d", config.MaxConnections)
	}
	eventSchedulerLine := "  event_scheduler: \"OFF\"\n"
	if strings.EqualFold(config.EventScheduler, "omit") {
		eventSchedulerLine = ""
	} else if strings.TrimSpace(config.EventScheduler) != "" {
		eventSchedulerLine = fmt.Sprintf("  event_scheduler: %q\n", strings.ToUpper(strings.TrimSpace(config.EventScheduler)))
	}
	systemVariablesBlock := "\nsystem_variables:\n  dolt_stats_enabled: 0\n"
	if strings.EqualFold(config.DoltStatsEnabled, "omit") {
		systemVariablesBlock = ""
	} else if strings.TrimSpace(config.DoltStatsEnabled) != "" {
		systemVariablesBlock = fmt.Sprintf("\nsystem_variables:\n  dolt_stats_enabled: %s\n", strings.TrimSpace(config.DoltStatsEnabled))
	}

	// Non-blocking storage GC keeps the managed sql-server's RSS bounded (hq-excy9g);
	// enabled by default. operational.dolt.auto_gc=off (or false/0/disabled) turns it
	// off at runtime (next Dolt restart) without a source revert+rebuild — the escape
	// hatch given the old blocking-GC lockup history. Dolt's non-blocking auto-GC is
	// default-on since 1.75.
	autoGcBlock := fmt.Sprintf("  auto_gc_behavior:\n    enable: true\n    archive_level: %d\n", doltAutoGCArchiveLevel)
	if v := strings.ToLower(strings.TrimSpace(config.AutoGC)); v == "off" || v == "false" || v == "0" || v == "disabled" {
		autoGcBlock = fmt.Sprintf("  auto_gc_behavior:\n    enable: false\n    archive_level: %d\n", doltAutoGCArchiveLevel)
	}

	// Dolt expands environment references anywhere in this file, comments
	// included, and refuses to start on an unset one: the template must never
	// contain a dollar sign (gt-y3pgh.2.4 put one in a comment and every
	// fresh start failed).
	content := fmt.Sprintf(`# Dolt SQL server configuration — managed by Gas Town (gt dolt start)
# Do not edit manually; changes are overwritten on each server start.
# The listener comes from mayor/town.json (gt config set dolt.port).
# To customize the rest, set operational.dolt in settings/config.json: the
# Dolt user, log level, idle-session timeout, time zone, event scheduler
# (OFF, ON, omit), stats (0, 1, omit) and auto GC (on, off).
# The Dolt password is operational.dolt.password, a reference to a variable in
# settings/daemon.env; it is never written to this file.

log_level: %s

listener:
  port: %d%s%s%s%s

data_dir: "%s"

behavior:
  dolt_transaction_commit: false
%s%s%s`,
		config.LogLevel,
		config.Port,
		hostLine,
		maxConnLine,
		readTimeoutLine,
		writeTimeoutLine,
		filepath.ToSlash(config.DataDir),
		eventSchedulerLine,
		autoGcBlock,
		systemVariablesBlock,
	)

	// Written atomically: townconfig reads this file strictly, so a reader
	// must never see a half-written config (C5).
	return atomicfile.WriteFile(configPath, []byte(content), 0600)
}

// sqlPingTimeout bounds one SQL ping: the status read IsRunning makes in
// container mode and one attempt of Start's wait for the container's listener.
const sqlPingTimeout = 2 * time.Second

// pingSQL opens a MySQL connection to config's listener and pings it. TCP
// reachability alone would accept a port forward whose container is not up, or
// a foreign server on the port; the driver's ping asks the server itself.
func (h *host) pingSQL(config *Config) error {
	dsn, err := config.tcpDSN()
	if err != nil {
		return err
	}
	db, err := h.openMySQL(dsn + "?timeout=2s&readTimeout=2s&writeTimeout=2s")
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), sqlPingTimeout)
	defer cancel()
	return db.PingContext(ctx)
}

// The bounds on Start's wait for a container it just started. A container
// boots Dolt for every database it serves, so the budget grows with the
// database directories the data dir holds, with a floor for a cold container
// start and a ceiling so a wedged container fails the command instead of
// hanging it.
const (
	externalContainerStartFloor = 30 * time.Second
	externalContainerStartPerDB = 5 * time.Second
	externalContainerStartCap   = 5 * time.Minute
	externalContainerStartPoll  = 500 * time.Millisecond
)

// doltStopGracePeriod is the window Stop gives a Dolt server to flush and
// exit. On the host it is the wait for the SIGTERM'd process; in container mode
// it is docker stop's -t. A SIGKILL mid-journal-write needs dolt fsck.
const doltStopGracePeriod = 5 * time.Second

// externalStartTimeout is how long Start waits for the container's listener:
// externalContainerStartFloor, grown by externalContainerStartPerDB per
// database directory and capped at externalContainerStartCap.
func externalStartTimeout(dataDir string) time.Duration {
	timeout := time.Duration(countDoltDatabases(dataDir)) * externalContainerStartPerDB
	if timeout < externalContainerStartFloor {
		timeout = externalContainerStartFloor
	}
	if timeout > externalContainerStartCap {
		timeout = externalContainerStartCap
	}
	return timeout
}

// startExternalContainer starts the named Docker container and waits, bounded,
// until its Dolt listener answers a SQL ping. It never spawns dolt sql-server,
// writes a pid file or signals a process: the container owns its server, and
// docker is the only thing gt asks to change its state (gt-xeb1x).
func (h *host) startExternalContainer(config *Config, name string) error {
	if config.Port == 0 {
		return fmt.Errorf("dolt.external_container = %q names a Dolt container, but %w", name, ErrNoEndpoint)
	}
	if _, err := h.exec(exec.Command("docker", "start", name)); err != nil {
		if status := exitCode(err); status >= 0 {
			// A non-zero exit is any reason docker refuses the start — no such
			// container, a port clash, an engine that is down — so the message
			// names both checks instead of asserting the container is missing
			// (gt-0v0bg). docker's stderr is not repeated: it can carry host
			// detail, and it is not needed to act.
			return fmt.Errorf("docker start %s exited with status %d: check that dolt.external_container names a container that exists and that Docker can start it", name, status)
		}
		return fmt.Errorf("running docker start %s: the docker command could not be run", name)
	}

	timeout := externalStartTimeout(config.DataDir)
	deadline := h.clockNow().Add(timeout)
	for {
		if err := h.pingSQL(config); err == nil {
			return nil
		}
		remaining := deadline.Sub(h.clockNow())
		if remaining <= 0 {
			return fmt.Errorf("Dolt container %q started but did not answer a SQL ping at %s within %v; check that dolt.external_container names this container and that the town's port reaches it (docker logs %s)", name, config.HostPort(), timeout, name)
		}
		wait := externalContainerStartPoll
		if wait > remaining {
			wait = remaining
		}
		h.wait(wait)
	}
}

// stopExternalContainer stops the named Docker container through docker stop,
// with doltStopGracePeriod as the grace the server gets to exit.
func (h *host) stopExternalContainer(name string) error {
	grace := strconv.Itoa(int(doltStopGracePeriod / time.Second))
	if _, err := h.exec(exec.Command("docker", "stop", "-t", grace, name)); err != nil {
		if status := exitCode(err); status >= 0 {
			return fmt.Errorf("docker stop %s exited with status %d: dolt.external_container names this container", name, status)
		}
		return fmt.Errorf("running docker stop %s: the docker command could not be run", name)
	}
	return nil
}

// containerRunningState asks docker whether the named container is running.
// A successful read that says stopped returns (false, nil); a failed or
// uninterpretable read is an error, never a stopped answer, so a caller that
// heals a town cannot act on a state it cannot see (gt-0v0bg).
func (h *host) containerRunningState(name string) (bool, error) {
	// A hung docker fails the read at the probe deadline rather than blocking
	// the daemon's health tick.
	out, err := h.probe("docker", "inspect", "-f", "{{.State.Running}}", name)
	if err != nil {
		return false, fmt.Errorf("reading Dolt container %q state: %w", name, err)
	}
	switch strings.TrimSpace(string(out)) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	// The output is not repeated: it can carry host detail and is not needed
	// to act.
	return false, fmt.Errorf("reading Dolt container %q state: docker inspect did not print the container's running state", name)
}

// ContainerRunning reports whether the town's Dolt container is running, as
// docker inspect reports it. A town with no dolt.external_container, or a
// setting that does not parse, is an error: this answers only for a container
// town (gt-0v0bg).
func ContainerRunning(townRoot string) (bool, error) {
	return std.ContainerRunning(townRoot)
}

// ContainerRunning is ContainerRunning on this host.
func (h *host) ContainerRunning(townRoot string) (bool, error) {
	name, err := h.DefaultConfig(townRoot).ExternalContainerSetting()
	if err != nil {
		return false, err
	}
	if name == "" {
		return false, errors.New("no dolt.external_container is set")
	}
	return h.containerRunningState(name)
}

// Start starts the Dolt SQL server. It refuses while the town's Dolt pause
// marker holds (gt-8z769.2): the pause owner removes the marker before it
// brings the server back.
//
// A town that sets dolt.external_container starts its Docker container instead
// of a host process (gt-xeb1x).
func (h *host) Start(townRoot string) error {
	if p := doltpause.Current(townRoot, h.clockNow()); p != nil {
		return &doltpause.Error{Marker: *p}
	}
	config := h.DefaultConfig(townRoot)
	if name, err := config.ExternalContainerSetting(); err != nil {
		return err
	} else if name != "" {
		return h.startExternalContainer(config, name)
	}
	if config.Port == 0 {
		return ErrNoEndpoint
	}

	// Ensure daemon directory exists
	daemonDir := filepath.Dir(config.LogFile)
	if err := os.MkdirAll(daemonDir, 0755); err != nil {
		return fmt.Errorf("creating daemon directory: %w", err)
	}

	// Acquire exclusive lock to prevent concurrent starts (same pattern as gt daemon).
	// If the lock is held, retry briefly — the holder may be finishing up. If still
	// held after retries, check if the holding process is alive. (gt-tosjp)
	lockFile := filepath.Join(daemonDir, "dolt.lock")
	fileLock := flock.New(lockFile)
	locked, err := fileLock.TryLock()
	if err != nil {
		// Lock file may be corrupted — remove and retry once
		_ = os.Remove(lockFile)
		locked, err = fileLock.TryLock()
		if err != nil {
			return fmt.Errorf("acquiring lock: %w", err)
		}
	}
	if !locked {
		// Scale the retry window by the number of databases: each database takes
		// ~5s to initialize. Clamp between 15s and 120s to handle both small and
		// large installs. (gt-nkn: fix thundering herd)
		numDBs := countDoltDatabases(config.DataDir)
		lockTimeout := time.Duration(numDBs) * 5 * time.Second
		if lockTimeout < 15*time.Second {
			lockTimeout = 15 * time.Second
		}
		if lockTimeout > 120*time.Second {
			lockTimeout = 120 * time.Second
		}
		interval := 500 * time.Millisecond
		deadline := h.clockNow().Add(lockTimeout)
		for h.clockNow().Before(deadline) {
			h.wait(interval)
			locked, err = fileLock.TryLock()
			if err == nil && locked {
				break
			}
		}
		if !locked {
			// Still locked after the full timeout. Before force-removing the lock,
			// check if Dolt is already running — the lock holder may have finished
			// starting Dolt successfully. If so, return nil instead of spawning a
			// duplicate server. (gt-nkn: fix thundering herd)
			if already, _, _ := h.IsRunning(townRoot); already {
				return nil
			}
			// POSIX flocks auto-release on process death, so a lock still held
			// after the whole retry window belongs to a live process: a slow
			// start, not a stale lock. Unlinking the file and locking a fresh
			// inode would let two starts run at once, so give up and leave the
			// lock alone (gt-dicyp, supersedes gt-tosjp's forced removal).
			return fmt.Errorf("another gt dolt start is in progress (dolt.lock held for >%s); retry once it finishes", lockTimeout.Round(time.Second))
		}
	}
	defer func() { _ = fileLock.Unlock() }()

	// Stop idle-monitor processes first. These background processes auto-spawn
	// rogue Dolt servers and will immediately respawn an imposter if we kill
	// one without stopping the monitors. (gt-restart-race fix)
	if stopped := h.StopIdleMonitors(townRoot); stopped > 0 {
		fmt.Fprintf(os.Stderr, "Stopped %d idle-monitor process(es)\n", stopped)
		// Brief pause to let spawned rogue processes settle
		h.wait(200 * time.Millisecond)
	}

	// Check if already running (checks both PID file AND port)
	running, pid, err := h.IsRunning(townRoot)
	if err != nil {
		return fmt.Errorf("checking server status: %w", err)
	}

	// If IsRunning returns false, the port may still be held by a dolt process
	// that doesn't match this town's ownership (e.g., a leftover from an old
	// town setup started with different flags). IsRunning's ownership check
	// correctly returns false, but we need to evict the squatter before we can
	// bind the port. (fix: start-kills-unowned-port-holder)
	if !running {
		h.evictPortSquatter(config.Port)
	}

	if running {
		// If data directory doesn't exist, a server gt owns is orphaned (e.g.,
		// user deleted ~/gt and re-ran gt install). Stop it so we can start
		// fresh. Only a local PID is gt's to stop: a server reached over TCP
		// alone (a container port forward, a remote host) is the town's live
		// endpoint, and a stop that did not take leaves it holding that
		// endpoint — neither may fall through to a second server (gt-8oc5pa,
		// gt-rfxs85).
		if _, statErr := os.Stat(config.DataDir); os.IsNotExist(statErr) {
			if pid <= 0 {
				h.warnf("Warning: the Dolt endpoint answers at port %d but data directory %s does not exist and gt owns no local process to stop; keeping it\n", config.Port, config.DataDir)
				return nil
			}
			h.warnf("Warning: Dolt server (PID %d) is running but data directory %s does not exist — stopping orphaned server\n", pid, config.DataDir)
			if !h.stopOrphanedServer(townRoot, pid) {
				return fmt.Errorf("orphaned Dolt server (PID %d) did not stop; not starting a second server on port %d", pid, config.Port)
			}
			// Stopped: fall through to start a new server
		} else {
			// Server is running with valid data dir — check if it's an imposter
			// (e.g., bd launched its own dolt server from a different data directory).
			identity := h.VerifyServerDataDir(townRoot)
			if identity.IsUnknown() && errors.Is(identity.Err(), ErrExpectedDatabasesUnreadable) {
				// A restart cannot fix an unreadable data directory, so this
				// one Unknown keeps the server rather than killing it — said
				// out loud instead of read as Pass.
				fmt.Fprintf(os.Stderr, "Warning: could not verify Dolt server identity, keeping it: %v\n", identity.Err())
				identity = guard.Pass()
			}
			if identity.IsFail() {
				fmt.Fprintf(os.Stderr, "Warning: running Dolt server (PID %d) is an imposter — killing and restarting\n", pid)
				if killErr := h.KillImposters(townRoot); killErr != nil {
					fmt.Fprintf(os.Stderr, "Warning: failed to kill imposter: %v\n", killErr)
				}
				// Wait for port to be released, with retry
				if err := h.waitForPortRelease(config.Port, 5*time.Second); err != nil {
					fmt.Fprintf(os.Stderr, "Warning: port %d still occupied after imposter kill: %v\n", config.Port, err)
				}
				// Fall through to start a new server
			} else if identity.IsUnknown() {
				// Verification failed but server is suspicious — log and try to kill
				fmt.Fprintf(os.Stderr, "Warning: could not verify Dolt server identity: %v — killing and restarting\n", identity.Err())
				if killErr := h.KillImposters(townRoot); killErr != nil {
					fmt.Fprintf(os.Stderr, "Warning: failed to kill imposter: %v\n", killErr)
				}
				if err := h.waitForPortRelease(config.Port, 5*time.Second); err != nil {
					fmt.Fprintf(os.Stderr, "Warning: port %d still occupied after imposter kill: %v\n", config.Port, err)
				}
			} else {
				if changed, refreshErr := h.refreshPIDStateFromLiveInfo(townRoot, config, pid); refreshErr != nil {
					fmt.Fprintf(os.Stderr, "Warning: could not refresh Dolt PID state: %v\n", refreshErr)
				} else if changed {
					fmt.Printf("Refreshed stale Dolt PID state (actual %d)\n", pid)
				}
				return nil // already running and legitimate — idempotent success
			}
		}
	}

	// Ensure data directory exists
	if err := os.MkdirAll(config.DataDir, 0755); err != nil {
		return fmt.Errorf("creating data directory: %w", err)
	}

	// Quarantine corrupted/phantom database dirs before server launch.
	// WARNING: DO NOT remove, delete, or modify files inside Dolt's .dolt/
	// directory — including noms/LOCK files. These are Dolt-internal files.
	// Removing them WILL cause unrecoverable data corruption and data loss.
	// Dolt manages these files itself; external interference is never safe.
	//
	// Previously this section quarantined/removed database dirs with missing
	// noms/manifest and cleaned up stale .dolt/noms/LOCK files. Both operations
	// manipulated Dolt-internal state and risked data corruption. Dolt handles
	// its own lock files and database integrity on startup.

	databases, _ := h.ListDatabases(townRoot)

	// Open log file
	logFile, err := os.OpenFile(config.LogFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("opening log file: %w", err)
	}

	// Remove stale Unix socket left behind by a previous Dolt crash.
	// Dolt creates /tmp/mysql.sock by default; if not cleaned up, the
	// next start emits "unix socket set up failed: file already in use"
	// and falls back to TCP-only. (GH#2687)
	h.cleanStaleDoltSocket()

	// Validate port is available before starting (catches multi-town port conflicts)
	if err := h.checkPortAvailable(config.Port); err != nil {
		logFile.Close()
		return err
	}

	// Clean stale Unix socket from prior crash. Dolt creates /tmp/mysql.sock by
	// default (or a port-specific variant). If the server crashed, the socket
	// file persists and Dolt warns "unix socket set up failed: file already in
	// use". It goes through the lsof check (cleanStaleSocket): a socket some
	// other process holds — an unrelated mysqld bound to port 3306, say — must
	// survive a start. (G5, gh-2687)
	socketPath := "/tmp/mysql.sock"
	if config.Port != 3306 {
		socketPath = fmt.Sprintf("/tmp/mysql.%d.sock", config.Port)
	}
	h.cleanStaleSocket(socketPath)

	// Always write a managed config.yaml from the Config struct before starting.
	// This ensures critical settings (especially read/write timeouts) are always
	// present, preventing CLOSE_WAIT accumulation from abandoned connections.
	// The config file uses --config so all settings come from this file; CLI flags
	// are ignored by dolt when --config is used.
	configPath := filepath.Join(config.DataDir, "config.yaml")
	if err := writeServerConfig(config, configPath); err != nil {
		logFile.Close()
		return fmt.Errorf("writing Dolt config: %w", err)
	}
	cmd := NewSQLServerCommand("dolt", config.DataDir, configPath)
	cmd.Env = h.environ()
	cmd.Env = doltSQLServerEnv(cmd.Environ()) // as NewSQLServerCommand, over h's environment
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	// Detach from terminal and put dolt in its own process group so that
	// signals sent to the parent process group (e.g. SIGHUP when the caller
	// calls syscall.Exec to become tmux) don't reach the dolt server.
	cmd.Stdin = nil
	setProcessGroup(cmd)

	server, err := h.startProcess(cmd)
	if err != nil {
		if closeErr := logFile.Close(); closeErr != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to close dolt log file: %v\n", closeErr)
		}
		return fmt.Errorf("starting Dolt server: %w", err)
	}
	serverPID := server.pid

	// Close log file in parent (child has its own handle)
	if closeErr := logFile.Close(); closeErr != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to close dolt log file: %v\n", closeErr)
	}

	// Write PID file
	if err := os.WriteFile(config.PidFile, []byte(strconv.Itoa(serverPID)), 0644); err != nil {
		// Try to kill the process we just started
		_ = h.signalProcess(serverPID, syscall.SIGKILL)
		return fmt.Errorf("writing PID file: %w", err)
	}

	// Save state
	state := &State{
		Running:   true,
		PID:       serverPID,
		Port:      config.Port,
		StartedAt: h.clockNow(),
		DataDir:   config.DataDir,
		Databases: databases,
	}
	if err := SaveState(townRoot, state); err != nil {
		// Non-fatal - server is still running
		fmt.Fprintf(os.Stderr, "Warning: failed to save state: %v\n", err)
	}

	// Wait for the server to be accepting connections, not just alive.
	// We check process liveness directly via signal(0) rather than calling
	// IsRunning, because IsRunning removes the PID file when the process is
	// alive but not yet listening — treating a starting-up process as stale.
	// On systems with slow storage (CSI/NFS), dolt can take 1-2s to bind its
	// port, well past the first 500ms check. By checking the started PID
	// we detect true process death without the PID-file side effect.
	//
	// The number of attempts scales with the database count: each database
	// adds ~1s of startup overhead (LevelDB compaction, stats loading, etc.).
	// We allow 5s per database so that workspaces with many rigs don't time
	// out before Dolt finishes initializing.
	dbCount := len(databases)
	if dbCount < 1 {
		dbCount = 1
	}
	maxAttempts := dbCount * 10 // 10 × 500ms = 5s per database
	var lastErr error
	tcpReachable := false
	for attempt := 0; attempt < maxAttempts; attempt++ {
		h.wait(500 * time.Millisecond)

		// A child that exited is dead even while it is still an unreaped
		// zombie, which processAlive reports as alive: exited() sees the
		// reap (gt-fpunm).
		if server.exited() || !h.processAlive(serverPID) {
			return startupDeathError(config, server)
		}

		if !tcpReachable {
			if err := h.CheckServerReachable(townRoot); err != nil {
				lastErr = err
				continue
			}
			tcpReachable = true
		}

		// TCP listener is up. Verify that the expected on-disk databases are
		// actually being served before declaring success. Without this check
		// h.Start() can return on the first iteration where Dolt has bound its
		// port but is still discovering/loading databases — leaving callers
		// (and waiting agents) connected to a server that only exposes
		// information_schema and mysql. Symptom: gt down + gt up cycle leaves
		// SHOW DATABASES showing no rig databases until the user manually
		// runs gt dolt stop + gt dolt start. (gt-nq1)
		if len(databases) == 0 {
			h.applyWaitTimeout(townRoot, config) // Best-effort; see gh-3623.
			h.applyTimeZone(townRoot, config)    // Best-effort; see hq-57jr8.
			return nil                           // Nothing to verify — fresh install or empty data dir
		}
		_, missing, verifyErr := h.VerifyDatabases(townRoot)
		if verifyErr != nil {
			lastErr = fmt.Errorf("verifying databases: %w", verifyErr)
			continue
		}
		if len(missing) == 0 {
			h.applyWaitTimeout(townRoot, config) // Best-effort; see gh-3623.
			h.applyTimeZone(townRoot, config)    // Best-effort; see hq-57jr8.
			return nil                           // Server is up and serving every expected database
		}
		lastErr = fmt.Errorf("server is reachable but %d/%d databases not yet served (missing: %v)",
			len(missing), len(databases), missing)
	}

	totalTimeout := time.Duration(dbCount) * 5 * time.Second
	if !tcpReachable {
		return fmt.Errorf("Dolt server process started (PID %d) but not accepting connections after %v (%d databases × 5s): %w\nCheck logs with: gt dolt logs", serverPID, totalTimeout, dbCount, lastErr)
	}
	return fmt.Errorf("Dolt server process started (PID %d) and is reachable, but databases failed to load after %v (%d databases × 5s): %w\nRecovery: gt dolt stop && gt dolt start\nCheck logs with: gt dolt logs", serverPID, totalTimeout, dbCount, lastErr)
}

// startupLogTailLines bounds the dolt log tail a startup-death error carries.
const startupLogTailLines = 20

// startupDeathError reports a dolt sql-server that exited during startup,
// naming the exit status and the tail of the log it wrote, so the cause (a
// rejected config, a taken port) is in the message instead of behind a
// separate 'gt dolt logs' (gt-fpunm).
func startupDeathError(config *Config, proc *startedProcess) error {
	var b strings.Builder
	fmt.Fprintf(&b, "Dolt server process (PID %d) died during startup", proc.pid)
	if err := proc.waitErr(); err != nil {
		b.WriteString(": " + err.Error())
	}
	if tail := readLogTail(config.LogFile, startupLogTailLines); tail != "" {
		b.WriteString("\n" + tail)
	}
	b.WriteString("\nCheck logs with: gt dolt logs")
	return errors.New(b.String())
}

// logTailBytes bounds how much of a log's end readLogTail reads, so a
// long-lived dolt.log never costs a full read.
const logTailBytes = 8 << 10

// readLogTail returns the last n lines of the file at path, or "" when it
// cannot be read. A tail that starts mid-line (the file is longer than
// logTailBytes) drops the partial first line.
func readLogTail(path string, n int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	partial := false
	if size := info.Size(); size > logTailBytes {
		if _, err := f.Seek(size-logTailBytes, io.SeekStart); err != nil {
			return ""
		}
		partial = true
	}
	buf, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	text := string(buf)
	if partial {
		i := strings.IndexByte(text, '\n')
		if i < 0 {
			return "" // the last 8KiB is one line: no whole line to show
		}
		text = text[i+1:]
	}
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n") + "\n"
}

// Start is (*host).Start on the real machine.
func Start(townRoot string) error {
	return std.Start(townRoot)
}

// StartWithEnv is Start with env added to the environment of the sql-server it
// starts, without writing the process environment. The server's config comes
// from town settings, not from env (gt-y3pgh.2.4).
func StartWithEnv(townRoot string, env map[string]string) error {
	return std.withEnv(env).Start(townRoot)
}

// WARNING: DO NOT remove, delete, or modify files inside Dolt's .dolt/
// directory — including noms/LOCK files. These are Dolt-internal files.
// Removing them WILL cause unrecoverable data corruption and data loss.
// Dolt manages these files itself; external interference is never safe.
//
// cleanupStaleDoltLock previously removed stale .dolt/noms/LOCK files.
// This was unsafe — Dolt manages its own lock files on startup.

// DefaultDoltSocketPath is the default Unix socket Dolt creates.
const DefaultDoltSocketPath = "/tmp/mysql.sock"

// cleanStaleDoltSocket removes the default Unix socket file that Dolt creates
// at /tmp/mysql.sock. After a crash, this file lingers and prevents the next
// server start from binding the Unix socket, causing a warning and TCP-only
// fallback.
func (h *host) cleanStaleDoltSocket() {
	h.cleanStaleSocket(DefaultDoltSocketPath)
}

// cleanStaleSocket removes a Unix socket file if it exists and no process
// currently holds it open.
func (h *host) cleanStaleSocket(socketPath string) {
	if _, err := os.Stat(socketPath); os.IsNotExist(err) {
		return
	}

	// Check if any process holds the socket open. A probe that cannot answer
	// (lsof missing, or one that timed out) is not an exit code 1, so the
	// socket stays: removing one another process is using breaks that process.
	if _, err := h.probe("lsof", socketPath); err != nil {
		// lsof exit code 1 = no process holds it → stale, safe to remove
		if exitCode(err) == 1 {
			fmt.Fprintf(os.Stderr, "Removing stale Unix socket: %s\n", socketPath)
			_ = os.Remove(socketPath)
		}
	}
	// If lsof succeeds (exit 0), a process is using it — leave it alone.
}

// drainConnectionsBeforeStop waits for active queries to complete before SIGTERM,
// reducing the nbs_manifest race window in Dolt's NomsBlockStore.Close() (gt-9bxzs).
//
// Dolt panics (Fatalf) when SIGTERM arrives while a goroutine is mid-write on an
// nbs_manifest temp file. By waiting until no queries are in-flight, we shrink
// the window where SIGTERM hits live storage I/O. Non-fatal: if the drain times
// out or the server is unreachable, we proceed with SIGTERM anyway.
func (h *host) drainConnectionsBeforeStop(config *Config) {
	dsn, err := config.tcpDSN()
	if err != nil {
		// Non-fatal by design: the stop proceeds with SIGTERM, and the
		// warning names why no drain ran rather than connecting as the
		// default user.
		h.warnf("Warning: skipping the Dolt connection drain: %v\n", err)
		return
	}
	db, err := h.openMySQL(dsn + "?timeout=3s&readTimeout=5s&writeTimeout=5s")
	if err != nil {
		return
	}
	defer db.Close()
	db.SetConnMaxLifetime(5 * time.Second)
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Poll until only 1 connection remains (ours) or the drain window expires.
	// INFORMATION_SCHEMA.PROCESSLIST counts all server connections including ours.
	for {
		select {
		case <-ctx.Done():
			return // Drain window expired — proceed with SIGTERM
		default:
		}
		var count int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM INFORMATION_SCHEMA.PROCESSLIST").Scan(&count); err != nil {
			return // Server unreachable — proceed with SIGTERM
		}
		if count <= 1 {
			// Only our drain connection remains — safe to send SIGTERM
			return
		}
		h.wait(100 * time.Millisecond)
	}
}

// Stop stops the Dolt SQL server.
// Works for both servers started via gt dolt start AND externally-started servers.
//
// A town that sets dolt.external_container stops its Docker container instead
// of signaling a host process (gt-xeb1x).
func (h *host) Stop(townRoot string) error {
	config := h.DefaultConfig(townRoot)
	if name, err := config.ExternalContainerSetting(); err != nil {
		return err
	} else if name != "" {
		return h.stopExternalContainer(name)
	}

	running, pid, err := h.IsRunning(townRoot)
	if err != nil {
		return err
	}
	if !running {
		return fmt.Errorf("Dolt server is not running")
	}
	if pid <= 0 {
		// Reachable over TCP with no local process we can name (a Docker
		// port forward, a remote host): there is nothing we own to signal.
		return fmt.Errorf("Dolt server is reachable but has no verifiable local process to stop")
	}
	if err := h.VerifyTownDoltSQLServerPID(townRoot, pid); err != nil {
		return fmt.Errorf("refusing to stop PID %d: %w", pid, err)
	}

	// Drain active connections before stopping to reduce the nbs_manifest
	// race window inside Dolt's NomsBlockStore.Close(). Non-fatal: proceeds even
	// if drain times out (10s max). Skipped for remote servers (no local PID).
	if !config.IsRemote() {
		h.drainConnectionsBeforeStop(config)
	}

	// Send termination signal for graceful shutdown.
	if err := h.signalProcess(pid, syscall.SIGTERM); err != nil {
		return fmt.Errorf("sending termination signal: %w", err)
	}

	// Wait for graceful shutdown (dolt needs more time)
	for i := 0; i < 10; i++ {
		h.wait(500 * time.Millisecond)
		if !h.processAlive(pid) {
			break
		}
	}

	// Check if still running
	if h.processAlive(pid) {
		// Still running, force kill — re-verified: the PID may have exited
		// and been reused during the wait.
		killErr := h.killVerifiedDolt(pid)
		if killErr != nil {
			fmt.Fprintf(os.Stderr, "Warning: not force-killing PID %d: %v\n", pid, killErr)
		}
		// SIGKILL is asynchronous: give the kernel a moment, then look. A
		// server that is still alive must not be reported stopped, nor have
		// its pid file and state cleared, or the next Start or IsRunning no
		// longer knows who holds the data directory (gt-dicyp). A PID that is
		// provably no longer this town's dolt has been reused and is not ours
		// to wait on.
		for i := 0; i < 10 && h.processAlive(pid); i++ {
			h.wait(100 * time.Millisecond)
		}
		if h.processAlive(pid) && !IsStalePIDFileErr(killErr) {
			return fmt.Errorf("Dolt server (PID %d) is still running after SIGTERM and SIGKILL; pid file left in place", pid)
		}
	}

	// Clean up PID file
	_ = os.Remove(config.PidFile)

	// Update state - preserve historical info
	state, _ := LoadState(townRoot)
	if state == nil {
		state = &State{}
	}
	state.Running = false
	state.PID = 0
	_ = SaveState(townRoot, state)

	return nil
}

// Stop is (*host).Stop on the real machine.
func Stop(townRoot string) error {
	return std.Stop(townRoot)
}

// Restart stops and then starts the server: docker stop followed by docker
// start in container mode, Stop followed by Start on the host. An unusable
// dolt.external_container reaches the caller through Stop, which refuses it, so
// no restart can fall back to a host process (gt-xeb1x). A stopped host server
// has nothing to stop — use Start for it; docker stop, by contrast, is a no-op
// on a container already stopped.
func (h *host) Restart(townRoot string) error {
	if err := h.Stop(townRoot); err != nil {
		return err
	}
	return h.Start(townRoot)
}

// Restart is (*host).Restart on the real machine.
func Restart(townRoot string) error {
	return std.Restart(townRoot)
}

// GetConnectionString returns the MySQL connection string for the server.
// Use GetConnectionStringForRig for a specific database.
func (h *host) GetConnectionString(townRoot string) string {
	config := h.DefaultConfig(townRoot)
	return fmt.Sprintf("%s@tcp(%s)/", config.displayDSN(), config.HostPort())
}

// GetConnectionString is (*host).GetConnectionString on the real machine.
func GetConnectionString(townRoot string) string {
	return std.GetConnectionString(townRoot)
}

// GetConnectionStringForRig returns the MySQL connection string for a specific rig database.
func (h *host) GetConnectionStringForRig(townRoot, rigName string) string {
	config := h.DefaultConfig(townRoot)
	return fmt.Sprintf("%s@tcp(%s)/%s", config.displayDSN(), config.HostPort(), rigName)
}

// GetConnectionStringForRig is (*host).GetConnectionStringForRig on the real machine.
func GetConnectionStringForRig(townRoot, rigName string) string {
	return std.GetConnectionStringForRig(townRoot, rigName)
}

// displayDSN returns the user[:password] portion for display, masking any password.
func (c *Config) displayDSN() string {
	if c.Password != "" {
		return c.User + ":****"
	}
	return c.User
}

// dbCache deduplicates and caches SHOW DATABASES results to prevent the
// "thundering herd" problem where multiple concurrent callers each spawn a
// dolt sql subprocess. See GH#2180.
var dbCache = struct {
	mu       sync.Mutex
	result   []string
	err      error
	updated  time.Time
	inflight chan struct{} // non-nil when a fetch is in progress
}{} //nolint:gochecknoglobals // process-level cache, intentional

const dbCacheTTL = 30 * time.Second

// InvalidateDBCache clears the cached ListDatabases result, forcing the next
// call to re-query. Use after operations that change the database set (e.g.,
// CREATE DATABASE, DROP DATABASE, InitRig).
func InvalidateDBCache() {
	dbCache.mu.Lock()
	dbCache.result = nil
	dbCache.err = nil
	dbCache.updated = time.Time{}
	dbCache.mu.Unlock()
}

// ListDatabases returns the list of available rig databases.
// For local servers, scans the data directory on disk.
// For remote servers, queries SHOW DATABASES via SQL.
//
// Results are cached for 30 seconds and concurrent callers share a single
// in-flight query to avoid overwhelming the Dolt server (GH#2180).
func (h *host) ListDatabases(townRoot string) ([]string, error) {
	config := h.DefaultConfig(townRoot)

	if config.IsRemote() {
		return h.listDatabasesCached(config)
	}

	return listDatabasesLocal(config)
}

// ListDatabases is (*host).ListDatabases on the real machine.
func ListDatabases(townRoot string) ([]string, error) {
	return std.ListDatabases(townRoot)
}

// dbDirKind is how databaseDirState classifies one directory of a Dolt data dir.
type dbDirKind int

const (
	dbDirAbsent  dbDirKind = iota // no .dolt/ directory: not a database
	dbDirPhantom                  // .dolt/ without noms/manifest: loading it crashes the server
	dbDirValid                    // .dolt/noms/manifest present
)

// databaseDirState classifies <dataDir>/<name>. A phantom/corrupted .dolt/ dir
// (e.g., from DROP + catalog re-materialization) has .dolt/ but no
// noms/manifest. Only a missing path reads as absent or phantom; any other stat
// error is returned instead of being filed under either verdict.
func databaseDirState(dataDir, name string) (dbDirKind, error) {
	doltDir := filepath.Join(dataDir, name, ".dolt")
	if _, err := os.Stat(doltDir); err != nil {
		if os.IsNotExist(err) {
			return dbDirAbsent, nil
		}
		return dbDirAbsent, fmt.Errorf("stat %s: %w", doltDir, err)
	}
	manifest := filepath.Join(doltDir, "noms", "manifest")
	if _, err := os.Stat(manifest); err != nil {
		if os.IsNotExist(err) {
			return dbDirPhantom, nil
		}
		return dbDirPhantom, fmt.Errorf("stat %s: %w", manifest, err)
	}
	return dbDirValid, nil
}

// DataDirHasDatabase reports whether dataDir holds a loadable Dolt database
// named name: the rule listDatabasesLocal applies to every entry, so a phantom
// directory named after the database does not count. A directory it cannot
// stat counts as holding the database, because an unreadable path is not
// evidence of absence; the warning keeps that verdict from being silent.
func DataDirHasDatabase(dataDir, name string) bool {
	kind, err := databaseDirState(dataDir, name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: cannot read database %q in %s: %v\n", name, dataDir, err)
		return true
	}
	return kind == dbDirValid
}

// listDatabasesLocal scans the filesystem for valid Dolt database directories.
func listDatabasesLocal(config *Config) ([]string, error) {
	entries, err := os.ReadDir(config.DataDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var databases []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		kind, err := databaseDirState(config.DataDir, entry.Name())
		if err != nil {
			// Unreadable is not absent: keep the entry so one bad directory
			// does not fail the scan or hide the databases beside it.
			fmt.Fprintf(os.Stderr, "Warning: cannot read database %q: %v\n", entry.Name(), err)
			databases = append(databases, entry.Name())
			continue
		}
		switch kind {
		case dbDirAbsent:
			continue
		case dbDirPhantom:
			// .dolt/ exists but no noms/manifest — corrupted/phantom database
			fmt.Fprintf(os.Stderr, "Warning: skipping corrupted database %q (missing noms/manifest)\n", entry.Name())
			continue
		}
		databases = append(databases, entry.Name())
	}

	return databases, nil
}

// listDatabasesCached returns cached SHOW DATABASES results for remote servers,
// deduplicating concurrent queries via a shared in-flight channel.
func (h *host) listDatabasesCached(config *Config) ([]string, error) {
	dbCache.mu.Lock()

	// Return cached result if fresh.
	if dbCache.result != nil && h.clockNow().Sub(dbCache.updated) < dbCacheTTL {
		result := make([]string, len(dbCache.result))
		copy(result, dbCache.result)
		dbCache.mu.Unlock()
		return result, nil
	}

	// If another goroutine is already fetching, wait for it.
	if dbCache.inflight != nil {
		ch := dbCache.inflight
		dbCache.mu.Unlock()
		<-ch
		// Re-read the result the fetcher stored.
		dbCache.mu.Lock()
		result := make([]string, len(dbCache.result))
		copy(result, dbCache.result)
		err := dbCache.err
		dbCache.mu.Unlock()
		return result, err
	}

	// We're the fetcher. Mark in-flight.
	ch := make(chan struct{})
	dbCache.inflight = ch
	dbCache.mu.Unlock()

	// Execute the actual query.
	result, err := h.listDatabasesRemote(config)

	// Store result and wake waiters.
	dbCache.mu.Lock()
	dbCache.result = result
	dbCache.err = err
	if err == nil {
		dbCache.updated = h.clockNow()
	}
	dbCache.inflight = nil
	dbCache.mu.Unlock()
	close(ch)

	if err != nil {
		return nil, err
	}
	out := make([]string, len(result))
	copy(out, result)
	return out, nil
}

// listDatabasesRemote queries SHOW DATABASES on a remote Dolt server.
func (h *host) listDatabasesRemote(config *Config) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// SHOW DATABASES is catalog-scoped; must query the running server's in-memory
	// catalog, not dolt's embedded-mode filesystem view (see #3518 for precedent).
	cmd := buildServerSQLCmd(ctx, config, "-r", "json", "-q", "SHOW DATABASES")

	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	output, err := h.exec(cmd)
	if err != nil {
		return nil, fmt.Errorf("querying remote SHOW DATABASES: %w (stderr: %s)", err, strings.TrimSpace(stderrBuf.String()))
	}

	var result struct {
		Rows []struct {
			Database string `json:"Database"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return nil, fmt.Errorf("parsing SHOW DATABASES JSON: %w", err)
	}

	var databases []string
	for _, row := range result.Rows {
		db := row.Database
		if !IsSystemDatabase(db) {
			databases = append(databases, db)
		}
	}
	return databases, nil
}

// VerifyDatabases queries the running Dolt SQL server for SHOW DATABASES and
// compares the result against the filesystem-discovered databases from
// ListDatabases. Returns the list of databases the server is actually serving
// and any that exist on disk but are missing from the server.
//
// This catches the silent failure mode where Dolt skips databases with stale
// manifests after migration — the filesystem says they exist, but the server
// doesn't serve them.
func (h *host) VerifyDatabases(townRoot string) (served, missing []string, err error) {
	return h.verifyDatabasesWithRetry(townRoot, 1)
}

// VerifyDatabases is (*host).VerifyDatabases on the real machine.
func VerifyDatabases(townRoot string) (served, missing []string, err error) {
	return std.VerifyDatabases(townRoot)
}

// VerifyExpectedDatabasesAtConfig queries SHOW DATABASES on the exact server
// described by config and reports which expected database names are missing.
// Unlike VerifyDatabases, this helper does not inspect the filesystem; it is
// intended for health checks that must validate a specific server address from
// metadata rather than the town's default local Dolt config.
func (h *host) VerifyExpectedDatabasesAtConfig(config *Config, expected []string) (served, missing []string, err error) {
	const baseBackoff = 1 * time.Second
	const maxBackoff = 8 * time.Second
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := buildServerSQLCmd(ctx, config, "-r", "json", "-q", "SHOW DATABASES")
		var stderrBuf bytes.Buffer
		cmd.Stderr = &stderrBuf
		output, queryErr := h.exec(cmd)
		cancel()
		if queryErr != nil {
			stderrMsg := strings.TrimSpace(stderrBuf.String())
			errDetail := strings.TrimSpace(string(output))
			if stderrMsg != "" {
				errDetail = errDetail + " (stderr: " + stderrMsg + ")"
			}
			lastErr = fmt.Errorf("querying SHOW DATABASES: %w (output: %s)", queryErr, errDetail)
			if attempt < 3 {
				backoff := baseBackoff
				for i := 1; i < attempt; i++ {
					backoff *= 2
					if backoff > maxBackoff {
						backoff = maxBackoff
						break
					}
				}
				h.wait(backoff)
			}
			continue
		}

		served, err = parseShowDatabases(output)
		if err != nil {
			return nil, nil, fmt.Errorf("parsing SHOW DATABASES output: %w", err)
		}

		missing = findMissingDatabases(served, expected)
		return served, missing, nil
	}

	return nil, nil, lastErr
}

// VerifyExpectedDatabasesAtConfig is (*host).VerifyExpectedDatabasesAtConfig on the real machine.
func VerifyExpectedDatabasesAtConfig(config *Config, expected []string) (served, missing []string, err error) {
	return std.VerifyExpectedDatabasesAtConfig(config, expected)
}

// VerifyDatabasesWithRetry is like VerifyDatabases but retries the SHOW DATABASES
// query with exponential backoff to handle the case where the server has just started
// and is still loading databases.
func (h *host) VerifyDatabasesWithRetry(townRoot string, maxAttempts int) (served, missing []string, err error) {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	return h.verifyDatabasesWithRetry(townRoot, maxAttempts)
}

// VerifyDatabasesWithRetry is (*host).VerifyDatabasesWithRetry on the real machine.
func VerifyDatabasesWithRetry(townRoot string, maxAttempts int) (served, missing []string, err error) {
	return std.VerifyDatabasesWithRetry(townRoot, maxAttempts)
}

func (h *host) verifyDatabasesWithRetry(townRoot string, maxAttempts int) (served, missing []string, err error) {
	config := h.DefaultConfig(townRoot)

	// Retry with backoff since the server may still be loading databases
	// after a recent start (h.Start() only waits 500ms + process-alive check).
	// Both reachability and query are inside the loop so transient startup
	// failures are retried.
	const baseBackoff = 1 * time.Second
	const maxBackoff = 8 * time.Second
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		// Check if the server is reachable (TCP-level).
		if reachErr := h.CheckServerReachable(townRoot); reachErr != nil {
			lastErr = fmt.Errorf("server not reachable: %w", reachErr)
			if attempt < maxAttempts {
				backoff := baseBackoff
				for i := 1; i < attempt; i++ {
					backoff *= 2
					if backoff > maxBackoff {
						backoff = maxBackoff
						break
					}
				}
				h.wait(backoff)
			}
			continue
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		// SHOW DATABASES is catalog-scoped; embedded mode sees the on-disk catalog
		// rather than the running server's, which is the exact bug #3518/#3641 fix.
		cmd := buildServerSQLCmd(ctx, config,
			"-r", "json",
			"-q", "SHOW DATABASES",
		)

		// Capture stderr separately so it doesn't corrupt JSON parsing.
		// Dolt commonly writes deprecation/manifest warnings to stderr.
		// See also daemon/dolt.go:listDatabases() which uses cmd.Output()
		// for the same reason.
		var stderrBuf bytes.Buffer
		cmd.Stderr = &stderrBuf
		output, queryErr := h.exec(cmd)
		cancel()
		if queryErr != nil {
			stderrMsg := strings.TrimSpace(stderrBuf.String())
			errDetail := strings.TrimSpace(string(output))
			if stderrMsg != "" {
				errDetail = errDetail + " (stderr: " + stderrMsg + ")"
			}
			lastErr = fmt.Errorf("querying SHOW DATABASES: %w (output: %s)", queryErr, errDetail)
			if attempt < maxAttempts {
				backoff := baseBackoff
				for i := 1; i < attempt; i++ {
					backoff *= 2
					if backoff > maxBackoff {
						backoff = maxBackoff
						break
					}
				}
				h.wait(backoff)
			}
			continue
		}

		var parseErr error
		served, parseErr = parseShowDatabases(output)
		if parseErr != nil {
			return nil, nil, fmt.Errorf("parsing SHOW DATABASES output: %w", parseErr)
		}

		// Compare against filesystem databases.
		fsDatabases, fsErr := h.ListDatabases(townRoot)
		if fsErr != nil {
			return served, nil, fmt.Errorf("listing filesystem databases: %w", fsErr)
		}

		missing = findMissingDatabases(served, fsDatabases)
		return served, missing, nil
	}
	return nil, nil, lastErr
}

// systemDatabases is the set of Dolt/MySQL internal databases that should be
// filtered from SHOW DATABASES results. These are not user rig databases:
//   - information_schema: MySQL standard metadata
//   - mysql: MySQL system database (privileges, users)
//   - dolt_cluster: Dolt clustering internal database (present when clustering is configured)
var systemDatabases = map[string]bool{
	"information_schema": true,
	"mysql":              true,
	"dolt_cluster":       true,
}

// IsSystemDatabase returns true if the given database name is a Dolt/MySQL
// internal database that should be excluded from user-facing database lists.
func IsSystemDatabase(name string) bool {
	return systemDatabases[strings.ToLower(name)]
}

// parseShowDatabases parses the output of SHOW DATABASES from dolt sql.
// It tries JSON parsing first, falling back to line-based parsing for
// plain-text output. Returns an error if the output format is unrecognized.
// Filters out system databases (information_schema, mysql, dolt_cluster).
func parseShowDatabases(output []byte) ([]string, error) {
	// Try JSON first. Use a raw map to detect schema presence.
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(output, &raw); err != nil {
		// Check if the output looks like JSON that failed to parse —
		// don't fall through to line parsing with JSON-shaped text.
		trimmed := strings.TrimSpace(string(output))
		if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
			return nil, fmt.Errorf("output looks like JSON but failed to parse: %w", err)
		}

		// Fall back to line parsing for plain-text output.
		var databases []string
		for _, line := range strings.Split(string(output), "\n") {
			line = strings.TrimSpace(line)
			if line != "" && line != "Database" && !strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "|") {
				if !IsSystemDatabase(line) {
					databases = append(databases, line)
				}
			}
		}
		if len(databases) == 0 && len(trimmed) > 0 {
			return nil, fmt.Errorf("fallback parser returned zero databases from non-empty output (%d bytes); format may be unrecognized", len(trimmed))
		}
		return databases, nil
	}

	// JSON parsed — require the expected "rows" key.
	rowsRaw, hasRows := raw["rows"]
	if !hasRows {
		return nil, fmt.Errorf("JSON output missing expected 'rows' key (keys: %v); Dolt output schema may have changed", jsonKeys(raw))
	}

	var rows []struct {
		Database string `json:"Database"`
	}
	if err := json.Unmarshal(rowsRaw, &rows); err != nil {
		return nil, fmt.Errorf("JSON 'rows' field has unexpected type: %w", err)
	}

	var databases []string
	for _, row := range rows {
		if row.Database != "" && !IsSystemDatabase(row.Database) {
			databases = append(databases, row.Database)
		}
	}
	return databases, nil
}

// findMissingDatabases returns filesystem databases not present in the served list.
// Comparison is case-insensitive since Dolt database names are case-insensitive
// in SQL but case-preserving on the filesystem.
func findMissingDatabases(served, fsDatabases []string) []string {
	servedSet := make(map[string]bool, len(served))
	for _, db := range served {
		servedSet[strings.ToLower(db)] = true
	}
	var missing []string
	for _, db := range fsDatabases {
		if !servedSet[strings.ToLower(db)] {
			missing = append(missing, db)
		}
	}
	return missing
}

// jsonKeys returns the top-level keys from a JSON object map, for diagnostics.
func jsonKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// InitRigResult is what InitRig did for a rig.
type InitRigResult struct {
	// ServerWasRunning says the town's Dolt server was up while InitRig ran.
	ServerWasRunning bool
	// Created says InitRig made the rig's database. It is false when the
	// database already existed on disk (idempotent no-op) and when the rig
	// keeps its beads somewhere else.
	Created bool
	// SkipReason is the line the caller reports when InitRig made no database
	// for a rig that has none: its route names the tracker backend. It is
	// empty whenever Created is true or the database already existed, so a
	// caller can tell those cases apart without looking at the filesystem
	// (gt-p85pw.102).
	SkipReason string
	// Remote says this run took InitRig's remote path, so the database lives on
	// the town's remote Dolt server and has no local data directory. It reports
	// the path actually taken, so the caller describes what this run did
	// instead of deciding from the config a second time (gt-l5s2m).
	Remote bool
}

// InitRig initializes a new rig database in the data directory.
// If the Dolt server is running, it executes CREATE DATABASE to register the
// database with the live server (avoiding the need for a restart).
// A rig whose route names the tracker backend makes no database and reaches no
// server: the result carries a SkipReason, which the caller prints.
func (h *host) InitRig(townRoot, rigName string) (InitRigResult, error) {
	if rigName == "" {
		return InitRigResult{}, fmt.Errorf("rig name cannot be empty")
	}

	config := h.DefaultConfig(townRoot)

	// Validate rig name (simple alphanumeric + underscore/dash)
	for _, r := range rigName {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return InitRigResult{}, fmt.Errorf("invalid rig name %q: must contain only alphanumeric, underscore, or dash", rigName)
		}
	}

	// A rig whose route names the tracker backend keeps its beads there, so a
	// database made here is one nothing reads: every data-directory walk still
	// finds it, backs it up, measures it and reaps it as a leftover
	// (gt-p85pw.102).
	route, err := rigTrackerRoute(townRoot, rigName)
	if err != nil {
		return InitRigResult{}, err
	}
	if route != nil {
		return InitRigResult{SkipReason: fmt.Sprintf(
			"Not creating a Dolt database for rig %q: its route %s names the %s backend",
			rigName, route.Prefix, route.BackendName())}, nil
	}

	// A town whose Dolt is on another host keeps its databases there: the
	// database is created over SQL, and no local data directory or server is
	// involved (gt-q0ppq).
	if config.IsRemote() {
		return h.initRemoteRig(townRoot, rigName, config)
	}

	rigDir := filepath.Join(config.DataDir, rigName)

	// Check if already exists on disk — idempotent for callers like gt install.
	// Still run EnsureMetadata to repair missing/corrupt metadata.json.
	if _, err := os.Stat(filepath.Join(rigDir, ".dolt")); err == nil {
		running, _, _ := h.IsRunning(townRoot)
		if err := h.EnsureMetadata(townRoot, rigName); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: metadata.json update failed for existing database %q: %v\n", rigName, err)
		}
		if err := h.EnsureRigIssuePrefix(townRoot, rigName, running); err != nil {
			return InitRigResult{ServerWasRunning: running}, fmt.Errorf("ensuring issue_prefix for existing database %q: %w", rigName, err)
		}
		return InitRigResult{ServerWasRunning: running}, nil
	}

	// Check if server is running
	running, runningPID, _ := h.IsRunning(townRoot)

	if running && runningPID > 0 {
		// If the data directory doesn't exist, a server gt owns is orphaned (e.g.,
		// user deleted ~/gt and re-ran gt install while an old server was still
		// running). Stop it and fall through to the offline init path. Only a stop
		// that happened clears running: a server with no local PID is not ours to
		// stop (Stop would docker-stop an external container), and offline init
		// would register the rig where the live server never reads it (gt-rfxs85).
		if _, err := os.Stat(config.DataDir); os.IsNotExist(err) {
			h.warnf("Warning: Dolt server (PID %d) is running but data directory %s does not exist — stopping orphaned server\n", runningPID, config.DataDir)
			running = !h.stopOrphanedServer(townRoot, runningPID)
			if running {
				h.warnf("Warning: Dolt server (PID %d) did not stop; creating the database on the live server\n", runningPID)
			}
		}
	}

	if running {
		// Server is running: use CREATE DATABASE which both creates the
		// directory and registers the database with the live server.
		if err := h.serverExecSQL(townRoot, fmt.Sprintf("CREATE DATABASE `%s`", rigName)); err != nil {
			return InitRigResult{ServerWasRunning: true}, fmt.Errorf("creating database on running server: %w", err)
		}
		// Wait for the new database to appear in the server's in-memory catalog.
		// CREATE DATABASE returns before the catalog is fully updated, so
		// subsequent USE/query operations can fail with "Unknown database".
		// Non-fatal: the database was created, so we log a warning and continue
		// to EnsureMetadata. The retry wrapper (doltSQLScriptWithRetry) handles
		// any residual catalog propagation delays in subsequent operations.
		if err := h.waitForCatalog(townRoot, rigName); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: catalog visibility wait timed out (will retry on use): %v\n", err)
		}
	} else {
		// Server not running: create directory and init manually.
		// The database will be picked up when the server starts.
		// dolt init refuses to run without a dolt identity, and only gt install's
		// preflight sets one. A rig add outside install (AddRig called directly)
		// has none, so set it here before the directory exists: a refusal leaves
		// no partial rig directory behind. A no-op when dolt already has one (gt-kb8qnt).
		if err := h.EnsureDoltIdentity(); err != nil {
			return InitRigResult{}, fmt.Errorf("setting dolt identity before dolt init: %w", err)
		}
		if err := os.MkdirAll(rigDir, 0755); err != nil {
			return InitRigResult{}, fmt.Errorf("creating rig directory: %w", err)
		}

		cmd := exec.Command("dolt", "init")
		cmd.Dir = rigDir
		setProcessGroup(cmd)
		output, err := h.execCombined(cmd)
		if err != nil {
			return InitRigResult{}, fmt.Errorf("initializing Dolt database: %w\n%s", err, output)
		}
	}

	InvalidateDBCache() // New database created — bust the cache.

	// Update metadata.json to point to the server
	if err := h.EnsureMetadata(townRoot, rigName); err != nil {
		// Non-fatal: init succeeded, metadata update failed
		fmt.Fprintf(os.Stderr, "Warning: database initialized but metadata.json update failed: %v\n", err)
	}
	if err := h.EnsureRigIssuePrefix(townRoot, rigName, running); err != nil {
		return InitRigResult{ServerWasRunning: running, Created: true}, fmt.Errorf("ensuring issue_prefix for database %q: %w", rigName, err)
	}

	return InitRigResult{ServerWasRunning: running, Created: true}, nil
}

// InitRig is (*host).InitRig on the real machine.
func InitRig(townRoot, rigName string) (InitRigResult, error) {
	return std.InitRig(townRoot, rigName)
}

// initRemoteRig is InitRig's path for a town whose Dolt is on another host:
// the database is created on that server over SQL, and the rig's beads config
// is seeded against it. The server is somebody else's process, so there is no
// local dolt init, no local server start, and no data directory.
func (h *host) initRemoteRig(townRoot, rigName string, config *Config) (InitRigResult, error) {
	ident, err := databaseIdentifier(rigName)
	if err != nil {
		return InitRigResult{Remote: true}, err
	}

	exists, err := h.remoteDatabaseExists(config, rigName)
	if err != nil {
		return InitRigResult{Remote: true}, fmt.Errorf("reading the database list of the remote Dolt at %s: %w", config.HostPort(), err)
	}
	if !exists {
		if err := h.createRemoteDatabase(config, ident); err != nil {
			return InitRigResult{Remote: true}, fmt.Errorf("creating database %q on the remote Dolt at %s: %w", rigName, config.HostPort(), err)
		}
		InvalidateDBCache()
	}

	// metadata.json is local config, not the database: the daemon's
	// EnsureAllMetadata pass rewrites it, and the local path warns the same
	// way (gt-q0ppq).
	if err := h.EnsureMetadata(townRoot, rigName); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: database on the remote Dolt has no metadata.json update: %v\n", err)
	}
	// serverMode: the remote server is already up, so EnsureRigIssuePrefix
	// must not start (and then stop) a local one around the seed.
	if err := h.EnsureRigIssuePrefix(townRoot, rigName, true); err != nil {
		return InitRigResult{ServerWasRunning: true, Created: !exists, Remote: true}, fmt.Errorf("ensuring issue_prefix for database %q: %w", rigName, err)
	}

	return InitRigResult{ServerWasRunning: true, Created: !exists, Remote: true}, nil
}

// remoteDatabaseExists reports whether name is a database on config's server.
// name is a bind parameter, so a name that never passed databaseIdentifier
// still cannot reach the statement as SQL.
func (h *host) remoteDatabaseExists(config *Config, name string) (bool, error) {
	dsn, err := config.tcpDSN()
	if err != nil {
		return false, err
	}
	db, err := h.openMySQL(dsn)
	if err != nil {
		return false, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), remoteDoltTimeout)
	defer cancel()

	var count int
	err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name = ?", name).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// createRemoteDatabase runs CREATE DATABASE IF NOT EXISTS for ident on
// config's server. ident comes from databaseIdentifier, the only way a name
// reaches this statement.
func (h *host) createRemoteDatabase(config *Config, ident string) error {
	dsn, err := config.tcpDSN()
	if err != nil {
		return err
	}
	db, err := h.openMySQL(dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), remoteDoltTimeout)
	defer cancel()
	_, err = db.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS "+ident)
	return err
}

// remoteDoltTimeout bounds one statement against a remote server: a host on
// the network either answers a catalog read or a CREATE DATABASE in this
// long, and the install reports the host and port rather than hanging.
const remoteDoltTimeout = 10 * time.Second

// databaseNameRE is the allowlist a name must match before it is written into
// SQL: a lower-case letter, then up to 63 more of those, digits and
// underscores (MySQL's identifier limit is 64).
var databaseNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// databaseIdentifier returns name as a backtick-quoted SQL identifier, or an
// error when name is not in databaseNameRE. CREATE DATABASE is built by
// concatenation, so this is the only gate that keeps a name like
// "hq; DROP DATABASE be" from running as a second statement.
func databaseIdentifier(name string) (string, error) {
	if !databaseNameRE.MatchString(name) {
		return "", fmt.Errorf("refusing database name %q: it must match %s", name, databaseNameRE)
	}
	return "`" + name + "`", nil
}

// rigTrackerRoute returns the route that holds rigName's beads when it names
// the tracker backend, and nil when the rig is on Dolt or the table names it
// with no route. The table is keyed by prefix, so the rig is resolved to its
// prefixes first: every route whose path starts with the rig's name (the way
// beads.GetPrefixForRig reads it), and the beads prefix mayor/rigs.json records
// for the rig. A table that cannot be read is an error, never nil: reading it
// as "not on the tracker" would create the database the route refuses
// (gt-p85pw.102).
func rigTrackerRoute(townRoot, rigName string) (*beads.Route, error) {
	routes, err := beads.LoadRoutes(beads.GetTownBeadsPath(townRoot))
	if err != nil {
		return nil, fmt.Errorf("reading the route table: %w", err)
	}

	prefixes, err := rigRoutePrefixes(townRoot, rigName, routes)
	if err != nil {
		return nil, err
	}
	for i := range routes {
		if routes[i].BackendName() != beads.BackendTracker || routes[i].Prefix == "" {
			continue
		}
		for _, prefix := range prefixes {
			if sameRoutePrefix(routes[i].Prefix, prefix) {
				return &routes[i], nil
			}
		}
	}
	return nil, nil
}

// rigRoutePrefixes returns the route prefixes that can name rigName's beads: the
// prefix of each route whose path starts with the rig's name, then the prefix
// mayor/rigs.json records for it. A rig neither source names contributes none,
// so a rig with no route keeps the Dolt path InitRig always had. A registry that
// exists but cannot be read is an error, never "the rig has no prefix": the
// prefix is what selects the route whose backend decides the rig's store.
func rigRoutePrefixes(townRoot, rigName string, routes []beads.Route) ([]string, error) {
	var prefixes []string
	for _, r := range routes {
		if first, _, _ := strings.Cut(r.Path, "/"); first == rigName && r.Prefix != "" {
			prefixes = append(prefixes, r.Prefix)
		}
	}
	rigsConfig, err := configpkg.LoadRigsConfig(filepath.Join(townRoot, "mayor", "rigs.json"))
	if err != nil && !errors.Is(err, configpkg.ErrNotFound) {
		return nil, fmt.Errorf("reading the rig registry: %w", err)
	}
	if err == nil {
		if entry, ok := rigsConfig.Rigs[rigName]; ok && entry.BeadsConfig != nil {
			if prefix := strings.TrimSpace(entry.BeadsConfig.Prefix); prefix != "" {
				prefixes = append(prefixes, prefix)
			}
		}
	}
	return prefixes, nil
}

// sameRoutePrefix compares two route prefixes, which differ only in the trailing
// hyphen: the table writes "ag-", mayor/rigs.json writes "ag".
func sameRoutePrefix(a, b string) bool {
	trimmed := strings.TrimSuffix(a, "-")
	return trimmed != "" && trimmed == strings.TrimSuffix(b, "-")
}

// EnsureRigIssuePrefix initializes the beads schema for a rig database and
// persists config.issue_prefix. This covers direct `gt dolt init-rig` usage,
// where no later InitBeads call exists to run bd init/config repair.
func (h *host) EnsureRigIssuePrefix(townRoot, rigName string, serverMode bool) error {
	if townRoot == "" {
		return fmt.Errorf("townRoot cannot be empty")
	}
	if rigName == "" {
		return fmt.Errorf("rig name cannot be empty")
	}

	prefix := issuePrefixForRigInit(townRoot, rigName)
	beadsDir, err := FindOrCreateRigBeadsDir(townRoot, rigName)
	if err != nil {
		return err
	}
	if err := beads.EnsureConfigYAML(beadsDir, prefix); err != nil {
		return fmt.Errorf("ensuring config.yaml: %w", err)
	}
	if err := beads.EnsureConfigYAMLValue(beadsDir, "types.custom", constants.BeadsCustomTypes); err != nil {
		return fmt.Errorf("ensuring types.custom in config.yaml: %w", err)
	}
	if err := beads.EnsureConfigYAMLValue(beadsDir, "types.infra", constants.BeadsInfraTypes); err != nil {
		return fmt.Errorf("ensuring types.infra in config.yaml: %w", err)
	}
	if err := h.EnsureMetadataForBeadsDir(townRoot, beadsDir, rigName, rigName); err != nil {
		return fmt.Errorf("ensuring metadata.json: %w", err)
	}

	if !serverMode {
		if err := h.Start(townRoot); err != nil {
			return fmt.Errorf("starting temporary Dolt server: %w", err)
		}
		defer func() {
			if err := h.Stop(townRoot); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: could not stop temporary Dolt server after issue_prefix seed: %v\n", err)
			}
		}()
	}

	return h.seedRigIssuePrefix(townRoot, beadsDir, rigName, prefix)
}

// EnsureRigIssuePrefix is (*host).EnsureRigIssuePrefix on the real machine.
func EnsureRigIssuePrefix(townRoot, rigName string, serverMode bool) error {
	return std.EnsureRigIssuePrefix(townRoot, rigName, serverMode)
}

// seedRigIssuePrefix makes the database's issue_prefix prefix. It reads the
// value through bd first, and a database that already carries it is left
// alone without a second bd call (the idempotent path gt install takes for
// every existing rig). A bd read also creates the schema of an empty
// database at bd's level, so the write below never births one.
//
// A value that differs, stale or unset, is overwritten: that is what both
// callers ask for (rig init seeds it, the doctor fix repairs a mismatch with
// routes.jsonl), and what they did before the bd read existed. A bd read that
// fails is reported and the write still made, as it was before: the write is
// the configured prefix, so making it without the read can repeat a value but
// never set a wrong one. bd itself refuses the write when an issue id would
// have to be rewritten to make it true.
func (h *host) seedRigIssuePrefix(townRoot, beadsDir, database, prefix string) error {
	current, err := h.readRigIssuePrefix(townRoot, beadsDir)
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "Warning: could not read issue_prefix for %s through bd (%v); writing %q\n", database, err, prefix)
	case current == prefix:
		return nil
	}
	return h.writeRigIssuePrefix(townRoot, beadsDir, database, prefix)
}

// readRigIssuePrefix returns the database's issue_prefix as bd reports it
// ("" when unset): bd config get issue_prefix, the underscore key, which bd
// answers from the database rather than config.yaml.
func (h *host) readRigIssuePrefix(townRoot, beadsDir string) (string, error) {
	if h.readIssuePrefix != nil {
		return h.readIssuePrefix(townRoot, beadsDir)
	}
	return h.bdFor(townRoot, beadsDir).ConfigGet("issue_prefix")
}

// writeRigIssuePrefix sets issue_prefix through bd (bd rename-prefix
// --config-only), pinned to the rig's beads directory.
//
// It was the in-process library store's SetConfig, whose open carried
// CreateIfMissing: seeding the prefix on a database that did not exist yet
// created it at v1.0.5's schema 49, and the fork bd then refuses every write
// in that rig until bd migrate --force (gt-fcxe9.11).
func (h *host) writeRigIssuePrefix(townRoot, beadsDir, database, prefix string) error {
	if h.writeIssuePrefix != nil {
		return h.writeIssuePrefix(townRoot, beadsDir, database, prefix)
	}
	if err := h.bdFor(townRoot, beadsDir).SetIssuePrefix(prefix); err != nil {
		return fmt.Errorf("setting issue_prefix for %s: %w", database, beads.Summarize(err))
	}
	return nil
}

// SetRigIssuePrefix persists config.issue_prefix for the rig database backing
// beadsDir. database is the Dolt database name (usually from metadata.json's
// dolt_database — it may differ from the rig name on upgraded towns, e.g. the
// beads rig's database is named "beads" while its prefix is "be").
//
// bd 1.2+ refuses `bd config set issue_prefix` ("use bd rename-prefix"), but
// legacy databases created before issue_prefix was mandatory have it unset
// entirely, which blocks every `bd create` in that rig. seedRigIssuePrefix
// reads through bd and writes through the library store only when the value
// differs (same as EnsureRigIssuePrefix at init time).
func (h *host) SetRigIssuePrefix(townRoot, beadsDir, database, prefix string) error {
	return h.seedRigIssuePrefix(townRoot, beadsDir, database, prefix)
}

// SetRigIssuePrefix is (*host).SetRigIssuePrefix on the real machine.
func SetRigIssuePrefix(townRoot, beadsDir, database, prefix string) error {
	return std.SetRigIssuePrefix(townRoot, beadsDir, database, prefix)
}

func issuePrefixForRigInit(townRoot, rigName string) string {
	beadsDir := filepath.Join(townRoot, ".beads")
	if routes, err := beads.LoadRoutes(beadsDir); err == nil {
		for _, route := range routes {
			parts := strings.SplitN(route.Path, string(filepath.Separator), 2)
			if len(parts) == 0 || parts[0] != rigName {
				parts = strings.SplitN(route.Path, "/", 2)
			}
			if len(parts) > 0 && parts[0] == rigName {
				if prefix := strings.TrimSpace(strings.TrimSuffix(route.Prefix, "-")); prefix != "" {
					return prefix
				}
			}
		}
	}

	rigsConfigPath := filepath.Join(townRoot, "mayor", "rigs.json")
	if rigsConfig, err := configpkg.LoadRigsConfig(rigsConfigPath); err == nil {
		if entry, ok := rigsConfig.Rigs[rigName]; ok && entry.BeadsConfig != nil {
			if prefix := strings.TrimSpace(strings.TrimSuffix(entry.BeadsConfig.Prefix, "-")); prefix != "" {
				return prefix
			}
		}
	}

	return strings.TrimSuffix(rigName, "-")
}

// Migration represents a database migration from old to new location.
type Migration struct {
	RigName    string
	SourcePath string
	TargetPath string
}

// findLocalDoltDB scans beadsDir/dolt/ for a subdirectory containing a .dolt
// directory (an embedded Dolt database). Returns the full path to the database
// directory, or "" if none found.
//
// bd names the subdirectory based on internal conventions (e.g., beads_hq,
// beads_gt) that have changed across versions. Scanning avoids hardcoding
// assumptions about the naming scheme.
//
// If multiple databases are found, returns "" and logs a warning to stderr.
// Callers should not silently pick one — ambiguity requires manual resolution.
func findLocalDoltDB(beadsDir string) string {
	return findLocalDoltDBWarning(beadsDir, os.Stderr)
}

// findLocalDoltDBWarning is findLocalDoltDB writing its warnings to warn.
func findLocalDoltDBWarning(beadsDir string, warn io.Writer) string {
	doltParent := filepath.Join(beadsDir, "dolt")
	entries, err := os.ReadDir(doltParent)
	if err != nil {
		return ""
	}
	var candidates []string
	for _, e := range entries {
		// Resolve symlinks: DirEntry.IsDir() returns false for symlinks-to-directories
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(filepath.Join(doltParent, e.Name()))
			if err != nil {
				continue
			}
			fi, err := os.Stat(resolved)
			if err != nil || !fi.IsDir() {
				continue
			}
		} else if !e.IsDir() {
			continue
		}
		candidate := filepath.Join(doltParent, e.Name())
		if _, err := os.Stat(filepath.Join(candidate, ".dolt")); err == nil {
			candidates = append(candidates, candidate)
		}
	}
	if len(candidates) == 0 {
		if len(entries) > 0 {
			fmt.Fprintf(warn, "[doltserver] Warning: %s exists but contains no valid dolt database\n", doltParent)
		}
		return ""
	}
	if len(candidates) > 1 {
		fmt.Fprintf(warn, "[doltserver] Warning: multiple dolt databases found in %s: %v — manual resolution required\n", doltParent, candidates)
		return ""
	}
	return candidates[0]
}

// FindMigratableDatabases finds existing dolt databases that can be migrated.
func (h *host) FindMigratableDatabases(townRoot string) []Migration {
	var migrations []Migration
	config := h.DefaultConfig(townRoot)

	// Check town-level beads database -> .dolt-data/hq
	townBeadsDir := beads.ResolveBeadsDir(townRoot)
	townSource := findLocalDoltDB(townBeadsDir)
	if townSource != "" {
		// Check target doesn't already have data
		targetDir := filepath.Join(config.DataDir, "hq")
		if _, err := os.Stat(filepath.Join(targetDir, ".dolt")); os.IsNotExist(err) {
			migrations = append(migrations, Migration{
				RigName:    "hq",
				SourcePath: townSource,
				TargetPath: targetDir,
			})
		}
	}

	// Check rig-level beads databases
	// Look for directories in townRoot, following .beads/redirect if present
	entries, err := os.ReadDir(townRoot)
	if err != nil {
		return migrations
	}

	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}

		rigName := entry.Name()
		resolvedBeadsDir := beads.ResolveBeadsDir(filepath.Join(townRoot, rigName))
		rigSource := findLocalDoltDB(resolvedBeadsDir)

		if rigSource != "" {
			// Check target doesn't already have data
			targetDir := filepath.Join(config.DataDir, rigName)
			if _, err := os.Stat(filepath.Join(targetDir, ".dolt")); os.IsNotExist(err) {
				migrations = append(migrations, Migration{
					RigName:    rigName,
					SourcePath: rigSource,
					TargetPath: targetDir,
				})
			}
		}
	}

	return migrations
}

// FindMigratableDatabases is (*host).FindMigratableDatabases on the real machine.
func FindMigratableDatabases(townRoot string) []Migration {
	return std.FindMigratableDatabases(townRoot)
}

// MigrateRigFromBeads migrates an existing beads Dolt database to the data directory.
// This is used to migrate from the old per-rig .beads/dolt/<db_name> layout to the new
// centralized .dolt-data/<rigname> layout.
func (h *host) MigrateRigFromBeads(townRoot, rigName, sourcePath string) error {
	config := h.DefaultConfig(townRoot)

	targetDir := filepath.Join(config.DataDir, rigName)

	// Check if target already exists
	if _, err := os.Stat(filepath.Join(targetDir, ".dolt")); err == nil {
		return fmt.Errorf("rig database %q already exists at %s", rigName, targetDir)
	}

	// Check if source exists
	if _, err := os.Stat(filepath.Join(sourcePath, ".dolt")); os.IsNotExist(err) {
		return fmt.Errorf("source database not found at %s", sourcePath)
	}

	// Ensure data directory exists
	if err := os.MkdirAll(config.DataDir, 0755); err != nil {
		return fmt.Errorf("creating data directory: %w", err)
	}

	// Move the database directory (with cross-filesystem fallback)
	if err := h.moveDir(sourcePath, targetDir); err != nil {
		return fmt.Errorf("moving database: %w", err)
	}

	// Update metadata.json to point to the server
	if err := h.EnsureMetadata(townRoot, rigName); err != nil {
		// Non-fatal: migration succeeded, metadata update failed
		fmt.Fprintf(os.Stderr, "Warning: database migrated but metadata.json update failed: %v\n", err)
	}

	return nil
}

// MigrateRigFromBeads is (*host).MigrateRigFromBeads on the real machine.
func MigrateRigFromBeads(townRoot, rigName, sourcePath string) error {
	return std.MigrateRigFromBeads(townRoot, rigName, sourcePath)
}

// DatabaseExists checks whether a rig database exists on the host filesystem
// (.dolt-data/<name>/.dolt). This is a conservative filesystem-only check;
// for containerised Dolt use WLCommons.DatabaseExists instead.
func (h *host) DatabaseExists(townRoot, rigName string) bool {
	config := h.DefaultConfig(townRoot)
	doltDir := filepath.Join(config.DataDir, rigName, ".dolt")
	_, err := os.Stat(doltDir)
	return err == nil
}

// DatabaseExists is (*host).DatabaseExists on the real machine.
func DatabaseExists(townRoot, rigName string) bool {
	return std.DatabaseExists(townRoot, rigName)
}

// BrokenWorkspace represents a workspace whose metadata.json points to a
// nonexistent database on the Dolt server.
type BrokenWorkspace struct {
	// RigName is the rig whose database is missing.
	RigName string

	// BeadsDir is the path to the .beads directory with the broken metadata.
	BeadsDir string

	// ConfiguredDB is the dolt_database value from metadata.json.
	ConfiguredDB string

	// HasLocalData is true if .beads/dolt/<dbname> exists locally and can be migrated.
	HasLocalData bool

	// LocalDataPath is the path to local Dolt data, if present.
	LocalDataPath string

	// NotServed is true when the database exists on the filesystem but the
	// running Dolt server is not serving it. This typically means the server
	// needs a restart or was started from a different data directory.
	NotServed bool
}

// OrphanedDatabase represents a database in .dolt-data/ that is not referenced
// by any rig's metadata.json. These are leftover from partial setups, renames,
// or failed migrations.
type OrphanedDatabase struct {
	// Name is the database directory name in .dolt-data/.
	Name string

	// Path is the full path to the database directory.
	Path string

	// SizeBytes is the total size of the database directory.
	SizeBytes int64
}

// protectedSharedServerDatabases returns the registry of databases that are
// intentionally hosted by the shared Dolt server but are not referenced by any
// rig's metadata. Mapped to a human-readable owner label used by
// CollectDatabaseOwners so `gt dolt list` / `gt dolt status` annotate them as
// protected rather than reporting them as orphans.
//
// Single source of truth for orphan-detection skipping (FindOrphanedDatabases,
// RemoveDatabase) and owner-label reporting (CollectDatabaseOwners). Adding a
// new protected database here automatically picks up all three surfaces.
func protectedSharedServerDatabases() map[string]string {
	return map[string]string{
		"beads_global": "global shared beads database (protected)",
	}
}

// isProtectedSharedServerDatabase reports databases that are intentionally
// hosted by the shared Dolt server but are not referenced by rig metadata.
func isProtectedSharedServerDatabase(dbName string) bool {
	_, ok := protectedSharedServerDatabases()[dbName]
	return ok
}

// FindOrphanedDatabases scans .dolt-data/ for databases that are not referenced
// by any rig's metadata.json dolt_database field. These orphans consume disk space
// and are served by the Dolt server unnecessarily.
func (h *host) FindOrphanedDatabases(townRoot string) ([]OrphanedDatabase, error) {
	databases, err := h.ListDatabases(townRoot)
	if err != nil {
		return nil, fmt.Errorf("listing databases: %w", err)
	}
	if len(databases) == 0 {
		return nil, nil
	}

	// Collect all referenced database names from metadata.json files
	referenced := collectReferencedDatabases(townRoot)

	// Find databases that exist on disk but aren't referenced
	config := h.DefaultConfig(townRoot)
	var orphans []OrphanedDatabase
	for _, dbName := range databases {
		if referenced[dbName] || isProtectedSharedServerDatabase(dbName) {
			continue
		}
		dbPath := filepath.Join(config.DataDir, dbName)
		size := dirSize(dbPath)
		orphans = append(orphans, OrphanedDatabase{
			Name:      dbName,
			Path:      dbPath,
			SizeBytes: size,
		})
	}

	return orphans, nil
}

// FindOrphanedDatabases is (*host).FindOrphanedDatabases on the real machine.
func FindOrphanedDatabases(townRoot string) ([]OrphanedDatabase, error) {
	return std.FindOrphanedDatabases(townRoot)
}

// readExistingDoltDatabase is the database of the workspace at beadsDir
// through the config kernel (townconfig.DatabaseForBeadsDir): a registered
// rig's registry dolt_database, else its metadata.json's, else "".
func readExistingDoltDatabase(beadsDir string) string {
	return townconfig.DatabaseForBeadsDir(beadsDir)
}

// DatabaseForBeadsDir returns the database of the workspace at beadsDir: a
// registered rig's registry dolt_database, else the one beadsDir's
// metadata.json names, or "" when neither names one.
//
// Address a rig's database over SQL by this value rather than by the rig's
// name: the two differ on upgraded towns (the gastown rig keeps the "gt"
// database), and a query aimed at the rig name resolves to a database that
// does not exist.
func DatabaseForBeadsDir(beadsDir string) string {
	return readExistingDoltDatabase(beadsDir)
}

// collectReferencedDatabases returns a set of database names referenced by
// any rig's metadata.json dolt_database field. It checks multiple sources
// to avoid falsely flagging legitimate databases as orphans (gt-q8f6n):
//   - town-level .beads/metadata.json (HQ)
//   - all rigs from rigs.json
//   - all routes from routes.jsonl (catches rigs not yet in rigs.json)
//   - broad scan of metadata.json files under town root
func collectReferencedDatabases(townRoot string) map[string]bool {
	referenced := make(map[string]bool)

	// Check town-level beads (hq)
	townBeadsDir := filepath.Join(townRoot, ".beads")
	if db := readExistingDoltDatabase(townBeadsDir); db != "" {
		referenced[db] = true
	}

	// Check all rigs from rigs.json: the registry's name and the one bd's
	// metadata.json names, which differ only on a drifted rig (gt doctor
	// rig-database); neither may be dropped as an orphan.
	if rigs, err := registeredRigs(townRoot); err == nil {
		for rigName, entry := range rigs {
			if entry.DoltDatabase != "" {
				referenced[entry.DoltDatabase] = true
			}
			beadsDir := FindRigBeadsDir(townRoot, rigName)
			if beadsDir == "" {
				continue
			}
			if db := configpkg.BeadsMetadataDatabase(beadsDir); db != "" {
				referenced[db] = true
			}
		}
	}

	// Also check routes.jsonl — catches rigs that have routes but aren't in
	// rigs.json yet (e.g., hop before gt rig add). (gt-q8f6n fix)
	routesPath := filepath.Join(townRoot, ".beads", "routes.jsonl")
	if routesData, readErr := os.ReadFile(routesPath); readErr == nil {
		for _, line := range strings.Split(string(routesData), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var route struct {
				Path string `json:"path"`
			}
			if json.Unmarshal([]byte(line), &route) != nil || route.Path == "" {
				continue
			}
			// route.Path is relative to town root, e.g., "hop", "beads/mayor/rig"
			beadsDir := filepath.Join(townRoot, route.Path, ".beads")
			if db := readExistingDoltDatabase(beadsDir); db != "" {
				referenced[db] = true
			}
		}
	}

	// Scan top-level directories for any .beads/metadata.json with dolt_database.
	// This catches rigs that exist on disk but aren't in rigs.json or routes.jsonl.
	if entries, readErr := os.ReadDir(townRoot); readErr == nil {
		for _, entry := range entries {
			if !entry.IsDir() || entry.Name() == ".beads" || entry.Name() == "mayor" {
				continue
			}
			// Check <rig>/.beads/metadata.json
			if db := readExistingDoltDatabase(filepath.Join(townRoot, entry.Name(), ".beads")); db != "" {
				referenced[db] = true
			}
			// Check <rig>/mayor/rig/.beads/metadata.json
			if db := readExistingDoltDatabase(constants.RigBeadsPath(filepath.Join(townRoot, entry.Name()))); db != "" {
				referenced[db] = true
			}
		}
	}

	// Safety net: also mark all rig prefixes from rigs.json as referenced.
	// Some rigs use their prefix as the database name (e.g., "lc" for laneassist,
	// "gt" for gastown). If metadata.json is missing or corrupted, the prefix-named
	// DB would appear orphaned without this fallback. (gt-85w7)
	for _, prefix := range configpkg.AllRigPrefixes(townRoot) {
		referenced[prefix] = true
	}

	return referenced
}

// CollectDatabaseOwners returns a map from database name to a human-readable
// owner description (e.g., "gastown rig beads", "town beads"). This is used by
// gt dolt status to annotate each database with its rig owner, preventing
// accidental drops of production databases. (GH#2252)
func (h *host) CollectDatabaseOwners(townRoot string) map[string]string {
	owners := make(map[string]string)

	// Check town-level beads (hq)
	townBeadsDir := filepath.Join(townRoot, ".beads")
	if db := readExistingDoltDatabase(townBeadsDir); db != "" {
		owners[db] = "town beads"
	}

	// Check all rigs from rigs.json
	if rigs, err := registeredRigs(townRoot); err == nil {
		for rigName := range rigs {
			beadsDir := FindRigBeadsDir(townRoot, rigName)
			if beadsDir == "" {
				continue
			}
			if db := readExistingDoltDatabase(beadsDir); db != "" {
				owners[db] = rigName + " rig beads"
			}
		}
	}

	// Also check routes.jsonl
	routesPath := filepath.Join(townRoot, ".beads", "routes.jsonl")
	if routesData, readErr := os.ReadFile(routesPath); readErr == nil {
		for _, line := range strings.Split(string(routesData), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var route struct {
				Prefix string `json:"prefix"`
				Path   string `json:"path"`
			}
			if json.Unmarshal([]byte(line), &route) != nil || route.Path == "" {
				continue
			}
			beadsDir := filepath.Join(townRoot, route.Path, ".beads")
			if db := readExistingDoltDatabase(beadsDir); db != "" {
				if _, already := owners[db]; !already {
					// Derive a name from the route path
					parts := strings.Split(route.Path, "/")
					owners[db] = parts[0] + " rig beads"
				}
			}
		}
	}

	// Scan top-level directories for any .beads/metadata.json
	if entries, readErr := os.ReadDir(townRoot); readErr == nil {
		for _, entry := range entries {
			if !entry.IsDir() || entry.Name() == ".beads" || entry.Name() == "mayor" {
				continue
			}
			dirName := entry.Name()
			if db := readExistingDoltDatabase(filepath.Join(townRoot, dirName, ".beads")); db != "" {
				if _, already := owners[db]; !already {
					owners[db] = dirName + " rig beads"
				}
			}
			if db := readExistingDoltDatabase(constants.RigBeadsPath(filepath.Join(townRoot, dirName))); db != "" {
				if _, already := owners[db]; !already {
					owners[db] = dirName + " rig beads"
				}
			}
		}
	}

	// Label protected shared-server databases so `gt dolt list` doesn't render
	// them as orphans. Only labels protected DBs that actually exist on disk —
	// otherwise we'd advertise a phantom owner. Never overwrites a rig-derived
	// label if one is already present.
	config := h.DefaultConfig(townRoot)
	for dbName, label := range protectedSharedServerDatabases() {
		if _, already := owners[dbName]; already {
			continue
		}
		if _, err := os.Stat(filepath.Join(config.DataDir, dbName, ".dolt")); err == nil {
			owners[dbName] = label
		}
	}

	return owners
}

// CollectDatabaseOwners is (*host).CollectDatabaseOwners on the real machine.
func CollectDatabaseOwners(townRoot string) map[string]string {
	return std.CollectDatabaseOwners(townRoot)
}

// RemoveDatabase removes an orphaned database directory from .dolt-data/.
// The caller should verify the database is actually orphaned before calling this.
// If the Dolt server is running, it will DROP the database first.
// If force is false and the database has real user tables, it refuses to remove. (gt-q8f6n)
func (h *host) RemoveDatabase(townRoot, dbName string, force bool) error {
	if isProtectedSharedServerDatabase(dbName) {
		return fmt.Errorf("database %q is a protected shared-server database", dbName)
	}

	config := h.DefaultConfig(townRoot)
	dbPath := filepath.Join(config.DataDir, dbName)

	// Verify the directory exists
	if _, err := os.Stat(filepath.Join(dbPath, ".dolt")); err != nil {
		return fmt.Errorf("database %q not found at %s", dbName, dbPath)
	}

	// Safety check: if DB has real data and force is not set, refuse. (gt-q8f6n, gt-xvh)
	// This prevents destroying legitimate databases that happen to be unreferenced.
	running, _, _ := h.IsRunning(townRoot)
	if !force {
		if running {
			// Server is up — check via SQL for user tables
			// A failed probe (timeout, wedged server, database not loaded) is
			// "unknown", not "no data": fail closed (gt-tk99u). gt dolt cleanup
			// runs when the server is slow, which is exactly when the probe fails.
			hasData, probeErr := h.databaseHasUserTables(townRoot, dbName)
			if probeErr != nil {
				return fmt.Errorf("cannot verify whether database %q has user tables (%w) — fix the server or use --force to remove", dbName, probeErr)
			}
			if hasData {
				return fmt.Errorf("database %q has user tables — use --force to remove", dbName)
			}
		} else {
			// Server is down — check via filesystem size as a safety proxy. (gt-xvh)
			// Databases with >1MB of data are almost certainly not empty orphans.
			// Without the server, we can't query tables, so size is the best heuristic.
			size := dirSize(dbPath)
			const safeRemoveThreshold = 1 << 20 // 1MB
			if size > safeRemoveThreshold {
				return fmt.Errorf("database %q has %s of data (server offline, cannot verify contents) — start server or use --force to remove",
					dbName, formatBytes(size))
			}
		}
	}

	// If server is running, DROP the database first and clean up branch control entries.
	// In Dolt 1.81.x, DROP DATABASE does not automatically remove dolt_branch_control
	// entries for the dropped database. These stale entries cause the database directory
	// to be recreated when connections reference the database name (gt-zlv7l).
	if running {
		// Try to DROP — capture errors for read-only detection (gt-r1cyd)
		if dropErr := h.serverExecSQL(townRoot, fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", dbName)); dropErr != nil {
			if IsReadOnlyError(dropErr.Error()) {
				return fmt.Errorf("DROP put server into read-only mode: %w", dropErr)
			}
			// A server that does not know the database has nothing open, so
			// removing the directory is safe. Any other failure (timeout, lock,
			// connection error) leaves the server possibly holding the files,
			// so without --force stop here rather than delete them from under it
			// (gt-tk99u).
			if !force && !isDatabaseUnknownError(dropErr.Error()) {
				return fmt.Errorf("DROP DATABASE %q failed, directory left in place (use --force to remove anyway): %w", dbName, dropErr)
			}
		}
		// Explicitly clean up branch control entries to prevent the database from being
		// recreated on subsequent connections. `database` is a reserved word, so backtick-quote it.
		_ = h.serverExecSQL(townRoot, fmt.Sprintf("DELETE FROM dolt_branch_control WHERE `database` = '%s'", dbName))
	}

	InvalidateDBCache() // Database removed — bust the cache.

	// Remove the directory
	if err := os.RemoveAll(dbPath); err != nil {
		return fmt.Errorf("removing database directory: %w", err)
	}

	return nil
}

// isDatabaseUnknownError reports whether a DROP DATABASE error says the server
// has no such database.
func isDatabaseUnknownError(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "database not found") ||
		strings.Contains(lower, "does not exist") ||
		strings.Contains(lower, "no such database")
}

// RemoveDatabase is (*host).RemoveDatabase on the real machine.
func RemoveDatabase(townRoot, dbName string, force bool) error {
	return std.RemoveDatabase(townRoot, dbName, force)
}

// databaseHasUserTables checks if a database has tables beyond Dolt system tables.
// Returns (true, nil) if user tables exist, (false, nil) if only system tables or empty.
func (h *host) databaseHasUserTables(townRoot, dbName string) (bool, error) {
	config := h.DefaultConfig(townRoot)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	query := fmt.Sprintf("USE `%s`; SHOW TABLES", dbName)
	// USE <db>; SHOW TABLES needs the running server's catalog to resolve <db>;
	// embedded mode would only see the on-disk layout (see #3518 for precedent).
	cmd := buildServerSQLCmd(ctx, config, "-r", "csv", "-q", query)
	output, err := h.execCombined(cmd)
	if err != nil {
		return false, err
	}

	// Parse output — each line is a table name. Skip Dolt system tables.
	for _, line := range strings.Split(string(output), "\n") {
		table := strings.TrimSpace(line)
		if table == "" || table == "Tables_in_"+dbName || table == "Table" {
			continue
		}
		// Dolt system tables start with "dolt_"
		if !strings.HasPrefix(table, "dolt_") {
			return true, nil
		}
	}
	return false, nil
}

// FindBrokenWorkspaces scans all rig metadata.json files for Dolt server
// configuration where the referenced database doesn't exist in .dolt-data/
// or exists on disk but isn't served by the running Dolt server.
// These workspaces are broken: bd commands will fail or silently create
// isolated local databases instead of connecting to the centralized server.
func (h *host) FindBrokenWorkspaces(townRoot string) ([]BrokenWorkspace, string) {
	var broken []BrokenWorkspace
	var warning string

	// Query the running server once for all served databases.
	// If the server isn't running, servedDBs will be nil and we
	// fall back to filesystem-only checks (previous behavior).
	var servedDBs map[string]bool
	if running, _, _ := h.IsRunning(townRoot); running {
		if served, _, err := h.VerifyDatabasesWithRetry(townRoot, 3); err == nil {
			servedDBs = make(map[string]bool, len(served))
			for _, db := range served {
				servedDBs[strings.ToLower(db)] = true
			}
		} else {
			warning = fmt.Sprintf("Warning: Dolt server is running but could not verify databases: %v\n"+
				"Server-aware checks are disabled; only filesystem checks will be performed.", err)
		}
	}

	// Check town-level beads (hq)
	townBeadsDir := filepath.Join(townRoot, ".beads")
	if ws := h.checkWorkspace(townRoot, "hq", townBeadsDir, servedDBs); ws != nil {
		broken = append(broken, *ws)
	}

	// Check rig-level beads via rigs.json
	rigs, err := registeredRigs(townRoot)
	if err != nil {
		return broken, warning
	}

	for rigName := range rigs {
		beadsDir := FindRigBeadsDir(townRoot, rigName)
		if beadsDir == "" {
			continue
		}
		if ws := h.checkWorkspace(townRoot, rigName, beadsDir, servedDBs); ws != nil {
			broken = append(broken, *ws)
		}
	}

	return broken, warning
}

// FindBrokenWorkspaces is (*host).FindBrokenWorkspaces on the real machine.
func FindBrokenWorkspaces(townRoot string) ([]BrokenWorkspace, string) {
	return std.FindBrokenWorkspaces(townRoot)
}

// checkWorkspace checks a single rig's metadata.json for broken Dolt configuration.
// Returns nil if the workspace is healthy or not configured for Dolt server mode.
func (h *host) checkWorkspace(townRoot, rigName, beadsDir string, servedDBs map[string]bool) *BrokenWorkspace {
	metadataPath := filepath.Join(beadsDir, "metadata.json")
	data, err := os.ReadFile(metadataPath)
	if err != nil {
		return nil
	}

	var metadata struct {
		DoltMode string `json:"dolt_mode"`
		Backend  string `json:"backend"`
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil
	}

	// Only check workspaces configured for Dolt server mode
	if metadata.DoltMode != "server" || metadata.Backend != "dolt" {
		return nil
	}

	dbName := townconfig.DatabaseForBeadsDir(beadsDir)
	if dbName == "" {
		dbName = rigName
	}

	existsOnDisk := h.DatabaseExists(townRoot, dbName)

	// If the server is running (servedDBs != nil), also check that the
	// database is actually being served. A database can exist on disk but
	// not be served if the server was started from a different data
	// directory or needs a restart after migration.
	if existsOnDisk {
		if servedDBs != nil && !servedDBs[strings.ToLower(dbName)] {
			return &BrokenWorkspace{
				RigName:      rigName,
				BeadsDir:     beadsDir,
				ConfiguredDB: dbName,
				NotServed:    true,
			}
		}
		return nil // healthy: exists on disk and (served or server not checked)
	}

	ws := &BrokenWorkspace{
		RigName:      rigName,
		BeadsDir:     beadsDir,
		ConfiguredDB: dbName,
	}

	// Check for local data that could be migrated
	localDoltPath := findLocalDoltDB(beadsDir)
	if localDoltPath != "" {
		ws.HasLocalData = true
		ws.LocalDataPath = localDoltPath
	}

	return ws
}

// RepairWorkspace fixes a broken workspace by creating the missing database
// or migrating local data if present. Returns a description of what was done.
func (h *host) RepairWorkspace(townRoot string, ws BrokenWorkspace) (string, error) {
	if ws.HasLocalData {
		// Migrate local data to centralized location
		if err := h.MigrateRigFromBeads(townRoot, ws.ConfiguredDB, ws.LocalDataPath); err != nil {
			return "", fmt.Errorf("migrating local data for %s: %w", ws.RigName, err)
		}
		return fmt.Sprintf("migrated local data from %s", ws.LocalDataPath), nil
	}

	// No local data — create a fresh database
	result, err := h.InitRig(townRoot, ws.ConfiguredDB)
	if err != nil {
		return "", fmt.Errorf("creating database for %s: %w", ws.RigName, err)
	}
	if result.SkipReason != "" {
		return result.SkipReason, nil
	}
	if !result.Created {
		return "database already exists (no-op)", nil
	}
	return "created new database", nil
}

// RepairWorkspace is (*host).RepairWorkspace on the real machine.
func RepairWorkspace(townRoot string, ws BrokenWorkspace) (string, error) {
	return std.RepairWorkspace(townRoot, ws)
}

// EnsureMetadata writes or updates the metadata.json for a rig's beads directory
// to include proper Dolt server configuration. This prevents the split-brain problem
// where bd falls back to local embedded databases instead of connecting to the
// centralized Dolt server.
//
// For the "hq" rig, it writes to <townRoot>/.beads/metadata.json.
// For other rigs, it writes to mayor/rig/.beads/metadata.json if that path exists,
// otherwise to <townRoot>/<rigName>/.beads/metadata.json.
// EnsureMetadata ensures that the .beads/metadata.json for a rig has correct
// Dolt server configuration.  rigName is the rig's directory name (e.g.
// "beads_el"). When dolt_database is absent the default is rigName, which is
// correct for rigs whose Dolt database name matches their directory name.
// Callers that know the rig uses a short DB prefix (e.g. "be" for "beads_el")
// should pass it as doltDatabase so metadata.json gets the right value.
// It also writes the dolt-server.port file bd reads the port from, or removes a
// stale one when the town names no endpoint.
func (h *host) EnsureMetadata(townRoot, rigName string, doltDatabase ...string) error {
	// Use FindOrCreateRigBeadsDir to atomically resolve and create the directory,
	// avoiding the TOCTOU race where the directory state changes between
	// FindRigBeadsDir's Stat check and our subsequent file operations.
	beadsDir, err := FindOrCreateRigBeadsDir(townRoot, rigName)
	if err != nil {
		return fmt.Errorf("resolving beads directory for rig %q: %w", rigName, err)
	}

	return h.EnsureMetadataForBeadsDir(townRoot, beadsDir, rigName, doltDatabase...)
}

// EnsureMetadata is (*host).EnsureMetadata on the real machine.
func EnsureMetadata(townRoot, rigName string, doltDatabase ...string) error {
	return std.EnsureMetadata(townRoot, rigName, doltDatabase...)
}

// EnsureMetadataForBeadsDir writes or updates metadata.json in a known beads
// directory, and writes the dolt-server.port file beside it that names the
// town's endpoint (or removes that file when the town names none). It only
// writes local config and does not require the Dolt server or database to
// exist, so callers can leave a recoverable rig behind after partial
// initialization failures.
func (h *host) EnsureMetadataForBeadsDir(townRoot, beadsDir, rigName string, doltDatabase ...string) error {
	if beadsDir == "" {
		return fmt.Errorf("beads directory is required")
	}
	if rigName == "" {
		return fmt.Errorf("rig name is required")
	}

	// Determine the Dolt database name to write when the field is absent.
	// Default: rigName (correct when db-name == rig-dir-name, e.g. "gastown").
	// Callers from EnsureAllMetadata pass the actual DB prefix ("at", "be") so
	// that rigs with short prefixes get the correct database name, not the full
	// rig directory name.
	// A registered rig's registry dolt_database outranks the rig name
	// (gt-y3pgh.11).
	explicitDB := len(doltDatabase) > 0 && doltDatabase[0] != ""
	effectiveDB := rigName
	if explicitDB {
		effectiveDB = doltDatabase[0]
	} else if reg := townconfig.RegistryDatabase(townRoot, rigName); reg != "" {
		effectiveDB = reg
	}

	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		return fmt.Errorf("creating beads directory: %w", err)
	}

	metadataPath := filepath.Join(beadsDir, "metadata.json")

	// Acquire per-path mutex for goroutine synchronization.
	// EnsureAllMetadata calls EnsureMetadata concurrently; flock (inter-process)
	// cannot reliably synchronize goroutines within the same process.
	mu := getMetadataMu(metadataPath)
	mu.Lock()
	defer mu.Unlock()

	// Load existing metadata if present (preserve any extra fields)
	existing := make(map[string]interface{})
	if data, err := os.ReadFile(metadataPath); err == nil {
		_ = json.Unmarshal(data, &existing) // best effort
	}

	// The town's server config; its endpoint is the town's (gt-y3pgh.3).
	config := h.DefaultConfig(townRoot)

	// bd dials the port dolt-server.port names, so the file names only an
	// endpoint the town writes on disk. A port the host injects, or the default,
	// is not the town's endpoint (gt-k3kb52). One resolver decides both whether
	// the file is written or removed and which port it holds.
	filePort := 0
	if persisted, named := h.resolvePersistedEndpoint(townRoot); named {
		filePort = persisted.Port
	}

	// Patch dolt server fields. Only write when values actually change so tracked
	// metadata.json files in source repos stay clean.
	changed := false
	dropKey := false
	if existing["database"] != "dolt" {
		existing["database"] = "dolt"
		changed = true
	}
	if existing["backend"] != "dolt" {
		existing["backend"] = "dolt"
		changed = true
	}
	if existing["dolt_mode"] != "server" {
		existing["dolt_mode"] = "server"
		changed = true
	}
	// Fix wrong dolt_database values (not just empty). After a crash or rig
	// addition, metadata.json can end up pointing to the wrong database name
	// (e.g., "beads_gt" instead of "gastown"), causing PROJECT IDENTITY MISMATCH
	// errors that are hard to diagnose and recover from. (gas-tc4)
	if existing["dolt_database"] == nil || existing["dolt_database"] == "" {
		existing["dolt_database"] = effectiveDB
		changed = true
	} else if dbStr, ok := existing["dolt_database"].(string); ok && dbStr != effectiveDB {
		// The existing value differs from what we'd write. When the caller
		// provided an explicit dbName (from EnsureAllMetadata, which resolves
		// the canonical name from rigs.json), always correct. When no explicit
		// dbName was given (effectiveDB == rigName), only correct if the
		// existing value is not a real database — this prevents flip-flop
		// between "at" and "atomize" when two code paths disagree. (gt-9c4)
		if explicitDB || !h.DatabaseExists(townRoot, dbStr) {
			fmt.Fprintf(os.Stderr, "Warning: metadata.json dolt_database was %q, correcting to %q (identity mismatch repair)\n", dbStr, effectiveDB)
			existing["dolt_database"] = effectiveDB
			changed = true
		}
	}

	// Ensure the server host matches the authoritative config. bd reads the
	// port from dolt-server.port (writeDoltPortFile), not from metadata.json.
	// A town without an endpoint leaves the host as it is (gt-y3pgh.3).
	if config.Port > 0 {
		wantHost := h.persistedMetadataHost(townRoot, config)
		if existing["dolt_server_host"] != wantHost {
			existing["dolt_server_host"] = wantHost
			changed = true
		}
		// The deprecated dolt_server_port key is never written: bd warns on it
		// and it can leak across projects. An existing one is removed, only
		// here, after the port file carries the port (gt-49f3pn). A town that
		// names no endpoint on disk keeps it: no port file is written, so it
		// would be the only port source.
		if _, ok := existing["dolt_server_port"]; ok && filePort > 0 {
			dropKey = true
			changed = true
		}
	}

	// Fast path: avoid rewriting metadata.json when already correct. The port
	// file is written or removed on this path too, so a current metadata.json
	// still gets it (gt-2r2och).
	if !changed {
		portChanged, err := writeDoltPortFile(beadsDir, filePort)
		if err != nil {
			return err
		}
		if !portChanged && !h.isWorkspaceStale() {
			// Nothing bd reads changed and the last push landed, so the tree the
			// gateway holds is current; a push here would resend it on every pass.
			return nil
		}
		return h.pushWorkspaceAfterWrite(townRoot)
	}

	// The port file goes first. Once metadata.json no longer carries the key,
	// the port file is the only port source, so a failed write must leave
	// metadata.json as it was, key included (gt-49f3pn).
	portWritten, err := writeDoltPortFile(beadsDir, filePort)
	if err != nil {
		return err
	}
	if portWritten {
		// bd reads the port file, so the gateway's tree is out of date from here
		// on; a later failure in this function must leave it marked, not clean.
		h.setWorkspaceStale(true)
	}
	if dropKey {
		delete(existing, "dolt_server_port")
	}

	data, err := json.MarshalIndent(existing, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling metadata: %w", err)
	}

	if err := atomicfile.WriteFile(metadataPath, append(data, '\n'), 0600); err != nil {
		return fmt.Errorf("writing metadata.json: %w", err)
	}

	return h.pushWorkspaceAfterWrite(townRoot)
}

// writeDoltPortFile writes the decimal port to beadsDir/dolt-server.port, the
// source bd reads the port from (gt-2r2och), and reports whether the file
// changed. It rewrites the file only when its content differs, so an unchanged
// port leaves the file's mtime alone and a caller that pushes the workspace can
// tell a real change from a pass over the same bytes. A port of 0 removes the
// file, and any removal failure but the file being absent is returned: the
// caller passes 0 for a town that names no endpoint on disk (gt-k3kb52), and
// the port file must not outlive the endpoint it named (gt-22vrye).
func writeDoltPortFile(beadsDir string, port int) (bool, error) {
	portPath := filepath.Join(beadsDir, "dolt-server.port")
	if port <= 0 {
		err := os.Remove(portPath)
		if err != nil && !os.IsNotExist(err) {
			return false, fmt.Errorf("removing dolt-server.port: %w", err)
		}
		// A file already absent is the state a removal wants: no change, no error.
		return err == nil, nil
	}
	want := []byte(strconv.Itoa(port))
	if data, err := os.ReadFile(portPath); err == nil && bytes.Equal(data, want) {
		return false, nil
	}
	if err := atomicfile.WriteFile(portPath, want, 0644); err != nil {
		return false, fmt.Errorf("writing dolt-server.port: %w", err)
	}
	return true, nil
}

// persistedMetadataHost is the host metadata.json names. The town root is
// bind-mounted into the daemon's container, so a file the container writes is
// read by the Mac too: it must name the endpoint every non-container process
// uses (dolt.host), never dolt.container_host, which only resolves from inside
// the container (gt-qpeei.17). A town that names an endpoint but no dolt.host
// is reached on the loopback, the default every other process takes; only a
// town that names no endpoint at all falls back to the server config's host.
func (h *host) persistedMetadataHost(townRoot string, cfg *Config) string {
	if ep, ok := h.resolvePersistedEndpoint(townRoot); ok {
		if ep.Host != "" {
			return ep.Host
		}
		return "127.0.0.1"
	}
	return cfg.EffectiveHost()
}

// EnsureMetadataForBeadsDir is (*host).EnsureMetadataForBeadsDir on the real machine.
func EnsureMetadataForBeadsDir(townRoot, beadsDir, rigName string, doltDatabase ...string) error {
	return std.EnsureMetadataForBeadsDir(townRoot, beadsDir, rigName, doltDatabase...)
}

// buildRigPrefixMap reads rigs.json and returns a map from Dolt database name
// (beads prefix without the trailing hyphen) to the rig directory name.
// Example: {"be": "beads_el", "sw": "sooper_whisper"}.
// Rigs where the database name equals the directory name are not included.
func buildRigPrefixMap(townRoot string) map[string]string {
	result := make(map[string]string)
	rigs, err := registeredRigs(townRoot)
	if err != nil {
		return result
	}
	for rigName, info := range rigs {
		if info.BeadsConfig == nil {
			continue
		}
		prefix := strings.TrimSuffix(info.BeadsConfig.Prefix, "-")
		if prefix != "" && prefix != rigName {
			result[prefix] = rigName
		}
	}
	return result
}

// EnsureAllMetadata updates metadata.json for all rig databases known to the
// Dolt server. This is the fix for the split-brain problem where worktrees
// each have their own isolated database.
//
// For rigs that use a short DB prefix (e.g. database "be" for the "beads_el"
// rig), EnsureAllMetadata resolves the rig name from rigs.json and writes the
// correct dolt_database value ("be") so that event polling connects to
// the right database instead of a non-existent "beads_el" database.
func (h *host) EnsureAllMetadata(townRoot string) (updated []string, errs []error) {
	databases, err := h.ListDatabases(townRoot)
	if err != nil {
		return nil, []error{fmt.Errorf("listing databases: %w", err)}
	}

	// Map from DB prefix to rig directory name, e.g. "be" -> "beads_el".
	// Merge routes.jsonl (routes) and rigs.json (prefixes); rigs.json wins on
	// conflict. Rigs where db-name == rig-dir-name are not in this map and fall
	// through to the default behavior (rigName = dbName).
	//
	// rigCanonical inverts the rigs.json prefix map (rig -> canonical DB name).
	// rigs.json is authoritative: when both a stale alias (e.g. "beads") and
	// the canonical database ("be") exist, candidate selection must converge on
	// the canonical name rather than preserving the stale one. (gt-ddb)
	dbToRig := buildDatabaseToRigMap(townRoot)
	rigCanonical := make(map[string]string)
	for k, v := range buildRigPrefixMap(townRoot) {
		dbToRig[k] = v
		rigCanonical[v] = k
	}
	// The registry's dolt_database (gt-y3pgh.11) outranks every inference:
	// it is the rig's database, and metadata.json is kept equal to it for bd.
	registryDB := make(map[string]string)
	if rigs, err := registeredRigs(townRoot); err == nil {
		for rig, entry := range rigs {
			if entry.DoltDatabase != "" {
				registryDB[rig] = entry.DoltDatabase
				dbToRig[entry.DoltDatabase] = rig
			}
		}
	}

	// Group candidate database names by rig. When routes.jsonl and rigs.json
	// use different prefixes for the same rig (e.g. "gas" vs "gt" both map to
	// "gastown"), multiple databases may exist for the same rig. Processing
	// them all causes oscillation: each one overwrites the other's
	// dolt_database correction on every startup. (gas-ar0)
	rigCandidates := make(map[string][]string) // rig -> candidate db names
	for _, dbName := range databases {
		rigName := dbName
		if mapped, ok := dbToRig[dbName]; ok {
			rigName = mapped
		}
		if dbName == "hq" {
			rigName = "hq"
		}
		rigCandidates[rigName] = append(rigCandidates[rigName], dbName)
	}

	for rigName, candidates := range rigCandidates {
		// When multiple databases map to the same rig, choose one effective
		// DB name. Authority order:
		//   0. The registry's dolt_database, when that database exists.
		//   1. The canonical name declared in rigs.json, when that database
		//      exists — a stale alias left behind by a migration must not win
		//      just because metadata.json still points at it. (gt-ddb)
		//   2. Whatever is already in metadata.json (if it's among the valid
		//      candidates), to avoid oscillating between aliases. (gas-ar0)
		//   3. The first candidate (alphabetical, from os.ReadDir ordering).
		dbName := candidates[0]
		if reg, ok := registryDB[rigName]; ok && slices.Contains(candidates, reg) {
			dbName = reg
		} else if canonical, ok := rigCanonical[rigName]; ok && slices.Contains(candidates, canonical) {
			dbName = canonical
		} else if len(candidates) > 1 {
			dbName = pickDBForRig(townRoot, rigName, candidates)
		}
		// Pass dbName explicitly so EnsureMetadata writes the correct
		// dolt_database value ("be") rather than the rig dir name ("beads_el").
		if err := h.EnsureMetadata(townRoot, rigName, dbName); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", dbName, err))
		} else {
			updated = append(updated, dbName)
		}
	}

	return updated, errs
}

// EnsureAllMetadata is (*host).EnsureAllMetadata on the real machine.
func EnsureAllMetadata(townRoot string) (updated []string, errs []error) {
	return std.EnsureAllMetadata(townRoot)
}

// pickDBForRig selects which database name to use for a rig when multiple
// candidates exist. Prefers the value already in metadata.json to avoid
// oscillating corrections between two valid aliases for the same rig.
func pickDBForRig(townRoot, rigName string, candidates []string) string {
	beadsDir := FindRigBeadsDir(townRoot, rigName)
	if beadsDir != "" {
		if existingDB := configpkg.BeadsMetadataDatabase(beadsDir); existingDB != "" {
			for _, c := range candidates {
				if c == existingDB {
					return c // Already correct — no repair needed
				}
			}
		}
	}
	return candidates[0] // Default: first (alphabetical from os.ReadDir)
}

// buildDatabaseToRigMap loads routes.jsonl and builds a map from database name
// (prefix without hyphen) to rig name (first component of the path).
// For example: "bd" -> "beads", "gt" -> "gastown", "sw" -> "sallaWork"
func buildDatabaseToRigMap(townRoot string) map[string]string {
	result := make(map[string]string)
	beadsDir := filepath.Join(townRoot, ".beads")
	routes, err := beads.LoadRoutes(beadsDir)
	if err != nil {
		return result // Return empty map on error
	}
	for _, route := range routes {
		// Extract rig name from path (first component before "/")
		// e.g., "beads/mayor/rig" -> "beads", "gastown/mayor/rig" -> "gastown"
		prefix := strings.TrimSuffix(route.Prefix, "-")
		parts := strings.Split(route.Path, "/")
		if len(parts) > 0 && parts[0] != "" && parts[0] != "." {
			result[prefix] = parts[0]
		}
	}
	return result
}

// FindRigBeadsDir returns the .beads directory path for a rig (read-only lookup).
// For "hq", returns <townRoot>/.beads.
// For other rigs, returns the constants.RigBeadsPath candidate if it exists
// (<townRoot>/<rigName>/.beads once that holds the beads files, otherwise
// <townRoot>/<rigName>/mayor/rig/.beads), otherwise
// <townRoot>/<rigName>/.beads if it exists (following a redirect
// file if one is present, rather than returning the redirect directory
// itself — see gt-3sck),
// otherwise <townRoot>/<rigName>/.beads (for creation by caller).
//
// WARNING: This function has a TOCTOU race — the returned directory may change
// state between the Stat check and the caller's operation. For write operations
// that need the directory to exist, use FindOrCreateRigBeadsDir instead.
// For read-only operations, handle errors on the returned path gracefully.
func FindRigBeadsDir(townRoot, rigName string) string {
	if townRoot == "" || rigName == "" {
		return ""
	}
	if rigName == "hq" {
		return filepath.Join(townRoot, ".beads")
	}

	// Prefer the RigBeadsPath candidate: <rig>/.beads once it holds the beads
	// files, otherwise mayor/rig/.beads (the tracked-beads location until then)
	mayorBeads := constants.RigBeadsPath(filepath.Join(townRoot, rigName))
	if _, err := os.Stat(mayorBeads); err == nil {
		return mayorBeads
	}

	// Fall back to rig-root .beads
	rigBeads := filepath.Join(townRoot, rigName, ".beads")
	if _, err := os.Stat(rigBeads); err == nil {
		// If rig-root .beads is itself a redirect (e.g. to mayor/rig/.beads
		// that failed its Stat check above due to a transient race), honor
		// it: the redirect target is authoritative, not the directory that
		// merely points to it. (gt-3sck)
		if resolved := beads.ResolveBeadsDir(filepath.Join(townRoot, rigName)); resolved != rigBeads {
			return resolved
		}
		return rigBeads
	}

	// Neither exists; return rig-root path (consistent with FindOrCreateRigBeadsDir)
	return rigBeads
}

// FindOrCreateRigBeadsDir atomically resolves and ensures the .beads directory
// exists for a rig. Unlike FindRigBeadsDir, this combines directory resolution
// with creation to avoid TOCTOU races where the directory state changes between
// the existence check and the caller's write operation.
//
// Use this for write operations (EnsureMetadata, etc.) where the directory must
// exist. Use FindRigBeadsDir for read-only lookups where graceful failure on
// missing directories is acceptable.
func FindOrCreateRigBeadsDir(townRoot, rigName string) (string, error) {
	if townRoot == "" {
		return "", fmt.Errorf("townRoot cannot be empty")
	}
	if rigName == "" {
		return "", fmt.Errorf("rigName cannot be empty")
	}
	if rigName == "hq" {
		dir := filepath.Join(townRoot, ".beads")
		if err := os.MkdirAll(dir, 0755); err != nil {
			return "", fmt.Errorf("creating HQ beads dir: %w", err)
		}
		return dir, nil
	}

	// Check mayor/rig/.beads first (canonical location).
	// Use MkdirAll as an idempotent existence check+create to close the
	// TOCTOU window between os.Stat and the caller's file operations.
	mayorBeads := constants.RigBeadsPath(filepath.Join(townRoot, rigName))
	if _, err := os.Stat(mayorBeads); err == nil {
		// Ensure it still exists (no-op if present, recreates if deleted)
		if err := os.MkdirAll(mayorBeads, 0755); err != nil {
			return "", fmt.Errorf("ensuring mayor beads dir: %w", err)
		}
		return mayorBeads, nil
	}

	// Check rig-root .beads
	rigBeads := filepath.Join(townRoot, rigName, ".beads")
	if _, err := os.Stat(rigBeads); err == nil {
		// If rig-root .beads redirects elsewhere, honor the redirect instead
		// of writing/creating files (like metadata.json) directly in the
		// redirect directory — doing so would shadow the redirect and cause
		// PROJECT IDENTITY MISMATCH errors for every subsequent bd call from
		// this directory. (gt-3sck)
		if resolved := beads.ResolveBeadsDir(filepath.Join(townRoot, rigName)); resolved != rigBeads {
			if err := os.MkdirAll(resolved, 0755); err != nil {
				return "", fmt.Errorf("ensuring redirect target beads dir: %w", err)
			}
			return resolved, nil
		}
		if err := os.MkdirAll(rigBeads, 0755); err != nil {
			return "", fmt.Errorf("ensuring rig beads dir: %w", err)
		}
		return rigBeads, nil
	}

	// Neither exists — create rig-root .beads (NOT mayor path).
	// The mayor/rig/.beads path should only be used when the source repo
	// has tracked beads (checked out via git clone). Creating it here would
	// cause InitBeads to misdetect an untracked repo as having tracked beads,
	// taking the redirect early-return and skipping config.yaml creation
	// (see rig/manager.go InitBeads).
	if err := os.MkdirAll(rigBeads, 0755); err != nil {
		return "", fmt.Errorf("creating beads dir: %w", err)
	}

	return rigBeads, nil
}

// GetActiveConnectionCount queries the Dolt server to get the number of active connections.
// Uses `dolt sql` to query information_schema.PROCESSLIST, which avoids needing
// a MySQL driver dependency. Returns 0 if the server is unreachable or the query fails.
func (h *host) GetActiveConnectionCount(townRoot string) (int, error) {
	config := h.DefaultConfig(townRoot)

	// Use dolt sql-client to query the server with a timeout to prevent
	// hanging indefinitely if the Dolt server is unresponsive.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Always connect as a TCP client to the running server, even for local servers.
	// Without explicit --host/--port, dolt sql runs in embedded mode which loads all
	// databases into memory — causing OOM kills on large data dirs.
	// Note: --host, --port, --user, --no-tls are dolt GLOBAL args and must come
	// BEFORE the "sql" subcommand.
	fullArgs := []string{
		"--host", config.EffectiveHost(),
		"--port", strconv.Itoa(config.Port),
		"--user", config.User,
		"--no-tls",
		"sql",
		"-r", "csv",
		"-q", "SELECT COUNT(*) AS cnt FROM information_schema.PROCESSLIST",
	}
	cmd := exec.CommandContext(ctx, "dolt", fullArgs...)
	// GH#2537: Set cmd.Dir to the server's data directory to prevent dolt from
	// creating stray .doltcfg/privileges.db files in the caller's CWD. Even in
	// TCP client mode, dolt may auto-create .doltcfg/ in the working directory.
	dir, err := ClientWorkDir(config)
	if err != nil {
		return 0, err
	}
	cmd.Dir = dir
	// Always set DOLT_CLI_PASSWORD to prevent interactive password prompt.
	// When empty, dolt connects without a password (which is the default for local servers).
	cmd.Env = append(h.environ(), "DOLT_CLI_PASSWORD="+config.Password)
	setProcessGroup(cmd)
	output, err := h.execCombined(cmd)
	if err != nil {
		return 0, fmt.Errorf("querying connection count: %w (output: %s)", err, strings.TrimSpace(string(output)))
	}

	// Parse CSV output: "cnt\n5\n"
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) < 2 {
		return 0, fmt.Errorf("unexpected output from connection count query: %s", string(output))
	}
	count, err := strconv.Atoi(strings.TrimSpace(lines[len(lines)-1]))
	if err != nil {
		return 0, fmt.Errorf("parsing connection count %q: %w", lines[len(lines)-1], err)
	}

	return count, nil
}

// GetActiveConnectionCount is (*host).GetActiveConnectionCount on the real machine.
func GetActiveConnectionCount(townRoot string) (int, error) {
	return std.GetActiveConnectionCount(townRoot)
}

// HasConnectionCapacity checks whether the Dolt server has capacity for new connections.
// Returns true if the active connection count is below the threshold (80% of max_connections).
// Returns false with error if the connection count cannot be determined — fail closed
// to prevent connection storms that cause read-only mode (gt-lfc0d).
func (h *host) HasConnectionCapacity(townRoot string) (bool, int, error) {
	config := h.DefaultConfig(townRoot)
	maxConn := config.MaxConnections
	if maxConn <= 0 {
		maxConn = 1000 // Dolt default
	}

	active, err := h.GetActiveConnectionCount(townRoot)
	if err != nil {
		// Fail closed: if we can't check, the server may be overloaded
		return false, 0, err
	}

	// Use 80% threshold to leave headroom for existing operations
	threshold := (maxConn * 80) / 100
	if threshold < 1 {
		threshold = 1
	}

	return active < threshold, active, nil
}

// HasConnectionCapacity is (*host).HasConnectionCapacity on the real machine.
func HasConnectionCapacity(townRoot string) (bool, int, error) {
	return std.HasConnectionCapacity(townRoot)
}

// HealthMetrics holds resource monitoring data for the Dolt server.
type HealthMetrics struct {
	// Connections is the number of active connections (from information_schema.PROCESSLIST).
	Connections int `json:"connections"`

	// MaxConnections is the configured maximum connections.
	MaxConnections int `json:"max_connections"`

	// ConnectionPct is the percentage of max connections in use.
	ConnectionPct float64 `json:"connection_pct"`

	// DiskUsageBytes is the total size of the .dolt-data/ directory.
	DiskUsageBytes int64 `json:"disk_usage_bytes"`

	// DiskUsageHuman is a human-readable disk usage string.
	DiskUsageHuman string `json:"disk_usage_human"`

	// FootprintBytes is the server process's physical memory footprint in
	// bytes, as vmmap reports it (macOS only). It is the number that matters
	// where RSS overstates: freed C memory the kernel has not reclaimed stays
	// in the resident size. Zero means the footprint could not be read — the
	// platform has no vmmap, the server has no PID, or vmmap failed.
	FootprintBytes int64 `json:"footprint_bytes"`

	// FootprintPeakBytes is the highest physical footprint the server process
	// has reached, in bytes (macOS only). Zero means it could not be read.
	FootprintPeakBytes int64 `json:"footprint_peak_bytes"`

	// QueryLatency is the time taken for a SELECT active_branch() round-trip.
	// Note: json.Marshal emits nanoseconds for time.Duration. Consumers should use
	// ServerHealth.LatencyMs (int64 milliseconds) for JSON output instead.
	QueryLatency time.Duration `json:"query_latency_ns"`

	// ReadOnly indicates whether the server is in read-only mode.
	// When true, the server accepts reads but rejects all writes.
	ReadOnly bool `json:"read_only"`

	// LastCommitAge is the time since the most recent Dolt commit across all databases.
	// A large gap (>1 hour) may indicate the server was down or writes are failing.
	// Note: json.Marshal emits nanoseconds for time.Duration. Consumers should use
	// ServerHealth.LastCommitAgeSec (float64 seconds) for JSON output instead.
	LastCommitAge time.Duration `json:"last_commit_age_ns"`

	// LastCommitDB is the database that had the most recent commit.
	LastCommitDB string `json:"last_commit_db,omitempty"`

	// Healthy indicates whether the server is within acceptable resource limits.
	Healthy bool `json:"healthy"`

	// Warnings contains any degradation warnings (non-fatal).
	Warnings []string `json:"warnings,omitempty"`
}

// GetHealthMetrics collects resource monitoring metrics from the Dolt server.
// Returns partial metrics if some checks fail — always returns what it can.
func (h *host) GetHealthMetrics(townRoot string) *HealthMetrics {
	config := h.DefaultConfig(townRoot)
	metrics := &HealthMetrics{
		Healthy:        true,
		MaxConnections: config.MaxConnections,
	}
	if metrics.MaxConnections <= 0 {
		metrics.MaxConnections = 1000 // Dolt default
	}

	// 1. Query latency: time a SELECT active_branch()
	latency, err := h.MeasureQueryLatency(townRoot)
	if err == nil {
		metrics.QueryLatency = latency
		if latency > 1*time.Second {
			metrics.Warnings = append(metrics.Warnings,
				fmt.Sprintf("query latency %v exceeds 1s threshold — server may be under stress", latency.Round(time.Millisecond)))
		}
	}

	// 2. Connection count
	connCount, err := h.GetActiveConnectionCount(townRoot)
	if err == nil {
		metrics.Connections = connCount
		metrics.ConnectionPct = float64(connCount) / float64(metrics.MaxConnections) * 100
		if metrics.ConnectionPct >= 80 {
			metrics.Healthy = false
			metrics.Warnings = append(metrics.Warnings,
				fmt.Sprintf("connection count %d is %.0f%% of max %d — approaching limit",
					connCount, metrics.ConnectionPct, metrics.MaxConnections))
		}
	}

	// 3. Disk usage. A host with no data directory (a pod has none) reads
	// as unavailable, not as 0 B: dirSize swallows the stat error.
	if _, err := os.Stat(config.DataDir); err != nil {
		metrics.DiskUsageHuman = "unavailable (no data directory on this host)"
	} else {
		diskBytes := dirSize(config.DataDir)
		metrics.DiskUsageBytes = diskBytes
		metrics.DiskUsageHuman = formatBytes(diskBytes)
	}

	// 4. Physical memory footprint. RSS overstates what the server holds, so
	// the footprint vmmap reports is the number the status shows. It is
	// reported, never acted on: a platform or a process that cannot answer
	// leaves the fields zero and adds no warning.
	if h.platformOS() == "darwin" {
		if _, pid, err := h.IsRunning(townRoot); err == nil && pid > 0 {
			metrics.FootprintBytes, metrics.FootprintPeakBytes = h.serverFootprint(pid)
		}
	}

	// 5. Read-only probe: attempt a test write
	probe := h.CheckReadOnly(townRoot)
	metrics.ReadOnly = probe.IsFail()
	if probe.IsFail() {
		metrics.Healthy = false
		metrics.Warnings = append(metrics.Warnings,
			"server is in READ-ONLY mode — requires restart to recover")
	} else if probe.IsUnknown() && !errors.Is(probe.Err(), errNoProbeDatabase) {
		// Not read-only as far as anyone can tell, but nobody could tell:
		// ReadOnly=false must not read as a passed probe.
		metrics.Warnings = append(metrics.Warnings,
			fmt.Sprintf("read-only probe could not run: %v", probe.Err()))
	}

	// 6. Commit freshness: check the most recent commit across all databases.
	// A gap >1 hour suggests writes are failing or the server was recently down.
	if commitAge, commitDB, err := h.GetLastCommitAge(townRoot); err == nil {
		metrics.LastCommitAge = commitAge
		metrics.LastCommitDB = commitDB
		if commitAge > 1*time.Hour {
			metrics.Warnings = append(metrics.Warnings,
				fmt.Sprintf("last Dolt commit was %v ago (db: %s) — possible commit gap",
					commitAge.Round(time.Minute), commitDB))
		}
	}

	return metrics
}

// GetHealthMetrics is (*host).GetHealthMetrics on the real machine.
func GetHealthMetrics(townRoot string) *HealthMetrics {
	return std.GetHealthMetrics(townRoot)
}

// errNoProbeDatabase means CheckReadOnly had no database to aim its write
// probe at. It is Unknown like any probe that could not run; RecoverReadOnly
// names it as its one deliberate no-op.
var errNoProbeDatabase = errors.New("no database to probe")

// CheckReadOnly probes the Dolt server to detect read-only state by attempting
// a test write. The server can enter read-only mode under concurrent write load
// ("cannot update manifest: database is read only") and will NOT self-recover.
// Returns guard.Result: Pass if the server is writable, Fail if it is
// read-only, Unknown if the probe could not run — no database to aim at, or
// the write probe failed for some reason other than read-only. Unknown is not
// "writable": a caller that acts only on Fail has decided that itself
// (gt-udrrw, gt-bfale).
func (h *host) CheckReadOnly(townRoot string) guard.Result {
	config := h.DefaultConfig(townRoot)

	// Need a database to test writes against
	databases, err := h.ListDatabases(townRoot)
	if err != nil {
		return guard.Unknown(fmt.Errorf("listing databases for write probe: %w", err))
	}
	if len(databases) == 0 {
		return guard.Unknown(errNoProbeDatabase)
	}

	db := databases[0]
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Attempt a write operation: create a temp table, write a row, drop it.
	// If the server is in read-only mode, this will fail with a characteristic error.
	query := fmt.Sprintf(
		"USE `%s`; CREATE TABLE IF NOT EXISTS `__gt_health_probe` (v INT PRIMARY KEY); REPLACE INTO `__gt_health_probe` VALUES (1); DROP TABLE IF EXISTS `__gt_health_probe`",
		db,
	)
	// DDL probe (CREATE/REPLACE/DROP) must land on the running server; embedded
	// mode would mutate disk without notifying the live catalog (#3518/#3641).
	cmd := buildServerSQLCmd(ctx, config, "-q", query)

	output, err := h.execCombined(cmd)
	if err != nil {
		msg := strings.TrimSpace(string(output))
		if IsReadOnlyError(msg) {
			return guard.Fail(msg)
		}
		return guard.Unknown(fmt.Errorf("write probe failed: %w (%s)", err, msg))
	}

	return guard.Pass()
}

// CheckReadOnly is (*host).CheckReadOnly on the real machine.
func CheckReadOnly(townRoot string) guard.Result {
	return std.CheckReadOnly(townRoot)
}

// IsReadOnlyError checks if an error message indicates a Dolt read-only state.
// The characteristic error is "cannot update manifest: database is read only".
func IsReadOnlyError(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "read only") ||
		strings.Contains(lower, "read-only") ||
		strings.Contains(lower, "readonly")
}

// RecoverReadOnly detects a read-only Dolt server, restarts it, and verifies
// recovery. This is the gt-level counterpart to the daemon's auto-recovery:
// when a gt command (spawn, done, etc.) encounters persistent read-only errors,
// it can call this to attempt recovery without waiting for the daemon's 30s loop.
// Returns nil if recovery succeeded, an error if recovery failed or wasn't needed.
func (h *host) RecoverReadOnly(townRoot string) error {
	probe := h.CheckReadOnly(townRoot)
	if probe.IsUnknown() && !errors.Is(probe.Err(), errNoProbeDatabase) {
		return fmt.Errorf("read-only probe failed: %w", probe.Err())
	}
	if !probe.IsFail() {
		// Writable, or (errNoProbeDatabase) nothing to probe: no recovery needed.
		return nil
	}

	fmt.Printf("Dolt server is in read-only mode, attempting recovery...\n")

	// Stop the server
	if err := h.Stop(townRoot); err != nil {
		// Server might already be stopped or unreachable
		style.PrintWarning("stop returned error (proceeding with restart): %v", err)
	}

	// Brief pause for cleanup
	h.wait(1 * time.Second)

	// Restart the server
	if err := h.Start(townRoot); err != nil {
		return fmt.Errorf("failed to restart Dolt server: %w", err)
	}

	// Verify recovery with exponential backoff (server may need time to become writable)
	const maxAttempts = 5
	const baseBackoff = 500 * time.Millisecond
	const maxBackoff = 8 * time.Second

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		backoff := baseBackoff
		for i := 1; i < attempt; i++ {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
				break
			}
		}
		h.wait(backoff)

		probe = h.CheckReadOnly(townRoot)
		if probe.IsUnknown() {
			if attempt == maxAttempts {
				return fmt.Errorf("post-restart probe failed after %d attempts: %w", maxAttempts, probe.Err())
			}
			continue
		}
		if probe.IsPass() {
			fmt.Printf("Dolt server recovered from read-only state\n")
			return nil
		}
	}

	return fmt.Errorf("Dolt server still read-only after restart (%d verification attempts)", maxAttempts)
}

// RecoverReadOnly is (*host).RecoverReadOnly on the real machine.
func RecoverReadOnly(townRoot string) error {
	return std.RecoverReadOnly(townRoot)
}

// MeasureQueryLatency times a SELECT active_branch() query against the Dolt server.
// Per Tim Sehn (Dolt CEO): active_branch() is a lightweight probe that won't block
// behind queued queries, unlike SELECT 1 which goes through the full query executor.
// Uses a direct TCP connection via the Go MySQL driver to measure actual query
// latency, not subprocess startup time.
func (h *host) MeasureQueryLatency(townRoot string) (time.Duration, error) {
	config := h.DefaultConfig(townRoot)

	dsn, err := config.tcpDSN()
	if err != nil {
		return 0, err
	}
	db, err := h.openMySQL(dsn)
	if err != nil {
		return 0, fmt.Errorf("opening mysql connection: %w", err)
	}
	defer db.Close()

	db.SetConnMaxLifetime(5 * time.Second)
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	start := h.clockNow()
	// NullString: the DSN selects no database, and active_branch() is NULL
	// outside one. Scanning into a string failed every probe on a healthy
	// server, which GetHealthMetrics discarded (latency read 0) and the
	// doctor_dog precheck read as unreachable (claude-l5w).
	var branch sql.NullString
	err = db.QueryRowContext(ctx, "SELECT active_branch()").Scan(&branch)
	elapsed := h.clockNow().Sub(start)

	if err != nil {
		return 0, fmt.Errorf("SELECT active_branch() failed: %w", err)
	}

	return elapsed, nil
}

// MeasureQueryLatency is (*host).MeasureQueryLatency on the real machine.
func MeasureQueryLatency(townRoot string) (time.Duration, error) {
	return std.MeasureQueryLatency(townRoot)
}

// GetLastCommitAge returns the age and database name of the most recent Dolt commit
// across all databases. This detects commit gaps — periods where no writes persisted.
//
// Uses database/sql (like MeasureQueryLatency) rather than dolt subprocess to avoid
// subprocess startup overhead dominating the measurement.
func (h *host) GetLastCommitAge(townRoot string) (time.Duration, string, error) {
	config := h.DefaultConfig(townRoot)

	dsn, err := config.tcpDSN()
	if err != nil {
		return 0, "", err
	}
	db, err := h.openMySQL(dsn)
	if err != nil {
		return 0, "", fmt.Errorf("opening mysql connection: %w", err)
	}
	defer db.Close()

	db.SetConnMaxLifetime(5 * time.Second)
	db.SetMaxOpenConns(1)

	databases, err := h.ListDatabases(townRoot)
	if err != nil || len(databases) == 0 {
		return 0, "", fmt.Errorf("listing databases: %w", err)
	}

	var mostRecent time.Time
	var mostRecentDB string

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	for _, dbName := range databases {
		var dateStr string
		query := fmt.Sprintf("SELECT MAX(date) FROM `%s`.dolt_log LIMIT 1", dbName)
		if err := db.QueryRowContext(ctx, query).Scan(&dateStr); err != nil {
			continue // Skip databases that fail (e.g., no dolt_log)
		}
		// Dolt's dolt_log.date is DATETIME(6) (microsecond precision). Without
		// parseTime=true in the DSN, the Go MySQL driver returns this as a string
		// like "2025-03-28 12:34:56.123456". Go's ".999" fractional format accepts
		// any number of trailing digits (1-9), correctly parsing both millisecond
		// and microsecond timestamps. RFC3339 fallback handles version differences.
		t, err := time.Parse("2006-01-02 15:04:05.999", dateStr)
		if err != nil {
			t, err = time.Parse(time.RFC3339, dateStr)
			if err != nil {
				continue
			}
		}
		if t.After(mostRecent) {
			mostRecent = t
			mostRecentDB = dbName
		}
	}

	if mostRecent.IsZero() {
		return 0, "", fmt.Errorf("no commits found in any database")
	}

	return h.clockNow().Sub(mostRecent), mostRecentDB, nil
}

// GetLastCommitAge is (*host).GetLastCommitAge on the real machine.
func GetLastCommitAge(townRoot string) (time.Duration, string, error) {
	return std.GetLastCommitAge(townRoot)
}

// dirSize returns the total size of a directory tree in bytes.
func dirSize(path string) int64 {
	var total int64
	_ = filepath.Walk(path, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // skip errors
		}
		if !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// formatBytes returns a human-readable size string.
func formatBytes(b int64) string {
	const (
		KB = 1024
		MB = KB * 1024
		GB = MB * 1024
	)
	switch {
	case b >= GB:
		return fmt.Sprintf("%.1f GB", float64(b)/float64(GB))
	case b >= MB:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(MB))
	case b >= KB:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(KB))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

// moveDir moves a directory from src to dest. It first tries os.Rename for
// efficiency, but falls back to copy+delete if src and dest are on different
// filesystems (which causes EXDEV error on rename).
func (h *host) moveDir(src, dest string) error {
	if err := os.Rename(src, dest); err == nil {
		return nil
	} else if !errors.Is(err, syscall.EXDEV) {
		return err
	}

	// Cross-filesystem: copy then delete source
	if runtime.GOOS == "windows" {
		cmd := exec.Command("robocopy", src, dest, "/E", "/MOVE", "/R:1", "/W:1")
		setProcessGroup(cmd)
		if _, err := h.exec(cmd); err != nil {
			// robocopy returns 1 for success with copies
			if code := exitCode(err); code >= 0 && code <= 7 {
				return nil
			}
			return fmt.Errorf("robocopy: %w", err)
		}
		return nil
	}
	cmd := exec.Command("cp", "-a", src, dest)
	setProcessGroup(cmd)
	if _, err := h.exec(cmd); err != nil {
		return fmt.Errorf("copying directory: %w", err)
	}
	if err := os.RemoveAll(src); err != nil {
		return fmt.Errorf("removing source after copy: %w", err)
	}
	return nil
}

// serverExecSQL executes a SQL statement against the Dolt server without targeting
// a specific database. Used for server-level commands like CREATE DATABASE.
//
// Always connects via explicit --host/--port flags to ensure the command goes
// through the running sql-server process. Without these flags, `dolt sql` runs
// in embedded mode (even from the data directory), which creates databases on
// applyWaitTimeout sets MySQL's `wait_timeout` server variable on the running
// Dolt server so idle connections close in seconds rather than Dolt's 8-hour
// default. Under sustained load this is the difference between healthy
// connection turnover and a death spiral that exhausts max_connections.
// See gh-3623.
//
// Best-effort: a failure here is logged but does not fail the start, since
// the server is already up and serving traffic. Callers can still operate;
// they just inherit the long Dolt default.
func (h *host) applyWaitTimeout(townRoot string, config *Config) {
	if config.WaitTimeoutSec <= 0 {
		return
	}
	query := buildWaitTimeoutQuery(config.WaitTimeoutSec)
	if err := h.serverExecSQL(townRoot, query); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not set Dolt wait_timeout=%ds: %v\n", config.WaitTimeoutSec, err)
	}
}

// buildWaitTimeoutQuery returns the SET GLOBAL statement applyWaitTimeout
// dispatches. Extracted for direct testability.
func buildWaitTimeoutQuery(seconds int) string {
	return fmt.Sprintf("SET GLOBAL wait_timeout = %d", seconds)
}

// applyTimeZone sets MySQL's `time_zone` server variable on the running Dolt
// server so server-side `NOW()` and `CURRENT_TIMESTAMP` agree with Go-side
// `h.clockNow().UTC()` writes. Without this override Dolt inherits the host TZ,
// which makes ad-hoc `dolt sql` queries against `created_at`/`closed_at`
// produce nonsense diffs (e.g. wisps appear hours in the future). The reaper
// itself binds Go-side UTC values and is unaffected, but humans triaging
// wisp lifecycle issues are routinely misled — see hq-57jr8.
//
// Best-effort: a failure here is logged but does not fail the start.
func (h *host) applyTimeZone(townRoot string, config *Config) {
	if config.TimeZone == "" {
		return
	}
	query := buildTimeZoneQuery(config.TimeZone)
	if err := h.serverExecSQL(townRoot, query); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not set Dolt time_zone=%q: %v\n", config.TimeZone, err)
	}
}

// buildTimeZoneQuery returns the SET GLOBAL statement applyTimeZone dispatches.
// Extracted for direct testability.
func buildTimeZoneQuery(tz string) string {
	return fmt.Sprintf("SET GLOBAL time_zone = '%s'", tz)
}

// disk but does NOT register them with the live server catalog. This caused
// "database not found" errors during gt rig add.
func (h *host) serverExecSQL(townRoot, query string) error {
	config := h.DefaultConfig(townRoot)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := buildServerSQLCmd(ctx, config, "-q", query)
	output, err := h.execCombined(cmd)
	if err != nil {
		return fmt.Errorf("%w (output: %s)", err, strings.TrimSpace(string(output)))
	}
	return nil
}

// ClientWorkDir is the working directory a dolt client command runs in: the
// server's data directory when it exists on this machine, else a directory that
// does, under the town root. In a pod the Dolt server is remote and the town has
// no data directory; a missing Dir would fail the exec with "fork/exec dolt: no
// such file or directory" although the binary is fine (gt-1saf37). The fallback
// is private (0700) and empty, so dolt's stray .doltcfg files still land
// somewhere harmless (GH#2537). A town root that is unset falls back to the
// system temporary directory. The JSONL backup runs its dolt commands here when
// the server is remote.
func ClientWorkDir(config *Config) (string, error) {
	if info, err := os.Stat(config.DataDir); err == nil && info.IsDir() {
		return config.DataDir, nil
	}
	if config.TownRoot == "" {
		return os.TempDir(), nil
	}
	dir := filepath.Join(config.TownRoot, ".runtime", "dolt-client")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("creating the Dolt client working directory %s: %w", dir, err)
	}
	return dir, nil
}

// setClientDir sets cmd's working directory from ClientWorkDir. A directory that
// cannot be made is cmd.Err, which Start returns before anything runs, so the
// caller sees that error and not a fork/exec failure.
func setClientDir(cmd *exec.Cmd, config *Config) {
	dir, err := ClientWorkDir(config)
	if err != nil {
		cmd.Err = err
		return
	}
	cmd.Dir = dir
}

// buildServerSQLCmd constructs a dolt sql command that always connects to the
// running sql-server via explicit --host/--port flags. Unlike buildDoltSQLCmd,
// which omits connection flags for local servers (relying on dolt auto-detection),
// this function ensures the command goes through the live server process.
// This is critical for DDL operations (CREATE/DROP DATABASE) that must modify
// the server's in-memory catalog, not just the filesystem.
//
// Dolt requires --host, --port, --user, --no-tls as global flags (before the
// subcommand), not as subcommand flags. The order is:
//
//	dolt --host=H --port=P --user=U --no-tls sql -q "..."
func buildServerSQLCmd(ctx context.Context, config *Config, args ...string) *exec.Cmd {
	// Global connection flags must come before the "sql" subcommand.
	fullArgs := []string{
		"--host", config.EffectiveHost(),
		"--port", strconv.Itoa(config.Port),
		"--user", config.User,
		"--no-tls",
		"sql",
	}
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, "dolt", fullArgs...)
	setClientDir(cmd, config)
	setProcessGroup(cmd)

	cmd.Env = serverSQLEnv(os.Environ(), config.Password)

	return cmd
}

// serverSQLEnv is base plus the Dolt password. The password goes through
// DOLT_CLI_PASSWORD, never argv: argv is world readable through ps. It is set
// even when empty: dolt then skips the stdin prompt, which fails with
// "inappropriate ioctl" in non-TTY environments, and the appended entry wins
// over a DOLT_CLI_PASSWORD already in base.
func serverSQLEnv(base []string, password string) []string {
	return append(base[:len(base):len(base)], "DOLT_CLI_PASSWORD="+password)
}

// waitForCatalog polls the Dolt server until the named database is visible in the
// in-memory catalog. This bridges the race between CREATE DATABASE returning and the
// catalog being updated — without this, immediate USE/query operations can fail with
// "Unknown database". Uses exponential backoff: 100ms, 200ms, 400ms, 800ms, 1.6s.
// Only retries on catalog-race errors ("Unknown database"); returns immediately for
// other failures (e.g., server crash, binary missing).
func (h *host) waitForCatalog(townRoot, dbName string) error {
	const maxAttempts = 5
	const baseBackoff = 100 * time.Millisecond
	const maxBackoff = 2 * time.Second

	query := fmt.Sprintf("USE %s", dbName)
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := h.serverExecSQL(townRoot, query); err != nil {
			lastErr = err
			// Only retry catalog-race errors; fail fast on other errors
			// (connection refused, binary missing, etc.)
			errStr := err.Error()
			if !strings.Contains(errStr, "Unknown database") && !strings.Contains(errStr, "database not found") {
				return fmt.Errorf("database %q probe failed (non-retryable): %w", dbName, err)
			}
			if attempt < maxAttempts {
				backoff := baseBackoff
				for i := 1; i < attempt; i++ {
					backoff *= 2
					if backoff > maxBackoff {
						backoff = maxBackoff
						break
					}
				}
				h.wait(backoff)
			}
			continue
		}
		return nil
	}
	return fmt.Errorf("database %q not visible after %d attempts: %w", dbName, maxAttempts, lastErr)
}

// isDoltRetryableError returns true if the error is a transient Dolt failure worth retrying.
// Covers manifest lock contention, read-only mode, optimistic lock failures, timeouts,
// and catalog propagation delays after CREATE DATABASE.
func isDoltRetryableError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "database is read only") ||
		strings.Contains(msg, "cannot update manifest") ||
		strings.Contains(msg, "optimistic lock") ||
		strings.Contains(msg, "serialization failure") ||
		strings.Contains(msg, "lock wait timeout") ||
		strings.Contains(msg, "try restarting transaction") ||
		strings.Contains(msg, "Unknown database")
}

// doltSQLScript executes a multi-statement SQL script via a temp file.
// Uses `dolt sql --file` for reliable multi-statement execution within a
// single connection, preserving DOLT_CHECKOUT state across statements.
func (h *host) doltSQLScript(townRoot, script string) error {
	config := h.DefaultConfig(townRoot)

	tmpFile, err := os.CreateTemp("", "dolt-script-*.sql")
	if err != nil {
		return fmt.Errorf("creating temp SQL file: %w", err)
	}
	defer os.Remove(tmpFile.Name())

	if _, err := tmpFile.WriteString(script); err != nil {
		tmpFile.Close()
		return fmt.Errorf("writing SQL script: %w", err)
	}
	tmpFile.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Scripts typically contain DDL (CREATE TABLE, etc.) for rig workload schemas;
	// they must execute against the running server's catalog, not embedded-mode
	// disk-only state. This is the root cause of #3641 — MR-bead script ran
	// embedded, so later INSERTs over port 3307 hit "no database selected".
	cmd := buildServerSQLCmd(ctx, config, "--file", tmpFile.Name())
	output, err := h.execCombined(cmd)
	if err != nil {
		return fmt.Errorf("%w (output: %s)", err, strings.TrimSpace(string(output)))
	}
	return nil
}

// doltSQLScriptWithRetry executes a SQL script, retrying with exponential
// backoff while isDoltRetryableError holds. Callers must make scripts
// idempotent, since a failed attempt may have run part of the script.
// Retries are few and short because multi-statement scripts are expensive.
func (h *host) doltSQLScriptWithRetry(townRoot, script string) error {
	const maxRetries = 3
	const baseBackoff = 500 * time.Millisecond
	const maxBackoff = 8 * time.Second

	var lastErr error
	for attempt := 1; attempt <= maxRetries; attempt++ {
		if err := h.doltSQLScript(townRoot, script); err != nil {
			lastErr = err
			if !isDoltRetryableError(err) {
				return err
			}
			if attempt < maxRetries {
				backoff := baseBackoff
				for i := 1; i < attempt; i++ {
					backoff *= 2
					if backoff > maxBackoff {
						backoff = maxBackoff
						break
					}
				}
				h.wait(backoff)
			}
			continue
		}
		return nil
	}
	return fmt.Errorf("after %d retries: %w", maxRetries, lastErr)
}

// registeredRigs is the town's rig registry: mayor/rigs.json, or its section
// of mayor/town.json on the two-file layout (config.LoadRigsConfig).
func registeredRigs(townRoot string) (map[string]configpkg.RigEntry, error) {
	rc, err := configpkg.LoadRigsConfig(filepath.Join(townRoot, "mayor", "rigs.json"))
	if err != nil {
		return nil, err
	}
	return rc.Rigs, nil
}
