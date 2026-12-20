// Package config provides configuration types and serialization for Gas Town.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/steveyegge/gastown/internal/scheduler/capacity"
	"github.com/steveyegge/gastown/internal/townhealth"
)

// TownConfig represents the main town identity (mayor/town.json).
type TownConfig struct {
	Type       string    `json:"type"`                  // "town"
	Version    int       `json:"version"`               // schema version
	Name       string    `json:"name"`                  // town identifier (internal)
	Owner      string    `json:"owner,omitempty"`       // owner email (entity identity)
	PublicName string    `json:"public_name,omitempty"` // public display name
	CreatedAt  time.Time `json:"created_at"`
	// Dolt is the town's Dolt server endpoint (gt-y3pgh.3). gt install and
	// gt config set dolt.port write it; gt dolt start writes the server's
	// config.yaml from it. Resolve it with ResolveDoltEndpoint.
	Dolt *DoltEndpoint `json:"dolt,omitempty"`
	// Tracker is the town's tracker (trackerd) endpoint. gt install and
	// gt config set tracker.port/tracker.host write it; resolve it with
	// ResolveTrackerEndpoint.
	Tracker *TrackerEndpoint `json:"tracker,omitempty"`
	// Forge is the town's forge settings, whose owner names the Forgejo
	// account every repository URL under the town carries. Read it with
	// ResolveForgeOwner.
	Forge *ForgeConfig `json:"forge,omitempty"`
	// Registry is the rig registry, mayor/rigs.json's whole document, once
	// gt config migrate moved it here (layout.go, gt-y3pgh.7). Its presence
	// marks the two-file layout. Read it with LoadRigsConfig on the
	// mayor/rigs.json path, which follows it here.
	Registry *RigsConfig `json:"registry,omitempty"`
	// Overseer is the overseer identity document: mayor/town.json's
	// "overseer" section on the two-file layout.
	Overseer *OverseerConfig `json:"overseer,omitempty"`
	// Ring is the town's signed lease, mayor/town.json's "ring" section
	// (gt-6mlik.1). It is held opaquely so this package does not depend on
	// internal/ring; read and write it with internal/ring, which goes through
	// ReadRawJSON and UpdateRawJSON.
	Ring json.RawMessage `json:"ring,omitempty"`
}

// DoltEndpoint is where the town's Dolt sql-server listens. An empty Host is
// the local machine. ContainerHost is the name the same server answers to from
// inside the daemon's container, which reaches the host's loopback-bound
// server by another name; it stands in for Host only there, and a town that
// sets it runs the same server named both ways (ResolveDoltEndpointFor,
// gt-qpeei.17).
type DoltEndpoint struct {
	Host          string `json:"host,omitempty"`
	ContainerHost string `json:"container_host,omitempty"`
	// ExternalContainer names the Docker container that runs this town's Dolt
	// server, for a town that keeps Dolt in a container under a memory limit
	// (gt-xeb1x). Unset is the host-process server gt starts itself; set, gt
	// starts and stops the container with docker and reads its health from a
	// SQL ping, never from a pid. Parse it with ParseExternalContainer.
	ExternalContainer string `json:"external_container,omitempty"`
	Port              int    `json:"port"`
}

// dockerContainerName is the shape of a container name gt passes to docker: it
// starts with a letter or digit, and the rest are letters, digits, '_', '.' or
// '-'. A name outside this set is refused rather than handed to docker, where a
// leading '-' would read as a flag.
var dockerContainerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// ParseExternalContainer returns the container name dolt.external_container
// names, or "" (with no error) when it is unset. A value set but not a Docker
// container name is an error, never an empty answer: a town that meant to name
// a container must not be read as one that manages a host process.
func (d *DoltEndpoint) ParseExternalContainer() (string, error) {
	if d == nil || d.ExternalContainer == "" {
		return "", nil
	}
	if !dockerContainerName.MatchString(d.ExternalContainer) {
		return "", fmt.Errorf("dolt.external_container = %q: want a Docker container name (letters, digits, '_', '.' and '-', starting with a letter or digit)", d.ExternalContainer)
	}
	return d.ExternalContainer, nil
}

// TrackerEndpoint is where the town's tracker (trackerd) listens. An empty
// Host is the local machine.
type TrackerEndpoint struct {
	Host string `json:"host,omitempty"`
	Port int    `json:"port"`
}

// MayorConfig represents town-level behavioral configuration (mayor/config.json).
// This is separate from TownConfig (identity) to keep configuration concerns distinct.
type MayorConfig struct {
	Type    string           `json:"type"`             // "mayor-config"
	Version int              `json:"version"`          // schema version
	Theme   *TownThemeConfig `json:"theme,omitempty"`  // global theme settings
	Daemon  *DaemonConfig    `json:"daemon,omitempty"` // daemon settings
	// Deacon is retired with the deacon role (gt-4k3fj.6.1): nothing reads
	// it; it is declared so an existing mayor/config.json still decodes, and
	// kept verbatim across rewrites.
	Deacon          json.RawMessage `json:"deacon,omitempty"`
	DefaultCrewName string          `json:"default_crew_name,omitempty"` // default crew name for new rigs
}

// CurrentTownSettingsVersion is the current schema version for TownSettings.
const CurrentTownSettingsVersion = 1

// TownSettings represents town-level behavioral configuration (settings/config.json).
// This contains agent configuration that applies to all rigs unless overridden.
type TownSettings struct {
	Type    string `json:"type"`    // "town-settings"
	Version int    `json:"version"` // schema version

	// CLITheme controls CLI output color scheme.
	// Values: "dark", "light", "auto" (default).
	// "auto" lets the terminal emulator's background color guide the choice.
	// Can be overridden by GT_THEME environment variable.
	CLITheme string `json:"cli_theme,omitempty"`

	// DefaultAgent is the name of the agent preset to use by default.
	// Can be a built-in preset ("claude", "groq-compound")
	// or a custom agent name defined in Agents or settings/agents.json.
	// Default: "claude"
	DefaultAgent string `json:"default_agent,omitempty"`

	// Agents defines custom agent configurations or overrides.
	// Keys are agent names that can be referenced by DefaultAgent or rig settings.
	// Values override or extend the built-in presets.
	// Example: {"claude-opus": {"command": "claude", "args": ["--model", "opus"]}}
	Agents map[string]*RuntimeConfig `json:"agents,omitempty"`

	// RoleAgents maps role names to agent aliases for per-role model selection.
	// Keys are role names: "deacon", "witness", "refinery", "crew". The
	// polecat key is retired: polecat_pool.seats names the polecats' agents.
	// Values are agent names (built-in presets or custom agents defined in Agents).
	// This allows cost optimization by using different models for different roles.
	// Example: {"witness": "claude-opus", "crew": "claude-sonnet"}
	RoleAgents map[string]string `json:"role_agents,omitempty"`

	// PolecatPool, when set, runs `gt sling`'s polecats on the agents named in
	// its seat map, each at most its seat's cap at a time; a sling past the cap
	// is refused. An --agent with no seat is left alone.
	PolecatPool *PolecatPool `json:"polecat_pool,omitempty"`

	// Sandboxes are the named sandbox profiles an openshell seat runs its
	// polecats in: a seat names one with its sandbox key. See SandboxProfile.
	Sandboxes map[string]SandboxProfile `json:"sandboxes,omitempty"`

	// CrewAgents maps individual crew worker names to agent aliases at the town level.
	// This allows town-wide per-crew agent assignment without modifying each rig's config.
	// Resolution: --agent flag > rig WorkerAgents > town CrewAgents > role agents > defaults.
	// Example: {"bob": "claude-haiku", "alice": "claude"}
	CrewAgents map[string]string `json:"crew_agents,omitempty"`

	// AgentEmailDomain is the domain used for agent git identity emails.
	// Agent addresses like "gastown/crew/jack" become "gastown.crew.jack@{domain}".
	// Default: "gastown.local"
	AgentEmailDomain string `json:"agent_email_domain,omitempty"`

	// BirdClaude is the real claude `gt bird start` execs: an absolute path, or
	// one under "~/". Unset, it is ~/.local/bin/claude.
	BirdClaude string `json:"bird_claude,omitempty"`

	// FeedCurator is retired with the daemon feed curator (gt-3vdcx): nothing
	// reads it. It is declared so a settings file that still carries it
	// decodes under strict decoding, and kept verbatim so a rewrite does not
	// drop operator data. Delete the key from settings/config.json by hand.
	FeedCurator json.RawMessage `json:"feed_curator,omitempty"`

	// RoleEffort maps role names to effort levels for per-role effort configuration.
	// Keys are role names: "polecat", "crew". Keys for retired roles
	// ("deacon", "witness", "refinery", "boot", "dog") are accepted and ignored.
	// Values are effort levels: "low", "medium", "high", "max".
	// Allows cost/speed optimization by using lower effort for simpler roles.
	// Managed by cost-tier presets alongside RoleAgents.
	RoleEffort map[string]string `json:"role_effort,omitempty"`

	// CostTier tracks which cost tier preset was applied (informational).
	// Actual model assignments live in RoleAgents and Agents.
	// Values: "standard", "economy", "budget", or empty for custom configs.
	CostTier string `json:"cost_tier,omitempty"`

	// Scheduler configures the capacity scheduler for polecat dispatch.
	Scheduler *capacity.SchedulerConfig `json:"scheduler,omitempty"`

	// Polecat configures per-polecat behavior (target/ clean hook, etc.).
	// Added for hq-x0v7v.
	Polecat *PolecatConfig `json:"polecat,omitempty"`

	// Operational configures operational thresholds (timeouts, retries, intervals).
	// These were previously hardcoded as Go constants throughout the codebase.
	// All values are optional — omitted values use compiled-in defaults.
	Operational *OperationalConfig `json:"operational,omitempty"`

	// Secrets sets how the town treats a literal token in an agent's env
	// (secrets.go, gt-y3pgh.5).
	Secrets *SecretsConfig `json:"secrets,omitempty"`

	// Ring names the key that signs the One (ring_key.go, gt-6mlik.2).
	Ring *RingConfig `json:"ring,omitempty"`

	// Prime configures gt prime's optional sections ("prime" in
	// settings/config.json: gt config does not write this section, so it is
	// set by hand).
	Prime *PrimeConfig `json:"prime,omitempty"`

	// DisabledPatrols lists patrol names to disable at the town level.
	// This provides a simple way to turn off individual daemon patrol dogs
	// without editing the daemon patrol config (settings/config.json's
	// "daemon" section on a two-file town, mayor/daemon.json on a five-file
	// one). Patrol names match the keys used in that config's patrols
	// section (e.g., "deacon", "witness", "refinery",
	// "doctor_dog", "compactor_dog", "checkpoint_dog", "overrun_guard", "wisp_reaper",
	// "jsonl_git_backup", "scheduled_maintenance", "disk_maintenance",
	// "landing_worker", "events_prune", "handler").
	// Example: ["doctor_dog", "compactor_dog"]
	DisabledPatrols []string `json:"disabled_patrols,omitempty"`

	// Daemon is the daemon patrol document (heartbeat, patrols):
	// settings/config.json's "daemon" section on the two-file layout
	// (layout.go, gt-y3pgh.7). Read it with LoadDaemonPatrolConfig on the
	// mayor/daemon.json path.
	Daemon *DaemonPatrolConfig `json:"daemon,omitempty"`
	// Escalation is the escalation routing document:
	// settings/config.json's "escalation" section on the two-file layout.
	Escalation *EscalationConfig `json:"escalation,omitempty"`

	// Dashboard configures gt dashboard's own panels. Its sections are the
	// panels' switches; gt dashboard reads them when it starts.
	Dashboard *DashboardConfig `json:"dashboard,omitempty"`

	// Cloud is the cloud step's block: where the patrol's report, its
	// heartbeat and the release ledgers are read (cloud.go). Absent keeps the
	// environment-named directories; present but empty turns the step off.
	Cloud *CloudConfig `json:"cloud,omitempty"`

	// Operator names the human operator's identities: the author strings a
	// decision comment may carry, and the handles a bead's assignee may hold
	// (operator.names, gt-ywuip). Absent, no name is entitled: the setting
	// fails closed, and the overseer sets it before the install that reads it.
	Operator *OperatorConfig `json:"operator,omitempty"`
}

// DashboardConfig is gt dashboard's own settings.
type DashboardConfig struct {
	// News is the Hacker News pane above the Machine panel.
	News *DashboardNewsConfig `json:"news,omitempty"`
}

// DashboardNewsConfig is the News pane's switch.
type DashboardNewsConfig struct {
	// Enabled turns the pane and the fetcher behind it on. Unset is on: the
	// pane is part of the dashboard unless it is switched off.
	Enabled *bool `json:"enabled,omitempty"`
}

// NewsEnabled reports whether the Hacker News pane runs, which it does unless
// settings/config.json turns it off.
func (c *DashboardConfig) NewsEnabled() bool {
	return c == nil || c.News == nil || c.News.Enabled == nil || *c.News.Enabled
}

// OperatorConfig is the human operator's identities (settings/config.json's
// "operator" section, gt-ywuip).
type OperatorConfig struct {
	// Names are the author identities the operator writes a bead's comments
	// under: a name listed here is entitled to record a decision, and an
	// assignee equal to one is the operator's own handle rather than an agent
	// address. Names are matched exactly after trimming, case-sensitively.
	Names []string `json:"names,omitempty"`
}

// Matches reports whether author is one of the configured operator identities.
// An empty author, an empty name and surrounding space never match; a nil
// config matches nothing.
func (c *OperatorConfig) Matches(author string) bool {
	if c == nil {
		return false
	}
	author = strings.TrimSpace(author)
	if author == "" {
		return false
	}
	for _, name := range c.Names {
		if name = strings.TrimSpace(name); name != "" && name == author {
			return true
		}
	}
	return false
}

// NewTownSettings creates a new TownSettings with defaults.
func NewTownSettings() *TownSettings {
	return &TownSettings{
		Type:         "town-settings",
		Version:      CurrentTownSettingsVersion,
		DefaultAgent: "claude",
		Agents:       make(map[string]*RuntimeConfig),
		RoleAgents:   make(map[string]string),
	}
}

// OperationalConfig groups operational thresholds that were previously hardcoded
// as Go constants. All fields are optional — omitted values use compiled-in defaults.
// This enables per-town tuning without code changes (ZFC: Zero Fixed Constants).
type OperationalConfig struct {
	// Session configures session management thresholds.
	Session *SessionThresholds `json:"session,omitempty"`

	// Nudge configures nudge delivery thresholds.
	Nudge *NudgeThresholds `json:"nudge,omitempty"`

	// Daemon configures daemon lifecycle thresholds.
	Daemon *DaemonThresholds `json:"daemon,omitempty"`

	// Dolt configures Dolt server thresholds.
	Dolt *DoltThresholds `json:"dolt,omitempty"`

	// Mail configures mail system thresholds.
	Mail *MailThresholds `json:"mail,omitempty"`

	// Recovery configures stalled-polecat recovery thresholds. The key is
	// still "witness": the retired witness role owned these knobs, and the
	// live settings/config.json carries them under that name.
	Recovery *RecoveryThresholds `json:"witness,omitempty"`

	// ContainerGate sizes the town-level container-suite gate pool
	// (internal/slot): how many Docker-backed suites may run at once on the
	// host's Docker VM and how many of those slots are reserved for gate-
	// class callers (refinery, batch gate, main-branch test).
	ContainerGate *ContainerGateThresholds `json:"container_gate,omitempty"`

	// Health holds every threshold of the town health signal
	// (internal/townhealth, gt-s3rec.2); absent keys keep its defaults.
	Health *townhealth.Settings `json:"health,omitempty"`

	// Overseer holds the silent-overseer rule's knobs (gt-3a6h6).
	Overseer *OverseerThresholds `json:"overseer,omitempty"`
}

// OverseerThresholds configures the daemon's silent-overseer rule.
type OverseerThresholds struct {
	// SilentAfter is how old the overseer's heartbeat may be, while dispatchable
	// work or an unanswered question waits, before the daemon raises
	// overseer.silent (default "90m").
	SilentAfter string `json:"silent_after,omitempty"`

	// SilentPush names the notify.commands entry the daemon pushes through,
	// once per silent period. Unset pushes nothing; the rule still raises its
	// info event.
	SilentPush string `json:"silent_push,omitempty"`

	// The review.backlog rule's two knobs, both in open landing.risk_path
	// items. Before changing them, read operational.go for their defaults and
	// the zero fallback, and docs/reference.md (Review Backlog Rule) for what
	// the rule does with them.
	//
	// ReviewBacklogThreshold is the open count the rule wakes past.
	ReviewBacklogThreshold int `json:"review_backlog_threshold,omitempty"`
	// ReviewBacklogRise is the one-hour rise that wakes the rule under that
	// count.
	ReviewBacklogRise int `json:"review_backlog_rise,omitempty"`
}

// DoltThresholds configures Dolt server thresholds.
type DoltThresholds struct {
	// CommitsPerDayWarn is the per-database count of Dolt commits in the
	// last 24h above which gt doctor warns and gt status marks the database
	// (default 500, the D3 target after bd batches its writes; gt-8z769.4).
	CommitsPerDayWarn *int `json:"commits_per_day_warn,omitempty"`

	// The seven server tunables below are settings facts (gt-y3pgh.2.3).
	// Optional pointers: "unset" stays distinguishable from "set to empty",
	// which TimeZone, EventScheduler, StatsEnabled and AutoGC treat as an
	// override. The compiled-in defaults live in internal/doltserver's
	// DefaultConfig.
	//
	// WaitTimeoutSec is the idle-session timeout in seconds (MySQL
	// `wait_timeout`); a negative value disables the override.
	WaitTimeoutSec *int `json:"wait_timeout,omitempty"`
	// TimeZone is the MySQL `time_zone` server variable (default "+00:00").
	// An explicitly empty value skips the post-start SET GLOBAL.
	TimeZone *string `json:"time_zone,omitempty"`
	// EventScheduler is Dolt's event_scheduler in managed config (default
	// "OFF"; "omit" leaves the key out).
	EventScheduler *string `json:"event_scheduler,omitempty"`
	// StatsEnabled is the dolt_stats_enabled system variable in managed config
	// (default "0"; "omit" leaves the key out).
	StatsEnabled *string `json:"stats_enabled,omitempty"`
	// AutoGC controls Dolt's non-blocking storage GC (auto_gc_behavior) in
	// managed config (default "on"; off/false/0/disabled disables it).
	AutoGC *string `json:"auto_gc,omitempty"`
	// User is the Dolt SQL user (default "root").
	User *string `json:"user,omitempty"`
	// LogLevel is the Dolt server log level: trace, debug, info, warning,
	// error, or fatal (default "warning"); a value outside that set is
	// ignored, leaving the default (gt-it0zt).
	LogLevel *string `json:"log_level,omitempty"`
	// Password is the Dolt SQL password, held as a ${VAR} reference to a
	// settings/daemon.env entry (for example "${GT_DOLT_PASSWORD}") rather
	// than as a token in this file (gt-y3pgh.2.4). Unset or empty means the
	// server takes no password. A literal value is treated as the password
	// but FindLiteralSecrets reports it, and secrets.refuse_literals rejects
	// it, exactly as for an agent env value.
	Password *string `json:"password,omitempty"`
}

// ContainerGateThresholds configures the container-gate slot pool.
type ContainerGateThresholds struct {
	// Slots is the total number of concurrently held container-gate slots
	// (default 1: one Docker-backed suite at a time townwide).
	Slots *int `json:"slots,omitempty"`
	// ReservedForGate is how many of the lowest slots only the refinery,
	// the batch gate and the daemon's main-branch test may take, so the
	// merge path never waits behind polecat pre-verify suites (default 0).
	// Clamped to Slots-1; ignored when Slots is 1.
	ReservedForGate *int `json:"reserved_for_gate,omitempty"`
	// YieldToGate makes a new non-gate suite (crew, polecat) wait while a
	// gate holds a gate-reserved slot, so the merge gate never shares the
	// machine with a suite that started after it. Running suites are never
	// preempted and gates never yield (default true, gt-22hdp.29).
	YieldToGate *bool `json:"yield_to_gate,omitempty"`
	// MaxGateYield caps how long one non-gate acquisition yields to running
	// gates in total, so a hung gate or back-to-back gates cannot starve it
	// (default "30m").
	MaxGateYield string `json:"max_gate_yield,omitempty"`
	// MaxFullSuites caps how many full-suite-class holders may run at once
	// townwide (default 1: one whole-tree test run at a time). A full-suite
	// holder is one whose slot role names a whole-tree run (see
	// slot.IsFullSuiteRole); a new one waits for the running one rather than
	// piling a second whole-tree run onto the host. Gate-class holders are
	// never capped and never wait on it. Set to 0 to disable the cap.
	MaxFullSuites *int `json:"max_full_suites,omitempty"`
}

// SessionThresholds configures session management timeouts.
type SessionThresholds struct {
	// StartupNudgeVerifyDelay is wait after startup nudge before checking (default "5s").
	StartupNudgeVerifyDelay string `json:"startup_nudge_verify_delay,omitempty"`

	// StartupNudgeMaxRetries is max retries for startup nudge (default 3).
	StartupNudgeMaxRetries *int `json:"startup_nudge_max_retries,omitempty"`

	// BdCommandTimeout is the budget for a single bd command a caller runs
	// through its own exec wiring (default constants.BdCommandTimeout, 30s).
	BdCommandTimeout string `json:"bd_command_timeout,omitempty"`

	// BdSubprocessTimeout caps every bd subprocess, init and test-container
	// budgets included. Unset keeps the per-command budgets. It replaced the
	// retired timeout environment override (gt-y3pgh.2.6).
	BdSubprocessTimeout string `json:"bd_subprocess_timeout,omitempty"`
}

// NudgeThresholds configures nudge queue and delivery timeouts.
type NudgeThresholds struct {
	// MaxQueueDepth is max pending nudges per session (default 50).
	MaxQueueDepth *int `json:"max_queue_depth,omitempty"`

	// StaleClaimThreshold is how long a .claimed file must be untouched
	// before treated as orphan (default "5m").
	StaleClaimThreshold string `json:"stale_claim_threshold,omitempty"`

	// MaxDeliveryAttempts caps how many times a nudge may be requeued after a
	// failed injection before it is dropped (default 3). Bounds the
	// re-injection loop described in gt-tmlu.
	MaxDeliveryAttempts *int `json:"max_delivery_attempts,omitempty"`

	// RequeueBackoff is the minimum delay before a requeued nudge becomes
	// eligible for delivery again (default "30s"). Spaces out retries so a
	// persistently failing injection cannot re-inject at the poll interval.
	RequeueBackoff string `json:"requeue_backoff,omitempty"`
}

// DaemonThresholds configures daemon lifecycle and patrol thresholds.
type DaemonThresholds struct {
	// PolecatIdleSessionTimeout is how long a polecat can be idle before its session
	// is killed to prevent API slot burn (default "15m"). Polecats are ephemeral workers
	// and should not persist when idle.
	PolecatIdleSessionTimeout string `json:"polecat_idle_session_timeout,omitempty"`

	// PolecatSelfTerminate controls whether polecats kill their own session after
	// gt done completes (default false). When true, polecats terminate 3 seconds
	// after work submission instead of transitioning to IDLE. This gives fresh
	// context windows per task, reduces token waste, and eliminates stale state
	// issues at scale. Worktree reuse is preserved — ReuseIdlePolecat creates
	// a fresh branch on the existing worktree.
	PolecatSelfTerminate *bool `json:"polecat_self_terminate,omitempty"`

	// RecoveryHeartbeatInterval is the fixed interval for recovery-focused daemon heartbeat (default "3m").
	RecoveryHeartbeatInterval string `json:"recovery_heartbeat_interval,omitempty"`

	// PressureCPUThreshold is the busy share of the host's cores (1.0 = every
	// core busy, measured as 100% minus CPU idle) above which new
	// non-infrastructure spawns are deferred. Disabled by default (0).
	// Recommended starting value: 0.9 (trips when under 10% of CPU is idle).
	// It was a load average per core until gt-kc8v1; a value tuned for that
	// (such as the old 3.0) is past 1.0 now and never trips, and the daemon
	// logs a warning when it sees one.
	PressureCPUThreshold *float64 `json:"pressure_cpu_threshold,omitempty"`

	// PressureMemThresholdGB is the minimum available memory (in GB) below
	// which new non-infrastructure spawns are deferred. Disabled by default (0).
	// Recommended starting value: 0.5 (only trips when swapping).
	PressureMemThresholdGB *float64 `json:"pressure_mem_threshold_gb,omitempty"`

	// PressureMaxSessions is the maximum number of concurrent agent tmux
	// sessions before new non-infrastructure spawns are deferred. Disabled by default (0 = unlimited).
	PressureMaxSessions *int `json:"pressure_max_sessions,omitempty"`

	// PresubmitPool is how many polecat presubmits (gt done's local gate) may
	// run at once townwide. A presubmit past the cap waits for a free slot
	// rather than loading the host beside the others (default 2).
	PresubmitPool *int `json:"presubmit_pool,omitempty"`

	// CPUClassSize is how many CPU-heavy host builds (go build, go vet and
	// go test from a crew checkout) may run at once townwide. A build past the
	// cap queues in arrival order for a free slot instead of piling onto the
	// host beside the others (default 3, gt-bq68w).
	CPUClassSize *int `json:"cpu_class_size,omitempty"`
}

// MailThresholds configures mail system thresholds.
type MailThresholds struct {
	// ReplyReminderDelay is how long after mail delivery to nudge the recipient
	// to reply via gt mail send rather than in chat (default "30s").
	// Set to "0s" to disable reply reminders entirely.
	ReplyReminderDelay string `json:"reply_reminder_delay,omitempty"`
}

// RecoveryThresholds configures stalled-polecat recovery thresholds.
type RecoveryThresholds struct {
	// MaxBeadRespawns is the threshold above which a bead respawn is blocked
	// and escalated instead of re-dispatched (default 3).
	MaxBeadRespawns *int `json:"max_bead_respawns,omitempty"`

	// HeartbeatStartupGrace is how long after session creation a live polecat
	// with assigned work but no heartbeat file counts as possibly stuck at
	// startup (e.g., auth 401 blocking initialization, default "5m").
	HeartbeatStartupGrace string `json:"heartbeat_startup_grace,omitempty"`
}

// DefaultOperationalConfig returns an OperationalConfig with all defaults.
func DefaultOperationalConfig() *OperationalConfig {
	return &OperationalConfig{}
}

// PolecatConfig configures per-polecat behavior. Added for hq-x0v7v
// (target/ clean hook on reuse).
type PolecatConfig struct {
	// TargetCleanPolicy controls when the daemon deletes <polecat>/target/
	// before reusing an idle polecat for a new bead.
	// Values: "per_bead" (default), "every_n_beads:<N>", "never".
	// Parsed by polecat.ParseTargetCleanPolicy.
	TargetCleanPolicy string `json:"target_clean_policy,omitempty"`
}

// PrimeConfig configures gt prime's optional sections. See
// TownSettings.Prime.
type PrimeConfig struct {
	// Memory configures the per-bead memory section.
	Memory *PrimeMemoryConfig `json:"memory,omitempty"`
}

// PrimeMemoryConfig configures the "## Memories for this bead" section, which
// renders the rig memories the memrecall package matches against a polecat's
// hooked bead (gt-jhf24).
type PrimeMemoryConfig struct {
	// Polecat turns the section on for polecats. Default false: the section
	// spends hook budget that a polecat's hooked work competes for.
	Polecat bool `json:"polecat,omitempty"`
}

// PrimeMemoryPolecat reports whether town settings turn on the polecat
// per-bead memory section; false unless configured.
func (s *TownSettings) PrimeMemoryPolecat() bool {
	return s != nil && s.Prime != nil && s.Prime.Memory != nil && s.Prime.Memory.Polecat
}

// ParseDurationOrDefault parses a Go duration string, returning fallback on error or empty input.
func ParseDurationOrDefault(s string, fallback time.Duration) time.Duration {
	if s == "" {
		return fallback
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return fallback
	}
	return d
}

// DaemonConfig represents daemon process settings.
type DaemonConfig struct {
	HeartbeatInterval string `json:"heartbeat_interval,omitempty"` // e.g., "30s"
	PollInterval      string `json:"poll_interval,omitempty"`      // e.g., "10s"
}

// PatrolConfig represents a single patrol configuration.
type PatrolConfig struct {
	Enabled  bool     `json:"enabled"`            // whether this patrol is enabled
	Interval string   `json:"interval,omitempty"` // e.g., "5m"
	Agent    string   `json:"agent,omitempty"`    // agent that runs this patrol
	Rigs     []string `json:"rigs,omitempty"`     // rigs this patrol manages (empty = all)
	// MinInterval is the least time between two runs asked for on demand.
	// It is a floor on forced runs, not a schedule: the interval above is the
	// schedule. A patrol whose forced runs can be batched reads this to
	// coalesce them; an empty or invalid value leaves that patrol's own
	// default in force. A run the patrol decides on its own is unaffected.
	MinInterval string `json:"min_interval,omitempty"`
	// DrainAfter is how long rebuild_om may stay blocked before it holds new
	// landing passes off to install (internal/daemon/rebuild_om.go). Only that
	// patrol reads it: the others have no landing pass to drain. Empty takes
	// the job's default.
	DrainAfter string `json:"drain_after,omitempty"`
}

// MinIntervalOrDefault returns the patrol's minimum interval between forced
// runs, or fallback when the key is unset or is not a positive duration. It is
// safe on a nil PatrolConfig, so a caller need not test the pointer itself.
func (p *PatrolConfig) MinIntervalOrDefault(fallback time.Duration) time.Duration {
	if p != nil {
		if d, err := time.ParseDuration(p.MinInterval); err == nil && d > 0 {
			return d
		}
	}
	return fallback
}

// CurrentDaemonPatrolConfigVersion is the current schema version for DaemonPatrolConfig.
const CurrentDaemonPatrolConfigVersion = 1

// DaemonPatrolConfigFileName is the filename for daemon patrol configuration.
const DaemonPatrolConfigFileName = "daemon.json"

// NewDaemonPatrolConfig creates a new DaemonPatrolConfig with sensible defaults.
func NewDaemonPatrolConfig() *DaemonPatrolConfig {
	return &DaemonPatrolConfig{
		Type:    "daemon-patrol-config",
		Version: CurrentDaemonPatrolConfigVersion,
		Heartbeat: &PatrolConfig{
			Enabled:  true,
			Interval: "3m",
		},
		Patrols: &PatrolsConfig{
			// The patrol_scan tick restarts dead polecats; a new town has no
			// other path that does (ADR 0005).
			PatrolScan: &PatrolScanConfig{Enabled: true},
		},
	}
}

// CurrentMayorConfigVersion is the current schema version for MayorConfig.
const CurrentMayorConfigVersion = 1

// DefaultCrewName is the default name for crew workspaces when not overridden.
const DefaultCrewName = "max"

// RigsConfig represents the rigs registry: mayor/town.json's "registry"
// section on a two-file town, mayor/rigs.json on a five-file one.
type RigsConfig struct {
	Version int                 `json:"version"`
	Rigs    map[string]RigEntry `json:"rigs"`
}

// RigEntry represents a single rig in the registry.
type RigEntry struct {
	GitURL      string       `json:"git_url"`
	PushURL     string       `json:"push_url,omitempty"`
	UpstreamURL string       `json:"upstream_url,omitempty"` // optional upstream URL (for fork workflows)
	LocalRepo   string       `json:"local_repo,omitempty"`
	AddedAt     time.Time    `json:"added_at"`
	BeadsConfig *BeadsConfig `json:"beads,omitempty"`
	// Parked is set while the rig is parked: dispatch and the daemon start
	// nothing for it. gt rig park and gt rig unpark are its only writers
	// (gt-y3pgh.4, D5 Q5); everything else reads it through townconfig.
	Parked *RigParked `json:"parked,omitempty"`
	// DispatchHold is set while new automatic dispatches skip the rig. gt rig
	// hold and gt rig release are its only writers (gt-vty1v); automatic
	// dispatchers read it through dispatch.RigHold. It never changes Parked.
	DispatchHold *RigDispatchHold `json:"dispatch_hold,omitempty"`
	// DoltDatabase is the rig's database on the town Dolt server, absorbed
	// from the dolt_database of its bd .beads/metadata.json (gt-y3pgh.11, D5
	// Q3). gt rig add, gt config migrate and gt doctor fix rig-database write it;
	// gastown reads it through townconfig. metadata.json keeps its copy
	// because bd reads that file itself.
	DoltDatabase string `json:"dolt_database,omitempty"`
}

// RigParked records who parked a rig, when, and why.
type RigParked struct {
	Since  time.Time `json:"since"`
	By     string    `json:"by"`
	Reason string    `json:"reason"`
}

// RigDispatchHold records who held a rig out of new automatic dispatches,
// when, and why (gt-vty1v). It is a record of its own, separate from
// RigParked.
type RigDispatchHold struct {
	Since  time.Time `json:"since"`
	By     string    `json:"by"`
	Reason string    `json:"reason"`
}

// BeadsConfig represents beads configuration for a rig.
type BeadsConfig struct {
	Repo   string `json:"repo"`   // "local" | path | git-url
	Prefix string `json:"prefix"` // issue prefix
}

// CurrentTownVersion is the current schema version for TownConfig.
// Version 2: Added Owner and PublicName fields for federation identity.
const CurrentTownVersion = 2

// CurrentRigsVersion is the current schema version for RigsConfig.
const CurrentRigsVersion = 1

// CurrentRigConfigVersion is the current schema version for RigConfig.
const CurrentRigConfigVersion = 1

// CurrentRigSettingsVersion is the current schema version for RigSettings.
const CurrentRigSettingsVersion = 1

// RigConfig represents per-rig identity (rig/config.json).
// This contains only identity - behavioral config is in settings/config.json.
type RigConfig struct {
	Type        string       `json:"type"`                   // "rig"
	Version     int          `json:"version"`                // schema version
	Name        string       `json:"name"`                   // rig name
	GitURL      string       `json:"git_url"`                // git repository URL
	PushURL     string       `json:"push_url,omitempty"`     // optional push URL (fork for read-only upstreams)
	UpstreamURL string       `json:"upstream_url,omitempty"` // optional upstream URL (for fork workflows)
	LocalRepo   string       `json:"local_repo,omitempty"`
	CreatedAt   time.Time    `json:"created_at"` // when the rig was created
	Beads       *BeadsConfig `json:"beads,omitempty"`

	// The fields below were written by internal/rig's own RigConfig before the
	// two types merged (gt-y3pgh.2.5): rig.RigConfig is an alias of this type,
	// so this declaration is the only one and strict decoding accepts the file
	// the rig manager writes.
	DefaultBranch string            `json:"default_branch,omitempty"`
	MergeQueue    *MergeQueueConfig `json:"merge_queue,omitempty"`
	// Witness is retired with the witness role (gt-4k3fj.6.1): nothing reads
	// it; it is declared so a rig config.json that still carries it decodes,
	// and kept verbatim across rewrites.
	Witness         json.RawMessage `json:"witness,omitempty"`
	PolecatPoolSize int             `json:"polecat_pool_size,omitempty"`
	PolecatNames    []string        `json:"polecat_names,omitempty"`
}

// WorkflowConfig represents workflow settings for a rig.
type WorkflowConfig struct {
	// DefaultFormula is the formula to use when `gt formula run` is called without arguments.
	// If empty, no default is set and a formula name must be provided.
	DefaultFormula string `json:"default_formula,omitempty"`
}

// RigSettings represents per-rig behavioral configuration (settings/config.json).
type RigSettings struct {
	Type       string            `json:"type"`                  // "rig-settings"
	Version    int               `json:"version"`               // schema version
	MergeQueue *MergeQueueConfig `json:"merge_queue,omitempty"` // merge queue settings
	Landing    *LandingConfig    `json:"landing,omitempty"`     // post-landing work the worker runs (gt-s01pn)
	Theme      *ThemeConfig      `json:"theme,omitempty"`       // tmux theme settings
	Namepool   *NamepoolConfig   `json:"namepool,omitempty"`    // polecat name pool settings
	Crew       *CrewConfig       `json:"crew,omitempty"`        // crew startup settings
	Workflow   *WorkflowConfig   `json:"workflow,omitempty"`    // workflow settings
	Runtime    *RuntimeConfig    `json:"runtime,omitempty"`     // LLM runtime settings (deprecated: use Agent)

	// Agent selects which agent preset to use for this rig.
	// Can be a built-in preset ("claude", "groq-compound")
	// or a custom agent defined in settings/agents.json.
	// If empty, uses the town's default_agent setting.
	// Takes precedence over Runtime if both are set.
	Agent string `json:"agent,omitempty"`

	// Agents defines custom agent configurations or overrides for this rig.
	// Similar to TownSettings.Agents but applies to this rig only.
	// Allows per-rig custom agents for polecats and crew members.
	Agents map[string]*RuntimeConfig `json:"agents,omitempty"`

	// RoleAgents maps role names to agent aliases for per-role model selection.
	// Keys are role names: "witness", "refinery", "polecat", "crew".
	// Values are agent names (built-in presets or custom agents).
	// Overrides TownSettings.RoleAgents for this specific rig.
	// Example: {"crew": "claude-haiku", "polecat": "claude-sonnet"}
	RoleAgents map[string]string `json:"role_agents,omitempty"`

	// WorkerAgents maps individual crew worker names to agent aliases.
	// Allows per-worker agent selection, overriding RoleAgents["crew"].
	// Takes precedence over RoleAgents["crew"] but is overridden by explicit --agent flags.
	// Example: {"denali": "claude-opus", "glacier": "claude-haiku"}
	WorkerAgents map[string]string `json:"worker_agents,omitempty"`

	// RoleEffort maps role names to effort levels, overriding TownSettings.RoleEffort for this rig.
	// Keys are role names: "witness", "refinery", "polecat", "crew".
	// Values are effort levels: "low", "medium", "high", "max".
	// Example: {"crew": "max", "witness": "low"}
	RoleEffort map[string]string `json:"role_effort,omitempty"`
}

// CrewConfig represents crew workspace settings for a rig.
type CrewConfig struct {
	// Startup is a natural language instruction for which crew to start on boot.
	// Interpreted by AI during startup. Examples:
	//   "max"                    - start only max
	//   "joe and max"            - start joe and max
	//   "all"                    - start all crew members
	//   "pick one"               - start any one crew member
	//   "none"                   - don't auto-start any crew
	//   "max, but not emma"      - start max, skip emma
	// If empty, defaults to starting no crew automatically.
	Startup string `json:"startup,omitempty"`
}

// RuntimeConfig represents LLM runtime configuration for agent sessions.
// This allows switching between different LLM backends (claude, aider, etc.)
// without modifying startup code.
type RuntimeConfig struct {
	// Provider names the agent preset whose defaults fill unset fields
	// ("claude", "groq-compound", or a settings/agents.json entry). A name
	// that is not a registered preset falls back to "claude": the Claude CLI
	// is the only runtime, so no provider value can start a session without
	// Claude Code's hooks and settings (gt-be0z). Default: "claude".
	Provider string `json:"provider,omitempty"`

	// Command is the CLI command to invoke (e.g., "claude", "aider").
	// Default: "claude"
	Command string `json:"command,omitempty"`

	// Args are additional command-line arguments.
	// Default: ["--dangerously-skip-permissions"] for built-in agents.
	// Empty array [] means no args (not "use defaults").
	Args []string `json:"args"`

	// Env are environment variables to set when starting the agent.
	// These are merged with the standard GT_* variables.
	// Used to point the Claude CLI at another backend (ANTHROPIC_BASE_URL etc.).
	Env map[string]string `json:"env,omitempty"`

	// InitialPrompt is an optional first message to send after startup.
	// For claude, this is passed as the prompt argument.
	// Empty by default (hooks handle context).
	InitialPrompt string `json:"initial_prompt,omitempty"`

	// Session config controls environment integration for runtime session IDs.
	Session *RuntimeSessionConfig `json:"session,omitempty"`

	// Tmux config controls process detection and readiness heuristics.
	Tmux *RuntimeTmuxConfig `json:"tmux,omitempty"`

	// Instructions controls the per-workspace instruction file name.
	Instructions *RuntimeInstructionsConfig `json:"instructions,omitempty"`

	// ExecWrapper is a command prefix inserted between environment variables
	// and the agent binary in the startup command. Used for sandboxed execution.
	// Example: ["exitbox", "run", "--profile=gastown-polecat", "--"]
	// Produces: exec env VAR=val ... exitbox run --profile=gastown-polecat -- claude ...
	ExecWrapper []string `json:"exec_wrapper,omitempty"`

	// ResolvedAgent is the agent name that was resolved during config lookup.
	// Set by ResolveRoleAgentConfig / resolveAgentConfigInternal so that
	// BuildStartupCommand can export GT_AGENT for process detection.
	// Not serialized — this is a runtime-only field.
	ResolvedAgent string `json:"-"`
}

// RuntimeSessionConfig configures how Gas Town discovers runtime session IDs.
type RuntimeSessionConfig struct {
	// SessionIDEnv is the environment variable set by the runtime to identify a session.
	// Default: "CLAUDE_SESSION_ID".
	SessionIDEnv string `json:"session_id_env,omitempty"`

	// ConfigDirEnv is the environment variable that selects a runtime account/config dir.
	// Default: "CLAUDE_CONFIG_DIR".
	ConfigDirEnv string `json:"config_dir_env,omitempty"`
}

// RuntimeTmuxConfig controls tmux heuristics for detecting runtime readiness.
type RuntimeTmuxConfig struct {
	// ProcessNames are tmux pane commands that indicate the runtime is running.
	ProcessNames []string `json:"process_names,omitempty"`

	// ReadyPromptPrefix is the prompt prefix to detect readiness (e.g., "> ").
	ReadyPromptPrefix string `json:"ready_prompt_prefix,omitempty"`

	// ReadyDelayMs is a fixed delay used when prompt detection is unavailable.
	ReadyDelayMs int `json:"ready_delay_ms,omitempty"`
}

// RuntimeInstructionsConfig controls the name of the role instruction file.
type RuntimeInstructionsConfig struct {
	// File is the instruction filename (e.g., "CLAUDE.md", "AGENTS.md").
	File string `json:"file,omitempty"`
}

// DefaultRuntimeConfig returns a RuntimeConfig with sensible defaults.
func DefaultRuntimeConfig() *RuntimeConfig {
	return defaultRuntimeConfigIn(nil)
}

// defaultRuntimeConfigIn is DefaultRuntimeConfig with preset defaults taken
// from reg (nil means the built-in presets).
func defaultRuntimeConfigIn(reg *AgentRegistry) *RuntimeConfig {
	return normalizeRuntimeConfigIn(reg, &RuntimeConfig{Provider: "claude"})
}

// BuildCommand returns the full command line string.
// For use with tmux SendKeys and respawn-pane, where the string is
// interpreted by the user's shell. Args containing shell-special
// characters (e.g., brackets in "sonnet[1m]") are quoted to prevent
// glob expansion.
func (rc *RuntimeConfig) BuildCommand() string {
	resolved := normalizeRuntimeConfig(rc)

	cmd := resolved.Command
	args := resolved.Args

	// Combine command and args, quoting any that contain shell metacharacters
	if len(args) > 0 {
		quoted := make([]string, len(args))
		for i, a := range args {
			quoted[i] = ShellQuote(a)
		}
		return cmd + " " + strings.Join(quoted, " ")
	}
	return cmd
}

// BuildCommandWithPrompt returns the full command line with an initial prompt.
// If the config has an InitialPrompt, it's appended as a quoted argument.
// If prompt is provided, it overrides the config's InitialPrompt.
// Claude takes the prompt as a positional argument.
func (rc *RuntimeConfig) BuildCommandWithPrompt(prompt string) string {
	resolved := normalizeRuntimeConfig(rc)
	base := resolved.BuildCommand()

	// Use provided prompt or fall back to config
	p := prompt
	if p == "" {
		p = resolved.InitialPrompt
	}

	if p == "" {
		return base
	}

	// Quote the prompt for shell safety (Claude takes it as a positional arg)
	return base + " " + quoteForShell(p)
}

// BuildArgsWithPrompt returns the runtime command and args suitable for exec.
func (rc *RuntimeConfig) BuildArgsWithPrompt(prompt string) []string {
	resolved := normalizeRuntimeConfig(rc)
	args := append([]string{resolved.Command}, resolved.Args...)

	p := prompt
	if p == "" {
		p = resolved.InitialPrompt
	}

	if p != "" {
		args = append(args, p)
	}

	return args
}

// normalizeRuntimeConfig fills unset fields from the built-in presets.
func normalizeRuntimeConfig(rc *RuntimeConfig) *RuntimeConfig {
	return normalizeRuntimeConfigIn(nil, rc)
}

// normalizeRuntimeConfigIn fills unset fields from the presets in reg (nil
// means the built-in presets).
func normalizeRuntimeConfigIn(reg *AgentRegistry, rc *RuntimeConfig) *RuntimeConfig {
	if rc == nil {
		rc = &RuntimeConfig{}
	}

	// Shallow copy to avoid mutating the input
	copy := *rc
	rc = &copy

	// Deep copy nested structs to avoid shared references
	if rc.Session != nil {
		s := *rc.Session
		rc.Session = &s
	}
	if rc.Tmux != nil {
		t := *rc.Tmux
		rc.Tmux = &t
	}
	if rc.Instructions != nil {
		i := *rc.Instructions
		rc.Instructions = &i
	}

	// Every runtime is the Claude CLI: a provider that names no registered
	// preset ("deepseek", or a retired non-Claude runtime) takes Claude's
	// defaults rather than none, so hooks and settings always install (gt-be0z).
	if rc.Provider == "" || reg.Preset(rc.Provider) == nil {
		rc.Provider = string(AgentClaude)
	}

	if rc.Command == "" {
		rc.Command = defaultRuntimeCommand(reg, rc.Provider)
	}

	if rc.Args == nil {
		rc.Args = defaultRuntimeArgs(reg, rc.Provider)
	}

	if rc.Session == nil {
		rc.Session = &RuntimeSessionConfig{}
	}

	if rc.Session.SessionIDEnv == "" {
		rc.Session.SessionIDEnv = defaultSessionIDEnv(reg, rc.Provider)
	}

	if rc.Session.ConfigDirEnv == "" {
		rc.Session.ConfigDirEnv = defaultConfigDirEnv(reg, rc.Provider)
	}

	if rc.Tmux == nil {
		rc.Tmux = &RuntimeTmuxConfig{}
	}

	if rc.Tmux.ProcessNames == nil {
		rc.Tmux.ProcessNames = defaultProcessNames(reg, rc.Provider, rc.Command)
	}

	if rc.Tmux.ReadyPromptPrefix == "" {
		rc.Tmux.ReadyPromptPrefix = defaultReadyPromptPrefix(reg, rc.Provider)
	}

	if rc.Tmux.ReadyDelayMs == 0 {
		rc.Tmux.ReadyDelayMs = defaultReadyDelayMs(reg, rc.Provider)
	}

	if rc.Instructions == nil {
		rc.Instructions = &RuntimeInstructionsConfig{}
	}

	if rc.Instructions.File == "" {
		rc.Instructions.File = defaultInstructionsFile(reg, rc.Provider)
	}

	return rc
}

func defaultRuntimeCommand(reg *AgentRegistry, provider string) string {
	if preset := reg.Preset(provider); preset != nil {
		cmd := preset.Command
		// Resolve claude path for Claude preset (handles alias installations)
		if preset.Name == AgentClaude && cmd == "claude" {
			return resolveClaudePath(reg.host())
		}
		return cmd
	}
	return resolveClaudePath(reg.host()) // fallback for unknown providers
}

// resolveClaudePath finds the claude binary, checking PATH first then common installation locations.
// This handles the case where claude is installed as an alias (not in PATH) which doesn't work
// in non-interactive shells spawned by tmux.
func resolveClaudePath(h host) string {
	// First, try to find claude in PATH
	if path, err := h.lookPath("claude"); err == nil {
		return path
	}

	// Check common Claude Code installation locations
	home, err := os.UserHomeDir()
	if err != nil {
		return "claude" // Fall back to bare command
	}

	// Standard Claude Code installation path
	claudePath := filepath.Join(home, ".claude", "local", "claude")
	if _, err := os.Stat(claudePath); err == nil {
		return claudePath
	}

	// Fall back to bare command (might work if PATH is set differently in tmux)
	return "claude"
}

func defaultRuntimeArgs(reg *AgentRegistry, provider string) []string {
	if preset := reg.Preset(provider); preset != nil && preset.Args != nil {
		return append([]string(nil), preset.Args...) // copy to avoid mutation
	}
	return nil
}

func defaultSessionIDEnv(reg *AgentRegistry, provider string) string {
	if preset := reg.Preset(provider); preset != nil {
		return preset.SessionIDEnv
	}
	return ""
}

func defaultConfigDirEnv(reg *AgentRegistry, provider string) string {
	if preset := reg.Preset(provider); preset != nil {
		return preset.ConfigDirEnv
	}
	return ""
}

func defaultProcessNames(reg *AgentRegistry, provider, command string) []string {
	if preset := reg.Preset(provider); preset != nil && len(preset.ProcessNames) > 0 {
		return append([]string(nil), preset.ProcessNames...) // copy to avoid mutation
	}
	if command != "" {
		return []string{filepath.Base(command)}
	}
	return nil
}

func defaultReadyPromptPrefix(reg *AgentRegistry, provider string) string {
	if preset := reg.Preset(provider); preset != nil {
		return preset.ReadyPromptPrefix
	}
	return ""
}

func defaultReadyDelayMs(reg *AgentRegistry, provider string) int {
	if preset := reg.Preset(provider); preset != nil {
		return preset.ReadyDelayMs
	}
	return 0
}

func defaultInstructionsFile(reg *AgentRegistry, provider string) string {
	if preset := reg.Preset(provider); preset != nil && preset.InstructionsFile != "" {
		return preset.InstructionsFile
	}
	return "AGENTS.md"
}

// quoteForShell quotes a string for safe shell usage.
func quoteForShell(s string) string {
	if runtime.GOOS == "windows" {
		// PowerShell: use single quotes (no interpolation). Double embedded single quotes.
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	// POSIX shell: wrap in double quotes, escaping special characters.
	escaped := strings.ReplaceAll(s, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	escaped = strings.ReplaceAll(escaped, "`", "\\`")
	escaped = strings.ReplaceAll(escaped, "$", `\$`)
	return `"` + escaped + `"`
}

// ThemeConfig represents tmux theme settings for a rig.
type ThemeConfig struct {
	// Disabled skips tmux status/window theming for this rig.
	Disabled bool `json:"disabled,omitempty"`

	// Name picks from the default palette (e.g., "ocean", "forest").
	// If empty, a theme is auto-assigned based on rig name.
	Name string `json:"name,omitempty"`

	// Custom overrides the palette with specific colors.
	Custom *CustomTheme `json:"custom,omitempty"`

	// CrewThemes maps crew member names to theme names.
	// Checked before RoleThemes, so individual crew members can have distinct colors
	// while other crew members fall back to the role-level theme.
	// Example: {"krieger": "teal", "mallory": "ember"}
	CrewThemes map[string]string `json:"crew_themes,omitempty"`

	// RoleThemes overrides themes for specific roles in this rig.
	// Keys: "witness", "refinery", "crew", "polecat".
	// A value of "none" disables tmux theming for that role.
	RoleThemes map[string]string `json:"role_themes,omitempty"`

	// WindowTint controls window background (window-style) coloring for this rig.
	// If nil, falls back to town-level window tint config.
	WindowTint *WindowTint `json:"window_tint,omitempty"`
}

// CustomTheme allows specifying exact colors for the status bar.
type CustomTheme struct {
	BG string `json:"bg"` // Background color (hex or tmux color name)
	FG string `json:"fg"` // Foreground color (hex or tmux color name)
}

// TownThemeConfig represents global theme settings (mayor/config.json).
type TownThemeConfig struct {
	// Disabled skips tmux status/window theming for all sessions unless a rig
	// theme overrides it.
	Disabled bool `json:"disabled,omitempty"`

	// Name picks from the default palette when no role-specific override exists.
	Name string `json:"name,omitempty"`

	// Custom overrides the palette with specific colors when no role-specific
	// override exists.
	Custom *CustomTheme `json:"custom,omitempty"`

	// CrewThemes maps crew member names to theme names (town-wide defaults).
	// Checked before RoleDefaults. Per-rig CrewThemes take precedence.
	CrewThemes map[string]string `json:"crew_themes,omitempty"`

	// RoleDefaults sets default themes for roles across all rigs.
	// Keys: "deacon", "witness", "refinery", "crew", "polecat".
	// A value of "none" disables tmux theming for that role.
	RoleDefaults map[string]string `json:"role_defaults,omitempty"`

	// WindowTint controls window background (window-style) coloring globally.
	// Per-rig WindowTint in ThemeConfig takes precedence over this.
	WindowTint *WindowTint `json:"window_tint,omitempty"`
}

// WindowTint controls window background (window-style) coloring.
// Mirrors status bar theme customization: palette name, custom colors, per-role overrides.
// When Enabled is nil or true, window backgrounds are tinted.
// When Enabled is false, window backgrounds use terminal defaults.
type WindowTint struct {
	// Enabled controls whether window tinting is active.
	// nil or true = enabled, false = disabled (window uses terminal default).
	Enabled *bool `json:"enabled,omitempty"`

	// Name picks a palette theme for the window background.
	// If empty, falls back to the session's status bar theme colors.
	Name string `json:"name,omitempty"`

	// Custom overrides the palette with specific window background colors.
	Custom *CustomTheme `json:"custom,omitempty"`

	// RoleTints overrides window tint themes for specific roles.
	// Keys: "witness", "refinery", "crew", "polecat"
	RoleTints map[string]string `json:"role_tints,omitempty"`

	// TintFactor controls how much the window background is darkened when
	// inheriting from the status bar theme (0.0–1.0). Lower = darker.
	// Default: 0.4 (40% of status bar brightness).
	// Only applies when window tint inherits from the status bar theme
	// (i.e., no explicit name, custom, or role_tints match).
	TintFactor *float64 `json:"tint_factor,omitempty"`
}

// BuiltinRoleThemes returns the default themes for each role.
// These are used when no explicit configuration is provided.
func BuiltinRoleThemes() map[string]string {
	return map[string]string{
		"refinery": "plum", // Purple - processing, refining
		// crew and polecat use rig theme by default (no override)
	}
}

// LandingConfig represents the landing worker's post-landing settings for a
// rig. It is read from the rig's own settings/config.json, never from merged
// repo content, because it decides what the daemon does after a landing.
type LandingConfig struct {
	// Followups enables the follow-up feed: a landing om approved at or above
	// the rig's bar gets shaped om-followup beads for the minor findings that
	// were not worth blocking on, de-duplicated against the beads earlier
	// landings filed (gt-s01pn). False leaves the feed off, and off means
	// nothing in it runs.
	Followups bool `json:"followups,omitempty"`

	// DeprecatedOMQueue is the retired landing.om_queue key (gt-50k2e). The om
	// finding queue it turned on is gone: a landing om approved carries no major
	// or critical finding for it to record (gt-oi4je). Nothing reads this field,
	// and it stays declared only because a rig settings file decodes strictly —
	// an undeclared key is a parse error — and a rig whose file still sets it
	// must keep loading.
	DeprecatedOMQueue retiredKeyFlag `json:"om_queue,omitempty"`
}

// retiredKeyFlag is a declared settings key that carries no setting: it decodes
// and discards what the file held, so nothing reads the key and no write puts
// it back. A retired key is declared this way while live settings files still
// set it (gt-50k2e).
type retiredKeyFlag bool

// UnmarshalJSON drops the value: a retired key decides nothing.
func (retiredKeyFlag) UnmarshalJSON([]byte) error { return nil }

// MergeQueueConfig represents merge queue settings for a rig.
type MergeQueueConfig struct {
	// IntegrationBranchPolecatEnabled controls whether polecats auto-source
	// their worktrees from integration branches when the parent epic has one.
	// Nil defaults to true.
	IntegrationBranchPolecatEnabled *bool `json:"integration_branch_polecat_enabled,omitempty"`

	// MergeStrategy controls how the refinery lands approved work: "direct" (default)
	// merges directly to the base branch, "pr" uses the VCS provider's merge API
	// which respects branch protection/restriction rules.
	MergeStrategy string `json:"merge_strategy,omitempty"`

	// RequireReview controls whether the refinery requires at least one approving
	// review before merging a PR. Only meaningful when merge_strategy="pr".
	// Nil defaults to false (no review required).
	RequireReview *bool `json:"require_review,omitempty"`

	// TestCommand is the command to run for tests.
	TestCommand string `json:"test_command,omitempty"`

	// PresubmitCommand is the command gt done runs on the rebased branch
	// before pushing (gt-ssyxd). Empty means `make presubmit` when a Go
	// repo's Makefile has that target: lint, build and the tests of the
	// changed packages only. With no such target gt done falls back to
	// `make gate` or the lint/build/test commands. The rig's own gate on the
	// candidate branch (merge_queue.forgejo.gate_workflow) is unaffected.
	PresubmitCommand string `json:"presubmit_command,omitempty"`

	// LintCommand is the command to run for linting (used by formulas).
	LintCommand string `json:"lint_command,omitempty"`

	// BuildCommand is the command to run for building (used by formulas).
	BuildCommand string `json:"build_command,omitempty"`

	// SetupCommand is the command to run for project setup (e.g., pnpm install).
	SetupCommand string `json:"setup_command,omitempty"`

	// TypecheckCommand is the command to run for type checking (e.g., tsc --noEmit).
	TypecheckCommand string `json:"typecheck_command,omitempty"`

	// MaxReadyForDispatch is the landing-queue ceiling above which a new
	// dispatch is refused: the landing queue (open gt:ready-to-land beads),
	// not the pool, is the real limit on how much work the town can absorb,
	// so `gt sling` stops feeding it while the rig has more than this many
	// beads waiting to land (plan Task 3 / A3). A bead
	// labeled `rework` or an explicit --force passes anyway. Zero or unset
	// disables the guard (no queue read at all).
	MaxReadyForDispatch int `json:"max_ready_for_dispatch,omitempty"`

	// FollowupBackpressure is the open om-followup count at which the landing
	// worker's follow-up feed stops filing for this rig; the feed resumes on
	// its own when the count falls back under it (gt-4ty22). Zero or unset
	// means the feed's own default of 40 (land.DefaultFollowupBackpressure).
	FollowupBackpressure int `json:"followup_backpressure,omitempty"`

	// FollowupMaxAddedLines and FollowupMaxFiles cap the added lines and files
	// a follow-up bead (label om-followup) may change; zero or unset takes the
	// caller's default.
	FollowupMaxAddedLines int `json:"followup_max_added_lines,omitempty"`
	FollowupMaxFiles      int `json:"followup_max_files,omitempty"`

	// FollowupBudgetPercent is the share of the week's landings the landing
	// worker's follow-up feed may file as new beads for this rig (gt-wwpfo7).
	// Zero or unset means the feed's own default of 25
	// (land.DefaultFollowupBudgetPercent); a negative value turns the budget
	// off. Anything above 100 is refused when the config loads.
	FollowupBudgetPercent int `json:"followup_budget_percent,omitempty"`

	// Editorial configures the om editorial gate: whether a merge requires
	// an om review before it can land, and how that review runs. Nil means
	// no tier has set an editorial block; Required defaults to false so
	// rigs that never configure it keep upstream (pre-gate) behavior.
	Editorial *EditorialConfig `json:"editorial,omitempty"`

	// PostLandCommand runs once per landing, after the push and the record,
	// in a throwaway worktree at the landed commit (e.g. "make test-slow":
	// the gate, then the shell tests). The landing worker runs it asynchronously, one at a
	// time per rig, coalescing landings that finish while one runs; a red
	// run comments on the landed bead and, when the landing is the sole
	// change since the last green commit, reverts it through a revert bead
	// (`RevertLanded`, gt-v4ssj.4.1; gt-0jgnd is one). Only a direct push with
	// no work bead is never reverted. An UNKNOWN verdict reverts nothing.
	// Empty disables it. Read only from the rig's own settings/config.json,
	// so merged repo content cannot choose it.
	PostLandCommand string `json:"post_land_command,omitempty"`

	// PostLandStatusContext names the commit-status context a landing's
	// verdict comes from instead of PostLandCommand (gt-gg9hv.7.1). The
	// landing worker reads the landed commit's combined status on the rig's
	// Forgejo remote and takes every status with this context: all success is
	// green, and any failure or error is red. UNKNOWN covers pending, warning,
	// skipped, missing, hand-posted and unreadable; an UNKNOWN calls neither
	// callback, reverts nothing, and raises one attention item once
	// post_land_timeout passes. A red status alone never reverts: with a
	// PostLandCommand the check is rerun at the landed commit and only a
	// rerun that fails again takes the red-main path that can revert; with
	// none, the red-main bead is filed and nothing is reverted. It wins
	// over PostLandCommand when both are set. Read only from the rig's own settings/config.json, so merged repo
	// content cannot choose it.
	PostLandStatusContext string `json:"post_land_status_context,omitempty"`

	// PostLandIntegrationStatusContext names the commit-status context that
	// carries a rig's landed-integration verdict. Empty leaves that check
	// off. A red status files a bead and never reverts.
	PostLandIntegrationStatusContext string `json:"post_land_integration_status_context,omitempty"`

	// Forgejo is the rig's Forgejo landing block (gt-fn9e6.3, slice 3 of
	// docs/design/forgejo-primary-landing.md): where its remote is, which
	// gate workflow tests a candidate, which bot logins act for it, and
	// where main is mirrored. Nil means the rig has none, which is every rig
	// until a cutover slice adds one. It is operator-only: read it through
	// rig.ResolveForgejoConfig, which resolves the rig root config.json floor
	// and the rig-local settings/config.json override and ignores a
	// repo-committed block (gt-fn9e6.14).
	Forgejo *ForgejoConfig `json:"forgejo,omitempty"`

	// Upstream is the upstream the attribution check skips. Operator-only: read
	// it from the rig's own settings/config.json, never the repo tier or a merge,
	// because a landed commit must not choose a tip that exempts commits from the
	// attribution check (the reason post_land_command is read the same way).
	// StripRepoForgejo clears it from the repo tier.
	Upstream *UpstreamConfig `json:"upstream,omitempty"`
}

// UpstreamConfig is the merge_queue.upstream block: a repository URL and branch.
type UpstreamConfig struct {
	URL    string `json:"url"`
	Branch string `json:"branch"`
}

// EditorialConfig is the merge_queue.editorial block. Only Required is
// read: the editorial-required doctor check warns when a rig carries an
// .om.json rubric without it.
type EditorialConfig struct {
	// Required marks the rig as expecting om editorial review. Defaults to
	// false.
	Required bool `json:"required"`
}

// The bot roles the Forgejo landing path names, one bot per role. A role is
// also the token filename, so a role is what config carries and never a
// token: the client reads ~/.config/gt/forgejo-<role>.env.
const (
	ForgejoRolePolecat  = "polecat"  // pushes polecat/<name>/<bead> branches
	ForgejoRoleLanding  = "landing"  // pushes land/<bead> and merges through the API
	ForgejoRoleRegistry = "registry" // pushes CI images (write:package only)
	ForgejoRoleViewer   = "viewer"   // read-only; the dashboard Forgejo panel
)

// DefaultGateWorkflow is the gate workflow a rig gets when
// merge_queue.forgejo.gate_workflow is unset. The workflow file holds one
// job, and the file is named for it (slice 10: .forgejo/workflows/gate.yml,
// job gate).
const DefaultGateWorkflow = "gate"

// ForgejoConfig is the merge_queue.forgejo block: a rig's Forgejo landing
// settings, operator-only and resolved by rig.ResolveForgejoConfig from the
// rig root config.json floor and the rig-local settings/config.json override
// (gt-fn9e6.3); a repo-committed .gastown/settings.json never sets it
// (gt-fn9e6.14).
//
// The block names roles and URLs, never secrets. A bot token lives in
// ~/.config/gt/forgejo-<role>.env and is read by the Forgejo client, so no
// token can reach a config file.
type ForgejoConfig struct {
	// RemoteURL is the rig's Forgejo repository URL, e.g.
	// "https://forgejo.example/gastown/gastown". It is where gt done and the
	// landing worker push once the rig is cut over.
	RemoteURL string `json:"remote_url,omitempty"`

	// RegistryOwner is the account gt update images reads the town's images
	// from and the images workflow pushes them to, e.g. "bot-registry". Empty
	// means the owner of RemoteURL. Set it when the registry bot can write only
	// its own namespace and not the remote's.
	RegistryOwner string `json:"registry_owner,omitempty"`

	// GateWorkflow names the candidate gate's workflow, e.g. "gate" for
	// .forgejo/workflows/gate.yml. Consumers derive the required commit
	// status context from it rather than typing the name twice, so renaming
	// the workflow cannot silently orphan the branch-protection rule (open
	// question 1 of the design). Empty means DefaultGateWorkflow.
	GateWorkflow string `json:"gate_workflow,omitempty"`

	// Bots maps a bot role (ForgejoRolePolecat, ForgejoRoleLanding,
	// ForgejoRoleRegistry, ForgejoRoleViewer) to that role's Forgejo login.
	// The key is the role, which is what the token filename carries; the
	// login is an identity, not a secret.
	Bots map[string]string `json:"bots,omitempty"`

	// MirrorTarget is the rig's read-only push mirror target, e.g. its
	// GitHub repository URL. A mirror failure never blocks a landing.
	MirrorTarget string `json:"mirror_target,omitempty"`

	// PromoteTarget is the GitHub repository URL a green main verdict
	// fast-forwards to the verdict's commit (gt-fn9e6.37): any git URL, the
	// ssh form in production. Empty leaves the rig with no promotion, which
	// is every rig that has not cut over.
	PromoteTarget string `json:"promote_target,omitempty"`

	// PromoteKeyFile is the path to the private deploy key ssh pushes with,
	// mode 600. It is a path, never the key: the key's contents appear in no
	// config, log or state, and the path itself reaches ssh alone.
	PromoteKeyFile string `json:"promote_key_file,omitempty"`

	// PromoteVia selects who advances GitHub main. Empty lets the green
	// post-land verdict and the tier sweep promote alongside gt promote
	// (gt-fn9e6.37). PromoteViaAppPromote opts the rig out of both, so only a
	// gt promote call - the app-promote plugin's, with the newest prod-proven
	// release commit - advances it and GitHub follows prod. A value this
	// binary does not implement is an error naming the key, so a typo cannot
	// pass as the empty default.
	PromoteVia string `json:"promote_via,omitempty"`
}

// PromoteViaAppPromote is merge_queue.forgejo.promote_via's value for a rig
// whose GitHub copy follows prod: the green verdict and the tier sweep skip
// it, and gt promote alone advances its GitHub main.
const PromoteViaAppPromote = "app-promote"

// PromoteViaDefault is merge_queue.forgejo.promote_via's value for a rig-local
// file that clears an inherited promote_via back to the empty default. The
// rig-local merge resolves it to "", and no other tier accepts it, so no
// promoter ever reads it as an opt-out.
const PromoteViaDefault = "default"

// UnmarshalJSON decodes the block, ignoring a key it does not declare: the
// block is operator-owned and gains keys across the Forgejo rollout, so config
// written for one gt version must not leave another unable to read the rig's
// merge queue. Every other config block stays strict, where an undeclared key
// is a parse error (D5).
func (c *ForgejoConfig) UnmarshalJSON(data []byte) error {
	type forgejo ForgejoConfig
	var v forgejo
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*c = ForgejoConfig(v)
	return nil
}

// GateWorkflowName returns the configured gate workflow, or
// DefaultGateWorkflow when unset. Nil-safe.
func (c *ForgejoConfig) GateWorkflowName() string {
	if c == nil || c.GateWorkflow == "" {
		return DefaultGateWorkflow
	}
	return c.GateWorkflow
}

// BotLogin returns the login configured for a bot role, or "" when the role
// is unset. Nil-safe.
func (c *ForgejoConfig) BotLogin(role string) string {
	if c == nil {
		return ""
	}
	return c.Bots[role]
}

// IsPolecatIntegrationEnabled returns whether polecat integration branch
// sourcing is enabled. Nil-safe, defaults to true.
func (c *MergeQueueConfig) IsPolecatIntegrationEnabled() bool {
	if c.IntegrationBranchPolecatEnabled == nil {
		return true
	}
	return *c.IntegrationBranchPolecatEnabled
}

// IsRequireReviewEnabled returns whether PR reviews are required before merging.
// Nil-safe, defaults to false.
func (c *MergeQueueConfig) IsRequireReviewEnabled() bool {
	if c.RequireReview == nil {
		return false
	}
	return *c.RequireReview
}

// GetMaxReadyForDispatch returns the landing-queue ceiling above which a new
// dispatch is refused. Nil-safe, and zero means the guard is off: a rig that
// never sets the knob must not pay for a queue read on every sling.
func (c *MergeQueueConfig) GetMaxReadyForDispatch() int {
	if c == nil {
		return 0
	}
	return c.MaxReadyForDispatch
}

// GetFollowupMaxAddedLines returns the added-line budget, or def when the rig
// sets a non-positive one. Nil-safe.
func (c *MergeQueueConfig) GetFollowupMaxAddedLines(def int) int {
	if c == nil || c.FollowupMaxAddedLines <= 0 {
		return def
	}
	return c.FollowupMaxAddedLines
}

// GetFollowupMaxFiles returns the file-count budget, or def when the rig sets a
// non-positive one. Nil-safe.
func (c *MergeQueueConfig) GetFollowupMaxFiles(def int) int {
	if c == nil || c.FollowupMaxFiles <= 0 {
		return def
	}
	return c.FollowupMaxFiles
}

// boolPtr returns a pointer to a bool value.
func boolPtr(b bool) *bool {
	return &b
}

// DefaultMergeQueueConfig returns a MergeQueueConfig with sensible defaults.
func DefaultMergeQueueConfig() *MergeQueueConfig {
	return &MergeQueueConfig{
		IntegrationBranchPolecatEnabled: boolPtr(true),
	}
}

// NamepoolConfig represents namepool settings for themed polecat names.
type NamepoolConfig struct {
	// Style picks from a built-in theme (e.g., "mad-max", "minerals", "wasteland").
	// If empty, defaults to "mad-max".
	Style string `json:"style,omitempty"`

	// Names is a custom list of names to use instead of a built-in theme.
	// If provided, overrides the Style setting.
	Names []string `json:"names,omitempty"`

	// MaxBeforeNumbering is when to start appending numbers.
	// Default is 50. After this many polecats, names become name-01, name-02, etc.
	MaxBeforeNumbering int `json:"max_before_numbering,omitempty"`
}

// DefaultNamepoolConfig returns a NamepoolConfig with sensible defaults.
func DefaultNamepoolConfig() *NamepoolConfig {
	return &NamepoolConfig{
		Style:              "mad-max",
		MaxBeforeNumbering: 50,
	}
}

// AccountsConfig represents Claude Code account configuration (mayor/accounts.json).
// This enables Gas Town to manage multiple Claude Code accounts with easy switching.
type AccountsConfig struct {
	Version  int                `json:"version"`  // schema version
	Accounts map[string]Account `json:"accounts"` // handle -> account details
	Default  string             `json:"default"`  // default account handle
}

// Account represents a single Claude Code account.
type Account struct {
	Email       string `json:"email"`                 // account email
	Description string `json:"description,omitempty"` // human description
	ConfigDir   string `json:"config_dir"`            // path to CLAUDE_CONFIG_DIR
}

// CurrentAccountsVersion is the current schema version for AccountsConfig.
const CurrentAccountsVersion = 1

// DefaultAccountsConfigDir returns the default base directory for account configs.
func DefaultAccountsConfigDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}
	return home + "/.claude-accounts", nil
}

// MessagingConfig represents the messaging configuration (config/messaging.json).
// This defines mailing lists, work queues, and announcement channels.
type MessagingConfig struct {
	Type    string `json:"type"`    // "messaging"
	Version int    `json:"version"` // schema version

	// Lists are static mailing lists. Messages are fanned out to all recipients.
	// Each recipient gets their own copy of the message.
	// Example: {"oncall": ["gastown/witness", "gastown/refinery"]}
	Lists map[string][]string `json:"lists,omitempty"`

	// Queues are shared work queues. Only one copy exists; workers claim messages.
	// Messages sit in the queue until explicitly claimed by a worker.
	// Example: {"work/gastown": ["gastown/polecats/*"]}
	Queues map[string]QueueConfig `json:"queues,omitempty"`

	// Announces are bulletin boards. One copy exists; anyone can read, no claiming.
	// Used for broadcast announcements that don't need acknowledgment.
	// Example: {"alerts": {"readers": ["@town"]}}
	Announces map[string]AnnounceConfig `json:"announces,omitempty"`

	// NudgeChannels are named groups for real-time nudge fan-out.
	// Like mailing lists but for tmux send-keys instead of durable mail.
	// Example: {"workers": ["gastown/polecats/*", "gastown/crew/*"], "witnesses": ["*/witness"]}
	NudgeChannels map[string][]string `json:"nudge_channels,omitempty"`
}

// QueueConfig represents a work queue configuration.
type QueueConfig struct {
	// Workers lists addresses eligible to claim from this queue.
	// Supports wildcards: "gastown/polecats/*" matches all polecats in gastown.
	Workers []string `json:"workers"`

	// MaxClaims is the maximum number of concurrent claims (0 = unlimited).
	MaxClaims int `json:"max_claims,omitempty"`
}

// AnnounceConfig represents a bulletin board configuration.
type AnnounceConfig struct {
	// Readers lists addresses eligible to read from this announce channel.
	// Supports @group syntax: "@town", "@rig/gastown", "@witnesses".
	Readers []string `json:"readers"`

	// RetainCount is the number of messages to retain (0 = unlimited).
	RetainCount int `json:"retain_count,omitempty"`
}

// CurrentMessagingVersion is the current schema version for MessagingConfig.
const CurrentMessagingVersion = 1

// NewMessagingConfig creates a new MessagingConfig with defaults.
func NewMessagingConfig() *MessagingConfig {
	return &MessagingConfig{
		Type:          "messaging",
		Version:       CurrentMessagingVersion,
		Lists:         make(map[string][]string),
		Queues:        make(map[string]QueueConfig),
		Announces:     make(map[string]AnnounceConfig),
		NudgeChannels: make(map[string][]string),
	}
}

// EscalationConfig represents escalation routing configuration:
// settings/config.json's "escalation" section on a two-file town,
// settings/escalation.json on a five-file one.
// This defines severity-based routing for escalations to different channels.
type EscalationConfig struct {
	Type    string `json:"type"`    // "escalation"
	Version int    `json:"version"` // schema version

	// Routes maps severity levels to action lists.
	// Actions are executed in order for each escalation.
	// Action formats:
	//   - "bead"        → Create escalation bead (always first, implicit)
	//   - "mail:<target>" → Send gt mail to target (e.g., "mail:gastown/witness")
	//   - "email:human" → Send email to contacts.human_email
	//   - "sms:human"   → Send SMS to contacts.human_sms
	//   - "slack"       → Post to contacts.slack_webhook
	//   - "log"         → Write to escalation log file
	//   - "exec:<name>" → Push the message through notify.commands.<name>
	Routes map[string][]string `json:"routes"`

	// Contacts contains contact information for external notification actions.
	Contacts EscalationContacts `json:"contacts"`

	// Notify holds the commands an exec:<name> route action runs.
	Notify NotifyConfig `json:"notify,omitzero"`

	// StaleThreshold is how long before an unacknowledged escalation
	// is considered stale and gets re-escalated.
	// Format: Go duration string (e.g., "4h", "30m", "24h")
	// Default: "4h"
	StaleThreshold string `json:"stale_threshold,omitempty"`

	// MaxReescalations limits how many times an escalation can be
	// re-escalated. Default: 2 (low→medium→high, then stops)
	// Pointer type to distinguish "not configured" (nil) from explicit 0.
	MaxReescalations *int `json:"max_reescalations,omitempty"`

	// RenotifyWindow is the minimum time between two notifications for the
	// same recurring escalation. A repeat firing bumps the bead's occurrence
	// count every time, but only re-sends mail/email/sms/slack/log once this
	// much time has passed since the last notification — otherwise a
	// condition that fires every few minutes would spam every channel on
	// every cycle. Format: Go duration string (e.g., "1h", "30m").
	// Default: "1h". A value of "0" re-notifies on every firing.
	RenotifyWindow string `json:"renotify_window,omitempty"`

	// UnhandledAfter is how long an escalation the overseer owns may stay open
	// before the human is pushed about it once. An escalation the human owns is
	// pushed when it is filed; one the overseer owns reaches the human only if
	// nobody acted on it for this long (gt-71714). A value that is not a
	// positive duration falls back to the default, since a zero window would
	// unhandle nothing.
	// Format: Go duration string (e.g., "30m", "2h"). Default: "30m".
	UnhandledAfter string `json:"unhandled_after,omitempty"`
}

// NotifyConfig names the commands that push a message to the human outside the
// terminal. Gas Town carries no vendor code: the operator points a command at
// ntfy, a webhook or anything else that reads a message on stdin.
type NotifyConfig struct {
	// Commands maps a name to an argv array, run without a shell. The message
	// arrives on stdin, its first line a short title. A route reaches one as
	// "exec:<name>".
	Commands map[string][]string `json:"commands,omitempty"`
}

// ExecActionPrefix starts an escalation route action that runs a configured
// notify command.
const ExecActionPrefix = "exec:"

// ExecActionName returns the notify command name an "exec:<name>" route action
// names, and whether the action is one.
func ExecActionName(action string) (string, bool) {
	name, ok := strings.CutPrefix(action, ExecActionPrefix)
	if !ok {
		return "", false
	}
	return name, true
}

// EscalationContacts contains contact information for external notification channels.
type EscalationContacts struct {
	HumanEmail   string `json:"human_email,omitempty"`    // email address for email:human action
	HumanSMS     string `json:"human_sms,omitempty"`      // phone number for sms:human action
	SlackWebhook string `json:"slack_webhook,omitempty"`  // webhook URL for slack action
	SMTPHost     string `json:"smtp_host,omitempty"`      // SMTP server host (e.g. "smtp.gmail.com")
	SMTPPort     string `json:"smtp_port,omitempty"`      // SMTP server port (default "587")
	SMTPFrom     string `json:"smtp_from,omitempty"`      // sender address for email notifications
	SMTPUser     string `json:"smtp_user,omitempty"`      // SMTP auth username (optional)
	SMTPPass     string `json:"smtp_pass,omitempty"`      // ignored: a warning names the file to move it to
	SMSWebhook   string `json:"sms_webhook,omitempty"`    // webhook URL for SMS delivery (e.g. Twilio)
	SMTPPassFile string `json:"smtp_pass_file,omitempty"` // SMTP password file path override (empty means DefaultSMTPPassFile)
}

// SMTPPasswordKey is the variable name in the SMTP password file that holds the password.
const SMTPPasswordKey = "SMTP_PASSWORD"

// DefaultSMTPPassFile is the default path of the file that holds the SMTP password.
const DefaultSMTPPassFile = "/var/run/secrets/gt-smtp/smtp.env" //nolint:gosec // G101: a Secret mount path, not a credential.

// CurrentEscalationVersion is the current schema version for EscalationConfig.
const CurrentEscalationVersion = 1

// Escalation severity level constants.
const (
	SeverityCritical = "critical" // P0: immediate attention required
	SeverityHigh     = "high"     // P1: urgent, needs attention soon
	SeverityMedium   = "medium"   // P2: standard escalation (default)
	SeverityLow      = "low"      // P3: informational, can wait
)

// ValidSeverities returns the list of valid severity levels in order of priority.
func ValidSeverities() []string {
	return []string{SeverityLow, SeverityMedium, SeverityHigh, SeverityCritical}
}

// IsValidSeverity checks if a severity level is valid.
func IsValidSeverity(severity string) bool {
	switch severity {
	case SeverityLow, SeverityMedium, SeverityHigh, SeverityCritical:
		return true
	default:
		return false
	}
}

// NextSeverity returns the next higher severity level for re-escalation.
// Returns the same level if already at critical.
func NextSeverity(severity string) string {
	switch severity {
	case SeverityLow:
		return SeverityMedium
	case SeverityMedium:
		return SeverityHigh
	case SeverityHigh:
		return SeverityCritical
	default:
		return SeverityCritical
	}
}

// intPtr returns a pointer to the given int value.
func intPtr(v int) *int { return &v }

// NewEscalationConfig creates a new EscalationConfig with sensible defaults.
func NewEscalationConfig() *EscalationConfig {
	return &EscalationConfig{
		Type:    "escalation",
		Version: CurrentEscalationVersion,
		Routes: map[string][]string{
			SeverityLow:      {"bead"},
			SeverityMedium:   {"bead"},
			SeverityHigh:     {"bead", "email:human"},
			SeverityCritical: {"bead", "email:human", "sms:human"},
		},
		Contacts:         EscalationContacts{},
		StaleThreshold:   "4h",
		MaxReescalations: intPtr(2),
		RenotifyWindow:   "1h",
	}
}

// SandboxProfile is one entry of TownSettings.Sandboxes: how an openshell seat's
// sandbox is created. WithDefaults fills Gateway and ControlPlaneHost, and
// leaves ForgejoHost empty so the backend falls back to ControlPlaneHost;
// Validate checks the rest.
type SandboxProfile struct {
	Gateway          string   `json:"gateway"` // gateway name, required outside a seat; a seat defaults to "k8s"
	Image            string   `json:"image"`   // OCI reference, required
	Policy           string   `json:"policy"`  // path relative to the rig repo root, required
	Providers        []string `json:"providers,omitempty"`
	CPU              string   `json:"cpu,omitempty"`          // k8s quantity, e.g. "4"
	Memory           string   `json:"memory,omitempty"`       // e.g. "8Gi"
	ControlPlaneHost string   `json:"control_plane_host"`     // default "host.docker.internal"
	ForgejoHost      string   `json:"forgejo_host,omitempty"` // the sandbox's Forgejo host; "" = ControlPlaneHost
	// ForgejoPerSeat asks the sandbox create request to attach the seat's own
	// forgejo-seat-<polecat> provider in place of forgejo-polecat (gt-qxgxom;
	// the swap lands with gt-9x9wv8). Validate requires providers to list
	// forgejo-polecat.
	ForgejoPerSeat bool   `json:"forgejo_per_seat,omitempty"`
	CacheVolume    string `json:"cache_volume,omitempty"` // "{rig}" expands to the rig name
	Driver         string `json:"driver,omitempty"`       // the gateway's compute driver: "docker" (default) or "kubernetes"
	// EndedHoldSeconds is how long the sandbox stays up after the agent's
	// session ends, so the daemon copies the seat's transcripts out before it
	// deletes the sandbox. Nil is DefaultSandboxEndedHoldSeconds. Read it through
	// EndedHold; ValidateSandboxEndedHolds refuses a hold below three patrol_scan
	// intervals.
	EndedHoldSeconds *int `json:"ended_hold_seconds,omitempty"`
	// KubernetesCacheClaim names a shared PersistentVolumeClaim the kubernetes
	// driver mounts at /tmp/gt-cache; "" means no cache mount. It stays outside
	// /sandbox because a mount under /sandbox replaces the sandbox's workspace
	// PVC. Validate refuses it on a docker profile (the Docker cache path is
	// closed).
	KubernetesCacheClaim string `json:"kubernetes_cache_claim,omitempty"`
	// CacheLibraries names the libraries the cache claim holds; nil means no
	// library seeding. Validate requires a KubernetesCacheClaim with it.
	CacheLibraries *SandboxCacheLibraries `json:"cache_libraries,omitempty"`
	// BeadAccess is where the seat's task lives: Validate accepts "" and files
	// only, since every sandbox seat is files mode (gt-v25tch).
	BeadAccess string `json:"bead_access,omitempty"`
	// KubernetesNamespace names the namespace the gateway places this profile's
	// sandbox pods in; "" means defaultSandboxKubernetesNamespace (see
	// PodNamespace). The daemon reads that namespace's pods to raise a
	// sandbox-pending item (gt-1gtq5g). Validate refuses it on a docker profile
	// and a value that is not a DNS-1123 label.
	KubernetesNamespace string `json:"kubernetes_namespace,omitempty"`

	// Kubernetes pod placement and sizing, sent as driver config only for a
	// kubernetes driver. Validate refuses them on a docker profile.
	NodeSelector  map[string]string   `json:"node_selector,omitempty"`  // node labels the sandbox pod requires
	Tolerations   []SandboxToleration `json:"tolerations,omitempty"`    // taints the sandbox pod tolerates
	PriorityClass string              `json:"priority_class,omitempty"` // orders sandbox eviction
	RuntimeClass  string              `json:"runtime_class,omitempty"`  // e.g. "gvisor"
	Requests      *SandboxResources   `json:"requests,omitempty"`       // agent container CPU and memory requests
	Limits        *SandboxResources   `json:"limits,omitempty"`         // agent container CPU and memory limits
}

// SandboxCacheLibraries is the set of Go modules a kubernetes profile's cache
// claim holds: the proxy they come from and the module paths under gt.local/.
type SandboxCacheLibraries struct {
	Proxy     string   `json:"proxy"`                // an http or https URL with no user or password
	ListProxy string   `json:"list_proxy,omitempty"` // optional; the daemon lists against it, Proxy when empty
	Modules   []string `json:"modules"`              // module paths under gt.local/; at least one
}

// ListingProxy is the address the daemon lists published versions against.
func (l SandboxCacheLibraries) ListingProxy() string {
	if l.ListProxy == "" {
		return l.Proxy
	}
	return l.ListProxy
}

// SandboxToleration is one Kubernetes toleration a sandbox pod carries.
type SandboxToleration struct {
	Key      string `json:"key,omitempty"`
	Operator string `json:"operator,omitempty"` // Equal or Exists; "" means Equal
	Value    string `json:"value,omitempty"`
	Effect   string `json:"effect,omitempty"` // NoSchedule, PreferNoSchedule or NoExecute; "" matches every effect
}

// SandboxResources is a container's requests or limits as Kubernetes
// quantities; both are CPU cores and memory bytes when compared against each
// other.
type SandboxResources struct {
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
}

// Defaults for the SandboxProfile fields a profile may leave unset.
const (
	defaultSandboxGateway          = "k8s"
	defaultSandboxControlPlaneHost = "host.docker.internal"
)

// The compute drivers a profile's gateway may run. A kubernetes gateway has no
// Docker volumes, so the backend skips the cache volume work for it.
const (
	SandboxDriverDocker     = "docker"
	SandboxDriverKubernetes = "kubernetes"
)

// SandboxBeadAccessFiles is the only bead_access value a profile may state.
const SandboxBeadAccessFiles = "files"

// forgejoPolecatProvider is the gateway provider profile that binds Forgejo
// for a polecat sandbox; a profile with ForgejoPerSeat must list it (gt-qxgxom).
const forgejoPolecatProvider = "forgejo-polecat"

// defaultSandboxKubernetesNamespace is the namespace the OpenShell chart creates
// sandbox pods in, used when a kubernetes profile names no KubernetesNamespace.
// Sandbox pods are named default--<seat> and live in namespace openshell: the
// `default` in the name is the OpenShell workspace prefix, not a namespace.
const defaultSandboxKubernetesNamespace = "openshell"

// PodNamespace is the namespace the profile's kubernetes sandbox pods run in:
// KubernetesNamespace when it is set, else the OpenShell chart's namespace.
func (p SandboxProfile) PodNamespace() string {
	if p.KubernetesNamespace == "" {
		return defaultSandboxKubernetesNamespace
	}
	return p.KubernetesNamespace
}

// WithDefaults returns p with the unset defaulted fields filled in. Seats
// applies it to a seat's profile before validating, so a seat's profile that
// names no gateway runs on the k8s gateway (gt-rb4sf4).
func (p SandboxProfile) WithDefaults() SandboxProfile {
	if p.Gateway == "" {
		p.Gateway = defaultSandboxGateway
	}
	if p.ControlPlaneHost == "" {
		p.ControlPlaneHost = defaultSandboxControlPlaneHost
	}
	if p.Driver == "" {
		p.Driver = SandboxDriverDocker
	}
	return p
}

// Validate reports the first field of p that is unset or malformed, naming the
// profile by its key name in TownSettings.Sandboxes. Image, Policy and Gateway
// are required; Policy must stay inside the rig repo root (relative, no ".."
// escape); each provider must be named; CPU and Memory, when set, must be k8s
// quantities; ForgejoHost, when set, must be a bare host name; ForgejoPerSeat,
// when set, needs forgejo-polecat among providers; BeadAccess, when set, is
// files; Driver, when set, is docker or kubernetes, and a
// kubernetes profile sets no CacheVolume (a Docker volume does not exist there;
// a k8s cache is a separate design), and a kubernetes profile may name a
// KubernetesCacheClaim that is a DNS-1123 name, which a docker profile may not
// (gt-jofne). The kubernetes scheduling fields are refused on a docker profile
// and checked for the pod and resources the gateway accepts. CacheLibraries
// needs a claim, gt.local/ modules and a credential-free http or https proxy,
// and a list_proxy with the same rules when one is set.
func (p SandboxProfile) Validate(name string) error {
	if p.Image == "" {
		return fmt.Errorf("sandboxes.%s.image: required", name)
	}
	if p.Policy == "" {
		return fmt.Errorf("sandboxes.%s.policy: required", name)
	}
	if !filepath.IsLocal(p.Policy) {
		return fmt.Errorf("sandboxes.%s.policy %q: want a path inside the rig repo root", name, p.Policy)
	}
	if p.Gateway == "" {
		return fmt.Errorf("sandboxes.%s.gateway: required; name the gateway the profile runs on", name)
	}
	for i, prov := range p.Providers {
		if strings.TrimSpace(prov) == "" {
			return fmt.Errorf("sandboxes.%s.providers[%d]: empty provider name", name, i)
		}
	}
	if p.CPU != "" && !sandboxCPURe.MatchString(p.CPU) {
		return fmt.Errorf("sandboxes.%s.cpu %q: want a k8s CPU quantity such as \"4\" or \"500m\"", name, p.CPU)
	}
	if p.Memory != "" && !sandboxMemoryRe.MatchString(p.Memory) {
		return fmt.Errorf("sandboxes.%s.memory %q: want a k8s memory quantity such as \"8Gi\"", name, p.Memory)
	}
	if p.ForgejoHost != "" && !ValidSandboxForgejoHost(p.ForgejoHost) {
		return fmt.Errorf("sandboxes.%s.forgejo_host %q: want a bare host name: letters, digits, dots and hyphens, with no port, IPv6 literal or URL", name, p.ForgejoHost)
	}
	if p.ForgejoPerSeat && !slices.Contains(p.Providers, forgejoPolecatProvider) {
		return fmt.Errorf("sandboxes.%s.forgejo_per_seat: requires the %s provider in providers", name, forgejoPolecatProvider)
	}
	switch p.BeadAccess {
	case "", SandboxBeadAccessFiles:
	default:
		return fmt.Errorf("sandboxes.%s.bead_access %q: want files", name, p.BeadAccess)
	}
	switch p.Driver {
	case "", SandboxDriverDocker:
		if p.KubernetesCacheClaim != "" {
			return fmt.Errorf("sandboxes.%s.kubernetes_cache_claim %q: only a kubernetes driver mounts a cache claim; remove it or set driver to kubernetes", name, p.KubernetesCacheClaim)
		}
		if p.KubernetesNamespace != "" {
			return fmt.Errorf("sandboxes.%s.kubernetes_namespace %q: only a kubernetes driver places pods in a namespace; remove it or set driver to kubernetes", name, p.KubernetesNamespace)
		}
		if field := p.kubernetesOnlyField(); field != "" {
			return fmt.Errorf("sandboxes.%s.%s: only a kubernetes driver sends pod placement and resources; remove it or set driver to kubernetes", name, field)
		}
	case SandboxDriverKubernetes:
		if p.CacheVolume != "" {
			return fmt.Errorf("sandboxes.%s.cache_volume %q: a kubernetes driver has no docker volumes; remove it", name, p.CacheVolume)
		}
		if p.KubernetesCacheClaim != "" && !validDNS1123Label(p.KubernetesCacheClaim) {
			return fmt.Errorf("sandboxes.%s.kubernetes_cache_claim %q: want a DNS-1123 name: lowercase letters, digits and hyphens, at most 63 characters, starting and ending with a letter or digit", name, p.KubernetesCacheClaim)
		}
		if p.KubernetesNamespace != "" && !validDNS1123Label(p.KubernetesNamespace) {
			return fmt.Errorf("sandboxes.%s.kubernetes_namespace %q: want a DNS-1123 name: lowercase letters, digits and hyphens, at most 63 characters, starting and ending with a letter or digit", name, p.KubernetesNamespace)
		}
		if err := p.validateKubernetes(name); err != nil {
			return err
		}
	default:
		return fmt.Errorf("sandboxes.%s.driver %q: want docker or kubernetes", name, p.Driver)
	}
	if p.CacheLibraries != nil {
		return p.validateCacheLibraries(name)
	}
	return nil
}

// cacheLibrariesModulePrefix is the prefix every seeded module path carries.
const cacheLibrariesModulePrefix = "gt.local/"

// validCacheLibrariesModule reports whether m is a clean path under the prefix
// with no whitespace and no "@" (gt-rms7ma).
func validCacheLibrariesModule(m string) bool {
	return strings.HasPrefix(m, cacheLibrariesModulePrefix) && path.Clean(m) == m &&
		!strings.ContainsFunc(m, unicode.IsSpace) && !strings.Contains(m, "@")
}

// validateCacheLibraries checks p.CacheLibraries for the profile name. The
// proxy stays out of every error so a password in it never reaches a log.
func (p SandboxProfile) validateCacheLibraries(name string) error {
	libs := p.CacheLibraries
	if p.KubernetesCacheClaim == "" {
		return fmt.Errorf("sandboxes.%s.cache_libraries: requires kubernetes_cache_claim; name the claim the libraries seed, or remove cache_libraries", name)
	}
	if len(libs.Modules) == 0 {
		return fmt.Errorf("sandboxes.%s.cache_libraries.modules: required; list at least one module under %s", name, cacheLibrariesModulePrefix)
	}
	for i, m := range libs.Modules {
		if !validCacheLibrariesModule(m) {
			return fmt.Errorf("sandboxes.%s.cache_libraries.modules[%d] %q: want a module path under %s", name, i, m, cacheLibrariesModulePrefix)
		}
	}
	for _, a := range []struct{ key, raw string }{{"proxy", libs.Proxy}, {"list_proxy", libs.ListProxy}} {
		if a.key == "list_proxy" && a.raw == "" {
			continue // an empty list_proxy lists against proxy
		}
		u, err := url.Parse(a.raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("sandboxes.%s.cache_libraries.%s: want an http or https URL", name, a.key)
		}
		if u.User != nil {
			return fmt.Errorf("sandboxes.%s.cache_libraries.%s: want a URL with no user or password; move the credential out of the profile", name, a.key)
		}
	}
	return nil
}

// validDNS1123Label reports whether name is a DNS-1123 label, the form a
// Kubernetes object name takes: lowercase letters, digits and hyphens, at most 63
// characters, starting and ending with a letter or digit.
func validDNS1123Label(name string) bool {
	return len(name) <= 63 && dns1123LabelRe.MatchString(name)
}

var dns1123LabelRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// kubernetesOnlyField names the first pod placement or resources field p
// sets, or "" when it sets none.
func (p SandboxProfile) kubernetesOnlyField() string {
	switch {
	case len(p.NodeSelector) > 0:
		return "node_selector"
	case len(p.Tolerations) > 0:
		return "tolerations"
	case p.PriorityClass != "":
		return "priority_class"
	case p.RuntimeClass != "":
		return "runtime_class"
	case p.Requests != nil && *p.Requests != (SandboxResources{}):
		return "requests"
	case p.Limits != nil && *p.Limits != (SandboxResources{}):
		return "limits"
	}
	return ""
}

// validateKubernetes checks the fields only a kubernetes profile may set:
// non-empty selector keys and values, a toleration effect and operator the
// gateway accepts, quantities that parse, and requests no larger than limits.
func (p SandboxProfile) validateKubernetes(name string) error {
	keys := make([]string, 0, len(p.NodeSelector))
	for k := range p.NodeSelector {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.TrimSpace(k) == "" {
			return fmt.Errorf("sandboxes.%s.node_selector: empty selector key", name)
		}
		if strings.TrimSpace(p.NodeSelector[k]) == "" {
			return fmt.Errorf("sandboxes.%s.node_selector[%q]: empty selector value", name, k)
		}
	}
	for i, tol := range p.Tolerations {
		// Kubernetes defaults an empty effect to every effect and an empty
		// operator to Equal, so both empty forms are valid.
		switch tol.Effect {
		case "", "NoSchedule", "PreferNoSchedule", "NoExecute":
		default:
			return fmt.Errorf("sandboxes.%s.tolerations[%d].effect %q: want NoSchedule, PreferNoSchedule or NoExecute", name, i, tol.Effect)
		}
		switch tol.Operator {
		case "", "Equal", "Exists":
		default:
			return fmt.Errorf("sandboxes.%s.tolerations[%d].operator %q: want Equal or Exists", name, i, tol.Operator)
		}
	}
	if p.Requests != nil {
		if err := p.Requests.validate(name, "requests"); err != nil {
			return err
		}
	}
	if p.Limits != nil {
		if err := p.Limits.validate(name, "limits"); err != nil {
			return err
		}
	}
	if p.Requests != nil && p.Limits != nil {
		for _, c := range []struct{ field, req, lim string }{
			{"cpu", p.Requests.CPU, p.Limits.CPU},
			{"memory", p.Requests.Memory, p.Limits.Memory},
		} {
			if c.req == "" || c.lim == "" {
				continue
			}
			req, err := sandboxQuantityValue(c.req)
			if err != nil {
				return fmt.Errorf("sandboxes.%s.requests.%s %q: %w", name, c.field, c.req, err)
			}
			lim, err := sandboxQuantityValue(c.lim)
			if err != nil {
				return fmt.Errorf("sandboxes.%s.limits.%s %q: %w", name, c.field, c.lim, err)
			}
			if req > lim {
				return fmt.Errorf("sandboxes.%s.requests.%s %q: want no more than limits.%s %q", name, c.field, c.req, c.field, c.lim)
			}
		}
	}
	return nil
}

// validate checks the quantities in r, naming the block (requests or limits)
// in the error.
func (r SandboxResources) validate(name, block string) error {
	if r.CPU != "" && !sandboxCPURe.MatchString(r.CPU) {
		return fmt.Errorf("sandboxes.%s.%s.cpu %q: want a k8s CPU quantity such as \"4\" or \"500m\"", name, block, r.CPU)
	}
	if r.Memory != "" && !sandboxMemoryRe.MatchString(r.Memory) {
		return fmt.Errorf("sandboxes.%s.%s.memory %q: want a k8s memory quantity such as \"8Gi\"", name, block, r.Memory)
	}
	return nil
}

// sandboxQuantityValue converts a quantity the CPU and memory patterns accept
// to base units: CPU cores, or memory bytes. The patterns admit only a plain
// or decimal number with one suffix, so a validated quantity parses; a value
// that does not is reported rather than compared as zero.
func sandboxQuantityValue(q string) (float64, error) {
	mult := 1.0
	for _, s := range []struct {
		suffix string
		mult   float64
	}{
		{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"Pi", 1 << 50}, {"Ei", 1 << 60},
		{"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}, {"P", 1e15}, {"E", 1e18}, {"m", 1e-3},
	} {
		if trimmed, ok := strings.CutSuffix(q, s.suffix); ok {
			q, mult = trimmed, s.mult
			break
		}
	}
	n, err := strconv.ParseFloat(q, 64)
	if err != nil {
		return 0, err
	}
	return n * mult, nil
}

// The k8s quantity shapes a profile's CPU and Memory may take: a plain or
// decimal number, then "m" for CPU or a suffix for memory: decimal "k" (lower
// case), "M".."E" or "m", or binary "Ki".."Ei" ("ki" is not a quantity).
var (
	sandboxCPURe    = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?m?$`)
	sandboxMemoryRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?(k|[KMGTPE]i|[MGTPE]|m)?$`)
	// sandboxForgejoHostRe is a bare host name: dot-separated labels of letters,
	// digits and hyphens, each starting and ending with a letter or digit. A
	// port belongs to the rig's remote URL, and an IPv6 literal has no sandbox
	// path to support it.
	sandboxForgejoHostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)
)

// ValidSandboxForgejoHost reports whether host is a bare host name a sandbox
// profile may set in forgejo_host. SandboxProfile.Validate, polecat's
// hostAuthority and session's SandboxRepoHost each call it for the host part,
// so a host that loads is one the sandbox clone URL and its git credential
// helper both accept. The port the helper also takes is not part of this rule:
// it comes from the rig's remote URL, and session checks it separately.
func ValidSandboxForgejoHost(host string) bool {
	return len(host) <= 253 && sandboxForgejoHostRe.MatchString(host)
}

// PolecatPool is the town's polecat seat map: which agents run polecats, how
// many of each, and when. See TownSettings.PolecatPool.
type PolecatPool struct {
	// LocalAgent, MaxLocal and IdleFill are retired with the local-model seat
	// (D4; the local model was retired 2026-09-27): nothing reads them. They
	// are declared so a settings file that still carries them decodes under
	// strict decoding, and kept verbatim so a rewrite does not drop operator
	// data. Delete the keys from settings/config.json by hand.
	LocalAgent json.RawMessage `json:"local_agent,omitempty"`
	MaxLocal   json.RawMessage `json:"max_local,omitempty"`
	IdleFill   json.RawMessage `json:"idle_fill,omitempty"`
	// MinSpawnGap is the minimum time between two spec-dispatcher spawns
	// (e.g. "4m").
	MinSpawnGap string `json:"min_spawn_gap,omitempty"`
	// MaxTotal caps live polecats across every seat, where a seat's cap bounds
	// one agent alone. Absent (or 0) is the town's silence: no total cap. Two
	// agents each inside their own cap then exceed what the town wants (5 live
	// where 3 was meant), which is what this key bounds.
	MaxTotal *int `json:"max_total,omitempty"`
	// CPUs is the CPU count of the sandbox the pool's seats share (the gt-sbx
	// VM, measured with `colima list`), one input to seatGoParallelism's
	// sizing rule; Validate refuses a written value below 1 (gt-3ueid).
	CPUs *int `json:"cpus,omitempty"`
	// Seats is the seat map: agent name -> cap, window, names (gt-mukgk).
	Seats map[string]SeatConfig `json:"seats,omitempty"`
	// Timezone is the IANA zone the seats' closed windows are read in.
	Timezone string `json:"timezone,omitempty"`

	// The keys below are the spec dispatcher's dispatch policy
	// (internal/cmd/spec.go), read from here so a policy change is one edit in
	// the file its neighbors live in (gt-y3pgh.12). They were the seat-refill
	// plugin's keys before the plugin was deleted (gt-4k3fj.8.8), which is why
	// the defaults and the DefaultSeatRefill* names keep the old spelling: a
	// settings file written then still reads the same now. Absent means the
	// DefaultSeatRefill* value.
	//
	// MaxPriority is the ceiling on a candidate's priority number, for the
	// dispatcher's intake and for the daemon's idle-seat check: a bead numbered
	// higher is left for the operator. Default 2 (P0-P2).
	MaxPriority *int `json:"max_priority,omitempty"`
	// TopCandidates is how many candidate beads a nudge names. Retired with
	// the seat-refill plugin's nudge mode: nothing reads it, and it is kept,
	// validated, so a settings file that still carries it decodes.
	TopCandidates *int `json:"top_candidates,omitempty"`
	// EmptySeconds is how long a seat must sit empty with work ready before a
	// nudge fires. Retired with the plugin's nudge mode.
	EmptySeconds *int `json:"empty_seconds,omitempty"`
	// NudgeSeconds is the shortest gap between two nudges about one empty
	// episode. Retired with the plugin's nudge mode.
	NudgeSeconds *int `json:"nudge_seconds,omitempty"`
	// DispatchEmptySeconds delayed a direct sling until the seat had been
	// empty this long. Retired with the plugin: the dispatcher fills a free
	// seat at once.
	DispatchEmptySeconds *int `json:"dispatch_empty_seconds,omitempty"`
	// Mode is how an empty seat was filled: "sling" dispatched the bead
	// directly, "nudge" asked the retired planner instead. Retired with the
	// plugin: the dispatcher always slings, and the planner it could have
	// asked is gone (gt-4k3fj.7). Kept, validated, so an old settings file
	// decodes.
	Mode string `json:"mode,omitempty"`
	// ShapeGate is what the dispatcher does with a candidate's shape lint
	// (`gt spec lint`, gt-mmsr2) before it slings it: "off" runs no lint;
	// "warn" holds a refused bead with one SHAPE comment and no label, and
	// holds a bead that needs planning under needs-planning; "refuse" holds
	// a refused bead and labels it needs-shape (gt-cq5gb). A bead labeled
	// spec-shape-waived is slung under any gate. Default
	// "warn": a day of data before the overseer flips it to refuse.
	ShapeGate string `json:"shape_gate,omitempty"`
}

// Defaults for PolecatPool's dispatch policy keys. Each equals the value the
// seat-refill plugin dispatched on before the keys existed — the plugin's
// deletion did not move a default (gt-4k3fj.8.8) — except ShapeGate, which is
// the warn-only first step of the shape gate (gt-cq5gb).
const (
	DefaultSeatRefillMaxPriority          = 2
	DefaultSeatRefillTopCandidates        = 3
	DefaultSeatRefillEmptySeconds         = 300
	DefaultSeatRefillNudgeSeconds         = 900
	DefaultSeatRefillDispatchEmptySeconds = 0
	DefaultSeatRefillMode                 = "sling"
	DefaultSeatRefillShapeGate            = "warn"
)

// intOr returns *v, or def when v is nil.
func intOr(v *int, def int) int {
	if v == nil {
		return def
	}
	return *v
}

// GetMaxPriority returns the dispatch ceiling, or its default.
func (p *PolecatPool) GetMaxPriority() int {
	if p == nil {
		return DefaultSeatRefillMaxPriority
	}
	return intOr(p.MaxPriority, DefaultSeatRefillMaxPriority)
}

// GetTopCandidates returns how many candidates a nudge names, or its default.
func (p *PolecatPool) GetTopCandidates() int {
	if p == nil {
		return DefaultSeatRefillTopCandidates
	}
	return intOr(p.TopCandidates, DefaultSeatRefillTopCandidates)
}

// GetEmptySeconds returns the empty-for threshold, or its default.
func (p *PolecatPool) GetEmptySeconds() int {
	if p == nil {
		return DefaultSeatRefillEmptySeconds
	}
	return intOr(p.EmptySeconds, DefaultSeatRefillEmptySeconds)
}

// GetNudgeSeconds returns the repeat cap between nudges, or its default.
func (p *PolecatPool) GetNudgeSeconds() int {
	if p == nil {
		return DefaultSeatRefillNudgeSeconds
	}
	return intOr(p.NudgeSeconds, DefaultSeatRefillNudgeSeconds)
}

// GetDispatchEmptySeconds returns the delay before a direct sling, or its
// default.
func (p *PolecatPool) GetDispatchEmptySeconds() int {
	if p == nil {
		return DefaultSeatRefillDispatchEmptySeconds
	}
	return intOr(p.DispatchEmptySeconds, DefaultSeatRefillDispatchEmptySeconds)
}

// GetMaxTotal returns the cap on live polecats across every seat, or 0 for a
// town with no total cap: an absent max_total is the town's silence rather than
// a cap of zero, and a written 0 says the same thing, so every reader tests the
// value above zero.
func (p *PolecatPool) GetMaxTotal() int {
	if p == nil {
		return 0
	}
	return intOr(p.MaxTotal, 0)
}

// GetCPUs returns the sandbox CPU count the pool's seats share, or 0 when the
// town does not say.
func (p *PolecatPool) GetCPUs() int {
	if p == nil {
		return 0
	}
	return intOr(p.CPUs, 0)
}

// SeatTotal returns the pool's total seat capacity, the divisor
// seatGoParallelism shares the CPUs over: the sum of its seats' caps.
func (p *PolecatPool) SeatTotal() int {
	if p == nil {
		return 0
	}
	total := 0
	for _, s := range p.Seats {
		total += s.Cap
	}
	return total
}

// GetMode returns how an empty seat is filled, or its default.
func (p *PolecatPool) GetMode() string {
	if p == nil || p.Mode == "" {
		return DefaultSeatRefillMode
	}
	return p.Mode
}

// GetShapeGate returns what the plugin does with a candidate's shape lint, or
// its default.
func (p *PolecatPool) GetShapeGate() string {
	if p == nil || p.ShapeGate == "" {
		return DefaultSeatRefillShapeGate
	}
	return p.ShapeGate
}

// Validate reports the dispatch policy values the dispatcher cannot act on: a
// count below zero, a cpus below 1, a nudge naming no candidates, a mode
// outside sling|nudge, or a shape gate outside off|warn|refuse. gt config set
// refuses a value it rejects, and the config kernel checks the same method at
// load, so a hand-edited settings/config.json stops the daemon instead of
// dispatching on a value the dispatcher would silently ignore.
func (p *PolecatPool) Validate() error {
	if p == nil {
		return nil
	}
	var errs []error
	for _, k := range []struct {
		key string
		v   *int
	}{
		{"max_priority", p.MaxPriority},
		{"empty_seconds", p.EmptySeconds},
		{"nudge_seconds", p.NudgeSeconds},
		{"dispatch_empty_seconds", p.DispatchEmptySeconds},
		{"max_total", p.MaxTotal},
	} {
		if k.v != nil && *k.v < 0 {
			errs = append(errs, fmt.Errorf("polecat_pool.%s = %d: must be >= 0", k.key, *k.v))
		}
	}
	if p.CPUs != nil && *p.CPUs < 1 {
		errs = append(errs, fmt.Errorf("polecat_pool.cpus = %d: must be >= 1", *p.CPUs))
	}
	seatAgents := make([]string, 0, len(p.Seats))
	for agent := range p.Seats {
		seatAgents = append(seatAgents, agent)
	}
	sort.Strings(seatAgents)
	for _, agent := range seatAgents {
		if c := p.Seats[agent].Cap; c < 0 {
			errs = append(errs, fmt.Errorf("polecat_pool.seats.%s.cap = %d: must be >= 0", agent, c))
		}
	}
	if p.MinSpawnGap != "" {
		if d, err := time.ParseDuration(p.MinSpawnGap); err != nil || d < 0 {
			errs = append(errs, fmt.Errorf("polecat_pool.min_spawn_gap = %q: must be a non-negative duration such as 90s or 4m", p.MinSpawnGap))
		}
	}
	if p.TopCandidates != nil && *p.TopCandidates < 1 {
		errs = append(errs, fmt.Errorf("polecat_pool.top_candidates = %d: must be >= 1", *p.TopCandidates))
	}
	switch p.GetMode() {
	case "sling", "nudge":
	default:
		errs = append(errs, fmt.Errorf("polecat_pool.mode = %q: must be sling or nudge", p.Mode))
	}
	switch p.GetShapeGate() {
	case "off", "warn", "refuse":
	default:
		errs = append(errs, fmt.Errorf("polecat_pool.shape_gate = %q: must be off, warn or refuse", p.ShapeGate))
	}
	return errors.Join(errs...)
}

// MinSpawnGapD returns the parsed MinSpawnGap, or zero when unset/invalid.
func (p *PolecatPool) MinSpawnGapD() time.Duration {
	if p == nil || p.MinSpawnGap == "" {
		return 0
	}
	d, err := time.ParseDuration(p.MinSpawnGap)
	if err != nil || d < 0 {
		return 0
	}
	return d
}
