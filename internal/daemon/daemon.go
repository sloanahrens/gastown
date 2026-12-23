package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gofrs/flock"
	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/agentpause"
	"github.com/steveyegge/gastown/internal/bdgateway"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/backend"
	"github.com/steveyegge/gastown/internal/beadsql"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/doltbackup"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/events"
	gitpkg "github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/installpending"
	"github.com/steveyegge/gastown/internal/intent"
	jevattention "github.com/steveyegge/gastown/internal/jev/attention"
	jevconflict "github.com/steveyegge/gastown/internal/jev/conflict"
	"github.com/steveyegge/gastown/internal/jev/dedupe"
	jevdispatch "github.com/steveyegge/gastown/internal/jev/dispatch"
	"github.com/steveyegge/gastown/internal/jev/drift"
	"github.com/steveyegge/gastown/internal/jev/failcause"
	"github.com/steveyegge/gastown/internal/jev/landing"
	"github.com/steveyegge/gastown/internal/jev/logtriage"
	"github.com/steveyegge/gastown/internal/jev/omclass"
	"github.com/steveyegge/gastown/internal/jev/progress"
	"github.com/steveyegge/gastown/internal/jev/rework"
	jevrules "github.com/steveyegge/gastown/internal/jev/rules"
	"github.com/steveyegge/gastown/internal/jev/stale"
	"github.com/steveyegge/gastown/internal/jev/submission"
	jevthrash "github.com/steveyegge/gastown/internal/jev/thrash"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landworker"
	"github.com/steveyegge/gastown/internal/liveness"
	"github.com/steveyegge/gastown/internal/notify"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/reaper"
	"github.com/steveyegge/gastown/internal/reconcile"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/schedulerrun"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/slot"
	"github.com/steveyegge/gastown/internal/supervisor"
	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/templates"
	"github.com/steveyegge/gastown/internal/tmux"
	"github.com/steveyegge/gastown/internal/townconfig"
	"github.com/steveyegge/gastown/internal/townflight"
	"github.com/steveyegge/gastown/internal/townhealth"
	"github.com/steveyegge/gastown/internal/update"
	"github.com/steveyegge/gastown/internal/util"
	"github.com/steveyegge/gastown/internal/version"
	"github.com/steveyegge/gastown/internal/wisp"
	"gopkg.in/natefinch/lumberjack.v2"
)

// Daemon is the town-level background service.
// It ensures patrol agents (Deacon, Witnesses) are running and detects failures.
// This is recovery-focused: normal wake is handled by feed subscription (bd activity --follow).
// The daemon is the safety net for dead sessions, GUPP violations, and orphaned work.
type Daemon struct {
	// gateRunLog is the last failed append to the gate-run log, which the
	// gate-run-log attention item reads (gt-nwea8n).
	gateRunLog gateRunLogFailure

	// outboxApply is the ended seats whose outbox apply failed, which the
	// outbox-apply-failed attention item reads (gt-eduqxx).
	outboxApply outboxApplyFails

	// heartbeatPanics is the newest recovered panic per heartbeat step, which
	// the heartbeat-step-panic attention item reads for an hour (gt-2gtjpn).
	heartbeatPanics heartbeatPanicRecords

	// overrunCursorBead is the first seat the last overrun pass's budget did not reach, whose
	// bead the next pass starts its reads at; empty starts at the first seat (gt-va12ze). Only
	// the overrun pass, one at a time, reads and writes it.
	overrunCursorBead string

	// sweepInClusterFn decides whether the sweep's kubectl steps use the pod's
	// service account; nil reads this process (sweeprunner.HostInClusterWithoutContext).
	// sweepInClusterLog logs that decision once (gt-2by0ke).
	sweepInClusterFn  func(context string) bool
	sweepInClusterLog logLatch

	// crashSkipLog logs a polecat's "Skipping crash detection" reason once
	// per state, not every heartbeat (gt tail noise).
	crashSkipLog logLatch

	// seatShadowLog logs a seat's agentbead_shadow disagreement when it starts
	// or changes, not once per patrol tick: each tick builds a fresh
	// patrolScanHost, so the latch lives on the Daemon the host reads
	// (gt-eyph71).
	seatShadowLog logLatch

	// promoteViaLog logs a rig's promote_via opt-out once, not on every
	// verdict and tier-sweep call that builds its promoter (gt-mxa3op).
	promoteViaLog logLatch

	// rigGitLocks maps a rig name to that rig's lander lock (lander.WithGitLock), so a daemon
	// write to the rig's shared bare repository runs beside the landing worker's git calls, not
	// through them (gt-h6epz6). A zero sync.Map is ready to use.
	rigGitLocks sync.Map

	// redHoldUnread holds the rigs whose sweep record the last red hold step
	// could not read, so an outage logs once, not every heartbeat (gt-583rx6).
	redHoldUnread map[string]bool

	// townStateNightlyLog logs the nightly town-state backup's off reason once
	// per day, so a cycle that runs twice in one day (a request and the
	// window) does not repeat it (gt-5dgbcy).
	townStateNightlyLog logLatch

	// deprecatedMaintenanceLog logs the retired scheduled_maintenance keys
	// once per distinct key set on every tick (gt-o5qf65).
	deprecatedMaintenanceLog logLatch

	// flagHeldLog logs a held maintenance flag's refusal (gt-y93ft9).
	flagHeldLog logLatch

	// townStateNightlyStep, when a test sets it, replaces the night's export so
	// the wiring tests count the step's calls; production leaves it nil and the
	// step runs maintenanceTownStateBackup (gt-i3880l).
	townStateNightlyStep func(root string, now time.Time) error

	// omConfigRead, when a test sets it, replaces the rig .om.json read so the
	// unit tier starts no git; nil reads the production bare repo (gt-qhk1ri).
	omConfigRead func(rig string) ([]byte, error)

	// sandboxRecordCursor is the name the last sandbox record pass ended on.
	// The next pass starts after it, so the walk rotates over the records and
	// survives records coming and going between ticks.
	sandboxRecordCursor string

	// sandboxRequestEndedMarker asks a sandbox whether its ended marker is set
	// for the sandbox CPU request step; nil asks the gateway (gt-y3lxve). A seam
	// for the unit tier, which has no gateway to exec in.
	sandboxRequestEndedMarker func(gateway, name string) (bool, error)
	// sandboxRequestLowered remembers the seats whose pod CPU request the
	// request step has lowered, so a later heartbeat does not lower them again
	// (gt-y3lxve).
	sandboxRequestLowered map[string]bool
	// sandboxRequestRefused remembers the seats refused for a name no retry can fix (gt-dg31ij).
	sandboxRequestRefused map[string]bool
	// podOOMRead remembers the kills whose pod row was written (gt-locdrl).
	podOOMRead map[podOOMKey]bool

	// movedOnCursor is the rig/name of the last kept record the moved-on pass
	// read, so the next tick starts after it and a kept record cannot spend
	// every tick's budget.
	movedOnCursor string

	// keptDropCursor is the rig/name the last kept-record drop pass ended on, so
	// the next pass starts after it and a bounded pass cannot starve a record.
	keptDropCursor string
	// keptDropLogged is the last keep message logged for each kept record the
	// drop pass left, so an unchanged keep is logged once and not on every tick.
	keptDropLogged map[string]string

	// gatewayTallies counts, per kept sandbox seat, the patrol ticks its gateway
	// has stayed silent, in memory so the alarm does not depend on the kept
	// record being written (sandbox_gateway_retry.go, gt-7h38pd).
	gatewayTalliesMu sync.Mutex
	gatewayTallies   map[string]gatewayTally

	// hb is the heartbeat in flight: its step and the lock between an
	// abandoned heartbeat and shutdown (heartbeat_signal.go, gt-lbqgz).
	// hbGrace overrides heartbeatSignalGrace in tests.
	hb      heartbeatRun
	hbGrace time.Duration
	// draining is set by a SIGTERM drain (shutdown_drain.go): no spec-dispatch
	// tick or tier sweep starts while the landing pass in flight finishes.
	// drainBound and onDrainHold are test seams on the drain (drainBound
	// overrides ShutdownDrainBound; onDrainHold runs once the hold is taken and
	// the in-flight counts are read).
	draining    atomic.Bool
	drainBound  time.Duration
	drainPoll   time.Duration
	onDrainHold func()
	// attention is the background attention tick (attention_background.go,
	// gt-zszj0).
	attention attentionRun
	// bookQueues are the rigs' deferred-bookkeeping queues (landing_bookqueue.go),
	// keyed by queue so rebuilding a rig's worker keeps an older busy one: shutdown
	// waits for each, so the exit does not kill a job mid-record (gt-yzgory).
	// bookQueueBound and bookQueueWaitFn are test seams (the bound, and a hook that
	// must not block, run once the wait has begun).
	bookQueuesMu    sync.Mutex
	bookQueues      map[*landworker.BookQueue]string
	bookQueueBound  time.Duration
	bookQueueWaitFn func()
	// sweepSmoke is the start-time smoke launch goroutine (tier_sweep_smoke.go),
	// so a wait can join it (gt-fgglou). sweepSmokeWait and sweepSmokeWaitBegun
	// are test seams (the bound, and a hook that must not block, run once the
	// wait has begun).
	sweepSmoke          sync.WaitGroup
	sweepSmokeWait      time.Duration
	sweepSmokeWaitBegun func()
	// reviewPoolEnv is the environment the review-pool wiring reads om's config
	// location through (landing_review_pool.go). The zero value is production:
	// os.LookupEnv, os.UserHomeDir and os.Stat. A unit test sets it so om's
	// config file is the test's own (gt-lmflya).
	reviewPoolEnv reviewPoolEnv
	// bootGate is the boot standby (boot_gate.go, gt-niooz0): the poller's last
	// answer, which standbyReason reads. New builds it from the real probe set;
	// a daemon built without one (a test that does not set it) reads healthy.
	bootGate *bootGate
	// keptEventsMu serializes appends to the town dashboard events file, so each
	// keepEvents call folds onto the file the one before it left rather than
	// writing back a stale read that drops the other's alert (kept_events.go,
	// gt-t82cc5).
	keptEventsMu sync.Mutex
	// alerter turns the attention transitions into the wake alerts keepEvents
	// keeps (attentionTick, gt-n3lyiq). It is created on the first tick that
	// needs it, so a daemon built as a literal needs no setup; only the tick
	// goroutine reads or writes it.
	alerter *dashboard.Alerter

	config       *Config
	patrolConfig *DaemonPatrolConfig
	tmux         sessionTmux
	logger       *log.Logger
	ctx          context.Context
	cancel       context.CancelFunc
	doltServer   *DoltServerManager

	// patrolMu guards patrolConfig and patrolFailure, which the patrol-config
	// heartbeat step swaps on an edit (patrol_reload.go). Readers take the
	// config through patrol(), never the field.
	patrolMu      sync.RWMutex
	patrolFailure *patrolLoadFailure
	// patrolStamp is what the patrol config's files looked like when they were
	// last read. Heartbeat goroutine only, and New.
	patrolStamp patrolStamp
	// onPatrolRead is a test seam: it runs after each patrol() read, outside
	// the lock, so a test can swap the config between a reader's check and its
	// next read.
	onPatrolRead    func()
	tickerCadenceMu sync.Mutex
	tickerCadence   map[string]time.Duration

	// disabledPatrols is loaded from town settings (disabled_patrols field).
	// Provides a simple way to disable individual patrol dogs without editing
	// the daemon patrol config (settings/config.json's "daemon" section; the
	// legacy mayor/daemon.json on a town gt config migrate has not moved).
	// Checked by
	// isPatrolActive alongside patrolConfig.
	disabledPatrols map[string]bool

	// updateStarter starts the prepared update command and returns the wait
	// that reaps it; nil starts the command and waits with exec's own Start
	// and Wait. A test injects one to prove the reap runs on its own goroutine
	// (update_trigger.go).
	updateStarter updateProcessStarter
	// updateRemoteRun runs the git command that reads main's tip from origin
	// for the failed-run hold; nil is update.ExecRun. A test answers it so no
	// test reaches a remote (update_trigger.go).
	updateRemoteRun update.RunFunc
	// updateTrigger is the update block's own state: the launch seam (New wires
	// it to (*Daemon).launchUpdate; a test replaces it), the launch and refusal
	// clocks, and the last settings error logged.
	updateTrigger updateTriggerState
	// updateJob creates the roll's Job in the cluster when the daemon runs as a
	// pod (update_job.go). New wires the kubectl client; nil refuses a launch.
	updateJob updateJobClient
	// updateJobEncode writes the rendered Job; nil is updatejob.YAML. A test
	// injects a failing encoder to drive the encode refusal.
	updateJobEncode updateJobEncoder
	// updateAlerts is the update job's alert latch (update_alerts.go): the
	// keys this daemon run has raised and not yet cleared.
	updateAlerts updateAlertLatch
	// rollMaintMu guards rollMaint, the pod's pre-roll maintenance outcome
	// (update_maintenance_before_roll.go), and rollMaintSet; the attention item reads them (gt-b3dag7).
	rollMaintMu  sync.Mutex
	rollMaint    update.MaintenanceOutcome
	rollMaintSet bool

	// Mass death detection: track recent session deaths
	deathsMu     sync.Mutex
	recentDeaths []sessionDeath

	// PATCH-006: Resolved binary paths to avoid PATH issues in subprocesses.
	gtPath string
	bdPath string

	// notifier sends mail, nudges and escalations; nil means gt run as the
	// daemon (see notify()).
	notifier notify.Notifier

	// escalationCloseRefresh rewrites a live idle seat's TASK.md before its close nudge (gt-qgqtwt); nil writes nothing, and only New sets it.
	escalationCloseRefresh func(rig, name, beadID string) (session.SandboxTaskRefreshResult, error)

	// clock times the daemon's own waits (see clk()); nil is the real clock.
	clock clockwork.Clock

	// execCmd runs the gt, bd and helper subprocesses the daemon builds (see
	// runCmd); nil runs them for real. Tests set it to a fakeCLI.
	execCmd cmdRunFunc

	// pluginRuns is the plugin run ledger dispatchPlugins reads cooldown gates
	// from and records runs to; nil reads the town's beads database
	// (plugin.NewRecorder). Tests set it to count a tick's ledger reads
	// (gt-3bqfy).
	pluginRuns pluginRunSource

	// cloudReportsDir names the cloud patrol's reports directory the
	// cloud-check plugin's failure key reads finding ids from; nil reads
	// config.CloudReportsDir. Tests inject a fixture directory (gt-ggd75).
	cloudReportsDir func() string

	// cloudDSN is what the cloud-check run remembers of the Postgres ledger's
	// DSN file: its empty-file attention item and the hour's log hold (see
	// checkCloudDSN).
	cloudDSN cloudDSNWatch

	// getenv reads the environment the start names its owner from
	// (DetectSelf) and the gateway URL the pod roll's Job is given; nil reads the
	// process environment. Tests set it so a start and a launch run under an
	// environment fixture.
	getenv func(string) string

	// lookupHost resolves the gateway host name a pod roll's Job is given (see
	// gatewayURLForJob); nil is net.DefaultResolver. The lookup is bounded by
	// updateJobLookupTimeout. Tests set it so no test reaches a resolver.
	lookupHost lookupHostName

	// hostname names the host a manual owner's id carries (see
	// hostnameOrOS); nil reads os.Hostname. Tests set it to drive the failed
	// read, which refuses a manual start.
	hostname func() (string, error)

	// ownerProbe reads whether the owner a state.json records is running (see
	// guardStartup); nil reads docker, launchd and systemd for real. Tests set
	// it so a start never runs a supervisor command.
	ownerProbe OwnerProbe

	// logPreexisted is whether daemon.log existed before New wrote to it. New
	// logs the patrol config and PATH before Run starts, so the startup guard
	// reads this snapshot rather than the file's presence (gt-qpeei.27).
	logPreexisted bool

	// owner is what started this daemon (DetectSelf), named once at the start
	// and stamped onto every state this process saves (see saveState), so no
	// writer drops it. nil before the start names it.
	owner *Owner

	// cpuIdleFn replaces the production read of the host's CPU idle percent
	// in checkPressure (pressure.go); nil runs top. It returns an error for a
	// reading that could not be taken.
	cpuIdleFn func() (float64, error)

	// hostTop replaces the top probe hostCPUIdle samples and parses; nil runs
	// top on the host. A test injects a canned sample so its outcome does not
	// depend on the host's load (gt-fbf5n).
	hostTop func(context.Context) ([]byte, error)

	// loadSample replaces the one-minute load the load-history step reads; nil
	// reads hoststat.SampleLoad on the host. A test injects a fixed reading so
	// the history it writes does not depend on the host's load (gt-63actu).
	loadSample func(context.Context) *float64

	// pressureScaleWarn makes checkPressure warn once that the configured
	// CPU threshold is past the 1.0 a busy share can reach.
	pressureScaleWarn sync.Once

	// openWorkBeads opens the beads client the daemon's work-bead reads go
	// through, given bd's whole environment (see workBeads) and the deadline
	// for one read; nil is bd at bdPath run from the town root. Tests answer
	// from a beadsfake.
	openWorkBeads func(env []string, timeout time.Duration) workBeadReader

	// releaseQuestionHold removes the question-held label from one bead in the
	// bead's own database; nil writes it through beads.New (gt-oel22l).
	releaseQuestionHold func(id string) error

	// openRecoveryBeads opens the agent-bead client the crash path's stale
	// hook reap reads and resets (see patrolScanHost.recoveryBeads); nil is
	// the routed bd. Tests answer from a beadsfake.
	openRecoveryBeads func(env []string) beads.Client

	// openUsageRecords opens the town's usage_records store the seat-end and
	// om-review writers file each record's row in (see usageRecords). It has no
	// default: nil opens nothing, so a daemon a test builds reaches no database
	// and its writers report the row not written. New wires bd against the town
	// database; tests answer from a beadsfake.
	openUsageRecords func() usageRecordStore

	// openOverrunBeads opens the store the overrun stop's ownership re-check
	// reads the stopped seat's bead through (overrunStopSeams); nil is the
	// routed bd. Tests answer from a beadsfake.
	openOverrunBeads func() overrunHandBackStore

	// readSandboxRecord reads the sandbox record of a session (see
	// readSandboxRecordFor); nil reads session.ReadSandboxRecord. Tests
	// inject a counting reader so a step that reads the record twice fails.
	readSandboxRecord func(townRoot, session string) (session.SandboxRecord, bool, error)

	// sandboxOutboxResultPresent answers whether a sandbox seat's outbox holds
	// the result it left; nil is session.SandboxOutboxResultPresent.
	sandboxOutboxResultPresent func(gateway, name string) (bool, error)

	// sandboxOutboxMoveAside moves a sandbox seat's leftover outbox aside; nil is session.SandboxOutboxMoveAside.
	sandboxOutboxMoveAside func(gateway, name, tag string) error

	// sandboxGitRunnerFn builds the in-sandbox git runner the overrun stop saves
	// a sandbox seat's work through (see sandboxGitRunnerFor); nil is
	// session.SandboxGitRunner. Tests hand it a scripted runner.
	sandboxGitRunnerFn func(townRoot string, rec session.SandboxRecord) (func(dir string, args ...string) ([]byte, error), error)

	// sandboxStreamCutFn answers whether a sandbox seat's newest transcript ends
	// in a cut stream (see sandboxStreamCutFor); nil asks the sandbox backend.
	// Tests answer from a fake.
	sandboxStreamCutFn func(townRoot string, rec session.SandboxRecord) (bool, error)

	// sandboxStreamCutAtFn answers whether a sandbox seat's newest transcript
	// ends in a cut stream and when that cut was written (see
	// sandboxStreamCutAtFor); nil asks the sandbox backend. Tests answer from a fake.
	sandboxStreamCutAtFn func(townRoot string, rec session.SandboxRecord) (bool, time.Time, error)

	// sandboxExists asks a gateway whether it has a sandbox of that name (see
	// patrolScanHost.sandboxStillExists); nil asks the real gateway. Tests
	// answer from a stub.
	sandboxExists func(gateway, name string) (bool, error)

	// patrolScanGateRunner is one database's `bd gate check --type=<gateType>`
	// for the daemon's own patrol_scan tick (see runPatrolScan); nil means the
	// real `bd gate check`. A seam for the unit tier, which cannot start bd.
	patrolScanGateRunner func(rig, gateType string) (string, error)

	// schedulerDeps are the collaborators scheduled dispatch runs on (the
	// sling and the polecat-capacity probe, both in package cmd). Set through
	// SetSchedulerDeps; empty means this daemon does not dispatch.
	schedulerDeps schedulerrun.Deps

	// schedulerPass runs one scheduled-dispatch pass; nil means
	// schedulerrun.Run. Tests replace it to drive a report without a store
	// (gt-5jgv7r).
	schedulerPass func(ctx context.Context, opts schedulerrun.Options, deps schedulerrun.Deps) (schedulerrun.Report, error)

	// schedulerStore is the stores the last scheduled-dispatch pass skipped,
	// the record the attention collector reads. The dispatch heartbeat and the
	// attention tick share it, so it is built once under schedulerStoreMu.
	schedulerStore   *schedulerStoreCollector
	schedulerStoreMu sync.Mutex

	// specSplitDeps are the collaborators the spec_split step runs on. The
	// apply lives in package cmd, which starts this daemon, so it arrives
	// through SetSpecSplitDeps rather than the daemon reaching back for it
	// (gt-tal4li). A test also replaces the candidate reader here.
	specSplitDeps SpecSplitDeps

	// lastTownHealth is the previous health report, the baseline for the
	// heartbeat advance check. Heartbeat goroutine only.
	lastTownHealth *townhealth.Report

	// ticksUnknown are the patrols whose tick the previous health read found
	// UNKNOWN, so the tick log carries one line per change rather than one per
	// heartbeat (townhealth.go, gt-gg176y). Heartbeat goroutine only.
	ticksUnknown map[string]bool

	// lastAttention is the previous attention tick: the queue state it wrote
	// and the rejection-note cache (see attentionCache). Heartbeat goroutine
	// only.
	lastAttention *attentionCache

	// idleUnderHoldEscalatedMu guards the idle-under-hold escalation state, so
	// one continuous hold escalates once per oldest-reason start and a later
	// tick sends nothing more (gt-mgaetw). idleUnderHoldEscalated holds the
	// sent keys; the key itself is derived from the hold record each tick.
	idleUnderHoldEscalatedMu sync.Mutex
	idleUnderHoldEscalated   map[string]bool

	// clusterDriftCache keeps the drift collector's last answer across
	// attention ticks, which rebuild their sources each heartbeat, so the
	// compare runs once per clusterDriftInterval (cluster_drift_cache.go,
	// gt-menvlj).
	clusterDriftCache clusterDriftCache
	// clusterDriftCompare is the drift collector's compare, injected so it
	// reads no cluster. New wires the real one (gt-v49mtr); a daemon a test
	// builds without that step keeps the unreadable answer for a nil compare
	// (gt-menvlj).
	clusterDriftCompare func(ctx context.Context) (clusterDriftResult, error)
	// clusterDriftRunMem is the drift patrol's last-run time as this process
	// recorded it, written by each real compare run (gt-djod2x).
	clusterDriftRunMem patrolLastRunMemory

	// seatUnreachable is the polecat-health pass's outage tracker, and the
	// items the attention tick's collector reads from it
	// (seat_unreachable_patrol.go, gt-q6hafz). The pass and the collector run
	// on different goroutines, so the watch takes its own lock.
	seatUnreachable seatUnreachableWatch

	// controlNodes holds the control cluster's node names between attention
	// ticks, for controlNodeNameReuse (see controlNodeNames). Readings are never
	// held here.
	controlNodes controlNodeNames

	// hostProbes replaces the production reads of the attention host
	// collectors (attention_host.go); nil is production.
	hostProbes hostProbes
	// forgejoBaseURL replaces the production townForgejoBaseURL source of the
	// attention host collectors; nil is production. Tests set it so an
	// attentionSources built over a daemon never reads a rig's settings.
	forgejoBaseURL func() (string, error)

	// deployW is the deploy watch (deploy_watch.go), stored once it starts.
	// Its collector runs on the heartbeat goroutine and the watch itself on
	// its own, so the pointer is what they share. deployWatchMu guards the
	// start, which a town that cannot build a watch at first is allowed to
	// retry; deployWatchHold is the reason it last could not, logged once.
	deployW         atomic.Pointer[deployWatch]
	deployWatchMu   sync.Mutex
	deployWatchHold string

	// deployWatchBuild replaces the production builder (deploy_watch.go) in
	// tests; nil builds the real one.
	deployWatchBuild func() (*deployWatch, string)

	// townHealthSources replaces the health report's outside probes (Dolt
	// ping, backup root, slot status) in tests; nil probes for real.
	townHealthSources func(s *healthSources)

	// notifyRun runs the operator's health notify command with its argv (see
	// runNotifyCommand); nil execs it. Tests record the argv.
	notifyRun func(ctx context.Context, argv []string) error

	// openNoticeBeads opens the client the health-transition notice bead is
	// created through (see noticeBeads); nil is bd against the town database.
	openNoticeBeads func() notifyBeadWriter

	// prefixRegistryFn replaces the process-wide rig-prefix registry (see
	// prefixRegistry) in tests; nil reads session.DefaultRegistry().
	prefixRegistryFn func() *session.PrefixRegistry

	// openGitFn opens the git repository at a directory (see gitAt); nil
	// opens a *git.Git. Tests hand it a gitfake world.
	openGitFn func(dir string) daemonGit

	// overrunSeatGitFn replaces the handle overrunSeatGit picks for a seat
	// (see overrunSeatGit); nil is the seat's host worktree. Tests hand it a
	// recording fake, so they can prove which handle the overrun stop's save,
	// dirty check, push and reset ran on.
	overrunSeatGitFn func(seat overrunSeat) (daemonGit, error)

	// landingRemoteGitFn replaces the base handle a rig's landing worker builds
	// its remote on (see landingRemoteGitAt); nil is a *git.Git with the
	// config-read retry. Tests hand it a recording runner, so a delete's argv is
	// asserted without starting git.
	landingRemoteGitFn func(dir string) *gitpkg.Git

	// postLandIsAncestor is the ancestry reader a rig's post-land runner orders
	// its verdicts with (see newRigLandingWorker); nil reads the rig's own
	// repository. Tests hand it a fake.
	postLandIsAncestor func(ancestor, descendant string) (bool, error)

	// landingBeads is the landing worker's rig bead store and
	// landingEscalations the store its escalation check lists (see
	// landingEscalationOpen); nil opens the rig's and the town's. Tests hand
	// fakes.
	landingBeads       landworker.RetryInner
	landingEscalations beads.Client

	// landingBeadOpen opens a tracker rig's store when landingBeads is nil (see
	// LandingBeadStore); nil is backend.Open. Tests hand a fake.
	landingBeadOpen func(townRoot, beadsDir string, cfg backend.Config) (backend.Store, error)

	// endSandboxSeat is the step that ends a finished sandbox seat (see
	// sandboxSeatEnder); nil builds one over the daemon's own seams. Tests
	// record the seats it was asked to end.
	endSandboxSeat func(rig, name string, landing sandboxSeatLanding) bool

	// endRejectedSandbox ends a rejected seat's held sandbox at the rejection;
	// nil runs sandboxSeatEndHost().endRejectedSeatSandbox (gt-i1hxzr). bead is
	// the rejected landing's, and a seat still hooked to it is freed too.
	endRejectedSandbox func(rig, name, branch, bead string)

	// rulesCursorAt reads the stamp of the jev_rules battery's cursor (see
	// readRulesCursor) when set; nil reads it with battery.ReadCursor. A seam
	// for the unit tier, and for the unreadable cursor a real file need not
	// produce (gt-381oj).
	rulesCursorAt func(path string) (time.Time, bool, error)

	// sandboxSeatEndMu guards sandboxSeatEndStopped together with the count
	// below, so no seat end is added to the wait shutdown joins (see
	// startSandboxSeatEnd, stopSandboxSeatEnds).
	sandboxSeatEndMu      sync.Mutex
	sandboxSeatEndStopped bool
	// sandboxSeatEndCycles counts the sandbox seat ends in flight (see
	// startSandboxSeatEnd); shutdown joins them and tests wait on it.
	sandboxSeatEndCycles sync.WaitGroup

	// buildCommitFn replaces the daemon's own build commit (see buildCommit)
	// in tests; nil reads the version package's.
	buildCommitFn func() string
	// fullBuildCommitFn replaces the daemon's full build commit at start (see
	// startBuildCheckout) in tests; nil reads the version package's.
	fullBuildCommitFn func() (string, error)
	// hostNodeReadContextFn replaces hostNodeReadContext, the per-run deadline of
	// the node-disk read, so a test can count the deadlines a read creates.
	hostNodeReadContextFn func(context.Context) (context.Context, context.CancelFunc)
	// nodeDiskSpace replaces util.GetDiskSpace as the pod root's disk read (see
	// readPodRootDisk); nil reads the host filesystem.
	nodeDiskSpace func(path string) (*util.DiskSpaceInfo, error)

	// seams replaces the heartbeat, upgrade and main-branch
	// collaborators in tests (see daemonSeams); the zero value is production.
	seams daemonSeams

	// workspacePusher replaces the bd gateway pusher the workspace reconcile
	// pushes through (workspace_reconcile.go); nil uses the installed pusher,
	// which the reconcile installs from BD_GATEWAY_URL. Tests set it, so a
	// reconcile test opens no socket and installs nothing process-wide.
	workspacePusher bdgateway.WorkspacePusher

	// installWorkspacePusher receives the GatewayPusher the reconcile builds
	// from BD_GATEWAY_URL; nil installs it with bdgateway.SetWorkspacePusher.
	// Tests set it to record the install without touching the process-wide slot.
	installWorkspacePusher func(bdgateway.WorkspacePusher)

	// gatewayRefusals is the window over the bd gateway's refusal counters the
	// refusals attention collector grows its item from. It lives on the Daemon,
	// since attentionSources is rebuilt every tick (gt-xu8fkg).
	gatewayRefusals RefusalWindow

	// gatewayCap is the cap collector the bd_gateway.cap_hit read runs. It lives
	// on the Daemon for the same reason: its tracker's base must outlive the
	// attentionSources rebuilt each tick (gt-01bka3).
	gatewayCap gatewayCapCollector

	// gatewayUnreachable's base outlives the attentionSources rebuilt each tick (gt-w33hlr).
	gatewayUnreachable gatewayUnreachableCollector

	// workspaceDrift checks each gateway answer for drift and signals the reconcile
	// loop. startWorkspaceReconcile creates it; the installed pusher and the loop's
	// probe feed it, and a test calls observe on it to stand in for a gateway answer.
	workspaceDrift *workspaceDriftCheck

	// workspaceHTTP sends the gateway pusher's push and probe requests. Nil in
	// production (the pusher's own client); a test sets it to stand in for the gateway.
	workspaceHTTP bdgateway.HTTPDoer

	// workspaceReconcileDone closes when the reconcile loop started by
	// startWorkspaceReconcile returns, so a test can wait out the loop's last push
	// before it removes the town. Nil when no loop was started.
	workspaceReconcileDone chan struct{}

	// maint replaces scheduled maintenance's side effects in tests (see
	// maintenanceSeams); the zero value is production.
	maint maintenanceSeams

	// diskMaint replaces the disk_maintenance patrol's side effects in tests
	// (see diskMaintSeams); the zero value is production.
	diskMaint diskMaintSeams
	// diskMaintRunning is that patrol's single-flight guard.
	diskMaintRunning atomic.Bool
	// diskMaintTrimRunning is the single-flight guard of the cache trim's own
	// pass, which runs on a tick that finds a target pass already in flight
	// (gt-gg9hv.48, gt-pc65u7).
	diskMaintTrimRunning atomic.Bool
	// diskMaintEarlyRunning is the single-flight guard of the early cache trim's
	// disk read, which runs off the loop goroutine on a tick the gap allows
	// (gt-gg9hv.43).
	diskMaintEarlyRunning atomic.Bool
	// diskMaintAlertOnlyRunning is the single-flight guard of the busy tick's
	// alert-only pass, which reads the disks and applies their alerts when
	// nothing else due would read them (gt-gg9hv.53).
	diskMaintAlertOnlyRunning atomic.Bool
	// diskMaintSettled is when it last settled a window, as UnixNano: the
	// pass runs off the loop goroutine, so the marker it writes is atomic and
	// the loop only reads it.
	diskMaintSettled atomic.Int64
	// diskMaintSchedule is when each target with a cadence of its own last
	// concluded a run, and the settings the patrol refused to schedule
	// (gt-z6qre.17).
	diskMaintSchedule diskMaintSchedule
	// libraryKnownKeyPtr holds the version key the library seed's cache claim
	// is known to carry; nil until the freshness check sets it, so an unset key
	// reads apart from a set empty one (gt-6lz6i8). The accessor owns the plain
	// name because a field and a method cannot share it.
	libraryKnownKeyPtr atomic.Pointer[string]
	// libraryAttemptedKeyPtr holds the version key the library seed last
	// attempted, whatever the attempt's outcome; nil until the seed runs, so an
	// unset key reads apart from a set empty one (gt-rft1ax).
	libraryAttemptedKeyPtr atomic.Pointer[string]
	// diskMaintAlerts is the set of disk alert keys the patrol has open: it
	// alerts a disk once, and a clear needs a reading that says so.
	diskMaintAlerts diskMaintAlerts
	// diskGrowth is when each kept disk's growth ring last took a sample, and
	// the lock its writes run under (gt-gj8zbw).
	diskGrowth diskGrowthState
	// cacheTrimNoOp is the claims a completed cache trim left over twice the
	// cap, which the attention queue raises until a later pass reads one under
	// it or finds the claim gone (gt-gg9hv.46, gt-gg9hv.50).
	cacheTrimNoOp cacheTrimNoOp
	// cacheTrimParks is the claims whose trim failed, parked in memory: a daemon
	// restart clears it, and a person's release request frees one claim
	// (gt-o3jzx7, gt-5vuqv6). The trim pass writes it and a status read may read
	// it, so cacheTrimParksMu guards every access.
	cacheTrimParks   map[string]bool
	cacheTrimParksMu sync.Mutex
	// cacheTrimPendingClaims is the claims whose trim Job was still running when a
	// pass's wait ended, so the pass left it to finish. The claim route sets it
	// under cacheTrimPendingMu (gt-iwunf8).
	cacheTrimPendingClaims map[string]bool
	cacheTrimPendingMu     sync.Mutex
	// cacheTrimCtxSeen is a test seam: the context each cache trim cluster call
	// runs under and the call's verb (its arguments after the shared prefix, the
	// text cacheTrimVerb returns), handed over just before the call runs. nil in
	// production, where it costs one nil check. The fixture answers a kubectl call
	// by its verb and never sees whether a context ended the process, so a test of
	// the context a call is made under cannot go red without it. A package-level
	// hook in test code is refused by the test policy (no-global-swap), and a
	// per-Daemon field is how the file's other seams, the exec runner and the
	// clock, are shaped.
	cacheTrimCtxSeen func(ctx context.Context, verb string)
	// doltImage is the Dolt image check's item: the town's Dolt container runs
	// an image more than one patch release behind the newest release, which the
	// attention queue raises (gt-goda5m).
	doltImage doltImageCheck
	// doltGrants is the Dolt grants check's item: a served database has no
	// SELECT grant for a gateway account, which the attention queue raises
	// (dolt_grants_check.go).
	doltGrants doltGrantsCheck
	// pairReady is the pair check's items: a green commit newer than the running
	// daemon whose daemon and polecat images are both published, so a roll can
	// start (gt-4nlpw8).
	pairReady pairReadyCheck
	// doltImageDB opens the pool the image check's server read uses, replacing
	// sql.Open in a test so the read's failure paths need no server (gt-w9wdav).
	doltImageDB doltImageOpenDB
	// ciCacheTrimRunning is the single-flight guard of the CI build-cache trim's
	// pass, which runs on its own interval whatever the town is doing
	// (gt-gg9hv.57).
	ciCacheTrimRunning atomic.Bool
	// ciEnginePruneRunning is the single-flight guard of the CI runner's engine
	// prune pass, which runs on its own interval whatever the town is doing
	// (gt-i02983).
	ciEnginePruneRunning atomic.Bool
	// sweepRunsPruneRunning is the single-flight guard of the sweep-runs prune
	// pass, which runs on its own interval whatever the town is doing.
	sweepRunsPruneRunning atomic.Bool

	// hmSync replaces the hm_sync patrol's clock and run seam in tests (see
	// hmSyncSeams); the zero value is production.
	hmSync hmSyncSeams
	// hmSyncRunning is that patrol's single-flight guard.
	hmSyncRunning atomic.Bool
	// hmSyncLastRun is when it last finished a sync, as UnixNano: the pass runs
	// off the loop goroutine, so the marker it writes is atomic and the loop
	// only reads it.
	hmSyncLastRun atomic.Int64
	// hmSyncAlerts is that patrol's memory of whether hmsync:stale is open, and
	// the alert functions a test replaces (see hm_sync_alert.go).
	hmSyncAlerts hmSyncAlerts

	// cloudCheck replaces the cloud_check patrol's clock, runner, key lookup and
	// side effects in tests (see cloudCheckSeams); the zero value is production.
	cloudCheck cloudCheckSeams
	// cloudCheckRunning is that patrol's single-flight guard.
	cloudCheckRunning atomic.Bool
	// cloudCheckLastRun is when it last finished a check, as UnixNano: the pass
	// runs off the loop goroutine, so the marker it writes is atomic and the loop
	// only reads it.
	cloudCheckLastRun atomic.Int64
	// cloudCheckNoKeyOnce holds the unconfigured line to one per daemon run.
	cloudCheckNoKeyOnce sync.Once
	// cloudCheckAlertRaised is set while the patrol's one failure item is open,
	// so a good run clears it and a key that was never raised clears nothing.
	cloudCheckAlertRaised atomic.Bool
	// cloudCheckReleasebotAlertRaised is set while the good run's release bot
	// item is open, so a report without one clears it.
	cloudCheckReleasebotAlertRaised atomic.Bool

	// rigOperational memoizes each rig's docked/parked determination for a short
	// window, so the many per-rig-per-heartbeat call sites share one lookup
	// instead of each paying a bd subprocess - which, on a CPU-starved host,
	// costs its entire 60s budget (gt-4nu3).
	//
	// Concurrent by design: isRigOperational runs on the heartbeat goroutine
	// (patrol rig filters) and on rigPool workers (witness/refinery auto-start).
	rigOperational rigOperationalCache

	// rigStatusAlert / rigStatusClear raise and close the escalation for a rig
	// whose docked/parked status cannot be read - the condition that silently
	// suppresses auto-start for that rig. New wires them to the daemon's alert
	// helpers; they stay nil on a zero-value Daemon (unit tests), which logs
	// the failure but has no town to escalate into (gt-4nu3).
	rigStatusAlert func(key, source, message string)
	rigStatusClear func(reason string, keys ...string)

	// rigBeadShowFn replaces the bd show behind the rig docked/parked read in
	// tests; nil runs bd (see showRigBead).
	rigBeadShowFn func(rigPath, rigBeadID string) (*beads.Issue, error)

	// rigBeadRunner runs every bd call of the rig docked/parked read through
	// this function instead of a subprocess (beads.WithRunner), so a unit test
	// exercises the real beads wrapper in process: the argv it builds, its
	// machine-mode parsing and its failure classification. nil runs bd.
	rigBeadRunner func(ctx context.Context, args []string) (stdout, stderr []byte, err error)

	// rigStatusSleep waits out rigStatusRetryDelay before the retry of a failed
	// rig identity-bead read; nil waits on clk(). Tests record the waits.
	rigStatusSleep func(time.Duration)

	// checkpointRevertAlert raises the escalation for a checkpoint_dog WIP
	// commit that would revert content already merged to main (gt-2bp8). New
	// wires it to the daemon's alert helper; it stays nil on a zero-value
	// Daemon (unit tests), which logs the refusal but has no town to escalate
	// into.
	checkpointRevertAlert func(key, source, message string)

	// scripts tracks script-type plugins whose run.sh is executing
	// in-process (gt-fo2k). Lazily created; safe for concurrent use.
	scripts     *scriptRunner
	scriptsOnce sync.Once

	// supervisor holds the only Kill and Restart the daemon uses (see
	// sup()); tests may set it, otherwise it is built on first use.
	supOnce    sync.Once
	supervisor *supervisor.Supervisor
	// restartSeatFn replaces restartSeat, the supervisor's restart executor,
	// in tests that cannot run the role managers against a fake tmux.
	restartSeatFn func(supervisor.Seat) error
	// assessWhereItLivesFn replaces session.AssessWhereItLives, the assessment
	// assessSeatRead runs, in tests that cannot make a sandboxed seat.
	assessWhereItLivesFn func(townRoot string, host liveness.Probe, in liveness.Input) liveness.Result

	// patrolRestartFails holds each seat's run of consecutive failed
	// patrol-scan restarts under its alert key, so a seat whose restart
	// keeps failing the same way is escalated once instead of retried
	// silently (gt-6hhp8). patrolRestartTried holds the keys a scan of the
	// current rig tried to restart, so the scan's end can break the runs it
	// did not continue. Created on first write; guarded by the mutex.
	// patrolRestartCleared holds the keys whose alert this process has cleared
	// since the seat's last failed restart, so a steady success does not ask
	// the town to clear again (gt-7tz5f).
	patrolRestartFailsMu sync.Mutex
	patrolRestartFails   map[string]patrolRestartFailure
	patrolRestartTried   map[string]bool
	patrolRestartCleared map[string]bool
	// patrolRestartEscalated counts each seat's failed restarts in a row while
	// the scan resumes it on its closed escalation, keyed by patrolRestartKey,
	// "|", and the bead (gt-wia9ff). Created on first write; guarded by the
	// same mutex. A daemon restart starts the count over.
	patrolRestartEscalated map[string]int
	// patrolRestartEscalatedRaised holds the seats whose escalated-restart
	// alert this process raised and has not cleared, keyed by patrolRestartKey
	// (gt-wia9ff). Guarded by the same mutex.
	patrolRestartEscalatedRaised map[string]bool

	// jsonlPushFailures tracks consecutive git push failures for JSONL backup.
	// Only accessed from heartbeat loop goroutine - no sync needed.
	jsonlPushFailures int

	// jsonlExportAlert is the partial export failure this process last raised
	// the export alert for, so an unchanged failure is not raised again every
	// tick (jsonl_git_backup.go, gt-ga9hx). Only the jsonl_git_backup goroutine
	// touches it — jsonlGitBackupRunning below keeps one cycle in flight.
	jsonlExportAlert string

	// jsonlPushFileLimit is the per-file size the JSONL backup treats as too
	// large for its remote, in tests that drive the oversize-push recovery
	// with a small file instead of a real 100 MB export; 0 is GitHub's
	// limit (jsonlPushFileLimitBytes).
	jsonlPushFileLimit int64

	// jsonlExportFn replaces exportDatabaseToJsonl in tests, so a JSONL backup
	// cycle's own bookkeeping (counts, failures, alerts) can be driven without
	// running dolt; nil is the real export.
	jsonlExportFn func(db, gitRepo, dataDir string, scrub bool) (int, error)

	// jsonlTableExportFn replaces exportTableToJsonl in tests, so
	// exportDatabaseToJsonl's handling of a failing table can be driven without
	// running dolt; nil is the real export. budget is the time the export has
	// been given, the shared supplemental bound included.
	jsonlTableExportFn jsonlTableExporter

	// jsonlExportRunFn replaces runJSONLExport in tests, so an export's command
	// — the target it chose and the environment it carries — can be inspected
	// without running dolt; nil is runJSONLExport.
	jsonlExportRunFn func(ctx context.Context, cmd *exec.Cmd, table string, timeout time.Duration) ([]byte, error)

	// jsonlTargetFn replaces resolveJsonlTarget in tests, so a backup tick's read
	// of the Dolt endpoint can be counted; nil is the real read.
	jsonlTargetFn func() jsonlTarget

	// jsonlTrackerExportFn replaces the tracker client behind the JSONL
	// backup's tracker branch in tests, so a tracker rig's export is driven
	// with records a test wrote; nil is the client built from the environment
	// (jsonl_tracker_export.go).
	jsonlTrackerExportFn trackerRigExporter

	// trackerEnv is the environment the production tracker client reads its
	// endpoint from, so a test can point it at a loopback tracker; nil is
	// os.Getenv. The admin credential is read from the town root, not here.
	trackerEnv func(string) string

	// jsonlTrackerDBs holds the databases the current backup cycle exported
	// through the tracker, so the commit subject can mark their counts and the
	// spike guard can tell a tracker-measured count from a Dolt one
	// (jsonlTrackerCountToken). The cycle fills it before the export loop;
	// empty or nil means no database was read through the tracker. Only the
	// jsonl_git_backup goroutine touches it.
	jsonlTrackerDBs map[string]bool

	// jsonlRates remembers each (database, table) export's last good rows and
	// duration, so a later cycle can compare it against that sample
	// (jsonl_export_rates.go). The export wrapper takes that comparison and
	// records the new sample (gt-d85v5p); the budget reads it next (gt-o1euzs).
	jsonlRates jsonlExportRates

	// jsonlRatios holds the slowdown ratios the current backup cycle has
	// collected, one per (database, table) export that completed and had an
	// earlier sample to compare against (recordJsonlExportSamples). A cycle
	// starts with it empty (gt-sctvqf); the budget reads it once it lands
	// (gt-o1euzs). Only the jsonl_git_backup goroutine touches it.
	jsonlRatios []float64

	// dogFeedFn records a dog cycle's failed outcome in the town feed. Nil
	// writes the real feed; tests capture the event instead.
	dogFeedFn func(eventType string, payload map[string]interface{}) error

	// omLessonsFeedFn records a failed om_lessons filing in the town feed, so
	// the failure reaches a reader who never reads the daemon log. Nil writes
	// the real feed; tests capture the event instead.
	omLessonsFeedFn func(eventType string, payload map[string]interface{}) error

	// rebuildGTStaleFn reads binary staleness for the rebuild_gt job (see
	// rebuild_gt.go); nil is version.CheckStaleBinaryFresh, which shells out
	// to git. rebuildGTGateFn reads the container-gate picture; nil is the
	// slot package, which shells out to docker. Tests answer both.
	rebuildGTStaleFn func(repoRoot string) *version.StaleBinaryInfo
	rebuildGTGateFn  func() (busy string, reservable bool)
	// rebuildGTEnsureFn returns the gastown rig's job-owned build checkout
	// (see rebuild_gt.go); nil is buildsrc.Ensure, which clones and fetches.
	// Tests point it at a checkout they built.
	rebuildGTEnsureFn func(ctx context.Context, townRoot, rig, rev string) (string, error)
	// buildCheckoutEnsureFn resolves the build checkout the pod's start check
	// runs (see build_checkout_start.go); nil is buildsrc.Ensure. Separate from
	// rebuildGTEnsureFn, which the rebuild_gt job reads, so a test of one seam
	// never steers the other. Tests point it at a checkout they built.
	buildCheckoutEnsureFn func(ctx context.Context, townRoot, rig, rev string) (string, error)
	// slotGate is the container gate the quiet check reads its report through;
	// nil is slot.NewGate(), which lists the host's docker. A test supplies a
	// gate over a fake runtime, so the quiet check's container classification
	// (internal/scratchtown) runs through the same code the host's docker feeds
	// rather than a report a test built by hand (gt-4gixm).
	slotGate *slot.Gate
	// rebuildGTInstallYieldFn answers the pool's install cap, the duration at
	// which the job escalates a binary that stays due; nil is the town pool's
	// Pool.InstallYield. Tests set a cap so the alarm can be driven at a value
	// other than the default (gt-pa4tg).
	rebuildGTInstallYieldFn func() time.Duration
	// rebuildGTPendingFn answers where the pending-install marker lives; nil is
	// installpending.StoreFor(townRoot), which honors INSTALL_GT_DAEMON_DIR the
	// way the Go installer does. Tests point it at their own temp file, so
	// no test can reach the operator's marker through that variable (gt-vc34c).
	rebuildGTPendingFn func() installpending.Store

	// omVersionFn reads the installed om's version sha and omHeadFn reads the
	// om rig's origin/main tip, the two readings the om-skew check compares
	// (see om_skew.go); nil is the real `om version` call and the real git
	// reads. Tests answer both, so no binary and no remote runs.
	omVersionFn func(omPath string) (string, error)
	omHeadFn    func(townRoot string) (string, error)

	// omSkew is the om-skew monitor's start guard and alert state (see
	// om_skew.go).
	omSkew omSkewMonitor

	// hmSkew is the hm-skew monitor's start guard, its seams and alert state
	// (see hm_skew.go).
	hmSkew hmSkewMonitor

	// lastDoltWarningTime is when Dolt health warnings were last reported.
	// Only accessed from heartbeat loop goroutine - no sync needed.
	lastDoltWarningTime time.Time

	// lastMaintenanceRun tracks when scheduled maintenance last ran.
	// Only accessed from heartbeat loop goroutine - no sync needed.
	lastMaintenanceRun time.Time

	// maintenanceGCRunning is set while a scheduled_maintenance gc cycle runs
	// on its own goroutine; it blocks a second cycle and an upgrade-restart.
	maintenanceGCRunning atomic.Bool
	// maintenanceFlagHolder names the holder of maintenanceGCRunning: "gc
	// cycle" while a cycle holds it, "squash run of <db>" while a squash run
	// holds it, and empty while an unnamed take holds it. Each holder stores
	// the name after its take of the flag and clears it before the release
	// (reconcilerStartCycle, runSquashDatabaseExclusive).
	maintenanceFlagHolder atomic.Value // string
	// maintenanceGCRequestRunID is the run id of the update job's maintenance
	// request the in-flight cycle answers, empty for a scheduled cycle.
	maintenanceGCRequestRunID atomic.Value // string
	// maintenanceGCFinishedAt is the UnixNano time a gc cycle completed or
	// failed (0 = none pending); a deferred cycle never sets it.
	maintenanceGCFinishedAt atomic.Int64
	// maintenanceGCCallStartedAt is the UnixNano start of the dolt_gc call in
	// flight (0 = none); the Dolt health check defers restarts while it is
	// set and under timeout (doltRestartHeldForGC).
	maintenanceGCCallStartedAt atomic.Int64
	// maintenanceGCOverdueEscalated latches the one overdue-gc escalation per
	// call.
	maintenanceGCOverdueEscalated atomic.Bool
	// gcStateUnreadableRaised is set while this process holds the
	// dolt-gc-state-unreadable alert open; the state file that would record it
	// is the one that cannot be read (maintenance_gc_stale.go).
	gcStateUnreadableRaised atomic.Bool
	// staleGCCheckRunning is set while a stale-gc check is off the select loop
	// delivering its alerts; a tick that finds it set skips rather than stack a
	// second check behind a slow gt escalate (gt-3v0sf).
	staleGCCheckRunning atomic.Bool
	// squashCheckRunning is set while the daily squash check runs off the
	// select loop; it blocks a second check beside the first
	// (maintenance_squash.go).
	squashCheckRunning atomic.Bool
	// squashCheckRun is the daily squash check's last completion time as this
	// process recorded it, which outranks the persisted record when a save
	// failed (gt-4nqej).
	squashCheckRun patrolLastRunMemory
	// doltMaintMu serializes a gc call (write side, TryLock) against the
	// daemon's own Dolt tasks (read side, TryRLock via tryDoltTask). Nobody
	// blocks on it; see maintenance_gc_guard.go.
	doltMaintMu sync.RWMutex

	// compactorDogMu guards the three fields below, and serializes compactor
	// cycles. Due-ness is evaluated on the loop's tick and on the startup
	// catch-up goroutine, and a cycle is expensive enough that two in flight at
	// once must not happen.
	compactorDogMu sync.Mutex

	// compactorDogRunning is true while a cycle is in flight.
	compactorDogRunning bool

	// lastCompactorDogRun is the completion time of the last cycle this process
	// ran, which can be newer than the persisted record when the write failed.
	// Zero until the first cycle completes.
	lastCompactorDogRun time.Time

	// compactorDogChecked is true once this process has evaluated due-ness, so
	// that "not due" is logged after a restart and not every 15 minutes.
	compactorDogChecked bool

	// compactorDogCycles tracks the in-flight cycle goroutine, so a caller can
	// wait for one to finish (its last-run record included).
	compactorDogCycles sync.WaitGroup

	// compactorDogCycleFn replaces the compactor's monitoring cycle (see
	// compactorDogCycle) in tests; nil runs the real one.
	compactorDogCycleFn func() bool

	// reaperWriterForFn resolves the bd writer a live reaper run writes
	// through (see reaperWriter); nil uses reaper.WriterForDatabase. Tests set
	// it so no bd runs.
	reaperWriterForFn func(townRoot, dbName string) (reaper.Writer, error)

	// reaperOpenDBFn opens the events retention step's connection to one
	// database (see openReaperDB); nil uses reaper.OpenDB. A test sets it to
	// drive a per-database retention failure without a Dolt server.
	reaperOpenDBFn func(dbName string, readTimeout, writeTimeout time.Duration) (*beadsql.DB, error)

	// rigPool runs per-rig heartbeat operations (witness checks, refinery checks,
	// polecat health, idle reaping, branch pruning) with bounded concurrency and
	// per-rig context timeouts so one slow rig cannot block all others.
	rigPool *RigWorkerPool

	// knownRigsCache memoizes the result of reading the rig registry
	// (mayor/town.json's "registry" section on a two-file town,
	// mayor/rigs.json on a five-file one) for the duration of a single
	// heartbeat tick. ~10 call sites per tick otherwise re-read and re-parse
	// the same document. Invalidated at the start of each heartbeat so
	// registry changes between ticks are picked up.
	//
	// knownRigsMu guards both fields. The memo is per-tick, but background
	// patrols run on their own goroutines (gt-uvxy) and read the cache, so
	// the heartbeat's invalidation and those reads would otherwise touch the
	// fields concurrently (gt-f18v).
	knownRigsMu         sync.Mutex
	knownRigsCache      []string
	knownRigsCacheValid bool

	// legacySocketCleanupOnce ensures upgrade cleanup only runs once per daemon
	// lifetime, before any patrol agent can be started on the current socket.
	legacySocketCleanupOnce sync.Once

	// upgradeRestartRequested is set by checkUpgradeRestart; the run loop
	// then shuts down (leaving Dolt running) and Run returns
	// ErrRestartForUpgrade.
	upgradeRestartRequested atomic.Bool
	// upgradeWait* track the pending restart marker for the stuck and
	// no-effect alarms. Run-loop goroutine only (startup and heartbeat).
	upgradeWaitCommit    string
	upgradeWaitSince     time.Time
	upgradeSlingFrozen   bool      // the drain froze the sling wait (gt-nosod): only the slings in flight then hold the restart
	upgradeSlingSince    time.Time // the youngest in-flight sling's start when the drain began, which the restart's sling wait runs from (zero = no drain)
	upgradeGCHoldSince   time.Time // when the drain's clock for the maintenance gc call in flight started: the call's start, moved forward over hard-hold time (zero = none)
	upgradeGCCallStart   int64     // UnixNano start of the gc call upgradeGCHoldSince times (0 = none)
	upgradeGCBeat        time.Time // the last heartbeat that read the gc hold
	upgradeWaitEscalated bool
	upgradeWaitLogged    string    // the hold the last wait line named (the hold's label while it holds the restart)
	upgradeDrainLogged   bool      // the once-per-marker drain line has been logged
	upgradeDrainSince    time.Time // when the drain line was written, so its end can say how long landings were held (zero = no drain)
	upgradeDrainWait     string    // the last hold a wait line named while the drain was on, for the drain end line

	// scheduledSlingsRunning is the single-flight guard for the scheduled_slings
	// patrol, on its own goroutine so a slow sling never
	// blocks the select loop (gt-nj23).
	scheduledSlingsRunning atomic.Bool

	// scheduledSlingRunner is nil in production (an exec runner is built on
	// first use) and a fake in tests.
	scheduledSlingRunner scheduledSlingRunner

	// scheduledSlingTimeout overrides scheduledSlingCommandTimeout; tests set
	// it so a sling can hit its deadline without waiting five minutes.
	scheduledSlingTimeout time.Duration

	// jsonlLocalPhaseTimeout overrides gitLocalPhaseTimeout, the budget for one
	// backup tick's local git staging; tests set it to a spent phase.
	jsonlLocalPhaseTimeout time.Duration

	// jsonlSupplementalTimeout overrides jsonlSupplementalExportTimeout, the
	// bound on one database's supplemental tables together; tests set it to a
	// short bound instead of exporting six tables over a real five minutes.
	jsonlSupplementalTimeout time.Duration

	// scheduledSlingFailures counts consecutive failures per entry name; the
	// third escalates once, success resets. Touched only by the patrol goroutine.
	scheduledSlingFailures map[string]int

	// scheduledSlingEscalate defaults to d.escalate; tests capture it.
	scheduledSlingEscalate func(source, message string)

	// scheduledGateFailures counts consecutive gate_command failures per entry
	// name. The patrol goroutine writes it and the attention tick reads it.
	scheduledGateFailures scheduledGateCounts

	// greenRefs is the green ref push's memory between cycles: consecutive
	// failures and remote conflicts per rig (gt-gg9hv.61). The sweep goroutine
	// writes it and the attention tick reads it.
	greenRefs greenRefPublishState

	// birdReportStale is the bird_reports patrol's last check: the reporters
	// whose daily report was missing or late (gt-cbsat). The check replaces it
	// and the attention tick reads it, both on the run loop.
	birdReportStale birdReportStale

	// birdReportLoc is the zone start_hour is read in; nil is time.Local. A
	// test sets a fixed zone so the check does not depend on the host's clock.
	birdReportLoc *time.Location

	// sandboxPendingUntimed holds the sandbox pods (namespace/name) whose missing
	// creation time has been logged this daemon run, so the line is said once
	// per pod (gt-1gtq5g).
	sandboxPendingUntimed sync.Map

	// sandboxPendingFirstSeen is when each untimed, unschedulable sandbox pod
	// (namespace/name) was first seen unschedulable: the clock its age runs on.
	// The attention tick replaces it after each full read, so a pod that leaves
	// or stops being unschedulable drops out (gt-1gtq5g).
	sandboxPendingFirstSeen map[string]time.Time

	// sandboxPendingReads holds, per namespace, the pod read the tick last
	// started. Its channel closes when the kubectl runner returns, so a read
	// the deadline abandoned keeps the namespace busy until it really ends
	// (gt-hlo2ac). Only the attention tick touches it.
	sandboxPendingReads map[string]chan struct{}

	// seatSandboxGuard remembers which gateway sandboxes have been in a
	// failure phase and since when, so the item names an age across ticks
	// (gt-zapy97). Only the attention tick touches it.
	seatSandboxGuard *SeatNameGuard

	// sandboxSilentUnreadable holds the sandbox seats (session name and the
	// record's creation time) whose transcript listing could not be read and
	// whose failure has been logged, so one line is said per seat rather than
	// per tick; a full pass drops the seats it no longer lists (gt-oq4ele).
	// Only the attention tick touches it.
	sandboxSilentUnreadable sync.Map

	// sandboxTranscripts lists one sandbox seat's transcripts, the read the
	// silent-seat collector judges progress by; nil reads through
	// session.ListSeatTranscripts. Tests set it, so a tick execs into no
	// sandbox (gt-oq4ele).
	sandboxTranscripts func(ctx context.Context, townRoot string, rec session.SandboxRecord) ([]session.SandboxTranscript, error)

	// scheduledSlingsHold and queuedWorkHold remember the operator dispatch
	// hold each dispatcher last saw, so a hold is logged once when it appears,
	// changes, or lifts rather than on every tick (gt-ifijm).
	scheduledSlingsHold dispatch.HoldLatch
	queuedWorkHold      dispatch.HoldLatch

	// standbyHeartbeat and standbyTierSweep remember the standby (standby.go)
	// each site last saw, so a standby is logged once when it appears and once
	// when it lifts, per site (gt-6mlik.6).
	standbyHeartbeat dispatch.HoldLatch
	standbyTierSweep dispatch.HoldLatch

	// dispatchHoldView remembers the summary of the hold view the last
	// heartbeat read, so a change in what the daemon sees of the dispatch hold
	// is logged once (dispatch_hold_view.go).
	dispatchHoldView dispatch.HoldLatch

	// specDispatchRunning / specDispatchCycles are the spec_dispatch ticker's
	// single-flight guard and cycle count (gt-4k3fj.5, spec_dispatch.go), and
	// specDispatchHold remembers the town hold the ticker last saw so a
	// parked dispatcher is logged once per hold (gt-y6ovz).
	// specDispatchHeldAt is when the ticker last returned on that hold, the
	// grace attention reads after the hold lifts (gt-87ot1n); nil until then,
	// and a restart forgets it.
	specDispatchRunning atomic.Bool
	specDispatchCycles  sync.WaitGroup
	specDispatchHold    dispatch.HoldLatch
	specDispatchHeldAt  atomic.Pointer[time.Time]

	// specSplitRunning / specSplitCycles are the spec_split step's single-flight
	// guard and cycle count (spec_split_step.go, gt-tal4li): the step runs its
	// tick on its own goroutine so an apply never holds the heartbeat, and the
	// guard keeps one tick at a time.
	specSplitRunning atomic.Bool
	specSplitCycles  sync.WaitGroup

	// specSplitRefused is the beads a tick refused whose mark did not land,
	// with the reason, so this process applies none of them again and retries
	// only the mark. It lives in memory: a daemon restart forgets it, and the
	// next tick applies such a bead once more. The tick goroutine is its only
	// writer, and the single-flight guard above keeps that one goroutine
	// (spec_split_step.go, gt-hrbq3v).
	specSplitRefused map[string]string

	// specCensusRemove removes the spec dispatcher's census file before a tick
	// (spec_dispatch.go); nil removes the real file. A test whose clear fails
	// sets it (gt-139dp).
	specCensusRemove func(path string) error

	// specDispatchTick is when the running tick started, the clock an upgrade
	// restart waits on (upgrade_restart.go, gt-cbaoy), published before
	// specDispatchRunning is set and cleared with it (gt-32j1y);
	// specDispatchDeferLogged latches the line that says a pending restart is
	// holding new ticks.
	specDispatchTick        atomic.Pointer[specDispatchTickRun]
	specDispatchDeferLogged atomic.Bool

	// specSlings is the slings the ticks planned and the daemon still has
	// running in the background (spec_slings.go, gt-5h70s), and
	// specSlingCensusSeq numbers each sling's census file within the launch
	// instant it is named for (gt-3y319).
	specSlings         specSlings
	specSlingCensusSeq atomic.Uint64

	// specSeats is the seat settings the ticker read last, and specSeatHold
	// remembers the read error it last saw, so a seat file that does not parse
	// parks the ticker with one line per distinct error (spec_seats.go,
	// gt-jdnab).
	specSeats    specSeatTracker
	specSeatHold dispatch.HoldLatch

	// specPatrolHold remembers the patrol config read error the tick bound
	// last fell back on, so an unreadable block is logged once per distinct
	// error (spec_dispatch.go, gt-zeqqg).
	specPatrolHold dispatch.HoldLatch

	// readCPUPSI reads the control VM's CPU pressure file for the tick took
	// line (specDispatchCPUPSI); nil reads /proc/pressure/cpu. Tests feed the
	// text so no test reads the host's file (gt-ck5k7l).
	readCPUPSI func(string) ([]byte, error)

	// dispatchTicks is the spec_dispatch ticker's recent tick decisions,
	// oldest first, which townhealth's dispatch field judges to tell a
	// dispatcher that is off from one that is stalled (gt-xiw7o). The tick's
	// seq is what a background sling's outcome names to correct the counts it
	// was included in (gt-pk2q8).
	dispatchTicksMu sync.Mutex
	dispatchTicks   []recordedDispatchTick
	dispatchTickSeq atomic.Uint64

	// dispatchIdle counts the ticks that had a free seat and a dispatchable
	// bead and started nothing, which the dispatch.idle rule judges (gt-wil0h).
	dispatchIdle dispatchIdleTracker

	// specUnshapedWarned remembers the beads the spec_dispatch ticker has
	// warned about as unshaped, so a bead held unshaped every tick warns on the
	// first tick that sees it, not on each (gt-gzav5).
	specUnshapedWarnedMu sync.Mutex
	specUnshapedWarned   map[string]bool

	// overseerReportRunning / overseerReportCycles are the overseer_report
	// patrol's single-flight guard and cycle count (gt-a6fg7,
	// overseer_report.go); overseerReportSeams replaces its sources in tests.
	overseerReportRunning atomic.Bool
	overseerReportCycles  sync.WaitGroup
	overseerReportSeams   *overseerReportSeams

	// patrolScanRunning / patrolScanCycles are the patrol_scan tick's
	// single-flight guard and cycle count (gt-4k3fj.6, patrol_scan.go).
	patrolScanRunning atomic.Bool
	// patrolScanSweepOwed is set when a between-pass sweep was refused by a
	// held patrolScanRunning, so runOwedSweep runs it on release (gt-fcc1d9,
	// patrol_scan_owed.go).
	patrolScanSweepOwed atomic.Bool
	// patrolScanBooted is set by the first patrol_scan check after this
	// process started, which runPatrolScanCheck scans whatever the persisted
	// last run says, so the work a shutdown canceled is not a full interval
	// late (patrol_scan_boot.go, gt-3z6wd5).
	patrolScanBooted atomic.Bool
	// patrolScanMemory is the patrol scan's in-process ledger (patrolScanMemoryLedger).
	patrolScanMemory     *patrolscan.MemoryLedger
	patrolScanMemoryOnce sync.Once
	patrolScanCycles     sync.WaitGroup

	// findingsFilerRunning is the findings_filer tick's single-flight guard
	// (gt-rws9m, findings_filer.go): a pass files beads, so a slow one must
	// not overlap the next tick. findingsFilerSeams replaces the pass's rig
	// reads in tests.
	findingsFilerRunning atomic.Bool
	findingsFilerSeams   *findingsFilerSeams

	// reapAlertState is the blocked-seat alert pass's memory between ticks,
	// and reapAlertSink is where it sends; a nil sink uses
	// escalateAlert/clearAlerts (patrol_scan_reap_alert.go). The tick is
	// single-flight, so only its goroutine touches the state.
	reapAlertState reapAlertState
	reapAlertSink  reapAlertSink

	// landingPasses counts landing passes in flight: a landing worker's pass
	// (one per rig at most, since a restart mid-pass kills the merged-tree
	// gate of the bead being landed, gt-u641b) and a queued deferred-
	// bookkeeping job (gt-k7glkk), so isIdleForUpgrade waits for both to
	// reach zero. A queued job's duration is unbounded until gt-2hqjbi.
	landingPasses atomic.Int32

	// landingPassFn, when non-nil, is called on the landing loop's goroutine
	// once a pass's report has been applied, before the next pass starts. Test
	// seam (gt-v0t6k): the wait helpers in landing_drain_test.go block on it
	// rather than on a runtime.Gosched budget, which runs out under load
	// before the landing goroutine is scheduled. It must not block; nil in
	// production.
	landingPassFn func()

	// landingPassWindowFn, when non-nil, is called by beginLandingPass after the
	// in-flight count is taken and before the hold recheck, the window the
	// recheck closes. Test seam, as landingPassFn is: a test puts a hold on in
	// that window to drive the loop's refused-pass branch, which no other
	// interleaving reaches deterministically. It must not block; nil in
	// production.
	landingPassWindowFn func()

	// landingHolds is the set of holds on new landing passes (landing_hold.go).
	// The upgrade restart takes one while a marker the daemon must act on
	// exists, so it finds an idle moment (gt-nxvpe); rebuild_om takes one when
	// a stale om has been blocked too long (gt-0hsf6). The landing workers
	// finish the pass in flight and start no new one while any hold is taken.
	landingHolds landingHolds
	// landingHoldFile is what the landing.hold file last said, read by the
	// landing-hold-file heartbeat step (landing_hold_file.go, gt-ckc93z).
	landingHoldFile landingHoldFileState
	// landingHoldOpen opens landing.hold for that step; nil uses os.Open. A test
	// seam, as the other probe seams on the Daemon are (landing_hold_file.go).
	landingHoldOpen landingHoldOpener

	// upgradeTickWaiting is true while the restart waits on the spec dispatch
	// tick in flight with the drain deferred, where the restart's landing hold
	// is not taken and cannot keep a new tick from starting behind the one it
	// waits on
	// (gt-u1fzb). The ticker is parked while either flag is set, so the
	// transition between them sets the arriving flag before it clears the
	// leaving one; see deferUpgradeDrain and endDispatchTickWait.
	upgradeTickWaiting atomic.Bool

	// landingDrainedCh carries one wake per drained landing pass, so the run
	// loop restarts at the pass's end instead of at the next heartbeat
	// (gt-fzwcd). See landingDrained.
	landingDrainedOnce sync.Once
	landingDrainedCh   chan struct{}

	// landingStates maps rig -> its landing pass: the bead being landed and
	// when it started. The restart's wait line reads the bead; the attention
	// queue's landing-stuck collector reads the times (gt-vsct7.3). The
	// queue-stuck collector judges the waiting beads' own ages instead
	// (gt-m36as).
	landingStates landingStates

	// postLandRuns counts rigs whose post-landing runner has a run in flight
	// or queued. It runs outside the landing pass, so checkUpgradeRestart
	// holds a restart for it separately, up to postLandRestartCap (gt-gb4ij).
	postLandRuns atomic.Int32

	// postLandRunners holds each rig's post-land runner, which the attention
	// collector asks for the alarms its durable pending entries imply
	// (gt-gg9hv.7.1).
	postLandRunners postLandRunnerSet
	// postLandIntegrationRunners holds each rig's landed-integration runner, its
	// settings path and client, in a set of its own so a roll never reads it.
	postLandIntegrationRunners postLandIntegrationRunnerSet
	// postLandSettingsErr remembers, per rig, the last reason an unreadable rig
	// settings file turned status mode off, so it is logged once per reason.
	// postLandOrphanDisabled remembers the rigs whose built runner had no run
	// seam, so that is said once per rig (gt-tcnmb8).
	postLandSettingsMu     sync.Mutex
	postLandSettingsErr    map[string]string
	postLandOrphanDisabled map[string]bool

	// jsonlGitBackupRunning, wispReaperRunning, and checkpointDogRunning are
	// the single-flight guards for their patrols, on their own goroutines —
	// the same gt-ima2 shape as compactor_dog
	// above, applied by gt-gxpwc so a restart cannot starve these patrols by
	// resetting an in-process ticker's countdown. Due-ness for all three is
	// decided against the persisted last-run time (patrol_last_run.go), not
	// against the ticker.
	jsonlGitBackupRunning atomic.Bool
	wispReaperRunning     atomic.Bool
	checkpointDogRunning  atomic.Bool
	// townStateBackupRunning is the town_state_backup patrol's single-flight
	// guard. It also holds jsonlGitBackupRunning while it stages, so the two
	// patrols never write the backup repository's index at once
	// (town_state_backup.go).
	townStateBackupRunning atomic.Bool

	// townStateFS and townStateRigs are the test seams for the town_state_backup
	// patrol's reads: the town's files and the rig names. Nil takes the town on
	// disk and the registry (town_state_backup.go).
	townStateFS   func(townRoot string) fs.FS
	townStateRigs func(townRoot string) []string

	// overrunGuardRunning is the overrun_guard patrol's single-flight guard
	// (overrun_guard.go).
	overrunGuardRunning atomic.Bool

	// overrunKeptReads is the guard's memory of the last good read of each
	// bead, so a tick where bd cannot be read still judges the bead's seat on
	// it (overrun_guard.go, gt-80rmki).
	overrunKeptReads overrunKeptReadStore

	// gitHygieneRunning is the git_hygiene patrol's single-flight guard
	// (git_hygiene.go).
	gitHygieneRunning atomic.Bool

	// landingInfra is the landing_infra probe's last observation, read by the
	// town health computation (townhealth.go) and written by its patrol
	// (landing_infra.go, gt-fn9e6.11); landingInfraRunning is the patrol's
	// single-flight guard.
	landingInfra        landingInfraState
	landingInfraRunning atomic.Bool
	// landingInfraRigs lists the rigs the probe covers, and
	// landingInfraProber makes its HTTP calls; nil means the real ones.
	// Test seams (landing_infra.go).
	landingInfraRigs   func() []landingInfraTarget
	landingInfraProber infraProber

	// rebuildGTRunning is the rebuild_gt job's single-flight guard,
	// rebuildGTRequested is the landing worker's sticky request to install at
	// the next heartbeat, and rebuildGTBlock is how long the current "due and
	// not installed" episode has run (rebuild_gt.go).
	rebuildGTRunning   atomic.Bool
	rebuildGTRequested atomic.Bool
	rebuildGTBlock     rebuildGTBlock
	// rebuildGTRequestMu makes rebuildGTRequested and rebuildGTInstallNow one
	// request rather than two flags: a gt:install-now marker is armed and
	// consumed with the request it belongs to, so it can neither be lost with
	// a request a cycle is taking nor be left behind for a later plain one.
	rebuildGTRequestMu sync.Mutex
	// rebuildGTInstallNow marks the pending request as one a gt:install-now
	// landing made: it skips the minimum install interval a plain landing's
	// request waits out.
	rebuildGTInstallNow atomic.Bool
	// rebuildGTWindowLogged is the latch on the "waiting for the window" log
	// line, so one held request logs once rather than once per heartbeat; a
	// cycle that runs resets it.
	rebuildGTWindowLogged atomic.Bool
	// rebuildGTDeferredLogged is the latch on the "install decisions are
	// deferred to the update job" line: the update trigger is on for the whole
	// daemon run, so the line is logged once, not once per heartbeat.
	rebuildGTDeferredLogged atomic.Bool

	// rebuildGTCycleDoneFn, when non-nil, is called on the cycle's own
	// goroutine as it ends, after rebuildGTRunning clears. Test seam
	// (gt-v0t6k): awaitRebuildGTIdle blocks on it rather than on a
	// runtime.Gosched budget, which runs out under load before the cycle
	// goroutine is scheduled. It must not block; nil in production.
	rebuildGTCycleDoneFn func()

	// rebuildOMRunning is the rebuild_om job's single-flight guard, and
	// rebuildOMBlock is how long the current "om stale and not installed"
	// episode has run (rebuild_om.go). rebuildOMCycleDoneFn is the test seam
	// rebuildGTCycleDoneFn is for rebuild_gt.
	rebuildOMRunning     atomic.Bool
	rebuildOMBlock       rebuildGTBlock
	rebuildOMCycleDoneFn func()

	// rebuildOMDrainFn, when non-nil, is called on the cycle's goroutine once
	// the cycle has taken the landing hold and before it waits for the passes in
	// flight. Test seam, as landingPassFn is: a test has to know the hold is on
	// before it ends the pass that holds the cycle. It must not block; nil in
	// production.
	rebuildOMDrainFn func()

	// rebuildOMInstallFn replaces the in-process install in tests; nil runs
	// ominstaller.Run (rebuild_om.go).
	rebuildOMInstallFn rebuildOMInstallFunc

	// rebuildHMRunning is the rebuild_hm job's single-flight guard.
	// rebuildHMRenameFn replaces the swap's renames in tests; nil is os.Rename.
	rebuildHMRunning  atomic.Bool
	rebuildHMRenameFn rebuildHMRenameFunc
	// rebuildHMAlert is the job's failure alert state (rebuild_hm.go).
	rebuildHMAlert rebuildHMAlertState

	// jevDedupeRunning is the jev_dedupe pass's single-flight guard
	// (jev_dedupe.go). A pass makes network calls, so it runs on its own
	// goroutine and the heartbeat never waits for it.
	jevDedupeRunning atomic.Bool
	// jevDedupeOpen builds the pass a run executes. Nil means dedupe.Open,
	// which wires the live Jev client, hm and the rig's beads; a test sets it
	// to hand the run a pass over fakes.
	jevDedupeOpen func(townRoot string, s dedupe.Settings, warnings io.Writer) (*dedupe.Pass, error)
	// jevDedupeRun is the completion time of the last pass this process ran
	// (jev_dedupe.go), which can be newer than the persisted record when the
	// write failed, and stands in for it when the write left no record at all.
	// Zero until the first pass completes.
	jevDedupeRun patrolLastRunMemory

	// jevAttentionRunning is the jev_attention pass's single-flight guard
	// (jev_attention.go), kept apart from jev_dedupe's so the two passes run
	// independently.
	jevAttentionRunning atomic.Bool
	// jevAttentionOpen builds the pass a run executes. Nil means
	// jevattention.Open; a test sets it to hand the run a pass over fakes.
	jevAttentionOpen func(townRoot string, s jevattention.Settings, warnings io.Writer) (*jevattention.Pass, error)

	// jevLandingRunning and jevLandingOpen are the jev_landing pass's
	// single-flight guard and test seam (jev_landing.go), as jevDedupeRunning
	// and jevDedupeOpen are for jev_dedupe.
	jevLandingRunning atomic.Bool
	jevLandingOpen    func(townRoot string, s landing.Settings, warnings io.Writer) (*landing.Pass, error)

	// jevSubmissionRunning and jevSubmissionOpen are the jev_submission
	// pass's single-flight guard and test seam (jev_submission.go), as
	// jevLandingRunning and jevLandingOpen are for jev_landing. jevSubmissionRun
	// is its in-memory last-run time, as jevDedupeRun is jev_dedupe's.
	jevSubmissionRunning atomic.Bool
	jevSubmissionOpen    func(townRoot string, s submission.Settings, warnings io.Writer) (*submission.Pass, error)
	jevSubmissionRun     patrolLastRunMemory

	// jevDriftRunning and jevDriftOpen are the jev_drift pass's single-flight
	// guard and test seam (jev_drift.go), as jevLandingRunning and
	// jevLandingOpen are for jev_landing. jevDriftRun is its in-memory last-run
	// time, as jevDedupeRun is jev_dedupe's.
	jevDriftRunning atomic.Bool
	jevDriftOpen    func(townRoot string, s drift.Settings, warnings io.Writer) (*drift.Pass, error)
	jevDriftRun     patrolLastRunMemory

	// jevLogtriageRunning and jevLogtriageOpen are the jev_logtriage pass's
	// single-flight guard and test seam (jev_logtriage.go), as jevDriftRunning
	// and jevDriftOpen are for jev_drift.
	jevLogtriageRunning atomic.Bool
	jevLogtriageOpen    func(townRoot string, s logtriage.Settings, warnings io.Writer) (*logtriage.Pass, error)

	// jevReworkRunning and jevReworkOpen are the jev_rework pass's
	// single-flight guard and test seam (jev_rework.go), as
	// jevLogtriageRunning and jevLogtriageOpen are for jev_logtriage.
	jevReworkRunning atomic.Bool
	jevReworkOpen    func(townRoot string, s rework.Settings, warnings io.Writer) (*rework.Pass, error)

	// jevOMClassRunning and jevOMClassOpen are the jev_omclass pass's
	// single-flight guard and test seam (jev_omclass.go), as
	// jevReworkRunning and jevReworkOpen are for jev_rework.
	jevOMClassRunning atomic.Bool
	jevOMClassOpen    func(townRoot string, s omclass.Settings, warnings io.Writer) (*omclass.Pass, error)

	// jevFailcauseOpen builds the cause battery's pass for a rig's candidate
	// gate (jev_failcause.go). Nil means failcause.Open; a test sets it to use
	// a fake asker.
	jevFailcauseOpen func(townRoot string, s failcause.Settings, warnings io.Writer) (*failcause.Pass, error)

	// jevDispatchRunning is the jev_dispatch pass's single-flight guard
	// (jev_dispatch.go), for the same reason as jevDedupeRunning.
	jevDispatchRunning atomic.Bool
	// jevDispatchOpen builds the pass a run executes. Nil means jevdispatch.Open;
	// a test sets it to hand the run a pass over fakes.
	jevDispatchOpen func(townRoot string, s jevdispatch.Settings, warnings io.Writer) (*jevdispatch.Pass, error)

	// jevThrashRunning is the jev_thrash pass's single-flight guard
	// (jev_thrash.go), for the same reason as jevDispatchRunning.
	jevThrashRunning atomic.Bool
	// jevThrashOpen builds the pass a run executes. Nil means jevthrash.Open;
	// a test sets it to hand the run a pass over fakes.
	jevThrashOpen func(townRoot string, s jevthrash.Settings, warnings io.Writer) (*jevthrash.Pass, error)

	// jevRulesRunning is the jev_rules pass's single-flight guard
	// (jev_rules.go), for the same reason as jevDispatchRunning.
	jevRulesRunning atomic.Bool
	// jevRulesOpen builds the pass a run executes. Nil means jevrules.Open; a
	// test sets it to hand the run a pass over fakes.
	jevRulesOpen func(townRoot string, s jevrules.Settings, warnings io.Writer) (*jevrules.Pass, error)

	// jevConflictRunning is the jev_conflict pass's single-flight guard
	// (jev_conflict.go), and jevConflictOpen builds the pass a run executes.
	// Nil means jevconflict.Open; a test sets it to hand the run fakes.
	jevConflictRunning atomic.Bool
	jevConflictOpen    func(townRoot string, s jevconflict.Settings, warnings io.Writer) (*jevconflict.Pass, error)

	// jevProgressQueue holds the nudges the overrun guard delivered and the
	// progress pass has not yet asked about (jev_progress.go). jevProgressRunning
	// is the pass's single-flight guard. jevProgressOpen builds the pass a run
	// executes; nil means progress.Open, and a test sets it to use fakes.
	jevProgressQueue   progress.Queue
	jevProgressRunning atomic.Bool
	jevProgressOpen    func(townRoot string, q *progress.Queue, s progress.Settings, warnings io.Writer) (*progress.Pass, error)
	// jevProgressLatest finds a seat's live transcript from its worktree when a
	// nudge is queued. Nil means agentlog.LatestTranscript for the town root; a
	// test sets it so the lookup does not reach the Claude config dir.
	jevProgressLatest func(workDir string) (string, error)

	// jevStaleRunning is the jev_stale read's single-flight guard
	// (jev_stale.go). jevStaleOpen builds the pass a run executes; nil means
	// stale.Open, and a test sets it to use fakes. jevStaleRun is its in-memory
	// last-run time, as jevDedupeRun is jev_dedupe's.
	jevStaleRunning atomic.Bool
	jevStaleOpen    func(townRoot string, rigs []string, s stale.Settings, warnings io.Writer) (*stale.Pass, error)
	jevStaleRun     patrolLastRunMemory

	// jevNotesRunning is the jev_notes read's single-flight guard
	// (jev_notes.go). jevNotesOpen builds the pass a run executes; nil means
	// jevnotes.Open, and a test sets it to use fakes.
	jevNotesRunning atomic.Bool
	jevNotesOpen    jevNotesOpener

	// jevScorecardRunning is the jev_scorecard refresh's single-flight guard
	// (jev_scorecard_patrol.go), and jevScorecardRun is its in-memory last-run
	// time. jevScorecardSeams replace its clock, zone, runner and dispatch in
	// tests, and jevScorecardBudget replaces the refresh budget (zero or less
	// means jevScorecardRefreshBudget); the zero value is production.
	// jevScorecardStartMu guards jevScorecardStartedAt, the first tick this
	// process evaluated the patrol, which the daily clock is counted from when
	// the town has no last-run record. jevScorecardLogs holds back the lines the
	// patrol would otherwise repeat every heartbeat.
	jevScorecardRunning   atomic.Bool
	jevScorecardRun       patrolLastRunMemory
	jevScorecardSeams     jevScorecardSeams
	jevScorecardBudget    time.Duration
	jevScorecardStartMu   sync.Mutex
	jevScorecardStartedAt time.Time
	jevScorecardLogs      jevScorecardThrottle

	// The in-memory last-run times of the patrols below, as jevDedupeRun is
	// jev_dedupe's: each outranks the persisted record when a save failed, so
	// an unwritable daemon directory cannot make the patrol due on every
	// heartbeat (gt-th2am, gt-cekkh).
	jevAttentionRun    patrolLastRunMemory
	jevLandingRun      patrolLastRunMemory
	jevLogtriageRun    patrolLastRunMemory
	jevReworkRun       patrolLastRunMemory
	jevOMClassRun      patrolLastRunMemory
	jevConflictRun     patrolLastRunMemory
	jevNotesRun        patrolLastRunMemory
	jevRulesRun        patrolLastRunMemory
	jevDispatchRun     patrolLastRunMemory
	jevThrashRun       patrolLastRunMemory
	wispReaperRun      patrolLastRunMemory
	tierSweepRun       patrolLastRunMemory
	rebuildOMRun       patrolLastRunMemory
	rebuildHMRun       patrolLastRunMemory
	jsonlGitBackupRun  patrolLastRunMemory
	townStateBackupRun patrolLastRunMemory
	townStateRaised    map[string]struct{} // paths whose refusal item stands
	overrunGuardRun    patrolLastRunMemory
	eventsPruneRun     patrolLastRunMemory
	gitHygieneRun      patrolLastRunMemory
	checkpointDogRun   patrolLastRunMemory
	reconcilerRun      patrolLastRunMemory
	doctorDogRun       patrolLastRunMemory
	overseerReportRun  patrolLastRunMemory
	hmSyncPatrolRun    patrolLastRunMemory
	// patrolScanRun and specDispatchRun hold patrol_scan's and spec_dispatch's
	// last completed pass. gt jobs reads each key as never_run until one is
	// recorded there (gt-y872pt).
	patrolScanRun   patrolLastRunMemory
	specDispatchRun patrolLastRunMemory
	// imagePinsRun is the image_pins patrol's last tick that returned no error,
	// so gt jobs reads the row as run rather than never_run (gt-70hjvv).
	imagePinsRun patrolLastRunMemory
	// imagePinLayersRecord is the image_pin_layers patrol's last run whose check
	// returned no error, so gt jobs reads the row as run rather than never_run
	// (gt-bl7156).
	imagePinLayersRecord patrolLastRunMemory
	// scheduledMaintenanceRun is the scheduled_maintenance patrol's last gc
	// cycle that completed, so gt jobs reads the row as run rather than
	// never_run (gt-btb35l). A deferred or interrupted cycle records nothing.
	scheduledMaintenanceRun patrolLastRunMemory

	// reconcilerTickerFn is where the reconciler patrol's ticker comes from:
	// nil is time.NewTicker, and a test sets it to record the cadence
	// (reconciler_wiring.go).
	reconcilerTickerFn func(interval time.Duration) (ticks <-chan time.Time, stop func())
	// dutyObs is the observations the last active reconciler pass kept, behind
	// dutyObsMu because a pass replaces the slice while a reader takes a copy
	// (gt-m4ubr4).
	dutyObsMu sync.Mutex
	dutyObs   []reconcile.Observation
	// unrecordedDuties records the duties whose park could not be written, behind
	// unrecordedMu so a caller adding to the set does not race one reading it
	// (gt-h480gt).
	unrecordedMu     sync.Mutex
	unrecordedDuties map[string]bool
	// heldDuties is the duties the running reconciler cycle was started for;
	// takeHeldDuties answers it once and clears it. It shares unrecordedMu,
	// both being reconciler park state (gt-lbpqtj).
	heldDuties []string
	// landingWorkerRun is the rig workers' last completed pass. They pass every
	// minute but recorded no run, so gt jobs read the row as never_run
	// (gt-zv3ndb).
	landingWorkerRun patrolLastRunMemory
	rogueBDRun       patrolLastRunMemory
	// diskMaintenanceRun is the daily disk maintenance pass's in-memory
	// completion time, recorded when the window settles so gt jobs shows the
	// row as run rather than never_run (gt-27erxa).
	diskMaintenanceRun patrolLastRunMemory
	// ghGatesRun holds one *patrolLastRunMemory per database's gh gate check,
	// keyed by its last-run key (patrol_scan.go).
	ghGatesRun sync.Map

	// doctorDogProbesFn, when a test sets it, supplies doctor_dog's
	// measurements in place of the live town probes; nil is production.
	doctorDogProbesFn func() doctorProbes

	// jsonlRepoLogOnce logs the resolved offsite backup repo path on the first cycle only.
	jsonlRepoLogOnce sync.Once

	// samplerPatrol is the resource_sampler patrol's sampler and pacing,
	// built on its first tick. newResourceSampler builds it: nil means the
	// host's own ps, and a test sets it to hand the patrol a fake
	// (resource_sampler.go).
	samplerPatrol      *resourceSamplerPatrol
	resourceSamplerMu  sync.Mutex
	newResourceSampler newResourceSamplerFn

	// sandboxSamplerPatrol is the sandbox_sampler patrol's sampler, built on
	// its first tick. newSandboxSeatSource builds the live seat source: nil
	// means the gateway's own, and a test sets it to hand the patrol a fake
	// (sandbox_sampler.go).
	sandboxSamplerPatrol *sandboxSampler
	sandboxSamplerMu     sync.Mutex
	newSandboxSeatSource newSandboxSeatSourceFn

	// sandboxSamplerRunning / sandboxSamplerCycles are the sandbox_sampler
	// tick's single-flight guard and cycle count (gt-23zbmi): one tick reads
	// the seats off the main select loop, so a read that waits on the gateway
	// holds its own goroutine rather than the loop.
	sandboxSamplerRunning atomic.Bool
	sandboxSamplerCycles  sync.WaitGroup
	// newSandboxSamplerTicker is where the sandbox_sampler patrol's ticker
	// comes from: nil is time.NewTicker, and a test sets it to record the
	// cadence and drive Run's tick by hand (gt-23zbmi).
	newSandboxSamplerTicker func(interval time.Duration) (ticks <-chan time.Time, stop func())

	// imagePinsRunning is the image_pins tick's single-flight guard: one tick
	// makes network reads and files a bead, so it runs on its own goroutine and
	// a tick that arrives while one runs is skipped (image_pins_patrol.go).
	imagePinsRunning atomic.Bool
	// imagePinsCycles joins the tick's goroutine, so a test can wait for a tick
	// it started rather than time it, and Run's return waits for one it left.
	imagePinsCycles sync.WaitGroup
	// imagePinsJoinWait overrides imagePinsJoinWait in tests: the bound Run
	// waits for a tick still running at its return.
	imagePinsJoinWait time.Duration
	// imagePinsAttention is the patrol's last tick (image_pins_patrol.go).
	imagePinsAttention imagePinsAttention
	// imagePinsLast and imagePinsFails are each pin's last good read and failed ticks since, memory only (gt-tvtrx1).
	imagePinsLast  map[string]ImagePinState
	imagePinsFails map[string]int
	// newImagePinsTicker is where the image_pins patrol's ticker comes from:
	// nil is time.NewTicker, and a test sets it to record the cadence.
	newImagePinsTicker func(interval time.Duration) (ticks <-chan time.Time, stop func())
	// newImagePinsSeams replaces the tick's town seams in tests: nil builds the
	// town's own (the gt checkout, git and the town's Forgejo, the rig's
	// database), and a test sets it to hand the tick fakes.
	newImagePinsSeams func(ctx context.Context) imagePinsTickSeams
	// imagePinsEnsureFn resolves the gt source checkout the pins file is read
	// from: nil is buildsrc.Ensure, and a test sets it to name a checkout under
	// its temporary town.
	imagePinsEnsureFn func(ctx context.Context, townRoot, rig, rev string) (string, error)
	// imagePinsTokenFile names the viewer token file the compare reads: empty
	// is the role's own file, and a test names one under its temporary
	// directory.
	imagePinsTokenFile string
	// imagePinsBeadRunner runs the refresh bead's bd calls through this
	// function instead of a subprocess and hands it the directory and the
	// environment bd would run with (beads.WithEnvRunner), so a unit test
	// exercises the real wrapper in process and can assert the database and
	// the endpoint it is bound to. nil runs bd; the tick tests inject whole
	// seams, so this is the one seam that reaches the client's construction
	// (gt-fu9c8a, gt-ff9cxi).
	imagePinsBeadRunner func(ctx context.Context, dir string, env, args []string) (stdout, stderr []byte, err error)

	// deepSeekBalanceRunning and deepSeekBalanceCycles are the
	// deepseek_balance tick's single-flight guard and cycle count: the tick
	// runs off the select loop, and Run's return joins one it left
	// (deepseek_balance_patrol.go).
	deepSeekBalanceRunning atomic.Bool
	deepSeekBalanceCycles  sync.WaitGroup
	// deepSeekBalanceJoinWait overrides deepSeekBalanceJoinWait in tests.
	deepSeekBalanceJoinWait time.Duration
	// deepSeekBalanceStateMu guards deepSeekBalanceUnconfiguredSaid, the flag
	// that keeps the unconfigured line to one per absence, and
	// deepSeekBalanceState, the last reading the alerts are judged against.
	deepSeekBalanceStateMu          sync.Mutex
	deepSeekBalanceUnconfiguredSaid bool
	deepSeekBalanceState            deepSeekBalanceState
	// newDeepSeekBalanceTicker is where the patrol's ticker comes from: nil is
	// time.NewTicker, and a test sets it to record the cadence.
	newDeepSeekBalanceTicker func(interval time.Duration) (ticks <-chan time.Time, stop func())
	// newDeepSeekBalanceSeams replaces the tick's seams in tests: nil is the
	// production key reader, and a test sets it to hand the tick a fake fetch.
	newDeepSeekBalanceSeams func() deepSeekBalanceTickSeams
	// deepSeekBalanceHTTP is the client the balance is read through: nil is the
	// default client, and a test hands it a transport that answers in process.
	deepSeekBalanceHTTP *http.Client
	// newPeopleEaterTicker is where the people_eater patrol's ticker comes from:
	// nil is time.NewTicker, and a test sets it to record the cadence.
	newPeopleEaterTicker func(interval time.Duration) (ticks <-chan time.Time, stop func())
	// peopleEater is the patrol's state across ticks.
	peopleEater peopleEaterState
	// peopleEaterRun is the last people_eater tick that checked the spend and
	// returned no error, so gt jobs reads the row as run rather than never_run.
	peopleEaterRun patrolLastRunMemory
	// peopleEaterHTTP is the client the patrol reads through: nil is the default.
	peopleEaterHTTP *http.Client
	// peopleEaterFlight admits one people_eater tick at a time (gt-1s9tey).
	peopleEaterFlight peopleEaterFlight
	// peopleEaterJoinWait overrides peopleEaterJoinWait in tests.
	peopleEaterJoinWait time.Duration
	// openCostSampleBeads opens the store the balance row is written to: nil is
	// the town database, and a test hands it a beadsfake (costSampleBeads).
	openCostSampleBeads func() beads.Client

	// omLessonsRunning and omLessonsCycles are the om_lessons pass's
	// single-flight guard and cycle count: the pass runs off the select loop,
	// and Run's return joins one it left (om_lessons_patrol.go).
	omLessonsRunning atomic.Bool
	omLessonsCycles  sync.WaitGroup
	// omLessonsJoinGrace overrides omLessonsJoinWait in tests.
	omLessonsJoinGrace time.Duration
	// omLessonsRun is the patrol's run seam: nil is omLessonsRunSkeleton,
	// which proposes nothing until a later bead fills the body, and a test sets
	// it to count the passes.
	omLessonsRun omLessonsRunFunc
	// omLessonsDays is the window the tick files its proposals and digest over:
	// zero is omlessons.DefaultDays, and a test sets a shorter one to drive the
	// window error the shipped const never reaches (gt-ggivc1).
	omLessonsDays int
	// newOmLessonsTicker is where the patrol's ticker comes from: nil is
	// time.NewTicker, and a test sets it to record the cadence.
	newOmLessonsTicker func(interval time.Duration) (ticks <-chan time.Time, stop func())

	// outboxPollRunning and outboxPollCycles are the outbox poll's
	// single-flight guard and cycle count: one tick reads every running seat's
	// outbox off the select loop, and Run's return joins one it left
	// (outbox_poll.go).
	outboxPollRunning atomic.Bool
	outboxPollCycles  sync.WaitGroup
	// outboxPollJoinWait overrides outboxPollJoinWait in tests.
	outboxPollJoinWait time.Duration
	// outboxPollTick is the patrol's one seam per tick: nil is the live poll
	// over the town's running seats, and a test sets it to count the ticks.
	outboxPollTick outboxPollTickFunc
	// outboxPollFiledMu guards outboxPollFiledByRoot: the outbox poll's record of
	// the requests it has filed, one per town root, kept for the daemon's life so
	// a request whose record cannot be written still counts as filed on the next
	// tick (outbox_poll.go, gt-93p10b).
	outboxPollFiledMu     sync.Mutex
	outboxPollFiledByRoot map[string]*outboxPollFiled
	// outboxPollNoSeamOnce logs the missing filing seam once per daemon, so an
	// enabled patrol that has no seam yet says so without a line every tick
	// (gt-nvii5d).
	outboxPollNoSeamOnce sync.Once
	// newOutboxPollTicker is where the patrol's ticker comes from: nil is
	// time.NewTicker, and a test sets it to record the cadence.
	newOutboxPollTicker func(interval time.Duration) (ticks <-chan time.Time, stop func())

	// reworkNumbersRunning and reworkNumbersCycles are the rework numbers
	// step's single-flight guard and cycle count: a due run reads the town's
	// landing ledgers off the select loop, and Run's return joins one it left
	// (rework_numbers.go).
	reworkNumbersRunning atomic.Bool
	reworkNumbersCycles  sync.WaitGroup
	// reworkNumbersJoinWait overrides reworkNumbersJoinWait in tests.
	reworkNumbersJoinWait time.Duration
	// reworkNumbersStepFor builds each tick's step: nil is
	// newReworkNumbersStep, and a test sets it to hand the tick a fake record
	// source.
	reworkNumbersStepFor reworkNumbersStepFunc

	// imagePinLayersRunning and imagePinLayersCycles are the image_pin_layers
	// run's single-flight guard and cycle count: a due run reads every pin from
	// its registry off the select loop, and Run's return joins one it left
	// (image_pin_layers.go).
	imagePinLayersRunning atomic.Bool
	imagePinLayersCycles  sync.WaitGroup
	// imagePinLayersJoinTimer starts the bound stopImagePinLayersPatrol waits
	// for a run still going: its channel receives when the bound passes, and
	// stop ends it. Nil is a time.NewTimer of the bound, and a test sets it to
	// expire or hold the bound itself, so no test waits on the wall clock.
	imagePinLayersJoinTimer func(wait time.Duration) (bound <-chan time.Time, stop func())
	// imagePinLayersRun is the patrol's run seam: nil is no seam installed, so
	// a tick runs nothing and records no day, and a test sets it to count the
	// runs.
	imagePinLayersRun imagePinLayersRunFunc
	// newImagePinLayersTicker is where the patrol's ticker comes from: nil is
	// time.NewTicker, and a test sets it to record the cadence.
	newImagePinLayersTicker func(interval time.Duration) (ticks <-chan time.Time, stop func())

	// burst is the burst sampler (burst_sampler.go), built on its first
	// start; burstSeams replaces its sample, its wait and its Env in tests,
	// and the zero value is production.
	burst      *burstSampler
	burstMu    sync.Mutex
	burstSeams burstSamplerSeams
	// landingQueue is the ready-to-land count each rig's landing worker
	// published at the top of its last pass, which the burst sampler reads in
	// place of listing every rig's board on every sample (landing_worker.go,
	// gt-hw6ih).
	landingQueue landingQueueState

	// containerMode says this daemon runs inside the town's container, where
	// top and ps read the container's own process tree rather than the host's.
	// New settles it once from config.ContainerModeEnv (the rendered compose
	// file sets it); a Daemon a test builds by hand keeps it false, so the
	// process running the tests cannot change what an existing burst test
	// samples (burst_sampler.go).
	containerMode bool
	// podMode says this daemon runs as a pod in the cluster (KUBERNETES_SERVICE_HOST
	// set). New settles it once; a roll then starts as the update Job rather than a
	// detached child that the pod's replacement would take down (update_job.go).
	podMode bool

	// envShadowed is the daemon.env keys applyDaemonEnv left out at start
	// because the container's environment already set them (gt-ih19g6). The
	// config.env_shadowed collector raises them each tick; nil outside container
	// mode.
	envShadowed []string

	// tierSweepRunning is the tier_sweep job's single-flight guard
	// (tier_sweep.go). A cycle runs on its own goroutine outside the idle
	// predicate, so checkUpgradeRestart holds a restart for it separately, up
	// to tierSweepRestartCap (gt-ccyw0).
	tierSweepRunning atomic.Bool
	// tierSweepStartedAt is the UnixNano start of the cycle running now, 0 when
	// none is. The restart's sweep hold is measured from it as well as from the
	// marker's wait clock, so a sweep the stale bound let through while the
	// restart had already waited gets its own bound instead of being cut on the
	// heartbeat that follows (gt-zvqn8).
	tierSweepStartedAt atomic.Int64
	// tierSweepSkipLogged is true once the job has logged that a pending
	// upgrade restart deferred its cycle; triggerTierSweep clears it when no
	// restart is pending, so the line appears once per restart.
	tierSweepSkipLogged atomic.Bool
	// tierSweepStaleLogged is the same, for the line saying the owed sweep is
	// past the stale bound and so runs despite the restart. Shared with the
	// skip line's latch, a restart that already deferred a younger sweep would
	// swallow it (gt-icmdq).
	tierSweepStaleLogged atomic.Bool
	// tierSweepStep is the step of the cycle running now (fetch, work dir,
	// checkout, a stage name), set beside tierSweepStartedAt so a stuck cycle
	// names where it stopped (gt-gg9hv.37). Nil or empty means no step has run.
	tierSweepStep atomic.Pointer[string]
	// tierSweepNotStarted is the trigger's latch on the reasons it starts no
	// cycle: one line per reason, and a new line only when the reason changes.
	tierSweepNotStarted dispatch.HoldLatch
	// tierSweepStuckLoggedAt is the UnixNano time the stuck line last ran, 0
	// before the first, so the line repeats at most once an hour.
	tierSweepStuckLoggedAt atomic.Int64
	// tierSweepDeclineKey names the capacity decline the job last logged, and
	// tierSweepDeclineAt when: a reason that stands is one line an hour while
	// the deferred cycle retries on every heartbeat, and the key ignores the
	// figures, which move as the node's pods come and go
	// (tier_sweep.go, gt-gg9hv.38). Only the job's single-flight cycle writes
	// them.
	tierSweepDeclineKey string
	tierSweepDeclineAt  time.Time
	// tierSweepSeams replace the tier_sweep job's outside effects in tests;
	// the zero value is production (see tier_sweep.go).
	tierSweepSeams tierSweepSeams
	// polecatDevTagSeams replace the start-time dev tag step's read of the
	// running build in tests; the zero value is production (gt-llx27r).
	polecatDevTagSeams polecatDevTagSeams
	// devTagRolledBackRun is the run id of the last rolled-back update run the
	// heartbeat started the dev tag step for; one run starts it once (gt-8s0cyr).
	devTagRolledBackRun string
	// tierSweepImageFileLast is the reason each runner image file path last
	// logged as unused, keyed by path. It lives on the daemon, not in the
	// package, so one daemon's log latch never silences another's; a reason logs
	// once per path, and a valid or absent file clears it (gt-6u0k8x).
	tierSweepImageFileLast sync.Map
	// tierSweepPriorityLog reports the priority preflight's standing decline at
	// most once an hour: a cycle runs every few minutes, and the same cause in
	// every one of them would fill the log (gt-gg9hv.39).
	tierSweepPriorityLog sweeprunner.DeclineLog
	// tierSweepGuardLog reports a standing failed guard read at most once an
	// hour, the same rule as the priority decline (gt-gg9hv.56).
	tierSweepGuardLog sweeprunner.DeclineLog
	// tierSweepGuardReads is the failed guard read per rig, which the attention
	// tick raises an item from (gt-gg9hv.56).
	tierSweepGuardReads tierSweepGuardReads
	// tierSweepBusy is the escalation open per rig for a foreign sweep Job that
	// outlasted the stage budget, cleared when the Job ends (gt-pihhr4).
	tierSweepBusy tierSweepBusyAlerts

	// goos is the platform the platform-gated patrols decide on (see
	// platform); "" is runtime.GOOS. Tests set it to reach a gated path.
	goos string
}

// platform is the GOOS the daemon's platform-gated patrols decide on.
func (d *Daemon) platform() string {
	if d.goos != "" {
		return d.goos
	}
	return runtime.GOOS
}

// dutyObservations returns a copy of the observations the reconciler pass last
// kept, so a caller can read them without changing what the pass stored
// (gt-m4ubr4).
func (d *Daemon) dutyObservations() []reconcile.Observation {
	d.dutyObsMu.Lock()
	defer d.dutyObsMu.Unlock()
	return append([]reconcile.Observation(nil), d.dutyObs...)
}

// sessionDeath records a detected session death for mass death analysis.
type sessionDeath struct {
	sessionName string
	timestamp   time.Time
}

// Mass death detection parameters — these are fallback defaults.
// Prefer config.OperationalConfig.GetDaemonConfig() accessors when
// a TownSettings is available (loaded via d.loadOperationalConfig()).
const (
	massDeathWindow    = 30 * time.Second // Time window to detect mass death
	massDeathThreshold = 3                // Number of deaths to trigger alert

	// doltWarningCooldown is the minimum interval between reports of Dolt
	// health warnings.
	doltWarningCooldown = 5 * time.Minute
)

func daemonPathCandidates(home, exePath string) []string {
	candidates := make([]string, 0, 5)
	if exePath != "" {
		candidates = append(candidates, filepath.Dir(exePath))
	}
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".local/bin"),
			filepath.Join(home, "bin"),
		)
	}
	return append(candidates,
		"/opt/homebrew/bin",
		"/usr/local/bin",
	)
}

func augmentDaemonPath(logger *log.Logger) {
	exePath := ""
	if exe, err := os.Executable(); err == nil {
		exePath = exe
	}
	extras := daemonPathCandidates(os.Getenv("HOME"), exePath)
	if len(extras) == 0 {
		return
	}

	current := os.Getenv("PATH")
	parts := strings.Split(current, string(os.PathListSeparator))
	seen := make(map[string]struct{}, len(parts)+len(extras))
	for _, p := range parts {
		seen[p] = struct{}{}
	}
	additions := make([]string, 0, len(extras))
	for _, extra := range extras {
		if _, ok := seen[extra]; ok {
			continue
		}
		if info, statErr := os.Stat(extra); statErr == nil && info.IsDir() {
			additions = append(additions, extra)
			seen[extra] = struct{}{}
		}
	}
	augmented := append(additions, parts...)
	newPath := strings.Join(augmented, string(os.PathListSeparator))
	if newPath != current {
		processEnv{}.Setenv("PATH", newPath)
		logger.Printf("PATCH-007: augmented daemon PATH with user/local bin dirs (was=%q, now=%q)", current, newPath)
	}
}

// cleanupLegacySockets removes the town's legacy default- and base-socket
// sessions (see daemonSeams.cleanupLegacySocketsFor).
func cleanupLegacySockets(reg *session.PrefixRegistry, townRoot string) (int, int) {
	defaultCleaned := session.CleanupLegacyDefaultSocket(reg)
	baseCleaned := session.CleanupLegacyBaseSocket(reg, townRoot)
	return defaultCleaned, baseCleaned
}

// New creates a new daemon instance.
func New(config *Config) (*Daemon, error) {
	// Ensure daemon directory exists
	daemonDir := filepath.Dir(config.LogFile)
	if err := os.MkdirAll(daemonDir, 0755); err != nil {
		return nil, fmt.Errorf("creating daemon directory: %w", err)
	}
	// Taken before the first log line below, which creates daemon.log on a
	// town that has none (gt-qpeei.27).
	_, logStatErr := os.Stat(config.LogFile)
	logPreexisted := !os.IsNotExist(logStatErr)

	// Open log file with rotation (100MB max, 3 backups, 7 days, compressed)
	logWriter := &lumberjack.Logger{
		Filename:   config.LogFile,
		MaxSize:    100, // megabytes
		MaxBackups: 3,
		MaxAge:     7, // days
		Compress:   true,
	}

	logger := log.New(logWriter, "", log.LstdFlags)

	// Fail closed on a town config file that does not parse (gt-fcxe9.10):
	// starting from compiled defaults would re-enable patrols the operator
	// turned off and move every role to the default agent. Checked before any
	// env, tmux or file side effect.
	if err := CheckTownConfig(config.TownRoot); err != nil {
		logger.Printf("Refusing to start: %v", err)
		return nil, fmt.Errorf("refusing to start the daemon: %w", err)
	}
	if town, err := townconfig.Load(config.TownRoot); err == nil {
		if msg := town.LiteralSecretsWarning(); msg != "" {
			logger.Print(msg)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())

	// PATCH-007 (hq-olcb): Augment PATH with common user/local bin
	// directories before any subprocess lookup. The daemon is often launched
	// from systemd / login shells / launchd without user-installed tool dirs
	// such as ~/.local/bin or /opt/homebrew/bin.
	augmentDaemonPath(logger)

	// Initialize session prefix and agent registries from town root.
	if err := session.InitRegistry(config.TownRoot); err != nil {
		logger.Printf("Warning: failed to initialize town registry: %v", err)
	}

	// Set GT_TOWN_ROOT in the daemon process env so Go code (e.g.,
	// sessionPrefixPattern) can read it without a cwd walk.
	processEnv{}.Setenv("GT_TOWN_ROOT", config.TownRoot)

	// Also set GT_TOWN_ROOT in tmux global environment so run-shell subprocesses
	// (e.g., gt cycle next/prev) can find the workspace even when CWD is $HOME.
	// Non-fatal: tmux server may not be running yet — daemon creates sessions shortly.
	t := tmux.NewTmux()
	if err := t.SetGlobalEnvironment("GT_TOWN_ROOT", config.TownRoot); err != nil {
		logger.Printf("Warning: failed to set GT_TOWN_ROOT in tmux global env: %v", err)
	}

	// Clear any agent identity vars that leaked into tmux global env.
	// Only GT_TOWN_ROOT should be global. Leaked identity vars cause sessions
	// without their own session-level overrides to inherit a stale identity,
	// misattributing beads and mail. GH#3006.
	identityVars := agentconfig.IdentityEnvVars
	for _, k := range identityVars {
		_ = t.UnsetGlobalEnvironment(k)
	}

	// Load the daemon patrol config (settings/config.json's "daemon" section;
	// the legacy mayor/daemon.json on a town gt config migrate has not moved),
	// ensuring
	// lifecycle defaults are populated for any missing data maintenance
	// tickers. Without this, opt-in patrols (compactor, reaper, doctor, JSONL
	// backup, dolt backup) remain disabled if the config was created before
	// they were implemented.
	if err := EnsureLifecycleConfigFile(config.TownRoot); err != nil {
		if errors.Is(err, agentconfig.ErrUnparseable) {
			cancel()
			logger.Printf("Refusing to start: %v", err)
			return nil, fmt.Errorf("refusing to start the daemon: %w", err)
		}
		logger.Printf("Warning: failed to ensure lifecycle config: %v", err)
	}
	// The stamp is taken before the load, so an edit made while the daemon
	// starts is reparsed by the first heartbeat (gt-6frjqf).
	startStamp := takePatrolStamp(config.TownRoot)
	patrolConfig := LoadPatrolConfig(config.TownRoot)
	var envShadowed []string
	if patrolConfig != nil {
		// Name the file the config was read from: on a migrated town it is
		// settings/config.json, not the retired mayor/daemon.json (gt-y3pgh.12).
		source := PatrolConfigSource(config.TownRoot)
		logger.Printf("Loaded patrol config from %s", source)
		// Propagate the daemon config's env to this process and all spawned sessions.
		// In container mode a key the pod already sets differently is kept as the
		// pod has it (gt-ih19g6); the keys left out are raised as an attention item.
		envShadowed = applyDaemonEnv(patrolConfig.Env, source, containerModeFromEnv(os.Getenv),
			daemonEnvSeams{lookup: os.LookupEnv, set: processEnv{}.Setenv}, logger.Printf)
	}
	doltEnv := agentconfig.ConfiguredDoltEnv(config.TownRoot)
	for _, key := range agentconfig.DoltEndpointEnvKeys {
		processEnv{}.Unsetenv(key)
	}
	for key, value := range doltEnv {
		processEnv{}.Setenv(key, value)
	}

	// Load disabled_patrols from town settings (settings/config.json).
	// This provides a simpler way to disable patrols than editing the "daemon" section of settings/config.json.
	disabledPatrols := loadDisabledPatrolsFromTownSettings(config.TownRoot)
	if len(disabledPatrols) > 0 {
		names := make([]string, 0, len(disabledPatrols))
		for k := range disabledPatrols {
			names = append(names, k)
		}
		logger.Printf("Patrols disabled via town settings: %v", names)
	}

	// Initialize Dolt server manager if configured
	var doltServer *DoltServerManager
	if patrolConfig != nil && patrolConfig.Patrols != nil && patrolConfig.Patrols.DoltServer != nil {
		doltServer = NewDoltServerManager(config.TownRoot, patrolConfig.Patrols.DoltServer, logger.Printf)
		if root, err := doltbackup.DefaultRoot(); err == nil {
			doltServer.backupRoot = root
		}
		if doltServer.config.Port == 0 {
			// The endpoint comes from the town's config only (gt-y3pgh.9);
			// the daemon section's dolt_server port/host are ignored. With no
			// endpoint there is nothing to manage, and guessing one would
			// point the daemon at some other server.
			logger.Printf("Dolt server management disabled: town has no Dolt endpoint (set it with gt config set dolt.port)")
			doltServer = nil
		} else if doltServer.IsEnabled() {
			logger.Printf("Dolt server management enabled (port %d)", doltServer.config.Port)
		}
	}

	// PATCH-006: Resolve binary paths at startup.
	gtPath, err := exec.LookPath("gt")
	if err != nil {
		gtPath = "gt"
		logger.Printf("Warning: gt not found in PATH, subprocess calls may fail")
	}
	bdPath, err := exec.LookPath("bd")
	if err != nil {
		bdPath = "bd"
		logger.Printf("Warning: bd not found in PATH, subprocess calls may fail")
	}

	d := &Daemon{
		config:          config,
		patrolConfig:    patrolConfig,
		patrolStamp:     startStamp,
		disabledPatrols: disabledPatrols,
		tmux:            tmux.NewTmux(),
		logger:          logger,
		logPreexisted:   logPreexisted,
		ctx:             ctx,
		cancel:          cancel,
		doltServer:      doltServer,
		gtPath:          gtPath,
		bdPath:          bdPath,
		notifier:        newDaemonNotifier(gtPath, config.TownRoot),
		rigPool:         newRigWorkerPool(0, 0, logger), // defaults: 10 workers, 30s timeout
		// The container's compose file sets this beside the daemon; asking the
		// process environment here, in the one constructor production runs,
		// keeps the burst sampler from reading it (burst_sampler.go).
		containerMode: containerModeFromEnv(os.Getenv),
		podMode:       sweeprunner.InClusterHost(os.Getenv),
		envShadowed:   envShadowed,
	}
	d.wireRigPoolPanic()
	// Only this constructor wires the close nudge's TASK.md refresh (gt-qgqtwt).
	d.escalationCloseRefresh = func(rigName, name, beadID string) (session.SandboxTaskRefreshResult, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		r := &rig.Rig{Name: rigName, Path: filepath.Join(d.config.TownRoot, rigName)}
		return polecat.NewSessionManager(nil, r, d.prefixRegistry()).RefreshTask(ctx, name, beadID)
	}
	// The drift patrol waits clusterDriftStartDelay after this start before its
	// first run (cluster_drift_patrol.go, gt-myyr6e).
	d.clusterDriftCache.started = d.clk().Now()

	// A rig whose docked/parked status cannot be read is treated as not
	// operational, which suppresses auto-start for that rig. Escalate it, so
	// the suppression is visible rather than a warning line in a log nobody
	// reads while the rig sits dead (gt-4nu3).
	d.rigStatusAlert = d.escalateAlert
	d.rigStatusClear = d.clearAlerts
	d.checkpointRevertAlert = d.escalateAlert
	// Bound rather than the method expression, whose type carries the receiver.
	d.updateTrigger.launch = d.launchUpdate
	if d.podMode {
		d.updateJob = newKubectlUpdateJob(d.config.TownRoot)
	}
	// The Dolt image check asks the Dolt server itself for its version when
	// docker cannot see the container's image (gt-w9wdav).
	d.doltImage.serverVersion = d.doltServerVersion
	d.doltGrants.read = d.readDoltGrants
	// The boot gate waits on the real probe set until every probe answers
	// (gt-niooz0). Only this constructor builds one, so a test daemon reads
	// healthy.
	probes := newBootProbes(config.TownRoot, d.env, d.townForgejoBaseURL, productionBootProbeDeps())
	d.bootGate = newBootGate(config.TownRoot, probes)
	d.wireBootHealthPanic()
	d.wireBootGatePanic()

	// A health-driven Dolt restart waits for an in-flight scheduled gc.
	if doltServer != nil {
		doltServer.SetRestartSuppressor(d.doltRestartHeldForGC)
	}

	// The town's usage_records rows: the seat-end and om-review writers file
	// their rows here, and this is the one place the production store is wired
	// (see usageRecords).
	d.openUsageRecords = func() usageRecordStore {
		return beads.New(d.config.TownRoot, beads.WithBin(d.bdPathOrDefault()))
	}

	d.wireClusterDriftCompare()
	d.wireRigEscalationPanic()
	return d, nil
}

// wireClusterDriftCompare gives the daemon the drift collector's real compare:
// gt town cluster drift run as a bounded child of the daemon's own binary
// (cluster_drift_compare.go). The patrols.cluster_drift setting decides whether
// the collector calls it, so wiring it starts no process until the setting is
// on (gt-v49mtr).
func (d *Daemon) wireClusterDriftCompare() {
	d.clusterDriftCompare = newClusterDriftCompare(os.Executable, startDriftChild)
}

// processEnv writes the daemon's own process environment. It is the one
// place the daemon does: PublishIdentity publishes the daemon's identity and
// New the town root, the daemon patrol config's env, the augmented PATH and the Dolt
// endpoint here so every session, bd and gt it starts inherits them, and the
// libraries that build those children (config.AgentEnv, internal/beads) read
// the process environment.
type processEnv struct{}

func (processEnv) Setenv(key, value string) {
	//testpolicy:allow prod-no-setenv — the daemon process publishes its environment to every child it starts (see processEnv)
	_ = os.Setenv(key, value)
}

func (processEnv) Unsetenv(key string) {
	//testpolicy:allow prod-no-setenv — the daemon process publishes its environment to every child it starts (see processEnv)
	_ = os.Unsetenv(key)
}

func (d *Daemon) cleanupLegacySocketSessions() {
	d.legacySocketCleanupOnce.Do(func() {
		defaultCleaned, baseCleaned := d.seams.cleanupLegacySocketsFor(d.prefixRegistry(), d.config.TownRoot)
		if defaultCleaned > 0 {
			d.logger.Printf("legacy_socket_cleanup: cleaned %d session(s) from default socket", defaultCleaned)
		}
		if baseCleaned > 0 {
			d.logger.Printf("legacy_socket_cleanup: cleaned %d session(s) from basename socket", baseCleaned)
		}
	})
}

// unrequestedStopLogLine is what the daemon logs when it shuts down on a
// signal gt did not send. A launchctl bootout unloads the job, so nothing
// relaunches after one: only KeepAlive {SuccessfulExit: false} does, and only
// for a job still loaded (gt-2gctr, gt-swsqm).
const unrequestedStopLogLine = "Stop was not requested through gt: exiting 75; this was a bootout or a signal from outside gt, and launchd relaunches only under KeepAlive"

// shutdownForSignal ends the daemon on a signal and returns what Run should
// exit with: nil when gt requested the stop, ErrUnrequestedStop otherwise. The
// stop marker the exit reads was written before the signal (gt-518hq, gt-swsqm).
// A SIGTERM drains the landing pass in flight first (shutdown_drain.go).
func (d *Daemon) shutdownForSignal(sig os.Signal, state *State, sigChan <-chan os.Signal) error {
	d.logger.Printf("Received signal %v, shutting down", sig)
	if isDrainSignal(sig) {
		d.drainForShutdown(sigChan)
	}
	return d.finishSignalShutdown(state)
}

// finishSignalShutdown is shutdownForSignal after the signal line was written:
// a signal that arrived during a heartbeat logged it at once, with the step it
// interrupted (heartbeat_signal.go).
func (d *Daemon) finishSignalShutdown(state *State) error {
	// Exit 0 only when gt asked for this stop; any other signal exits 75,
	// which launchd turns into a relaunch only for a job still loaded under
	// KeepAlive (gt-swsqm, gt-2gctr).
	err := exitAfterSignal(d.config.TownRoot, os.Getpid(), time.Now(), d.shutdown(state))
	if errors.Is(err, ErrUnrequestedStop) {
		d.logger.Println(unrequestedStopLogLine)
	}
	return err
}

// daemonLockWaitBudget is how long Run keeps trying daemon.lock before it
// concludes another daemon holds it, and daemonLockPollInterval is the gap
// between those attempts.
//
// A probe of the same lock (probeDaemonLock) holds it only for the two
// syscalls a look takes, so a start that loses the race to one waits it out
// and starts; a real daemon holds the lock for its whole life and still loses
// after the budget (gt-fsgb1).
const (
	daemonLockWaitBudget   = 2 * time.Second
	daemonLockPollInterval = 25 * time.Millisecond
)

// acquireDaemonLock takes the exclusive daemon.lock flock that makes this
// process the town's one daemon, retrying for budget so a probe holding the
// lock shared cannot end a legitimate start (gt-fsgb1).
func acquireDaemonLock(clk clockwork.Clock, lockPath string, budget, poll time.Duration) (*flock.Flock, error) {
	fileLock := flock.New(lockPath)
	deadline := clk.Now().Add(budget)
	for {
		locked, err := fileLock.TryLock()
		if err != nil {
			return nil, fmt.Errorf("acquiring lock: %w", err)
		}
		if locked {
			return fileLock, nil
		}
		if !clk.Now().Before(deadline) {
			return nil, fmt.Errorf("daemon already running (lock held by another process)")
		}
		clk.Sleep(poll)
	}
}

// clearDrainMarker removes the drain marker a previous daemon left in the town.
// The marker makes townflight refuse every listed command, so a marker that
// cannot be removed ends the start: a daemon that runs past it would leave the
// town refusing commands with no daemon draining (gt-niaopb).
func (d *Daemon) clearDrainMarker() error {
	if err := townflight.ClearDrain(d.config.TownRoot); err != nil {
		return fmt.Errorf("clearing the drain marker a previous daemon left: %w", err)
	}
	return nil
}

// startTickerGroup1Chans are the channels startTickerGroup1 makes; Run's select
// reads each one.
type startTickerGroup1Chans struct {
	jsonlGitBackup  <-chan time.Time
	townStateBackup <-chan time.Time
	wispReaper      <-chan time.Time
}

// startTickerGroup1 makes the tickers of jsonl_git_backup, town_state_backup and
// wisp_reaper, each whether or not its patrol is on, so a reload that switches
// one on runs it from the next tick (gt-gd7bhe). A tick while the patrol is off
// does nothing: each trigger checks isPatrolActive. The catch-up pass a patrol
// runs at start stays gated on the patrol being on. The returned stop func stops
// all three tickers.
//
// Each ticker is a check cadence, not a run cadence: due-ness comes from the
// persisted last run, because an in-process ticker resets on every restart
// (gt-ima2, gt-gxpwc).
func (d *Daemon) startTickerGroup1(pc *DaemonPatrolConfig) (startTickerGroup1Chans, func()) {
	var chans startTickerGroup1Chans
	var stopJSONL, stopTownState, stopWisp func()

	jsonlInterval := jsonlGitBackupInterval(pc)
	chans.jsonlGitBackup, stopJSONL = d.patrolTicker("jsonl_git_backup", jsonlGitBackupTick(pc))
	if d.isPatrolActive("jsonl_git_backup") {
		d.logger.Printf("JSONL git backup check every %v, run interval %v", shortPatrolCheckTick(jsonlInterval), jsonlInterval)
		// Catch up at startup rather than waiting for the first tick: due-ness
		// is a wall-clock question and a restart must not postpone the answer
		// (gt-ima2, gt-gxpwc).
		d.triggerJsonlGitBackup()
	}

	townStateInterval := townStateBackupInterval(pc)
	chans.townStateBackup, stopTownState = d.patrolTicker("town_state_backup", townStateBackupTick(pc))
	if d.isPatrolActive("town_state_backup") {
		d.logger.Printf("Town-state backup check every %v, run interval %v", shortPatrolCheckTick(townStateInterval), townStateInterval)
		d.triggerTownStateBackup()
	}

	wispInterval := wispReaperInterval(pc)
	chans.wispReaper, stopWisp = d.patrolTicker("wisp_reaper", wispReaperTick(pc))
	if d.isPatrolActive("wisp_reaper") {
		d.logger.Printf("Wisp reaper check every %v, run interval %v", shortPatrolCheckTick(wispInterval), wispInterval)
		// Catch up at startup (gt-ima2, gt-gxpwc).
		d.triggerWispReaper()
	}

	return chans, func() {
		stopJSONL()
		stopTownState()
		stopWisp()
	}
}

// startTickerGroup2Chans are the channels startTickerGroup2 makes.
type startTickerGroup2Chans struct {
	doctorDog     <-chan time.Time
	compactorDog  <-chan time.Time
	checkpointDog <-chan time.Time
}

// startTickerGroup2 makes the tickers of doctor_dog, compactor_dog and
// checkpoint_dog whether or not each is on (gt-19bwy3). A tick while the patrol
// is off does nothing: each trigger checks isPatrolActive. The catch-up pass
// stays gated on the patrol being on. The returned stop func stops all three.
func (d *Daemon) startTickerGroup2(pc *DaemonPatrolConfig) (startTickerGroup2Chans, func()) {
	var chans startTickerGroup2Chans
	var stopDoctor, stopCompactor, stopCheckpoint func()

	chans.doctorDog, stopDoctor = d.patrolTicker("doctor_dog", doctorDogTick(pc))

	compactorInterval := compactorDogInterval(pc)
	chans.compactorDog, stopCompactor = d.patrolTicker("compactor_dog", compactorDogTickInterval)
	if d.isPatrolActive("compactor_dog") {
		d.logger.Printf("Compactor dog check every %v, run interval %v", compactorDogTickInterval, compactorInterval)
		// The trigger brings Dolt up itself: this catch-up runs before the first heartbeat (gt-ox6c).
		d.triggerCompactorDog()
	}

	checkpointInterval := checkpointDogInterval(pc)
	checkpointTick := checkpointDogTick(pc)
	chans.checkpointDog, stopCheckpoint = d.patrolTicker("checkpoint_dog", checkpointTick)
	if d.isPatrolActive("checkpoint_dog") {
		d.logger.Printf("Checkpoint dog check every %v, run interval %v", checkpointTick, checkpointInterval)
		d.triggerCheckpointDog()
	}

	return chans, func() {
		stopDoctor()
		stopCompactor()
		stopCheckpoint()
	}
}

// startTickerGroup3Chans are the channels startTickerGroup3 makes.
type startTickerGroup3Chans struct {
	overrunGuard         <-chan time.Time
	landingInfra         <-chan time.Time
	scheduledMaintenance <-chan time.Time
}

// startTickerGroup3 makes the tickers of overrun_guard, landing_infra and
// scheduled_maintenance whether or not each is on (gt-hi6je5). A tick while the
// patrol is off does nothing: each trigger checks isPatrolActive. The catch-up
// passes stay gated on the patrol being on. The returned stop func stops all three.
func (d *Daemon) startTickerGroup3(pc *DaemonPatrolConfig) (startTickerGroup3Chans, func()) {
	var chans startTickerGroup3Chans
	var stopOverrun, stopLanding, stopMaintenance func()

	overrunInterval := overrunGuardInterval(pc)
	overrunTick := overrunGuardTick(pc)
	chans.overrunGuard, stopOverrun = d.patrolTicker("overrun_guard", overrunTick)
	if d.isPatrolActive("overrun_guard") {
		d.logger.Printf("Overrun guard ticker started (check every %v, run interval %v)", overrunTick, overrunInterval)
		d.triggerOverrunGuard()
	}

	// The landing-infrastructure probe (gt-fn9e6.11) tells the health line
	// whether Forgejo and the rigs' CI runners answer. A restart must not blank
	// those fields for a whole interval, so the catch-up runs at start.
	chans.landingInfra, stopLanding = d.patrolTicker("landing_infra", landingInfraInterval(pc))
	if d.isPatrolActive("landing_infra") {
		d.triggerLandingInfraProbe()
	}

	chans.scheduledMaintenance, stopMaintenance = d.patrolTicker("scheduled_maintenance", maintenanceCheckInterval(pc))

	return chans, func() {
		stopOverrun()
		stopLanding()
		stopMaintenance()
	}
}

// startTickerGroup4Chans are the channels startTickerGroup4 makes.
type startTickerGroup4Chans struct {
	diskMaint  <-chan time.Time
	hmSync     <-chan time.Time
	cloudCheck <-chan time.Time
}

// startTickerGroup4 makes the tickers of disk_maintenance, hm_sync and
// cloud_check whether or not each is on (gt-509cxf, gt-rekuf3). A tick while the
// patrol is off does nothing: each run checks isPatrolActive. The returned stop
// func stops all three tickers.
//
// The disk_maintenance pass is due once a day in its window and checks that
// itself (disk_maintenance.go). hm_sync's ticker only asks whether a sync is due
// (hm_sync.go, gt-z6qre.15). A refused interval cannot come from a config file,
// because the decoder refuses it; if one reaches here, the ticker runs at the
// shortest check cadence and the run refuses each tick.
func (d *Daemon) startTickerGroup4(pc *DaemonPatrolConfig) (startTickerGroup4Chans, func()) {
	var chans startTickerGroup4Chans
	var stopDisk, stopHMSync, stopCloudCheck func()

	chans.diskMaint, stopDisk = d.patrolTicker("disk_maintenance", diskMaintCheckInterval)
	if d.isPatrolActive("disk_maintenance") {
		d.logger.Printf("Disk maintenance check every %v (window %s, mode %s)",
			diskMaintCheckInterval, diskMaintenanceWindow(pc), diskMaintenanceModeOrDefault(pc))
	}

	hmEvery, hmErr := hmSyncInterval(pc)
	hmTick := hmSyncTick(pc)
	chans.hmSync, stopHMSync = d.patrolTicker("hm_sync", hmTick)
	if d.isPatrolActive("hm_sync") {
		if hmErr != nil {
			d.logger.Printf("HM sync patrol refused: %v", hmErr)
		} else {
			d.logger.Printf("HM sync check every %v, run interval %v", hmTick, hmEvery)
		}
	}

	cloudEvery, cloudErr := cloudCheckInterval(pc)
	cloudTick := shortPatrolCheckTick(cloudEvery)
	chans.cloudCheck, stopCloudCheck = d.patrolTicker("cloud_check", cloudTick)
	if d.isPatrolActive("cloud_check") && cloudErr == nil {
		d.logger.Printf("Cloud check ticker started (check every %v, run interval %v)", cloudTick, cloudEvery)
	}

	return chans, func() {
		stopDisk()
		stopHMSync()
		stopCloudCheck()
	}
}

// startTickerGroup5Chans are the channels startTickerGroup5 makes.
type startTickerGroup5Chans struct {
	scheduledSlings <-chan time.Time
	specDispatch    <-chan time.Time
	overseerReport  <-chan time.Time
}

// startTickerGroup5 makes the tickers of scheduled_slings, spec_dispatch and
// overseer_report whether or not each is on (gt-rw0w4k, gt-rgy2xo). A tick while
// the patrol is off does nothing: each run checks isPatrolActive. The start-up
// log lines, the scheduled_slings catch-up and the overseer_report start-up run
// stay gated on the patrol being on. The overseer ticker fires several times a
// slot, so a run in a slot that has its file writes nothing. The returned stop
// func stops all three.
func (d *Daemon) startTickerGroup5(pc *DaemonPatrolConfig) (startTickerGroup5Chans, func()) {
	var chans startTickerGroup5Chans
	var stopSlings, stopSpec, stopOverseer func()

	chans.scheduledSlings, stopSlings = d.patrolTicker("scheduled_slings", scheduledSlingsTickInterval)
	if d.isPatrolActive("scheduled_slings") {
		d.logger.Printf("Scheduled slings ticker started (tick %v, %d entries)", scheduledSlingsTickInterval, len(pc.Patrols.ScheduledSlings.Entries))
		// Catch up at startup: the ticker is fresh on every start, so restarts
		// closer together than its interval would never evaluate a schedule.
		// Due-ness comes from bead history (gt-ima2, gt-gxpwc).
		d.catchUpScheduledSlings()
	}

	// On by default (gt-1gnq9). The idle gap follows this cadence (gt-icmdq).
	specInterval := specDispatchCheckTick(pc)
	d.dispatchIdle.setInterval(specInterval)
	chans.specDispatch, stopSpec = d.patrolTicker("spec_dispatch", specInterval)

	interval := overseerReportInterval(pc)
	chans.overseerReport, stopOverseer = d.patrolTicker("overseer_report", overseerReportTickEvery(interval))
	if d.isPatrolActive("overseer_report") {
		d.logger.Printf("Overseer report ticker started (interval %v)", interval)
		d.triggerOverseerReport()
	}

	return chans, func() {
		stopSlings()
		stopSpec()
		stopOverseer()
	}
}

// startTickerGroup6Chans are the channels startTickerGroup6 makes.
type startTickerGroup6Chans struct {
	birdReports     <-chan time.Time
	patrolScan      <-chan time.Time
	resourceSampler <-chan time.Time
}

// startTickerGroup6 makes the tickers of bird_reports, patrol_scan and
// resource_sampler whether or not each is on, so a reload that switches one on
// runs it from the next tick. A tick while the patrol is off does nothing: each
// run checks isPatrolActive. The bird_reports start-up pass and the patrol_scan
// start-up log stay gated on the patrol being on. The patrol_scan ticker is a
// check cadence, not a run cadence: a scan runs when the persisted last run says
// it is due (gt-gd6qh6, gt-l5r6ht). The returned stop func stops all three.
func (d *Daemon) startTickerGroup6(pc *DaemonPatrolConfig) (startTickerGroup6Chans, func()) {
	var chans startTickerGroup6Chans
	var stopBirdReports, stopPatrolScan, stopResourceSampler func()

	// bird_reports checks once at startup so a daemon that restarts after
	// start_hour does not leave the morning's lapse unnoticed (gt-cbsat).
	chans.birdReports, stopBirdReports = d.patrolTicker("bird_reports", birdReportsCheckEvery)
	if d.isPatrolActive("bird_reports") {
		d.runBirdReports()
	}

	chans.patrolScan, stopPatrolScan = d.patrolTicker("patrol_scan", patrolScanCheckTick(pc))
	if d.isPatrolActive("patrol_scan") {
		d.logger.Printf("Patrol scan run interval %v", patrolScanInterval(pc))
	}

	// resource_sampler is its own ticker, not the heartbeat: a row's cpu_pct is
	// the delta over the interval since the previous row (gt-qqwey).
	chans.resourceSampler, stopResourceSampler = d.patrolTicker("resource_sampler", resourceSamplerInterval(pc))

	return chans, func() {
		stopBirdReports()
		stopPatrolScan()
		stopResourceSampler()
	}
}

// startSandboxSamplerTicker makes the sandbox_sampler patrol's own ticker
// whether or not the patrol is on, so a reload that switches it on runs from
// the next tick: the tick checks isPatrolActive. The seat rows are a 60 s series
// and the heartbeat is minutes apart (gt-7d7jvn). A town that names no key asks
// for the 60 s default, and the channel it returns is what Run's loop reads
// (gt-23zbmi).
func (d *Daemon) startSandboxSamplerTicker() (<-chan time.Time, func()) {
	interval := sandboxSamplerInterval(d.patrol())
	newTicker := d.newSandboxSamplerTicker
	if newTicker == nil {
		return d.patrolTicker("sandbox_sampler", interval)
	}
	ticks, stop := newTicker(interval)
	d.logger.Printf("Sandbox sampler ticker started (interval %v)", interval)
	return ticks, stop
}

// startSandboxSamplerTick runs one seat sample on its own goroutine: a read
// that waits on the gateway holds that goroutine for the tick's bound, not the
// main select loop, which carries the heartbeat and every other patrol
// (gt-23zbmi). A tick that arrives while the previous one is still reading is
// skipped and logged, since one interval's seats are one sample and two reads
// at once would pay the gateway twice.
func (d *Daemon) startSandboxSamplerTick() {
	if !d.sandboxSamplerRunning.CompareAndSwap(false, true) {
		d.logger.Printf("sandbox_sampler: previous tick still reading the seats, skipping")
		return
	}
	d.sandboxSamplerCycles.Add(1)
	go func() {
		defer d.sandboxSamplerCycles.Done()
		defer d.sandboxSamplerRunning.Store(false)
		defer d.recoverPatrolPanic("sandbox_sampler")
		d.triggerSandboxSampler()
	}()
}

// Run starts the daemon main loop.
func (d *Daemon) Run() (err error) {
	pc := d.patrol()
	pid := os.Getpid()
	startupComplete := false
	defer func() {
		if err == nil {
			return
		}
		if startupComplete {
			d.logger.Printf("Daemon exiting with error (PID %d): %v", pid, err)
			return
		}
		d.logger.Printf("Daemon startup failed (PID %d): %v", pid, err)
	}()

	// Name this daemon's owner before anything is written: every state this
	// process saves carries it, and a start that cannot name itself never
	// touches the town (gt-qpeei.12).
	self, err := DetectSelf(d.env, d.hostnameOrOS)
	if err != nil {
		return err
	}

	// Refuse a start another owner may still hold before any file is written.
	// This runs ahead of the start line below, so the start writes no log line
	// the guard could read as a prior run.
	probe := d.ownerProbe
	if probe == nil {
		probe = startupOwnerProbe(templates.RunDockerInspect, d.hostnameOrOS, templates.SupervisorJobState)
	}
	takeover := d.env(agentconfig.TakeoverEnv) == "1"
	if err := guardStartup(d.config.TownRoot, self, takeover, probe, d.clk().Now(), d.logPreexisted, logTakeover(d.logger)); err != nil {
		return err
	}

	d.owner = &self
	d.logger.Printf("Daemon starting (PID %d)", pid)
	d.logger.Printf("Daemon owner: %s %q", self.Kind, self.ID)

	// Name the zone the log stamps and the maintenance windows are read in:
	// the compose file's TZ, or a CRITICAL line when it cannot be loaded
	// (gt-gg9hv.34).
	d.logTimeZone()

	// Acquire exclusive lock to prevent multiple daemons from running.
	// This prevents the TOCTOU race condition where multiple concurrent starts
	// can all pass the IsRunning() check before any writes the PID file.
	// Uses gofrs/flock for cross-platform compatibility (Unix + Windows).
	lockFile := filepath.Join(d.config.TownRoot, "daemon", "daemon.lock")
	fileLock, err := acquireDaemonLock(d.clk(), lockFile, daemonLockWaitBudget, daemonLockPollInterval)
	if err != nil {
		return err
	}
	defer func() { _ = fileLock.Unlock() }()

	// A drain marker a predecessor left refuses every listed command, so the
	// start clears it before anything is dispatched (gt-niaopb).
	if err := d.clearDrainMarker(); err != nil {
		return err
	}

	// Pre-flight check: all rigs must be on Dolt backend.
	if err := d.checkAllRigsDolt(); err != nil {
		return err
	}

	// The seat map must read cleanly before anything is dispatched: a daemon
	// that ran on a partial seat list would spend seats the operator closed.
	if err := checkSeatMap(d.config.TownRoot); err != nil {
		return err
	}

	// In a pod, the gt source checkout is made at this daemon's own commit before
	// anything is dispatched: the sandbox policy and the image check read that
	// checkout, and nothing else creates it. A host daemon skips this (gt-cbtejf).
	if err := d.startBuildCheckout(d.ctx); err != nil {
		return err
	}

	// A rig whose namepool theme file is missing refuses slings: list it now,
	// rather than leave the operator to find the first refused sling (gt-pno1e6).
	d.warnUnresolvedThemes()

	d.warnPressureScale(d.loadOperationalConfig().GetDaemonConfig().PressureCPUThresholdV())

	// Repair metadata.json for all rigs on startup.
	// This ensures all rigs have proper Dolt server configuration.
	if _, errs := doltserver.EnsureAllMetadata(d.config.TownRoot); len(errs) > 0 {
		for _, e := range errs {
			d.logger.Printf("Warning: metadata repair: %v", e)
		}
	}

	// Write PID file with nonce for ownership verification. A pid from the
	// container's namespace means nothing on the host, so container mode
	// writes none and leaves the host to the supervisor's state (gt-qpeei.12).
	if !containerMode(d.env) {
		if _, err := writePIDFile(d.config.PidFile, os.Getpid()); err != nil {
			return fmt.Errorf("writing PID file: %w", err)
		}
		defer func() { _ = os.Remove(d.config.PidFile) }() // best-effort cleanup
	}

	// Update state. The start line names the commit this process runs in: a pod
	// image roll writes no upgrade-restart line, so the deploy tracker reads
	// this one to ship the landings the new build carries (gt-6qc3nw.17).
	own := d.resolveOwnCommit()
	if own == "" {
		// An empty start line matches nothing in the deploy tracker, so the
		// warning says why this start ships no landings (gt-jym69z).
		d.logger.Printf("Warning: build commit unknown; the daemon-start line below names no install, so no landing ships at it")
	}
	d.logger.Printf("daemon-start: running %s", own)
	state := startState(os.Getpid(), time.Now(), own)
	if err := d.saveState(state); err != nil {
		d.logger.Printf("Warning: failed to save state: %v", err)
	}

	// Clear a restart marker this binary already covers (the daemon may have
	// been restarted onto it by launchd or an operator). Covered-only: startup
	// never exits for an upgrade; a newer marker waits for the heartbeat.
	d.clearCoveredRestartMarker(time.Now())

	// Handle signals
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, daemonSignals()...)

	// Fixed recovery-focused heartbeat (no activity-based backoff)
	// Normal wake is handled by feed subscription (bd activity --follow)
	timer := time.NewTimer(d.recoveryHeartbeatInterval())
	defer timer.Stop()

	d.logger.Printf("Daemon running, recovery heartbeat interval %v", d.recoveryHeartbeatInterval())

	// bd call census (gt-7h3vm): this process is most of the town's bd calls,
	// so it names them once a minute where call-volume cuts are chosen.
	stopCensus := d.startCensusLog()
	defer stopCensus()

	// Clean sessions left behind on legacy tmux sockets after daemon startup has
	// passed fatal preflight checks but before any patrol agents can be spawned.
	d.cleanupLegacySocketSessions()

	// Landing workers (gt-v4ssj.2): opt-in, one goroutine per rig.
	d.startLandingWorkers()

	// The bd gateway's workspace reconcile (bd-container G8b): off unless
	// BD_GATEWAY_URL names a gateway. It pushes from its own goroutine, so a
	// slow or failed push never holds up the start.
	d.startWorkspaceReconcile()

	// The startup smoke launch of the sweeper, tracked so a wait can join it:
	// its record is the verify probe's proof that this daemon's sweeper can
	// launch (gt-r2497d, gt-fgglou).
	d.startSweepSmoke(d.clk().Now())

	// The boot gate's poller (gt-niooz0): its own goroutine asks the probes
	// until they all answer, and ends with the daemon's context. The landing
	// workers and Dolt supervision do not read its answer.
	if d.bootGate != nil {
		go d.bootGate.poll(d.ctx, d.logger.Printf)
	}

	// Start dedicated Dolt health check ticker if Dolt server is configured.
	// This runs at a much higher frequency (default 30s) than the general
	// heartbeat (3 min) so Dolt crashes are detected quickly.
	var doltHealthTicker *time.Ticker
	var doltHealthChan <-chan time.Time
	if d.doltServer != nil && d.doltServer.IsEnabled() {
		interval := d.doltServer.HealthCheckInterval()
		doltHealthTicker = time.NewTicker(interval)
		doltHealthChan = doltHealthTicker.C
		defer doltHealthTicker.Stop()
		d.logger.Printf("Dolt health check ticker started (interval %v)", interval)
	}

	// The tickers of the check-cadence patrols jsonl_git_backup, town_state_backup
	// and wisp_reaper are made whether or not each is on (startTickerGroup1).
	tickerGroup1, stopTickerGroup1 := d.startTickerGroup1(pc)
	defer stopTickerGroup1()

	// The tickers of doctor_dog, compactor_dog and checkpoint_dog are made
	// whether or not each is on (startTickerGroup2).
	tickerGroup2, stopTickerGroup2 := d.startTickerGroup2(pc)
	defer stopTickerGroup2()

	// The tickers of overrun_guard, landing_infra and scheduled_maintenance are
	// made whether or not each is on (startTickerGroup3).
	tickerGroup3, stopTickerGroup3 := d.startTickerGroup3(pc)
	defer stopTickerGroup3()

	// Start the reconciler ticker. It exists whether or not the patrol is on, so
	// a reload that switches it on runs from the next tick; a tick while it is off
	// does nothing. When the patrol is on at start, the ticker also runs a pass
	// before returning, so a restarted daemon judges the town's duties at once
	// (gt-ymvyot, gt-ykyuuc, gt-cqm51k, gt-9866my).
	reconcilerChan, stopReconciler := d.startReconcilerTicker()
	if stopReconciler != nil {
		defer stopReconciler()
	}

	// The tickers of disk_maintenance, hm_sync and cloud_check are made whether
	// or not each is on (startTickerGroup4).
	tickerGroup4, stopTickerGroup4 := d.startTickerGroup4(pc)
	defer stopTickerGroup4()

	// A restart checks cloud_check once at startup, so the Cloud pane is not
	// stale for an interval (gt-c57pax).
	if d.isPatrolActive("cloud_check") {
		d.runCloudCheckPatrol()
	}

	// The tickers of scheduled_slings, spec_dispatch and overseer_report are made
	// whether or not each is on (startTickerGroup5).
	tickerGroup5, stopTickerGroup5 := d.startTickerGroup5(pc)
	defer stopTickerGroup5()

	// The tickers of bird_reports, patrol_scan and resource_sampler are made
	// whether or not each is on (startTickerGroup6).
	tickerGroup6, stopTickerGroup6 := d.startTickerGroup6(pc)
	defer stopTickerGroup6()

	// Start the findings_filer ticker (default off, gt-rws9m). It always exists,
	// so a reload that switches the patrol on needs no restart; a tick while the
	// patrol is off does nothing (gt-7ve1ld).
	findingsFilerChan, stopFindingsFiler := d.patrolTicker("findings_filer", findingsFilerTick(pc))
	defer stopFindingsFiler()

	// Start the escalation-close ticker (gt-bba7kq): a seat whose escalation
	// was answered but has no session otherwise waits for the next patrol_scan
	// pass, up to ten minutes away; this ticker cuts that to a minute. Its
	// select case below consumes the channel and the next bead runs the close
	// pass there (gt-7o6wyb).
	escalationCloseChan, stopEscalationClose := d.openEscalationCloseTicker()
	defer stopEscalationClose()

	// Start the sandbox sampler ticker if enabled (default off, gt-7d7jvn):
	// it pays one exec per live seat through the gateway, so a town turns it
	// on rather than an upgrade.
	sandboxSamplerChan, stopSandboxSampler := d.startSandboxSamplerTicker()
	if stopSandboxSampler != nil {
		defer stopSandboxSampler()
	}

	// Start the image pins ticker if enabled (default off, gt-01lcq2; the
	// config field says why). The defer stops the ticker and joins a tick it
	// left running.
	imagePinsChan, stopImagePins := d.startImagePinsTicker()
	if stopImagePins != nil {
		defer d.stopImagePinsPatrol(stopImagePins)
	}

	// Start the deepseek balance ticker if enabled (default off, gt-whaxw7; its
	// config block says why). The defer stops the ticker and joins a tick it
	// left running.
	deepSeekBalanceChan, stopDeepSeekBalance := d.startDeepSeekBalanceTicker()
	if stopDeepSeekBalance != nil {
		defer d.stopDeepSeekBalancePatrol(stopDeepSeekBalance)
	}

	// Start the people_eater ticker, which exists whether or not the patrol is on
	// (gt-9866my); the defer stops the ticker and joins a tick it left running
	// (gt-45tsu1, gt-2ru1jn).
	peopleEaterChan, stopPeopleEater := d.startPeopleEaterTicker()
	if stopPeopleEater != nil {
		defer d.stopPeopleEaterPatrol(stopPeopleEater, &d.peopleEaterFlight, d.peopleEaterJoinWait)
	}

	// Start the om_lessons ticker. It exists whether or not the patrol is on
	// (default off, gt-vdy9do; its config block says why), so a reload that
	// switches it on runs from the next tick (gt-9866my). The defer stops the
	// ticker and joins a pass it left running.
	omLessonsChan, stopOmLessons := d.startOmLessonsTicker()
	if stopOmLessons != nil {
		defer d.stopOmLessonsPatrol(stopOmLessons)
	}

	// Start the outbox poll ticker if enabled (default off, gt-0hkj0c; its
	// config block says why). The defer stops the ticker and joins a tick it
	// left running.
	outboxPollChan, stopOutboxPoll := d.startOutboxPollTicker()
	if stopOutboxPoll != nil {
		defer d.stopOutboxPollPatrol(stopOutboxPoll)
	}

	// Start the rework numbers ticker if enabled (default off, gt-2232t4; its
	// config block says why). The ticker checks whether the week's run is due;
	// the last-run record beside the document decides, so a restart inside the
	// week leaves that week's document alone. The defer stops the ticker and
	// joins a run it left going.
	reworkNumbersChan, stopReworkNumbers := d.startReworkNumbersTicker()
	if stopReworkNumbers != nil {
		defer d.stopReworkNumbersPatrol(stopReworkNumbers)
	}

	// Start the image pin layers ticker if enabled (default off, gt-rhrbyd;
	// its config block says why). The ticker checks whether today's run is
	// due; the last-run record under .runtime decides, so a restart inside the
	// day reruns nothing. The defer stops the ticker and joins a run it left
	// going.
	imagePinLayersChan, stopImagePinLayers := d.startImagePinLayersTicker()
	if stopImagePinLayers != nil {
		defer d.stopImagePinLayersPatrol(stopImagePinLayers)
	}

	// The burst sampler runs beside it (gt-ztem6): its own goroutine, paced by
	// the row's own cadence, so bursts.jsonl fills while the host is pressed.
	// stopBurst cancels and joins the loop, so Run's return leaves no sample
	// behind it.
	stopBurst := d.startBurstSamplerIfEnabled()
	defer stopBurst()

	// No tmux pane-died respawn hooks: a dead session is restarted by the
	// heartbeat through the supervisor, within its budget (gt-4k3fj.3).

	// Initial heartbeat, beside the signal channel like every later one.
	if stop, exit := d.stopOnSignal(sigChan, state, func() { d.heartbeat(state) }); stop {
		return exit
	}
	startupComplete = true
	if err := d.exitForUpgradeIfRequested(state, time.Now()); err != nil {
		return err
	}

	// The landing workers wake the loop here when a drained pass ends, so a
	// pending upgrade restart fires at that moment (gt-fzwcd).
	landingDrainedChan := d.landingDrained()

	// The sandbox registry's dev tag of the polecat image follows this build, so
	// a pod roll does not leave the gateway refusing spawns against a stale image
	// (gt-llx27r). The copy runs beside the loop, which is up now; the dispatcher
	// defers a spawn that the lagging tag would refuse until the copy lands.
	d.startPolecatDevTag()

	for {
		select {
		case <-d.ctx.Done():
			d.logger.Println("Daemon context canceled, shutting down")
			return d.shutdown(state)

		case sig := <-sigChan:
			if isLifecycleSignal(sig) {
				// Caught so a stray one cannot end the daemon (gt-4k3fj.3).
				d.logger.Println("Received SIGUSR1: ignored")
			} else if isReloadRestartSignal(sig) {
				// 'gt daemon clear-backoff' still sends SIGUSR2. The restart
				// budget lives in each seat's intent record and is read on
				// every restart, so there is nothing to reload.
				d.logger.Println("Received reload-restart signal: restart budgets are read from the intent records, nothing to reload")
			} else {
				return d.shutdownForSignal(sig, state, sigChan)
			}

		case <-doltHealthChan:
			// Dedicated Dolt health check — fast crash detection independent
			// of the 3-minute general heartbeat.
			if !d.isShutdownInProgress() {
				d.ensureDoltServerRunning()
			}

		case <-tickerGroup1.jsonlGitBackup:
			// Periodic JSONL git backup check — exports issues, scrubs ephemeral
			// data, commits and pushes to git repo. Fires only when the
			// persisted last run is a full interval old (gt-ima2, gt-gxpwc).
			if !d.isShutdownInProgress() {
				d.triggerJsonlGitBackup()
			}

		case <-tickerGroup1.townStateBackup:
			// Periodic town-state backup check: copies the town's configuration
			// into the backup repository. Fires only when the persisted last run
			// is a full interval old.
			if !d.isShutdownInProgress() {
				d.triggerTownStateBackup()
			}

		case <-tickerGroup1.wispReaper:
			// Periodic wisp reaper check — closes stale wisps (abandoned
			// molecule steps, old patrol data) to prevent unbounded table
			// growth (Clown Show audit). Fires only when the persisted last
			// run is a full interval old (gt-ima2, gt-gxpwc).
			if !d.isShutdownInProgress() {
				d.triggerWispReaper()
			}

		case <-tickerGroup2.doctorDog:
			// Doctor dog — comprehensive Dolt health monitor: connectivity, latency,
			// gc, zombie detection, backup staleness, and disk usage checks.
			if !d.isShutdownInProgress() {
				d.onDoctorDogTick()
			}

		case <-tickerGroup2.compactorDog:
			// Compactor dog — monitors Dolt commit counts across production
			// databases and escalates over threshold. Fires only when the
			// persisted last run is a full interval old (gt-ima2).
			if !d.isShutdownInProgress() {
				d.triggerCompactorDog()
			}

		case <-tickerGroup2.checkpointDog:
			// Checkpoint dog check — auto-commits WIP changes in active
			// polecat worktrees to prevent data loss from session crashes.
			// Fires only when the persisted last run is a full interval old
			// (gt-ima2, gt-gxpwc).
			if !d.isShutdownInProgress() {
				d.triggerCheckpointDog()
			}

		case <-tickerGroup3.overrunGuard:
			// Overrun guard — nudges polecats whose bead runs long. Fires
			// only when the persisted last run is a full interval old.
			if !d.isShutdownInProgress() {
				d.triggerOverrunGuard()
			}

		case <-tickerGroup3.scheduledMaintenance:
			// Scheduled maintenance — checks if we're in the maintenance window
			// and dispatches a dolt_gc('--full') cycle for the databases due.
			if !d.isShutdownInProgress() {
				d.runScheduledMaintenance()
			}

		case <-reconcilerChan:
			// Reconciler — one pass judges the town's duties and starts a
			// maintenance cycle for the ones due (reconciler.go).
			if !d.isShutdownInProgress() {
				d.runReconciler()
			}

		case <-tickerGroup4.diskMaint:
			// Disk maintenance — plans the due targets: the registry in its own
			// quiet window, once a day, and any target with a cadence of its
			// own on that cadence; it applies a plan only in apply mode.
			if !d.isShutdownInProgress() {
				d.runDiskMaintenance()
			}

		case <-tickerGroup4.hmSync:
			// HM sync — runs the configured sync once per interval, off the
			// loop goroutine.
			if !d.isShutdownInProgress() {
				d.runHMSync()
			}

		case <-tickerGroup4.cloudCheck:
			// Cloud check — runs the configured check once per interval, off
			// the loop goroutine (gt-c57pax).
			if !d.isShutdownInProgress() {
				d.runCloudCheckPatrol()
			}

		case <-tickerGroup5.scheduledSlings:
			// Scheduled slings — dispatches formula runs on an interval.
			// Each entry is evaluated independently; the decision function
			// decides due-ness, so a coarse tick is sufficient (gt-nj23).
			if !d.isShutdownInProgress() {
				d.triggerScheduledSlings()
			}

		case <-tickerGroup5.specDispatch:
			// Spec dispatcher tick — lints ready spec beads and slings clean
			// ones within the seat budget, on its own goroutine (gt-4k3fj.5).
			if !d.isShutdownInProgress() {
				d.triggerSpecDispatch()
			}

		case <-tickerGroup5.overseerReport:
			// Overseer report tick — writes the digest for the current slot on
			// its own goroutine (gt-a6fg7).
			if !d.isShutdownInProgress() {
				d.triggerOverseerReport()
			}

		case <-tickerGroup6.birdReports:
			// Bird reports tick — re-reads the expected daily reports and
			// updates the attention items that describe them (gt-cbsat).
			if !d.isShutdownInProgress() {
				d.runBirdReports()
			}

		case <-tickerGroup6.resourceSampler:
			// Resource sampler — appends the host's CPU and memory rows for
			// the metrics snapshot (gt-qqwey).
			if !d.isShutdownInProgress() {
				d.triggerResourceSampler()
			}

		case <-sandboxSamplerChan:
			// Sandbox sampler — appends one row per live sandbox seat for the
			// metrics snapshot, on its own goroutine: the read can wait on the
			// gateway for the tick's bound (gt-7d7jvn, gt-23zbmi).
			if !d.isShutdownInProgress() {
				d.startSandboxSamplerTick()
			}

		case <-imagePinsChan:
			// Image pins — reads each pin's source tip and files the refresh
			// bead the planner says is due, on its own goroutine: the reads
			// reach git and the town's Forgejo (gt-01lcq2).
			if !d.isShutdownInProgress() {
				d.startImagePinsTick()
			}

		case <-deepSeekBalanceChan:
			// DeepSeek balance — reads the key file and fetches the account
			// balance on its own goroutine, so the request never holds the
			// loop (gt-whaxw7).
			if !d.isShutdownInProgress() {
				d.startDeepSeekBalanceTick()
			}

		case <-peopleEaterChan:
			// people_eater — starts one soft-cap check on its own goroutine
			// unless a shutdown is in progress (gt-pu8ep5).
			d.onPeopleEaterBeat()

		case <-omLessonsChan:
			// om_lessons — the lessons pass runs on its own goroutine: a run
			// that reads the week's review records must not hold the select
			// loop (gt-vdy9do).
			if !d.isShutdownInProgress() {
				d.startOmLessonsTick()
			}

		case <-outboxPollChan:
			// Outbox poll — reads each running seat's outbox through the
			// sandbox gateway on its own goroutine, so the read never holds
			// the select loop (gt-0hkj0c).
			if !d.isShutdownInProgress() {
				d.startOutboxPollTick()
			}

		case <-reworkNumbersChan:
			// rework numbers — a due run folds the town's landing ledgers into
			// the week's document, on its own goroutine; the last-run record
			// decides whether this tick is the week's run (gt-2232t4).
			if !d.isShutdownInProgress() {
				d.startReworkNumbersTick()
			}

		case <-imagePinLayersChan:
			// image_pin_layers — a due run checks every digest pin against its
			// registry, on its own goroutine; the last-run record under
			// .runtime decides whether this tick is today's run (gt-rhrbyd).
			if !d.isShutdownInProgress() {
				d.startImagePinLayersTick()
			}

		case <-findingsFilerChan:
			// Findings filer tick — files one Found bead per FINDING: comment
			// on the beads that changed in the last day, on its own goroutine
			// (gt-rws9m).
			if !d.isShutdownInProgress() {
				d.triggerFindingsFiler()
			}

		case <-tickerGroup6.patrolScan:
			// Patrol scan tick — restarts confirmed-dead polecats through the
			// supervisor, closes orphaned work molecules and reports stranded
			// work, per rig, on its own goroutine (gt-4k3fj.6). The first check
			// after a boot scans whatever the persisted last run says; every
			// later check runs only when it says the tick is due, so a daemon
			// restart cannot push the next pass back by a full interval
			// (gt-76xdws, gt-l5r6ht).
			if !d.isShutdownInProgress() {
				runPatrolScanCheck(&d.patrolScanBooted,
					func() { d.triggerPatrolScan() },
					func() { d.triggerPatrolScanCheckDue() })
			}

		case <-escalationCloseChan:
			// Escalation close tick — resumes seats whose escalation was
			// answered but that have no live session, so they do not wait for
			// the next patrol_scan pass (gt-7o6wyb). The helper drops a tick
			// that arrives while shutdown is in progress, the rule the patrol
			// scan arm above also applies to its ticks.
			escalationCloseTick(d.isShutdownInProgress, d.triggerEscalationClosePass)

		case <-tickerGroup3.landingInfra:
			// Landing-infrastructure probe — asks the Forgejo instance and the
			// rigs' CI runners how they are, on its own goroutine: the probes
			// are HTTP calls that can each take the probe timeout
			// (gt-fn9e6.11).
			if !d.isShutdownInProgress() {
				d.triggerLandingInfraProbe()
			}

		case <-landingDrainedChan:
			// A drained landing pass ended while an upgrade restart was
			// pending: that is the idle moment it waited for, so check now
			// rather than at the next heartbeat, up to 3 min away (gt-fzwcd).
			if err := d.restartOnDrainedLanding(state); err != nil {
				return err
			}

		case <-timer.C:
			if stop, exit := d.stopOnSignal(sigChan, state, func() { d.heartbeat(state) }); stop {
				return exit
			}
			if err := d.exitForUpgradeIfRequested(state, time.Now()); err != nil {
				return err
			}

			// Fixed recovery interval (no activity-based backoff)
			timer.Reset(d.recoveryHeartbeatInterval())
		}
	}
}

// recoveryHeartbeatInterval returns the config-driven recovery heartbeat interval.
// Normal wake is handled by feed subscription (bd activity --follow).
// The daemon is a safety net for dead sessions, GUPP violations, and orphaned work.
// Default: 3 minutes — fast enough to detect stuck agents promptly.
func (d *Daemon) recoveryHeartbeatInterval() time.Duration {
	return d.loadOperationalConfig().GetDaemonConfig().RecoveryHeartbeatIntervalD()
}

// heartbeat performs one heartbeat cycle.
// The daemon is recovery-focused: it ensures agents are running and detects failures.
// Normal wake is handled by feed subscription (bd activity --follow).
// The daemon is the safety net for edge cases:
// - Dead sessions that need restart
// - Agents with work-on-hook not progressing (GUPP violation)
// - Orphaned work (assigned to dead agents)
func (d *Daemon) heartbeat(state *State) {
	// Skip heartbeat if shutdown is in progress.
	// This prevents the daemon from fighting shutdown by auto-restarting killed agents.
	// The shutdown.lock file is created by gt down before terminating sessions.
	if d.isShutdownInProgress() {
		d.logger.Println("Shutdown in progress, skipping heartbeat")
		return
	}

	d.logDispatchHoldView()

	// The standby (the town E-stop, a Waned Ring, or the boot gate while
	// infrastructure is not answering) holds dispatch and restarts, not upkeep:
	// Dolt stays supervised and the logs keep rotating (gt-4k3fj.8). It holds
	// the lifecycle steps in heartbeatSteps; the operator's dispatch hold file
	// is not a standby, so the drain runs under that alone.
	reason := d.standbyReason(d.clk().Now())
	d.logStandby(&d.standbyHeartbeat, "heartbeat", reason)
	if reason != "" {
		d.seams.runHeartbeatWork(d, state, false)
		return
	}

	// Before any dispatch: a heartbeat that starts plugins first would make
	// the daemon busy and never let it restart for an upgrade.
	if d.checkUpgradeRestart(time.Now()) {
		return
	}
	d.seams.runHeartbeatWork(d, state, true)
}

// heartbeatStep is one step of a heartbeat. A lifecycle step dispatches
// work, kills or restarts sessions or processes; the town E-stop holds it.
type heartbeatStep struct {
	name      string
	lifecycle bool
	// outside: the step writes outside the town root: a rehearsal daemon, marked by `Config.SkipBuildCheckout`, runs none of them.
	outside bool
	run     func(d *Daemon)
}

// heartbeatSteps is the recovery work of one heartbeat, in order.
var heartbeatSteps = []heartbeatStep{
	// Reload the patrol config when its file changed (gt-6frjqf). It runs first,
	// so the rest of the heartbeat reads the edit. It only reads, so it is not
	// lifecycle: an E-stopped town still picks the config up.
	{name: "patrol-config", run: (*Daemon).reloadPatrolConfig},

	// Invalidate the per-tick rigs cache so this heartbeat re-reads from disk.
	// Within a tick the cache coalesces the ~10 getKnownRigs() call sites into
	// a single read; invalidating here ensures we pick up rigs.json changes
	// between ticks.
	{name: "rigs-cache", run: (*Daemon).invalidateKnownRigsCache},

	// Reload prefix registry so new/changed rigs get correct session names.
	// Without this, rigs added after daemon startup get the "gt" default prefix,
	// causing ghost sessions like gt-witness instead of ti-witness. (hq-ouz, hq-eqf, hq-3i4)
	{name: "prefix-registry", run: func(d *Daemon) {
		if err := session.InitRegistry(d.config.TownRoot); err != nil {
			d.logger.Printf("Warning: failed to reload prefix registry: %v", err)
		}
	}},

	// Ensure Dolt server is running (if configured).
	// This must happen before beads operations that depend on Dolt.
	{name: "dolt", run: (*Daemon).ensureDoltServerRunning},

	// Compare the Dolt container's image with the newest Dolt release, once an
	// hour (gt-goda5m). It reads only, so it is not lifecycle: an E-stopped town
	// still gets the report.
	{name: "dolt-image", run: (*Daemon).checkDoltImage},

	// Compare the served databases' SELECT grants with the gateway accounts,
	// once an hour. It reads only, so it is not lifecycle: an E-stopped town
	// still gets the report.
	{name: "dolt-grants", run: (*Daemon).checkDoltGrants},

	// Compare the published image pair with the running commit, every quarter
	// hour (gt-4nlpw8). It reads only, so it is not lifecycle: an E-stopped town
	// still gets the report.
	{name: "pair-ready", run: (*Daemon).checkPairReady},

	// Evaluate the tier sweep records and publish the dispatch red hold
	// (gt-bm4erq). It reads records and writes one file, so it is not lifecycle.
	{name: "red-hold", run: (*Daemon).checkRedHold},

	// Save the closed Claude plan weeks from the claude_plan rows into the weekly
	// history (gt-xj0cmy). It reads the store and writes one file, so it is not
	// lifecycle: an E-stopped town keeps its history.
	{name: "claude-weeks", run: (*Daemon).recordClaudeWeeks},

	// Append this heartbeat's one-minute load to the town's load history, the
	// trend the dashboard draws (gt-63actu). It reads the host and writes one
	// file, so it is not lifecycle: an E-stopped town keeps its trend.
	{name: "load-history", run: (*Daemon).recordLoadSample},

	// Kill ghost sessions left over from stale registry (default "gt" prefix).
	{name: "ghost-sessions", lifecycle: true, run: (*Daemon).killDefaultPrefixGhosts},

	// Run due plugins. Pressure-gated: a plugin run is new work the
	// town can put off while it is loaded.
	{name: "plugins", lifecycle: true, run: func(d *Daemon) {
		if !d.isPatrolActive("handler") {
			d.logger.Printf("Handler patrol disabled in config, skipping")
			return
		}
		if p := d.checkPressure("plugin"); !p.OK {
			d.logger.Printf("Deferring plugin runs: %s", p.Reason)
			return
		}
		d.handlePlugins()
	}},

	// Check polecat session health (proactive crash detection)
	// This validates tmux sessions are still alive for polecats with work-on-hook
	{name: "polecat-health", lifecycle: true, run: (*Daemon).checkPolecatSessionHealth},

	// Reap idle polecat sessions to prevent API slot burn.
	// Polecats transition to IDLE after gt done but sessions stay alive.
	// Kill sessions that have been idle longer than the configured threshold.
	{name: "idle-reap", lifecycle: true, run: (*Daemon).reapIdlePolecats},

	// Clean up orphaned claude subagent processes (memory leak prevention)
	// These are Task tool subagents that didn't clean up after completion.
	{name: "orphan-processes", lifecycle: true, run: (*Daemon).cleanupOrphanedProcesses},

	// Lower the CPU request of each ended seat's sandbox pod once, so a sandbox
	// waiting for its landing stops reserving a seat-sized request (gt-y3lxve).
	// lifecycle: it changes the seats the scheduler places, which the town
	// E-stop holds.
	{name: "sandbox-request", lifecycle: true, outside: true, run: (*Daemon).sandboxRequestStep},

	// Offer every sandbox seat whose end waits for the jev_rules battery to
	// ask about its submission again, so the seat goes once the ask has
	// happened or its one-hour window has closed (gt-381oj). Non-lifecycle:
	// it removes leftovers, and an E-stopped town still wants them gone.
	{name: "sandbox-seat-ends", outside: true, run: (*Daemon).retryPendingSandboxSeatEnds},

	// Dispatch scheduled work (capacity-controlled polecat dispatch).
	// Runs internal/schedulerrun in process; package cmd installs the deps.
	// Pressure-gated: polecats are the primary resource consumers.
	{name: "dispatch", lifecycle: true, run: func(d *Daemon) {
		if p := d.checkPressure("polecat"); !p.OK {
			d.logger.Printf("Deferring polecat dispatch: %s", p.Reason)
			return
		}
		d.dispatchQueuedWork()
	}},

	// Split the beads labeled split (default off; the config block says why,
	// gt-tal4li). lifecycle: a split creates and links beads, which the town
	// E-stop holds.
	{name: "spec-split", lifecycle: true, run: (*Daemon).specSplitStep},

	// Rotate oversized Dolt logs (copytruncate for child process fds).
	// daemon.log uses lumberjack for automatic rotation; this handles Dolt server logs.
	{name: "log-rotation", run: (*Daemon).rotateOversizedLogs},

	// Prune the raw event log (.events.jsonl) when due (gt-ori5j).
	{name: "events-prune", run: (*Daemon).pruneEventsLog},

	// Clean merged and orphaned branches and gc the rig repos when due
	// (was the git-hygiene plugin, gt-4k3fj.8.5).
	{name: "git-hygiene", run: (*Daemon).triggerGitHygiene},

	// Release the question-held beads no open question lists, so work a closed
	// question held is dispatched again (gt-oel22l). It writes labels only, so
	// it is not lifecycle: an E-stopped town still gets its work back.
	{name: "question-hold-release", run: (*Daemon).releaseQuestionHolds},

	// Bring the installed gt binary in force from main when it falls behind
	// (was the rebuild-gt plugin, gt-4k3fj.8.6). lifecycle: the install makes
	// the daemon restart, which the town E-stop holds.
	{name: "rebuild-gt", lifecycle: true, run: (*Daemon).triggerRebuildGT},

	// Read the update job's state and raise or clear its stale, overrun and
	// last-run-failed alerts (gt-o4sk8.15), then start the dev tag step after a
	// rolled-back run (gt-8s0cyr). Non-lifecycle: it reads and alerts, and the dev
	// tag step writes only the registry, never dispatches or restarts, and a job
	// that died is exactly what the operator needs to see while the town is
	// E-stopped or Ringed.
	{name: "update-alerts", run: func(d *Daemon) {
		d.checkUpdateAlerts(d.clk().Now())
		d.republishDevTagAfterRollback()
	}},

	// Decide whether `gt update` is due and launch it detached when it is
	// (gt-o4sk8.14). Off until daemon.patrols.update.enabled is set, so this
	// changes nothing by default. lifecycle: the job it launches installs a
	// binary and restarts the daemon, which the town E-stop holds.
	{name: "update", lifecycle: true, run: (*Daemon).triggerUpdate},

	// Keep the installed om at the om origin's main (gt-0f228). lifecycle: an
	// install changes a binary on the machine, which the town E-stop holds.
	{name: "rebuild-om", lifecycle: true, run: (*Daemon).triggerRebuildOM},

	// Install the hm origin's main when the hm-skew monitor reads the installed
	// hm as behind (gt-bllo8). Opt-in. lifecycle: the swap changes the hm binary
	// on the machine, which the town E-stop holds.
	{name: "rebuild-hm", lifecycle: true, run: (*Daemon).triggerRebuildHM},

	// Suggest the bead each new finding duplicates, and log every suggestion
	// (internal/jev/dedupe). Opt-in, and lifecycle: each pass spends on Jev, so
	// the town E-stop holds it along with the other paid work.
	{name: "jev-dedupe", lifecycle: true, run: (*Daemon).triggerJevDedupe},

	// Ask Jev the attention question set about each new attention item and
	// log every answer (internal/jev/attention). Opt-in, and lifecycle for the
	// same reason as jev-dedupe: each pass spends on Jev.
	{name: "jev-attention", lifecycle: true, run: (*Daemon).triggerJevAttention},

	// Ask Jev a second opinion on each risk-path landing and log it
	// (internal/jev/landing). Opt-in and lifecycle, like jev-dedupe.
	{name: "jev-landing", lifecycle: true, run: (*Daemon).triggerJevLanding},

	// Ask Jev about each branch submitted for landing and log every answer
	// (internal/jev/submission). Opt-in and lifecycle, like jev-dedupe.
	{name: "jev-submission", lifecycle: true, run: (*Daemon).triggerJevSubmission},

	// Ask Jev whether each landing left the doc sections closest to its diff
	// stale, and log every answer (internal/jev/drift). Opt-in and lifecycle,
	// like jev-dedupe.
	{name: "jev-drift", lifecycle: true, run: (*Daemon).triggerJevDrift},

	// Ask Jev about each group of the daemon log's warning and error lines
	// every fifteen minutes, and log every answer (internal/jev/logtriage).
	// Opt-in and lifecycle, like jev-dedupe.
	{name: "jev-logtriage", lifecycle: true, run: (*Daemon).triggerJevLogtriage},

	// Ask Jev, for each om review that refused a landing, why it failed and
	// whether the landing will need a rework commit, and log both answers
	// (internal/jev/rework). Opt-in and lifecycle, like jev-dedupe: the pass
	// changes no landing.
	{name: "jev-rework", lifecycle: true, run: (*Daemon).triggerJevRework},

	// Ask Jev, for each new om finding, which lesson class of the class table
	// it belongs to, and log the answer beside the keyword class
	// (internal/jev/omclass). Opt-in and lifecycle, like jev-rework: the pass
	// changes no landing.
	{name: "jev-omclass", lifecycle: true, run: (*Daemon).triggerJevOMClass},

	// Predict, for each bead just placed on a seat, how it will land, and log
	// every prediction (internal/jev/dispatch). Opt-in and lifecycle, like
	// jev-dedupe, and under the same town-wide daily cap.
	{name: "jev-dispatch", lifecycle: true, run: (*Daemon).triggerJevDispatch},

	// Ask Jev, for each bead just placed on a seat, whether the polecat will be
	// respawned on it and whether the overrun guard will stop it, and log both
	// answers (internal/jev/thrash). Opt-in and lifecycle, like jev-dispatch,
	// and under the same town-wide daily cap. It reads placements and writes
	// only its own log.
	{name: "jev-thrash", lifecycle: true, run: (*Daemon).triggerJevThrash},

	// Ask Jev, for each submission gt done made (a READY TO LAND block or a
	// revert-guard refusal), whether the session broke a standing rule and
	// which rule, and log both answers (internal/jev/rules). Opt-in and
	// lifecycle, like jev-thrash, and under the same town-wide daily cap. It
	// reads submissions and transcripts and writes only its own log.
	{name: "jev-rules", lifecycle: true, run: (*Daemon).triggerJevRules},

	// Ask Jev whether each bead just placed would touch the same files and
	// function as the beads in flight beside it, and log every answer
	// (internal/jev/conflict). Opt-in and lifecycle, like jev-dispatch, and
	// under the same town-wide daily cap. It reads placements and writes only
	// its own log, so dispatch is the same with it on or off.
	{name: "jev-conflict", lifecycle: true, run: (*Daemon).triggerJevConflict},

	// Ask Jev whether each polecat the overrun guard nudged is making progress,
	// and log every answer (internal/jev/progress). Opt-in and lifecycle, like
	// jev-dedupe. It runs on the heartbeat that finds a nudge queued, not on an
	// interval, so the answer lands while the seat is still inside its clock.
	{name: "jev-progress", lifecycle: true, run: (*Daemon).triggerJevProgress},

	// Ask Jev about each open bead untouched for fourteen days, once a week,
	// and log every answer (internal/jev/stale). Opt-in and lifecycle, like
	// jev-dedupe.
	{name: "jev-stale", lifecycle: true, run: (*Daemon).triggerJevStale},

	// Ask Jev whether each memory note and the operator handbook still
	// describes the town, once a week, and log every answer beside a
	// mechanical label (internal/jev/notes). Opt-in and lifecycle, like
	// jev-dedupe.
	{name: "jev-notes", lifecycle: true, run: (*Daemon).triggerJevNotes},

	// Refresh the cached scorecard on its schedule
	// (internal/daemon/jev_scorecard_patrol.go, gt-jk0162). Lifecycle: an
	// E-stopped town starts no refresh.
	{name: "jev-scorecard", lifecycle: true, run: (*Daemon).triggerJevScorecard},

	// Sweep the tiers `make gate` does not run against origin/main
	// (gt-vsct7.5). Non-lifecycle: it runs tests and files beads, and an
	// E-stopped town still wants to know its main is red.
	{name: "tier-sweep", run: (*Daemon).triggerTierSweep},

	// Keep the landing hold the overseer's landing.hold file asks for, so the
	// landing workers start no new pass while it stands (gt-ckc93z). It reads
	// the file and stops no work, so it is not lifecycle. Before townhealth,
	// which reports the pause.
	{name: "landing-hold-file", run: (*Daemon).checkLandingHoldFile},

	// Compute the town health report and write the one health file gt
	// status --line reads (gt-s3rec.2). Last, so it sees this tick's Dolt
	// check and the steps' records.
	{name: "townhealth", run: (*Daemon).writeTownHealth},

	// Write the attention queue from the collectors (gt-vsct7.2). After
	// townhealth, so the bd-slow collector can read this tick's Dolt verdict;
	// non-lifecycle, so an E-stopped town still gets its queue. The tick runs
	// in the background, one at a time (attention_background.go, gt-zszj0).
	{name: "attention", run: (*Daemon).startAttention},

	// Tell the human once about each escalation the overseer left open past
	// its unhandled window (gt-71714). Last, so it reads the escalations the
	// steps above filed this tick.
	{name: "unhandled-escalations", outside: true, run: (*Daemon).pushUnhandledEscalations},
	// Text or email the owed red hold (gt-e678p8); non-lifecycle, so the E-stop does not hold it.
	{name: "red-hold-push", outside: true, run: (*Daemon).pushRedHold},
}

// OwnerKindManual is the owner of a daemon nobody's service manager started,
// identified by the host it runs on and its pid there.
const OwnerKindManual = "manual"

// DetectSelf names the owner of a daemon started from this process: the
// container (ContainerNameEnv), the systemd unit (SystemdInvocationEnv), or
// manual ("hostname:pid"). Every environment read goes through env so a test
// sets the fixture.
//
// hostname is read only for the manual owner: the other kinds name themselves
// without the host, so an unreadable host name must not refuse them. Container
// mode with no container name is an error, never a guessed id.
func DetectSelf(env func(string) string, hostname func() (string, error)) (Owner, error) {
	if containerMode(env) {
		name := env(agentconfig.ContainerNameEnv)
		if name == "" {
			return Owner{}, fmt.Errorf("container mode (%s=%s) without %s: the owner id is the container name the compose file sets",
				agentconfig.ContainerModeEnv, agentconfig.SupervisorContainer, agentconfig.ContainerNameEnv)
		}
		return Owner{Kind: agentconfig.SupervisorContainer, ID: name}, nil
	}
	if invocation := env(agentconfig.SystemdInvocationEnv); invocation != "" {
		return Owner{Kind: agentconfig.SupervisorSystemd, ID: invocation}, nil
	}
	host, err := hostname()
	if err != nil {
		return Owner{}, fmt.Errorf("naming the daemon's owner: %w", err)
	}
	return Owner{Kind: OwnerKindManual, ID: fmt.Sprintf("%s:%d", host, os.Getpid())}, nil
}

// containerMode reports whether the compose file started this process as the
// town's daemon in its container.
func containerMode(env func(string) string) bool {
	return env(agentconfig.ContainerModeEnv) == agentconfig.SupervisorContainer
}

// env answers one environment variable the start inspects (see the getenv
// field); nil getenv reads the process environment.
func (d *Daemon) env(key string) string {
	if d.getenv != nil {
		return d.getenv(key)
	}
	return os.Getenv(key)
}

// hostnameOrOS names the host a manual owner's id carries (see the hostname
// field); a nil seam reads it from the OS.
func (d *Daemon) hostnameOrOS() (string, error) {
	if d.hostname != nil {
		return d.hostname()
	}
	return os.Hostname()
}

// startState is the state record a daemon writes as it starts. The first
// heartbeat completes about a minute later, so LastHeartbeat starts at the
// start time with count 0: the health line then reads a young daemon as
// fresh instead of "no heartbeat recorded", and a daemon that never beats
// still ages past the heartbeat threshold from its start (gt-v9oug). The
// owner comes from saveState (gt-qpeei.12).
func startState(pid int, now time.Time, commit string) *State {
	return &State{
		Running:       true,
		PID:           pid,
		StartedAt:     now,
		LastHeartbeat: now,
		Commit:        commit,
	}
}

// saveState writes the daemon's state under the owner it named at its start,
// so no writer can drop it: the start, every heartbeat and the shutdown save
// here (gt-qpeei.12). A daemon that named no owner writes the state as given.
func (d *Daemon) saveState(state *State) error {
	if d.owner != nil {
		state.Owner = d.owner
	}
	return SaveState(d.config.TownRoot, state)
}

// heartbeatWork is the recovery work of one heartbeat, run after the
// shutdown, E-stop and upgrade-restart guards in heartbeat. lifecycle false
// (the town E-stop) skips the steps that dispatch, kill or restart.
func (d *Daemon) heartbeatWork(state *State, lifecycle bool) {
	d.logger.Println("Heartbeat starting (recovery-focused)")
	timing := &heartbeatTiming{start: d.clk().Now()}

	for _, step := range heartbeatSteps {
		if step.lifecycle && !lifecycle {
			continue
		}
		if step.outside && d.config.SkipBuildCheckout {
			continue
		}
		// A canceled context means shutdown has begun: start no further step.
		if d.heartbeatCanceled() {
			d.logger.Printf("Heartbeat stopped before step %q: the daemon context is canceled", step.name)
			return
		}
		d.setHeartbeatStep(step.name)
		stepStart := d.clk().Now()
		d.seams.runHeartbeatStep(d, step)
		timing.logStep(d.logger, step.name, d.clk().Since(stepStart))
		d.setHeartbeatStep("")
	}

	// Update state. A heartbeat that outlived a shutdown signal writes nothing:
	// shutdown has recorded the daemon as stopped, and a late save would undo
	// it (gt-lbqgz).
	d.hb.stateMu.Lock()
	if d.heartbeatCanceled() {
		d.hb.stateMu.Unlock()
		d.logger.Println("Heartbeat ended after the daemon context was canceled; state left as shutdown wrote it")
		return
	}
	state.LastHeartbeat = time.Now()
	state.HeartbeatCount++
	if err := d.saveState(state); err != nil {
		d.logger.Printf("Warning: failed to save state: %v", err)
	}
	count := state.HeartbeatCount
	d.hb.stateMu.Unlock()

	d.logger.Printf("Heartbeat complete (#%d)", count)
	d.logger.Println(timing.summary(d.clk().Since(timing.start)))
}

// rotateOversizedLogs checks Dolt server log files and rotates any that exceed
// the size threshold. Uses copytruncate which is safe for logs held open by
// child processes. Runs every heartbeat but is cheap (just stat calls).
func (d *Daemon) rotateOversizedLogs() {
	result := RotateLogs(d.config.TownRoot)
	for _, path := range result.Rotated {
		d.logger.Printf("log_rotation: rotated %s", path)
	}
	for _, err := range result.Errors {
		d.logger.Printf("log_rotation: error: %v", err)
	}
}

// ensureDoltServerRunning ensures the Dolt SQL server is running if configured.
// This provides the backend for beads database access in server mode.
// Health check warnings are reported as a failed doctor_dog cycle, at most once
// per doltWarningCooldown.
func (d *Daemon) ensureDoltServerRunning() {
	if d.doltServer == nil || !d.doltServer.IsEnabled() {
		return
	}

	if err := d.doltServer.EnsureRunning(); err != nil {
		d.logger.Printf("Error ensuring Dolt server is running: %v", err)
	}

	if warnings := d.doltServer.LastWarnings(); len(warnings) > 0 {
		if time.Since(d.lastDoltWarningTime) >= doltWarningCooldown {
			d.lastDoltWarningTime = time.Now()
			d.reportDoltWarnings(warnings)
		}
	}

}

// errDoltBringUpSkipped is what ensureDoltServerUp returns when it left Dolt
// alone because the daemon is shutting down. It is neither a failure to start
// the server nor "Dolt is up": a caller that needs the server skips its pass
// on it (gt-84o0a).
var errDoltBringUpSkipped = errors.New("dolt bring-up skipped: daemon is shutting down")

// ensureDoltServerUp brings the Dolt server up and reports a failure to do so.
// It returns errDoltBringUpSkipped, not nil, when the daemon is shutting down.
//
// ensureDoltServerRunning is the heartbeat's step 0 and does more than this: it
// reports Dolt warnings from state the heartbeat goroutine owns. A patrol cycle running on its own goroutine takes this bare
// bring-up instead of reaching into that state (gt-ox6c).
func (d *Daemon) ensureDoltServerUp() error {
	if d.doltServer == nil || !d.doltServer.IsEnabled() {
		return nil
	}
	// shutdown() cancels d.ctx before it stops Dolt, so a canceled context
	// says the daemon is leaving: a server started here is one no daemon is
	// left to manage or adopt (gt-govth).
	if d.shuttingDown() {
		d.logger.Println("Dolt server not started: daemon is shutting down")
		return errDoltBringUpSkipped
	}
	// A daemon started while `gt down` holds shutdown.lock has a live context,
	// yet the town is being torn down: the startup catch-ups reach here before
	// the first heartbeat, which is the step that checks the lock itself.
	if d.isShutdownInProgress() {
		d.logger.Println("Dolt server not started: town shutdown in progress")
		return errDoltBringUpSkipped
	}
	return d.doltServer.EnsureRunning()
}

// shuttingDown reports whether the daemon has begun shutting down. It reads
// the context shutdown() cancels first, the same signal the background workers
// wait on (d.ctx.Done()).
func (d *Daemon) shuttingDown() bool {
	return d.ctx != nil && d.ctx.Err() != nil
}

// reportDoltWarnings records the Dolt health check's warnings as a failed
// doctor_dog cycle: a log line and a feed event.
func (d *Daemon) reportDoltWarnings(warnings []string) {
	cycle := d.startDogCycle("doctor_dog")
	defer cycle.close()
	cycle.failStep("dolt-health", strings.Join(warnings, "; "))
}

// checkSeatMap loads the town settings and the seat map in them through the
// loader, and returns the loader's message when either is rejected (gt-mukgk).
// A town with no seats key passes.
func checkSeatMap(townRoot string) error {
	ts, err := agentconfig.LoadOrCreateTownSettings(agentconfig.TownSettingsPath(townRoot))
	if err != nil {
		return fmt.Errorf("seat map: loading town settings: %w", err)
	}
	if _, err := agentconfig.Seats(ts, agentconfig.AgentResolver(townRoot, ts)); err != nil {
		return fmt.Errorf("seat map: %w", err)
	}
	return nil
}

// checkAllRigsDolt verifies all rigs are using the Dolt backend.
func (d *Daemon) checkAllRigsDolt() error {
	var problems []string

	// Check town-level beads
	townBeadsDir := filepath.Join(d.config.TownRoot, ".beads")
	if backend := readBeadsBackend(townBeadsDir); backend != "" && backend != "dolt" {
		problems = append(problems, fmt.Sprintf(
			"Rig %q is using %s backend.\n  Gas Town requires Dolt. Run: cd %s && bd migrate dolt",
			"town-root", backend, d.config.TownRoot))
	}

	// Check each registered rig
	for _, rigName := range d.getKnownRigs() {
		rigBeadsDir := constants.RigBeadsPath(filepath.Join(d.config.TownRoot, rigName))
		if backend := readBeadsBackend(rigBeadsDir); backend != "" && backend != "dolt" {
			rigPath := filepath.Join(d.config.TownRoot, rigName)
			problems = append(problems, fmt.Sprintf(
				"Rig %q is using %s backend.\n  Gas Town requires Dolt. Run: cd %s && bd migrate dolt",
				rigName, backend, rigPath))
		}
	}

	if len(problems) == 0 {
		return nil
	}

	return fmt.Errorf("daemon startup blocked: %d rig(s) not on Dolt backend\n\n  %s",
		len(problems), strings.Join(problems, "\n\n  "))
}

// readBeadsBackend reads the backend field from metadata.json in a beads directory.
// Returns empty string if the directory or metadata doesn't exist.
func readBeadsBackend(beadsDir string) string {
	metadataPath := filepath.Join(beadsDir, "metadata.json")
	data, err := os.ReadFile(metadataPath)
	if err != nil {
		return ""
	}

	var metadata struct {
		Backend string `json:"backend"`
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return ""
	}

	return metadata.Backend
}

// logStartOutcome logs a supervisor Restart that did not start a role.
func (d *Daemon) logStartOutcome(role, rigName string, err error) {
	switch {
	case errors.Is(err, supervisor.ErrRefused):
		d.logger.Printf("Not starting %s for %s: %v", role, rigName, err)
	case errors.Is(err, supervisor.ErrDeclined):
		d.logger.Printf("Skipping %s auto-start for %s: %v", role, rigName, err)
	default:
		d.logger.Printf("Error starting %s for %s: %v", role, rigName, err)
	}
}

// killDefaultPrefixGhosts kills tmux sessions that use the default "gt" prefix
// for roles that should use a rig-specific prefix. These ghost sessions appear
// when the daemon starts before a rig is registered or when the registry was
// stale. After a registry reload, any "gt-witness", "gt-refinery", or "gt-*"
// sessions that correspond to rigs with their own prefix are stale duplicates.
// Fix for: hq-ouz, hq-eqf, hq-3i4.
func (d *Daemon) killDefaultPrefixGhosts() {
	reg := d.prefixRegistry()
	allRigs := reg.AllRigs() // rigName → shortPrefix
	if len(allRigs) == 0 {
		return
	}

	// Check if any rig actually has "gt" as its registered prefix.
	// If so, gt-witness is legitimate for that rig — don't kill it.
	gtIsLegitimate := false
	for _, prefix := range allRigs {
		if prefix == session.DefaultPrefix {
			gtIsLegitimate = true
			break
		}
	}
	if gtIsLegitimate {
		return
	}

	// Kill ghost sessions using the default "gt" prefix for patrol roles.
	for _, role := range []string{"witness"} {
		ghostName := fmt.Sprintf("%s-%s", session.DefaultPrefix, role)
		exists, _ := d.tmux.HasSession(ghostName)
		if exists {
			d.logger.Printf("Killing ghost session %s (default prefix, stale registry artifact)", ghostName)
			if err := d.sup().KillStray(ghostName, "default-prefix ghost (stale registry artifact)", "daemon/ghosts"); err != nil {
				d.logRefusal("Killing ghost session "+ghostName, err)
			}
		}
	}

	// Also check for ghost polecat sessions: gt-<polecatName> where the polecat
	// actually belongs to a rig with a different prefix.
	for _, rigName := range d.getKnownRigs() {
		rigPrefix := reg.PrefixForRig(rigName)
		if rigPrefix == session.DefaultPrefix {
			continue // This rig uses "gt" — its sessions are fine
		}
		rigPath := filepath.Join(d.config.TownRoot, rigName, "polecats")
		entries, err := os.ReadDir(rigPath)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			polecatName := entry.Name()
			ghostName := fmt.Sprintf("%s-%s", session.DefaultPrefix, polecatName)
			exists, _ := d.tmux.HasSession(ghostName)
			if exists {
				// Verify the correct session isn't also running (avoid killing legit sessions)
				correctName := session.PolecatSessionName(rigPrefix, polecatName)
				correctExists, _ := d.tmux.HasSession(correctName)
				if !correctExists {
					// Ghost is the only session — it might be doing real work.
					// Log but don't kill; the registry reload will prevent new ghosts.
					d.logger.Printf("Ghost polecat session %s found (should be %s), not killing (may have active work)", ghostName, correctName)
				} else {
					// Both exist — ghost is definitely a duplicate, kill it.
					d.logger.Printf("Killing duplicate ghost polecat session %s (correct session %s exists)", ghostName, correctName)
					if err := d.sup().KillStray(ghostName, "duplicate of "+correctName, "daemon/ghosts"); err != nil {
						d.logRefusal("Killing ghost session "+ghostName, err)
					}
				}
			}
		}
	}
}

// prefixRegistry is the rig-prefix registry the daemon reads: prefixRegistryFn's
// when a test set one, else the process-wide session registry.
func (d *Daemon) prefixRegistry() *session.PrefixRegistry {
	if d.prefixRegistryFn != nil {
		return d.prefixRegistryFn()
	}
	return session.DefaultRegistry()
}

// getKnownRigs returns list of registered rig names.
// Results are memoized per heartbeat tick to coalesce the ~10 per-tick callers
// into a single rig registry read (mayor/town.json's "registry" section on a
// two-file town, mayor/rigs.json on a five-file one). The cache is invalidated
// at the start of each heartbeat. Callable from any goroutine (gt-f18v).
//
// The lock is held across the disk read rather than only around the fields:
// the file is a few hundred bytes, the callers are a handful per tick, and a
// second caller arriving mid-read wants the value that read produces.
func (d *Daemon) getKnownRigs() []string {
	d.knownRigsMu.Lock()
	defer d.knownRigsMu.Unlock()
	if d.knownRigsCacheValid {
		return d.knownRigsCache
	}
	d.knownRigsCache = d.readKnownRigsFromDisk()
	d.knownRigsCacheValid = true
	return d.knownRigsCache
}

// invalidateKnownRigsCache clears the per-tick cache so the next
// getKnownRigs() call re-reads the rig registry from disk.
func (d *Daemon) invalidateKnownRigsCache() {
	d.knownRigsMu.Lock()
	defer d.knownRigsMu.Unlock()
	d.knownRigsCache = nil
	d.knownRigsCacheValid = false
}

// readKnownRigsFromDisk reads and parses the rig registry: mayor/town.json's
// "registry" section on a two-file town, mayor/rigs.json on a five-file one.
func (d *Daemon) readKnownRigsFromDisk() []string {
	parsed, err := d.loadRigsConfig()
	if err != nil {
		return nil
	}

	var rigs []string
	for name := range parsed.Rigs {
		rigs = append(rigs, name)
	}
	return rigs
}

// getPatrolRigs returns the list of operational rigs for a patrol.
// If the patrol config specifies a rigs filter, only those rigs are returned.
// Otherwise, all known rigs are returned. In both cases, non-operational
// rigs (parked/docked) are filtered out at list-building time. (Fixes upstream #2082)
func (d *Daemon) getPatrolRigs(patrol string) []string {
	configRigs := GetPatrolRigs(d.patrol(), patrol)
	var candidates []string
	if len(configRigs) > 0 {
		candidates = configRigs
	} else {
		candidates = d.getKnownRigs()
	}

	// Filter out non-operational rigs early to avoid per-rig skip noise
	var operational []string
	for _, rigName := range candidates {
		if ok, reason := d.isRigOperational(rigName); ok {
			operational = append(operational, rigName)
		} else {
			d.logger.Printf("Excluding %s from %s patrol: %s", rigName, patrol, reason)
		}
	}
	return operational
}

// isRigOperational checks if a rig is in an operational state.
// Returns true if the rig can have agents auto-started.
// Returns false (with reason) if the rig is parked, docked, or has auto_restart blocked/disabled.
//
// Parked is the rig's record in the rig registry (mayor/town.json's
// "registry" section on a two-file town, mayor/rigs.json on a five-file
// one), read through the config kernel on every call (a few small files, no
// subprocess), so `gt rig park` takes effect on the next evaluation. It
// fails closed: a rig whose park state cannot be read is not operational
// (gt-y3pgh.4).
//
// Docked is the identity bead's status:docked label, and reading it costs a
// bd subprocess, so that read is memoized for a window (rigOperationalCacheTTL)
// - see internal/daemon/rig_status.go for why. This function is evaluated per
// rig per heartbeat by the patrol rig filters and witness and refinery
// auto-start, and each of those used to repeat the subprocess read, whose 60s
// budget a CPU-starved host spends in full (gt-4nu3). `gt rig dock` and
// `gt rig undock` stamp the rig's dock stamp, which drops the memo, so the
// window only bounds a label edited on the bead by hand.
//
// A failed bead read still fails closed: the rig is reported not operational, so
// nothing is auto-started for a rig whose state could not be verified. It is
// logged with the failure's category (timeout vs missing identity bead) and
// escalated, because that suppression is otherwise invisible.
func (d *Daemon) isRigOperational(rigName string) (bool, string) {
	if parked, why := townconfig.IsParked(d.config.TownRoot, rigName); parked {
		return false, why
	}

	// Check the rig bead labels (global/synced docked status), the persistent
	// docked state set by 'gt rig dock'. This is the memoized read.
	entry, ok := d.rigBeadVerdict(rigName)
	if !ok {
		// FAIL-SAFE: When we can't verify docked status (Dolt down, host starved
		// past the subprocess budget, network issue), assume the rig is NOT
		// operational. This prevents wasting API credits starting witnesses that
		// might be docked. Better to delay work than burn credits unnecessarily.
		return false, "cannot verify rig status (" + entry.failed + ")"
	}
	if entry.verdict == rigBeadDocked {
		return false, "rig is docked (global)"
	}

	cfg := wisp.NewConfig(d.config.TownRoot, rigName)

	// Check auto_restart config. Also local and cheap, so also not memoized: a
	// `gt rig config set <rig> auto_restart false` used to quiesce a rig takes
	// effect now rather than at the next expiry.
	//
	// If explicitly blocked (nil), auto-restart is disabled
	if cfg.IsBlocked("auto_restart") {
		return false, "auto_restart is blocked"
	}

	// If explicitly set to false, auto-restart is disabled
	if autoRestartDisabled(cfg.Get("auto_restart")) {
		return false, "auto_restart is disabled"
	}

	return true, ""
}

// rigBeadVerdict returns the rig's identity-bead verdict, from the memo when one
// is fresh and from a fresh bd read otherwise. ok is false when the read could
// not answer, in which case the entry carries the failure category.
//
// Fresh also requires the rig's dock stamp to not be newer than the one this
// entry recorded: see rigOperationalCache.get and internal/rig.DockStamp.
//
// The window a read opens starts when the read answers, not when it was issued.
// Measuring from before the read would hand a starved host an entry that is
// already stale on arrival - a 60s read with a 60s window buys nothing, and
// every call site in the tick re-pays the budget the memo exists to save.
func (d *Daemon) rigBeadVerdict(rigName string) (rigBeadEntry, bool) {
	// The stamp is read before the bead, so the stamp an entry records is never
	// newer than the read it describes. A dock that lands while the bd read is
	// in flight then leaves a stamp the next call sees as newer than the entry,
	// and the entry is dropped; stamping after the read would record the new
	// stamp against the old verdict and hold a docked rig as active for the rest
	// of the window.
	now := d.clk().Now()
	stampAt, stampErr := rig.DockStamp(d.config.TownRoot, rigName)
	stamp := rigDockStamp{at: stampAt, known: stampErr == nil}
	if stampErr != nil && d.rigOperational.noteStampError(rigName, now, rigOperationalCacheTTL) {
		// The memo still answers (see get); only the notice is rate-limited, so
		// a stamp that stays unreadable does not turn every call site into a log
		// line.
		d.logger.Printf("Warning: cannot read the dock stamp for rig %s, so a dock is not noticed until its memoized read expires: %v", rigName, stampErr)
	}
	if entry, ok := d.rigOperational.get(rigName, now, stamp); ok {
		return entry, entry.failed == ""
	}

	rigBeadID, verdict, err := d.queryRigBead(rigName)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		// One retry before the failure is memoized or escalated (see
		// rigStatusRetryDelay). A timed-out read is not retried.
		d.waitRigStatusRetry()
		rigBeadID, verdict, err = d.queryRigBead(rigName)
	}
	answeredAt := d.clk().Now()
	if err != nil {
		// The category is in the line on purpose: "assuming not operational"
		// alone left a starved-host timeout and a missing identity bead looking
		// identical in daemon.log, and they call for different responses
		// (gt-4nu3).
		category := rigStatusFailureCategory(err)
		d.logger.Printf("Warning: failed to check rig bead %s for docked status: %s — assuming not operational (rig %s): %v",
			rigBeadID, category, rigName, err)
		if d.rigOperational.store(rigName, verdict, category, rigOperationalFailureCacheTTL, answeredAt, stamp).open {
			d.alertRigStatusUnverified(rigName, category, err)
		}
		return rigBeadEntry{failed: category}, false
	}

	if d.rigOperational.store(rigName, verdict, "", rigOperationalCacheTTL, answeredAt, stamp).clear {
		d.clearRigStatusUnverified(rigName)
	}
	return rigBeadEntry{verdict: verdict}, true
}

// queryRigBead reads the rig's identity bead and turns its status labels into a
// verdict. It logs nothing and reports no escalation - rigBeadVerdict owns both,
// so this stays a pure query.
func (d *Daemon) queryRigBead(rigName string) (string, rigBeadVerdict, error) {
	rigPath := filepath.Join(d.config.TownRoot, rigName)

	// Try to get prefix from rig config.json, fall back to rigs.json registry.
	// A config.json that does not decode is reported once rather than read as
	// unconfigured (gt-8xk9k).
	var prefix string
	rigCfg, cfgErr := rig.LoadRigConfigIfPresent(rigPath)
	if cfgErr != nil {
		rig.WarnRigConfigOnce(rigPath, cfgErr)
	}
	if rigCfg != nil && rigCfg.Beads != nil {
		prefix = rigCfg.Beads.Prefix
	} else {
		// Fall back to the rig registry (mayor/town.json's "registry"
		// section on a two-file town, mayor/rigs.json on a five-file one)
		// when the rig's config.json is missing
		prefix = agentconfig.GetRigPrefix(d.config.TownRoot, rigName)
	}

	if prefix == "" {
		return "", rigBeadActive, fmt.Errorf("rig %s: no beads prefix (rigs.json unreadable)", rigName)
	}
	rigBeadID := fmt.Sprintf("%s-rig-%s", prefix, rigName)
	issue, err := d.showRigBead(rigPath, rigBeadID)
	if err != nil {
		return rigBeadID, rigBeadActive, err
	}

	for _, label := range issue.Labels {
		if label == "status:docked" {
			return rigBeadID, rigBeadDocked, nil
		}
	}
	return rigBeadID, rigBeadActive, nil
}

// showRigBead reads a rig's identity bead with bd show, or through
// rigBeadShowFn (the whole read) or rigBeadRunner (the process only) when a
// test set one.
func (d *Daemon) showRigBead(rigPath, rigBeadID string) (*beads.Issue, error) {
	if d.rigBeadShowFn != nil {
		return d.rigBeadShowFn(rigPath, rigBeadID)
	}
	var opts []beads.Option
	if d.rigBeadRunner != nil {
		opts = append(opts, beads.WithRunner(d.rigBeadRunner))
	}
	return beads.NewWithBeadsDir(rigPath, beads.ResolveBeadsDir(rigPath), opts...).Show(rigBeadID)
}

// autoRestartDisabled reports whether a resolved auto_restart value turns
// auto-restart off. Note that wisp.Get returns false for unset keys, so nil
// (never configured) must stay enabled - only an explicit off-switch disables it.
//
// The value is coerced rather than type-asserted: wisp values round-trip through
// JSON, where numbers load back as float64, so a stored 0 (written by hand, by an
// older `gt rig config set`, or for a key with no declared type) has to read as
// false instead of being ignored by a `val.(bool)` assertion.
func autoRestartDisabled(val interface{}) bool {
	return val != nil && !rig.CoerceBool(val)
}

// shutdown performs graceful shutdown.
func (d *Daemon) shutdown(state *State) error { //nolint:unparam // error return kept for future use
	d.logger.Println("Daemon shutting down")

	// Cancel before the Dolt stop, not after: the landing worker, spec
	// dispatch, the patrol scans and plugin scripts stop on d.ctx.Done(), and
	// the compactor dog and scheduled slings bring Dolt up themselves, so a
	// cancel that waited for the stop would leave them starting passes against
	// a server on its way down for the whole doltServerStopBudget (gt-govth).
	if d.cancel != nil {
		d.cancel()
	}

	// The background attention tick stops on that cancel; wait for it, bounded.
	d.waitForAttention()

	// The start-time smoke launch runs on its own goroutine and stops on that
	// cancel too; join it, bounded, so the goroutine that writes its record is
	// finished before shutdown goes on (gt-jtlw8o).
	d.waitForSweepSmoke()

	// A queued bookkeeping job runs on the queue's own goroutine and does not
	// watch d.ctx, so the cancel does not stop it: wait for the queues too,
	// bounded, and name the rigs still busy. This is before the Dolt stop,
	// which a job that writes a bead record needs (gt-yzgory).
	d.waitForBookQueues()

	// Join the sandbox seat ends the cancel just stopped (their remaining
	// reads go through Dolt, so this comes before the stop) and refuse any
	// new one. The wait is bounded; a seat end left over keeps its seat.
	d.stopSandboxSeatEnds()

	// Stop Dolt server if we're managing it. An upgrade restart leaves Dolt
	// running: the server is detached and the next daemon adopts it via
	// dolt.pid + port probe (isRunning). Bouncing the data plane several
	// times an hour for a binary swap is not safe.
	if d.upgradeRestartRequested.Load() {
		d.logger.Println("Upgrade restart: leaving Dolt server running for the next daemon to adopt")
	} else if d.doltServer != nil && d.doltServer.IsEnabled() && !d.doltServer.IsExternal() {
		if err := d.doltServer.Stop(); err != nil {
			d.logger.Printf("Warning: failed to stop Dolt server: %v", err)
		} else {
			d.logger.Println("Dolt server stopped")
		}
	}

	// The final record is a value copy taken and saved under stateMu, the lock
	// every other writer of *state holds (heartbeatWork's update), so a heartbeat
	// abandoned at the grace cannot change what is saved (gt-lbqgz).
	d.hb.stateMu.Lock()
	state.Running = false
	final := *state
	if err := d.saveState(&final); err != nil {
		d.logger.Printf("Warning: failed to save final state: %v", err)
	}
	d.hb.stateMu.Unlock()

	d.logger.Println("Daemon stopped")
	return nil
}

// Stop signals the daemon to stop.
func (d *Daemon) Stop() {
	d.cancel()
}

// isShutdownInProgress checks if a shutdown is currently in progress.
// The shutdown.lock file is created by gt down before terminating sessions.
// This prevents the daemon from fighting shutdown by auto-restarting killed agents.
//
// Uses flock to check actual lock status rather than file existence, since
// the lock file persists after shutdown completes. The file is intentionally
// never removed: flock works on file descriptors, not paths, and removing
// the file while another process waits on the flock defeats mutual exclusion.
func (d *Daemon) isShutdownInProgress() bool {
	lockPath := filepath.Join(d.config.TownRoot, "daemon", "shutdown.lock")

	// If file doesn't exist, no shutdown in progress
	if _, err := os.Stat(lockPath); os.IsNotExist(err) {
		return false
	}

	// Try non-blocking lock acquisition to check if shutdown holds the lock
	lock := flock.New(lockPath)
	locked, err := lock.TryLock()
	if err != nil {
		// Error acquiring lock - assume shutdown in progress to be safe
		return true
	}

	if locked {
		// We acquired the lock, so no shutdown is holding it
		// Release immediately; leave the file in place so all
		// concurrent callers flock the same inode.
		_ = lock.Unlock()
		return false
	}

	// Could not acquire lock - shutdown is in progress
	return true
}

// IsShutdownInProgress checks if a shutdown is currently in progress for the given town.
// This is the exported version of isShutdownInProgress for use by other packages
// (e.g., Boot triage) that need to avoid restarting sessions during shutdown.
func IsShutdownInProgress(townRoot string) bool {
	lockPath := filepath.Join(townRoot, "daemon", "shutdown.lock")

	if _, err := os.Stat(lockPath); os.IsNotExist(err) {
		return false
	}

	lock := flock.New(lockPath)
	locked, err := lock.TryLock()
	if err != nil {
		return true
	}

	if locked {
		_ = lock.Unlock()
		return false
	}

	return true
}

// probeDaemonLock asks whether a daemon holds the town's daemon.lock. held is
// the answer; a non-nil probeLock is a *shared* lock on the file that the
// caller owns until it has settled what it read under it.
//
// Shared, not exclusive (gt-fsgb1): an exclusive probe is indistinguishable
// from a daemon to every other probe, so two checks racing each other each
// report a daemon that is not there. A daemon's exclusive hold still fails a
// shared probe, which is the answer a probe is after.
func probeDaemonLock(lockPath string) (held bool, probeLock *flock.Flock, err error) {
	if _, err := os.Stat(lockPath); os.IsNotExist(err) {
		return false, nil, nil // No lock file — no daemon has ever run
	}

	lock := flock.New(lockPath)
	locked, err := lock.TryRLock()
	if err != nil {
		return false, nil, err
	}

	if !locked {
		// A daemon holds the lock exclusively
		return true, nil, nil
	}

	// We hold the lock shared
	return false, lock, nil
}

// settleFreeDaemonLock removes the pid file of a town no daemon holds the lock
// of, and releases the probe lock only afterwards.
//
// The order is the point (gt-fsgb1): released first, the two steps leave a
// window for a starting daemon to take the lock and write its pid file, which
// the removal then deletes — after which nothing rewrites the file until that
// daemon restarts, and StopDaemon refuses with "pid is not known yet".
func settleFreeDaemonLock(pidFile string, release func() error) {
	_ = os.Remove(pidFile)
	_ = release()
}

// containerTown reports whether townRoot's daemon runs in a container. A
// readable daemon.supervisor naming container says so, and one naming any other
// kind says it does not. A town that sets no kind is not a container town and
// takes the host path it had before this check existed (gt-qpeei.19).
//
// A setting that cannot be read, or names a kind this binary does not know,
// cannot say either way, and both answers fail somewhere: reading it as a host
// kind lets a container town's stop signal a pid from another namespace, and
// reading it as a container refuses every host town its stop over a settings
// file the stop never needed. The compose file a container town's supervisor
// drives does not depend on the settings, so it decides: a town with the file
// may be a container town and is treated as one, and a town without it is a
// host town and keeps the host path (config.MayBeContainerTown).
//
// Even then a host path is not a license to signal a container's PID: the
// signal still runs through verifyGTDaemonPID, which proves the process is this
// town's `gt daemon run` on this host. The cmd layer reads the kind to decide
// the direct signal itself and refuses it on an unreadable setting (gt-qpeei.10).
func containerTown(townRoot string) bool {
	cfg, err := ReadPatrolConfig(townRoot)
	if err != nil {
		return agentconfig.MayBeContainerTown(townRoot)
	}
	kind, err := cfg.SupervisorKind()
	if err != nil {
		return agentconfig.MayBeContainerTown(townRoot)
	}
	return kind == agentconfig.SupervisorContainer
}

// IsRunning checks if a daemon is running for the given town.
// Uses the daemon.lock flock as the authoritative signal — if the lock is held,
// the daemon is running. Falls back to PID file for the process ID.
// This avoids fragile ps string matching for process identity (ZFC fix: gt-utuk).
//
// A town whose daemon.supervisor is container runs its daemon in another
// namespace, where a pid means nothing here: the answer still comes from the
// lock, but the PID is always 0 and the pid file is never consulted
// (gt-qpeei.19).
//
// A running container town answers (true, 0): 0 is not a daemon PID here, and
// as a signal target it names this process group, so a caller that gets it
// must not signal it.
func IsRunning(townRoot string) (bool, int, error) {
	return isRunningOn(townRoot, containerTown(townRoot), probeDaemonLock)
}

// isRunningOn is IsRunning on the container answer and the lock probe the
// caller supplies. The container town's pid refusal has to hold when the probe
// fails as well, so a test drives that branch with a probe that returns an
// error; StopDaemon passes the answer it already read, so the town's settings
// are read once on that path.
func isRunningOn(townRoot string, container bool, probe func(lockPath string) (bool, *flock.Flock, error)) (bool, int, error) {
	// Primary check: is the daemon lock held?
	lockPath := filepath.Join(townRoot, "daemon", "daemon.lock")
	held, probeLock, err := probe(lockPath)
	if err != nil {
		if container {
			// The pid-file fallback is the one place a pid for another
			// namespace could come from, so a container town has none:
			// the unreadable lock is reported instead (gt-qpeei.19).
			return false, 0, fmt.Errorf("checking %s: %w", lockPath, err)
		}
		// Can't check lock — fall back to PID file + signal check
		return isRunningFromPID(townRoot)
	}

	pidFile := filepath.Join(townRoot, "daemon", "daemon.pid")

	if !held {
		// No daemon holds the lock: clean up any stale PID file, still
		// holding the lock we read it under
		if probeLock != nil {
			settleFreeDaemonLock(pidFile, probeLock.Unlock)
		}
		return false, 0, nil
	}

	// A container town's daemon runs in another namespace and writes no pid
	// file at all (gt-qpeei.12), so whatever daemon.pid holds is stale and
	// names a process on this host only by accident. The lock still answers
	// that the daemon runs; the pid stays unknown (gt-qpeei.19).
	if container {
		return true, 0, nil
	}

	// Lock is held — daemon is running. Read PID from file.
	// Use readPIDFile to handle the "PID\nNONCE" format introduced alongside
	// nonce-based ownership verification. A plain Atoi on the raw file content
	// fails when a nonce line is present, returning PID 0.
	pid, _, err := readPIDFile(pidFile)
	if err != nil {
		// Lock held but no readable PID file — daemon running, PID unknown
		return true, 0, nil
	}

	return true, pid, nil
}

// isRunningFromPID is the fallback when flock check fails. Uses PID file + signal.
func isRunningFromPID(townRoot string) (bool, int, error) {
	pidFile := filepath.Join(townRoot, "daemon", "daemon.pid")

	pid, alive, err := verifyPIDOwnership(pidFile)
	if err != nil {
		return false, 0, fmt.Errorf("checking PID file: %w", err)
	}

	if pid == 0 {
		// No PID file
		return false, 0, nil
	}

	if !alive {
		// Process not running, clean up stale PID file.
		// This is a successful recovery, not an error — the caller can
		// proceed as if no daemon is running (fixes #2107).
		os.Remove(pidFile) // best-effort cleanup
		return false, 0, nil
	}

	return true, pid, nil
}

// StopWaitBudget is how long StopDaemon lets a SIGTERMed daemon finish
// shutdown() before it sends SIGKILL: ShutdownBudget, the ceiling on that
// shutdown, plus stopWaitMargin for the steps that run after Dolt's stop.
// Killing sooner lands before SaveState(Running=false) and the dolt.pid
// cleanup, leaving a stale state file behind (gt-dhlm4).
const StopWaitBudget = ShutdownBudget + stopWaitMargin

// stopWaitMargin covers the in-process steps shutdown() runs after the Dolt
// stop returns: they are quick, but not part of ShutdownBudget.
const stopWaitMargin = 5 * time.Second

// stopPollInterval is how often StopDaemon re-checks that the daemon exited.
const stopPollInterval = 100 * time.Millisecond

// daemonStopWait waits for a SIGTERMed daemon to exit, then SIGKILLs it if it
// outlives budget. Its effects are fields so a test can drive it with a fake
// clock and a fake process.
type daemonStopWait struct {
	clock  clockwork.Clock
	out    io.Writer
	pid    int
	budget time.Duration
	poll   time.Duration
	alive  func() bool
	verify func() error // re-checks pid is still the daemon before SIGKILL
	kill   func() error
}

// run returns once the daemon has exited or SIGKILL has been sent, and reports
// whether it is gone. The false cases are the ones the pid file has to survive:
// a daemon that outlives its budget with a PID that no longer verifies
// (gt-p7zy0), or one that has not gone in the grace after the SIGKILL.
func (w *daemonStopWait) run() bool {
	if !w.alive() {
		return true
	}
	fmt.Fprintf(w.out, "  Waiting up to %s for the daemon (PID %d) to finish shutting down...\n",
		w.budget, w.pid)
	deadline := w.clock.Now().Add(w.budget)
	for w.alive() {
		if !w.clock.Now().Before(deadline) {
			if w.verify() != nil {
				return false
			}
			fmt.Fprintf(w.out, "  Daemon (PID %d) still running after %s; sending SIGKILL\n",
				w.pid, w.budget)
			_ = w.kill()
			return w.awaitExit(stopKillGrace)
		}
		w.clock.Sleep(w.poll)
	}
	return true
}

// stopKillGrace is how long run waits for a SIGKILLed daemon to disappear
// before it reports the daemon still running.
const stopKillGrace = 2 * time.Second

// awaitExit waits up to grace for the process to go.
func (w *daemonStopWait) awaitExit(grace time.Duration) bool {
	deadline := w.clock.Now().Add(grace)
	for w.alive() {
		if !w.clock.Now().Before(deadline) {
			return false
		}
		w.clock.Sleep(w.poll)
	}
	return true
}

// errContainerStopDaemon is StopDaemon's refusal for a container town. The
// daemon it would signal runs in the container's namespace, where a pid names
// nothing on this host, so the stop is the supervisor's and never a signal.
var errContainerStopDaemon = errors.New("refusing to stop the daemon with a signal: this town's daemon runs, or may run, under the container supervisor (daemon.supervisor is container, or the setting cannot be read and the town has a container compose file), so no PID on this host is known to be it; stop it through that supervisor instead")

// daemonStopSignals is the pair of signals StopDaemon sends the daemon's
// process. It is a field set so a test can supply a fake and prove a refusal
// never reaches one.
type daemonStopSignals struct {
	term func(*os.Process) error
	kill func(*os.Process) error
}

// hostDaemonStopSignals is the pair the real machine sends.
func hostDaemonStopSignals() daemonStopSignals {
	return daemonStopSignals{term: sendTermSignal, kill: sendKillSignal}
}

// StopDaemon stops the running daemon for the given town.
// Note: The file lock in Run() prevents multiple daemons per town, so we only
// need to kill the process from the PID file.
func StopDaemon(townRoot string) error {
	return stopDaemonWith(townRoot, hostDaemonStopSignals())
}

// stopDaemonWith is StopDaemon on the signals the caller supplies.
func stopDaemonWith(townRoot string, sigs daemonStopSignals) error {
	// The kind comes first, and the refusal is unconditional: a container
	// town's daemon is not a process on this host at all, and neither file
	// can say otherwise — daemon.lock's flock does not cross a Docker Desktop
	// bind mount, and daemon.pid names a process in the container's
	// namespace. Answering "not running" here would be a claim about the
	// container this has no evidence for, and answering with the lock's PID
	// is how a host process gets signaled in the container's place
	// (gt-qpeei.19).
	container := containerTown(townRoot)
	if container {
		return errContainerStopDaemon
	}

	running, pid, err := isRunningOn(townRoot, container, probeDaemonLock)
	if err != nil {
		return err
	}
	if !running {
		return fmt.Errorf("daemon is not running")
	}

	if pid <= 0 {
		// The lock is held, and an flock is released by the kernel when its
		// holder dies, so a live process owns it: a daemon still starting (the
		// lock is taken before the pid file is written) or one whose pid file
		// is damaged. Unlinking the lock file would let the next gt up lock a
		// fresh inode and start a second daemon beside it, so leave both files
		// alone and let the caller retry (gt-dicyp).
		return fmt.Errorf("daemon holds %s but its pid is not known yet (still starting, or its pid file is damaged); retry in a few seconds",
			filepath.Join(townRoot, "daemon", "daemon.lock"))
	}

	// The lock proves a daemon is running; the pid file only claims which PID
	// it is. Never signal that PID until it is shown to be `gt daemon run`
	// (gt-p7zy0). Nothing is removed on refusal: the lock holder is live.
	if err := verifyGTDaemonPID(townRoot, pid); err != nil {
		return fmt.Errorf("refusing to signal PID %d from %s: %w",
			pid, filepath.Join(townRoot, "daemon", "daemon.pid"), err)
	}

	process, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("finding process: %w", err)
	}

	// Tell the daemon this stop is deliberate before signaling it: a signal
	// without the marker makes it exit 75 so launchd relaunches it (gt-swsqm).
	if err := writeStopRequested(townRoot, pid, time.Now()); err != nil {
		return fmt.Errorf("recording the stop request: %w", err)
	}

	// Send termination signal for graceful shutdown
	if err := sigs.term(process); err != nil {
		removeStopRequested(townRoot)
		return fmt.Errorf("sending termination signal: %w", err)
	}

	// Give shutdown() the time it is budgeted before forcing the issue.
	// StopDaemon runs outside any Daemon, so it waits on the real clock.
	gone := (&daemonStopWait{
		clock:  clockwork.NewRealClock(),
		out:    os.Stdout,
		pid:    pid,
		budget: StopWaitBudget,
		poll:   stopPollInterval,
		alive:  func() bool { return isProcessAlive(process) },
		// Re-verified: the PID may have exited and been reused during the
		// wait (gt-p7zy0).
		verify: func() error { return verifyGTDaemonPID(townRoot, pid) },
		kill:   func() error { return sigs.kill(process) },
	}).run()

	return finishStopDaemon(townRoot, pid, gone)
}

// finishStopDaemon clears the pid file of a daemon whose stop has settled, and
// reports a daemon that is still running instead of clearing it (gt-fsgb1).
//
// A pid file removed while its daemon still runs takes the PID with it:
// IsRunning then answers (true, 0), and every later stop refuses with "pid is
// not known yet" until that daemon restarts, because nothing rewrites the file
// after startup. A pid file written by a new daemon — it started as soon as the
// old one let go of the lock — stays too, and daemon.lock is what tells them
// apart: the file is removed only while the probe holds the lock shared, so a
// daemon cannot take the lock and write its pid file between the probe and the
// removal (a check made unlocked would delete that fresh file). A lock that is
// held, or cannot be probed, leaves the file alone.
func finishStopDaemon(townRoot string, pid int, gone bool) error {
	pidFile := filepath.Join(townRoot, "daemon", "daemon.pid")
	if !gone {
		return fmt.Errorf("stopping daemon (PID %d) did not finish within %s; left %s in place so a later stop can still find it",
			pid, StopWaitBudget, pidFile)
	}
	held, probeLock, err := probeDaemonLock(filepath.Join(townRoot, "daemon", "daemon.lock"))
	if err != nil || held {
		return nil
	}
	if probeLock == nil {
		// No daemon.lock file: no daemon has run here, so there is no owner to
		// protect and nothing to race.
		_ = os.Remove(pidFile)
		return nil
	}
	settleFreeDaemonLock(pidFile, probeLock.Unlock)
	return nil
}

// FindOrphanedDaemons detects daemon processes not tracked by the PID file.
// Uses flock on daemon.lock to detect running daemons without relying on
// pgrep or ps string matching (ZFC fix: gt-utuk).
//
// With flock-based daemon management, only one daemon can hold the lock.
// An "orphan" is detected when the lock is held but the PID file is stale
// (process dead) or missing. Returns the stale PID if available.
func FindOrphanedDaemons(townRoot string) ([]int, error) {
	lockPath := filepath.Join(townRoot, "daemon", "daemon.lock")
	held, probeLock, err := probeDaemonLock(lockPath)
	if err != nil {
		return nil, nil // Can't check lock — assume no orphans
	}

	if !held {
		// No daemon holds the lock, no orphans possible
		if probeLock != nil {
			_ = probeLock.Unlock()
		}
		return nil, nil
	}

	// Lock is held — a daemon is running. Check if it's tracked.
	pidFile := filepath.Join(townRoot, "daemon", "daemon.pid")
	trackedPID, _, err := readPIDFile(pidFile)
	if err != nil {
		// Lock held but no/invalid PID file — daemon is running but untracked.
		// We can't determine its PID without ps/pgrep, so return empty.
		// The caller (start.go) should use IsRunning() which handles this case.
		return nil, nil
	}

	// Check if the tracked PID is actually alive
	process, findErr := os.FindProcess(trackedPID)
	if findErr != nil {
		return nil, nil
	}
	if !isProcessAlive(process) {
		// PID file exists but process is dead — stale PID file with held lock.
		// This shouldn't happen (lock should release on process death), but
		// report the stale PID for cleanup.
		return []int{trackedPID}, nil
	}

	// Lock held, PID alive, PID tracked — daemon is properly running, not orphaned.
	return nil, nil
}

// KillOrphanedDaemons finds and kills any orphaned gt daemon processes.
// Returns number of processes killed.
func KillOrphanedDaemons(townRoot string) (int, error) {
	pids, err := FindOrphanedDaemons(townRoot)
	if err != nil {
		return 0, err
	}

	killed := 0
	for _, pid := range pids {
		// FindOrphanedDaemons reports PIDs whose process looked dead: any
		// live process now holding that number is someone else unless it
		// is provably `gt daemon run` (gt-p7zy0).
		if verifyGTDaemonPID(townRoot, pid) != nil {
			continue
		}
		process, err := os.FindProcess(pid)
		if err != nil {
			continue
		}

		// Try termination signal first
		if err := sendTermSignal(process); err != nil {
			continue
		}

		// Wait for graceful shutdown (outside any Daemon: the real clock).
		clockwork.NewRealClock().Sleep(200 * time.Millisecond)

		// Check if still alive
		if isProcessAlive(process) {
			// Still alive, force kill — re-verified first.
			if verifyGTDaemonPID(townRoot, pid) == nil {
				_ = sendKillSignal(process)
			}
		}

		killed++
	}

	return killed, nil
}

// checkPolecatSessionHealth proactively validates polecat tmux sessions.
// This detects crashed polecats that:
// 1. Have work-on-hook (assigned work)
// 2. Report state=running/working in their agent bead
// 3. But the tmux session is actually dead
//
// When a crash is detected, the polecat is automatically restarted.
// This provides faster recovery than waiting for GUPP timeout or Witness detection.
func (d *Daemon) checkPolecatSessionHealth() {
	times := &seatTimes{}
	reads := &seatReadSet{}
	d.rigPool.runPerRig(d.ctx, d.getKnownRigs(), func(ctx context.Context, rigName string) error {
		d.checkRigPolecatHealth(rigName, times, reads)
		return nil
	})
	if len(times.seats) > 0 {
		d.logger.Println(times.summary())
	}
	// The whole pass's session reads go to the seat-unreachable tracker at
	// once: it names the seats a run of unreadable checks has kept silent, and
	// a read of only part of the town would read the unsampled seats as gone
	// (gt-q6hafz).
	d.seatUnreachable.observe(d.clk().Now(), reads)
}

// checkRigPolecatHealth checks polecat session health for a specific rig,
// collecting the seats' session reads into reads for the seat-unreachable
// watch the pass takes at its end (gt-q6hafz).
func (d *Daemon) checkRigPolecatHealth(rigName string, times *seatTimes, reads *seatReadSet) {
	// Get polecat directories for this rig
	polecatsDir := filepath.Join(d.config.TownRoot, rigName, "polecats")
	polecats, err := listPolecatWorktrees(polecatsDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			// A list that could not be read says nothing about this rig's
			// seats; a missing directory says the rig has none.
			reads.unlisted()
		}
		return
	}

	for _, polecatName := range polecats {
		tm := &seatTimer{}
		start := d.clk().Now()
		read, state := d.checkPolecatHealthTimed(rigName, polecatName, tm)
		switch state {
		case seatChecked:
			reads.add(read)
		case seatSkipped:
			// The seat was listed and left before its session check: the pass
			// has no read for it, and the tracker must not read that quiet
			// seat as released (gt-q6hafz).
			reads.skip(rigName, polecatName)
		case seatUnhooked:
			// The seat holds no hooked bead: nothing rests on its session, so
			// the pass tells the tracker nothing and any outage kept for it
			// ends (gt-b0y45y).
		}
		took := d.clk().Since(start)
		times.add(rigName, polecatName, took)
		if took >= slowSeatCheck {
			d.logger.Println(slowSeatLine(rigName, polecatName, took, tm))
		}
	}
}

func listPolecatWorktrees(polecatsDir string) ([]string, error) {
	entries, err := os.ReadDir(polecatsDir)
	if err != nil {
		return nil, err
	}

	polecats := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		polecats = append(polecats, name)
	}

	return polecats, nil
}

// parkedAge renders how long a seat has been parked: whole minutes under an
// hour, hours and minutes after.
func parkedAge(d time.Duration) string {
	m := int(d.Minutes())
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh%dm", m/60, m%60)
}

// The rig LED glyphs the crash-skip line quotes, as `gt rig list` prints them.
// Their meanings are GetRigLED's (internal/cmd); this package cannot import
// that one without a cycle, so the two states a paused seat can be confused
// with are named once here instead of spelled into the log's format string
// (gt-v7jod).
const (
	rigLEDParked  = "🅿️"
	rigLEDStopped = "⚫"
)

// rigLEDLegend spells out the two rig states a paused polecat seat can leave
// behind, for the crash-skip line that must tell a paused seat from a stopped
// rig on its own.
func rigLEDLegend() string {
	return rigLEDParked + " parked, " + rigLEDStopped + " nothing running"
}

// checkPolecatHealth checks a single polecat's session health.
// If the polecat has work-on-hook but the tmux session is dead, it's restarted.
func (d *Daemon) checkPolecatHealth(rigName, polecatName string) {
	d.checkPolecatHealthTimed(rigName, polecatName, &seatTimer{})
}

// checkPolecatHealthTimed is checkPolecatHealth charging its tmux and bd calls
// to tm (gt-2a5z6). read and state say what the seat-unreachable tracker is
// told for this seat: its session read when the check asked the session, a
// skip when the pass left the seat first, and nothing at all for a seat that
// holds no hooked bead — a failing session read for such a seat is no read,
// since nothing rests on it (gt-q6hafz, gt-b0y45y).
func (d *Daemon) checkPolecatHealthTimed(rigName, polecatName string, tm *seatTimer) (read seatRead, state seatCheck) {
	// The seat's intent record says whether it is held and, when a writer
	// set it, what work it holds. It is read before tmux and never from
	// Dolt, and an unreadable record is a hold (fail closed). A polecat the
	// operator parked — gt agent pause, or the deliberate stop gt session
	// stop records (gt-fojqs) — has a dead session on purpose.
	seat := supervisor.SeatIn(d.prefixRegistry(), rigName, constants.RolePolecat, polecatName)
	// The name is computed here, not at the tmux check below, because the
	// parked branch asks tmux whether the seat still has a session.
	sessionName := session.PolecatSessionName(d.prefixRegistry().PrefixForRig(rigName), polecatName)
	// A seat that reaches any outcome other than a logged skip has left the
	// skip state; its next skip is news and is logged again.
	skipped := false
	defer func() {
		if !skipped {
			d.crashSkipLog.forget(rigName + "/" + polecatName)
		}
	}()
	rec, err := intent.Read(d.config.TownRoot, supervisor.IntentSeat(seat))
	if err != nil || rec.Held() {
		skipped = true
		state = seatSkipped
		// The pool releases a stale park's seat only when its session is gone
		// (parkedStale in internal/cmd), so this says released only there; an
		// unanswered tmux read is no proof, and the park itself stays until an
		// operator recovers it.
		now := time.Now()
		if parked, st, perr := agentpause.IsPaused(d.config.TownRoot, rigName, constants.RolePolecat, polecatName); err == nil && perr == nil && parked && agentpause.ParkedStale(st, now) {
			var alive bool
			var serr error
			d.timeSeatCall(tm, seatTmux, func() { alive, serr = d.tmux.HasSession(sessionName) })
			if serr == nil && !alive {
				age := parkedAge(now.Sub(st.PausedAt))
				d.crashSkipLog.logAs(d.logger.Printf, rigName+"/"+polecatName, "parked-released",
					fmt.Sprintf("Skipping crash detection for %s/%s: polecat seat paused %s ago (%s); seat released; recover with gt polecat check-recovery %s/%s; this is the seat, not the rig (gt rig status %s: %s)",
						rigName, polecatName, age, rec.HoldReason(), rigName, polecatName, rigName, rigLEDLegend()))
				return
			}
		}
		d.crashSkipLog.logf(d.logger.Printf, rigName+"/"+polecatName, "Skipping crash detection for %s/%s: polecat seat paused (%s)",
			rigName, polecatName, rec.HoldReason())
		return
	}

	// gt done recorded desired=submitted: the branch is on origin for the
	// landing worker and the session ended on purpose. The hook still holds
	// the bead until it lands, which would read as a crash (gt-obbx2).
	//
	// The record is a wait, and the wait is real only while the bead it names
	// still reads as submitted. gt done writes the label before the record,
	// so a bead that no longer carries it was pulled after the submission —
	// for rework, or by a human — and only the record outlived it. That seat
	// has to fall through to the ordinary path, or nothing ever restarts it
	// (gt-xs1ni). An unreadable bead keeps the skip: a failed read proves
	// nothing, and falling through on it would call a landing still in flight
	// a crash.
	if rec.Submitted() {
		var still, known bool
		d.timeSeatCall(tm, seatBD, func() { still, known = d.workBeadStillSubmitted(rigName, rec.WorkBead) })
		if !known || still {
			skipped = true
			state = seatSkipped
			d.crashSkipLog.logf(d.logger.Printf, rigName+"/"+polecatName, "Skipping crash detection for %s/%s: work %s is submitted for landing",
				rigName, polecatName, rec.WorkBead)
			return
		}
	}

	// Check if tmux session exists
	var sessionAlive bool
	d.timeSeatCall(tm, seatTmux, func() { sessionAlive, err = d.tmux.HasSession(sessionName) })
	read, state = seatRead{Rig: rigName, Polecat: polecatName}, seatChecked
	if err != nil {
		d.logger.Printf("Error checking session %s: %v", sessionName, err)
		read.Err = err
		bead, known := d.seatHookedBead(rigName, polecatName, rec.WorkBead, tm)
		read.Bead = bead
		if known && bead == "" {
			// The seat holds no hooked bead: nothing rests on its session, so
			// it is not named and any outage kept for it ends. A bead read
			// that could not answer is not this — it keeps the seat, named
			// without a bead (gt-b0y45y, gt-q6hafz).
			return read, seatUnhooked
		}
		return read, seatChecked
	}

	if sessionAlive {
		// Session is alive - nothing to do
		return
	}

	// Session is dead. Find the seat's work: the intent record's work_bead
	// when a writer set it, otherwise the work bead assigned to the polecat
	// with status hooked or in_progress. Agent beads are display mirrors and
	// do not hold the work (gt-4k3fj.1, G1-01): they are read on this path only
	// to refuse a report, first for the spawn grace below and again for a seat
	// that stopped on its own escalation, and never to find the work.
	hookBead := rec.WorkBead
	if hookBead == "" {
		assignee := fmt.Sprintf("%s/polecats/%s", rigName, polecatName)
		var work string
		var werr error
		d.timeSeatCall(tm, seatBD, func() { work, werr = d.assignedActiveWorkBead(rigName, assignee) })
		if werr != nil {
			d.logger.Printf("UNKNOWN: crash detection for %s/%s skipped: session %s is dead and assigned work could not be read: %v",
				rigName, polecatName, sessionName, werr)
			return
		}
		if work == "" {
			// No hooked work: a finished or idle polecat whose session ended
			// is not a crash.
			return
		}
		hookBead = work
	}

	// Finished work: gt done closes the work bead before the session stops,
	// so a dead session holding closed work completed normally. The same read
	// dates the bead, which is what the spawn grace below measures.
	var closed, submitted bool
	var workUpdated time.Time
	d.timeSeatCall(tm, seatBD, func() { closed, submitted, workUpdated = d.beadFinished(hookBead) })
	if closed {
		skipped = true
		d.crashSkipLog.logf(d.logger.Printf, rigName+"/"+polecatName, "Skipping crash detection for %s/%s: hook_bead %s is already closed (work completed normally)",
			rigName, polecatName, hookBead)
		return
	}
	// Submitted work: gt done pushed the branch and labeled the bead
	// gt:ready-to-land; the hook stays on it until the landing worker lands
	// it. This is the label half of the intent-record check above, for a seat
	// whose record was never written (gt-obbx2).
	if submitted {
		skipped = true
		d.crashSkipLog.logf(d.logger.Printf, rigName+"/"+polecatName, "Skipping crash detection for %s/%s: hook_bead %s is submitted for landing",
			rigName, polecatName, hookBead)
		return
	}

	// A seat whose own last event is a `done` for the bead it holds has ended
	// its turn; the bead's close trails that event, and a report-only run that
	// skipped its close leaves the bead hooked over a dead session (gt-0p9pv).
	// The window is bounded, so a done whose bead never closes falls through to
	// the crash below rather than hiding the seat for good.
	if age, ok := d.seatLastDoneAge(rigName, polecatName, hookBead, d.clk().Now()); ok && age < polecatDoneCloseGrace {
		skipped = true
		d.crashSkipLog.logf(d.logger.Printf, rigName+"/"+polecatName, "Skipping crash detection for %s/%s: it ran gt done for %s %s ago and the bead has not closed yet",
			rigName, polecatName, hookBead, age.Round(time.Second))
		return
	}

	// Spawn grace (gt-6hby3): gt sling hooks the work bead before the tmux
	// session exists, so a bead hooked moments ago with no session yet may be
	// a polecat starting up, and reporting it would double-spawn (issue
	// #1752). A slung seat's record reads working, not spawning, and its own
	// time dates the dispatch: seatStartingUp holds the seat while its record
	// and work bead were both written inside the window (gt-uc58f9). A
	// running polecat keeps writing its own work bead, so that write alone
	// says nothing about a dispatch. The agent record is read lazily, inside
	// the window only, and never to find the work (G1-01); one that cannot
	// be read proves no dispatch.
	// A record older than the window
	// earns nothing (gt-i3ky2).
	if !workUpdated.IsZero() {
		if age := time.Since(workUpdated); age < polecatSpawnGrace {
			var rec patrolscan.AgentRecord
			var ok bool
			d.timeSeatCall(tm, seatBD, func() { rec, ok = d.polecatAgentRecord(rigName, polecatName) })
			if ok && seatStartingUp(rec, workUpdated, time.Now()) {
				skipped = true
				d.crashSkipLog.logf(d.logger.Printf, rigName+"/"+polecatName, "Skipping crash detection for %s/%s: work %s hooked %s ago and agent_state=%s, polecat may be spawning",
					rigName, polecatName, hookBead, age.Round(time.Second), rec.State)
				return
			}
		}
	}

	// TOCTOU guard: re-verify session is still dead before restarting.
	// Between the initial check and now, the session may have been restarted
	// by another heartbeat cycle, witness, or the polecat itself.
	var sessionRevived bool
	d.timeSeatCall(tm, seatTmux, func() { sessionRevived, err = d.tmux.HasSession(sessionName) })
	if err == nil && sessionRevived {
		return // Session came back - no restart needed
	}

	// A polecat that stopped on purpose to raise a decision is not a crash: it
	// exited ESCALATED, and the bead it holds is waiting on the escalation that
	// turn raised for it (gt-4hduq). patrol_scan owns the seat and resumes it
	// on its preserved branch once that escalation closes, so this pass says so
	// once and stops there: reporting it every heartbeat buried the log, and
	// nothing here restarts a seat. The record is read only to refuse.
	if held, detail := d.seatHeldOnEscalation(rigName, polecatName, hookBead); held {
		skipped = true
		d.crashSkipLog.logf(d.logger.Printf, rigName+"/"+polecatName,
			"Skipping crash detection for %s/%s: %s", rigName, polecatName, detail)
		return
	}

	// The cause belongs on the line (gt-s76jzi): a re-ask on the server that
	// serves the session says whether the server is gone, the session alone is
	// gone, or the earlier read was wrong. It is charged to the seat like the
	// other tmux calls and runs only on this crash path, so a healthy pass pays
	// nothing for it. sessionTmux does not declare it, so the surface is asked
	// for it by type assertion; one that does not offer it leaves the line as
	// it was.
	type absenceNamer interface{ AbsenceReason(string) string }
	var absence string
	d.timeSeatCall(tm, seatTmux, func() {
		if namer, ok := d.tmux.(absenceNamer); ok {
			absence = namer.AbsenceReason(sessionName)
		}
	})
	suffix := ""
	if absence != "" {
		suffix = " (" + absence + ")"
	}

	// A sandbox seat whose readable record and outbox probe say it left a
	// result is skipped for patrol_scan to apply (gt-epmgy4); a missing or
	// unreadable record and a failed probe prove no result, so the crash stands.
	sandboxRec, sandboxed, sandboxErr := d.readSandboxRecordFor(d.config.TownRoot, sessionName)
	if sandboxErr != nil {
		d.logger.Printf("sandbox seat %s/%s: reading its sandbox record failed: %v", rigName, polecatName, sandboxErr)
	}
	if sandboxed {
		probe := d.sandboxOutboxResultPresent
		if probe == nil {
			probe = session.SandboxOutboxResultPresent
		}
		present, probeErr := probe(sandboxRec.Gateway, sessionName)
		if probeErr != nil {
			d.logger.Printf("sandbox seat %s/%s: asking its sandbox for the outbox result failed: %v", rigName, polecatName, probeErr)
		} else if present {
			skipped = true
			d.crashSkipLog.logf(d.logger.Printf, rigName+"/"+polecatName, "Skipping crash detection for %s/%s: it ended and left a result in its sandbox's outbox for patrol_scan to apply",
				rigName, polecatName)
			return
		}
	}

	// Polecat has work but session is dead - this is a crash!
	d.logger.Printf("CRASH DETECTED: polecat %s/%s has hook_bead=%s but session %s is dead%s",
		rigName, polecatName, hookBead, sessionName, suffix)

	// Track this death for mass death detection
	d.recordSessionDeath(sessionName)

	// Emit session_death event for audit trail / feed visibility
	_ = events.LogFeedTo(d.config.TownRoot, events.TypeSessionDeath, sessionName,
		events.SessionDeathPayload(sessionName, rigName+"/polecats/"+polecatName, "crash detected by daemon health check", events.CallerDaemon))

	// A sandbox seat whose sandbox is gone and whose work is no longer its own
	// keeps a claim nothing releases; give the seat's claim back. A reap that
	// releases nothing leaves the crash handling to go on below.
	stale := &patrolScanHost{d: d, openRecoveryBeads: d.openRecoveryBeads, sandboxExists: d.sandboxExists}
	if stale.reapStaleSandboxHook(rigName, polecatName, sessionName, hookBead) {
		return
	}

	// The patrol_scan tick owns the restart (gt-4k3fj.6); a rig it does not
	// cover gets no automatic restart.
	if d.patrolScanActiveForRig(rigName) {
		d.logger.Printf("Crash of %s/%s left to patrol_scan (restart through the supervisor)", rigName, polecatName)
		return
	}
	d.logger.Printf("Crash of %s/%s not restarted: patrol_scan does not cover rig %s", rigName, polecatName, rigName)
	return
}

// seatHeldOnEscalation reports whether a polecat's own record says it stopped
// on an escalation (agent_state stuck, exit ESCALATED) that is not resolved,
// and the line to say so: such a seat is waiting on a human decision, not
// crashed, and patrol_scan releases it once the escalation closes (gt-4hduq).
//
// Anything else is not held and crash detection goes on as before: another
// exit type, a seat that never escalated, or a record that could not be read.
// The rule is the tick's own (patrolscan.SeatEscalationHold), shared with the
// overrun guard, so the sites cannot disagree about which seat is waiting on a
// decision.
func (d *Daemon) seatHeldOnEscalation(rigName, polecatName, hookBead string) (bool, string) {
	h := &patrolScanHost{d: d}
	rec, err := h.AgentRecord(rigName, polecatName)
	if err != nil {
		return false, ""
	}
	v, err := patrolscan.SeatEscalationHold(rec, rigName, polecatName, hookBead, func() ([]patrolscan.Escalation, error) {
		return h.PolecatEscalations(rigName)
	})
	if err == nil && v.Verdict == patrolscan.EscalationNotStopped {
		return false, ""
	}
	if err != nil {
		// An unreadable read is the tick's Unknown too: nothing is restarted or
		// reported as a crash on a guess.
		return true, "exit ESCALATED and its escalations could not be read: " + err.Error()
	}
	if v.Verdict == patrolscan.EscalationResolved {
		return true, fmt.Sprintf("exit ESCALATED and %s for %s is closed; patrol_scan resumes the seat", v.ID, hookBead)
	}
	return true, v.Detail
}

// recordSessionDeath records a session death and checks for mass death pattern.
func (d *Daemon) recordSessionDeath(sessionName string) {
	d.deathsMu.Lock()
	defer d.deathsMu.Unlock()

	now := time.Now()

	// Add this death
	d.recentDeaths = append(d.recentDeaths, sessionDeath{
		sessionName: sessionName,
		timestamp:   now,
	})

	// Prune deaths outside the window
	cutoff := now.Add(-massDeathWindow)
	var recent []sessionDeath
	for _, death := range d.recentDeaths {
		if death.timestamp.After(cutoff) {
			recent = append(recent, death)
		}
	}
	d.recentDeaths = recent

	// Check for mass death
	if len(d.recentDeaths) >= massDeathThreshold {
		d.emitMassDeathEvent()
	}
}

// emitMassDeathEvent logs a mass death event when multiple sessions die in a short window.
func (d *Daemon) emitMassDeathEvent() {
	// Collect session names
	var sessions []string
	for _, death := range d.recentDeaths {
		sessions = append(sessions, death.sessionName)
	}

	count := len(sessions)
	window := massDeathWindow.String()

	d.logger.Printf("MASS DEATH DETECTED: %d sessions died in %s: %v", count, window, sessions)

	// Emit feed event
	_ = events.LogFeedTo(d.config.TownRoot, events.TypeMassDeath, events.ActorDaemon,
		events.MassDeathPayload(count, window, sessions, ""))

	// Clear the deaths to avoid repeated alerts
	d.recentDeaths = nil
}

// workBeadReader is the slice of the beads client the daemon's work-bead
// reads use.
type workBeadReader interface {
	Show(id string) (*beads.Issue, error)
	List(opts beads.ListOptions) ([]*beads.Issue, error)
}

// workBeadReadTimeout bounds one of the idle reaper's work-bead reads. Those
// reads run on the daemon's per-rig pool worker, so a bd that has hung would
// hold the whole reap tick for the rig open until it returned. At the deadline
// bd is killed and the read fails, which the reaper reads as "unknown, do not
// reap" (gt-vfr9r).
const workBeadReadTimeout = 30 * time.Second

// workBeads returns the client for one work-bead read: the daemon's resolved
// bd run from the town root with exactly env, which pins or routes the read,
// killed after timeout (zero waits).
func (d *Daemon) workBeads(env []string, timeout time.Duration) workBeadReader {
	if d.openWorkBeads != nil {
		return d.openWorkBeads(env, timeout)
	}
	b := beads.NewPlain(d.config.TownRoot, env, beads.WithBin(d.bdPathOrDefault()))
	if timeout > 0 {
		b = b.WithTimeout(timeout)
	}
	return b
}

// workBeadsEnv is the read-only environment for a read of rigName's work
// beads: pinned to the rig's database, or routed from the town root when the
// rig has no directory.
func (d *Daemon) workBeadsEnv(rigName string) []string {
	if rigDir := beads.GetRigDirForName(d.config.TownRoot, rigName); rigDir != "" {
		return bdReadOnlyPinnedEnv(beads.ResolveBeadsDir(rigDir))
	}
	return bdReadOnlyRoutingEnv(d.config.TownRoot)
}

// beadFinished reads a bead and reports whether its work is over for crash
// detection: closed (status "closed"), or submitted for landing (label
// gt:ready-to-land, not closed). On any error (bead not found, bd failure)
// both are false, erring toward crash detection rather than silently
// suppressing alerts. It also returns the bead's last write, zero when the
// read failed or the timestamp does not parse, which is what the spawn grace
// dates the dispatch against (gt-6hby3).
func (d *Daemon) beadFinished(beadID string) (closed, submitted bool, updated time.Time) {
	closed, submitted, updated, _ = d.beadFinishedLabels(beadID)
	return closed, submitted, updated
}

// beadFinishedLabels is beadFinished plus the bead's labels, from the same
// read, for a caller that also needs to know what kind of bead it is. The
// labels are nil when the read failed.
func (d *Daemon) beadFinishedLabels(beadID string) (closed, submitted bool, updated time.Time, labels []string) {
	st, err := d.workBeadState(beadID)
	if err != nil {
		return false, false, time.Time{}, nil
	}
	return st.closed, st.submitted, st.updated, st.labels
}

// workBeadState is what one read of a work bead says about it: the crash
// detectors' finished answer (beadFinished), its labels, and when it was last
// submitted for landing. A caller that must not act on a bead it could not read
// takes the error instead of the zero value.
type workBeadState struct {
	closed, submitted bool
	updated           time.Time
	labels            []string
	// submittedAt is the time on the bead's last READY TO LAND block, zero when
	// it carries none. It is the end of the run that made the submission, which
	// the overrun guard dates a rework from (gt-chd44).
	submittedAt time.Time
	// escalatedAt is the time on the bead's last ESCALATED RUN END block, zero
	// when it carries none. gt done writes it when a seat exits ESCALATED, the
	// exit that submits nothing for a lost done event to be repaired from; the
	// overrun guard dates the next dispatch from it (gt-ntvac).
	escalatedAt time.Time
}

// workBeadState reads beadID once through the town's routing environment.
func (d *Daemon) workBeadState(beadID string) (workBeadState, error) {
	issue, err := d.workBeads(bdReadOnlyRoutingEnv(d.config.TownRoot), 0).Show(beadID)
	if err != nil {
		return workBeadState{}, err
	}
	var st workBeadState
	st.updated, _ = time.Parse(time.RFC3339, issue.UpdatedAt)
	st.labels = issue.Labels
	st.submittedAt = land.ReadyBlockTime(issue.Notes)
	st.escalatedAt = land.EscalatedEndTime(issue.Notes)
	if issue.Status == "closed" {
		st.closed = true
		return st, nil
	}
	st.submitted = slices.Contains(issue.Labels, land.LabelReadyToLand)
	return st, nil
}

// workBeadStillSubmitted reports whether the work bead a submitted record names is
// still submitted for landing (gt:ready-to-land, not terminal), and whether
// that could be answered at all. A bead bd says does not exist is an answer —
// it cannot be waiting to land — but an empty ID or a failed read is not:
// known=false, which every caller must read as "leave the seat alone". The
// record is the wait, and a read that failed is no evidence it ended.
func (d *Daemon) workBeadStillSubmitted(rigName, beadID string) (still, known bool) {
	if beadID == "" {
		return false, false
	}
	issue, err := d.workBeads(d.workBeadsEnv(rigName), 0).Show(beadID)
	if errors.Is(err, beads.ErrNotFound) {
		return false, true
	}
	if err != nil {
		return false, false
	}
	return polecat.IsSubmittedWork(issue), true
}

// assignedWork lists assignee's work beads in status from rigName's database,
// under the reaper's read budget so a hung bd cannot hold the rig pool worker.
func (d *Daemon) assignedWork(rigName, assignee, status string) ([]*beads.Issue, error) {
	return d.workBeads(d.workBeadsEnv(rigName), workBeadReadTimeout).List(beads.ListOptions{Assignee: assignee, Status: status, Priority: -1})
}

// hasAssignedOpenWork checks if any work bead is assigned to the given polecat
// with a non-terminal status (hooked, in_progress, or open). This is the
// authoritative source of polecat work — the sling code sets status=hooked +
// assignee on the work bead and does not maintain the agent bead's hook_bead
// field. Without this fallback, the idle reaper kills working polecats whose
// agent bead hook_bead is stale.
//
// A query that fails and finds nothing is an error, not "no work": the failed
// status may be the one holding the work, so a caller must read the error as
// unknown and not reap (gt-vfr9r). assignedActiveWorkBead answers by the same
// rule. A bead found by any query is work, whatever else failed.
func (d *Daemon) hasAssignedOpenWork(rigName, assignee string) (bool, error) {
	var lastErr error
	for _, status := range []string{"hooked", "in_progress", "open"} {
		issues, err := d.assignedWork(rigName, assignee, status)
		if err != nil {
			lastErr = fmt.Errorf("bd list --status=%s: %w", status, err)
			continue
		}
		if len(issues) > 0 {
			return true, nil
		}
	}
	return false, lastErr
}

// assignedActiveWorkBead returns the ID of a work bead assigned to the
// polecat with status hooked or in_progress, read from the rig's database the
// way hasAssignedOpenWork does, or "" when there is none. A bead found by any
// query is returned; otherwise any failed query makes the answer unknown (an
// error), since the failed status may be the one holding the work. Callers
// that need the bead's own record read it back by ID (beadFinished), which is
// where its last write comes from.
func (d *Daemon) assignedActiveWorkBead(rigName, assignee string) (string, error) {
	ids, err := d.assignedActiveWorkBeads(rigName, assignee, 1)
	if len(ids) > 0 {
		return ids[0], nil
	}
	return "", err
}

// assignedActiveWorkBeads lists the IDs of the work beads assigned to the
// polecat with status hooked or in_progress, hooked first, and stops querying
// once limit are found. The error is the last failed query's: a caller that
// needs every assignment reads it as unknown, since the failed status may be
// the one holding the rest.
func (d *Daemon) assignedActiveWorkBeads(rigName, assignee string, limit int) ([]string, error) {
	var ids []string
	var lastErr error
	for _, status := range []string{"hooked", "in_progress"} {
		issues, err := d.assignedWork(rigName, assignee, status)
		if err != nil {
			lastErr = fmt.Errorf("bd list --status=%s: %w", status, err)
			continue
		}
		for _, issue := range issues {
			if issue != nil && issue.ID != "" && !slices.Contains(ids, issue.ID) {
				ids = append(ids, issue.ID)
			}
		}
		if len(ids) >= limit {
			break
		}
	}
	return ids, lastErr
}

// polecatSpawnGrace is how long after its work bead was hooked a polecat
// whose agent record still says spawning is taken to be starting up rather
// than crashed.
const polecatSpawnGrace = 5 * time.Minute

// polecatDoneCloseGrace is how long after its own `done` event a seat over a
// bead that has not closed is read as a finished turn rather than a crash: the
// window the bead's close has to arrive in (gt-0p9pv).
const polecatDoneCloseGrace = 5 * time.Minute

// seatLastDoneAge returns how long ago the seat's own most recent event was,
// when that event is a `done` naming hookBead. The event log is a best-effort
// record, so a log that cannot be read, a seat with no events, and a newer
// event of the seat's all answer false: none of them shows a finished turn.
func (d *Daemon) seatLastDoneAge(rigName, polecatName, hookBead string, now time.Time) (time.Duration, bool) {
	evs, err := events.Read(d.config.TownRoot)
	if err != nil {
		// The events read so far are still used: a partial log dates a turn
		// that a missing one cannot.
		d.logger.Printf("crash detection: reading the event log for %s/%s: %v", rigName, polecatName, err)
	}
	seat := rigName + "/polecats/" + polecatName
	var last events.Event
	var lastAt time.Time
	for _, ev := range evs {
		if ev.Actor != seat {
			continue
		}
		ts, err := time.Parse(time.RFC3339, ev.Timestamp)
		if err != nil {
			continue
		}
		if ts.After(lastAt) {
			last, lastAt = ev, ts
		}
	}
	if lastAt.IsZero() || last.Type != events.TypeDone {
		return 0, false
	}
	bead, _ := last.Payload["bead"].(string)
	if bead != hookBead {
		return 0, false
	}
	// An event dated ahead of now is a clock skew, not an age; reading it as 0
	// keeps the seat inside the grace rather than past it.
	return max(now.Sub(lastAt), 0), true
}

// polecatAgentRecord reads a seat's agent bead, and reports whether that could
// be read at all: false for a seat with no bead and for a failed read, either
// of which proves no dispatch. It reads through the patrol scan's own reader,
// so the crash detector and the tick that owns the restart ask the same
// question of the same record (gt-6hby3).
func (d *Daemon) polecatAgentRecord(rigName, polecatName string) (patrolscan.AgentRecord, bool) {
	rec, err := (&patrolScanHost{d: d}).AgentRecord(rigName, polecatName)
	if err != nil {
		return patrolscan.AgentRecord{}, false
	}
	return rec, true
}

// reapIdlePolecats kills polecat tmux sessions that have been idle too long.
// The persistent polecat model (gt-4ac) keeps sessions alive after gt done for reuse,
// but idle sessions consume API slots (Claude Code process stays alive at 0% CPU).
// This reaper checks heartbeat state and kills sessions idle longer than the threshold.
func (d *Daemon) reapIdlePolecats() {
	opCfg := d.loadOperationalConfig().GetDaemonConfig()
	idleTimeout := opCfg.PolecatIdleSessionTimeoutD()

	d.rigPool.runPerRig(d.ctx, d.getKnownRigs(), func(ctx context.Context, rigName string) error {
		d.reapRigIdlePolecats(rigName, idleTimeout)
		return nil
	})
}

// reapRigIdlePolecats checks all polecats in a rig and kills idle sessions.
func (d *Daemon) reapRigIdlePolecats(rigName string, timeout time.Duration) {
	polecatsDir := filepath.Join(d.config.TownRoot, rigName, "polecats")
	polecats, err := listPolecatWorktrees(polecatsDir)
	if err != nil {
		return // No polecats directory
	}

	for _, polecatName := range polecats {
		d.reapIdlePolecat(rigName, polecatName, timeout)
	}
}

// reapIdlePolecat checks a single polecat and kills it if idle too long.
// A polecat is considered idle if:
//   - Heartbeat state is "exiting" or "idle" and timestamp exceeds threshold, OR
//   - Heartbeat state is "working" but timestamp is stale AND the polecat has no
//     hooked work (agent_state=idle in beads). This catches polecats that completed
//     gt done — persistentPreRun resets heartbeat to "working" on every gt sub-command,
//     so after gt done finishes the heartbeat shows "working" with a stale timestamp.
//
// Unfinished assigned work suspends the reap in every state. A heartbeat cannot
// separate a finished polecat from one that is deliberately waiting, so the reap
// reads the work bead (gt-7lwft). A work read that fails suspends it too: an
// unanswerable read is unknown, and killing on unknown strands live work
// (gt-vfr9r).
func (d *Daemon) reapIdlePolecat(rigName, polecatName string, timeout time.Duration) {
	sessionName := session.PolecatSessionName(d.prefixRegistry().PrefixForRig(rigName), polecatName)

	// Only check sessions that are actually alive
	alive, err := d.tmux.HasSession(sessionName)
	if err != nil || !alive {
		return
	}

	// Never reap a session younger than the idle threshold, regardless of what
	// the heartbeat file says. A reused polecat name can inherit a heartbeat
	// file written by a PREVIOUS incarnation (stale timestamp, state=exiting)
	// before the new session gets a chance to write its own heartbeat — see
	// gt-5mkr. Session age, taken straight from tmux, is authoritative for
	// "how long has THIS incarnation existed" in a way the heartbeat file
	// is not.
	if created, err := d.tmux.GetSessionCreatedTime(sessionName); err == nil {
		if time.Since(created) < timeout {
			return
		}
	}

	// Read heartbeat to check state and idle duration
	hb := polecat.ReadSessionHeartbeat(d.config.TownRoot, sessionName)
	if hb == nil {
		return // No heartbeat file — can't determine state
	}

	staleDuration := time.Since(hb.Timestamp)
	if staleDuration < timeout {
		return // Heartbeat is fresh — polecat is active
	}

	state := hb.EffectiveState()

	// Explicitly idle or exiting — reapable only with no work left to strand.
	// gt done writes state="exiting" at the top of its flow and a run that
	// exits 15 on a red local gate (or 10/11/14 on a failed push or rebase)
	// never writes anything else on the way out, so "exiting" covers both the
	// polecat that submitted and the one sitting on committed, unpushed work
	// waiting for the gate to go green (gt-7lwft). The work bead is the
	// discriminator the rest of the town already applies to this question:
	// patrol scan will not retire a seat that holds work, and the "working"
	// branch below has always stopped here. The trade is that a session wedged
	// inside gt done with work on its hook waits for the crash path instead.
	if state == polecat.HeartbeatIdle || state == polecat.HeartbeatExiting {
		assignee := fmt.Sprintf("%s/polecats/%s", rigName, polecatName)
		hasWork, err := d.hasAssignedOpenWork(rigName, assignee)
		if err != nil {
			d.logger.Printf("Not reaping %s/%s: cannot read assigned work (idle %v): %v",
				rigName, polecatName, staleDuration.Truncate(time.Second), err)
			return
		}
		if hasWork {
			d.logger.Printf("Not reaping %s/%s: %s heartbeat but still holds assigned work (idle %v)",
				rigName, polecatName, state, staleDuration.Truncate(time.Second))
			return
		}
		d.killIdlePolecat(rigName, polecatName, sessionName, staleDuration, timeout, string(state))
		return
	}

	// Heartbeat says "working" but is stale. persistentPreRun resets it to
	// "working" on every gt sub-command, so a polecat that finished gt done
	// can look like this. It is idle only if no work bead is assigned to it
	// (the authoritative work record; agent beads are display mirrors and are
	// not read, gt-4k3fj.1) and its agent process is confirmed gone (a failed
	// gt sling rollback can clear the hook while the agent is still working,
	// GH#3342).
	if state == polecat.HeartbeatWorking {
		assignee := fmt.Sprintf("%s/polecats/%s", rigName, polecatName)
		hasWork, err := d.hasAssignedOpenWork(rigName, assignee)
		if err != nil {
			d.logger.Printf("Not reaping %s/%s: cannot read assigned work (idle %v): %v",
				rigName, polecatName, staleDuration.Truncate(time.Second), err)
			return
		}
		if hasWork {
			return
		}
		seat := supervisor.SeatIn(d.prefixRegistry(), rigName, constants.RolePolecat, polecatName)
		res := d.assessSeat(seat, liveness.Input{Session: sessionName})
		switch res.Verdict {
		case liveness.Unknown:
			// Never acted on (gt-fcxe9.1).
			d.logger.Printf("Not reaping %s/%s: agent liveness unknown (%v)", rigName, polecatName, res.Err)
			return
		case liveness.Dead:
			d.killIdlePolecat(rigName, polecatName, sessionName, staleDuration, timeout, "working-no-hook")
		}
	}
}

// killIdlePolecat terminates an idle polecat session through the supervisor,
// which refuses it for a paused or e-stopped seat (G1-07, G1-08), and cleans
// up after it.
func (d *Daemon) killIdlePolecat(rigName, polecatName, sessionName string, idleDuration, timeout time.Duration, reason string) {
	seat := supervisor.SeatIn(d.prefixRegistry(), rigName, constants.RolePolecat, polecatName)
	why := fmt.Sprintf("idle-reap: %s, idle %v (threshold %v)", reason, idleDuration.Truncate(time.Second), timeout)
	if err := d.sup().Kill(seat, why, "daemon/idle-reaper"); err != nil {
		d.logRefusal(fmt.Sprintf("Not reaping idle polecat %s/%s", rigName, polecatName), err)
		return
	}
	d.logger.Printf("Reaping idle polecat %s/%s (state=%s, idle %v, threshold %v)",
		rigName, polecatName, reason, idleDuration.Truncate(time.Second), timeout)

	// Clean up heartbeat file
	polecat.RemoveSessionHeartbeat(d.config.TownRoot, sessionName)

	d.logger.Printf("Reaped idle polecat %s/%s — session killed, API slot freed", rigName, polecatName)

	// Emit feed event so the activity feed shows the reap
	_ = events.LogFeedTo(d.config.TownRoot, events.TypeSessionDeath, fmt.Sprintf("%s/%s", rigName, polecatName),
		events.SessionDeathPayload(sessionName, fmt.Sprintf("%s/polecats/%s", rigName, polecatName), why, events.CallerDaemon))
}

// cleanupOrphanedProcesses kills orphaned claude subagent processes.
// These are Task tool subagents that didn't clean up after completion.
// Detection uses TTY column: processes with TTY "?" have no controlling terminal.
// This is a safety net fallback - Deacon patrol also runs this more frequently.
func (d *Daemon) cleanupOrphanedProcesses() {
	results, err := util.CleanupOrphanedClaudeProcesses()
	if err != nil {
		// No tmux server is the sweep refusing to signal, not a failure (gt-r2kvf).
		if errors.Is(err, util.ErrTmuxNoServer) {
			return
		}
		d.logger.Printf("Warning: orphan process cleanup failed: %v", err)
		return
	}

	if len(results) > 0 {
		d.logger.Printf("Orphan cleanup: processed %d process(es)", len(results))
		for _, r := range results {
			// ppid makes the kill attributable: ppid 0/1 is a genuine orphan
			// reparented to launchd/init, anything else means the parent died
			// between the scan and the signal (gt-h1tq).
			if r.Signal == "UNKILLABLE" {
				d.logger.Printf("  WARNING: PID %d (%s) ppid=%d survived SIGKILL", r.Process.PID, r.Process.Cmd, r.Process.PPID)
			} else {
				d.logger.Printf("  Sent %s to PID %d (%s) ppid=%d", r.Signal, r.Process.PID, r.Process.Cmd, r.Process.PPID)
			}
		}
	}
}

// dispatchQueuedWork dispatches scheduled beads through internal/schedulerrun,
// the same code `gt scheduler run` runs, in this process (gt-638go.9). The
// deps it needs live in package cmd and arrive through SetSchedulerDeps.
//
// Timeout safety: if the timeout fires mid-dispatch, a bead may be left with
// metadata written but label not yet swapped (or vice versa). The dispatch flock
// is released on process death, and the sling path's label swap retry logic
// prevents double-dispatch on the next cycle. The batch_size config (default: 1)
// limits how many beads are in-flight per heartbeat, reducing the timeout window.
func (d *Daemon) dispatchQueuedWork() {
	// Scheduled dispatch slings queued beads (executeSling); the operator's
	// town-wide hold parks it like every other automatic dispatcher
	// (gt-ifijm). ESTOP holds this heartbeat step (heartbeatSteps); the
	// hold file does not, so it is checked here.
	reason := dispatch.OperatorHold(d.config.TownRoot)
	if d.queuedWorkHold.Changed(reason) {
		if reason != "" {
			d.logger.Printf("Deferring scheduler dispatch: %s", reason)
		} else {
			d.logger.Printf("Resuming scheduler dispatch: operator dispatch hold lifted (%s)", d.autoDispatchers())
		}
	}
	if reason != "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), schedulerDispatchTimeout)
	defer cancel()
	d.dispatchScheduledWork(ctx)
}

// autoDispatchers names the automatic dispatchers the operator hold parks and
// whether each is on, for the hold-lifted line: an operator reading it learns
// what came back without a second lookup (gt-xiw7o). The spec dispatcher is
// the only one (gt-gzhin.6).
func (d *Daemon) autoDispatchers() string {
	return fmt.Sprintf("spec_dispatch %s", onOff(d.isPatrolActive("spec_dispatch")))
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}
