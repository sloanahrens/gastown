package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// The daemon patrol schema (gt-y3pgh.1): settings/config.json's "daemon"
// section on a two-file town, mayor/daemon.json on a five-file one. It lives
// here, not in internal/daemon, so the config kernel decodes that document
// strictly with the same types the daemon runs on; internal/daemon aliases
// them. Comments that name functions ("see maintenance_gc.go") refer to
// internal/daemon.

// DaemonPatrolConfig is the structure of the daemon patrol config:
// settings/config.json's "daemon" section on a two-file town,
// mayor/daemon.json on a five-file one.
type DaemonPatrolConfig struct {
	Type      string         `json:"type"`
	Version   int            `json:"version"`
	Heartbeat *PatrolConfig  `json:"heartbeat,omitempty"`
	Patrols   *PatrolsConfig `json:"patrols,omitempty"`
	// Attention is retired (gt-3ey5j): attention.jev_triage was the planned
	// switch for the three-way Jev triage of the attention queue, and nothing
	// read it. The triage and its replay were replaced by the attention
	// battery and its scorecard adapter (gt jev attention, gt jev scorecard
	// --battery attention). It is declared so a daemon.json that still
	// carries the block decodes under strict decoding, and kept verbatim so a
	// rewrite does not drop operator data. Delete the key by hand.
	Attention json.RawMessage `json:"attention,omitempty"`
	// Env holds environment variables to set at startup.
	// Propagated to all sessions spawned by the daemon and read by gt up.
	// Example: {"GT_SEAT_REFILL_MAX_PRIORITY": "50"}
	Env map[string]string `json:"env,omitempty"`

	// Supervisor selects the service manager a provisioned daemon runs under;
	// empty keeps the host's own detection. SupervisorKind validates it.
	Supervisor string `json:"supervisor,omitempty"`

	// ContainerNameSetting is the container the container supervisor starts
	// and inspects, read through ContainerName so the default lives in one
	// place. The name is per town: a scratch town names its own, so it can
	// never reach the live daemon's container. The field cannot take the
	// method's name in Go, hence the suffix.
	ContainerNameSetting string `json:"container_name,omitempty"`

	// ComposeProjectSetting is the compose project the container supervisor
	// runs under, read through ComposeProject for the same reason.
	ComposeProjectSetting string `json:"compose_project,omitempty"`

	// OMTokenMetaSetting is the path of the small JSON sidecar whose expires_at
	// field dates the subscription token om authenticates with in the container
	// (gt-qpeei.37). Setting it is what tells gt doctor that this town runs om
	// on a token: unset, the expiry check is not applicable. It is a setting,
	// not a GT_ variable, because the environment-read guard forbids a new one
	// and the same town settings are read on both sides of the container
	// boundary. The sidecar never holds the token.
	OMTokenMetaSetting string `json:"om_token_meta,omitempty"`

	// ContainerOffSetting names the plugins and patrols this town's daemon does
	// not run while it is the container: the ones that need the host's
	// toolchain or engine (gt-1oz0t). The launchd daemon ignores it and runs
	// everything. The host agent runs the same names on the host.
	ContainerOffSetting []string `json:"container_off,omitempty"`

	// PolecatImageSourceSetting names the CI registry repository the daemon's
	// dev-tag step copies the polecat image from: a bare host:port and a
	// repository path, such as forgejo:3000/bot-registry/gastown-polecat. Read
	// through PolecatImageSource, so the default lives in one place (gt-f1igu0).
	PolecatImageSourceSetting string `json:"polecat_image_source,omitempty"`

	// BondRootOnly asks for a root-only bond: a sling that reads it bonds the
	// polecat work molecule root-only, so the bond spawns no step issues. Off
	// (the default) bonds every step.
	BondRootOnly bool `json:"bond_root_only,omitempty"`
}

// DefaultPolecatImageSource is the CI registry repository the polecat image is
// pushed to by the images workflow, tagged with each commit's 12-character stamp.
const DefaultPolecatImageSource = "forgejo:3000/bot-registry/gastown-polecat"

// polecatImageRepoShape is the repository path a polecat image source names:
// lowercase path components, the same shape a registry accepts.
var polecatImageRepoShape = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$`)

// PolecatImageSource returns the CI registry repository the polecat image is
// copied from: the setting, or DefaultPolecatImageSource when it is unset.
func (c *DaemonPatrolConfig) PolecatImageSource() string {
	if c == nil || c.PolecatImageSourceSetting == "" {
		return DefaultPolecatImageSource
	}
	return c.PolecatImageSourceSetting
}

// ValidatePolecatImageSource refuses a polecat_image_source that is not a bare
// host:port followed by a repository path. A scheme is refused first, since a
// URL pasted where a host belongs is the likely mistake.
func (c *DaemonPatrolConfig) ValidatePolecatImageSource() error {
	if c == nil || c.PolecatImageSourceSetting == "" {
		return nil
	}
	s := c.PolecatImageSourceSetting
	bad := func(why string) error {
		return fmt.Errorf("daemon.polecat_image_source %q: %s", s, why)
	}
	switch {
	case strings.Contains(s, "://"):
		return bad("want a bare host:port and a repository path, not a URL with a scheme")
	case strings.ContainsFunc(s, unicode.IsSpace):
		return bad("want no whitespace")
	}
	host, repo, ok := strings.Cut(s, "/")
	if !ok || repo == "" {
		return bad("want a repository path after host:port, such as forgejo:3000/bot-registry/gastown-polecat")
	}
	if err := validImageRegistry(host); err != nil {
		return bad(err.Error())
	}
	if !polecatImageRepoShape.MatchString(repo) {
		return bad("want a repository path of lowercase letters, digits, dots, dashes and underscores")
	}
	return nil
}

// The supervisor kinds daemon.supervisor accepts, and the names the container
// kind runs under when the town sets neither.
const (
	SupervisorSystemd   = "systemd"
	SupervisorContainer = "container"

	// ContainerModeEnv is the environment variable the rendered compose file
	// sets to "container" (SupervisorContainer) beside the daemon, which puts
	// `gt daemon run` in container mode: it writes no pid file, because a pid
	// from another namespace means nothing on the host.
	ContainerModeEnv = "GT_DAEMON_SUPERVISOR"

	// ContainerNameEnv carries the container name the rendered compose file
	// set beside the daemon into container mode, where it is the owner id the
	// daemon writes into state.json (gt-qpeei.12). An empty value is a refused
	// start, never a guessed id.
	ContainerNameEnv = "GT_DAEMON_CONTAINER_NAME"

	// TakeoverEnv is the variable the compose file passes through from the
	// operator's `--takeover` start. A value of "1" lets the startup guard pass
	// a recorded owner that the probe shows not running (gt-qpeei.27).
	TakeoverEnv = "GT_DAEMON_TAKEOVER"

	// LaunchdJobEnv is the variable launchd sets to the job label of the
	// process it started. The daemon no longer names a launchd owner from it
	// (gt-o17leb).
	LaunchdJobEnv = "XPC_SERVICE_NAME"

	// SystemdInvocationEnv is the variable systemd sets to the unit's
	// invocation id, which is the systemd owner's id (gt-qpeei.12).
	SystemdInvocationEnv = "INVOCATION_ID"

	// DefaultContainerName and DefaultComposeProject name the container and
	// its compose project for a town that sets container_name and
	// compose_project neither.
	DefaultContainerName  = "gt-town-daemon-1"
	DefaultComposeProject = "gt-town"

	// ScratchTownMarker is the file the runbook creates in the scratch town
	// root. Its presence proves the directory is the scratch town, and it is
	// visible from the host (gt-qpeei.26).
	ScratchTownMarker = ".gt-scratch-town"

	// ScratchInstallIncompleteMarker is the file the entrypoint creates in the
	// scratch town root, exclusively, before it runs the install, and removes
	// only after the install succeeded. While it exists the entrypoint starts
	// no daemon, whatever mayor/town.json looks like, so an install that failed
	// and could not be cleaned up never becomes a town the next start runs
	// (gt-qpeei.26).
	ScratchInstallIncompleteMarker = ".gt-install-incomplete"

	// ScratchTownFlag is the entrypoint flag, without its dashes, that asks for
	// the scratch town's one install; the entrypoint registers it and the
	// scratch render passes it, so both read one string (gt-qpeei.26).
	ScratchTownFlag = "scratch-town"

	// OMTokenFileFlag is the entrypoint flag, without its dashes, that names the
	// file the om subscription token is read from; the entrypoint registers it
	// and the scratch render can pass it, so both read one string (gt-qpeei.36).
	OMTokenFileFlag = "om-token-file" //nolint:gosec // a flag name, not a credential

	// DoltHostFlag is the entrypoint flag, without its dashes, that names the
	// Dolt server the scratch town's install uses; the entrypoint registers it
	// and hands its value to `gt install` as the same flag, and the scratch
	// render passes it, so all three read one string (gt-4f3j2). Only
	// --scratch-town takes it: the live project's command line stays empty.
	DoltHostFlag = "dolt-host"

	// DoltPortFlag is the entrypoint flag, without its dashes, that names the
	// port of the Dolt server DoltHostFlag names; the entrypoint hands it to
	// `gt install` as the same flag, and the scratch render passes it, so all
	// three read one string. Without it the install dials Dolt's default 3307.
	DoltPortFlag = "dolt-port"

	// ForgeHostFlag and ForgeTokenFileFlag are the entrypoint flags, without
	// their dashes, that make the container's git ask the forge credential
	// helper (GitCredentialForgejoCommand) for the landing bot's login and
	// token: the Forgejo's host:port, and the absolute path of the bot's token
	// file. The entrypoint registers them, the scratch render passes them when
	// the throwaway Forgejo is on, and the live render passes them when
	// `gt daemon compose write` is given them, so every one reads one string
	// (gt-2d6f2). They are taken together or not at all, in either container.
	ForgeHostFlag      = "forge-host"
	ForgeTokenFileFlag = "forge-token-file" //nolint:gosec // a flag name, not a credential

	// GitCredentialForgejoCommand is the gt subcommand that answers git's
	// credential protocol for a Forgejo from a bot's token file (gt-dhjz6).
	GitCredentialForgejoCommand = "git-credential-forgejo" //nolint:gosec // a command name, not a credential
)

// ForgeHostPattern is the shape of a forge host:port: DNS-name characters
// starting with a letter or digit (so a leading dash cannot read as a flag), a
// colon and the port's digits, which the caller range-checks. The container
// entrypoint and the live compose render both read it, so the host a render
// writes into the command line is one the entrypoint accepts (gt-rpx80).
var ForgeHostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*:([0-9]{1,5})$`)

// SupervisorKind returns the configured supervisor kind, or "" when the town
// sets none and the host's own detection answers, and an error for any value
// that is not one of the two kinds.
func (c *DaemonPatrolConfig) SupervisorKind() (string, error) {
	if c == nil || c.Supervisor == "" {
		return "", nil
	}
	switch c.Supervisor {
	case SupervisorSystemd, SupervisorContainer:
		return c.Supervisor, nil
	}
	return "", fmt.Errorf("daemon.supervisor %q: accepted values are %q and %q; leave it unset to detect the host's service manager",
		c.Supervisor, SupervisorSystemd, SupervisorContainer)
}

// OMTokenMeta returns the sidecar path daemon.om_token_meta sets, "" when the
// town sets none.
func (c *DaemonPatrolConfig) OMTokenMeta() string {
	if c == nil {
		return ""
	}
	return c.OMTokenMetaSetting
}

// ContainerOff returns the plugin and patrol names daemon.container_off lists.
func (c *DaemonPatrolConfig) ContainerOff() []string {
	if c == nil {
		return nil
	}
	return c.ContainerOffSetting
}

// DefaultWorkspaceReconcileInterval is the reconcile cadence when the town sets
// none: five minutes, so a gateway that restarted or missed a push converges
// within that bound (docs/design/bd-container.md, "The workspace").
const DefaultWorkspaceReconcileInterval = 5 * time.Minute

// WorkspaceReconcileInterval returns how often the workspace reconcile pushes.
// An unset interval takes DefaultWorkspaceReconcileInterval; an interval that
// does not parse or is not positive is an error naming
// patrols.workspace_reconcile.interval, never the default.
func (c *DaemonPatrolConfig) WorkspaceReconcileInterval() (time.Duration, error) {
	if c == nil || c.Patrols == nil || c.Patrols.WorkspaceReconcile == nil || c.Patrols.WorkspaceReconcile.IntervalStr == "" {
		return DefaultWorkspaceReconcileInterval, nil
	}
	raw := c.Patrols.WorkspaceReconcile.IntervalStr
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.workspace_reconcile.interval %q: %w", raw, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("patrols.workspace_reconcile.interval %q: want a positive duration; leave it unset for the %s default", raw, DefaultWorkspaceReconcileInterval)
	}
	return d, nil
}

// ContainerName returns the container the container supervisor manages.
func (c *DaemonPatrolConfig) ContainerName() string {
	if c == nil || c.ContainerNameSetting == "" {
		return DefaultContainerName
	}
	return c.ContainerNameSetting
}

// ComposeProject returns the compose project the container supervisor runs
// under.
func (c *DaemonPatrolConfig) ComposeProject() string {
	if c == nil || c.ComposeProjectSetting == "" {
		return DefaultComposeProject
	}
	return c.ComposeProjectSetting
}

// The shapes docker and compose accept for a container name and a compose
// project. The container supervisor builds argv from both, so a value outside
// them (a leading dash, a space, a slash) must be refused before it gets there.
var (
	containerNameShape  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`)
	composeProjectShape = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
)

// ValidateContainerNames refuses a container_name or compose_project that is set
// without the other or is outside the shape docker and compose accept, because a
// town that sets one inherits the live town's default for the other.
func (c *DaemonPatrolConfig) ValidateContainerNames() error {
	if c == nil {
		return nil
	}
	if (c.ContainerNameSetting == "") != (c.ComposeProjectSetting == "") {
		return fmt.Errorf("daemon.container_name and daemon.compose_project: set both or neither; a town that sets one inherits the live town's default for the other")
	}
	if c.ContainerNameSetting != "" && !containerNameShape.MatchString(c.ContainerNameSetting) {
		return fmt.Errorf("daemon.container_name %q: want at least two letters, digits, dots, dashes and underscores, starting with a letter or digit", c.ContainerNameSetting)
	}
	if c.ComposeProjectSetting != "" && !composeProjectShape.MatchString(c.ComposeProjectSetting) {
		return fmt.Errorf("daemon.compose_project %q: want lowercase letters, digits, dashes and underscores, starting with a letter or digit", c.ComposeProjectSetting)
	}
	return nil
}

// PatrolsConfig holds configuration for all patrols.
type PatrolsConfig struct {
	// Refinery is ignored: the refinery was deleted (gt-v4ssj.6) and the
	// landing worker replaced it. It stays in the schema only so existing
	// daemon.json files, which the kernel decodes strictly, still load.
	// Deprecated: remove "patrols.refinery" from the daemon patrol config
	// (settings/config.json's "daemon" section on a two-file town,
	// mayor/daemon.json on a five-file one).
	Refinery *PatrolConfig `json:"refinery,omitempty"`
	// Mayor and MayorDispatch are retired (gt-rwp7z.3): the role's supervision
	// and the idle-seat patrol are gone and nothing reads these keys. They are
	// declared, like the other retired keys below, so a daemon.json or
	// settings/config.json that still carries them decodes under strict
	// decoding and is kept verbatim through a rewrite. A retired patrol is
	// simply absent from the schema's active fields, so it has no effect.
	Mayor         json.RawMessage `json:"mayor,omitempty"`
	MayorDispatch json.RawMessage `json:"mayor_dispatch,omitempty"`

	Handler              *PatrolConfig               `json:"handler,omitempty"`
	DoltServer           *DoltServerConfig           `json:"dolt_server,omitempty"`
	JsonlGitBackup       *JsonlGitBackupConfig       `json:"jsonl_git_backup,omitempty"`
	WispReaper           *WispReaperConfig           `json:"wisp_reaper,omitempty"`
	DoctorDog            *DoctorDogConfig            `json:"doctor_dog,omitempty"`
	CompactorDog         *CompactorDogConfig         `json:"compactor_dog,omitempty"`
	CheckpointDog        *CheckpointDogConfig        `json:"checkpoint_dog,omitempty"`
	OverrunGuard         *OverrunGuardConfig         `json:"overrun_guard,omitempty"`
	ScheduledMaintenance *ScheduledMaintenanceConfig `json:"scheduled_maintenance,omitempty"`
	DiskMaintenance      *DiskMaintenanceConfig      `json:"disk_maintenance,omitempty"`
	HMSync               *HMSyncConfig               `json:"hm_sync,omitempty"`
	CloudCheck           *CloudCheckConfig           `json:"cloud_check,omitempty"`
	SpecDispatch         *SpecDispatchConfig         `json:"spec_dispatch,omitempty"`
	OverseerReport       *OverseerReportConfig       `json:"overseer_report,omitempty"`
	BirdReports          *BirdReportsConfig          `json:"bird_reports,omitempty"`
	FindingsFiler        *FindingsFilerConfig        `json:"findings_filer,omitempty"`
	PatrolScan           *PatrolScanConfig           `json:"patrol_scan,omitempty"`
	EventsPrune          *EventsPruneConfig          `json:"events_prune,omitempty"`
	TownStateBackup      *TownStateBackupConfig      `json:"town_state_backup,omitempty"`

	// SpecSplit runs the daemon step that splits the beads carrying the split
	// label (internal/daemon/spec_split_step.go, gt-tal4li). Off when absent:
	// a split rewrites the bead's scope into two new beads, so the operator
	// turns the route on rather than an upgrade.
	SpecSplit *PatrolConfig `json:"spec_split,omitempty"`

	// WorkspaceReconcile sets how often the daemon re-pushes the town's
	// workspace to the bd gateway. It acts only when BD_GATEWAY_URL is set
	// (internal/daemon/workspace_reconcile.go). It is classified in the audit
	// table (daemonSteps) as a patrol; it runs on its own timer loop, not as a
	// heartbeat step.
	WorkspaceReconcile *WorkspaceReconcileConfig `json:"workspace_reconcile,omitempty"`

	// ResourceSampler appends the host's CPU and memory rows every interval,
	// which the metrics snapshot's resources group reads
	// (internal/daemon/resource_sampler.go, gt-qqwey). On when absent: the
	// snapshot reports a silent sampler as an error, so a sampler that must be
	// switched on would leave every new town with that error.
	ResourceSampler *PatrolConfig `json:"resource_sampler,omitempty"`

	// SandboxSampler appends one row per live sandbox seat every interval, the
	// sandbox series beside the host's in the metrics day file
	// (internal/daemon/sandbox_sampler.go, gt-7d7jvn). Off when absent: each
	// tick pays one exec per live seat through the sandbox gateway, so a town
	// must ask for it.
	SandboxSampler *PatrolConfig `json:"sandbox_sampler,omitempty"`

	// ImagePins reads the image pins file and each pin's source tip every
	// interval, and files one refresh bead for the pins that trail their tip
	// (internal/daemon/image_pins_patrol.go, gt-01lcq2). Off when absent: each
	// tick reaches git and the town's Forgejo with four tip reads and up to
	// four compares, so a town turns it on rather than an upgrade.
	ImagePins *PatrolConfig `json:"image_pins,omitempty"`

	// ImagePinLayers checks every digest-pinned image's layers once a day, so a
	// layer a registry no longer serves is found before the next images build
	// (internal/daemon/image_pin_layers.go, gt-rhrbyd). Off when absent: the
	// check reads every pin from its registry, so a town turns it on rather
	// than an upgrade.
	ImagePinLayers *ImagePinLayersConfig `json:"image_pin_layers,omitempty"`

	// DeepSeekBalance reads the DeepSeek account balance every interval, from
	// the key file its block names (internal/daemon/deepseek_balance_patrol.go,
	// gt-whaxw7). Off when absent: each tick spends one request against the
	// account's key, so a town turns it on rather than an upgrade.
	DeepSeekBalance *DeepSeekBalanceConfig `json:"deepseek_balance,omitempty"`

	// PeopleEater reads the people-eater service status every interval with
	// the token its token file names (gt-2ne6ai). Off when absent: each tick
	// sends one request, so a town turns it on.
	PeopleEater *PeopleEaterConfig `json:"people_eater,omitempty"`

	// OmLessons runs the om-lessons pass: the rework program's lever 3, which
	// turns a week of om review records into draft directive-edit beads
	// (internal/daemon/om_lessons_patrol.go, gt-vdy9do). Read OmLessonsConfig
	// for the block and why the patrol is off when absent.
	OmLessons *OmLessonsConfig `json:"om_lessons,omitempty"`

	// ReworkNumbers runs the rework program's weekly numbers step: one document
	// under .runtime holding the program's two numbers and each lever's deltas
	// (internal/daemon/rework_numbers.go, gt-2232t4). Read ReworkNumbersConfig
	// for the block and why the patrol is off when absent.
	ReworkNumbers *ReworkNumbersConfig `json:"rework_numbers,omitempty"`

	// OutboxPoll reads each running sandbox seat's outbox on a cadence of its
	// own, so an escalation request reaches the host while the seat still runs
	// rather than only at the seat's end (internal/daemon/outbox_poll.go, plan
	// O4). Off when absent: the patrol's tick reads every running seat through
	// the sandbox gateway (gt-dq4ce6), so a town turns it on rather than an
	// upgrade.
	OutboxPoll *OutboxPollConfig `json:"outbox_poll,omitempty"`

	// ClusterDrift is the cluster_drift patrol's block: whether the daemon
	// compares the live control cluster with a render of the green commit and
	// raises cluster.drift when they differ (gt-b6j1k5). Off when absent: the
	// compare reads the cluster, so the operator turns it on rather than an
	// upgrade.
	ClusterDrift *ClusterDriftPatrolConfig `json:"cluster_drift,omitempty"`

	// JevDedupe asks Jev which existing bead each new finding duplicates and
	// logs every answer (internal/jev/dedupe). Opt-in: each pass pays for Jev
	// calls, so only an explicit enabled:true turns it on.
	JevDedupe *JevDedupeConfig `json:"jev_dedupe,omitempty"`

	// JevAttention asks Jev the question set about each new attention item and
	// logs every answer (internal/jev/attention). Opt-in, for the same reason
	// as JevDedupe.
	JevAttention *JevAttentionConfig `json:"jev_attention,omitempty"`

	// JevLanding asks Jev a second opinion on each risk-path landing and logs
	// the answers (internal/jev/landing). Opt-in for the same reason as
	// JevDedupe.
	JevLanding *JevLandingConfig `json:"jev_landing,omitempty"`

	// JevSubmission asks Jev about each branch submitted for landing and logs
	// the answers (internal/jev/submission). Opt-in for the same reason as
	// JevDedupe.
	JevSubmission *JevSubmissionConfig `json:"jev_submission,omitempty"`

	// JevDrift asks Jev whether each landing left the doc sections closest to
	// its diff stale, and logs the answers (internal/jev/drift). Opt-in for the
	// same reason as JevDedupe.
	JevDrift *JevDriftConfig `json:"jev_drift,omitempty"`
	// JevTestsel asks Jev which packages a landing's diff cannot affect and
	// logs that beside the landing gate's per-package results
	// (internal/jev/testsel). Shadow only: the gate still runs every package.
	// Opt-in for the same reason as JevDedupe.
	JevTestsel *JevTestselConfig `json:"jev_testsel,omitempty"`

	// JevFailcause asks Jev, for each Go test a candidate gate fails, whether
	// it will fail again within fourteen days and what cause fits its failure
	// excerpt, and logs both answers (internal/jev/failcause). Shadow only: the
	// verdict is untouched. Opt-in for the same reason as JevDedupe.
	JevFailcause *JevFailcauseConfig `json:"jev_failcause,omitempty"`

	// JevTargets asks Jev to score each file in the deep-review rotation slice
	// and logs the answers beside the slice's risk rank (internal/jev/targets).
	// The deep-review script reads it, not the daemon. Opt-in for the same
	// reason as JevDedupe.
	JevTargets *JevTargetsConfig `json:"jev_targets,omitempty"`

	// JevDispatch asks Jev to predict, for each bead just placed on a seat,
	// whether it lands first try, its size and the model it needs, and logs
	// every answer (internal/jev/dispatch). Opt-in, like JevDedupe.
	JevDispatch *JevDispatchConfig `json:"jev_dispatch,omitempty"`

	// JevConflict asks Jev, for each bead just placed while others were in
	// flight, whether the two will touch the same files and the same function,
	// and logs every answer (internal/jev/conflict). It changes no dispatch.
	// Opt-in, like JevDispatch, and under the same town-wide daily cap.
	JevConflict *JevConflictConfig `json:"jev_conflict,omitempty"`

	// JevProgress asks Jev whether a polecat the overrun guard nudged is making
	// progress, from the last fifteen minutes of its transcript, and logs every
	// answer (internal/jev/progress). It acts on nothing. Opt-in, like
	// JevDedupe.
	JevProgress *JevProgressConfig `json:"jev_progress,omitempty"`

	// JevStale asks Jev, once a week, whether each open bead untouched for
	// fourteen days is obsolete, superseded, worth doing, in need of
	// reshaping, and how its priority fits, and logs every answer
	// (internal/jev/stale). It acts on nothing. Opt-in, like JevDedupe.
	JevStale *JevStaleConfig `json:"jev_stale,omitempty"`

	// JevNotes asks Jev, once a week, whether each memory note and the operator
	// handbook still describes the town, and logs every answer beside a
	// mechanical label (internal/jev/notes). It edits no note. Opt-in, like
	// JevDedupe.
	JevNotes *JevNotesConfig `json:"jev_notes,omitempty"`

	// JevScorecard refreshes the cached scorecard on a schedule
	// (internal/daemon/jev_scorecard_patrol.go).
	JevScorecard *JevScorecardConfig `json:"jev_scorecard,omitempty"`

	// JevLogtriage asks Jev about each group of the daemon log's warning and
	// error lines, every fifteen minutes, and logs every answer
	// (internal/jev/logtriage). It acts on nothing. Opt-in, like JevDedupe.
	JevLogtriage *JevLogtriageConfig `json:"jev_logtriage,omitempty"`

	// JevRework asks Jev, for each om review that refused a landing, why it
	// failed and whether the landing will need a rework commit, and logs both
	// answers (internal/jev/rework). It changes no landing. Opt-in for the
	// same reason as JevDedupe.
	JevRework *JevReworkConfig `json:"jev_rework,omitempty"`

	// JevOMClass asks Jev, for each new om finding, which lesson class of the
	// class table it belongs to, and logs the answer beside the keyword class
	// (internal/jev/omclass). It acts on nothing. Opt-in for the same reason as
	// JevDedupe.
	JevOMClass *JevOMClassConfig `json:"jev_omclass,omitempty"`

	// JevThrash asks Jev, for each bead just placed on a seat, whether the
	// polecat will be respawned on it and whether the overrun guard will stop
	// it for running long, and logs both answers (internal/jev/thrash). It
	// changes no bead. Opt-in and under the same town-wide daily cap as
	// JevDispatch.
	JevThrash *JevThrashConfig `json:"jev_thrash,omitempty"`

	// JevRules asks Jev, for each submission gt done made, whether the polecat
	// session broke a standing rule and which rule, and logs both answers
	// (internal/jev/rules). It changes nothing. Opt-in and under the same
	// town-wide daily cap as JevDispatch.
	JevRules *JevRulesConfig `json:"jev_rules,omitempty"`

	// RestartTracker is retired (gt-gqftr): no code read the block. It is
	// declared, like the other retired keys, so a daemon.json that still
	// carries it keeps loading under strict decoding and is kept verbatim.
	// Delete the key by hand.
	RestartTracker json.RawMessage `json:"restart_tracker,omitempty"`

	// GitHygiene cleans merged and orphaned branches and runs git gc in each
	// rig's repository (internal/daemon/git_hygiene.go). On when absent.
	GitHygiene *PatrolConfig `json:"git_hygiene,omitempty"`

	// RebuildGT brings the installed gt binary in force from main when it
	// falls behind (internal/daemon/rebuild_gt.go, was the rebuild-gt plugin).
	// On when absent: a patrol that has to be switched on cannot prevent the
	// staleness it exists for (gt-oqbw).
	RebuildGT *PatrolConfig `json:"rebuild_gt,omitempty"`

	// Update lets the daemon decide when `gt update` (install, image and
	// maintenance as one job) is due (internal/daemon/update_due.go). Off when
	// absent: the job swaps the running binary and holds dispatch, so a town
	// that has not asked for it must not get it from a default. Read through
	// UpdateConfig.Settings, which parses the durations.
	Update *UpdateConfig `json:"update,omitempty"`

	// RebuildOM keeps the installed om at the om origin's main
	// (internal/daemon/rebuild_om.go). Opt-in: it builds and swaps a binary
	// the landing worker execs, so the operator turns it on.
	RebuildOM *PatrolConfig `json:"rebuild_om,omitempty"`

	// RebuildHM installs the hm origin's main when the hm-skew monitor reads the
	// installed hm as behind (internal/daemon/rebuild_hm.go). Opt-in: it swaps
	// the hm binary on the machine, so the operator turns it on.
	RebuildHM *PatrolConfig `json:"rebuild_hm,omitempty"`

	// MainBranchTest is the deleted main_branch_test patrol's key
	// (gt-v4ssj.4: the landing worker's post-landing run owns red main). It is
	// accepted and ignored so a daemon.json that still carries it parses.
	MainBranchTest json.RawMessage `json:"main_branch_test,omitempty"`

	// ScheduledSlings dispatches a formula onto a rig on an interval, one bead
	// per run; the open bead is the double-dispatch guard (gt-nj23).
	ScheduledSlings *ScheduledSlingsConfig `json:"scheduled_slings,omitempty"`

	// LandingWorker lands work beads labeled gt:ready-to-land, one worker per
	// rig (ADR 0004, gt-v4ssj.2). Opt-in: absent or enabled=false never lands.
	LandingWorker *LandingWorkerConfig `json:"landing_worker,omitempty"`

	// Steward and StewardPlan are the retired job-runner patrols' keys: the
	// job runner was removed (gt-4rizh) and nothing reads them. Declared as
	// raw values, like the other retired keys above, so a daemon.json or
	// settings/config.json that still carries a patrols.steward block decodes
	// under strict decoding and is kept verbatim through a rewrite.
	Steward     json.RawMessage `json:"steward,omitempty"`
	StewardPlan json.RawMessage `json:"steward_plan,omitempty"`

	// LandingInfra probes the Forgejo instance and CI runners a cut-over rig
	// lands through, so an outage shows on the town health line instead of
	// only as a landing that never finishes (internal/daemon/landing_infra.go,
	// gt-fn9e6.11). On when absent: it only observes, and it makes no request
	// where no rig carries merge_queue.forgejo.
	LandingInfra *LandingInfraConfig `json:"landing_infra,omitempty"`

	// TierSweep runs the shell tier and the integration and race tiers (the
	// Go command, cmd/tier-sweep, and the shell runner it calls,
	// internal/shelltier) against origin/main on an interval, the tiers
	// `make gate` does not run (internal/daemon/tier_sweep.go, gt-vsct7.5).
	// Opt-in: it runs the town's expensive suites.
	TierSweep *TierSweepConfig `json:"tier_sweep,omitempty"`

	// DoltBackup is retired: the 15-minute dolt_backup patrol (dolt backup
	// sync into <town>/.dolt-backup plus an iCloud rsync) was replaced by the
	// nightly backup in scheduled_maintenance (gt-8z769.5) and nothing reads
	// this key. It is declared so a daemon.json that still carries it decodes
	// under strict decoding, and kept verbatim. Delete the key by hand.
	DoltBackup json.RawMessage `json:"dolt_backup,omitempty"`

	// DoltRemotes is retired: the dolt_remotes push patrol was removed
	// (ADR 0002) and nothing reads this key. It is declared so a daemon.json
	// that still carries it decodes under strict decoding, and it is kept
	// verbatim so a rewrite does not drop operator data. Delete the key from
	// daemon.json by hand.
	DoltRemotes json.RawMessage `json:"dolt_remotes,omitempty"`

	// QuotaDog and QuotaResume are retired: the quota patrols were deleted
	// with gt quota (gt-638go.2) and nothing reads these keys. They are
	// declared so a daemon.json that still carries them decodes under strict
	// decoding, and kept verbatim so a rewrite does not drop operator data.
	// Delete the keys from daemon.json by hand.
	QuotaDog    json.RawMessage `json:"quota_dog,omitempty"`
	QuotaResume json.RawMessage `json:"quota_resume,omitempty"`

	// Witness, Deacon and PatrolWatchdog are retired: the witness and deacon
	// roles and the watchdog over their patrols were deleted when the
	// patrol_scan tick replaced them (gt-4k3fj.6.1, ADR 0005), and nothing
	// reads these keys. They are declared so a daemon.json that still
	// carries them decodes under strict decoding, and kept verbatim so a
	// rewrite does not drop operator data. Delete the keys from daemon.json
	// by hand.
	Witness        json.RawMessage `json:"witness,omitempty"`
	Deacon         json.RawMessage `json:"deacon,omitempty"`
	PatrolWatchdog json.RawMessage `json:"patrol_watchdog,omitempty"`

	// Reconciler judges every maintenance duty by the age of its last good
	// result against a freshness limit (gt-709ssw). Read ReconcilerConfig for
	// the block, which is off when absent and ships in shadow when set.
	Reconciler *ReconcilerConfig `json:"reconciler,omitempty"`
}

// Daemon config keys for the update block, so every refusal names the key the
// operator has to edit.
const (
	UpdateWindowKey      = "patrols.update.window"
	UpdateMinIntervalKey = "patrols.update.min_interval"
	UpdateMaxRuntimeKey  = "patrols.update.max_runtime"

	// MaintenanceWindowKey is the scheduled maintenance block's retired window
	// key: it still loads, and the load warns that it is ignored
	// (warnMaintenanceWindow).
	MaintenanceWindowKey = "patrols.scheduled_maintenance.window"
)

// The update block's defaults and bounds.
const (
	DefaultUpdateMinInterval = 3 * time.Hour
	DefaultUpdateMaxRuntime  = 2 * time.Hour

	MinUpdateMinInterval = 30 * time.Minute
	MaxUpdateMinInterval = 24 * time.Hour
	MinUpdateMaxRuntime  = 10 * time.Minute
	MaxUpdateMaxRuntime  = 12 * time.Hour
)

// UpdateConfig is the daemon.patrols.update block: whether the daemon decides
// that `gt update` is due, and the limits it decides with.
type UpdateConfig struct {
	// Enabled turns the trigger on. Absent means off.
	Enabled bool `json:"enabled"`

	// Window is retired: no update window is read. The key still loads, and
	// the load warns that it is ignored (warnUpdateWindow).
	Window string `json:"window,omitempty"`

	// MinInterval is how long after a run ends before main moving with
	// landings waiting makes the next one due, as a Go duration. Empty means
	// DefaultUpdateMinInterval.
	MinInterval string `json:"min_interval,omitempty"`

	// MaxRuntime is how long a run may last before the daemon alerts on it,
	// as a Go duration. Empty means DefaultUpdateMaxRuntime.
	MaxRuntime string `json:"max_runtime,omitempty"`
}

// UpdateSettings is UpdateConfig parsed into the values the due check uses.
type UpdateSettings struct {
	Enabled                 bool
	MinInterval, MaxRuntime time.Duration
}

// Settings returns the update settings with the defaults applied. A nil
// receiver gives the defaults with Enabled false. A duration that does not
// parse or falls outside its bounds is refused rather than clamped, and the
// error names the daemon.json key. The retired window is not read.
func (c *UpdateConfig) Settings() (UpdateSettings, error) {
	cfg := UpdateConfig{}
	if c != nil {
		cfg = *c
	}
	s := UpdateSettings{Enabled: cfg.Enabled}

	var err error
	if s.MinInterval, err = parseBoundedDuration(UpdateMinIntervalKey, cfg.MinInterval, DefaultUpdateMinInterval, MinUpdateMinInterval, MaxUpdateMinInterval); err != nil {
		return UpdateSettings{}, err
	}
	if s.MaxRuntime, err = parseBoundedDuration(UpdateMaxRuntimeKey, cfg.MaxRuntime, DefaultUpdateMaxRuntime, MinUpdateMaxRuntime, MaxUpdateMaxRuntime); err != nil {
		return UpdateSettings{}, err
	}
	return s, nil
}

// parseBoundedDuration reads one duration setting, keeping def when it is
// empty, and refusing one outside lo to hi rather than clamping it. A clamped
// value would run with a bound the operator did not write. The update settings
// and the squash block both read their durations through it, so the name
// describes the bound it enforces, not the block it was first written for
// (gt-u53z9u).
func parseBoundedDuration(key, setting string, def, lo, hi time.Duration) (time.Duration, error) {
	setting = strings.TrimSpace(setting)
	if setting == "" {
		return def, nil
	}
	d, err := time.ParseDuration(setting)
	if err != nil {
		return 0, fmt.Errorf("%s = %q: want a Go duration such as 3h: %w", key, setting, err)
	}
	if d < lo || d > hi {
		return 0, fmt.Errorf("%s = %q: want a duration from %s to %s", key, setting, lo, hi)
	}
	return d, nil
}

// DoltServerConfig holds configuration for the Dolt SQL server.
type DoltServerConfig struct {
	// Enabled controls whether the daemon manages a Dolt server.
	Enabled bool `json:"enabled"`

	// External indicates the server is externally managed (daemon monitors only).
	External bool `json:"external,omitempty"`

	// Port and Host are the town's Dolt endpoint, filled from
	// config.ResolveDoltEndpoint when the daemon builds its server manager.
	// daemon.json may still carry them, but the values there are ignored
	// (gt-y3pgh.9): mayor/town.json "dolt" is the one source.
	Port int    `json:"port,omitempty"`
	Host string `json:"host,omitempty"`

	// User is the MySQL user name (default root).
	User string `json:"user,omitempty"`

	// Password is the MySQL password. Empty means no password.
	Password string `json:"password,omitempty"`

	// DataDir is the directory containing Dolt databases.
	// Each subdirectory becomes a database.
	DataDir string `json:"data_dir,omitempty"`

	// LogFile is the path to the Dolt server log file.
	LogFile string `json:"log_file,omitempty"`

	// AutoRestart decides whether the manager itself brings a crashed or
	// unhealthy server back up. Nil means on; false leaves it as the check
	// found it and raises the alert alone. A server that is simply not
	// running is still started: that is a start, not a restart (gt-gqftr).
	AutoRestart *bool `json:"auto_restart,omitempty"`

	// RestartDelayStr is the wait before the first restart after a crash
	// (default "5s"); it doubles per restart, up to MaxRestartDelayStr. The
	// five duration knobs take a string; a bare number is a type error
	// rather than a nanosecond count (gt-gqftr). An unparseable or
	// non-positive string reads as the default.
	RestartDelayStr string `json:"restart_delay,omitempty"`

	// MaxRestartDelayStr caps the backoff delay (default "5m").
	MaxRestartDelayStr string `json:"max_restart_delay,omitempty"`

	// MaxRestartsInWindow is the maximum number of restarts allowed within
	// RestartWindowStr before escalating instead of retrying (default 5).
	MaxRestartsInWindow int `json:"max_restarts_in_window,omitempty"`

	// RestartWindowStr is the time window for counting restarts (default "10m").
	RestartWindowStr string `json:"restart_window,omitempty"`

	// HealthyResetIntervalStr is how long the server must stay healthy before
	// the backoff counter resets (default "5m").
	HealthyResetIntervalStr string `json:"healthy_reset_interval,omitempty"`

	// HealthCheckIntervalStr is how often to run the Dolt health check,
	// independent of the general daemon heartbeat, so a crash is seen within
	// seconds of it happening (default "30s").
	HealthCheckIntervalStr string `json:"health_check_interval,omitempty"`
}

// The dolt_server knobs' defaults, read through the accessors below. They live
// here rather than at the call sites so a block that omits a key cannot fall
// back to something else per caller (gt-gqftr).
const (
	DefaultDoltRestartDelay         = 5 * time.Second
	DefaultDoltMaxRestartDelay      = 5 * time.Minute
	DefaultDoltRestartWindow        = 10 * time.Minute
	DefaultDoltHealthyResetInterval = 5 * time.Minute
	DefaultDoltHealthCheckInterval  = 30 * time.Second
)

// AutoRestartEnabled reports whether the manager restarts the server itself; an
// absent key means it does.
func (c *DoltServerConfig) AutoRestartEnabled() bool {
	return c == nil || c.AutoRestart == nil || *c.AutoRestart
}

// RestartDelay returns the wait before the first restart after a crash.
func (c *DoltServerConfig) RestartDelay() time.Duration {
	if c == nil {
		return DefaultDoltRestartDelay
	}
	return positiveDurationOrDefault(c.RestartDelayStr, DefaultDoltRestartDelay)
}

// MaxRestartDelay returns the cap on the backoff delay.
func (c *DoltServerConfig) MaxRestartDelay() time.Duration {
	if c == nil {
		return DefaultDoltMaxRestartDelay
	}
	return positiveDurationOrDefault(c.MaxRestartDelayStr, DefaultDoltMaxRestartDelay)
}

// RestartWindow returns the window restarts are counted in.
func (c *DoltServerConfig) RestartWindow() time.Duration {
	if c == nil {
		return DefaultDoltRestartWindow
	}
	return positiveDurationOrDefault(c.RestartWindowStr, DefaultDoltRestartWindow)
}

// HealthyResetInterval returns how long the server must stay healthy before the
// backoff counter resets.
func (c *DoltServerConfig) HealthyResetInterval() time.Duration {
	if c == nil {
		return DefaultDoltHealthyResetInterval
	}
	return positiveDurationOrDefault(c.HealthyResetIntervalStr, DefaultDoltHealthyResetInterval)
}

// HealthCheckInterval returns how often the Dolt health check runs.
func (c *DoltServerConfig) HealthCheckInterval() time.Duration {
	if c == nil {
		return DefaultDoltHealthCheckInterval
	}
	return positiveDurationOrDefault(c.HealthCheckIntervalStr, DefaultDoltHealthCheckInterval)
}

// JsonlGitBackupConfig holds configuration for the jsonl_git_backup patrol.
// This patrol exports issues to JSONL files, scrubs ephemeral data, and pushes to a git repo.
type JsonlGitBackupConfig struct {
	// Enabled controls whether JSONL git backup runs.
	Enabled bool `json:"enabled"`

	// IntervalStr is how often to run, as a string (e.g., "15m").
	IntervalStr string `json:"interval,omitempty"`

	// Databases lists specific database names to export.
	// If empty, auto-discovers from dolt server.
	Databases []string `json:"databases,omitempty"`

	// GitRepo is the path to the git repository for backup.
	// Default: ~/.dolt-archive/git
	GitRepo string `json:"git_repo,omitempty"`

	// Scrub controls whether ephemeral data is filtered out.
	// Default: true
	Scrub *bool `json:"scrub,omitempty"`

	// SpikeThreshold is the maximum allowed percentage change in record counts
	// between consecutive exports. If the delta exceeds this threshold (in either
	// direction), the export is halted and escalated. Default: 0.50 (50%).
	SpikeThreshold *float64 `json:"spike_threshold,omitempty"`

	// SpikeFloor is the record count a database's baseline must reach before a
	// jump (a rise in records) is judged. A database with fewer records swings
	// past any ratio on a handful of them, so below the floor a jump is exported
	// without a spike check. Drops are judged at any size: a lost export must
	// never pass as small. 0 judges every jump, the behavior before the floor
	// existed; unset or negative uses the default (500 records).
	SpikeFloor *int `json:"spike_floor,omitempty"`

	// SpikeGrowthCap is the number of records a jump under spike_floor may add
	// before it is judged anyway, so a bulk load into a small database still
	// halts. 0 judges every jump under the floor; unset or negative uses the
	// default (2000 records).
	SpikeGrowthCap *int `json:"spike_growth_cap,omitempty"`
}

// WispReaperConfig holds configuration for the wisp_reaper patrol.
type WispReaperConfig struct {
	Enabled      bool     `json:"enabled"`
	DryRun       bool     `json:"dry_run,omitempty"`
	IntervalStr  string   `json:"interval,omitempty"`
	MaxAgeStr    string   `json:"max_age,omitempty"`
	DeleteAgeStr string   `json:"delete_age,omitempty"`
	Databases    []string `json:"databases,omitempty"`

	// StaleIssueAgeStr overrides how long an issue may sit untouched before
	// auto-close (e.g. "720h" or "30d"). Empty means defaultStaleIssueAge.
	StaleIssueAgeStr string `json:"stale_issue_age,omitempty"`

	// AutoClose disarms ONLY the stale-issue auto-close step, leaving reap and
	// purge running — the point of a dedicated knob (gt-2qzr), since dry_run
	// pauses the whole patrol. nil means unset: the dog path keeps its default
	// behavior while the inline fallback stays disarmed.
	AutoClose *bool `json:"auto_close,omitempty"`

	// EventsRetentionStr turns on events retention (e.g. "30d", "720h"): rows
	// of the events table older than it are deleted in counted batches, and only
	// those the events archive has already written out (gt-2i850). A database
	// with no archive watermark deletes nothing. Empty leaves the step off
	// (gt-hk21d, opt-in because deleting audit rows is the operator's call).
	EventsRetentionStr string `json:"events_retention,omitempty"`

	// ExtraBeadsRoots are directories searched for a database's beads
	// directory after the town root, so the reaper can reach a workspace
	// outside the town (the claude database lives in the ~/.claude
	// workspace). Empty searches the town alone. Read it through
	// ParseExtraBeadsRoots, which refuses a relative path (gt-33etw).
	ExtraBeadsRoots []string `json:"extra_beads_roots,omitempty"`
}

// maxDayCount is the most whole days a time.Duration holds. A larger day count
// wraps the multiplication into a different duration, so ParseAgeDuration
// refuses it rather than return an age the operator did not ask for.
const maxDayCount = int64(math.MaxInt64) / int64(24*time.Hour)

// ParseAgeDuration parses an age string, accepting the day suffix the retired
// mol-dog-reaper formula emitted for its 30d default (gt-2qzr). time.ParseDuration
// rejects "30d" as "unknown unit d".
func ParseAgeDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.ParseInt(strings.TrimSpace(days), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid day suffix in %q: %w", s, err)
		}
		if n > maxDayCount || n < -maxDayCount {
			return 0, fmt.Errorf("day count in %q is out of range", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}

// EventsRetention parses events_retention: zero (with no error) means the step
// is off, and a value that is set but unusable is refused rather than read as
// off or as a delete-everything pass.
func (c *WispReaperConfig) EventsRetention() (time.Duration, error) {
	if c == nil || strings.TrimSpace(c.EventsRetentionStr) == "" {
		return 0, nil
	}
	d, err := ParseAgeDuration(c.EventsRetentionStr)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("patrols.wisp_reaper.events_retention = %q: want a positive age such as %q",
			c.EventsRetentionStr, "30d")
	}
	return d, nil
}

// ParseExtraBeadsRoots parses extra_beads_roots: nil (with no error) means the
// town root is the only place searched. A set entry that is empty or not an
// absolute path is refused rather than skipped: a relative root is resolved
// against the daemon's working directory, not the operator's, so it would
// silently search a tree nobody meant while the databases it was added for
// still had no writer (gt-33etw).
func (c *WispReaperConfig) ParseExtraBeadsRoots() ([]string, error) {
	if c == nil || len(c.ExtraBeadsRoots) == 0 {
		return nil, nil
	}
	roots := make([]string, 0, len(c.ExtraBeadsRoots))
	for _, root := range c.ExtraBeadsRoots {
		root = strings.TrimSpace(root)
		if root == "" {
			return nil, fmt.Errorf("patrols.wisp_reaper.extra_beads_roots holds an empty entry: want an absolute directory path")
		}
		if !filepath.IsAbs(root) {
			return nil, fmt.Errorf("patrols.wisp_reaper.extra_beads_roots = %q: want an absolute path", root)
		}
		roots = append(roots, filepath.Clean(root))
	}
	return roots, nil
}

// DoctorDogConfig holds configuration for the doctor_dog patrol.
type DoctorDogConfig struct {
	// Enabled controls whether the doctor dog runs.
	Enabled bool `json:"enabled"`

	// IntervalStr is how often to run, as a string (e.g., "5m").
	IntervalStr string `json:"interval,omitempty"`

	// Databases lists the expected production databases.
	// If empty, uses the default set.
	Databases []string `json:"databases,omitempty"`

	// Advisory thresholds — when exceeded, recommendations are added to the report.
	// Operators read the report and decide what actions to take.
	// Zero values mean "use default".

	// LatencyAlertMs: latency threshold in ms. Default: 5000 (5s).
	LatencyAlertMs float64 `json:"latency_alert_ms,omitempty"`

	// OrphanAlertCount: database count threshold. Default: 20.
	OrphanAlertCount int `json:"orphan_alert_count,omitempty"`

	// BackupStaleSeconds: nightly backup age threshold in seconds. Default: 129600 (36h).
	BackupStaleSeconds float64 `json:"backup_stale_seconds,omitempty"`
}

// CompactorDogConfig holds configuration for the compactor_dog patrol.
type CompactorDogConfig struct {
	Enabled     bool   `json:"enabled"`
	IntervalStr string `json:"interval,omitempty"`
	// Threshold is the minimum commit count before this patrol escalates.
	// The daemon monitors and escalates — it does not compact. Defaults to
	// 2000; see daemon.DefaultCompactorCommitThreshold.
	Threshold int `json:"threshold,omitempty"`
	// Databases lists specific database names to check.
	// If empty, falls back to wisp_reaper config, then auto-discovery.
	Databases []string `json:"databases,omitempty"`

	// Deprecated: has no effect. The daemon patrol no longer compacts, so there
	// is no mode to select. Rewriting history is an offline operator
	// procedure (docs/dolt-history-offline.md). The field is still parsed so that
	// a stale daemon.json value is reported rather than silently dropped.
	Mode string `json:"mode,omitempty"`
	// Deprecated: has no effect. The daemon patrol no longer compacts, so there
	// is no recent history to preserve. See Mode.
	KeepRecent int `json:"keep_recent,omitempty"`
}

// WorkspaceReconcileConfig holds the bd gateway workspace reconcile's settings.
// Unset takes the default interval; the reconcile itself runs only when the
// daemon's environment names a gateway.
type WorkspaceReconcileConfig struct {
	// Enabled turns the reconcile off when set to false. Nil means on, so a
	// block that tunes only "interval" does not switch it off. The profile for a
	// rehearsal pod writes false here, and the daemon then pushes nothing.
	Enabled *bool `json:"enabled,omitempty"`

	// IntervalStr is how often to re-push, as a duration string. Unset takes
	// DefaultWorkspaceReconcileInterval; a refused value is logged and that
	// default is used for the wait.
	IntervalStr string `json:"interval,omitempty"`
}

// CheckpointDogConfig holds configuration for the checkpoint_dog patrol.
type CheckpointDogConfig struct {
	// Enabled controls whether the checkpoint dog runs.
	Enabled bool `json:"enabled"`

	// IntervalStr is how often to run, as a string (e.g., "10m").
	IntervalStr string `json:"interval,omitempty"`
}

// OverrunGuardConfig holds configuration for the overrun_guard patrol, which
// nudges a polecat once when its bead runs long and stops the session when it
// runs over. Off unless Enabled is true.
type OverrunGuardConfig struct {
	// Enabled controls whether the overrun guard runs.
	Enabled bool `json:"enabled"`

	// IntervalStr is how often to run, as a string (e.g., "1m"). Default 1m.
	IntervalStr string `json:"interval,omitempty"`

	// NudgeAfter is how long after a bead was slung to its seat the one split
	// nudge goes out (e.g., "12m"). Default 12m.
	NudgeAfter string `json:"nudge_after,omitempty"`

	// StopAfter is how long after the sling the seat is stopped (e.g., "20m").
	// Default 20m.
	StopAfter string `json:"stop_after,omitempty"`

	// ScheduledStopAfter is how long after the sling a seat on a scheduled
	// run (a bead labeled scheduled:<name>) is stopped (e.g., "60m"). Those
	// runs are judged by this limit alone, not by NudgeAfter or StopAfter.
	// Default 60m; "0" never stops them. A negative or unparseable value loads
	// with a warning and is kept as written; the guard uses the default, and
	// saving it is refused.
	ScheduledStopAfter string `json:"scheduled_stop_after,omitempty"`

	// GateAllowance is the ceiling on the gate time one sling may bank
	// against the guard's stop clock, as a duration (e.g., "5m"). Unset or
	// empty means twice StopAfter — the ceiling gt-vfwuc chose for the devops
	// suite's 10 to 25 minute gate. "0" banks no gate time: a seat inside its
	// own gate counts as working. A negative or unparseable value loads with a
	// warning and is kept as written; the guard uses twice StopAfter, and
	// saving it is refused.
	GateAllowance string `json:"gate_allowance,omitempty"`

	// SplitAddedLines is the runaway-bead tripwire: once the mark has gone out,
	// a seat whose clone has added at least this many lines is stopped early
	// and its bead handed back to be split (gt-1eg5u3). Zero or absent is off.
	// A negative value loads with a warning and is kept as written; the guard
	// reads it as off, and saving it is refused. Read it through
	// SplitAddedLinesOrOff.
	SplitAddedLines int `json:"split_added_lines,omitempty"`

	// DryRun logs what a stop would do and sends nothing.
	DryRun bool `json:"dry_run,omitempty"`
}

// SplitAddedLinesOrOff returns the runaway-bead tripwire's line count, or 0
// (off) when the block is nil or sets none: an absent key, an explicit 0 and
// the negative value the loader warns about all read as off (gt-1eg5u3).
func (c *OverrunGuardConfig) SplitAddedLinesOrOff() int {
	if c == nil || c.SplitAddedLines <= 0 {
		return 0
	}
	return c.SplitAddedLines
}

// ScheduledMaintenanceConfig holds configuration for the scheduled_maintenance
// patrol, the town's one Dolt GC actor: the reconciler starts a cycle when a
// duty is due, the window key is retired, and the schedule is fixed by policy
// (gt-8z769.3).
type ScheduledMaintenanceConfig struct {
	// Enabled controls whether scheduled maintenance runs.
	Enabled bool `json:"enabled"`

	// Window is retired: no window is read. The key still loads, and the load
	// warns that it is ignored (warnMaintenanceWindow).
	Window string `json:"window,omitempty"`

	// ArchiveDir is where the history archive writes each database's new
	// dolt_log commits and events rows as gzip CSV, one file per database per
	// UTC day (gt-7nxj4). Empty turns archiving off. Read it through
	// ParseArchiveDir, which refuses a relative path.
	ArchiveDir string `json:"archive_dir,omitempty"`

	// TownStateBackupRoot is where the nightly town-state backup writes its
	// dated nights (internal/daemon/town_state_nightly.go, gt-5dgbcy). A nil
	// pointer is the key left out of a present section: the step alerts rather
	// than reads it as off, so a backup that does nothing because nobody set
	// its root is never silent. A pointer to the empty string turns the step
	// off deliberately. The daemon refuses a relative path, as ParseArchiveDir
	// refuses one, since a root resolved against the daemon's working directory
	// is a backup nobody can find.
	TownStateBackupRoot *string `json:"town_state_backup_root,omitempty"`

	// ArchiveCommitLimit bounds one maintenance run's dolt_log read per
	// database, so a first export against a whole history writes a bounded
	// batch and the next run reads the rest (gt-s6srv). Nil or zero means
	// DefaultArchiveCommitLimit; read it through ParseArchiveCommitLimit,
	// which refuses a negative value and one above MaxArchiveLimit.
	ArchiveCommitLimit *int `json:"archive_commit_limit,omitempty"`

	// ArchiveEventsLimit bounds one maintenance run's events read per
	// database, the same way ArchiveCommitLimit bounds dolt_log; the read
	// already skips the ids the watermark holds, so the bound counts fresh
	// rows (gt-s6srv). Nil or zero means DefaultArchiveEventsLimit; read it
	// through ParseArchiveEventsLimit, which refuses a negative value and one
	// above MaxArchiveLimit.
	ArchiveEventsLimit *int `json:"archive_events_limit,omitempty"`

	// ArchiveBudget bounds how long one maintenance cycle keeps taking archive
	// batches: each database's commits and events keep going in limit-sized
	// batches until nothing more is behind or this budget ends, so a database
	// that is many batches behind catches up within one cycle (gt-o4sk8.1). A
	// Go duration string, e.g. "10m". Empty means DefaultArchiveBudget; read it
	// through ParseArchiveBudget, which refuses a value below MinArchiveBudget,
	// one above MaxArchiveBudget, and one it cannot parse.
	ArchiveBudget string `json:"archive_budget,omitempty"`

	// Squash is the rolling history squash's settings: which databases it may
	// squash and when a trigger makes a run due. Absent or disabled means the
	// daemon builds no squash step; read it through ParseSquash, which returns
	// its defaults and refuses a value out of bounds (gt-f1or4z).
	Squash *SquashConfig `json:"squash,omitempty"`

	// Deprecated: have no effect. They configured the retired monitor,
	// flatten and size-triggered gc modes. They are still parsed so a live
	// daemon.json that carries them decodes strictly, and the daemon logs
	// that they are ignored rather than dropping them silently.
	Interval      string   `json:"interval,omitempty"`
	Threshold     *int     `json:"threshold,omitempty"`
	Mode          string   `json:"mode,omitempty"`
	GCMinBytes    *int64   `json:"gc_min_bytes,omitempty"`
	GCGrowthRatio *float64 `json:"gc_growth_ratio,omitempty"`
}

// MaintenanceArchiveDirKey is the history archive's setting as it appears in
// daemon.json, the path the daemon's logs and escalations tell an operator to
// fix (gt-7nxj4). It is not yet a `gt config set maintenance.*` key.
const MaintenanceArchiveDirKey = "patrols.scheduled_maintenance.archive_dir"

// The history archive's per-run batch bounds as they appear in daemon.json, the
// paths the daemon's logs and escalations tell an operator to fix (gt-s6srv).
const (
	MaintenanceArchiveCommitLimitKey = "patrols.scheduled_maintenance.archive_commit_limit"
	MaintenanceArchiveEventsLimitKey = "patrols.scheduled_maintenance.archive_events_limit"
)

// MaintenanceArchiveBudgetKey is the history archive's time budget as it
// appears in daemon.json, the path the daemon's logs and escalations tell an
// operator to fix (gt-o4sk8.1).
const MaintenanceArchiveBudgetKey = "patrols.scheduled_maintenance.archive_budget"

// MaintenanceTownStateBackupRootKey is the nightly town-state backup's root as
// it appears in daemon.json, the setting the daemon's log and alert name when
// the step cannot run (gt-5dgbcy).
const MaintenanceTownStateBackupRootKey = "patrols.scheduled_maintenance.town_state_backup_root"

// DefaultArchiveBudget is how long one archive step keeps taking batches when
// archive_budget is unset: long enough for a database a few batches behind to
// catch up in one nightly cycle, short enough to leave the backup and gc room
// in the step's 30-minute timeout (gt-o4sk8.1).
const DefaultArchiveBudget = 10 * time.Minute

// MinArchiveBudget and MaxArchiveBudget bound archive_budget: a budget shorter
// than one limit-sized batch can take would rarely allow a second one, and the
// archive step's own timeout is 30 minutes, so a longer one could never be
// spent (gt-o4sk8.1).
const (
	MinArchiveBudget = time.Minute
	MaxArchiveBudget = 30 * time.Minute
)

// The unset and zero reading of each batch bound: one run reads at most this
// many rows per database, which is the behavior before the settings existed
// (gt-s6srv).
const (
	DefaultArchiveCommitLimit = 5000
	DefaultArchiveEventsLimit = 5000
)

// MaxArchiveLimit caps either batch bound so a mis-typed value cannot make one
// maintenance run hold a whole table in memory (gt-s6srv).
const MaxArchiveLimit = 1_000_000

// The squash block's settings as they appear in daemon.json, the paths the
// daemon's logs and escalations tell an operator to fix (gt-f1or4z).
const (
	SquashEnabledKey               = "patrols.scheduled_maintenance.squash.enabled"
	SquashDatabasesKey             = "patrols.scheduled_maintenance.squash.databases"
	SquashKeepDaysKey              = "patrols.scheduled_maintenance.squash.keep_days"
	SquashTriggerBackupBytesKey    = "patrols.scheduled_maintenance.squash.trigger_backup_bytes"
	SquashTriggerBackupDurationKey = "patrols.scheduled_maintenance.squash.trigger_backup_duration"
	SquashTriggerQueryP95Key       = "patrols.scheduled_maintenance.squash.trigger_query_p95"
	SquashRetainKey                = "patrols.scheduled_maintenance.squash.retain"
	SquashMaxRuntimeKey            = "patrols.scheduled_maintenance.squash.max_runtime"
)

// DefaultSquashKeepDays is the history window a squash keeps: commits older
// than this many days are squashed into the initial commit (gt-f1or4z).
const DefaultSquashKeepDays = 7

// The three triggers' defaults: a run is due when the last nightly backup is
// larger than this many bytes, takes longer than this, or the bd-style query
// p95 is above this (gt-f1or4z).
const (
	DefaultSquashTriggerBackupBytes    int64 = 5 << 30
	DefaultSquashTriggerBackupDuration       = 5 * time.Minute
	DefaultSquashTriggerQueryP95             = 200 * time.Millisecond
)

// DefaultSquashRetain is how long main-pre-squash is kept before the second
// verification may drop it, and DefaultSquashMaxRuntime how long one run may
// last before the next daily check recovers it by state (gt-f1or4z).
const (
	DefaultSquashRetain     = 48 * time.Hour
	DefaultSquashMaxRuntime = 30 * time.Minute
)

// The squash block's bounds. keep_days below a day would squash history the
// archive cannot have reached yet, and above a year is a unit mistake that
// would archive a decade before the cut (gt-f1or4z).
const (
	MinSquashKeepDays = 1
	MaxSquashKeepDays = 365
)

// A trigger below the bound would have tripped on the previous run too, so it
// would squash every day; one above the ceiling is a threshold the daily check
// cannot reach. Neither does what the operator wrote, so both are refused; the
// bytes ceiling also catches a value written in the wrong unit (gt-f1or4z).
const (
	MinSquashTriggerBackupBytes int64 = 1
	MaxSquashTriggerBackupBytes int64 = 1 << 40
	MinSquashTriggerDuration          = time.Millisecond
	MaxSquashTriggerDuration          = 24 * time.Hour
)

// MinSquashRetain keeps the safety window long enough to notice a bad swap
// before the old history is dropped; MaxSquashRetain is the longest anyone
// needs it, since the space a squash frees is the point of the run. A
// max_runtime below the bound cannot finish one rebase, and above it the run
// is stuck rather than slow (gt-f1or4z).
const (
	MinSquashRetain = time.Hour
	MaxSquashRetain = 7 * 24 * time.Hour

	MinSquashMaxRuntime = 5 * time.Minute
	MaxSquashMaxRuntime = 2 * time.Hour
)

// ParseArchiveDir returns the history archive's directory: empty (with no
// error) means archiving is off. A set entry that is not an absolute path is
// refused rather than resolved against the daemon's working directory, which is
// not the operator's, so the history would land in a tree nobody meant
// (gt-7nxj4).
func (c *ScheduledMaintenanceConfig) ParseArchiveDir() (string, error) {
	if c == nil {
		return "", nil
	}
	dir := strings.TrimSpace(c.ArchiveDir)
	if dir == "" {
		return "", nil
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("%s = %q: want an absolute path", MaintenanceArchiveDirKey, dir)
	}
	return filepath.Clean(dir), nil
}

// ParseArchiveCommitLimit returns the configured per-run dolt_log bound. An
// absent section, nil receiver, or zero setting reads DefaultArchiveCommitLimit.
func (c *ScheduledMaintenanceConfig) ParseArchiveCommitLimit() (int, error) {
	if c == nil {
		return DefaultArchiveCommitLimit, nil
	}
	return parseArchiveLimit(MaintenanceArchiveCommitLimitKey, c.ArchiveCommitLimit, DefaultArchiveCommitLimit)
}

// ParseArchiveEventsLimit returns the configured per-run events bound. An
// absent section, nil receiver, or zero setting reads DefaultArchiveEventsLimit.
func (c *ScheduledMaintenanceConfig) ParseArchiveEventsLimit() (int, error) {
	if c == nil {
		return DefaultArchiveEventsLimit, nil
	}
	return parseArchiveLimit(MaintenanceArchiveEventsLimitKey, c.ArchiveEventsLimit, DefaultArchiveEventsLimit)
}

// ParseArchiveBudget returns how long one archive step may keep taking batches
// after a limit-sized one. An absent section, nil receiver, or empty setting
// reads DefaultArchiveBudget. A duration that does not parse, or one outside
// MinArchiveBudget to MaxArchiveBudget, is refused rather than clamped, and the
// error names the daemon.json key so the operator can fix the entry it came
// from (gt-o4sk8.1).
func (c *ScheduledMaintenanceConfig) ParseArchiveBudget() (time.Duration, error) {
	if c == nil {
		return DefaultArchiveBudget, nil
	}
	setting := strings.TrimSpace(c.ArchiveBudget)
	if setting == "" {
		return DefaultArchiveBudget, nil
	}
	budget, err := time.ParseDuration(setting)
	if err != nil {
		return 0, fmt.Errorf("%s = %q: want a Go duration such as 10m: %w", MaintenanceArchiveBudgetKey, setting, err)
	}
	if budget < MinArchiveBudget || budget > MaxArchiveBudget {
		return 0, fmt.Errorf("%s = %q: want a duration from %s to %s",
			MaintenanceArchiveBudgetKey, setting, MinArchiveBudget, MaxArchiveBudget)
	}
	return budget, nil
}

// parseArchiveLimit reads one batch bound. Nil and zero keep def; a negative
// value or one above MaxArchiveLimit is refused rather than clamped, and the
// error names the daemon.json key so the operator can fix the entry it came
// from (gt-s6srv).
func parseArchiveLimit(key string, v *int, def int) (int, error) {
	if v == nil || *v == 0 {
		return def, nil
	}
	if *v < 0 || *v > MaxArchiveLimit {
		return 0, fmt.Errorf("%s = %d: want 0 (the default) or a value from 1 to %d", key, *v, MaxArchiveLimit)
	}
	return *v, nil
}

// ReconcilerConfig is the daemon.patrols.reconciler block: how often the
// reconciler patrol runs and the freshness limits it judges each maintenance
// duty by (gt-709ssw). The patrol replaces each duty's hidden schedule — the
// 03:00 maintenance window, the weekly gc's 164 hours, the backup's 25-hour
// catch-up — with one rule: a duty is due when the age of its last good result
// passes its limit, and overdue once its grace has passed too. An absent block
// leaves the patrol off; an unset key reads the DefaultReconciler constant
// below, and a key out of range is refused rather than clamped.
type ReconcilerConfig struct {
	// Enabled turns the patrol on. Absent means off: a pass reads Dolt over
	// SQL and the town's files, so a town asks for it.
	Enabled bool `json:"enabled"`

	// Shadow makes a pass judge and log its duties without acting on them.
	// Nil reads true, so the reconciler ships observing; only an explicit
	// false is live (gt-pwuv30). Read it through ParseShadow.
	Shadow *bool `json:"shadow,omitempty"`

	// Interval is how often a pass runs, as a Go duration. Empty means
	// DefaultReconcilerInterval; ParseInterval refuses one out of range.
	Interval string `json:"interval,omitempty"`

	// Grace is how long a duty may sit past its limit before a pass calls it
	// overdue rather than due, as a Go duration. Empty means
	// DefaultReconcilerGrace; ParseGrace refuses one out of range.
	Grace string `json:"grace,omitempty"`

	// BackupLimit is how old the newest complete backup night may be before
	// the backup duty is due, as a Go duration. Empty means
	// DefaultReconcilerBackupLimit; ParseLimit(ReconcilerDutyBackup) refuses
	// one out of range.
	BackupLimit string `json:"backup_limit,omitempty"`

	// ArchiveLimit is how old the newest dolt-log archive file may be before
	// the archive duty is due, as a Go duration. Empty means
	// DefaultReconcilerArchiveLimit; ParseLimit(ReconcilerDutyArchive) refuses
	// one out of range.
	ArchiveLimit string `json:"archive_limit,omitempty"`

	// GCLimit is how old a database's last full gc may be before its gc duty
	// is due, as a Go duration. Empty means DefaultReconcilerGCLimit;
	// ParseLimit(ReconcilerDutyGC) refuses one out of range.
	GCLimit string `json:"gc_limit,omitempty"`

	// TownStateLimit is how old the newest town-state night may be before the
	// town-state duty is due, as a Go duration. Empty means
	// DefaultReconcilerTownStateLimit; ParseLimit(ReconcilerDutyTownState)
	// refuses one out of range.
	TownStateLimit string `json:"town_state_limit,omitempty"`
}

// The reconciler duty names ParseLimit reads a limit for, and the daemon.json
// keys its refusals name (gt-709ssw).
const (
	ReconcilerDutyBackup    = "backup"
	ReconcilerDutyArchive   = "archive"
	ReconcilerDutyGC        = "gc"
	ReconcilerDutyTownState = "town_state"

	ReconcilerIntervalKey       = "patrols.reconciler.interval"
	ReconcilerGraceKey          = "patrols.reconciler.grace"
	ReconcilerBackupLimitKey    = "patrols.reconciler.backup_limit"
	ReconcilerArchiveLimitKey   = "patrols.reconciler.archive_limit"
	ReconcilerGCLimitKey        = "patrols.reconciler.gc_limit"
	ReconcilerTownStateLimitKey = "patrols.reconciler.town_state_limit"
)

// The reconciler's defaults when a key is unset. The limits sit just above the
// cadence each duty shipped with: the nightly runs are daily, so 24 hours; the
// gc is the weekly maintenanceGCWeekly (7 days minus its 4-hour catch-up
// margin), so 164 hours (gt-709ssw).
const (
	DefaultReconcilerInterval       = 5 * time.Minute
	DefaultReconcilerGrace          = 2 * time.Hour
	DefaultReconcilerBackupLimit    = 24 * time.Hour
	DefaultReconcilerArchiveLimit   = 24 * time.Hour
	DefaultReconcilerGCLimit        = 164 * time.Hour
	DefaultReconcilerTownStateLimit = 24 * time.Hour
)

// The reconciler's bounds: a pass under a minute reads Dolt more often than any
// duty can change, and one over an hour lets a stalled pass hide from the
// health check that judges it by this interval; a grace under a minute is a
// window no scheduled duty can land in, and over a week delays the alarm past
// several nightly runs; a limit under an hour calls a nightly duty overdue
// between passes, and over 30 days hides a duty dead for a month (gt-709ssw).
const (
	MinReconcilerInterval = time.Minute
	MaxReconcilerInterval = time.Hour
	MinReconcilerGrace    = time.Minute
	MaxReconcilerGrace    = 7 * 24 * time.Hour
	MinReconcilerLimit    = time.Hour
	MaxReconcilerLimit    = 30 * 24 * time.Hour
)

// ParseShadow reports whether a pass only judges and logs its duties. A nil
// receiver, an absent block, and an unset key all read true; only an explicit
// false is live (gt-709ssw).
func (c *ReconcilerConfig) ParseShadow() bool {
	return c == nil || c.Shadow == nil || *c.Shadow
}

// ParseInterval returns how often a pass runs. A nil receiver or empty setting
// reads DefaultReconcilerInterval; a duration that does not parse, or one
// outside MinReconcilerInterval to MaxReconcilerInterval, is refused rather
// than clamped, and the error names the daemon.json key (gt-709ssw).
func (c *ReconcilerConfig) ParseInterval() (time.Duration, error) {
	if c == nil {
		return DefaultReconcilerInterval, nil
	}
	return parseReconcilerDuration(ReconcilerIntervalKey, c.Interval,
		DefaultReconcilerInterval, MinReconcilerInterval, MaxReconcilerInterval)
}

// ParseGrace returns how long a duty may sit past its limit before a pass calls
// it overdue. A nil receiver or empty setting reads DefaultReconcilerGrace; a
// duration out of range or unparseable is refused, naming the key (gt-709ssw).
func (c *ReconcilerConfig) ParseGrace() (time.Duration, error) {
	if c == nil {
		return DefaultReconcilerGrace, nil
	}
	return parseReconcilerDuration(ReconcilerGraceKey, c.Grace,
		DefaultReconcilerGrace, MinReconcilerGrace, MaxReconcilerGrace)
}

// ParseLimit returns how old duty's last good result may be before that duty is
// due. duty is one of the ReconcilerDuty names; any other name is refused,
// since a duty no pass grades has no limit to read. A nil receiver or empty
// setting reads that duty's default; a duration out of range or unparseable is
// refused, naming the duty's daemon.json key (gt-709ssw).
func (c *ReconcilerConfig) ParseLimit(duty string) (time.Duration, error) {
	if c == nil {
		c = &ReconcilerConfig{}
	}
	var key, setting string
	var def time.Duration
	switch duty {
	case ReconcilerDutyBackup:
		key, setting, def = ReconcilerBackupLimitKey, c.BackupLimit, DefaultReconcilerBackupLimit
	case ReconcilerDutyArchive:
		key, setting, def = ReconcilerArchiveLimitKey, c.ArchiveLimit, DefaultReconcilerArchiveLimit
	case ReconcilerDutyGC:
		key, setting, def = ReconcilerGCLimitKey, c.GCLimit, DefaultReconcilerGCLimit
	case ReconcilerDutyTownState:
		key, setting, def = ReconcilerTownStateLimitKey, c.TownStateLimit, DefaultReconcilerTownStateLimit
	default:
		return 0, fmt.Errorf("%q: unknown reconciler duty: want %s, %s, %s or %s",
			duty, ReconcilerDutyBackup, ReconcilerDutyArchive, ReconcilerDutyGC, ReconcilerDutyTownState)
	}
	return parseReconcilerDuration(key, setting, def, MinReconcilerLimit, MaxReconcilerLimit)
}

// parseReconcilerDuration reads one reconciler duration setting. An empty
// setting keeps def; one that does not parse, or falls outside min to max, is
// refused rather than clamped, and the error names the daemon.json key
// (gt-709ssw).
func parseReconcilerDuration(key, setting string, def, min, max time.Duration) (time.Duration, error) {
	setting = strings.TrimSpace(setting)
	if setting == "" {
		return def, nil
	}
	d, err := time.ParseDuration(setting)
	if err != nil {
		return 0, fmt.Errorf("%s = %q: want a Go duration such as %s: %w", key, setting, def, err)
	}
	if d < min || d > max {
		return 0, fmt.Errorf("%s = %q: want a duration from %s to %s", key, setting, min, max)
	}
	return d, nil
}

// SquashConfig is the daemon.patrols.scheduled_maintenance.squash block: the
// databases the rolling history squash may run on and the numbers that decide
// when a run is due. A key left unset reads the DefaultSquash constant in this
// file and a key set out of bounds is refused against the Min/Max constants
// beside it, so changing one here changes what every town defaults to or
// accepts (gt-f1or4z).
type SquashConfig struct {
	// Enabled turns the squash on. Absent means off, and the daemon then
	// builds no squash step.
	Enabled bool `json:"enabled"`

	// Databases names the databases a run may squash, one entry each. It is
	// required when Enabled is set: a step with no database would construct
	// and squash nothing. Read it through ParseSquash, which refuses an entry
	// that is empty, repeated, or outside the identifier shape.
	Databases []string `json:"databases,omitempty"`

	// KeepDays is the history window the squash keeps, in days. Nil or zero
	// means DefaultSquashKeepDays; read it through ParseSquash, which refuses
	// a value outside MinSquashKeepDays to MaxSquashKeepDays.
	KeepDays *int `json:"keep_days,omitempty"`

	// TriggerBackupBytes is the last nightly backup's size above which a run
	// is due. Nil or zero means DefaultSquashTriggerBackupBytes; read it
	// through ParseSquash, which refuses a value outside
	// MinSquashTriggerBackupBytes to MaxSquashTriggerBackupBytes.
	TriggerBackupBytes *int64 `json:"trigger_backup_bytes,omitempty"`

	// TriggerBackupDuration is the last nightly backup's duration above which
	// a run is due, as a Go duration. Empty means
	// DefaultSquashTriggerBackupDuration; read it through ParseSquash, which
	// refuses one that does not parse or falls outside its bounds.
	TriggerBackupDuration string `json:"trigger_backup_duration,omitempty"`

	// TriggerQueryP95 is the daemon's bd-style query p95 above which a run is
	// due, as a Go duration. Empty means DefaultSquashTriggerQueryP95; read it
	// through ParseSquash, which refuses one that does not parse or falls
	// outside its bounds.
	TriggerQueryP95 string `json:"trigger_query_p95,omitempty"`

	// Retain is how long main-pre-squash is kept before the second
	// verification may drop it, as a Go duration. Empty means
	// DefaultSquashRetain; read it through ParseSquash, which refuses one
	// outside its bounds.
	Retain string `json:"retain,omitempty"`

	// MaxRuntime is how long one run may last before it is abandoned and the
	// next daily check recovers it by state, as a Go duration. Empty means
	// DefaultSquashMaxRuntime; read it through ParseSquash, which refuses one
	// outside its bounds.
	MaxRuntime string `json:"max_runtime,omitempty"`
}

// squashDatabaseNameShape is the shape a databases entry must have: the
// letters, digits, underscore and hyphen internal/beadsql accepts for a
// database identifier before it splices one into SQL
// (internal/beadsql/statements.go). An entry carrying a quote, a backtick, a
// space or a path separator is refused here, before a run is built from it
// (gt-u53z9u).
var squashDatabaseNameShape = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// SquashSettings is SquashConfig parsed into the values a run reads.
type SquashSettings struct {
	Databases             []string
	KeepDays              int
	TriggerBackupBytes    int64
	TriggerBackupDuration time.Duration
	TriggerQueryP95       time.Duration
	Retain                time.Duration
	MaxRuntime            time.Duration
}

// ParseSquash returns the squash settings with the defaults applied. A nil
// receiver, an absent block, or Enabled false returns nil with no error: the
// daemon builds no squash step, and a value left in a block that is off is
// first read on the load that turns it on. Otherwise a value that does not
// parse or falls outside its bounds is refused rather than clamped, and the
// error names the daemon.json key, so an operator who mistypes an entry is
// told which one instead of getting a run with a bound they did not write
// (gt-f1or4z).
func (c *ScheduledMaintenanceConfig) ParseSquash() (*SquashSettings, error) {
	if c == nil || c.Squash == nil || !c.Squash.Enabled {
		return nil, nil
	}
	cfg := c.Squash
	s := &SquashSettings{
		KeepDays:           DefaultSquashKeepDays,
		TriggerBackupBytes: DefaultSquashTriggerBackupBytes,
	}

	// An enabled block with no database would construct a step that squashes
	// nothing, which reads as a clean run and is not one.
	dbs := make([]string, 0, len(cfg.Databases))
	seen := make(map[string]struct{}, len(cfg.Databases))
	for _, name := range cfg.Databases {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, fmt.Errorf("%s holds an empty entry: want a database name such as \"gt\"", SquashDatabasesKey)
		}
		if !squashDatabaseNameShape.MatchString(name) {
			return nil, fmt.Errorf("%s names %q: want a database name of letters, digits, underscore and hyphen, such as \"gt\"",
				SquashDatabasesKey, name)
		}
		if _, dup := seen[name]; dup {
			return nil, fmt.Errorf("%s names %q twice: want one entry per database", SquashDatabasesKey, name)
		}
		seen[name] = struct{}{}
		dbs = append(dbs, name)
	}
	if len(dbs) == 0 {
		return nil, fmt.Errorf("%s is empty: want the name of at least one database to squash", SquashDatabasesKey)
	}
	s.Databases = dbs

	if cfg.KeepDays != nil && *cfg.KeepDays != 0 {
		if *cfg.KeepDays < MinSquashKeepDays || *cfg.KeepDays > MaxSquashKeepDays {
			return nil, fmt.Errorf("%s = %d: want 0 (the %d-day default) or a value from %d to %d",
				SquashKeepDaysKey, *cfg.KeepDays, DefaultSquashKeepDays, MinSquashKeepDays, MaxSquashKeepDays)
		}
		s.KeepDays = *cfg.KeepDays
	}
	if cfg.TriggerBackupBytes != nil && *cfg.TriggerBackupBytes != 0 {
		if *cfg.TriggerBackupBytes < MinSquashTriggerBackupBytes || *cfg.TriggerBackupBytes > MaxSquashTriggerBackupBytes {
			return nil, fmt.Errorf("%s = %d: want 0 (the %d-byte default) or a value from %d to %d",
				SquashTriggerBackupBytesKey, *cfg.TriggerBackupBytes, DefaultSquashTriggerBackupBytes,
				MinSquashTriggerBackupBytes, MaxSquashTriggerBackupBytes)
		}
		s.TriggerBackupBytes = *cfg.TriggerBackupBytes
	}

	var err error
	if s.TriggerBackupDuration, err = parseBoundedDuration(SquashTriggerBackupDurationKey, cfg.TriggerBackupDuration,
		DefaultSquashTriggerBackupDuration, MinSquashTriggerDuration, MaxSquashTriggerDuration); err != nil {
		return nil, err
	}
	if s.TriggerQueryP95, err = parseBoundedDuration(SquashTriggerQueryP95Key, cfg.TriggerQueryP95,
		DefaultSquashTriggerQueryP95, MinSquashTriggerDuration, MaxSquashTriggerDuration); err != nil {
		return nil, err
	}
	if s.Retain, err = parseBoundedDuration(SquashRetainKey, cfg.Retain,
		DefaultSquashRetain, MinSquashRetain, MaxSquashRetain); err != nil {
		return nil, err
	}
	if s.MaxRuntime, err = parseBoundedDuration(SquashMaxRuntimeKey, cfg.MaxRuntime,
		DefaultSquashMaxRuntime, MinSquashMaxRuntime, MaxSquashMaxRuntime); err != nil {
		return nil, err
	}
	return s, nil
}

// DiskMaintenanceConfig configures the disk_maintenance patrol: the daily
// quiet-window run that plans, and in apply mode prunes, the town's registry
// (internal/daemon/disk_maintenance.go).
//
// The patrol is opt-in. Nothing runs unless Enabled is true, and it changes
// nothing unless Mode is "apply": disk maintenance deletes images, so a town
// that has not asked for it must not get it from a default.
type DiskMaintenanceConfig struct {
	Enabled  bool   `json:"enabled"`
	Interval string `json:"interval"` // "daily"
	Window   string `json:"window"`   // "04:30", local time
	Mode     string `json:"mode"`     // "dry_run" (default) | "apply"
	// CacheTrimInterval is how often the shared Go cache is trimmed, in any
	// window. Empty means DiskMaintenanceDefaultCacheTrimInterval.
	CacheTrimInterval string `json:"cache_trim_interval,omitempty"` // Go duration such as "2h"
	// CICacheTrimInterval is how often the CI runner's Go build cache is
	// trimmed, in any window. Empty means DiskMaintenanceDefaultCICacheTrimInterval.
	CICacheTrimInterval string `json:"ci_cache_trim_interval,omitempty"` // Go duration such as "1h"
	// CacheTrimEarlyPercent is the sandbox disk's used share at or above which
	// the shared cache trim runs before its interval is due. Nil means
	// DiskMaintenanceDefaultCacheTrimEarlyPercent; an explicit value outside
	// DiskMaintenanceMinCacheTrimEarlyPercent to DiskMaintenanceMaxCacheTrimEarlyPercent
	// is refused, never defaulted.
	CacheTrimEarlyPercent *int `json:"cache_trim_early_percent,omitempty"` // percent such as 75
	// CICacheMaxAge is how long an entry of that cache may go unwritten before
	// the trim removes it. Empty means DiskMaintenanceDefaultCICacheMaxAge.
	CICacheMaxAge string `json:"ci_cache_max_age,omitempty"` // Go duration such as "12h"
	// CICacheWarnBytes is the size above which a trim that removed nothing is an
	// attention item. Empty means DiskMaintenanceDefaultCICacheWarnBytes.
	CICacheWarnBytes string `json:"ci_cache_warn_bytes,omitempty"` // size such as "30GB"
	// CIGocacheCapBytes is the size cap for the ci-gocache volume, the CI
	// runner's Go build cache. Empty means DiskMaintenanceDefaultCIGocacheCapBytes.
	CIGocacheCapBytes string `json:"ci_gocache_cap_bytes,omitempty"` // size such as "40GB"
	// CIEnginePruneInterval is how often the CI runner's docker-in-docker engine
	// is pruned, in any window. Empty means DiskMaintenanceDefaultCIEnginePruneInterval.
	CIEnginePruneInterval string `json:"ci_engine_prune_interval,omitempty"` // Go duration such as "1h"
	// CIEnginePruneAge is how old an image must be before the engine prune
	// removes it when nothing uses it. Empty means DiskMaintenanceDefaultCIEnginePruneAge.
	CIEnginePruneAge string `json:"ci_engine_prune_age,omitempty"` // Go duration such as "48h"
	// CIEngineUnusedAge is how long a stopped container, an unused anonymous
	// volume and an unused build cache record may sit before the engine prune
	// removes them. Empty means DiskMaintenanceDefaultCIEngineUnusedAge; a value
	// under DiskMaintenanceMinCIEngineUnusedAge is refused, never read as the age.
	CIEngineUnusedAge string `json:"ci_engine_unused_age,omitempty"` // Go duration such as "6h"
	// CIEngineOrphanJobAge is how long a CI job container may run past its job
	// before the engine prune treats it as an orphan. Empty means
	// DiskMaintenanceDefaultCIEngineOrphanJobAge; a value under
	// DiskMaintenanceMinCIEngineOrphanJobAge is refused, never read as the age,
	// because the runner's own job limit must stay well under it.
	CIEngineOrphanJobAge string `json:"ci_engine_orphan_job_age,omitempty"` // Go duration such as "12h"
	// CIEnginePruneMaxPerKind bounds how many candidates of each kind one engine
	// prune run may remove; the rest wait for the next run. Nil means
	// DiskMaintenanceDefaultCIEnginePruneMaxPerKind; zero or less is refused,
	// never read as the cap.
	CIEnginePruneMaxPerKind *int `json:"ci_engine_prune_max_per_kind,omitempty"` // count such as 50
	// CIEngineCacheKeepBytes is the size the engine prune's build cache step
	// keeps at most, least recently used records going first, besides the
	// unused age above. Empty means DiskMaintenanceDefaultCIEngineCacheKeepBytes.
	CIEngineCacheKeepBytes string `json:"ci_engine_cache_keep_bytes,omitempty"` // size such as "10GB"
	// CIEngineKeepRepos names the image repositories the engine prune never
	// removes, an image also tagged with one included. ci-base's own rule is in
	// docs/guides/disk-maintenance.md. Nil means
	// DiskMaintenanceDefaultCIEngineKeepRepos; an explicit empty list is refused,
	// because it would leave the base images unprotected.
	CIEngineKeepRepos []string `json:"ci_engine_keep_repos,omitempty"`
	// SweepRunsPruneInterval is how often the tier-sweep output directories
	// under .runtime/sweep-runs/<rig> are planned for pruning, in any window.
	// Empty means DiskMaintenanceDefaultSweepRunsPruneInterval.
	SweepRunsPruneInterval string `json:"sweep_runs_prune_interval,omitempty"` // Go duration such as "6h"
	// SweepRunsKeep is how many of a rig's newest sweep run directories are
	// kept whatever their age. Nil means DiskMaintenanceDefaultSweepRunsKeep.
	SweepRunsKeep *int `json:"sweep_runs_keep,omitempty"` // count such as 30
	// SweepRunsMinAge is how old a sweep run directory must be before it may be
	// removed. Empty means DiskMaintenanceDefaultSweepRunsMinAge.
	SweepRunsMinAge string `json:"sweep_runs_min_age,omitempty"` // Go duration such as "72h"
	// ActionsRetention is the Forgejo Actions run retention step. Nil means the
	// step does not run at all; a block with enabled false is a dry run.
	ActionsRetention *DiskMaintenanceActionsRetention `json:"actions_retention,omitempty"`
	// Targets holds the targets with a cadence of their own. A target absent
	// here keeps the daily window.
	Targets map[string]DiskMaintenanceTarget `json:"targets,omitempty"`
}

// DiskMaintenanceActionsRetention is the Forgejo Actions run retention step. It
// deletes a repository's workflow runs older than Days, beyond its newest
// KeepNewest, through the landing bot's token. A run still in progress, and a
// run on the installed pair's green/ ref, is never deleted. Enabled false logs
// the plan and deletes nothing; a delete also needs the patrol's mode to be
// apply, since the patrol changes nothing outside apply.
type DiskMaintenanceActionsRetention struct {
	Enabled bool `json:"enabled"`
	// Days is how old a run must be before it may be deleted. Nil means
	// DiskMaintenanceDefaultActionsRetentionDays; zero or less is refused.
	Days *int `json:"days,omitempty"`
	// KeepNewest is how many of a repository's newest runs are kept whatever
	// their age. Nil means DiskMaintenanceDefaultActionsKeepNewest; zero or less
	// is refused.
	KeepNewest *int `json:"keep_newest,omitempty"`
}

// RetentionDays returns the age a run must reach before it may be deleted: the
// default when unset, and an error naming the setting for a value outside one to
// DiskMaintenanceMaxActionsRetentionDays. It never falls back to the default on
// an error.
func (c DiskMaintenanceActionsRetention) RetentionDays() (int, error) {
	if c.Days == nil {
		return DiskMaintenanceDefaultActionsRetentionDays, nil
	}
	if *c.Days < 1 || *c.Days > DiskMaintenanceMaxActionsRetentionDays {
		return 0, fmt.Errorf("patrols.disk_maintenance.actions_retention.days = %d: want from 1 to %d",
			*c.Days, DiskMaintenanceMaxActionsRetentionDays)
	}
	return *c.Days, nil
}

// RetentionKeepNewest returns how many of a repository's newest runs are kept:
// the default when unset, and an error naming the setting for a value below
// one. It never falls back to the default on an error.
func (c DiskMaintenanceActionsRetention) RetentionKeepNewest() (int, error) {
	if c.KeepNewest == nil {
		return DiskMaintenanceDefaultActionsKeepNewest, nil
	}
	if *c.KeepNewest < 1 {
		return 0, fmt.Errorf("patrols.disk_maintenance.actions_retention.keep_newest = %d: want at least 1", *c.KeepNewest)
	}
	return *c.KeepNewest, nil
}

// CacheTrimEvery returns the cadence the cache trim runs on: the default when
// the setting is empty, and an error naming the setting for a value the patrol
// cannot schedule. The error never falls back to the default (gt-gg9hv.24.2).
func (c DiskMaintenanceConfig) CacheTrimEvery() (time.Duration, error) {
	raw := c.CacheTrimInterval
	if raw == "" {
		raw = DiskMaintenanceDefaultCacheTrimInterval
	}
	every, err := parseDiskMaintenanceCadence(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.disk_maintenance.cache_trim_interval: %w", err)
	}
	return every, nil
}

// CacheTrimEarlyPercentValue returns the sandbox disk usage at which the cache
// trim runs early: the default when the setting is absent, and an error naming
// the setting for a percent outside the range, zero included. It never falls
// back to the default on an error.
func (c DiskMaintenanceConfig) CacheTrimEarlyPercentValue() (int, error) {
	if c.CacheTrimEarlyPercent == nil {
		return DiskMaintenanceDefaultCacheTrimEarlyPercent, nil
	}
	p := *c.CacheTrimEarlyPercent
	if p < DiskMaintenanceMinCacheTrimEarlyPercent || p > DiskMaintenanceMaxCacheTrimEarlyPercent {
		return 0, fmt.Errorf("patrols.disk_maintenance.cache_trim_early_percent = %d: want a percent from %d to %d",
			p, DiskMaintenanceMinCacheTrimEarlyPercent, DiskMaintenanceMaxCacheTrimEarlyPercent)
	}
	return p, nil
}

// CICacheTrimEvery returns the cadence the CI build-cache trim runs on: the
// default when the setting is empty, and an error naming the setting for a value
// the patrol cannot schedule. It never falls back to the default on an error
// (gt-gg9hv.57).
func (c DiskMaintenanceConfig) CICacheTrimEvery() (time.Duration, error) {
	raw := c.CICacheTrimInterval
	if raw == "" {
		raw = DiskMaintenanceDefaultCICacheTrimInterval
	}
	every, err := parseDiskMaintenanceCadence(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.disk_maintenance.ci_cache_trim_interval: %w", err)
	}
	return every, nil
}

// CICacheMaxAgeDuration returns how old an entry must be before the CI cache
// trim removes it: the default when the setting is empty, and an error naming
// the setting otherwise, zero and negative values included.
func (c DiskMaintenanceConfig) CICacheMaxAgeDuration() (time.Duration, error) {
	raw := c.CICacheMaxAge
	if raw == "" {
		raw = DiskMaintenanceDefaultCICacheMaxAge
	}
	age, err := parseDiskMaintenanceCadence(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.disk_maintenance.ci_cache_max_age: %w", err)
	}
	return age, nil
}

// CICacheWarnLimit returns the size above which a CI cache trim that removed
// nothing raises its attention item: the default when the setting is empty, and
// an error naming the setting for a value that is not a positive size.
func (c DiskMaintenanceConfig) CICacheWarnLimit() (int64, error) {
	raw := c.CICacheWarnBytes
	if raw == "" {
		raw = DiskMaintenanceDefaultCICacheWarnBytes
	}
	limit, err := parseDiskMaintenanceSize(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.disk_maintenance.ci_cache_warn_bytes: %w", err)
	}
	return limit, nil
}

// CIGocacheCapLimit returns the size cap for the ci-gocache volume: the default
// when the setting is empty, and an error naming the setting for a value that is
// not a positive size. It never falls back to the default on an error.
func (c DiskMaintenanceConfig) CIGocacheCapLimit() (int64, error) {
	raw := c.CIGocacheCapBytes
	if raw == "" {
		raw = DiskMaintenanceDefaultCIGocacheCapBytes
	}
	limit, err := parseDiskMaintenanceSize(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.disk_maintenance.ci_gocache_cap_bytes: %w", err)
	}
	return limit, nil
}

// CIEnginePruneEvery returns the cadence the CI engine prune runs on: the
// default when the setting is empty, and an error naming the setting for a value
// the patrol cannot schedule (gt-i02983).
func (c DiskMaintenanceConfig) CIEnginePruneEvery() (time.Duration, error) {
	raw := c.CIEnginePruneInterval
	if raw == "" {
		raw = DiskMaintenanceDefaultCIEnginePruneInterval
	}
	every, err := parseDiskMaintenanceCadence(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.disk_maintenance.ci_engine_prune_interval: %w", err)
	}
	return every, nil
}

// CIEnginePruneAgeDuration returns how old an unused image must be before the
// engine prune removes it: the default when the setting is empty, and an error
// naming the setting otherwise, zero and negative values included.
func (c DiskMaintenanceConfig) CIEnginePruneAgeDuration() (time.Duration, error) {
	raw := c.CIEnginePruneAge
	if raw == "" {
		raw = DiskMaintenanceDefaultCIEnginePruneAge
	}
	age, err := parseDiskMaintenanceCadence(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.disk_maintenance.ci_engine_prune_age: %w", err)
	}
	return age, nil
}

// SweepRunsPruneEvery returns the cadence the sweep-runs prune plans on: the
// default when the setting is empty, and an error naming the setting for a value
// the patrol cannot schedule. It never falls back to the default on an error.
func (c DiskMaintenanceConfig) SweepRunsPruneEvery() (time.Duration, error) {
	raw := c.SweepRunsPruneInterval
	if raw == "" {
		raw = DiskMaintenanceDefaultSweepRunsPruneInterval
	}
	every, err := parseDiskMaintenanceCadence(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.disk_maintenance.sweep_runs_prune_interval: %w", err)
	}
	return every, nil
}

// SweepRunsKeepCount returns how many of a rig's newest sweep run directories are
// kept: the default when unset, and an error naming the setting for a value below
// one. It never falls back to the default on an error.
func (c DiskMaintenanceConfig) SweepRunsKeepCount() (int, error) {
	if c.SweepRunsKeep == nil {
		return DiskMaintenanceDefaultSweepRunsKeep, nil
	}
	if *c.SweepRunsKeep < 1 {
		return 0, fmt.Errorf("patrols.disk_maintenance.sweep_runs_keep = %d: want at least 1", *c.SweepRunsKeep)
	}
	return *c.SweepRunsKeep, nil
}

// SweepRunsMinAgeDuration returns how old a sweep run directory must be before it
// may be removed: the default when the setting is empty, and an error naming the
// setting for a value the patrol cannot use.
func (c DiskMaintenanceConfig) SweepRunsMinAgeDuration() (time.Duration, error) {
	raw := c.SweepRunsMinAge
	if raw == "" {
		raw = DiskMaintenanceDefaultSweepRunsMinAge
	}
	age, err := parseDiskMaintenanceCadence(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.disk_maintenance.sweep_runs_min_age: %w", err)
	}
	return age, nil
}

// CIEngineUnusedAgeDuration returns how long a stopped container, an unused
// anonymous volume and an unused build cache record may sit before the engine
// prune removes them: the default when the setting is empty, and an error naming
// the setting for a value that is not a Go duration or is under the minimum. It
// never falls back to the default on an error.
func (c DiskMaintenanceConfig) CIEngineUnusedAgeDuration() (time.Duration, error) {
	raw := c.CIEngineUnusedAge
	if raw == "" {
		raw = DiskMaintenanceDefaultCIEngineUnusedAge
	}
	age, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.disk_maintenance.ci_engine_unused_age: %q is not a Go duration such as \"6h\"", raw)
	}
	if age < DiskMaintenanceMinCIEngineUnusedAge {
		return 0, fmt.Errorf("patrols.disk_maintenance.ci_engine_unused_age = %q: want at least %s",
			raw, DiskMaintenanceMinCIEngineUnusedAge)
	}
	return age, nil
}

// CIEngineOrphanJobAgeDuration returns how long a CI job container may run past
// its job before the engine prune treats it as an orphan: the default when the
// setting is empty, and an error naming the setting for a value that is not a Go
// duration or is under the minimum. It never falls back to the default on an
// error.
func (c DiskMaintenanceConfig) CIEngineOrphanJobAgeDuration() (time.Duration, error) {
	raw := c.CIEngineOrphanJobAge
	if raw == "" {
		raw = DiskMaintenanceDefaultCIEngineOrphanJobAge
	}
	age, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.disk_maintenance.ci_engine_orphan_job_age: %q is not a Go duration such as \"12h\"", raw)
	}
	if age < DiskMaintenanceMinCIEngineOrphanJobAge {
		return 0, fmt.Errorf("patrols.disk_maintenance.ci_engine_orphan_job_age = %q: want at least %s",
			raw, DiskMaintenanceMinCIEngineOrphanJobAge)
	}
	return age, nil
}

// CIEnginePruneCap returns how many candidates of each kind one engine prune
// run may remove: the default when the setting is nil, and an error naming the
// setting for zero or less. It never falls back to the default on an error.
func (c DiskMaintenanceConfig) CIEnginePruneCap() (int, error) {
	if c.CIEnginePruneMaxPerKind == nil {
		return DiskMaintenanceDefaultCIEnginePruneMaxPerKind, nil
	}
	if *c.CIEnginePruneMaxPerKind < 1 {
		return 0, fmt.Errorf("patrols.disk_maintenance.ci_engine_prune_max_per_kind = %d: want at least 1", *c.CIEnginePruneMaxPerKind)
	}
	return *c.CIEnginePruneMaxPerKind, nil
}

// CIEngineCacheKeepLimit returns the size the engine prune's build cache step
// keeps at most: the default when the setting is empty, and an error naming the
// setting for a value that is not a positive size. It never falls back to the
// default on an error.
func (c DiskMaintenanceConfig) CIEngineCacheKeepLimit() (int64, error) {
	raw := c.CIEngineCacheKeepBytes
	if raw == "" {
		raw = DiskMaintenanceDefaultCIEngineCacheKeepBytes
	}
	limit, err := parseDiskMaintenanceSize(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.disk_maintenance.ci_engine_cache_keep_bytes: %w", err)
	}
	return limit, nil
}

// CIEngineKeepRepoList returns the repositories the engine prune keeps: the
// default when the setting is absent, and an error naming the setting for an
// explicit empty list or a name that is not a repository name. It never falls
// back to the default on an error.
func (c DiskMaintenanceConfig) CIEngineKeepRepoList() ([]string, error) {
	if c.CIEngineKeepRepos == nil {
		return slices.Clone(DiskMaintenanceDefaultCIEngineKeepRepos), nil
	}
	if len(c.CIEngineKeepRepos) == 0 {
		return nil, errors.New("patrols.disk_maintenance.ci_engine_keep_repos is empty: name at least one repository, or omit the setting for the default")
	}
	for _, repo := range c.CIEngineKeepRepos {
		if !diskMaintenanceRepoRE.MatchString(repo) {
			return nil, fmt.Errorf("patrols.disk_maintenance.ci_engine_keep_repos %q: want a repository name such as ci-base", repo)
		}
	}
	return slices.Clone(c.CIEngineKeepRepos), nil
}

// diskMaintenanceRepoRE is a repository name as the engine lists it: lower-case
// path components joined by one separator. It is the check that keeps a setting
// from reaching the engine's argv as anything but a name.
var diskMaintenanceRepoRE = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$`)

// diskMaintenanceSizeRE is a byte count: digits and an optional binary unit.
var diskMaintenanceSizeRE = regexp.MustCompile(`^([0-9]+)(B|KB|MB|GB|TB)?$`)

// diskMaintenanceSizeUnits maps each unit diskMaintenanceSizeRE accepts to its
// multiple of a byte.
var diskMaintenanceSizeUnits = map[string]int64{
	"": 1, "B": 1, "KB": 1 << 10, "MB": 1 << 20, "GB": 1 << 30, "TB": 1 << 40,
}

// parseDiskMaintenanceSize reads a size such as "30GB" as a byte count. Zero is
// refused, as a negative one is by the form, so a setting never reads as a
// limit the patrol cannot act on. A count too large for an int64 is refused
// rather than wrapped.
func parseDiskMaintenanceSize(raw string) (int64, error) {
	m := diskMaintenanceSizeRE.FindStringSubmatch(strings.ToUpper(strings.TrimSpace(raw)))
	if m == nil {
		return 0, fmt.Errorf("%q is not a size such as \"30GB\"", raw)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%q is not a size such as \"30GB\"", raw)
	}
	if n == 0 {
		return 0, fmt.Errorf("%q is zero; want a size above zero", raw)
	}
	mult := diskMaintenanceSizeUnits[m[2]]
	if n > math.MaxInt64/mult {
		return 0, fmt.Errorf("%q is too large to read as bytes", raw)
	}
	return n * mult, nil
}

// DiskMaintenanceTarget is one target's own cadence: a set Interval runs that
// target on it in any window, and an empty one keeps the daily window.
type DiskMaintenanceTarget struct {
	Interval string `json:"interval,omitempty"` // Go duration such as "2h"
}

// Every returns the cadence Interval names, or zero for an empty setting,
// which keeps the daily window. A setting the patrol cannot schedule is an
// error rather than the daily window: reading a typo as daily would run the
// target on a cadence the town never asked for, and nothing would say so.
func (t DiskMaintenanceTarget) Every() (time.Duration, error) {
	if t.Interval == "" {
		return 0, nil
	}
	return parseDiskMaintenanceCadence(t.Interval)
}

// parseDiskMaintenanceCadence reads a cadence: a Go duration of at least a
// minute. A zero or negative duration is under that minimum, so it is refused
// here too.
func parseDiskMaintenanceCadence(raw string) (time.Duration, error) {
	every, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%q is not a Go duration such as \"2h\"", raw)
	}
	if every < time.Minute {
		return 0, fmt.Errorf("%q is under the one-minute minimum", raw)
	}
	return every, nil
}

// The maintenance targets the patrol knows, so a per-target interval applies
// to one that exists. The registry prune is the only one the patrol builds; the
// CI cache volumes are trimmed by the daemon's CI cache trim, not by a target
// here (gt-qoqs74).
const (
	DiskMaintenanceTargetRegistry = "registry"
)

// diskMaintenanceTargets is the set Target names are checked against.
var diskMaintenanceTargets = []string{
	DiskMaintenanceTargetRegistry,
}

// isDiskMaintenanceTarget reports whether name is a maintenance target the
// patrol knows.
func isDiskMaintenanceTarget(name string) bool {
	return slices.Contains(diskMaintenanceTargets, name)
}

// Cadence returns the interval the named target runs on: zero for a target
// keeping the daily window, and an error for a name the patrol does not know
// or a cadence it cannot schedule.
//
// Decoding refuses a config file's targets with it, and the daemon calls it for
// a config built in code, so a per-target interval applies only to a target
// that exists however the config was made (gt-kdbzb).
func (c *DiskMaintenanceConfig) Cadence(name string) (time.Duration, error) {
	if !isDiskMaintenanceTarget(name) {
		return 0, fmt.Errorf("patrols.disk_maintenance.targets.%s: unknown target; the patrol knows %s",
			name, strings.Join(diskMaintenanceTargets, " and "))
	}
	every, err := c.Targets[name].Every()
	if err != nil {
		return 0, fmt.Errorf("patrols.disk_maintenance.targets.%s.interval: %w", name, err)
	}
	return every, nil
}

// The values DiskMaintenanceConfig accepts. An empty field means the default,
// so a town that sets only enabled still gets a window and a mode.
const (
	DiskMaintenanceIntervalDaily = "daily"
	DiskMaintenanceModeDryRun    = "dry_run"
	DiskMaintenanceModeApply     = "apply"
	DiskMaintenanceDefaultWindow = "04:30"
	// DiskMaintenanceDefaultCacheTrimInterval is the cadence of a healthy trim
	// pass, not a retry. The 75-minute age floor is fixed, so the interval is what
	// bounds the shared Go cache: its steady state is about the write rate times
	// (floor plus interval), and the cache grows about 21 to 35 GB an hour
	// (gt-gg9hv.24.2, gt-fa2ihe).
	DiskMaintenanceDefaultCacheTrimInterval = "15m"
	// DiskMaintenanceDefaultCacheTrimEarlyPercent is the sandbox disk usage at
	// which the cache trim runs before its interval is due, so a saturated pool
	// cannot outrun the trim between its interval runs (gt-gg9hv.43).
	DiskMaintenanceDefaultCacheTrimEarlyPercent = 75
	// DiskMaintenanceMinCacheTrimEarlyPercent is the lowest accepted early percent:
	// below it the trim would run on a disk with room (gt-gg9hv.43).
	DiskMaintenanceMinCacheTrimEarlyPercent = 50
	// DiskMaintenanceMaxCacheTrimEarlyPercent is the highest accepted early percent:
	// above it the disk would fill before the trim ran (gt-gg9hv.43).
	DiskMaintenanceMaxCacheTrimEarlyPercent = 95
	// DiskMaintenanceDefaultCICacheTrimInterval is the CI build-cache trim's
	// cadence: the gate jobs fill that cache faster than a daily pass can hold it
	// (gt-gg9hv.57).
	DiskMaintenanceDefaultCICacheTrimInterval = "1h"
	// DiskMaintenanceDefaultCICacheMaxAge is how long a CI build-cache entry may
	// go unwritten before the trim removes it. An entry the build still uses is
	// rewritten, so only cold entries age past it (gt-gg9hv.57).
	DiskMaintenanceDefaultCICacheMaxAge = "12h"
	// DiskMaintenanceDefaultCICacheWarnBytes is the size above which a CI cache
	// trim that removed nothing raises its attention item (gt-gg9hv.57).
	DiskMaintenanceDefaultCICacheWarnBytes = "30GB"
	// DiskMaintenanceDefaultCIGocacheCapBytes is the size cap for the ci-gocache
	// volume when the setting is empty (gt-zyu539).
	DiskMaintenanceDefaultCIGocacheCapBytes = "40GB"
	// DiskMaintenanceDefaultCIEnginePruneInterval is the CI runner engine prune's
	// cadence: the engine fills its claim in hours, not days (gt-i02983).
	DiskMaintenanceDefaultCIEnginePruneInterval = "1h"
	// DiskMaintenanceDefaultCIEnginePruneAge is how long an unused image may sit
	// before the engine prune removes it (gt-i02983).
	DiskMaintenanceDefaultCIEnginePruneAge = "48h"
	// DiskMaintenanceDefaultSweepRunsPruneInterval is the sweep-runs prune's
	// cadence: the tier sweep writes a run directory per sweep, and a day of them
	// is a few hours of disk.
	DiskMaintenanceDefaultSweepRunsPruneInterval = "6h"
	// DiskMaintenanceDefaultSweepRunsKeep is how many of a rig's newest sweep run
	// directories the prune keeps whatever their age.
	DiskMaintenanceDefaultSweepRunsKeep = 30
	// DiskMaintenanceDefaultSweepRunsMinAge is how old a sweep run directory must
	// be before the prune may remove it.
	DiskMaintenanceDefaultSweepRunsMinAge = "72h"
	// DiskMaintenanceDefaultCIEngineUnusedAge is how long a stopped container, an
	// unused anonymous volume and an unused build cache record may sit before the
	// engine prune removes them: the runner fills its claim in hours, not days
	// (gt-w9nv86).
	DiskMaintenanceDefaultCIEngineUnusedAge = "6h"
	// DiskMaintenanceMinCIEngineUnusedAge is the lowest accepted unused age: below
	// it a job that just stopped would lose what it could resume from (gt-w9nv86).
	DiskMaintenanceMinCIEngineUnusedAge = time.Hour
	// DiskMaintenanceDefaultCIEngineOrphanJobAge is how long a CI job container
	// may run past its job before the engine prune treats it as an orphan.
	DiskMaintenanceDefaultCIEngineOrphanJobAge = "12h"
	// DiskMaintenanceMinCIEngineOrphanJobAge is the lowest accepted orphan job
	// age: the runner's own job limit must stay well under it.
	DiskMaintenanceMinCIEngineOrphanJobAge = 6 * time.Hour
	// DiskMaintenanceDefaultCIEnginePruneMaxPerKind is how many candidates of
	// each kind one engine prune run may remove when the setting is absent
	// (gt-ul5n4r).
	DiskMaintenanceDefaultCIEnginePruneMaxPerKind = 50
	// DiskMaintenanceDefaultCIEngineCacheKeepBytes is the size the engine prune's
	// build cache step keeps at most when the setting is empty: the age filter
	// alone does not bound the cache, since the gates keep re-using its records
	// (gt-mwlgcy).
	DiskMaintenanceDefaultCIEngineCacheKeepBytes = "10GB"
	// DiskMaintenanceDefaultActionsRetentionDays is how old a Forgejo Actions run
	// must be before the retention step may delete it: the runs table grows
	// without bound otherwise (gt-573420).
	DiskMaintenanceDefaultActionsRetentionDays = 30
	// DiskMaintenanceMaxActionsRetentionDays bounds the window. The step's cutoff
	// is a time.Duration, which holds about 292 years; a longer window would
	// overflow it into a cutoff in the future, and every run would read as old.
	DiskMaintenanceMaxActionsRetentionDays = 36500
	// DiskMaintenanceDefaultActionsKeepNewest is how many of a repository's newest
	// runs the retention step keeps whatever their age (gt-573420).
	DiskMaintenanceDefaultActionsKeepNewest = 200
)

// DiskMaintenanceDefaultCIEngineKeepRepos is the default keep list: ci-base, the
// rollback's repository, whose latest image and the one before it the engine prune
// keeps, the gate running from the latest tag; dolthub/dolt-sql-server and
// testcontainers/ryuk, the test-dependency images, which the engine prune keeps so
// the integration tier never pulls them from Docker Hub when they are unused.
var DiskMaintenanceDefaultCIEngineKeepRepos = []string{"ci-base", "dolthub/dolt-sql-server", "testcontainers/ryuk"}

// UnmarshalJSON decodes the patrol's block strictly, refusing a value the
// patrol cannot act on: an unknown mode, an interval other than daily, or a
// window that is not HH:MM. A mistyped mode must not read as either a planned
// run or a dry one, so it is an error at decode rather than a default later.
//
// The unknown-field check is repeated here because a type that decodes itself
// is decoded by the config kernel's strict decoder opaquely.
func (c *DiskMaintenanceConfig) UnmarshalJSON(data []byte) error {
	type plain DiskMaintenanceConfig
	var p plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("patrols.disk_maintenance: %w", err)
	}
	cfg := DiskMaintenanceConfig(p)
	if err := cfg.validate(); err != nil {
		return err
	}
	*c = cfg
	return nil
}

// validate refuses a block the patrol cannot act on, with the same checks its
// decode applies, so a validator over a decoded document names the same errors
// (gt-yjzepk.4).
func (c *DiskMaintenanceConfig) validate() error {
	switch c.Interval {
	case "", DiskMaintenanceIntervalDaily:
	default:
		return fmt.Errorf("patrols.disk_maintenance.interval = %q: only %q is supported", c.Interval, DiskMaintenanceIntervalDaily)
	}
	switch c.Mode {
	case "", DiskMaintenanceModeDryRun, DiskMaintenanceModeApply:
	default:
		return fmt.Errorf("patrols.disk_maintenance.mode = %q: use %q or %q", c.Mode, DiskMaintenanceModeDryRun, DiskMaintenanceModeApply)
	}
	if c.Window != "" {
		if _, err := parseClock(c.Window); err != nil {
			return fmt.Errorf("patrols.disk_maintenance.window %q: want HH:MM", c.Window)
		}
	}
	if _, err := c.CacheTrimEvery(); err != nil {
		return err
	}
	if _, err := c.CacheTrimEarlyPercentValue(); err != nil {
		return err
	}
	if _, err := c.CICacheTrimEvery(); err != nil {
		return err
	}
	if _, err := c.CICacheMaxAgeDuration(); err != nil {
		return err
	}
	if _, err := c.CICacheWarnLimit(); err != nil {
		return err
	}
	if _, err := c.CIGocacheCapLimit(); err != nil {
		return err
	}
	if _, err := c.CIEnginePruneEvery(); err != nil {
		return err
	}
	if c.ActionsRetention != nil {
		if _, err := c.ActionsRetention.RetentionDays(); err != nil {
			return err
		}
		if _, err := c.ActionsRetention.RetentionKeepNewest(); err != nil {
			return err
		}
	}
	if _, err := c.CIEnginePruneAgeDuration(); err != nil {
		return err
	}
	if _, err := c.CIEngineUnusedAgeDuration(); err != nil {
		return err
	}
	if _, err := c.CIEngineOrphanJobAgeDuration(); err != nil {
		return err
	}
	if _, err := c.CIEnginePruneCap(); err != nil {
		return err
	}
	if _, err := c.CIEngineCacheKeepLimit(); err != nil {
		return err
	}
	if _, err := c.CIEngineKeepRepoList(); err != nil {
		return err
	}
	if _, err := c.SweepRunsPruneEvery(); err != nil {
		return err
	}
	if _, err := c.SweepRunsKeepCount(); err != nil {
		return err
	}
	if _, err := c.SweepRunsMinAgeDuration(); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(c.Targets)) {
		if _, err := c.Cadence(name); err != nil {
			return err
		}
	}
	return nil
}

// HMSyncConfig configures the hm_sync patrol: the interval run of `hm sync`
// that keeps history-man's index fresh (internal/daemon/hm_sync.go).
//
// The patrol is opt-in. It runs a program on a timer, so a town that has not
// asked for it must not get it from a default.
type HMSyncConfig struct {
	Enabled  bool   `json:"enabled"`
	Interval string `json:"interval"` // Go duration, default "30m"
	Command  string `json:"command"`  // default "hm"
}

// The values HMSyncConfig accepts. An empty field means the default, so a town
// that sets only enabled still gets an interval and a command.
const (
	HMSyncDefaultInterval = "30m"
	HMSyncDefaultCommand  = "hm"
)

// IntervalDuration returns how often the patrol runs, or the refusal for a
// value it cannot schedule: an empty setting is the default, and a value that
// is not a positive Go duration is refused rather than read as the default.
// The decoder and the daemon both read the setting through this method, so a
// config built in code is judged the way a decoded file is.
func (c *HMSyncConfig) IntervalDuration() (time.Duration, error) {
	var raw string
	if c != nil {
		raw = c.Interval
	}
	return patrolInterval("patrols.hm_sync.interval", raw, HMSyncDefaultInterval)
}

// patrolInterval parses the interval a patrol's block spells, or the default
// when the block names none, and refuses a value the patrol cannot schedule
// rather than read it as the default.
func patrolInterval(key, raw, defaultText string) (time.Duration, error) {
	if raw == "" {
		raw = defaultText
	}
	every, err := time.ParseDuration(raw)
	if err != nil || every <= 0 {
		return 0, fmt.Errorf("%s = %q: want a positive Go duration such as %q", key, raw, defaultText)
	}
	return every, nil
}

// UnmarshalJSON decodes the patrol's block strictly, refusing an interval the
// patrol cannot schedule: a mistyped one must not read as the default, or the
// town would run hm on a cadence it never asked for.
//
// The unknown-field check is repeated here because a type that decodes itself
// is decoded by the config kernel's strict decoder opaquely.
func (c *HMSyncConfig) UnmarshalJSON(data []byte) error {
	type plain HMSyncConfig
	var p plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("patrols.hm_sync: %w", err)
	}
	decoded := HMSyncConfig(p)
	if _, err := decoded.IntervalDuration(); err != nil {
		return err
	}
	*c = decoded
	return nil
}

// CloudCheckConfig configures the cloud_check patrol: the interval run of the
// devops cloudcheck binary that writes the Cloud pane's status file
// (internal/daemon/cloud_check.go).
//
// The patrol is opt-in. It runs a program on a timer, so a town that has not
// asked for it must not get it from a default.
type CloudCheckConfig struct {
	Enabled  bool   `json:"enabled"`
	Interval string `json:"interval"` // Go duration, default "10m"
	// Command is the binary to run. Its default is the name the daemon image
	// carries on PATH; a host whose binary is elsewhere names the path here.
	Command string `json:"command"` // default "cloudcheck"
	// KeyFile is the GCP service-account key the child reads through
	// GOOGLE_APPLICATION_CREDENTIALS. The key's value never leaves the file:
	// the patrol only stats it and passes the path. Empty means
	// CloudCheckDefaultKeyFile, the path the daemon pod mounts it at.
	KeyFile string `json:"key_file"`
}

// The values CloudCheckConfig accepts. An empty field means the default, so a
// town that sets only enabled still gets an interval, a command and a key path.
const (
	CloudCheckDefaultInterval = "10m"
	CloudCheckDefaultCommand  = "cloudcheck"
	// CloudCheckDefaultKeyFile is where the daemon pod mounts the operator's
	// gt-cloud-check-gcp Secret (deploy/k8s/daemon CloudCheckKeyPath). A host
	// whose key is elsewhere names the path in key_file.
	CloudCheckDefaultKeyFile = "/var/run/secrets/gt-cloud-check/key.json"
)

// IntervalDuration returns how often the patrol runs, or the refusal for a
// value it cannot schedule: an empty setting is the default, and a value that
// is not a positive Go duration is refused rather than read as the default.
// The decoder and the daemon both read the setting through this method, so a
// config built in code is judged the way a decoded file is.
func (c *CloudCheckConfig) IntervalDuration() (time.Duration, error) {
	var raw string
	if c != nil {
		raw = c.Interval
	}
	return patrolInterval("patrols.cloud_check.interval", raw, CloudCheckDefaultInterval)
}

// UnmarshalJSON decodes the patrol's block strictly, refusing an interval the
// patrol cannot schedule: a mistyped one must not read as the default, or the
// town would run the check on a cadence it never asked for.
//
// The unknown-field check is repeated here because a type that decodes itself
// is decoded by the config kernel's strict decoder opaquely.
func (c *CloudCheckConfig) UnmarshalJSON(data []byte) error {
	type plain CloudCheckConfig
	var p plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("patrols.cloud_check: %w", err)
	}
	decoded := CloudCheckConfig(p)
	if _, err := decoded.IntervalDuration(); err != nil {
		return err
	}
	*c = decoded
	return nil
}

// KeyFilePath returns the key file the patrol reads: the setting, or the path
// the daemon pod mounts it at.
func (c *CloudCheckConfig) KeyFilePath() string {
	if c != nil && c.KeyFile != "" {
		return c.KeyFile
	}
	return CloudCheckDefaultKeyFile
}

// DeepSeekBalanceConfig configures the deepseek_balance patrol: the interval
// between its readings of the DeepSeek account balance, and the file it reads
// the key from (internal/daemon/deepseek_balance_patrol.go).
//
// The patrol is opt-in. Each tick spends one request against the account's key,
// so a town that has not asked for it must not get it from a default.
type DeepSeekBalanceConfig struct {
	Enabled bool `json:"enabled"`
	// Interval is the period between two readings, as a Go duration. Empty
	// means DeepSeekBalanceDefaultInterval; read it through IntervalDuration,
	// which refuses a value that does not parse or is under the floor.
	Interval string `json:"interval"`
	// KeyFile is the file the key is read from, a KEY=VALUE line under
	// DeepSeekBalanceKeyEnv. The value never leaves the file except into the
	// request header. Empty means DeepSeekBalanceDefaultKeyFile.
	KeyFile string `json:"key_file"`
}

// The values DeepSeekBalanceConfig accepts, read through the methods below so a
// block that omits a key cannot fall back to something else per caller.
const (
	DeepSeekBalanceDefaultInterval = "10m"
	// DeepSeekBalanceMinInterval is the floor: the balance moves by the minute,
	// and a shorter interval spends the account's requests on readings that
	// cannot have moved far.
	DeepSeekBalanceMinInterval = time.Minute
	// DeepSeekBalanceKeyEnv is the name the key file sets the key under, the
	// name the town's deepseek.env uses (deploy/daemon/secrets.yaml).
	DeepSeekBalanceKeyEnv = "DEEPSEEK_API_KEY"
	// DeepSeekBalanceDefaultKeyFile is the file the patrol reads when the block
	// names no key_file: the mount path the daemon pod's key Secret renders at
	// (gt-hfcssw). A host whose key is elsewhere names key_file.
	DeepSeekBalanceDefaultKeyFile = "/var/run/secrets/gt-deepseek-balance/deepseek.env"
)

// IntervalDuration returns the period between two readings: the default when
// unset, and the refusal for a value that does not parse or is under
// DeepSeekBalanceMinInterval, never the default.
func (c *DeepSeekBalanceConfig) IntervalDuration() (time.Duration, error) {
	var raw string
	if c != nil {
		raw = c.Interval
	}
	every, err := patrolInterval("patrols.deepseek_balance.interval", raw, DeepSeekBalanceDefaultInterval)
	if err != nil {
		return 0, err
	}
	if every < DeepSeekBalanceMinInterval {
		return 0, fmt.Errorf("patrols.deepseek_balance.interval = %q: want at least %s",
			raw, DeepSeekBalanceMinInterval)
	}
	return every, nil
}

// ParseKeyFile returns the file the key is read from: the setting, or
// DeepSeekBalanceDefaultKeyFile when it names none. A setting that is not
// absolute is refused rather than resolved against the daemon's working
// directory, which is not the operator's.
func (c *DeepSeekBalanceConfig) ParseKeyFile() (string, error) {
	if c == nil || c.KeyFile == "" {
		return DeepSeekBalanceDefaultKeyFile, nil
	}
	if !filepath.IsAbs(c.KeyFile) {
		return "", fmt.Errorf("patrols.deepseek_balance.key_file = %q: want an absolute path", c.KeyFile)
	}
	return filepath.Clean(c.KeyFile), nil
}

// UnmarshalJSON decodes the patrol's block strictly, refusing an interval the
// patrol cannot schedule and a key_file the reader would not read.
// The unknown-field check is repeated here because a type that decodes itself is
// decoded by the config kernel's strict decoder opaquely.
func (c *DeepSeekBalanceConfig) UnmarshalJSON(data []byte) error {
	type plain DeepSeekBalanceConfig
	var p plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("patrols.deepseek_balance: %w", err)
	}
	decoded := DeepSeekBalanceConfig(p)
	if _, err := decoded.IntervalDuration(); err != nil {
		return err
	}
	if _, err := decoded.ParseKeyFile(); err != nil {
		return err
	}
	*c = decoded
	return nil
}

// PeopleEaterConfig configures the people_eater patrol: whether it runs, its
// interval, the service URL it reads and the file holding its token (gt-2ne6ai).
// The patrol is opt-in: each tick sends one request with the town's token, so a
// town that has not asked for it must not get it from a default. FileIdeas turns
// on filing the week's try-rated ideas as beads (the funnel); it is off unless set.
// FileProposals turns on the proposals step of the patrol; it is off unless set.
type PeopleEaterConfig struct {
	Enabled       bool   `json:"enabled"`
	Interval      string `json:"interval"`
	URL           string `json:"url"`
	TokenFile     string `json:"token_file"`
	FileIdeas     bool   `json:"file_ideas"`
	FileProposals bool   `json:"file_proposals"`
}

// PeopleEaterConfig's defaults and interval floor, read through the methods
// below so a block that omits a key cannot fall back to another value.
const (
	PeopleEaterDefaultInterval  = "10m"
	PeopleEaterMinInterval      = time.Minute
	PeopleEaterDefaultTokenFile = "/var/run/secrets/gt-people-eater/token" //nolint:gosec // G101: a file path, not a credential (gt-2ne6ai)
)

// IntervalDuration returns the period between readings: the default when unset,
// refusing a value that does not parse or is under PeopleEaterMinInterval.
func (c *PeopleEaterConfig) IntervalDuration() (time.Duration, error) {
	var raw string
	if c != nil {
		raw = c.Interval
	}
	every, err := patrolInterval("patrols.people_eater.interval", raw, PeopleEaterDefaultInterval)
	if err != nil {
		return 0, err
	}
	if every < PeopleEaterMinInterval {
		return 0, fmt.Errorf("patrols.people_eater.interval = %q: want at least %s", raw, PeopleEaterMinInterval)
	}
	return every, nil
}

// ParseTokenFile returns the token file: the default when unset, refusing a
// relative path rather than resolving it against the daemon's working directory.
func (c *PeopleEaterConfig) ParseTokenFile() (string, error) {
	if c == nil || c.TokenFile == "" {
		return PeopleEaterDefaultTokenFile, nil
	}
	if !filepath.IsAbs(c.TokenFile) {
		return "", fmt.Errorf("patrols.people_eater.token_file = %q: want an absolute path", c.TokenFile)
	}
	return filepath.Clean(c.TokenFile), nil
}

// ParseURL returns the service URL with its trailing slash trimmed, refusing one the patrol cannot call.
func (c *PeopleEaterConfig) ParseURL() (string, error) {
	if c == nil || c.URL == "" || strings.IndexFunc(c.URL, unicode.IsSpace) >= 0 {
		return "", fmt.Errorf("patrols.people_eater.url: want a non-empty URL with no whitespace")
	}
	raw := c.URL
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return "", fmt.Errorf("patrols.people_eater.url: want an http:// or https:// URL")
	}
	if parsed, err := url.Parse(raw); err != nil || parsed.User != nil {
		return "", fmt.Errorf("patrols.people_eater.url: want a valid URL with no user name or password")
	}
	return strings.TrimSuffix(raw, "/"), nil
}

// UnmarshalJSON decodes the patrol's block strictly, refusing an interval, a token_file or an enabled block's url the patrol cannot act on.
func (c *PeopleEaterConfig) UnmarshalJSON(data []byte) error {
	type plain PeopleEaterConfig
	var p plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("patrols.people_eater: %w", err)
	}
	decoded := PeopleEaterConfig(p)
	if _, err := decoded.IntervalDuration(); err != nil {
		return err
	}
	if _, err := decoded.ParseTokenFile(); err != nil {
		return err
	}
	if decoded.Enabled {
		if _, err := decoded.ParseURL(); err != nil {
			return err
		}
	}
	*c = decoded
	return nil
}

// ReworkNumbersConfig configures the rework numbers patrol: whether the town
// runs the rework program's weekly numbers step
// (internal/daemon/rework_numbers.go, docs/design/rework-program.md lever 6).
//
// The patrol is opt-in. The document it writes is the rework program's own
// feed, so a town that has not started the program must not get one from a
// default.
type ReworkNumbersConfig struct {
	Enabled bool `json:"enabled"`
}

// ImagePinLayersConfig configures the image_pin_layers patrol: whether the town
// checks every digest-pinned image's layers once a day
// (internal/daemon/image_pin_layers.go).
//
// The patrol is opt-in. Each run reads every pin from its registry, so a town
// that has not asked for it must not get it from a default.
type ImagePinLayersConfig struct {
	Enabled bool `json:"enabled"`
}

// OutboxPollConfig configures the outbox_poll patrol: whether the daemon reads
// each running sandbox seat's outbox on its own cadence
// (internal/daemon/outbox_poll.go, docs/plans/2026-11-14-no-bead-access-plan.md
// O4).
//
// The patrol is opt-in; the PatrolsConfig.OutboxPoll field says why.
type OutboxPollConfig struct {
	Enabled bool `json:"enabled"`
	// Interval is the period between two polls; empty means OutboxPollDefaultInterval.
	Interval string `json:"interval,omitempty"`
}

// OutboxPollDefaultInterval is ten minutes: a seat's HELP waits at most one interval.
const OutboxPollDefaultInterval = "10m"

// OutboxPollMinInterval is the floor: each tick execs into every running seat,
// so a shorter period is refused rather than run.
const OutboxPollMinInterval = time.Minute

// IntervalDuration returns the poll's period: the default when unset, and the
// refusal for a value that does not parse or is under OutboxPollMinInterval,
// never the default.
func (c *OutboxPollConfig) IntervalDuration() (time.Duration, error) {
	var raw string
	if c != nil {
		raw = c.Interval
	}
	every, err := patrolInterval("patrols.outbox_poll.interval", raw, OutboxPollDefaultInterval)
	if err != nil {
		return 0, err
	}
	if every < OutboxPollMinInterval {
		return 0, fmt.Errorf("patrols.outbox_poll.interval = %q: want at least %s", raw, OutboxPollMinInterval)
	}
	return every, nil
}

// ClusterDriftPatrolConfig configures the cluster_drift patrol: whether the
// daemon compares the live control cluster with a render of the green commit
// and raises cluster.drift when they differ (gt-b6j1k5).
//
// The patrol is opt-in; the PatrolsConfig.ClusterDrift field says why.
type ClusterDriftPatrolConfig struct {
	Enabled bool `json:"enabled"`
}

// OmLessonsConfig configures the om_lessons patrol: the interval between its
// passes over the week's om review records
// (internal/daemon/om_lessons_patrol.go, docs/design/rework-program.md lever 3).
//
// The patrol is opt-in. Its pass proposes directive-edit beads on the
// operator's behalf, so a town that has not asked for it must not get it from a
// default.
type OmLessonsConfig struct {
	Enabled bool `json:"enabled"`
	// Interval is the period between two passes, as a Go duration. Empty means
	// OmLessonsDefaultInterval; read it through IntervalDuration, which refuses
	// a value that does not parse or is under the floor.
	Interval string `json:"interval"`
}

// The values OmLessonsConfig accepts, read through IntervalDuration so a block
// that omits a key cannot fall back to something else per caller.
const (
	// OmLessonsDefaultInterval is one week: the pass reads a week of review
	// records, so a shorter cadence would read a window it already proposed
	// against.
	OmLessonsDefaultInterval = "168h"
	// OmLessonsMinInterval is the floor: a pass under it would re-propose the
	// same review window, which is the default's reason one line up.
	OmLessonsMinInterval = time.Hour
)

// IntervalDuration returns the period between two passes: the default when
// unset, and the refusal for a value that does not parse or is under
// OmLessonsMinInterval, never the default.
func (c *OmLessonsConfig) IntervalDuration() (time.Duration, error) {
	var raw string
	if c != nil {
		raw = c.Interval
	}
	every, err := patrolInterval("patrols.om_lessons.interval", raw, OmLessonsDefaultInterval)
	if err != nil {
		return 0, err
	}
	if every < OmLessonsMinInterval {
		return 0, fmt.Errorf("patrols.om_lessons.interval = %q: want at least %s",
			raw, OmLessonsMinInterval)
	}
	return every, nil
}

// UnmarshalJSON decodes the patrol's block strictly, refusing an interval the
// patrol cannot schedule: a mistyped one must not read as the default, or the
// town would run a pass on a cadence it never asked for.
//
// The unknown-field check is repeated here because a type that decodes itself
// is decoded by the config kernel's strict decoder opaquely.
func (c *OmLessonsConfig) UnmarshalJSON(data []byte) error {
	type plain OmLessonsConfig
	var p plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("patrols.om_lessons: %w", err)
	}
	decoded := OmLessonsConfig(p)
	if _, err := decoded.IntervalDuration(); err != nil {
		return err
	}
	*c = decoded
	return nil
}

// JevScrub turns on the state scrubber for one Jev battery: secret-shaped text
// and the operator's identity are replaced in the state before it leaves the
// machine (internal/jev/scrub), and the request log counts the rules that
// fired. It is embedded in every battery's config so the key has one
// definition, and an operator flips it on one battery at a time once that
// battery's signal cost is measured (gt-aqczg).
type JevScrub struct {
	// Scrub replaces the state's secrets and account name before it is sent.
	Scrub bool `json:"scrub,omitempty"`

	// ScrubCheck samples a share of the battery's requests and logs both the
	// unscrubbed and the scrubbed answers to scrubcheck.jsonl, so the signal
	// cost of Scrub is measured before the battery switches to it (gt-jb20i).
	ScrubCheck bool `json:"scrub_check,omitempty"`
}

// JevDedupeConfig switches on the duplicate-finding pass and prices its Jev
// spend. The pass is off unless Enabled is true, and an enabled pass needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevDedupeConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the pass for the day once the job's spend reaches
	// it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevAttentionConfig switches on the attention-item pass and prices its Jev
// spend. The pass is off unless Enabled is true, and an enabled pass needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevAttentionConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the pass for the day once the job's spend reaches
	// it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevLandingConfig switches on the landing battery and prices its Jev spend.
// The pass is off unless Enabled is true, and an enabled pass needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevLandingConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the pass for the day once the town's Jev spend
	// reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevSubmissionConfig switches on the submission battery and prices its Jev
// spend. The pass is off unless Enabled is true, and an enabled pass needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevSubmissionConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the pass for the day once the town's Jev spend
	// reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevDriftConfig switches on the drift battery and prices its Jev spend. The
// pass is off unless Enabled is true, and an enabled pass needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevDriftConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the pass for the day once the town's Jev spend
	// reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevLogtriageConfig switches on the daemon-log triage battery and prices its
// Jev spend. The battery is off unless Enabled is true, and an enabled one needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevLogtriageConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the battery for the day once the town's Jev spend
	// reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevTestselConfig switches on the test-selection shadow battery and prices its
// Jev spend. The battery is off unless Enabled is true, and an enabled one needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevTestselConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the battery for the day once the town's Jev spend
	// reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevFailcauseConfig switches on the failing-test cause battery and prices its
// Jev spend. The battery is off unless Enabled is true, and an enabled one needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevFailcauseConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the battery for the day once the town's Jev spend
	// reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevProgressConfig switches on the polecat progress battery and prices its Jev
// spend. The battery is off unless Enabled is true, and an enabled pass needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevProgressConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the pass for the day once the town's Jev spend
	// reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevStaleConfig switches on the stale-bead read and prices its Jev spend. The
// read is off unless Enabled is true, and an enabled read needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevStaleConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the read for the day once the town's Jev spend
	// reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevNotesConfig switches on the notes read and prices its Jev spend. The read
// is off unless Enabled is true, and an enabled read needs USDPerBillionTokens:
// the usage ledger stores tokens, not dollars.
type JevNotesConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the read for the day once the town's Jev spend, every
	// caller counted, reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevScorecardConfig configures the jev_scorecard patrol (gt-jk0162): once a
// day at Hour the daemon runs `gt jev scorecard --refresh` for the town, and
// at start it runs once when the cached scorecard is older than Interval. The
// command scores every registered battery, so Batteries names the batteries
// the town expects it to score; the daemon refuses a name the binary does not
// register, and an empty list makes the patrol refresh nothing.
//
// Off unless enabled: a refresh reads every battery's logs and label sources,
// so a town that has not asked for it must not get it from a default.
type JevScorecardConfig struct {
	Enabled bool `json:"enabled"`

	// Hour is the local time of day the refresh is due, "HH:MM". Empty means
	// JevScorecardDefaultHour; midnight is "00:00", not an unset value.
	Hour string `json:"hour,omitempty"`

	// IntervalStr is how old the cache may be at start before the patrol
	// refreshes at once. Empty means JevScorecardDefaultInterval.
	IntervalStr string `json:"interval,omitempty"`

	// Batteries names the batteries the refresh is expected to score. Empty
	// refreshes nothing.
	Batteries []string `json:"batteries,omitempty"`
}

// The jev_scorecard defaults. JevScorecardDefaultHour is the hour the daemon
// already owns for its nightly upkeep, so the review spends nothing while the
// town is busy.
const (
	JevScorecardDefaultHour     = "04:30"
	JevScorecardDefaultInterval = 24 * time.Hour
)

// ClockMinute returns the local time of day a refresh is due as minutes after
// midnight. An empty setting is the default; a value the patrol cannot read as
// HH:MM is an error naming the key rather than a fallback to the default, so a
// typo cannot move the run to an hour the town never asked for.
func (c *JevScorecardConfig) ClockMinute() (int, error) {
	raw := JevScorecardDefaultHour
	if c != nil && c.Hour != "" {
		raw = c.Hour
	}
	minute, err := parseClock(raw)
	if err != nil {
		return 0, fmt.Errorf("patrols.jev_scorecard.hour: %w", err)
	}
	return minute, nil
}

// IntervalDuration returns how old the cache may be at start before the patrol
// refreshes at once. An empty setting is the default; a value that is not a
// positive Go duration is an error naming the key, never the default.
func (c *JevScorecardConfig) IntervalDuration() (time.Duration, error) {
	if c == nil || c.IntervalStr == "" {
		return JevScorecardDefaultInterval, nil
	}
	d, err := time.ParseDuration(c.IntervalStr)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("patrols.jev_scorecard.interval = %q: want a positive Go duration such as %q",
			c.IntervalStr, "24h")
	}
	return d, nil
}

// BatteriesValue returns the batteries the town declares, copied so a caller
// cannot change the config through the slice. An empty list means the patrol
// refreshes nothing.
func (c *JevScorecardConfig) BatteriesValue() []string {
	if c == nil {
		return nil
	}
	return slices.Clone(c.Batteries)
}

// UnmarshalJSON decodes the patrol's block strictly, refusing a value the
// patrol cannot act on: an hour that is not HH:MM, an interval it cannot
// schedule, or an empty or repeated battery name. Whether a name is one the
// binary registers is checked where the block has a reader: gt config
// validate, gt jev scorecard and the daemon patrol (daemon
// ValidateJevScorecardBatteries). The scorecard package imports this one, so
// the registry cannot be read here without a cycle.
//
// The unknown-field check is repeated here because a type that decodes itself
// is decoded by the config kernel's strict decoder opaquely.
func (c *JevScorecardConfig) UnmarshalJSON(data []byte) error {
	type plain JevScorecardConfig
	var p plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("patrols.jev_scorecard: %w", err)
	}
	cfg := JevScorecardConfig(p)
	if _, err := cfg.ClockMinute(); err != nil {
		return err
	}
	if _, err := cfg.IntervalDuration(); err != nil {
		return err
	}
	seen := make(map[string]bool, len(cfg.Batteries))
	for _, name := range cfg.Batteries {
		if strings.TrimSpace(name) == "" {
			return errors.New("patrols.jev_scorecard.batteries: a battery name is empty")
		}
		if seen[name] {
			return fmt.Errorf("patrols.jev_scorecard.batteries: %q is listed twice", name)
		}
		seen[name] = true
	}
	*c = cfg
	return nil
}

// JevReworkConfig switches on the refused-review cause battery and prices its
// Jev spend. The pass is off unless Enabled is true, and an enabled pass needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevReworkConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the pass for the day once the town's Jev spend
	// reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevOMClassConfig switches on the lesson-class battery and prices its Jev
// spend. The pass is off unless Enabled is true, and an enabled pass needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevOMClassConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the pass for the day once the town's Jev spend
	// reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevTargetsConfig switches on the review-targeting battery and prices its Jev
// spend. The battery is off unless Enabled is true, and an enabled run needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevTargetsConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the run for the day once the town's Jev spend
	// reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevDispatchConfig switches on the dispatch battery and prices its Jev spend.
// The pass is off unless Enabled is true, and an enabled pass needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevDispatchConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the pass for the day once the town's Jev spend, every
	// caller counted, reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevThrashConfig switches on the thrash battery and prices its Jev spend. The
// pass is off unless Enabled is true, and an enabled pass needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevThrashConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the pass for the day once the town's Jev spend, every
	// caller counted, reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevRulesConfig switches on the rules battery and prices its Jev spend. The
// pass is off unless Enabled is true, and an enabled pass needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevRulesConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the pass for the day once the town's Jev spend, every
	// caller counted, reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// JevConflictConfig switches on the conflict battery and prices its Jev spend.
// The pass is off unless Enabled is true, and an enabled pass needs
// USDPerBillionTokens: the usage ledger stores tokens, not dollars.
type JevConflictConfig struct {
	Enabled bool `json:"enabled"`

	// MaxUSDPerDay stops the pass for the day once the town's Jev spend, every
	// caller counted, reaches it. Zero takes the default of one dollar.
	MaxUSDPerDay float64 `json:"max_usd_per_day,omitempty"`

	// USDPerBillionTokens prices input and output tokens alike.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`

	JevScrub
}

// EventsPruneConfig bounds the town's raw event log, .events.jsonl, which
// otherwise only grows (gt-ori5j). On when the key is absent; an explicit
// entry must set "enabled". Empty fields take the daemon's defaults
// (see events_prune.go).
type EventsPruneConfig struct {
	// Enabled controls whether the patrol runs.
	Enabled bool `json:"enabled"`

	// IntervalStr is how often to prune, as a string (e.g., "1h").
	IntervalStr string `json:"interval,omitempty"`

	// MaxAgeStr drops events older than this, as a string (e.g., "168h").
	MaxAgeStr string `json:"max_age,omitempty"`

	// MaxBytes caps the file size; over it, the newest half of the cap is kept.
	MaxBytes int64 `json:"max_bytes,omitempty"`
}

// TownStateBackupConfig configures the town_state_backup patrol, which copies
// the town's configuration files into the JSONL backup repository under
// town-state/ (internal/daemon/town_state_backup.go). Off unless the block is
// present and enabled is true.
type TownStateBackupConfig struct {
	// Enabled controls whether the patrol runs.
	Enabled bool `json:"enabled"`

	// IntervalStr is how often to back up, as a string (e.g., "1h"). Empty
	// takes the hourly default.
	IntervalStr string `json:"interval,omitempty"`
}

// OverseerReportConfig configures the overseer_report patrol (gt-a6fg7): every
// interval the daemon writes the digest the overseer used to write by hand to
// <town>/.runtime/overseer/reports/. Off unless enabled.
type OverseerReportConfig struct {
	// Enabled turns the patrol on. Default off.
	Enabled bool `json:"enabled"`

	// IntervalStr is the slot length and cadence (default "15m").
	IntervalStr string `json:"interval,omitempty"`

	// StaleCrew adds the stale crew clones section, which lists the crew
	// clones not fetched in a day (gt-t3mky). Default off.
	StaleCrew bool `json:"stale_crew,omitempty"`
}

// BirdReportsConfig configures the bird_reports patrol (gt-cbsat): every hour
// the daemon checks the daily.json in the directory internal/reportdir
// resolves for each reporter and, from StartHour on, raises one attention
// item, bird-report-stale:<name>, while that report is missing, unreadable or
// older than MaxAge.
//
// Off unless enabled: a town that keeps no birds must not get ten items for
// ten files that were never going to exist. Enabling it is a config change,
// and so is adding a reporter to the list.
type BirdReportsConfig struct {
	// Enabled turns the patrol on. Default off.
	Enabled bool `json:"enabled"`

	// StartHour is the local hour the day's reports are expected from, 0 to
	// 23. Absent means BirdReportsDefaultStartHour; 0 is a real setting
	// (midnight), which is why the field is a pointer.
	StartHour *int `json:"start_hour,omitempty"`

	// MaxAgeStr is how old a report may be before it is late (default "26h").
	MaxAgeStr string `json:"max_age,omitempty"`

	// Reporters names the reporters whose daily report is expected. Absent
	// means DefaultBirdReporters; each name is one directory under .runtime.
	Reporters []string `json:"reporters,omitempty"`
}

// The bird_reports defaults.
const (
	// BirdReportsDefaultStartHour is the local hour the day's reports are
	// expected from.
	BirdReportsDefaultStartHour = 6
	// BirdReportsDefaultMaxAge is how old a report may be before it is late:
	// a day plus two hours, so a report written a little later each morning is
	// not late the moment its hour passes.
	BirdReportsDefaultMaxAge = 26 * time.Hour
)

// DefaultBirdReporters returns the reporters the patrol expects when the
// config lists none: the nine birds who report every day, and the overseer's
// own report as the tenth.
func DefaultBirdReporters() []string {
	return []string{"dunlin", "dipper", "eagle", "goose", "peacock", "egret", "seagull", "owl", "merlin", "overseer"}
}

// StartHourValue returns the hour the day's reports are expected from.
func (c *BirdReportsConfig) StartHourValue() int {
	if c == nil || c.StartHour == nil {
		return BirdReportsDefaultStartHour
	}
	return *c.StartHour
}

// MaxAgeValue returns how old a report may be before it is late, or an error
// for a value the patrol cannot judge against. An empty setting is the
// default; an unparseable one is refused rather than read as the default, so
// a typo cannot widen the window to no alarm.
func (c *BirdReportsConfig) MaxAgeValue() (time.Duration, error) {
	if c == nil || c.MaxAgeStr == "" {
		return BirdReportsDefaultMaxAge, nil
	}
	d, err := time.ParseDuration(c.MaxAgeStr)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("patrols.bird_reports.max_age = %q: want a positive Go duration such as %q",
			c.MaxAgeStr, BirdReportsDefaultMaxAge)
	}
	return d, nil
}

// ReportersValue returns the reporters whose daily report is expected: the
// configured list, or DefaultBirdReporters when it is empty.
func (c *BirdReportsConfig) ReportersValue() []string {
	if c == nil || len(c.Reporters) == 0 {
		return DefaultBirdReporters()
	}
	return slices.Clone(c.Reporters)
}

// validateBirdReporterName refuses a name that is not one directory name under
// the town's .runtime: the patrol builds a path from each name, so a separator
// or a dot entry would read a file outside the reporter's own directory.
func validateBirdReporterName(name string) error {
	switch {
	case name == "":
		return errors.New("patrols.bird_reports.reporters: a reporter name is empty")
	case name == "." || name == "..":
		return fmt.Errorf("patrols.bird_reports.reporters: %q is not a reporter directory name", name)
	case strings.ContainsAny(name, `/\`):
		return fmt.Errorf("patrols.bird_reports.reporters: %q is not a reporter directory name: it carries a path separator", name)
	case strings.ContainsRune(name, 0):
		return fmt.Errorf("patrols.bird_reports.reporters: %q is not a reporter directory name", name)
	}
	return nil
}

// UnmarshalJSON decodes the patrol's block strictly, refusing a value it
// cannot act on: an hour outside the clock, an age it cannot measure, or a
// reporter name that is not one directory name. A typo must not quietly read
// as the default, or the town would run on a setting it never wrote.
//
// The unknown-field check is repeated here because a type that decodes itself
// is decoded by the config kernel's strict decoder opaquely.
func (c *BirdReportsConfig) UnmarshalJSON(data []byte) error {
	type plain BirdReportsConfig
	var p plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("patrols.bird_reports: %w", err)
	}
	if p.StartHour != nil && (*p.StartHour < 0 || *p.StartHour > 23) {
		return fmt.Errorf("patrols.bird_reports.start_hour = %d: want an hour from 0 to 23", *p.StartHour)
	}
	cfg := BirdReportsConfig(p)
	if _, err := cfg.MaxAgeValue(); err != nil {
		return err
	}
	seen := make(map[string]bool, len(cfg.Reporters))
	for _, name := range cfg.Reporters {
		if err := validateBirdReporterName(name); err != nil {
			return err
		}
		if seen[name] {
			return fmt.Errorf("patrols.bird_reports.reporters: %q is listed twice", name)
		}
		seen[name] = true
	}
	*c = cfg
	return nil
}

// FindingsFilerConfig configures the findings_filer patrol (gt-rws9m): every
// interval the daemon reads the FINDING: comments gt done recorded on beads
// closed, deferred or hooked in the last day and files one Found bead per
// comment in the rig the finding names.
//
// Off unless enabled: a pass files beads into rig databases, so a town opts in
// once rather than discovering the filings.
type FindingsFilerConfig struct {
	// Enabled turns the patrol on. Default off.
	Enabled bool `json:"enabled"`

	// IntervalStr is how often one pass runs (default "10m").
	IntervalStr string `json:"interval,omitempty"`

	// MaxPerRun caps the Found beads one pass files (default 5). It is a
	// pointer so an explicit 0 is refused rather than read as the default: a
	// patrol that runs and files nothing is a typo, not a setting.
	MaxPerRun *int `json:"max_per_run,omitempty"`
}

// The findings_filer defaults.
const (
	// FindingsFilerDefaultInterval is how often one pass runs.
	FindingsFilerDefaultInterval = 10 * time.Minute
	// FindingsFilerDefaultMaxPerRun is how many Found beads one pass files. A
	// finding waits at most a few intervals, and a pass cannot flood a rig's
	// board with a day of them at once.
	FindingsFilerDefaultMaxPerRun = 5
)

// IntervalValue returns how often one pass runs, or an error for a value the
// patrol cannot schedule. An empty setting is the default; an unparseable one
// is refused rather than read as the default, so a typo cannot leave the
// patrol silently never running.
func (c *FindingsFilerConfig) IntervalValue() (time.Duration, error) {
	if c == nil || c.IntervalStr == "" {
		return FindingsFilerDefaultInterval, nil
	}
	d, err := time.ParseDuration(c.IntervalStr)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("patrols.findings_filer.interval = %q: want a positive Go duration such as %q",
			c.IntervalStr, FindingsFilerDefaultInterval)
	}
	return d, nil
}

// MaxPerRunValue returns how many Found beads one pass may file: the
// configured count, or the default when the key is absent.
func (c *FindingsFilerConfig) MaxPerRunValue() int {
	if c == nil || c.MaxPerRun == nil {
		return FindingsFilerDefaultMaxPerRun
	}
	return *c.MaxPerRun
}

// UnmarshalJSON decodes the patrol's block strictly, refusing a value it
// cannot act on. The unknown-field check is repeated here because a type that
// decodes itself is decoded by the config kernel's strict decoder opaquely.
func (c *FindingsFilerConfig) UnmarshalJSON(data []byte) error {
	type plain FindingsFilerConfig
	var p plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("patrols.findings_filer: %w", err)
	}
	cfg := FindingsFilerConfig(p)
	if _, err := cfg.IntervalValue(); err != nil {
		return err
	}
	if p.MaxPerRun != nil && *p.MaxPerRun < 1 {
		return fmt.Errorf("patrols.findings_filer.max_per_run = %d: want at least 1", *p.MaxPerRun)
	}
	*c = cfg
	return nil
}

// PatrolScanConfig configures the patrol_scan tick (ADR 0005, gt-4k3fj.6):
// the deterministic Go replacement for the witness LLM's patrol. Per rig it
// restarts confirmed-dead polecats holding unfinished, unheld work through the
// supervisor, closes orphaned work molecules of polecats that no longer exist,
// and reports stranded work once per window. Off unless enabled.
type PatrolScanConfig struct {
	// Enabled turns the tick on. Default off.
	Enabled bool `json:"enabled"`

	// IntervalStr is the tick cadence (default "2m").
	IntervalStr string `json:"interval,omitempty"`

	// Rigs limits the tick to these rigs; empty means every operational rig.
	Rigs []string `json:"rigs,omitempty"`

	// DeadSamples is how many consecutive dead liveness samples a seat needs
	// before a restart (default 2). The seat roster and the health line read
	// the same count, so all three call a seat dead at once (gt-4rxdi).
	DeadSamples int `json:"dead_samples,omitempty"`

	// ReportWindow is the minimum gap between two stranded-work comments on
	// one bead (default "24h").
	ReportWindow string `json:"report_window,omitempty"`

	// WorktreeCleanup reaps polecat worktrees that can never be reused.
	// Absent means off: the tick behaves as if the block were not there.
	WorktreeCleanup *WorktreeCleanupConfig `json:"worktree_cleanup,omitempty"`
}

// WorktreeCleanupConfig configures the patrol_scan reap pass (gt-rwfua).
// Every default fails safe: an unset block is off, and an enabled block
// without a dry_run key is dry-run. Read it through the accessors, which
// treat a nil receiver and an empty or malformed field as its default.
type WorktreeCleanupConfig struct {
	// Enabled turns the reap pass on. Default off.
	Enabled bool `json:"enabled"`

	// DryRun reports candidates without removing them. It is a pointer so an
	// unset key (nil) defaults to true; only an explicit false reaps.
	DryRun *bool `json:"dry_run,omitempty"`

	// Rigs limits the pass to these rigs; empty means ["gastown"].
	Rigs []string `json:"rigs,omitempty"`

	// GraceStr is how long a seat must sit idle before it is eligible
	// (default "30m").
	GraceStr string `json:"grace,omitempty"`

	// ParkedGraceStr is the idle time a parked seat needs (default "24h").
	ParkedGraceStr string `json:"parked_grace,omitempty"`

	// MaxPerTick caps removals per tick; zero or negative means 2, never
	// unlimited.
	MaxPerTick int `json:"max_per_tick,omitempty"`

	// BlockedAlertThreshold is the blocked count that raises one alert
	// (default 5).
	BlockedAlertThreshold int `json:"blocked_alert_threshold,omitempty"`
}

// DefaultWorktreeCleanupRig is the rig the reap pass covers when Rigs is empty.
const DefaultWorktreeCleanupRig = "gastown"

// IsEnabled reports whether the reap pass runs; a nil block is off.
func (c *WorktreeCleanupConfig) IsEnabled() bool { return c != nil && c.Enabled }

// IsDryRun reports whether the pass only reports; a nil block, or one without
// an explicit dry_run key, is dry-run.
func (c *WorktreeCleanupConfig) IsDryRun() bool {
	return c == nil || c.DryRun == nil || *c.DryRun
}

// CoversRig reports whether the reap pass may touch rig; an empty Rigs list
// covers only DefaultWorktreeCleanupRig.
func (c *WorktreeCleanupConfig) CoversRig(rig string) bool {
	if c == nil || len(c.Rigs) == 0 {
		return rig == DefaultWorktreeCleanupRig
	}
	for _, r := range c.Rigs {
		if r == rig {
			return true
		}
	}
	return false
}

// Grace returns the idle time before a seat is eligible, defaulting to 30m on
// an unset or malformed value.
func (c *WorktreeCleanupConfig) Grace() time.Duration {
	return positiveDurationOrDefault(c.graceStr(), 30*time.Minute)
}

// ParkedGrace returns the idle time a parked seat needs, defaulting to 24h on
// an unset or malformed value.
func (c *WorktreeCleanupConfig) ParkedGrace() time.Duration {
	return positiveDurationOrDefault(c.parkedGraceStr(), 24*time.Hour)
}

// Cap returns the per-tick removal cap, defaulting to 2 for zero or negative.
func (c *WorktreeCleanupConfig) Cap() int {
	if c == nil || c.MaxPerTick <= 0 {
		return 2
	}
	return c.MaxPerTick
}

// AlertThreshold returns the blocked count that raises one alert, defaulting
// to 5 for zero or negative.
func (c *WorktreeCleanupConfig) AlertThreshold() int {
	if c == nil || c.BlockedAlertThreshold <= 0 {
		return 5
	}
	return c.BlockedAlertThreshold
}

func (c *WorktreeCleanupConfig) graceStr() string {
	if c == nil {
		return ""
	}
	return c.GraceStr
}

func (c *WorktreeCleanupConfig) parkedGraceStr() string {
	if c == nil {
		return ""
	}
	return c.ParkedGraceStr
}

// positiveDurationOrDefault parses a duration knob written as a string, falling
// back to def when it is unset, unparseable or non-positive. A non-positive
// value is not usable for a knob that bounds a wait: it would make a grace
// expire instantly, or spin a restart with no backoff at all.
func positiveDurationOrDefault(s string, def time.Duration) time.Duration {
	if s == "" {
		return def
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return def
	}
	return d
}

// SpecDispatchConfig configures the spec dispatcher ticker (gt-4k3fj.5): a
// ready, unassigned work bead that passes the spec lint is slung onto a
// polecat seat within the seat budget. The retired label spec and type feature
// are accepted and ignored (gt-mmsr2). On unless disabled (gt-1gnq9).
type SpecDispatchConfig struct {
	// Enabled runs the ticker. Nil means on (gt-1gnq9): the seat-refill plugin
	// is deleted, so nothing else fills a free seat, and a block that tunes
	// only "interval" or "max_per_tick" must not switch the dispatcher off by
	// omitting the key. Set false to turn it off.
	Enabled *bool `json:"enabled,omitempty"`

	// IntervalStr is the tick cadence (default "60s").
	IntervalStr string `json:"interval,omitempty"`

	// The dispatcher's seats are polecat_pool.seats in the town settings: one
	// entry per agent, each with its own cap. hooked_agent, max_hooked and
	// prefer_hooked are retired with the second seat they named (gt-mukgk);
	// gt pool migrate converts a file that still holds them.

	// HooklessAgent and MaxHookless are retired with the hookless seat class
	// (gt-4k3fj.8.7): nothing reads them. They are declared so a daemon.json
	// that still carries them decodes under strict decoding, and kept
	// verbatim. Delete the keys by hand.
	HooklessAgent json.RawMessage `json:"hookless_agent,omitempty"`
	MaxHookless   json.RawMessage `json:"max_hookless,omitempty"`

	// MaxPerTick is a ceiling on slings per tick. Zero or absent means as
	// many as there are free seats; a set value still binds (the interim 5 of
	// 2026-10-21 came off with the parallel slings). How many of those slings
	// run at once is MaxInFlight, not this: a tick's candidates past the cap
	// wait for a slot (gt-16pqa).
	MaxPerTick int `json:"max_per_tick,omitempty"`

	// MaxInFlight is how many slings run at once: a sling past it waits for a
	// slot to free, in the tick or the daemon's background slings. Zero or
	// negative means DefaultSpecMaxInFlight, never unbounded (gt-16pqa).
	MaxInFlight int `json:"max_in_flight,omitempty"`

	// Template overrides the spec template path.
	Template string `json:"template,omitempty"`

	// StoryPoints configures the story-point estimate that gt spec estimate
	// writes (gt-5d9k2f.13). Nil, or an empty embedder_url, leaves the embedding
	// input out of the estimate, which then names the skip in its note.
	StoryPoints *StoryPointsConfig `json:"story_points,omitempty"`
}

// StoryPointsConfig is the story_points block under spec_dispatch: where the
// embedding ridge's embedder runs. The URL is an ollama server, and the URL
// needs a model next to it. The checked-in weights were fitted on
// qwen3-embedding:4b-q8_0; another model's vectors are not what the ridge reads.
//
// The block decodes by the config kernel's strict walk, so an unknown key
// inside it is refused like any other; a type with its own unmarshaler would be
// opaque to that walk (TestRunawayBeadStoryPointsUnknownKeyRefused).
type StoryPointsConfig struct {
	EmbedderURL   string `json:"embedder_url,omitempty"`
	EmbedderModel string `json:"embedder_model,omitempty"`

	// Shadow runs the estimate on each bead the dispatcher is about to sling,
	// before the sling, and changes nothing else: the sling goes ahead whatever
	// the estimate says, and an estimate that fails or runs past its timeout is
	// one logged line (gt-5d9k2f.14). Off by default.
	Shadow bool `json:"shadow,omitempty"`

	// SplitOverMinutes is the split route's trigger: a bead whose blended
	// estimate is at least this many minutes and whose rung names at least two
	// inputs is labeled for splitting instead of slung (gt-5d9k2f.18). Zero or
	// negative is off, the default. The operator sets the value.
	SplitOverMinutes float64 `json:"split_over_minutes,omitempty"`

	// LintOverMinutes is the size gate's trigger in minutes: gt spec lint
	// refuses a bead whose sp-minutes label is at or over it when the bead is
	// filed, not found out at the overrun stop (gt-mtzx6s). Zero or negative,
	// the default, leaves the gate off (gt-ljb57x).
	LintOverMinutes float64 `json:"lint_over_minutes,omitempty"`

	// LintBudgetMaxLines is the change budget's ceiling in added lines: gt spec
	// lint refuses a bead whose Size section declares a Change line over it and
	// says how to split the bead (gt-j0xfx5). Zero or absent, the default,
	// leaves the ceiling off. A negative value loads with a warning and is kept
	// as written, and StoryPointsLintBudgetMaxLines refuses it, as saving one
	// is. Read it through StoryPointsLintBudgetMaxLines.
	LintBudgetMaxLines int `json:"lint_budget_max_lines,omitempty"`

	// LintBudgetRequired requires a bead to declare its Change line in the Size
	// section, so the ceiling above has a number to judge (gt-j0xfx5). Absent
	// is off. Read it through StoryPointsLintBudgetRequired.
	LintBudgetRequired bool `json:"lint_budget_required,omitempty"`

	// AutoAdopt lets the weekly retrain adopt its proposed weights by the stronger
	// rule: the rank rule and the first-round error rule both have to pass
	// (gt-4p24dc). Off, the weekly run writes the proposal and adopts nothing. Read
	// it through StoryPointsAutoAdopt.
	AutoAdopt bool `json:"auto_adopt,omitempty"`
}

// DefaultSpecMaxInFlight is the sling concurrency of a spec_dispatch block that
// sets none. Above one it is what keeps concurrent slings off each other's
// polecat pool lock and the Dolt writes behind it (gt-16pqa).
const DefaultSpecMaxInFlight = 2

// InFlightCap returns the sling concurrency, defaulting to
// DefaultSpecMaxInFlight for zero or negative.
func (c *SpecDispatchConfig) InFlightCap() int {
	if c == nil || c.MaxInFlight <= 0 {
		return DefaultSpecMaxInFlight
	}
	return c.MaxInFlight
}

// StoryPointsShadow reports whether the shadow estimate runs before each sling
// (story_points.shadow). A nil block, or one that leaves shadow unset, is off.
func (c *SpecDispatchConfig) StoryPointsShadow() bool {
	return c != nil && c.StoryPoints != nil && c.StoryPoints.Shadow
}

// StoryPointsSplitOver is the split route's trigger in minutes
// (story_points.split_over_minutes). A nil block, or a zero or negative value,
// is 0, which leaves the route off.
func (c *SpecDispatchConfig) StoryPointsSplitOver() float64 {
	if c == nil || c.StoryPoints == nil || c.StoryPoints.SplitOverMinutes <= 0 {
		return 0
	}
	return c.StoryPoints.SplitOverMinutes
}

// StoryPointsLintOver is the size gate's trigger in minutes
// (story_points.lint_over_minutes). A nil block, or a zero or negative value,
// is 0, which leaves the gate off.
func (c *SpecDispatchConfig) StoryPointsLintOver() float64 {
	if c == nil || c.StoryPoints == nil || c.StoryPoints.LintOverMinutes <= 0 {
		return 0
	}
	return c.StoryPoints.LintOverMinutes
}

// StoryPointsLintBudgetMaxLines is the change budget's ceiling in added lines
// (story_points.lint_budget_max_lines), 0 when the block, the block's
// story_points or the ceiling is absent, which leaves the ceiling off. A
// negative ceiling has no reading and is refused naming the key (gt-p2zuge):
// read as off it would silently disable the gate the operator meant to set,
// and read as written it would refuse every bead the lint sees.
func (c *SpecDispatchConfig) StoryPointsLintBudgetMaxLines() (int, error) {
	if c == nil || c.StoryPoints == nil {
		return 0, nil
	}
	n := c.StoryPoints.LintBudgetMaxLines
	if n < 0 {
		return 0, fmt.Errorf("daemon.patrols.spec_dispatch.story_points.lint_budget_max_lines %d: want zero or more added lines, or absent for off", n)
	}
	return n, nil
}

// StoryPointsAutoAdopt reports whether the weekly retrain adopts its proposal by
// the stronger rule (story_points.auto_adopt). A nil block, or one that leaves the
// key unset, is off.
func (c *SpecDispatchConfig) StoryPointsAutoAdopt() bool {
	return c != nil && c.StoryPoints != nil && c.StoryPoints.AutoAdopt
}

// StoryPointsLintBudgetRequired reports whether a bead must declare its Change
// line (story_points.lint_budget_required). A nil block, or one that leaves the
// key unset, is off.
func (c *SpecDispatchConfig) StoryPointsLintBudgetRequired() bool {
	return c != nil && c.StoryPoints != nil && c.StoryPoints.LintBudgetRequired
}

// ScheduledSlingsConfig is the opt-in scheduled_slings patrol: each entry is a
// formula slung onto a rig on an interval, one bead per run (gt-nj23).
type ScheduledSlingsConfig struct {
	Enabled bool                  `json:"enabled"`
	Entries []ScheduledSlingEntry `json:"entries,omitempty"`
}

// ScheduledSlingEntry is one scheduled formula. Name is the schedule's
// identity: runs are found by the label "scheduled:<name>".
type ScheduledSlingEntry struct {
	Name        string            `json:"name"`
	Rig         string            `json:"rig"`
	Formula     string            `json:"formula"`
	Agent       string            `json:"agent,omitempty"`
	IntervalStr string            `json:"interval"`
	Priority    int               `json:"priority,omitempty"`
	Vars        map[string]string `json:"vars,omitempty"`

	// Dispatch says who runs a due run. Empty means the scheduler slings the
	// run bead itself, to Agent. "spec" means the scheduler only creates the
	// shaped bead, labeled scheduled:<name> and formula:<formula> with Vars in
	// a "## Formula vars" section, and the spec dispatcher picks the seat, the
	// queue position and the moment: a full pool is a wait, not a failed sling.
	// The dispatcher chooses the seat and the moment, so a "spec" entry runs
	// on any agent with a free seat (or RunAgent's), and cannot carry an Agent:
	// the file does not load with one (retired_keys.go, gt-mukgk).
	// "shadow" means the scheduler runs the deep-review plan from the host's
	// landings ledger itself, appends the plan to the run bead's notes and
	// closes the bead; nothing is slung, so it carries no Agent either.
	Dispatch string `json:"dispatch,omitempty"`

	// RunAgent is the agent a "spec" entry's run beads must run on: the
	// scheduler labels each bead agent:<name>, and the dispatcher then uses only
	// that agent's seats. It names an agent in polecat_pool.seats (gt-tplg6).
	RunAgent string `json:"run_agent,omitempty"`

	// GateCommand is a shell command that decides whether a due run happens.
	// The patrol runs it through `sh -c` in <town>/<rig>/mayor/rig, with
	// GT_TOWN_ROOT and GT_SCHEDULE_NAME set, after the interval and open-run
	// checks say a run is due and before the run bead is created. Exit 0 runs;
	// exit 1 means nothing to do (no bead; the next tick asks again); any other
	// exit or a timeout skips the tick, and the third failure in a row raises a
	// low attention item scheduled-gate:<name>. Empty means no gate: every due
	// interval runs.
	GateCommand string `json:"gate_command,omitempty"`

	// GateTimeoutStr bounds GateCommand, as a Go duration (default 60s).
	GateTimeoutStr string `json:"gate_timeout,omitempty"`
}

// TierSweepConfig holds configuration for the tier_sweep patrol
// (internal/daemon/tier_sweep.go, gt-vsct7.5).
type TierSweepConfig struct {
	// Enabled turns the sweep on. Defaults to false: it runs the shell,
	// integration and race tiers, so the operator opts in.
	Enabled bool `json:"enabled"`

	// IntervalStr is how often a rig is swept, as a string (e.g. "1h").
	// Default 1h.
	IntervalStr string `json:"interval,omitempty"`

	// Rigs limits the sweep to these rigs. Empty means ["gastown"], the one
	// rig the overseer's cron swept.
	Rigs []string `json:"rigs,omitempty"`

	// RestartStaleAfterStr is how old the last sweep may be before a pending
	// upgrade restart stops deferring the next one, as a string (e.g. "90m").
	// Default 90m. Past the bound the sweep runs and the restart waits for it
	// (gt-zvqn8).
	RestartStaleAfterStr string `json:"restart_stale_after,omitempty"`

	// Runner, when set, runs the integration and race tiers off the host: the
	// daemon renders the run through internal/sweeprunner, starts it detached,
	// and reads the result.json it writes (gt-z4ppb). Nil runs them on the
	// host, as before. The shell stage leaves the host only when the runner
	// block's Shell is set.
	Runner *TierSweepRunnerConfig `json:"runner,omitempty"`

	// ImageRigs names the rigs whose fully green sweep publishes a
	// green/<sha12> ref for the image build to build from. Empty means none:
	// a town publishes nothing until the overseer names a rig (gt-gg9hv.61).
	ImageRigs []string `json:"image_rigs,omitempty"`

	// ReuseFinishedResult, when true, lets a finished run's result answer a
	// later cycle on a tip the record already judged: the old adoption of any
	// finished result. False, the default, runs a fresh sweep on an unchanged
	// red tip, so a red hold re-sweeps instead of stopping (gt-6prkmp). The
	// tier sweep reads this key (gt-ntnk8b reads it).
	ReuseFinishedResult bool `json:"reuse_finished_result,omitempty"`
}

// TierSweepImageRigs returns the rigs a fully green sweep publishes a
// green/<sha12> ref for, and refuses a name that is not one of known, naming
// it: the push builds the rig's repository path from the name, so a typo must
// not read as a rig that publishes nothing. An empty list publishes nothing.
func (c *TierSweepConfig) TierSweepImageRigs(known []string) ([]string, error) {
	if c == nil || len(c.ImageRigs) == 0 {
		return nil, nil
	}
	registered := make(map[string]bool, len(known))
	for _, name := range known {
		registered[name] = true
	}
	out := make([]string, 0, len(c.ImageRigs))
	for _, name := range c.ImageRigs {
		if !registered[name] {
			return nil, fmt.Errorf("patrols.tier_sweep.image_rigs: %q is not a known rig", name)
		}
		out = append(out, name)
	}
	return out, nil
}

// TierSweepRunnerConfig is where the sweep's tiers run when they run off the
// host (gt-z4ppb). Every field but Image and Shell is required: a runner block
// that names no engine or output directory cannot render a run, and a default
// would start a run the operator never asked for. Image may be empty or
// TierSweepRunnerInstalledImage, which follows the installed build; Shell sends
// the shell stage off the host too, and defaults to false.
type TierSweepRunnerConfig struct {
	// Backend names the engine the run starts on: "docker" for a container
	// through the Docker CLI's context, or "kubernetes" for a batch/v1 Job
	// (the two internal/sweeprunner renders).
	Backend string `json:"backend"`

	// Image is the runner container: the polecat image tag, the same reference
	// pinned by digest, or empty/installed to follow the installed gt's build.
	// An installed image is the polecat image make polecat-image publishes at
	// that build's revision, which the daemon loads into the sweep engine when
	// it is missing (gt-c3sue).
	Image string `json:"image"`

	// CPUs is the run's CPU share, 1 to 16. On the Kubernetes backend it is the
	// whole Job pod's total: the dind sidecar's share (DindCPUs, the default 2
	// when unset) comes out of it, so with dind the minimum is that share plus
	// the runner's 1.
	CPUs int `json:"cpus"`

	// DindCPUs is the dind sidecar's CPU share on the Kubernetes backend: at
	// least 1 and below CPUs, so the runner keeps at least one of the pod's.
	// Zero means the default, SweepDindCPUs. A value set for a backend or a
	// block that starts no sidecar is refused: it would read as effective and
	// do nothing (gt-h7497c).
	DindCPUs int `json:"dind_cpus,omitempty"`

	// RunnerCPURequest is the runner container's CPU request in whole cores on
	// the Kubernetes backend: at least 1, at most the runner's share (CPUs less
	// the dind sidecar's share when Dind is on). Zero requests the whole share,
	// as before. A request below the share lets the scheduler place the run on
	// a node with less CPU to spare, so under contention a sweep yields CPU to
	// landings and still runs. Another backend is refused (gt-13dre6.11).
	RunnerCPURequest int `json:"runner_cpu_request,omitempty"`

	// RunnerCPURequestMillis is the runner's CPU request in millicores: 0 for
	// its whole share, else 100 to the share; Kubernetes only, and not with
	// RunnerCPURequest (gt-svprjl).
	RunnerCPURequestMillis int `json:"runner_cpu_request_m,omitempty"`

	// DindCPURequestMillis is the dind sidecar's CPU request in millicores, as
	// DindCPUs is; 100 to the share, and only with dind on (gt-svprjl).
	DindCPURequestMillis int `json:"dind_cpu_request_m,omitempty"`

	// GoCacheProgMaxBytes runs the sweep's Go builds through the cache program
	// (gt-gocacheprog) with its store bounded at this many bytes: 0 is off, the
	// default, and a positive value is the store's cap. The store sits on the
	// sweep cache claim, outside the gocache and gomodcache trees. Only the
	// Kubernetes backend renders the program, so another backend is refused
	// (gt-7gezj1).
	GoCacheProgMaxBytes int `json:"go_cache_prog_max_bytes,omitempty"`

	// Memory is the run's memory limit in GB, 2 to 48, and on the Kubernetes
	// backend the whole Job pod's total, as CPUs is. With dind the minimum is 8
	// (the sidecar's 6 GB and the runner's 2).
	Memory int `json:"memory"`

	// Jobs is how many packages the run tests at once, 1 to 16.
	Jobs int `json:"jobs"`

	// OutputRoot is the host directory the run's output goes under: the
	// daemon gives each run a directory of its own beneath it, and polls that
	// directory for result.json. It must be absolute.
	OutputRoot string `json:"output_root"`

	// Context is the engine context the run's steps target: the Docker CLI
	// context (desktop-linux, colima-gt-sbx) or the kubectl context. It is
	// named rather than left to the environment, so a run reaches the engine
	// the config means.
	Context string `json:"context"`

	// ImageRegistry is a bare host:port (localhost:5001) the daemon reaches
	// through its sidecar, for the installed build's runner image (gt-gg9hv.26).
	// Empty keeps the engine load as before.
	ImageRegistry string `json:"image_registry,omitempty"`

	// Dind starts a Docker-in-Docker sidecar for the packages whose tests need
	// a Docker API (internal/testutil starts Dolt through testcontainers).
	Dind bool `json:"dind"`

	// Shell sends the shell stage to the runner too, so the stage's tests run
	// in the container rather than on the host. Defaults to false: the shell
	// stage runs on the host as before, and the operator turns it on after
	// reading one container sweep (gt-b0mwr).
	Shell bool `json:"shell,omitempty"`

	// ProtectedNamespaces names the namespaces the Kubernetes preflight checks
	// before it launches: a pod there at or below the sweep's priority is one
	// the run could displace. Unset means DefaultSweepProtectedNamespaces; an
	// explicit empty list is refused, because a preflight that checks no
	// namespace is not a preflight (gt-gg9hv.39).
	ProtectedNamespaces []string `json:"protected_namespaces,omitempty"`

	// Namespace is the namespace the Kubernetes backend's Jobs, pods and claims
	// live in, and the one every namespaced kubectl call names with -n. Empty
	// means DefaultSweepNamespace. A pod's kubectl otherwise acts in the pod's
	// own namespace, where the sweep role is not bound (gt-42xdun).
	Namespace string `json:"namespace,omitempty"`
}

// DefaultSweepNamespace is the namespace the sweep runs in when the setting
// names none. It equals deploy/k8s/daemon.SweepNamespace, where the render binds
// the sweep role; a daemon test holds the two together (this package cannot
// import the render).
const DefaultSweepNamespace = "gt-sweeps"

// NamespaceName is the namespace the sweep's Kubernetes objects live in: the
// setting, or DefaultSweepNamespace when it names none.
func (c *TierSweepRunnerConfig) NamespaceName() string {
	if c.Namespace != "" {
		return c.Namespace
	}
	return DefaultSweepNamespace
}

// DefaultSweepProtectedNamespaces is what the sweep's priority preflight
// protects when the setting names none: Forgejo's namespace, whose pods ran
// below the sweep on 2026-11-05 (gt-gg9hv.39).
var DefaultSweepProtectedNamespaces = []string{"forgejo"}

// ProtectedNamespaceList is the namespaces the sweep's preflight checks: the
// setting, or the default when it names none. It returns a copy, so a caller
// cannot change the config through it.
func (c *TierSweepRunnerConfig) ProtectedNamespaceList() []string {
	if len(c.ProtectedNamespaces) > 0 {
		return append([]string(nil), c.ProtectedNamespaces...)
	}
	return append([]string(nil), DefaultSweepProtectedNamespaces...)
}

// DindCPUShare is the dind sidecar's CPU share on the Kubernetes backend: the
// setting, or SweepDindCPUs when it names none. validate refuses a setting for
// a block that would render no sidecar.
func (c *TierSweepRunnerConfig) DindCPUShare() int {
	if c.DindCPUs > 0 {
		return c.DindCPUs
	}
	return SweepDindCPUs
}

// The ranges TierSweepRunnerConfig accepts, matching sweeprunner.Spec.Validate.
// The spec's own Validate is the authority: it runs on every rendered run, so a
// config built in code rather than decoded cannot reach a backend with a value
// the render would refuse. These checks only refuse a file at load, where the
// error can name the key the operator typed (gt-z4ppb).
const (
	runnerCPUsMin   = 1
	runnerCPUsMax   = 16
	runnerMemoryMin = 2
	runnerMemoryMax = 48
	runnerJobsMin   = 1
	runnerJobsMax   = 16

	sweepCPURequestMillisMin = 100
)

// SweepDindCPUs is the dind sidecar's default CPU share on the Kubernetes
// backend, used when the runner block names no dind_cpus. SweepDindMemoryGB is
// its fixed memory share: memory stays a constant while a run may raise the CPU
// share (gt-h7497c). internal/sweeprunner renders the sidecar from these two,
// and this package refuses a pod total that cannot hold them, so each figure
// has one source (gt-gg9hv.38).
const (
	SweepDindCPUs     = 2
	SweepDindMemoryGB = 6
)

// The backends TierSweepRunnerConfig names, as sweeprunner's Backends spell
// them.
const (
	TierSweepRunnerDocker     = "docker"
	TierSweepRunnerKubernetes = "kubernetes"
)

// TierSweepRunnerInstalledImage is the runner.image value that follows the
// installed gt's build: the daemon names the polecat image at that build's
// revision instead of reading a pin an install has to move by hand (gt-c3sue).
const TierSweepRunnerInstalledImage = "installed"

// UnmarshalJSON decodes the runner block strictly, refusing a key it does not
// declare and a value no run can use, naming each. A mistyped key here would
// otherwise read as a default: the runner starts a container, so a block the
// daemon half-understands must not run.
//
// The unknown-field check is repeated here because a type that decodes itself
// is decoded by the config kernel's strict decoder opaquely.
func (c *TierSweepRunnerConfig) UnmarshalJSON(data []byte) error {
	type plain TierSweepRunnerConfig
	var p plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("patrols.tier_sweep.runner: %w", err)
	}
	cfg := TierSweepRunnerConfig(p)
	if err := cfg.validate(); err != nil {
		return fmt.Errorf("patrols.tier_sweep.runner.%w", err)
	}
	*c = cfg
	return nil
}

// validate refuses a block no run can use, naming the field that is wrong. The
// error starts with the field so the caller's prefix completes a dotted key.
func (c *TierSweepRunnerConfig) validate() error {
	switch c.Backend {
	case TierSweepRunnerDocker, TierSweepRunnerKubernetes:
	case "":
		return errors.New("backend: want " + TierSweepRunnerDocker + " or " + TierSweepRunnerKubernetes)
	default:
		return fmt.Errorf("backend = %q: want %s or %s", c.Backend, TierSweepRunnerDocker, TierSweepRunnerKubernetes)
	}
	if c.CPUs < runnerCPUsMin || c.CPUs > runnerCPUsMax {
		return fmt.Errorf("cpus = %d: want %d-%d", c.CPUs, runnerCPUsMin, runnerCPUsMax)
	}
	if c.Memory < runnerMemoryMin || c.Memory > runnerMemoryMax {
		return fmt.Errorf("memory = %d: want %d-%d GB", c.Memory, runnerMemoryMin, runnerMemoryMax)
	}
	// dind_cpus is the sidecar's CPU share, so it is only meaningful where the
	// Kubernetes backend starts one: 0 takes the default, a negative value is no
	// share, and a setting for a block that renders no sidecar would read as
	// effective and do nothing (gt-h7497c).
	if c.DindCPUs < 0 {
		return fmt.Errorf("dind_cpus = %d: want 0 for the default %d, or at least 1", c.DindCPUs, SweepDindCPUs)
	}
	if c.DindCPUs > 0 && (c.Backend != TierSweepRunnerKubernetes || !c.Dind) {
		return fmt.Errorf("dind_cpus = %d: want it only with backend %s and dind on", c.DindCPUs, TierSweepRunnerKubernetes)
	}
	// With dind the Kubernetes setting is the whole pod's total, so it must hold
	// the sidecar's share and still leave the runner its own minimum. A total at
	// or below the sidecar's share renders a runner with nothing; when the share
	// is the operator's own setting, the error names that key instead
	// (gt-gg9hv.38, gt-h7497c).
	if c.Backend == TierSweepRunnerKubernetes && c.Dind {
		if share := c.DindCPUShare(); c.CPUs < runnerCPUsMin+share {
			if c.DindCPUs > 0 {
				return fmt.Errorf("dind_cpus = %d: want below cpus = %d, so the runner keeps at least %d CPU", c.DindCPUs, c.CPUs, runnerCPUsMin)
			}
			return fmt.Errorf("cpus = %d: want at least %d with dind (the sidecar's %d CPUs plus the runner's %d)", c.CPUs, runnerCPUsMin+share, share, runnerCPUsMin)
		}
		if min := runnerMemoryMin + SweepDindMemoryGB; c.Memory < min {
			return fmt.Errorf("memory = %d: want at least %d GB with dind (the sidecar's %d GB plus the runner's %d)", c.Memory, min, SweepDindMemoryGB, runnerMemoryMin)
		}
	}
	// runner_cpu_request asks the scheduler for less than the runner's whole
	// share: only the Kubernetes Job's pod sets a request apart from its limit,
	// and a value above the share asks for more than the runner may use. Zero
	// asks for the whole share, as before (gt-13dre6.11).
	if c.RunnerCPURequest < 0 {
		return fmt.Errorf("runner_cpu_request = %d: want 0 for the runner's whole share, or at least 1", c.RunnerCPURequest)
	}
	if c.RunnerCPURequest > 0 && c.Backend != TierSweepRunnerKubernetes {
		return fmt.Errorf("runner_cpu_request = %d: want it only with backend %s", c.RunnerCPURequest, TierSweepRunnerKubernetes)
	}
	if c.RunnerCPURequest > 0 {
		share := c.CPUs
		if c.Dind {
			share -= c.DindCPUShare()
		}
		if c.RunnerCPURequest > share {
			return fmt.Errorf("runner_cpu_request = %d: want at most %d, the runner's share of cpus = %d", c.RunnerCPURequest, share, c.CPUs)
		}
	}
	// The millicore requests are the whole-core request as a fraction of a core:
	// 0 for the whole share, else 100 to the share it splits (gt-svprjl).
	if c.RunnerCPURequest > 0 && c.RunnerCPURequestMillis > 0 {
		return fmt.Errorf("runner_cpu_request_m = %d: want it without runner_cpu_request = %d", c.RunnerCPURequestMillis, c.RunnerCPURequest)
	}
	for _, req := range []struct {
		key string
		val int
	}{{"runner_cpu_request_m", c.RunnerCPURequestMillis}, {"dind_cpu_request_m", c.DindCPURequestMillis}} {
		if req.val != 0 && req.val < sweepCPURequestMillisMin {
			return fmt.Errorf("%s = %d: want 0 for the whole share, or at least %d", req.key, req.val, sweepCPURequestMillisMin)
		}
		if req.val > 0 && c.Backend != TierSweepRunnerKubernetes {
			return fmt.Errorf("%s = %d: want it only with backend %s", req.key, req.val, TierSweepRunnerKubernetes)
		}
	}
	if c.DindCPURequestMillis > 0 && !c.Dind {
		return fmt.Errorf("dind_cpu_request_m = %d: want it only with dind on", c.DindCPURequestMillis)
	}
	if share := c.DindCPUShare() * 1000; c.DindCPURequestMillis > share {
		return fmt.Errorf("dind_cpu_request_m = %d: want at most %d, the sidecar's share of dind_cpus = %d", c.DindCPURequestMillis, share, c.DindCPUShare())
	}
	share := c.CPUs
	if c.Dind {
		share -= c.DindCPUShare()
	}
	if share *= 1000; c.RunnerCPURequestMillis > share {
		return fmt.Errorf("runner_cpu_request_m = %d: want at most %d, the runner's share of cpus = %d", c.RunnerCPURequestMillis, share, c.CPUs)
	}
	// The cache program is a Kubernetes runner setting: a negative cap is no
	// store, and a cap on another backend would read as effective and do
	// nothing (gt-7gezj1).
	if c.GoCacheProgMaxBytes < 0 {
		return fmt.Errorf("go_cache_prog_max_bytes = %d: want 0 for off, or above 0", c.GoCacheProgMaxBytes)
	}
	if c.GoCacheProgMaxBytes > 0 && c.Backend != TierSweepRunnerKubernetes {
		return fmt.Errorf("go_cache_prog_max_bytes = %d: want it only with backend %s", c.GoCacheProgMaxBytes, TierSweepRunnerKubernetes)
	}
	if c.Jobs < runnerJobsMin || c.Jobs > runnerJobsMax {
		return fmt.Errorf("jobs = %d: want %d-%d", c.Jobs, runnerJobsMin, runnerJobsMax)
	}
	if !filepath.IsAbs(c.OutputRoot) {
		return fmt.Errorf("output_root = %q: want an absolute path", c.OutputRoot)
	}
	if c.Context == "" {
		return errors.New("context: want the engine context the run starts in")
	}
	if c.ImageRegistry != "" {
		if err := validImageRegistry(c.ImageRegistry); err != nil {
			return fmt.Errorf("image_registry = %q: %w", c.ImageRegistry, err)
		}
	}
	// Nil is "unset" and takes the default; an explicit empty list is refused,
	// because it would make the preflight check nothing and pass.
	if c.ProtectedNamespaces != nil && len(c.ProtectedNamespaces) == 0 {
		return errors.New("protected_namespaces: want at least one namespace the sweep protects, such as forgejo")
	}
	for _, ns := range c.ProtectedNamespaces {
		if !validDNS1123Label(ns) {
			return fmt.Errorf("protected_namespaces = %q: want a namespace name", ns)
		}
	}
	if c.Namespace != "" && !validDNS1123Label(c.Namespace) {
		return fmt.Errorf("namespace = %q: want a namespace name", c.Namespace)
	}
	return nil
}

// validImageRegistry reports why registry is not a bare host:port with a port
// in range, or nil. A scheme, a path and whitespace each get their own message,
// since a URL pasted in where a host:port belongs is the likely mistake.
func validImageRegistry(registry string) error {
	switch {
	case strings.Contains(registry, "://"):
		return errors.New("want a bare host:port, not a URL with a scheme")
	case strings.Contains(registry, "/"):
		return errors.New("want a bare host:port, not a path")
	case strings.ContainsFunc(registry, unicode.IsSpace):
		return errors.New("want a bare host:port with no whitespace")
	}
	host, port, err := net.SplitHostPort(registry)
	if err != nil || host == "" {
		return errors.New("want host:port, such as localhost:5001")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return errors.New("want host:port with a port from 1 to 65535")
	}
	if _, err := url.Parse(ImageRegistryBase(registry)); err != nil {
		return errors.New("want a host:port the registry address parses as")
	}
	return nil
}

// ImageRegistryBase is the base URL of the registry image_registry names: the
// bare host:port with http:// in front. Every consumer of the setting builds its
// URL here, so they cannot disagree on what the setting means. When the setting
// is loaded, validImageRegistry refuses a scheme, so a consumer holds a bare
// host:port. Whether a registry is reached over https is decided in the cloud
// phase, when a remote registry exists; until then the setting carries no scheme
// and every consumer reaches it over plain http.
func ImageRegistryBase(setting string) string {
	return "http://" + setting
}

// LandingWorkerConfig holds configuration for the landing_worker patrol.
type LandingWorkerConfig struct {
	// Enabled turns the workers on. Defaults to false: the overseer enables
	// it, because it is the one automated path that pushes main.
	Enabled bool `json:"enabled"`

	// IntervalStr is the wait between passes of one rig's worker, as a
	// string (e.g. "60s"). Default 60s.
	IntervalStr string `json:"interval,omitempty"`

	// LandTimeoutStr is no longer read. It bounded a landing that ran the
	// local merged-tree gate; every rig now lands through Forgejo CI, and the
	// deadline is derived from the CI wait, om_timeout and the merge slack
	// (gt-fn9e6.26, gt-fn9e6.32). The key still decodes so an existing
	// daemon.json keeps loading.
	LandTimeoutStr string `json:"land_timeout,omitempty"`

	// Rigs limits the workers to these rigs. Empty means every known rig.
	Rigs []string `json:"rigs,omitempty"`

	// Review runs the om editorial review on every landing. Nil or true
	// means on; only an explicit false turns it off (the landing then records
	// om_verdict "skipped").
	Review *bool `json:"review,omitempty"`

	// OMPath is the om binary. Empty means "om" on the daemon's PATH, else
	// $HOME/go/bin/om.
	OMPath string `json:"om_path,omitempty"`

	// OMTimeoutStr bounds the one om run (e.g. "5m"). Default 5m. om runs
	// only after lint and tests pass and is never retried; work never lands
	// unreviewed: a review with no verdict rejects the landing to
	// gt:needs-overseer and escalates (gt-b5ugw), except a red-main revert.
	OMTimeoutStr string `json:"om_timeout,omitempty"`

	// LintTimeoutStr is no longer read: it bounded the lint stage of the local
	// merged-tree gate, which is gone (gt-fn9e6.32). A CI gate's timeout is
	// the CI wait's own. The key still decodes so an existing daemon.json
	// keeps loading.
	LintTimeoutStr string `json:"lint_timeout,omitempty"`

	// TestTimeoutStr is no longer read, for the same reason as
	// LintTimeoutStr: the local gate whose test stage it bounded is gone
	// (gt-fn9e6.32). The key still decodes so an existing daemon.json keeps
	// loading.
	TestTimeoutStr string `json:"test_timeout,omitempty"`

	// AlarmAfterStr is how long a landing's gate or om stage runs before the
	// worker logs "SLOW <stage>" and files a low-severity escalation with the
	// stage's process tree (e.g. "8m"). Default 8m. It reports only; the stage
	// timeouts kill (gt-lcu5p).
	AlarmAfterStr string `json:"alarm_after,omitempty"`

	// WorkRoot is where throwaway landing and post-landing worktrees are
	// created (a <rig> directory under it, 0700). It must not be under the
	// town root: the git guard refuses worktrees there. Empty means
	// $TMPDIR/gt-landing-<uid>.
	WorkRoot string `json:"work_root,omitempty"`

	// PostLandTimeoutStr bounds one post-land verdict (e.g. "60m"): the run
	// of merge_queue.post_land_command, or, in status mode, the age at which a
	// pending verdict that is still UNKNOWN raises its attention item. Nothing
	// waits on CI in status mode; the pending entry is read on each worker pass
	// and the timeout is a condition of the entry. Default 60m.
	PostLandTimeoutStr string `json:"post_land_timeout,omitempty"`

	// Forgejo holds the town-level Forgejo facts this patrol needs, the same
	// for every rig (gt-fn9e6.3). Nil means the defaults.
	Forgejo *ForgejoWorkerConfig `json:"forgejo,omitempty"`

	// ReviewPool configures the review pool (gt-i6giwl): the om review of a
	// queued submission, which the serial landing reuses when nothing om
	// depends on has changed. Nothing reads it yet; the reader that comes
	// later treats nil and an empty block alike as off.
	ReviewPool *ReviewPoolConfig `json:"review_pool,omitempty"`

	// DeferredBookkeeping is the per-rig switch for deferred bookkeeping
	// (gt-bkw3f2): a listed rig's landing worker hands bookkeeping to a queue
	// after the durable writes instead of finishing it inline.
	// DeferredBookkeepingFor reads it; nil and an empty block are both off.
	DeferredBookkeeping *DeferredBookkeepingConfig `json:"deferred_bookkeeping,omitempty"`

	// GateAhead is the per-rig switch for the depth-2 train (gt-s47qp4):
	// GateAheadFor reads it; nil, an empty list and a rig not listed are off.
	GateAhead *GateAheadConfig `json:"gate_ahead,omitempty"`

	// PinCopy is the per-rig switch for the pin copy (dv-2t4cs); off by default.
	PinCopy *PinCopyConfig `json:"pin_copy,omitempty"`
}

// ReviewPoolConfig is the review_pool block of the landing worker. Its Rigs
// means the reverse of LandingWorkerConfig.Rigs: there, empty means every rig;
// here the pool is for the listed rigs only, so empty lists no rig.
type ReviewPoolConfig struct {
	// Rigs are the rigs the pool is on for. A rig not listed is not in the pool.
	Rigs []string `json:"rigs,omitempty"`

	// MaxConcurrent is how many reviews may run at once. Zero is unset.
	MaxConcurrent int `json:"max_concurrent,omitempty"`

	// ReuseExpiryStr is retired (gt-jzke8q): no code reads it, because a stored
	// review is never refused for its age. It is declared, like the other
	// retired keys, so a settings file that still carries reuse_expiry decodes
	// under strict decoding and is kept verbatim. Delete the key by hand.
	ReuseExpiryStr string `json:"reuse_expiry,omitempty"`
}

// reviewPoolDefaultMax is how many reviews may run at once when
// max_concurrent is 0 (unset).
const reviewPoolDefaultMax = 3

// reviewPoolMaxLimit is the largest max_concurrent the pool accepts.
const reviewPoolMaxLimit = 8

// ReviewPoolFor answers whether the review pool is on for rig and how many
// reviews may run at once. A nil config or ReviewPool, and a rig not listed in
// Rigs, is off with no error. max_concurrent is checked whenever the block is
// present: 0 gives reviewPoolDefaultMax, 1 to 8 are kept, and anything else is
// an error with on false, so the caller leaves the pool off and reports the
// error. The check holds for a rig not listed, so a bad value is never silent.
// reuse_expiry is retired and read by nothing (gt-jzke8q).
func (c *LandingWorkerConfig) ReviewPoolFor(rig string) (on bool, max int, err error) {
	if c == nil || c.ReviewPool == nil {
		return false, 0, nil
	}
	rp := c.ReviewPool
	max = rp.MaxConcurrent
	switch {
	case max == 0:
		max = reviewPoolDefaultMax
	case max < 0 || max > reviewPoolMaxLimit:
		return false, 0, fmt.Errorf("patrols.landing_worker.review_pool.max_concurrent is %d: want 0 (default %d) or 1 to %d",
			rp.MaxConcurrent, reviewPoolDefaultMax, reviewPoolMaxLimit)
	}
	if !slices.Contains(rp.Rigs, rig) {
		return false, 0, nil
	}
	return true, max, nil
}

// DeferredBookkeepingConfig is the deferred_bookkeeping block of the landing
// worker: bookkeeping is deferred for the listed rigs only, so unlike
// LandingWorkerConfig.Rigs an empty list means no rig.
type DeferredBookkeepingConfig struct {
	// Rigs are the rigs whose bookkeeping is deferred. A rig not listed keeps
	// the inline path.
	Rigs []string `json:"rigs,omitempty"`
}

// DeferredBookkeepingFor reports whether rig's landing worker defers its
// bookkeeping; a nil config, a nil block and a rig absent from Rigs are off.
func (c *LandingWorkerConfig) DeferredBookkeepingFor(rig string) bool {
	if c == nil || c.DeferredBookkeeping == nil {
		return false
	}
	return slices.Contains(c.DeferredBookkeeping.Rigs, rig)
}

// GateAheadConfig is the gate_ahead block of the landing worker: the depth-2
// train (gt-s47qp4) is on for listed rigs only, so an empty list means none.
type GateAheadConfig struct {
	// Rigs are the rigs allowed to gate a candidate ahead; an unlisted rig
	// keeps the serial path.
	Rigs []string `json:"rigs,omitempty"`

	// MinReady is how many candidates must be ready ahead of the one gated
	// ahead; a value below gateAheadMinReady reads as gateAheadMinReady.
	MinReady int `json:"min_ready,omitempty"`
}

// gateAheadMinReady is the smallest min_ready the depth-2 train accepts: a
// second candidate ahead is only worth starting when two are ready.
const gateAheadMinReady = 2

// GateAheadFor reports whether rig's landing worker may gate a second
// candidate ahead of its turn, and the minimum number of ready candidates it
// needs. A nil config, nil block, empty list and unlisted rig are off; a
// listed rig is on with min_ready, gateAheadMinReady when unset or below it.
func (c *LandingWorkerConfig) GateAheadFor(rig string) (on bool, minReady int) {
	if c == nil || c.GateAhead == nil || !slices.Contains(c.GateAhead.Rigs, rig) {
		return false, 0
	}
	minReady = c.GateAhead.MinReady
	if minReady < gateAheadMinReady {
		minReady = gateAheadMinReady
	}
	return true, minReady
}

// PinCopyConfig is the pin_copy block: on for listed rigs only, so an empty
// list means none (dv-2t4cs).
type PinCopyConfig struct {
	// Rigs are the rigs that may copy the pins; an unlisted rig keeps the hand re-pin.
	Rigs []string `json:"rigs,omitempty"`
	// TrustPaths are the files and directories whose change makes the pin check untrustworthy.
	TrustPaths []string `json:"trust_paths,omitempty"`
}

// PinCopyFor reports whether rig's landing may copy the gate's pin digests, and
// the trust paths that make it fall back. A nil config or block, an empty rig
// name, an unlisted rig, an empty trust_paths and any unclean path are off; the
// paths are a copy, so a caller cannot change the config.
func (c *LandingWorkerConfig) PinCopyFor(rig string) (on bool, trustPaths []string) {
	if c == nil || c.PinCopy == nil || rig == "" || !slices.Contains(c.PinCopy.Rigs, rig) || len(c.PinCopy.TrustPaths) == 0 {
		return false, nil
	}
	for _, p := range c.PinCopy.TrustPaths {
		if !cleanTrustPath(p) {
			return false, nil
		}
	}
	return true, slices.Clone(c.PinCopy.TrustPaths)
}

// cleanTrustPath reports whether p is non-empty, relative, and holds no backslash, glob or "..".
func cleanTrustPath(p string) bool {
	if p == "" || filepath.IsAbs(p) || strings.ContainsAny(p, `\*?[`) {
		return false
	}
	return !slices.Contains(strings.Split(p, "/"), "..")
}

// ForgejoWorkerConfig is the landing worker's town-level Forgejo block. The
// half that changes per rig — the remote URL, the gate workflow, the bot
// logins and the mirror target — is merge_queue.forgejo, resolved by
// rig.ResolveForgejoConfig. What is left is the same for every rig, which is
// why it is daemon.json's and not a rig's (gt-fn9e6.3).
type ForgejoWorkerConfig struct {
	// TokenDir is the directory holding the per-role bot tokens, read by the
	// Forgejo client as <token_dir>/forgejo-<role>.env, mode 600. Empty means
	// DefaultForgejoTokenDir: $XDG_CONFIG_HOME/gt, else ~/.config/gt, the
	// path the epic names. The key names a directory, never a token: a token
	// value here would be a secret in config, which the design forbids.
	TokenDir string `json:"token_dir,omitempty"`
}

// ForgejoTokenDir returns the directory the per-role Forgejo token files live
// in: the configured directory, else DefaultForgejoTokenDir. Nil-safe.
func (c *LandingWorkerConfig) ForgejoTokenDir() (string, error) {
	if c != nil && c.Forgejo != nil && c.Forgejo.TokenDir != "" {
		return c.Forgejo.TokenDir, nil
	}
	return DefaultForgejoTokenDir()
}

// DefaultForgejoTokenDir returns the host's default token directory:
// $XDG_CONFIG_HOME/gt when set, else ~/.config/gt (the path the epic names
// for forgejo-<role>.env).
func DefaultForgejoTokenDir() (string, error) {
	return forgejoTokenDir(os.Getenv, os.UserHomeDir)
}

// forgejoTokenDir is DefaultForgejoTokenDir with its environment injected,
// the way config.ClaudeConfigDir is, so a test can pin the directory without
// mutating the process environment.
func forgejoTokenDir(getenv func(string) string, userHomeDir func() (string, error)) (string, error) {
	if xdg := getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "gt"), nil
	}
	home, err := userHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "gt"), nil
}

// LandingInfraConfig configures the landing_infra probe (gt-fn9e6.11). The
// probe exists to make a Forgejo or CI-runner outage visible; it changes
// nothing about landing, which keeps waiting out CI silence on its own
// infrastructure-retry path.
type LandingInfraConfig struct {
	// Enabled turns the probe on. Nil means on: a probe that must be switched
	// on cannot report the outage it exists for, and it does nothing where no
	// rig lands through Forgejo.
	Enabled *bool `json:"enabled,omitempty"`

	// IntervalStr is the wait between probe passes, as a string (e.g.
	// "60s"). Default 60s.
	IntervalStr string `json:"interval,omitempty"`

	// ExtraRepos names app repositories the patrol watches, each "owner/repo".
	ExtraRepos []string `json:"extra_repos,omitempty"`
}

// extraRepoPart is one owner or repo name: letters, digits, '.', '-', '_'.
var extraRepoPart = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ExtraRepo is one app repository the landing_infra patrol watches.
type ExtraRepo struct {
	Owner string
	Repo  string
}

// ExtraRepoRefs returns the extra_repos entries in order, a repeat dropped at
// its later position. A nil config or no entries gives none. A malformed
// entry is an error naming it.
func (c *LandingInfraConfig) ExtraRepoRefs() ([]ExtraRepo, error) {
	if c == nil {
		return nil, nil
	}
	var refs []ExtraRepo
	seen := make(map[ExtraRepo]bool, len(c.ExtraRepos))
	for _, entry := range c.ExtraRepos {
		owner, repo, ok := strings.Cut(entry, "/")
		if !ok || !validExtraRepoPart(owner) || !validExtraRepoPart(repo) {
			return nil, fmt.Errorf("landing_infra.extra_repos: %q is not owner/repo: want two non-empty parts of letters, digits, '.', '-' or '_'", entry)
		}
		ref := ExtraRepo{Owner: owner, Repo: repo}
		if seen[ref] {
			continue
		}
		seen[ref] = true
		refs = append(refs, ref)
	}
	return refs, nil
}

// validExtraRepoPart reports whether part is one owner or repo name: it matches
// extraRepoPart and is not a dot segment.
func validExtraRepoPart(part string) bool {
	return extraRepoPart.MatchString(part) && part != "." && part != ".."
}

// ClusterDriftEnabled reports whether the cluster_drift patrol runs, and
// answers false for a nil receiver, an absent block or an unset enabled, so a
// caller holding no patrol config needs no nil check of its own.
func (p *PatrolsConfig) ClusterDriftEnabled() bool {
	return p != nil && p.ClusterDrift != nil && p.ClusterDrift.Enabled
}

// RolePatrol returns the patrol entry for a role-shaped patrol ("handler"),
// or nil when the entry or the name is absent.
func (p *PatrolsConfig) RolePatrol(name string) *PatrolConfig {
	if p == nil {
		return nil
	}
	switch name {
	case "handler":
		return p.Handler
	}
	return nil
}

// Count returns how many patrol entries daemon.json declares, not counting
// the retired keys (dolt_backup, dolt_remotes, quota_dog, quota_resume, witness, deacon,
// patrol_watchdog).
func (p *PatrolsConfig) Count() int {
	if p == nil {
		return 0
	}
	n := 0
	v := reflect.ValueOf(*p)
	for i := 0; i < v.NumField(); i++ {
		if f := v.Field(i); f.Kind() == reflect.Pointer && !f.IsNil() {
			n++
		}
	}
	return n
}

// ContainerComposeFile is where a container town's compose file lives: rendered
// when the town is set up, and the file its container supervisor drives.
func ContainerComposeFile(townRoot string) string {
	return filepath.Join(townRoot, "daemon", "container", "compose.yml")
}

// ContainerKubeconfigFile is where the compose render writes the sandbox
// cluster's kubeconfig the container reads, derived because the host's file
// names 127.0.0.1, which inside the container is its own loopback.
func ContainerKubeconfigFile(townRoot string) string {
	return filepath.Join(townRoot, ".runtime", "container", "kubeconfig.yaml")
}

// MayBeContainerTown reports whether the town carries the compose file only a
// container town has. It reads no settings, so it answers when they cannot be
// read: a caller that cannot tell how the daemon is supervised asks it whether
// the daemon.lock pid could be a container's, which names nothing on this host.
// A compose file that cannot be statted for a reason other than being absent
// counts as present, so the answer fails toward the container.
func MayBeContainerTown(townRoot string) bool {
	_, err := os.Stat(ContainerComposeFile(townRoot))
	return err == nil || !errors.Is(err, fs.ErrNotExist)
}
