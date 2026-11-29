// Package config provides configuration loading and environment variable management.
package config

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/steveyegge/gastown/internal/constants"
)

// EnvAgent names the coding agent a session runs. It is written to the tmux
// session table at spawn so liveness checks read the right process names.
const EnvAgent = "GT_AGENT"

// EnvAgentOverride marks a session whose EnvAgent came from an explicit
// --agent override rather than from role_agents resolution. A handoff
// re-resolves the role's agent from live role_agents config, but an explicit
// override is not a snapshot of that config and must survive (gt-di8p).
const EnvAgentOverride = "GT_AGENT_OVERRIDE"

// seatGOFLAGSDefaultParallelism is the -p a polecat session's go commands
// plan for when the pool it shares is not sized. Without a cap each seat's
// `go test` plans for every core on the host, so a few seats plus the landing
// gate oversubscribe it: measured 2026-10-03 16:48-19:48, two to four
// concurrent runs took 8-17 cores at load 25-43, and the gate went from about
// 30s to 5m02s at load 45-55 (gt-v4r0x). Eight packages leaves the gate its
// share (gt-5lyns).
const seatGOFLAGSDefaultParallelism = 8

// seatGoParallelism is the one place the seat sizing rule is written: cpus
// shared among seats, clamped to [2, 8], and the default when either number is
// absent or not positive. Six seats on a 12-CPU sandbox plan 2 packages each
// instead of 8, so a burst of compiles fits the CPUs there are (gt-3ueid).
// SeatCPUs and SeatCount exist to carry its two inputs here.
func seatGoParallelism(cpus, seats int) int {
	if cpus <= 0 || seats <= 0 {
		return seatGOFLAGSDefaultParallelism
	}
	return min(max(cpus/seats, 2), seatGOFLAGSDefaultParallelism)
}

// seatEnvGOFLAGS caps a polecat seat's go parallelism in current, the
// operator's GOFLAGS for this spawn, at parallelism (seatGoParallelism's
// result). seatFlags, the seat's own go_flags, are appended after current and
// before the cap, so an operator -p still wins over the computed cap. A value
// that already names -p is returned unchanged; any other value keeps its
// flags and gains the cap.
func seatEnvGOFLAGS(current, seatFlags string, parallelism int) string {
	capFlag := "-p=" + strconv.Itoa(parallelism)
	current = strings.TrimSpace(current)
	if f := strings.TrimSpace(seatFlags); f != "" {
		if current == "" {
			current = f
		} else {
			current += " " + f
		}
	}
	if current == "" {
		return capFlag
	}
	for _, f := range strings.Fields(current) {
		if f == "-p" || strings.HasPrefix(f, "-p=") {
			return current
		}
	}
	return current + " " + capFlag
}

// SeatLocalDomain is the domain of a seat's own author address.
const SeatLocalDomain = "gastown.local"

// SeatLocalEmail returns a seat's own author address, <name>@gastown.local, for
// the seat's bare agent name, and "" for an empty name so an empty name never
// becomes "@gastown.local". git.SeatLocalEmail and the seat's spawn environment
// both build the address here, so the format has one source.
func SeatLocalEmail(name string) string {
	if name == "" {
		return ""
	}
	return name + "@" + SeatLocalDomain
}

// GitIdentityEnv returns the git identity variables a seat is spawned with: the
// bare agent name as author and committer name, and the seat's own address as
// author and committer email. git reads these from the environment, so no git
// config is written, and a polecat worktree (a linked worktree of the shared rig
// repository) cannot overwrite another seat's identity. An empty name sets
// GIT_AUTHOR_NAME alone, as the spawn has always done.
func GitIdentityEnv(name string) map[string]string {
	env := map[string]string{"GIT_AUTHOR_NAME": name}
	if email := SeatLocalEmail(name); email != "" {
		env["GIT_AUTHOR_EMAIL"] = email
		env["GIT_COMMITTER_NAME"] = name
		env["GIT_COMMITTER_EMAIL"] = email
	}
	return env
}

// IdentityEnvVars are agent identity env vars that must not leak across
// process or session boundaries. Used by daemon sanitization (clearing
// inherited vars), tmux global cleanup, and prime session env repair.
// See GH#3006.
var IdentityEnvVars = []string{
	"GT_ROLE", "GT_RIG", "GT_CREW", "GT_POLECAT", "GT_DOG_NAME",
	"GT_SESSION", EnvAgent, EnvAgentOverride, "BD_ACTOR", "GIT_AUTHOR_NAME", "BEADS_AGENT_NAME",
	"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL",
}

var bdTargetSelectorEnvVars = []string{
	"BEADS_DIR",
	"BEADS_DB",
	"BD_DB",
	"BEADS_SHARED_SERVER_DIR",
	"BEADS_DOLT_DATA_DIR",
	"BEADS_DOLT_DATABASE",
	"BEADS_DOLT_SERVER_DATABASE",
	"BEADS_DOLT_HOST",
	"BEADS_DOLT_SHARED_SERVER",
	"BEADS_DOLT_SERVER_MODE",
	"BEADS_DOLT_SERVER_SOCKET",
	"GT_DOLT_DATA",
}

// AgentEnvConfig specifies the configuration for generating agent environment variables.
// This is the single source of truth for all agent environment configuration.
type AgentEnvConfig struct {
	// Role is the agent role: deacon, witness, refinery, crew, polecat, dog
	Role string

	// Rig is the rig name (empty for town-level agents like deacon)
	Rig string

	// AgentName is the specific agent name (empty for singletons like witness/refinery)
	// For polecats, this is the polecat name. For crew, this is the crew member name.
	AgentName string

	// TownRoot is the root of the Gas Town workspace.
	// Sets GT_TOWN_ROOT (and the GT_ROOT alias bd still reads).
	TownRoot string

	// RuntimeConfigDir is the optional CLAUDE_CONFIG_DIR path
	RuntimeConfigDir string

	// SessionIDEnv is the environment variable name that holds the session ID.
	// Sets GT_SESSION_ID_ENV so the runtime knows where to find the session ID.
	SessionIDEnv string

	// EnvOverride is applied to the startup environment last, after the
	// agent preset's env: a non-empty value replaces the key, an empty value
	// drops it. A session backend that hosts the agent elsewhere (an
	// OpenShell sandbox) uses it to point GT_TOWN_ROOT and friends at the
	// sandbox's paths and to drop host-only ones. Nil for host sessions.
	EnvOverride map[string]string

	// OmitSecretPrefix leaves out the shell prefix that reads file-backed
	// secrets (settings/daemon.env) into the agent's environment. A sandbox
	// has no such file and gets its credentials from its provider instead.
	OmitSecretPrefix bool

	// Agent is the agent override (e.g., "claude-haiku").
	// If set, GT_AGENT is written to the tmux session table via SetEnvironment
	// so that IsAgentAliveChecked and waitForPolecatReady can read it via GetEnvironment.
	// Without this, GetEnvironment returns empty (tmux show-environment reads the
	// session table, not the process env set via exec env in the startup command).
	Agent string

	// SessionName is the tmux session name for this agent (e.g., "gt-crew-max").
	// Set as the GT_SESSION env var.
	SessionName string

	// AgentGOFLAGS is the GOFLAGS the resolved agent's own env block sets
	// (settings/config.json agents.<name>.env), empty when it sets none. A
	// value here is the operator's say for this seat and replaces the spawning
	// environment's GOFLAGS: the startup command applies the agent's env, but a
	// session backend's EnvOverride is applied after it, so a cap computed
	// without this value would silently replace the agent's own -p.
	AgentGOFLAGS string

	// SeatGoFlags is the polecat's seat config's extra go flags
	// (polecat_pool.seats.<agent>.go_flags), already validated by Seats or
	// SeatGoFlags. They follow the agent/operator value and the -p cap is
	// computed after them, so an operator -p still wins (gt-gg9hv.42).
	SeatGoFlags string

	// SeatCPUs and SeatCount are the sandbox pool a polecat seat shares: its
	// CPU count (polecat_pool.cpus) and its seat total. seatGoParallelism
	// sizes the seat's -p from them, and a town that sets neither reads as it
	// always did (gt-3ueid).
	SeatCPUs  int
	SeatCount int

	// Getenv reads the environment the agent's variables are resolved from
	// (Dolt endpoint, cost tier, passthrough credentials). Nil
	// reads the process environment.
	Getenv func(string) string
}

// getenv returns cfg.Getenv, or os.Getenv when it is nil.
func (cfg AgentEnvConfig) getenv() func(string) string {
	if cfg.Getenv != nil {
		return cfg.Getenv
	}
	return os.Getenv
}

// AgentEnv returns all environment variables for an agent based on the config.
// This is the single source of truth for agent environment variables.
func AgentEnv(cfg AgentEnvConfig) map[string]string {
	getenv := cfg.getenv()
	env := make(map[string]string)

	// Set role-specific variables
	// GT_ROLE is set in compound format (e.g., "beads/crew/jane") so that
	// beads can parse it without knowing about Gas Town role types.
	switch cfg.Role {
	case constants.RolePolecat:
		env["GT_ROLE"] = fmt.Sprintf("%s/polecats/%s", cfg.Rig, cfg.AgentName)
		env["GT_RIG"] = cfg.Rig
		env["GT_POLECAT"] = cfg.AgentName
		env["BD_ACTOR"] = fmt.Sprintf("%s/polecats/%s", cfg.Rig, cfg.AgentName)
		maps.Copy(env, GitIdentityEnv(cfg.AgentName))
		// Disable Dolt auto-commit for polecats. With branch-per-polecat,
		// individual commits are pointless — all changes merge at gt done time
		// via DOLT_MERGE. Without this, concurrent polecats cause manifest
		// contention leading to Dolt read-only mode (gt-5cc2p).
		env["BD_DOLT_AUTO_COMMIT"] = "off"
		// Give this seat's go commands a share of the host (gt-5lyns). The
		// operator's GOFLAGS survives and one that already caps -p is left
		// alone: the agent env's value when it sets one, else the spawning
		// environment's.
		operatorGOFLAGS := getenv("GOFLAGS")
		if strings.TrimSpace(cfg.AgentGOFLAGS) != "" {
			operatorGOFLAGS = cfg.AgentGOFLAGS
		}
		env["GOFLAGS"] = seatEnvGOFLAGS(operatorGOFLAGS, cfg.SeatGoFlags, seatGoParallelism(cfg.SeatCPUs, cfg.SeatCount))

	case constants.RoleCrew:
		env["GT_ROLE"] = fmt.Sprintf("%s/crew/%s", cfg.Rig, cfg.AgentName)
		env["GT_RIG"] = cfg.Rig
		env["GT_CREW"] = cfg.AgentName
		env["BD_ACTOR"] = fmt.Sprintf("%s/crew/%s", cfg.Rig, cfg.AgentName)
		maps.Copy(env, GitIdentityEnv(cfg.AgentName))

	}

	// Only set the town root if provided
	// Empty values would override tmux session environment
	if cfg.TownRoot != "" {
		env["GT_TOWN_ROOT"] = cfg.TownRoot
		// GT_ROOT is the alias bd reads for orchestrator detection and
		// town-level formulas; it retires when bd reads GT_TOWN_ROOT (gt-syhch).
		env["GT_ROOT"] = cfg.TownRoot
		// Prevent git from walking up to umbrella repo when running in rig worktrees.
		// This stops accidental commits to the umbrella when running git commands from
		// intermediate directories (e.g., polecats/) that don't have their own .git.
		env["GIT_CEILING_DIRECTORIES"] = cfg.TownRoot
	}

	// Set BEADS_AGENT_NAME for polecat/crew (uses same format as BD_ACTOR)
	if cfg.Role == constants.RolePolecat || cfg.Role == constants.RoleCrew {
		env["BEADS_AGENT_NAME"] = fmt.Sprintf("%s/%s", cfg.Rig, cfg.AgentName)
	}

	// Add optional runtime config directory
	if cfg.RuntimeConfigDir != "" {
		env["CLAUDE_CONFIG_DIR"] = cfg.RuntimeConfigDir
	}

	// Add session ID env var name if provided
	if cfg.SessionIDEnv != "" {
		env["GT_SESSION_ID_ENV"] = cfg.SessionIDEnv
	}

	// Set GT_SESSION when a session name is provided, so gt commands and
	// cost reports can correlate activity to a specific tmux session.
	if cfg.SessionName != "" {
		env["GT_SESSION"] = cfg.SessionName
	}

	// Set GT_AGENT when an agent override is in use.
	// This makes the override visible via tmux show-environment so that
	// IsAgentAliveChecked and waitForPolecatReady use the correct process names.
	// EnvAgentOverride records that the pin came from --agent rather than from
	// role_agents resolution, so a handoff can tell a deliberate override from
	// a stale snapshot of config it is free to re-resolve (gt-di8p).
	if cfg.Agent != "" {
		env[EnvAgent] = cfg.Agent
		env[EnvAgentOverride] = "1"
	}

	// Disable bd's per-repo JSONL auto-backup for all Gas Town agents.
	// bd auto-enables backup when a git remote exists, then force-adds
	// .beads/backup/ files (bypassing .gitignore) and commits/pushes them
	// to the project repo. In Gas Town, Dolt is the persistent data store
	// and the daemon provides centralized backups (the nightly Dolt backup
	// in scheduled_maintenance, jsonl_git_backup), making per-repo backup redundant and harmful —
	// it pollutes rig git history on both main and feature branches.
	// See: https://github.com/steveyegge/beads/issues/2241
	env["BD_BACKUP_ENABLED"] = "false"

	// Clear NODE_OPTIONS to prevent debugger flags (e.g., --inspect from VSCode)
	// from being inherited through tmux into Claude's Node.js runtime.
	// This is the PRIMARY guard: setting it here (the single source of truth
	// for agent env) protects all AgentEnv-based paths automatically — tmux
	// SetEnvironment, EnvForExecCommand, PrependEnv. SanitizeAgentEnv provides
	// a SUPPLEMENTAL guard for non-AgentEnv paths (lifecycle default, handoff).
	// In BuildStartupCommand, rc.Env is merged after AgentEnv and can override
	// this empty value with intentional settings like --max-old-space-size.
	env["NODE_OPTIONS"] = ""

	// Resolve effort level from per-role config (role_effort in town/rig settings,
	// or cost-tier presets). Falls back to "high" when no config exists.
	// The CLAUDE_CODE_EFFORT_LEVEL env var is deprecated — effort is now configured
	// per-role through config, matching the pattern used for model selection.
	rigPath := ""
	if cfg.Rig != "" && cfg.TownRoot != "" {
		rigPath = filepath.Join(cfg.TownRoot, cfg.Rig)
	}
	effort := ResolveRoleEffort(cfg.Role, cfg.TownRoot, rigPath)
	if effort == "" {
		effort = "high"
	}
	env["CLAUDE_CODE_EFFORT_LEVEL"] = effort

	// Clear CLAUDECODE to prevent nested session detection in Claude Code v2.x.
	// When gt sling is invoked from within a Claude Code session, CLAUDECODE=1
	// leaks through tmux's global environment into new polecat sessions, causing
	// Claude Code to refuse to start with a "nested sessions" error.
	// See: https://github.com/steveyegge/gastown/issues/1666
	env["CLAUDECODE"] = ""

	clearBDTargetSelectorEnv(env)

	// Inject Dolt server endpoint so agents' direct bd invocations connect to
	// gt's central server instead of auto-starting rogue per-rig servers.
	// BEADS_DOLT_* values are output aliases only; they are never authoritative.
	// The endpoint comes from the town's config only (gt-y3pgh.3).
	for k, v := range ConfiguredDoltEnv(cfg.TownRoot) {
		env[k] = v
	}
	// Suppress bd's Dolt auto-start for all Gas Town agents (GH#2930).
	// Gas Town manages its own Dolt server (gt dolt start/stop). When the
	// server is momentarily unreachable (restart, journal hiccup), bd's
	// auto-start tries to launch a shadow server in the agent's .beads/dolt/
	// directory — which conflicts with the real server on the same port and
	// triggers an escalation flood loop. Dogs are especially affected because
	// their kennel's .beads/ has no explicit dolt_server_port in metadata.json.
	if cfg.TownRoot != "" {
		env["BEADS_DOLT_AUTO_START"] = "0"
	}

	for k, v := range ProviderPassthroughEnv(getenv) {
		env[k] = v
	}

	return env
}

// providerPassthroughEnvVars are the provider settings forwarded from the
// spawning process. Only variables listed here are forwarded; all others are
// blocked for isolation. None of them holds a credential: a forwarded value
// lands in tmux new-session -e and the exec env of the startup command, which
// ps and tmux's pane_start_command show (G3-18).
var providerPassthroughEnvVars = []string{
	// ANTHROPIC_BASE_URL intentionally excluded — agents that need a custom
	// base URL (MiniMax, Groq, etc.) get it from their agent config's Env
	// block, not from the parent process. Passthrough caused cross-provider
	// contamination: a MiniMax deacon's base URL leaked into Claude polecats.

	// Model selection
	"ANTHROPIC_MODEL",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL",
	"ANTHROPIC_DEFAULT_SONNET_MODEL",
	"ANTHROPIC_DEFAULT_OPUS_MODEL",
	"CLAUDE_CODE_SUBAGENT_MODEL",

	// AWS Bedrock
	"CLAUDE_CODE_USE_BEDROCK",
	"CLAUDE_CODE_SKIP_BEDROCK_AUTH",
	"AWS_REGION",
	"AWS_PROFILE",
	"ANTHROPIC_SMALL_FAST_MODEL_AWS_REGION",

	// Microsoft Foundry
	"CLAUDE_CODE_USE_FOUNDRY",
	"CLAUDE_CODE_SKIP_FOUNDRY_AUTH",
	"ANTHROPIC_FOUNDRY_BASE_URL",
	"ANTHROPIC_FOUNDRY_RESOURCE",

	// Google Vertex AI
	"CLAUDE_CODE_USE_VERTEX",
	"CLAUDE_CODE_SKIP_VERTEX_AUTH",
	"GOOGLE_APPLICATION_CREDENTIALS", // a file path, not the key
	"GOOGLE_CLOUD_PROJECT",
	"VERTEX_PROJECT",
	"VERTEX_LOCATION",
	"VERTEX_REGION_CLAUDE_3_5_HAIKU",
	"VERTEX_REGION_CLAUDE_3_7_SONNET",
	"VERTEX_REGION_CLAUDE_4_0_OPUS",
	"VERTEX_REGION_CLAUDE_4_0_SONNET",
	"VERTEX_REGION_CLAUDE_4_1_OPUS",

	// Proxy / network (a URL carrying user:password@ is not forwarded)
	"HTTP_PROXY",
	"HTTPS_PROXY",
	"NO_PROXY",

	// mTLS (file paths; the key's passphrase is not forwarded)
	"CLAUDE_CODE_CLIENT_CERT",
	"CLAUDE_CODE_CLIENT_KEY",
}

// unforwardedCredentialEnvVars were forwarded from the spawning process until
// gt-y3pgh.10 and no longer are: their values are credentials, and a
// forwarded value reaches argv. Nothing in the town relies on them (agents
// that need a token name it as a ${VAR} reference to settings/daemon.env,
// which the startup command reads when it runs). A session still sees them
// when the tmux server's own environment carries them.
var unforwardedCredentialEnvVars = []string{
	"ANTHROPIC_API_KEY",
	"ANTHROPIC_AUTH_TOKEN",
	"ANTHROPIC_CUSTOM_HEADERS",
	"AWS_ACCESS_KEY_ID",
	"AWS_SECRET_ACCESS_KEY",
	"AWS_SESSION_TOKEN",
	"AWS_BEARER_TOKEN_BEDROCK",
	"ANTHROPIC_FOUNDRY_API_KEY",
	"CLAUDE_CODE_CLIENT_KEY_PASSPHRASE",

	// A setup-token subscription credential (gt-l0k3s), reached by agents as a
	// ${VAR} reference to settings/daemon.env like the others above.
	"CLAUDE_CODE_OAUTH_TOKEN",

	// The Forgejo site-admin broker token and the ring signing key match the
	// GT_ prefix that forwarding keeps, so they are named here to refuse them.
	// Each is a credential and must not cross into a wrapped tool's container
	// environment.
	"GT_AUTH_FORGEJO_TOKEN",
	"GT_RING_KEY",

	// GT_DOLT_PASSWORD is deliberately not listed: the container's gt reaches
	// the host Dolt with it, so it must cross. CLAUDE_CODE_CLIENT_KEY is not
	// listed either: its value is a path to the mTLS client key file, which the
	// spawn passthrough carries on purpose. The wrapper adds no mount for that
	// file: it mounts the town root and the derived hm config and nothing else,
	// so the path reaches a file in the container only when the key sits under
	// the town root.
}

// UnforwardedCredentialEnvVars names the credentials no spawn path takes from
// the spawning process (gt-y3pgh.10).
func UnforwardedCredentialEnvVars() []string {
	return append([]string(nil), unforwardedCredentialEnvVars...)
}

// ProviderPassthroughEnv is the provider settings getenv sets that a spawned
// agent inherits from the spawning process. It never holds a credential, so
// every spawn path (tmux -e, the startup command's exec env, handoff's
// respawn command) may carry its values on a command line.
func ProviderPassthroughEnv(getenv func(string) string) map[string]string {
	env := make(map[string]string)
	for _, key := range providerPassthroughEnvVars {
		val := getenv(key)
		if val == "" || (strings.HasSuffix(key, "_PROXY") && strings.Contains(val, "@")) {
			continue
		}
		env[key] = val
	}
	return env
}

func clearBDTargetSelectorEnv(env map[string]string) {
	for _, key := range bdTargetSelectorEnvVars {
		env[key] = ""
	}
}

// ResolveDoltEndpoint is the one resolver for the town's Dolt server endpoint
// (gt-y3pgh.3). The endpoint comes from durable config, in this order:
//
//  1. mayor/town.json "dolt" (written by gt install and gt config set dolt.port)
//  2. .dolt-data/config.yaml listener, for a town whose town.json predates
//     the field (gt dolt start writes that file from this resolver)
//
// Its one environment read is the container-mode flag, and it says which
// process is asking rather than where the server is: a daemon the compose file
// started takes the town's dolt.container_host where the Mac takes dolt.host,
// both from that same town.json (gt-qpeei.17).
//
// ok is false when neither names a port: the town has no endpoint, and the
// caller must not guess one (no fallback to DefaultPort).
func ResolveDoltEndpoint(townRoot string) (DoltEndpoint, bool) {
	return ResolveDoltEndpointFor(townRoot, InContainerMode())
}

// ResolveDoltEndpointFor is ResolveDoltEndpoint for a process known to be in
// container mode or not; ResolveDoltEndpoint passes InContainerMode. A
// container host substitutes for dolt.host in the town.json branch only, since
// the config.yaml fallback names one listener for every process (gt-qpeei.17).
func ResolveDoltEndpointFor(townRoot string, inContainer bool) (DoltEndpoint, bool) {
	if townRoot == "" {
		return DoltEndpoint{}, false
	}
	if town, err := LoadTownConfig(filepath.Join(townRoot, "mayor", "town.json")); err == nil && town.Dolt != nil {
		host := strings.TrimSpace(town.Dolt.Host)
		// The Mac binds the server to its loopback and names it dolt.host; the
		// container reaches the same server as container_host (gt-qpeei.17).
		if containerHost := strings.TrimSpace(town.Dolt.ContainerHost); containerHost != "" && inContainer {
			host = containerHost
		}
		return DoltEndpoint{Host: host, Port: town.Dolt.Port, ExternalContainer: town.Dolt.ExternalContainer}, true
	}
	data, err := os.ReadFile(filepath.Join(townRoot, ".dolt-data", "config.yaml")) //nolint:gosec // G304: managed file under the town root
	if err != nil {
		return DoltEndpoint{}, false
	}
	port := parsePortFromConfigYAML(data)
	if port <= 0 {
		return DoltEndpoint{}, false
	}
	return DoltEndpoint{Host: parseHostFromConfigYAML(data), Port: port}, true
}

// InContainerMode reports whether this process is the daemon the rendered
// compose file starts, which is the one environment read on the Dolt endpoint
// path: it names the mode, never the endpoint (gt-qpeei.17).
func InContainerMode() bool {
	return inContainerMode(os.Getenv)
}

// inContainerMode is InContainerMode with the environment read through
// getenv, so the mode predicate is testable without touching the process
// environment.
func inContainerMode(getenv func(string) string) bool {
	return getenv(ContainerModeEnv) == SupervisorContainer
}

// ResolveDoltPort is ResolveDoltEndpoint's port, or 0 when the town has no
// endpoint.
func ResolveDoltPort(townRoot string) int {
	ep, _ := ResolveDoltEndpoint(townRoot)
	return ep.Port
}

// ResolveDoltHost is ResolveDoltEndpoint's host, or "" (the local machine).
func ResolveDoltHost(townRoot string) string {
	ep, _ := ResolveDoltEndpoint(townRoot)
	return ep.Host
}

// NormalizeConfiguredDoltEnv replaces the Dolt endpoint variables in base
// with the town's endpoint. When the town has no endpoint base is returned
// unchanged.
func NormalizeConfiguredDoltEnv(base []string, townRoot string) []string {
	return normalizeConfiguredDoltEnvFor(base, townRoot, InContainerMode())
}

// normalizeConfiguredDoltEnvFor is NormalizeConfiguredDoltEnv for a daemon of
// one mode.
func normalizeConfiguredDoltEnvFor(base []string, townRoot string, inContainer bool) []string {
	ep, ok := ResolveDoltEndpointFor(townRoot, inContainer)
	if !ok {
		return base
	}
	base = stripDoltEndpointEnv(base)
	for _, key := range DoltEndpointEnvKeys {
		if v := doltEndpointEnvValue(ep, key); v != "" {
			base = append(base, key+"="+v)
		}
	}
	return base
}

// DoltEndpointEnvKeys are the environment variables gt exports to name the
// Dolt endpoint for the bd it starts. gt itself never reads them. A startup
// boundary unsets every listed key before exporting ConfiguredDoltEnv, which
// fills each from the town's endpoint, so the list names endpoint variables
// only: BD_GATEWAY_URL and BD_GATEWAY_TOKEN_FILE are deliberately absent,
// because listed they would be unset and then re-exported as the endpoint's
// port, or dropped when the town has no endpoint. The gateway variables reach
// the child through the inherited environment, which gt-wrap reads in forwarder
// mode (gt-lvkfjf). GT_DOLT_HOST and GT_DOLT_PORT are not exported: nothing
// reads them (gt-y3pgh.9).
var DoltEndpointEnvKeys = []string{"BEADS_DOLT_SERVER_HOST", "BEADS_DOLT_SERVER_PORT", "BEADS_DOLT_PORT"}

// ConfiguredDoltEnv returns the Dolt endpoint variables a startup boundary
// (gt up, the daemon) exports to the children it spawns, from the town's
// endpoint. It is empty when the town has no endpoint.
func ConfiguredDoltEnv(townRoot string) map[string]string {
	return configuredDoltEnvFor(townRoot, InContainerMode())
}

// configuredDoltEnvFor is ConfiguredDoltEnv for a daemon of one mode.
func configuredDoltEnvFor(townRoot string, inContainer bool) map[string]string {
	env := make(map[string]string)
	ep, ok := ResolveDoltEndpointFor(townRoot, inContainer)
	if !ok {
		return env
	}
	for _, key := range DoltEndpointEnvKeys {
		if v := doltEndpointEnvValue(ep, key); v != "" {
			env[key] = v
		}
	}
	return env
}

func doltEndpointEnvValue(ep DoltEndpoint, key string) string {
	switch key {
	case "BEADS_DOLT_SERVER_HOST":
		return ep.Host
	default:
		return strconv.Itoa(ep.Port)
	}
}

func stripDoltEndpointEnv(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if ok && isDoltEndpointEnvKey(key) {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

func isDoltEndpointEnvKey(key string) bool {
	for _, want := range DoltEndpointEnvKeys {
		if runtime.GOOS == "windows" {
			if strings.EqualFold(key, want) {
				return true
			}
			continue
		}
		if key == want {
			return true
		}
	}
	return false
}

// parsePortFromConfigYAML extracts the listener port from a Dolt config.yaml
// without a yaml dependency. The file is machine-generated by gt dolt start
// with the format:
//
//	listener:
//	  port: 3307
func parsePortFromConfigYAML(data []byte) int {
	lines := strings.Split(string(data), "\n")
	inListener := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "listener:" {
			inListener = true
			continue
		}
		if inListener {
			if strings.HasPrefix(trimmed, "port:") {
				portStr := strings.TrimSpace(strings.TrimPrefix(trimmed, "port:"))
				if port, err := strconv.Atoi(portStr); err == nil {
					return port
				}
			}
			// Any non-indented line ends the listener block
			if len(line) > 0 && line[0] != ' ' && line[0] != '\t' {
				inListener = false
			}
		}
	}
	return 0
}

func parseHostFromConfigYAML(data []byte) string {
	lines := strings.Split(string(data), "\n")
	inListener := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "listener:" {
			inListener = true
			continue
		}
		if inListener {
			if strings.HasPrefix(trimmed, "host:") {
				return strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "host:")), `"'`)
			}
			// Any non-indented line ends the listener block
			if len(line) > 0 && line[0] != ' ' && line[0] != '\t' {
				inListener = false
			}
		}
	}
	return ""
}

// AgentEnvSimple is a convenience function for simple role-based env var lookup.
// Use this when you only need role, rig, and agentName without advanced options.
func AgentEnvSimple(role, rig, agentName string) map[string]string {
	return AgentEnv(AgentEnvConfig{
		Role:      role,
		Rig:       rig,
		AgentName: agentName,
	})
}

// ExpandEnvRefs returns a copy of env with ${VAR} references in each value
// replaced by VAR's value in the process environment.
//
// Only the braced form expands, so a value that legitimately contains a bare
// dollar sign — a password, a shell snippet, a prompt template — is passed
// through verbatim, and ShellQuote still quotes it. Shell parameter-expansion
// syntax such as ${VAR:-default} is left alone for the same reason: it is not
// a variable reference this function can resolve, so deciding what it means
// belongs to whoever wrote it.
//
// A reference to an unset variable expands to the empty string, so a missing
// credential reaches the provider as an empty value instead of authenticating
// with the literal sentinel text. ValidateAgentConfig rejects such an agent;
// an agent resolved out of settings is rejected by both startup-command
// builders, which check the reference before expanding it (gt-wisp-jsm).
func ExpandEnvRefs(env map[string]string) map[string]string {
	return expandEnvRefsIn(env, os.Getenv)
}

// expandEnvRefsIn is ExpandEnvRefs reading variables through getenv.
func expandEnvRefsIn(env map[string]string, getenv func(string) string) map[string]string {
	if len(env) == 0 {
		return env
	}
	expanded := make(map[string]string, len(env))
	for k, v := range env {
		expanded[k] = expandEnvRefs(v, getenv)
	}
	return expanded
}

// expandEnvRefs replaces ${VAR} references in s with VAR's value from getenv,
// leaving everything else in place.
func expandEnvRefs(s string, getenv func(string) string) string {
	if !strings.Contains(s, "${") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		name, end, ok := envRefAt(s, i)
		if ok {
			b.WriteString(getenv(name))
			i = end
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// envRefNames returns the variable names s references as ${VAR}, in order of
// appearance and without duplicates.
func envRefNames(s string) []string {
	var names []string
	seen := make(map[string]bool)
	for i := 0; i < len(s); {
		name, end, ok := envRefAt(s, i)
		if !ok {
			i++
			continue
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
		i = end
	}
	return names
}

// envRefAt reports whether a ${VAR} reference starts at s[i], returning the
// variable name and the index just past the closing brace.
func envRefAt(s string, i int) (name string, end int, ok bool) {
	if i+1 >= len(s) || s[i] != '$' || s[i+1] != '{' {
		return "", 0, false
	}
	rest := s[i+2:]
	close := strings.IndexByte(rest, '}')
	if close < 0 {
		return "", 0, false
	}
	name = rest[:close]
	if !isEnvVarName(name) {
		return "", 0, false
	}
	return name, i + 2 + close + 1, true
}

// isEnvVarName reports whether name can be looked up with os.Getenv: a
// non-empty run of letters, digits, and underscores that does not start with a
// digit. Anything else is shell syntax envRefAt has no value for.
func isEnvVarName(name string) bool {
	for i, c := range name {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		case c >= '0' && c <= '9':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return name != ""
}

// ShellQuote returns a shell-safe quoted string.
// Values containing special characters are wrapped in single quotes.
// Single quotes within the value are escaped using the '\” idiom.
func ShellQuote(s string) string {
	// Check if quoting is needed (contains shell special chars)
	needsQuoting := false
	for _, c := range s {
		switch c {
		case ' ', '\t', '\n', '"', '\'', '`', '$', '\\', '!', '*', '?',
			'[', ']', '{', '}', '(', ')', '<', '>', '|', '&', ';', '#':
			needsQuoting = true
		}
		if needsQuoting {
			break
		}
	}

	if !needsQuoting {
		return s
	}

	// Use single quotes, escaping any embedded single quotes
	// 'foo'\''bar' means: 'foo' + escaped-single-quote + 'bar'
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// psQuote quotes a value for use in PowerShell $env: assignments.
// Uses single quotes and doubles embedded single quotes.
func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// ExportPrefix builds an export statement prefix for shell commands.
// Returns a string like "export GT_ROLE=beads/crew/max BD_ACTOR=beads/crew/max && "
// The keys are sorted for deterministic output.
// Values containing special characters are properly shell-quoted.
func ExportPrefix(env map[string]string) string {
	if len(env) == 0 {
		return ""
	}

	// Sort keys for deterministic output
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	if runtime.GOOS == "windows" {
		var parts []string
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("$env:%s=%s", k, psQuote(env[k])))
		}
		return strings.Join(parts, "; ") + "; "
	}

	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%s", k, ShellQuote(env[k])))
	}
	return "export " + strings.Join(parts, " ") + " && "
}

// BuildStartupCommandWithEnv builds a startup command with the given environment variables.
// This combines the export prefix with the agent command and optional prompt.
func BuildStartupCommandWithEnv(env map[string]string, agentCmd, prompt string) string {
	prefix := ExportPrefix(env)

	if prompt != "" {
		// Include prompt as argument to agent command
		return fmt.Sprintf("%s%s %q", prefix, agentCmd, prompt)
	}
	return prefix + agentCmd
}

// MergeEnv merges multiple environment maps, with later maps taking precedence.
func MergeEnv(maps ...map[string]string) map[string]string {
	result := make(map[string]string)
	for _, m := range maps {
		for k, v := range m {
			result[k] = v
		}
	}
	return result
}

// FilterEnv returns a new map with only the specified keys.
func FilterEnv(env map[string]string, keys ...string) map[string]string {
	result := make(map[string]string)
	for _, k := range keys {
		if v, ok := env[k]; ok {
			result[k] = v
		}
	}
	return result
}

// WithoutEnv returns a new map without the specified keys.
func WithoutEnv(env map[string]string, keys ...string) map[string]string {
	result := make(map[string]string)
	exclude := make(map[string]bool)
	for _, k := range keys {
		exclude[k] = true
	}
	for k, v := range env {
		if !exclude[k] {
			result[k] = v
		}
	}
	return result
}

// EnvForExecCommand returns os.Environ() with the given env vars appended.
// This is useful for setting cmd.Env on exec.Command.
func EnvForExecCommand(env map[string]string) []string {
	result := os.Environ()
	for k, v := range env {
		result = append(result, k+"="+v)
	}
	return result
}

// EnvToSlice converts an env map to a slice of "K=V" strings.
// Useful for appending to os.Environ() manually.
func EnvToSlice(env map[string]string) []string {
	result := make([]string, 0, len(env))
	for k, v := range env {
		result = append(result, k+"="+v)
	}
	return result
}

// ClaudeConfigDir resolves the Claude Code configuration directory.
// Resolution order:
//  1. CLAUDE_CONFIG_DIR env var (if set and non-empty)
//  2. $HOME/.claude (fallback)
func ClaudeConfigDir() (string, error) {
	return claudeConfigDir(os.Getenv, os.UserHomeDir)
}

// ClaudeConfigDirFrom resolves the Claude Code configuration directory from
// getenv and userHomeDir. ClaudeConfigDir is ClaudeConfigDirFrom with the
// process environment; callers that carry the environment as an argument use it
// so a test can name its own.
func ClaudeConfigDirFrom(getenv func(string) string, userHomeDir func() (string, error)) (string, error) {
	return claudeConfigDir(getenv, userHomeDir)
}

func claudeConfigDir(getenv func(string) string, userHomeDir func() (string, error)) (string, error) {
	if dir := getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir, nil
	}
	home, err := userHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude"), nil
}
