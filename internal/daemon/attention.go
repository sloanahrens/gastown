package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/bdgateway"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/formula"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landworker"
	"github.com/steveyegge/gastown/internal/manifestdata"
	"github.com/steveyegge/gastown/internal/metrics"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/slot"
	"github.com/steveyegge/gastown/internal/supervisor"
	"github.com/steveyegge/gastown/internal/tiersweep"
	"github.com/steveyegge/gastown/internal/townhealth"
	"github.com/steveyegge/gastown/internal/update"
)

// The attention queue's thresholds (gt-vsct7.2). They are compiled in, not
// config keys: the queue's job is to raise the conditions a human would have
// written a threshold for, and a threshold an operator has to set is one more
// thing that is wrong on the day it matters.
const (
	// attentionSlotHeld is how long a container-build slot may stay held
	// before it is an item. A suite holds it for a few minutes; 25 minutes of
	// hold means the suite is wedged or its holder died without releasing.
	attentionSlotHeld = 25 * time.Minute
	// attentionBDSlow is how slow one bd read may be before the town's bead
	// reads are an item.
	attentionBDSlow = 5 * time.Second
	// attentionRejectedTwice is the rejection count at which a bead is an
	// item. One refusal is the landing loop working; two is the loop failing
	// on the same bead.
	attentionRejectedTwice = 2
	// attentionBeadTimeout bounds one bead read inside a collector. It is the
	// daemon's own read bound, deliberately shorter than townHealthTimeout:
	// a read that will not answer is a collector failure this tick.
	attentionBeadTimeout = 30 * time.Second
	// attentionTimeout bounds one attention tick's collectors.
	attentionTimeout = 2 * time.Minute
	// attentionAuditShareDivisor splits that budget: the resolved-FAIL audit
	// runs before the collectors, under the tick's context, so an audit whose
	// bd reads stall would otherwise spend the whole budget and leave the
	// collectors an expired context and the queue a tick stale. It gets one
	// part and the collectors the rest.
	attentionAuditShareDivisor = 4
	// attentionRefusalWindow is how long a gt done refusal stays an item. A
	// refusal older than this has either been acted on or outlived its
	// branch; keeping it forever would turn the queue into a history file.
	attentionRefusalWindow = 48 * time.Hour
	// attentionMainUnknownRuns is how many consecutive post-landing runs must
	// judge a rig's main UNKNOWN before it is an item. One UNKNOWN is a rerun
	// that could not run; three in a row is main going unjudged (gt-8ceklp).
	attentionMainUnknownRuns = 3
)

// The landing-pipeline thresholds (gt-vsct7.3), compiled in like the queue's
// others.
const (
	// attentionPolecatStall is how long a running seat's progress evidence may
	// be unchanged before it is an item. It is deliberately shorter than
	// liveness.DefaultStallAfter (30m), which gates restarts: this item asks a
	// human to look, it does not kill anything (gt-vsct7.3).
	attentionPolecatStall = 10 * time.Minute
	// attentionDirectPushHold is how long a direct-push item holds after the
	// tip was first observed. An unacked push is forgotten after a day rather
	// than holding for good.
	attentionDirectPushHold = 24 * time.Hour
	// attentionLandingRecords is how many of a rig's most recent landing
	// records the direct-push collector searches for the tip it saw. The tip
	// moved recently by definition, so its record is at the end of the file.
	attentionLandingRecords = 50
	// attentionRiskPathWindow is how long a landing that touched a risk path
	// stays an item. A human is asked to look; a week is long enough to act
	// and short enough that the queue does not become a history file
	// (gt-vsct7.4).
	attentionRiskPathWindow = 7 * 24 * time.Hour
	// attentionSeatFinishedLinger is how long a seat whose record says done
	// and whose last work bead reads closed may stand in the walk before it is
	// an item. The landing hook ends a landed seat at once, so half an hour is
	// past every normal end (gt-klpqb3).
	attentionSeatFinishedLinger = 30 * time.Minute
)

// landingState is one rig's landing state as the collectors read it
// (gt-vsct7.3): the bead a landing is on, when it started, and the stage it
// is running. The zero value is "no bead in flight".
type landingState struct {
	// bead is the bead the rig's landing pass is landing; "" between beads and
	// when no pass is running.
	bead string
	// since is when bead became the in-flight landing.
	since time.Time
	// stage is the landing stage the pass is running, by the land.Stage*
	// names; "" before the gate reports its stage (gt-84gcp).
	stage string
	// stageSince is when stage started. The landing-stuck alarm judges a
	// reported stage by its own clock, not the bead's, so a long but healthy
	// gate does not make the review that follows it look wedged.
	stageSince time.Time
}

// landingStates is the daemon's per-rig landing state. The landing worker
// writes its own rig's entry on its own goroutine and the attention tick reads
// every entry on the heartbeat goroutine, so this map is the one
// synchronization point between them. The zero value is ready to use.
type landingStates struct {
	m sync.Map
}

// get returns rig's state, or the zero value when nothing has been recorded.
func (l *landingStates) get(rig string) landingState {
	v, ok := l.m.Load(rig)
	if !ok {
		return landingState{}
	}
	p, _ := v.(landingState)
	return p
}

func (l *landingStates) put(rig string, p landingState) { l.m.Store(rig, p) }

// beginPass marks a landing pass as running with no bead in flight yet.
func (l *landingStates) beginPass(rig string) {
	p := l.get(rig)
	p.bead, p.since, p.stage, p.stageSince = "", time.Time{}, "", time.Time{}
	l.put(rig, p)
}

// setBead records a bead entering (id != "") or leaving (id == "") the
// in-flight landing. A bead entering flight has no stage yet; the landing
// reports one when it reaches the gate.
func (l *landingStates) setBead(rig, id string, now time.Time) {
	p := l.get(rig)
	p.bead, p.since, p.stage, p.stageSince = id, time.Time{}, "", time.Time{}
	if id != "" {
		p.since = now
	}
	l.put(rig, p)
}

// setStage records the stage the in-flight landing has reached. The landing
// loop's own goroutine calls it, so the bead in flight is the one reporting.
func (l *landingStates) setStage(rig, stage string, now time.Time) {
	p := l.get(rig)
	p.stage, p.stageSince = stage, now
	l.put(rig, p)
}

// endPass records the end of a landing pass.
func (l *landingStates) endPass(rig string) {
	p := l.get(rig)
	p.bead, p.since, p.stage, p.stageSince = "", time.Time{}, "", time.Time{}
	l.put(rig, p)
}

// each calls fn with every rig in flight, in no order.
func (l *landingStates) each(fn func(rig, bead string)) {
	l.m.Range(func(k, v any) bool {
		p, _ := v.(landingState)
		if p.bead != "" {
			fn(k.(string), p.bead)
		}
		return true
	})
}

// attentionCache is what the daemon carries between attention ticks: the
// state it wrote last, so an item keeps its first_seen and a failed collector
// can keep its kind's items, and the rejection-note cache.
//
// It is read and written only on the heartbeat goroutine.
type attentionCache struct {
	state         attention.State
	reworkNotes   map[string]reworkNote
	diskWarnBeats int
	// forgejoProbeFails is how many consecutive ticks the town's Forgejo has
	// not answered its health endpoint.
	forgejoProbeFails int
	// repeatedAt is when each repeating item (attention.Repeats) was last
	// said. It is memory only: after a restart an item's clock starts again.
	repeatedAt map[string]time.Time
	// backlogSamples is the review-backlog rule's one-hour count history.
	backlogSamples []backlogSample
	// riskSkipped is the work beads the risk-path collector skipped last tick
	// because their read failed, so a bead still failing is not logged again.
	riskSkipped map[string]bool
	// auditNext is the rig index the resolved-FAIL audit begins at on the next
	// tick: the rig after the last one the previous pass finished.
	auditNext int
	// escalationLogs is the condition each escalation was last logged for, so
	// an unchanged refusal or failed read is said once, not every tick.
	escalationLogs map[string]string
}

// reworkNote is one rework bead's rejection digest, keyed by the updated_at the
// notes were read at so a collector re-reads only a bead that changed since.
type reworkNote struct {
	updatedAt string
	// count is every rejection block, whatever its kind: the loop's count.
	count int
	// review is the om review rejections among them, and finding the one-line
	// title of the first major (else critical) finding on the latest one.
	review  int
	finding string
}

// attentionCollector is one source of items: the kind it reports, and the
// read that returns every item of that kind holding now.
//
// A collector that returns an error contributes nothing this tick and keeps
// the previous items it raised (see collectAttention); a collector that
// returns no items clears them.
type attentionCollector struct {
	kind    attention.Kind
	collect func(ctx context.Context) ([]attention.Item, error)
	// owns picks the previous items a failed collect keeps, for a kind two
	// collectors raise. Nil means every item of kind.
	owns func(attention.Item) bool
}

// attentionSources are the outside reads the collectors make. A nil func is
// the production read; tests replace the ones that reach outside the town.
type attentionSources struct {
	d *Daemon
	// now is this tick's time, the age every collector judges against.
	now time.Time
	// report is this tick's town-health report (the daemon's lastTownHealth),
	// the bd-slow collector's second trigger.
	report *townhealth.Report

	landingRigs func() []string
	redMain     func(ctx context.Context, rig string) ([]*beads.Issue, error)
	escalations func(ctx context.Context) ([]*beads.Issue, error)
	rework      func(ctx context.Context, rig string) ([]*beads.Issue, error)
	submitted   func(ctx context.Context, rig string) ([]*beads.Issue, error)
	reworkNote  func(ctx context.Context, rig, id string) (string, error)
	// holdRigs is the rigs the hold-stale collector reads; holdBeads lists one
	// hold label's beads in a rig; holdBead shows one bead, for its dependencies.
	holdRigs  func() []string
	holdBeads func(ctx context.Context, rig, label string) ([]*beads.Issue, error)
	holdBead  func(ctx context.Context, rig, id string) (*beads.Issue, error)
	slots     func() (slot.Report, error)
	pidAlive  func(pid int) bool
	bdLatency func(ctx context.Context) (time.Duration, error)
	// escalationBead reads the work bead an escalation record names in its
	// related_bead field: the owner the item names comes from it.
	escalationBead func(ctx context.Context, id string) (*beads.Issue, error)
	// outboxUnfiled is the outbox poll's failure counts for the
	// outbox-unfiled collector; nil raises nothing (gt-zulw5c).
	outboxUnfiled func() []attention.OutboxUnfiled
	// outboxApplyFailed is the seats whose ended-seat outbox apply failed for
	// the outbox-apply-failed collector; nil raises nothing (gt-eduqxx).
	outboxApplyFailed func() []attention.OutboxApplyFailed
	// notifyContacts is the escalation settings' contact check for the
	// notify-email-unconfigured collector; nil raises nothing (gt-iw8i0d).
	notifyContacts func() attention.NotifyContacts

	// envShadowed is the daemon.env keys the container's environment shadowed
	// at start (applyDaemonEnv), which the config.env_shadowed collector names.
	envShadowed []string

	// patrolFailure is the reload failure in force, which the
	// config.parse_failed collector names (patrol_reload.go, gt-6frjqf).
	patrolFailure *patrolLoadFailure

	// imagePins is the image_pins patrol's last tick (image_pins_patrol.go):
	// nil while the patrol is off, so its items clear rather than outliving
	// the setting that asked for them (gt-01lcq2).
	imagePins func() ([]attention.Item, error)

	// jobList lists the maintenance jobs for the job-overdue collector: nil
	// until the daemon's start code has set JobListSource (job_overdue_attention.go).
	jobList func(now time.Time) ([]JobReading, error)
	// patrolOff reports whether the daemon holds a patrol off, naming the same
	// setting patrolOffReason reads. The job-overdue collector skips a job it
	// reports off, so a switched-off maintenance job never reads as overdue
	// (gt-9r7i8p).
	patrolOff func(name string) bool

	// imagePinLayers is the image_pin_layers run's dead-layer record
	// (image_pin_layers.go): nil while the patrol is off, so its items clear.
	imagePinLayers func() ([]attention.Item, error)

	// refusals is gt done's refusal ledger; refusalBead reads one refused
	// bead in its own rig.
	refusals    func() ([]attention.Refusal, error)
	refusalBead func(ctx context.Context, rig, id string) (*beads.Issue, error)
	// gatewayStats reads the bd gateway's counters for the refusals collector;
	// nil when no gateway is configured, so the collector raises nothing.
	// refusalWindow is the window it grows from (gt-xu8fkg).
	gatewayStats  func(ctx context.Context) (bdgateway.GatewayStats, error)
	refusalWindow *RefusalWindow
	// gatewayCap is the cap collector the bd_gateway.cap_hit read runs; nil
	// leaves that read a no-op, as a daemon with no gateway configured has it.
	gatewayCap *gatewayCapCollector
	// gatewayUnreachable is the bd_gateway.unreachable collector; nil leaves
	// that read a no-op, as a daemon with no gateway configured has it.
	gatewayUnreachable *gatewayUnreachableCollector
	// workspacePush is the bd_gateway.workspace_push collector; nil leaves that
	// read a no-op, as a daemon with no gateway configured has it (gt-jpu1s0).
	workspacePush *workspacePushCollector
	// staleWrapper is the stale-wrapper collector the stale-wrapper read runs;
	// the pod's daemon builds it, and a host daemon leaves it nil because the
	// wrapper revision file exists only under the pod's town root (gt-xz1bwr).
	staleWrapper *staleWrapperCollector
	// landingState reads the rig's in-flight landing, the landing-stuck
	// collector's subject.
	landingState func(rig string) landingState
	// readyToLand reads the rig's actionable gt:ready-to-land beads and
	// reports the oldest submission among them, the age queue-stuck judges.
	readyToLand func(ctx context.Context, rig string) (readyQueue, error)
	// tierSweep reads one rig's tier-sweep record (tier_sweep.go), and
	// tierSweepRigs is the rig set the sweep covers — none when the patrol is
	// off. tierSweepInFlight reads one rig's in-flight mark, which the
	// job-overdue collector judges so a running cycle is not read as overdue
	// (gt-yqd94y); nil there skips nothing.
	tierSweep         func(rig string) (tierSweepState, error)
	tierSweepRigs     func() []string
	tierSweepInFlight func(rig string) (tierSweepInFlightMark, error)
	// seats lists the town's seats: the same walk townhealth judges, which has
	// already dropped every seat whose sample is missing or stale.
	seats func() ([]townhealth.Seat, error)
	// seatWork reports whether the seat holds assigned open work.
	seatWork func(rig, name string) (bool, error)
	// seatEndRecord reports whether a SEAT-END comment naming the seat now
	// stands on bead: the seat-end-no-record collector's clearing check. nil is
	// the patrol host's own read (patrolScanHost.seatEndRecord, gt-oa16rk).
	seatEndRecord func(rig, name, bead string) (bool, error)
	// gateRunning reports whether the seat is inside its own gate now: a gate
	// suite running under its pane, or a slot of the town's container-gate
	// pool. A seat inside its gate is doing what its bead told it to do, so
	// its quiet is not a stall (gt-nh2dgf). The default is the overrun guard's
	// own read (overrun_guard_gate.go), adapted by attentionGateRunning. nil
	// is no exemption; an error means the gate state could not be read, and
	// the item is raised.
	gateRunning func(rig, name string) (bool, error)
	// gateExemptFor is how long a seat inside its gate is exempt from the
	// stall item: the gate time one sling may bank (overrunGateAllowance), the
	// same ceiling the overrun guard applies. A gate that has not returned
	// past it is a stuck seat, so the exemption ends there and the quiet is an
	// item again; a gate_allowance of "0" banks no gate time, so it exempts
	// nothing (gt-mcvyw0).
	gateExemptFor time.Duration
	// remoteTip reads the rig's landing target from origin with git ls-remote.
	// It never fetches: the rig repo is the landing worker's and
	// <town>/gastown/mayor/rig is install-gt's, so a fetch here would race them.
	remoteTip func(rig string) (string, error)
	// landedCommit reports whether the rig's landings file records sha.
	landedCommit func(rig, sha string) (bool, error)
	// commitInfo describes a commit in the rig repo: its author and subject.
	// An unreadable commit is empty strings, not an error — a direct push's tip
	// is often not in the local repo yet.
	commitInfo func(rig, sha string) (author, subject string)
	// tips is the direct-push collector's persisted tip state for this tick.
	// Already loaded and written back by writeAttention.
	tips *directPushTips

	// riskLandings reads a rig's landing records in a window; riskIssue reads
	// one work bead — the notes that carry its review lines and the priority its
	// item's severity is judged on. Together they are the risk-path collector's
	// two outside reads (gt-vsct7.4).
	riskLandings func(rig string, since time.Time) ([]land.LandingRecord, error)
	riskIssue    func(ctx context.Context, rig, id string) (*beads.Issue, error)
	// riskIssues reads the work beads ids of one rig in one batched call,
	// keyed by id; nil falls back to riskIssue per id (gt-5req0).
	riskIssues func(ctx context.Context, rig string, ids []string) (map[string]*beads.Issue, error)
	// auditStart is the rig index the resolved-FAIL pass begins at and
	// auditNext the one the next pass begins at, carried by the attention
	// cache.
	auditStart, auditNext int
	// tickIssues is the work beads the resolved-FAIL audit read this tick, keyed
	// rig + NUL + bead id, for the risk-path collector to use instead of reading
	// them again. A bead the audit wrote to is removed from it: its notes changed.
	tickIssues map[string]*beads.Issue
	// findingIssue reads one finding bead — the status and the close reason
	// that resolved it — and riskAppend appends a review line to a work bead's
	// notes: the resolved-FAIL pass's read and its only write
	// (attention_risk_audit.go). A nil func turns the pass off.
	findingIssue func(ctx context.Context, id string) (*beads.Issue, error)
	riskAppend   func(ctx context.Context, rig, id, note string) error
	// riskOpen is how many risk-path items collectRiskPaths observed this tick,
	// and riskCounted whether it got as far as counting: the review-backlog
	// collector, which runs after it, reads both.
	riskOpen    int
	riskCounted bool
	// backlog is the review-backlog rule's limits, from the operational config.
	backlog backlogLimits
	// backlogSamples is the open risk-path count of each tick in the last hour,
	// carried across ticks by the daemon. It is memory only, so after a restart
	// the rise is measured from the first tick. collectReviewBacklog updates it.
	backlogSamples []backlogSample
	// riskSkipped is the work beads collectRiskPaths skipped on the last tick
	// because their read failed, carried across ticks by the daemon.
	riskSkipped map[string]bool
	// escalationLogs is the condition each escalation was last logged for,
	// carried across ticks by the daemon. collectEscalations replaces it with
	// the conditions it saw on this pass.
	escalationLogs map[string]string

	// reworkNotes is the rejection-count cache, carried across ticks by the
	// daemon.
	reworkNotes map[string]reworkNote

	// host is the probes the host collectors read (attention_host.go).
	host hostProbes
	// prev is the state the tick reconciles against, set by attentionTick. A
	// host collector whose probe failed keeps its rules' previous items from
	// it, so an unanswered probe does not clear a real alarm.
	prev attention.State
	// diskWarnBeats is how many consecutive ticks host.disk_warn has held,
	// carried across ticks by the daemon. attentionTick updates it.
	diskWarnBeats int
	// forgejoProbeFails is how many consecutive ticks the town's Forgejo has
	// not answered its health endpoint, carried across ticks by the daemon.
	// collectHostForgejo updates it.
	forgejoProbeFails int

	// clusterDriftEnabled is the cluster_drift patrol's setting
	// (PatrolsConfig.ClusterDriftEnabled). A nil func is a sources value that
	// carries no setting, and the patrol's default is off (gt-b6j1k5).
	clusterDriftEnabled func() bool
	// clusterDriftAnswer is the drift compare's answer through the 15 minute
	// cache. A sources value that carries none raises the unreadable item
	// rather than a clear (gt-b6j1k5, gt-menvlj).
	clusterDriftAnswer func(ctx context.Context) (clusterDriftResult, error)
	// clusterDriftStarting reports whether the daemon is still inside its
	// start delay, when the drift patrol calls no compare and holds its
	// previous items. A nil func waits for nothing (gt-myyr6e).
	clusterDriftStarting func() bool

	// questions is the overseer-question collectors' read of the town
	// database (attention_questions.go).
	questions questionReads
	// overseer is the silent-overseer collector's reads (attention_overseer.go).
	overseer overseerReads
	// dispatchIdle reads the idle-dispatch tracker and dispatchHold the
	// operator hold; both are the idle-dispatcher collector's reads
	// (attention_dispatch_idle.go).
	dispatchIdle func() dispatchIdleStatus
	dispatchHold func() string
	// landingHold is why new landing passes are held, or "" when none is (gt-7zmvjo).
	landingHold func() string
	// updateIdle reports a fresh nothing-due update decision at now (gt-bvr0cq).
	updateIdle func(now time.Time) bool
	// dispatchHeldAt is when the spec dispatcher's ticker last returned on the
	// town hold, zero when never held (gt-87ot1n).
	dispatchHeldAt func() time.Time
	// schedulerStore is the stores the last scheduled-dispatch pass skipped;
	// the record outlives this tick (gt-5jgv7r).
	schedulerStore *schedulerStoreCollector
	// daemonStartedAt is when this daemon started, the zero time when unknown;
	// the spec dispatcher cannot record a run before then (gt-mgdb77).
	daemonStartedAt func() time.Time
	// birdReports is the last bird_reports check's items, or nil when the
	// patrol is off (bird_reports.go).
	birdReports func() []attention.Item
	// cacheTrimNoOp holds the items the cache trim passes raised and have not
	// cleared (cache_trim.go); nil when the trim pass is not wired.
	cacheTrimNoOp func() []attention.Item
	// doltImage is the Dolt image check's held item, or nil when none is held
	// (dolt_version_check.go).
	doltImage func() []attention.Item
	// doltGrants is the Dolt grants check's held item, or nil when none is held
	// (dolt_grants_step.go).
	doltGrants func() []attention.Item
	// pairReady is the pair check's held items, or nil when the check is not
	// wired (pair_ready.go).
	pairReady func() []attention.Item
	// repeatedAt is when each repeating item was last said, carried across
	// ticks by the daemon. attentionTick updates it.
	repeatedAt map[string]time.Time
	// sandboxList is the gateway listing the stale-seat-sandbox collector
	// reads (seat_name_guard.go); nil is the openshell CLI.
	sandboxList seatSandboxList
	// sandboxStatus is the stuck item's gateway Ready reason read; nil is
	// session.GatewaySandboxPhase (seat_name_guard.go).
	sandboxStatus seatSandboxStatus
	// storyPointsDrift reads the story point estimator's drift measure over the
	// newest extract at a tick's time (attention_story_points_drift.go).
	storyPointsDrift func(now time.Time) (metrics.StoryPointsDriftRead, error)
	// storyPointsAdoptions reads the weekly story-points adoptions log
	// (gt-g2dgme); nil raises nothing.
	storyPointsAdoptions func() ([]storyPointsAdoptionLine, error)
	// storyPointsWeeklyFailed reads the record of a weekly run that spent the
	// week on a failure, nil when there is none (attention_story_points_drift.go);
	// nil raises nothing.
	storyPointsWeeklyFailed func() (*storyPointsWeeklyFailure, error)
	// townStateOmitted reads the nightly town-state backup's omitted files; nil raises nothing (gt-hxe7ua).
	townStateOmitted func() ([]attention.TownStateOmittedFile, error)
	// metricsExtract reads the town's daily metrics extract at a tick's time:
	// the newest day directory and its footer's gaps
	// (metrics_extract_attention.go).
	metricsExtract func(now time.Time) (metricsExtractRead, error)
	// seatUnreachable is what the polecat-health pass's tracker raised, which
	// the seat-unreachable collector queues (seat_unreachable_patrol.go,
	// gt-q6hafz).
	seatUnreachable func() []attention.Item
	// formulasStalePlan reads the town's formula sync plan; nil is formula.PlanFormulaSync over d.config.TownRoot (gt-u661sv).
	formulasStalePlan func(townRoot string) (*formula.SyncPlan, error)
	// omConfig reads a landing rig's repo .om.json; nil raises nothing (gt-qhk1ri).
	omConfig func(rig string) ([]byte, error)
}

// writeAttention is the heartbeat step after townhealth (gt-vsct7.2): it runs
// every collector, folds the items holding now into the queue and writes
// state.json. It is a non-lifecycle step, so it runs under the town E-stop
// too: the queue is a report about the town, and an E-stopped town still
// wants one.
func (d *Daemon) writeAttention() {
	d.writeAttentionWith(attentionTimeout, d.attentionSources)
}

// writeAttentionWith is writeAttention over a tick of the given budget and the
// reads sources builds, so a test can drive a stalling read against a short
// budget instead of the real one.
func (d *Daemon) writeAttentionWith(budget time.Duration, sources func(now time.Time) *attentionSources) {
	cache := d.lastAttention
	if cache == nil {
		cache = &attentionCache{}
	}
	// The previous state is carried in memory across ticks and read back from
	// state.json after a daemon restart, so an item keeps its first_seen
	// across both.
	prev := cache.state
	if prev.Updated.IsZero() {
		st, err := attention.ReadState(d.config.TownRoot)
		if err != nil {
			d.logger.Printf("attention: reading state: %v", err)
		} else {
			prev = st
		}
	}
	acks, err := attention.ReadAcks(d.config.TownRoot)
	if err != nil {
		d.logger.Printf("attention: reading acks: %v", err)
	}
	// The tick runs under the daemon context, so a shutdown ends it (gt-zszj0).
	// Run always sets d.ctx; the Background fallback is for a Daemon built
	// without one (tests), whose tick only its own budget ends.
	parent := d.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	now := d.clk().Now()
	src := sources(now)
	if cache.reworkNotes != nil {
		src.reworkNotes = cache.reworkNotes
	}
	src.diskWarnBeats = cache.diskWarnBeats
	src.forgejoProbeFails = cache.forgejoProbeFails
	src.repeatedAt = cache.repeatedAt
	src.backlogSamples = cache.backlogSamples
	src.riskSkipped = cache.riskSkipped
	src.auditStart = cache.auditNext
	src.escalationLogs = cache.escalationLogs
	tips, err := readDirectPushTips(d.config.TownRoot)
	if err != nil {
		d.logger.Printf("attention: reading %s: %v", tipsFileName, err)
	}
	src.tips = &tips
	// The one write of the attention pass runs before the collectors, so a FAIL
	// whose findings closed leaves the queue on this tick. It runs under its
	// own share of the tick's budget: its bd reads are unbounded by the number
	// of landings, and the collectors behind it must still get a live context
	// (gt-0h4i0).
	auditShare := budget / attentionAuditShareDivisor
	auditCtx, auditCancel := context.WithTimeout(ctx, auditShare)
	auditStarted := d.clk().Now()
	d.attention.step.Store("risk audit")
	wrote, err := src.auditResolvedRiskFails(auditCtx)
	d.attention.step.Store("")
	auditTook := d.clk().Since(auditStarted)
	auditOut := auditCtx.Err()
	auditCancel()
	for _, w := range wrote {
		d.logger.Printf("attention: audited resolved risk-path FAIL %s", w)
	}
	switch {
	case ctx.Err() == nil && errors.Is(auditOut, context.DeadlineExceeded):
		// The audit ran out of its own share, not the tick's: the collectors
		// below still have the rest, and the findings it did not reach wait
		// for the next tick.
		d.logger.Printf("attention: auditing resolved risk-path FAILs stopped at its %s share of the tick (%d audited): %v", auditShare, len(wrote), err)
	case err != nil:
		d.logger.Printf("attention: auditing resolved risk-path FAILs: %v", err)
	}
	state := d.attentionTick(ctx, src, prev, acks, now)
	// A tick whose context is done by the time its collectors return reports
	// how much of its budget the audit before them spent, so an overrun names
	// that cost and not only the collectors' (gt-254it3). The line is logged
	// whether the audit wrote its lines or failed.
	if line := attentionAuditLine(ctx.Err(), auditTook); line != "" {
		d.logger.Printf("%s", line)
	}
	d.lastAttention = &attentionCache{state: state, reworkNotes: src.reworkNotes, diskWarnBeats: src.diskWarnBeats, forgejoProbeFails: src.forgejoProbeFails, repeatedAt: src.repeatedAt, backlogSamples: src.backlogSamples, riskSkipped: src.riskSkipped, auditNext: src.auditNext, escalationLogs: src.escalationLogs}
	if len(src.tips.Rigs) == 0 {
		return
	}
	// The observed tips and the raised pushes are written after the tick that
	// read them, so a daemon restart judges the next tip against the one the
	// last tick saw and keeps an unacked push (gt-vsct7.3).
	if err := writeDirectPushTips(d.config.TownRoot, *src.tips, now); err != nil {
		d.logger.Printf("attention: writing %s: %v", tipsFileName, err)
	}
}

// attentionTick runs the collectors, reconciles what they found against prev
// and the acks, and writes the queue — and with it the acks whose items are
// still in the queue. It returns the state the daemon carries into the next
// tick.
//
// The transitions land before the state they were derived from: a state that
// advances without its events loses them, because the next tick reconciles
// against the state it now holds, sees no change, and emits nothing
// (gt-2y4b7). An append that fails therefore hands back prev, and the next
// tick re-derives the same transitions rather than losing them.
func (d *Daemon) attentionTick(ctx context.Context, src *attentionSources, prev attention.State, acks attention.Acks, now time.Time) attention.State {
	src.prev = prev
	collectors, slowest := timeAttentionCollectors(d.stepCollectors(src.collectors()), d.clk())
	observed := collectAttention(ctx, prev, collectors, d.logger.Printf)
	d.attention.step.Store("after the collectors")
	// A tick whose context is done by the time its collectors return names the
	// runs that did start, so a slow tick says which collectors spent the
	// budget and not only what was skipped (gt-y5g5rt). A tick inside its
	// budget logs nothing here: the line reports an overrun, not every tick's
	// timing.
	if ctx.Err() != nil {
		d.logger.Printf("attention: slowest collectors: %s", slowest())
	}
	res := attention.Reconcile(prev, observed, acks, now)
	var beats int
	var promoted []attention.Event
	res.State, beats, promoted = diskWarnPromotion(res.State, src.diskWarnBeats, now)
	res.Events = append(res.Events, promoted...)
	var riskPromoted []attention.Event
	res.State, riskPromoted = attention.RiskPathPromotion(res.State, now)
	res.Events = append(res.Events, riskPromoted...)
	repeatedAt, repeats := attention.Repeats(res.State, res.Events, src.repeatedAt, now)
	res.Events = append(res.Events, repeats...)
	if err := attention.AppendEvents(d.config.TownRoot, res.Events); err != nil {
		d.logger.Printf("attention: appending %s: %v", attention.EventsFileName, err)
		return prev
	}
	// The count and the repeat clocks advance only once their events are
	// durable, so a failed append re-derives the promotion and the repeat on
	// the next tick instead of skipping them.
	src.diskWarnBeats = beats
	src.repeatedAt = repeatedAt
	// The same transitions, once durable, also become the wake alerts the
	// town's dashboard events file keeps, so the EVENTS feed holds them across
	// restarts and while no page is open (gt-n3lyiq). Only a tick whose append
	// landed reaches here: a failed append keeps no alert, as it keeps no event.
	if d.alerter == nil {
		d.alerter = dashboard.NewAlerter(d.clk().Now)
	}
	raised, _ := d.alerter.ObserveAttention(res.Events, acks)
	d.keepEvents(raised)
	// One line per transition, and nothing on a tick with no change: the line
	// is the signal, not a per-beat heartbeat. It says what the append just
	// made durable, so the tick that delivered nothing says nothing here.
	for _, e := range res.Events {
		if e.State == attention.EventCleared {
			d.logger.Printf("attention: %s %s (last read: %s)", attentionWord(e.State), e.Key, e.Text)
			continue
		}
		d.logger.Printf("attention: %s %s %s", attentionWord(e.State), e.Key, e.Text)
	}
	if err := attention.WriteState(d.config.TownRoot, res.State); err != nil {
		d.logger.Printf("attention: writing %s: %v", attention.StateFileName, err)
		// The events are durable, so the cache still advances: handing back
		// prev would re-derive every transition and append each one twice. A
		// restart before the state write lands replays them from the stale
		// state.json, which costs a repeated line rather than a lost event.
		return res.State
	}
	// An ack dies with its item: the reconcile dropped the keys the new state
	// no longer holds, and the survivors are written back here. PruneAcks is
	// handed res.State and not res.Acks, because it re-reads acks.json under
	// the flock and so keeps an ack made while the collectors ran (gt-cuzjj).
	if err := attention.PruneAcks(d.config.TownRoot, res.State); err != nil {
		d.logger.Printf("attention: pruning acks: %v", err)
	}
	return res.State
}

// diskWarnPromotion counts the consecutive ticks host.disk_warn has held in
// state and, on the tick that reaches attention.DiskWarnPromoteBeats, returns
// one more raised line for the item with the operator_action, wake flags a
// warning that does not clear has earned. It fires once per run of ticks: the
// count keeps rising past the threshold and resets when the item clears, so a
// disk that fills again after clearing earns a new promotion.
//
// The count is memory only, so the promotion is also marked on the item
// (PromotedAt, which the state carries and a restart reads back): a daemon
// restarted while the warning persists counts again from zero but does not
// wake a second time. An acked item is left alone, as an ack hides an item
// until it clears. The returned state carries the mark; the input is not
// modified.
func diskWarnPromotion(state attention.State, beats int, now time.Time) (attention.State, int, []attention.Event) {
	it, ok := attention.Find(state, attention.RuleHostDiskWarn)
	if !ok {
		return state, 0, nil
	}
	beats++
	if beats < attention.DiskWarnPromoteBeats || it.PromotedAt != nil || it.AckedAt != nil {
		return state, beats, nil
	}
	items := append([]attention.Item(nil), state.Items...)
	for i := range items {
		if items[i].Key == it.Key {
			promotedAt := now
			items[i].PromotedAt = &promotedAt
		}
	}
	state.Items = items
	return state, beats, []attention.Event{{
		TS:       now,
		Class:    it.Kind,
		Severity: attention.SeverityHigh,
		Text:     fmt.Sprintf("%s (unresolved for %d heartbeats)", it.Summary, beats),
		Key:      it.Key,
		State:    attention.EventNew,
		Rule:     attention.RuleHostDiskWarn,
		Handled:  attention.HandledOperatorAction,
		Wake:     true,
	}}
}

// attentionWord is the transition's word in the daemon log. A cleared line
// labels its text as the last read, so repeated text does not read as a fresh
// failure (gt-t4n5r, gt-vv4v9y).
func attentionWord(s attention.EventState) string {
	if s == attention.EventCleared {
		return "cleared"
	}
	return "raised"
}

// stepCollectors sets the step to each collector's kind while it runs (gt-ri1avy).
func (d *Daemon) stepCollectors(collectors []attentionCollector) []attentionCollector {
	for i := range collectors {
		collect, kind := collectors[i].collect, string(collectors[i].kind)
		collectors[i].collect = func(ctx context.Context) ([]attention.Item, error) {
			d.attention.step.Store(kind)
			defer d.attention.step.Store("")
			return collect(ctx)
		}
	}
	return collectors
}

// collectAttention runs every collector and returns the items holding now. A
// collector that fails contributes no items of its own, and the previous
// tick's items it owns instead: an unanswered query must not clear a real
// alarm (townhealth's UNKNOWN rule, gt-s3rec.1). The failure is logged once,
// in the collector's name. Once the tick's context is done no further collector
// starts: each one not started keeps its previous items the same way, and one
// line names the collector the stop came before (gt-hlo2ac). A passed deadline
// logs the deadline line; a shutdown or other cancel logs the canceled line (gt-n5mohc).
func collectAttention(ctx context.Context, prev attention.State, collectors []attentionCollector, logf func(string, ...any)) []attention.Item {
	var observed []attention.Item
	for i, c := range collectors {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				logf("attention: tick deadline expired before collector %s; skipped %d", c.kind, len(collectors)-i)
			} else {
				logf("attention: tick canceled before collector %s; skipped %d", c.kind, len(collectors)-i)
			}
			for _, skipped := range collectors[i:] {
				observed = append(observed, skipped.kept(prev)...)
			}
			break
		}
		items, err := c.collect(ctx)
		if err != nil {
			logf("attention: collector %s: %v", c.kind, err)
			observed = append(observed, c.kept(prev)...)
			continue
		}
		observed = append(observed, items...)
	}
	return observed
}

// kept is what a failed collector keeps: the previous items it owns, by its
// kind or by the predicate that splits a shared kind.
func (c attentionCollector) kept(prev attention.State) []attention.Item {
	if c.owns == nil {
		return prevOfKind(prev, c.kind)
	}
	var out []attention.Item
	for _, it := range prev.Items {
		if c.owns(it) {
			out = append(out, it)
		}
	}
	return out
}

// prevOfKind is the items of one kind, what a collector whose kind it alone
// raises keeps when it fails.
func prevOfKind(prev attention.State, kind attention.Kind) []attention.Item {
	var out []attention.Item
	for _, it := range prev.Items {
		if it.Kind == kind {
			out = append(out, it)
		}
	}
	return out
}

// overrunStoppedItem and overrunParkedSeatItem split one kind between the two
// overrun collectors by the key each raises, so a failed collector keeps only
// its own items (gt-r6vjf).
func overrunStoppedItem(it attention.Item) bool {
	return it.Kind == attention.KindOverrunStopped && strings.HasPrefix(it.Key, "overrun:")
}

func overrunParkedSeatItem(it attention.Item) bool {
	return it.Kind == attention.KindOverrunStopped && strings.HasPrefix(it.Key, "overrun-parked:")
}

// collectors is the queue's collector set, in the order they run. Each later
// bead (gt-vsct7.4, .5, .6) adds its checks by appending entries here.
func (s *attentionSources) collectors() []attentionCollector {
	return append([]attentionCollector{
		{kind: attention.KindRedMain, collect: s.collectRedMain},
		// Reads the same rig main state the red-main owner writes, for the
		// streak of UNKNOWN runs rather than a red verdict (gt-8ceklp).
		{kind: attention.KindMainUnknown, collect: s.collectMainUnknown},
		{kind: attention.KindEscalation, collect: s.collectEscalations},
		{kind: attention.KindOutboxUnfiled, collect: s.collectOutboxUnfiled},
		{kind: attention.KindOutboxApplyFailed, collect: s.collectOutboxApplyFailed},
		{kind: attention.KindTownStateOmitted, collect: s.collectTownStateOmitted},
		{kind: attention.KindNotifyEmailUnconfigured, collect: s.collectNotifyEmailUnconfigured},
		{kind: attention.KindRejectedTwice, collect: s.collectRejectedTwice},
		{kind: attention.KindReviewRejected, collect: s.collectReviewRejected},
		{kind: attention.KindSlotHeld, collect: s.collectSlotHeld},
		{kind: attention.KindSlotDeadHolder, collect: s.collectSlotDeadHolder},
		{kind: attention.KindBDSlow, collect: s.collectBDSlow},
		{kind: attention.KindRevertRefused, collect: s.collectRevertRefused},
		{kind: attention.KindLandingStuck, collect: s.collectLandingStuck},
		{kind: attention.KindQueueStuck, collect: s.collectQueueStuck},
		{kind: attention.KindPolecatStall, collect: s.collectPolecatStall},
		// A seat whose turn ended and whose work landed but which is still in
		// the walk: the stall rule above cannot see it, because a done seat
		// holds no open work (gt-klpqb3).
		{kind: attention.KindSeatFinishedLingering, collect: s.collectSeatFinishedLingering},
		{kind: attention.KindDirectPush, collect: s.collectDirectPush},
		{kind: attention.KindRiskPath, collect: s.collectRiskPaths},
		// Reads the count collectRiskPaths just made, so it stays right after it.
		{kind: attention.KindReviewBacklog, collect: s.collectReviewBacklog},
		{kind: attention.KindTierSweepRed, collect: s.collectTierSweepRed},
		// A separate collector rather than a second kind from the one above:
		// a failed collector keeps the previous tick's items of its own kind,
		// so one entry cannot preserve two kinds (gt-hkldq).
		{kind: attention.KindTierSweepStarved, collect: s.collectTierSweepStarved},
		{kind: attention.KindTierSweepStuck, collect: s.collectTierSweepStuck},
		{kind: attention.KindTierBudgetOver, collect: s.collectTierBudget},
		{kind: attention.KindTierSweepGuardUnreadable, collect: s.collectTierSweepGuardUnreadable},
		// The retries the sweep spent on a green commit whose images build kept
		// failing, read from the same tier-sweep record the RED and starved
		// items above use (gt-yhvp5m).
		{kind: attention.KindTierSweepImagesRetryExhausted, collect: s.collectTierSweepImagesRetryExhausted},
		{kind: attention.KindGreenRef, collect: s.collectGreenRef},
		{kind: attention.KindOverrunStopped, collect: s.collectOverrunStopped, owns: overrunStoppedItem},
		// A second entry of the same kind: a stop that handed its bead back
		// and one that never released its seat are the guard's two outcomes,
		// and the queue needs both. Each keeps only its own items on failure
		// (gt-r6vjf).
		{kind: attention.KindOverrunStopped, collect: s.collectOverrunParkedSeats, owns: overrunParkedSeatItem},
		// The guard blind for three ticks in a row (gt-0vl1d4).
		{kind: attention.KindOverrunBlind, collect: s.collectOverrunBlind},
		{kind: attention.KindHostDisk, collect: s.collectHostDisk},
		{kind: attention.KindHostNodeDisk, collect: s.collectHostNodeDisk},
		{kind: attention.KindHostMem, collect: s.collectHostMem},
		// The Go cache duty, from the field the Mac's probe file carries; a
		// host read without the field raises nothing (gt-vlzm42).
		{kind: attention.KindHostGoCacheTrim, collect: s.collectHostGoCacheTrim},
		{kind: attention.KindHostForgejo, collect: s.collectHostForgejo},
		// The daily dump duty, from the field the Mac's probe file carries. Only
		// a test fake lacks that read; outside container mode it raises the
		// probe item, never silence (gt-e8mwdq).
		{kind: attention.KindHostForgejoBackup, collect: s.collectHostForgejoBackup},
		// The Docker Desktop cleanup duty, from the probe file's field; a nil
		// field raises nothing, and outside container mode the read is the
		// not-published sentinel, so it raises the probe item (gt-m662a3).
		{kind: attention.KindHostDesktopPrune, collect: s.collectHostDesktopPrune},
		// The bead-table publisher duty, from the probe file's field; a nil
		// field raises nothing, and outside container mode the read is the
		// not-published sentinel, so it raises the probe item (gt-c1bq96).
		{kind: attention.KindHostBeadTablePublish, collect: s.collectHostBeadTablePublish},
		// The backup upload duty, from the probe file's field; a nil field
		// raises nothing because the uploader is not installed, and only a
		// test fake's host lacks the read (gt-vsn1yl).
		{kind: attention.KindHostBackupUpload, collect: s.collectHostBackupUpload},
		// The deployer certificate expiry, from the probe file's field; a nil
		// field is not healthy here, since gt-mac-watch publishes it (gt-gmplde).
		{kind: attention.KindHostDeployerCert, collect: s.collectHostDeployerCerts},
		// The drift compare's answer, off until the overseer turns the patrol
		// on after the read grant is applied (gt-b6j1k5).
		{kind: attention.KindClusterDrift, collect: s.collectClusterDrift},
		{kind: attention.KindDispatchIdle, collect: s.collectDispatchIdle},
		{kind: attention.KindDispatchEmpty, collect: s.collectDispatchEmpty},
		// The stores the last scheduled-dispatch pass skipped (gt-5jgv7r).
		{kind: attention.KindSchedulerStoreUnreadable, collect: s.collectSchedulerStore},
		// Raises nothing when no gateway is configured: gatewayCap is nil then
		// (gt-01bka3).
		{kind: attention.KindBDGatewayCapHit, collect: s.collectBDGatewayCap},
		{kind: attention.KindBDGatewayUnreachable, collect: s.collectGatewayUnreachable},
		// Raises nothing when no gateway is configured, and nothing while the
		// reconcile loop's last push stored (gt-jpu1s0).
		{kind: attention.KindBDGatewayWorkspacePush, collect: s.collectWorkspacePush},
		{kind: attention.KindDeployFailed, collect: s.collectDeployFailures},
		{kind: attention.KindBirdReportStale, collect: s.collectBirdReports},
		{kind: attention.KindBirdDirectives, collect: s.collectBirdDirectives},
		{kind: attention.KindBirdRejections, collect: s.collectBirdRejections},
		{kind: attention.KindPostLandUnknown, collect: s.collectPostLandUnknown},
		{kind: attention.KindCacheTrimNoOp, collect: s.collectCacheTrimNoOp},
		{kind: attention.KindDoltImageBehind, collect: s.collectDoltImage},
		{kind: attention.KindDoltGrantsMissing, collect: s.collectDoltGrants},
		{kind: attention.KindDeployPairReady, collect: s.collectPairReady},
		// The pair check's own failure item is a second kind from the same
		// read, and a separate collector: a failed collector keeps the previous
		// tick's items of its own kind, so one entry cannot preserve both
		// (gt-4nlpw8).
		{kind: attention.KindDeployPairUnreadable, collect: s.collectPairUnreadable},
		// A green commit past the stuck bound with no published pair is a kind
		// from the same read, with a collector of its own so a failed collector
		// beside it keeps only its own kind (gt-afwjb4).
		{kind: attention.KindDeployPairStuck, collect: s.collectPairStuck},
		// The failed image builds the same read finds are a third kind, and a
		// collector of their own keeps them when only this one fails
		// (gt-3vafwr).
		{kind: attention.KindImagesFailed, collect: s.collectImagesFailed},
		// The unknown build status is a fourth kind from the same read, with a
		// collector of its own for the same reason (gt-3vafwr).
		{kind: attention.KindImagesUnknown, collect: s.collectImagesUnknown},
		// The pair the update ledger records as refused is a fifth kind from
		// the same read, with a collector of its own (gt-t8vf15).
		{kind: attention.KindDeployPairRefused, collect: s.collectPairRefused},
		// A published pair whose bd pin carries another schema level than the
		// live database is a sixth kind from the same read, with a collector of
		// its own (gt-5f0kue).
		{kind: attention.KindDeployPairSkew, collect: s.collectPairSkew},
		{kind: attention.KindDeployPairGoListDegraded, collect: s.collectPairGoListDegraded},
		// The devops input list's gaps, from the same pass, with their own collector (gt-6yzk6r).
		{kind: attention.KindDeployPairInputListGap, collect: s.collectPairInputListGap},
		// The upstream warning from the same pass, with a collector of its own (gt-auieir).
		{kind: attention.KindDeployPairUpstreamWarn, collect: s.collectPairUpstreamWarn},
		{kind: attention.KindConfigEnvShadowed, collect: s.collectConfigEnvShadowed},
		// The patrol config that does not load is raised beside the env item
		// (gt-6frjqf).
		{kind: attention.KindConfigParseFailed, collect: s.collectConfigParseFailed},
		// A kept sandbox seat past its window (gt-l38v7r). The owns predicate
		// keeps only its own items when the read fails.
		{kind: attention.KindSandboxSeatKept, collect: s.collectKeptSandboxSeats, owns: keptSandboxSeatItem},
		// The last run's rollback, read from its state file. The owns predicate
		// keeps only this kind's items when the state cannot be read (gt-9odoqa).
		{kind: attention.KindUpdateRolledBack, collect: s.collectUpdateRolledBack, owns: updateRolledBackOwned},
		// The failed-run item, from the same state file (gt-o4spre).
		{kind: attention.KindUpdateRunFailed, collect: s.collectUpdateRunFailed, owns: updateRunFailedOwned},
		// A held bead nobody has released (gt-j669b4.19). The owns predicate
		// keeps only its own items when a list or show fails.
		{kind: attention.KindHoldStale, collect: s.collectHoldStale, owns: holdStaleItem},
		// The red hold the daemon publishes while automatic dispatch is parked
		// (gt-e57cks): one high item until it lifts.
		{kind: attention.KindRedHoldHeld, collect: s.collectRedHold},
		// The red hold that has stood with a free seat and no landing past the
		// raise bound (gt-0ew5aa): one hold:idle item, or a loud read failure.
		{kind: attention.KindIdleUnderHold, collect: s.collectIdleUnderHold},
		// The weekly story-points step's adoptions and reverts in the last week,
		// and the adoptions log that could not be read (gt-g2dgme).
		{kind: attention.KindStoryPoints, collect: s.collectStoryPointsAdoptions},
		// A maintenance job past its cadence (gt-k63z2s). The owns predicate
		// keeps only this kind's items when the job list cannot be read.
		{kind: attention.KindJobOverdue, collect: s.collectJobOverdue, owns: jobOverdueItem},
		// The daily metrics extract: a newest day past the stale bound, a footer
		// with gaps, and a directory that cannot be read (gt-9zu4p4). The
		// collector raises the unreadable item itself and returns no error, so
		// the keep-previous path never runs for this kind.
		{kind: attention.KindMetricsExtract, collect: s.collectMetricsExtract},
		// A sandbox pod the scheduler cannot place (gt-1gtq5g). The owns
		// predicate keeps only its own items when the cluster read fails.
		{kind: attention.KindSandboxPending, collect: s.collectPendingSandboxPods, owns: pendingSandboxItem},
		// A running sandbox seat whose newest transcript is past the window
		// (gt-oq4ele). The owns predicate keeps only its own items when a
		// registry, profile or record read fails.
		{kind: attention.KindSandboxSilent, collect: s.collectSilentSandboxSeats, owns: silentSandboxSeatItem},
		{kind: attention.KindSeatOOM, collect: s.collectSeatOOM, owns: seatOOMItemOwned},
		// A seat's gateway sandbox left in a failure phase, which blocks the
		// seat name every sling draws (gt-zapy97).
		{kind: attention.KindSeatSandboxStale, collect: s.collectStaleSeatSandboxes, owns: seatSandboxStaleItem},
		// A seat whose session has not answered the polecat-health check for
		// five minutes, found by the pass before this tick (gt-q6hafz).
		{kind: attention.KindSeatUnreachable, collect: s.collectSeatUnreachable},
		// A seat whose end found no record of its work, until a SEAT-END
		// comment naming it appears on its bead (gt-oa16rk). The owns predicate
		// keeps only this kind's items when the marker store cannot be read.
		{kind: attention.KindSeatEndNoRecord, collect: s.collectSeatEndNoRecords, owns: seatEndNoRecordItemOwned},
		// The story point estimator's drift over the newest extract's landings,
		// and the measure that could not be read (gt-my0o23).
		{kind: attention.KindStoryPointsDrift, collect: s.collectStoryPointsDrift},
		// The weekly run's spent week, raised while its record stands under the
		// same kind as the drift items (gt-zfkiez).
		{kind: attention.KindStoryPointsDrift, collect: s.collectStoryPointsWeeklyFailed},
		// The image pins patrol's last tick (gt-01lcq2): a pin at the stale
		// bound, a read that failed (the whole tick's included), and the
		// refresh bead it filed still unlanded. Separate entries for the
		// reason the tier-sweep kinds above are, so a failed collector keeps
		// the previous items of its own kind only.
		{kind: attention.KindImagePinsStale, collect: s.collectImagePins(attention.KindImagePinsStale)},
		{kind: attention.KindImagePinsUnreadable, collect: s.collectImagePins(attention.KindImagePinsUnreadable)},
		{kind: attention.KindImagePinsRefreshStuck, collect: s.collectImagePins(attention.KindImagePinsRefreshStuck)},
		// A dead layer of a digest-pinned image, read from the
		// image_pin_layers run's record (gt-2v6scj).
		{kind: attention.KindImagePinsDeadLayer, collect: s.collectImagePinLayersDeadLayer},
		// The slow gate the last runs of a rig show (gt-l0t2tg). The owns
		// predicate keeps only its own items when the run log cannot be read.
		{kind: attention.KindGateSlow, collect: s.collectGateSlow, owns: gateSlowOwned},
		// The landings queued past alarm_after, one item per runner, from the
		// daemon's record (gt-k4xkmx). The owns predicate keeps only its own
		// items when a read fails.
		{kind: attention.KindLandingQueued, collect: s.collectLandingQueued, owns: landingQueuedOwned},
		// A rig whose last gate runs could not read the runner throttle
		// (gt-hnd1kj). The owns predicate keeps only its own items when the run
		// log cannot be read.
		{kind: attention.KindGateThrottleUnread, collect: s.collectGateThrottle, owns: gateThrottleOwned},
		// The gate-run log's last failed append, until the next one succeeds
		// (gt-nwea8n). It reads the daemon's own memory, so it cannot fail.
		{kind: attention.KindGateRunLog, collect: s.collectGateRunLog},
		// The bd gateway's refused calls grown past five in the hour (gt-xu8fkg).
		// A failed read raises the probe-failed item and keeps the previous one.
		{kind: attention.KindBdGatewayRefusals, collect: s.collectGatewayRefusals},
		// A town formula that differs from the binary's (gt-u661sv).
		{kind: attention.KindFormulasStale, collect: s.collectFormulasStale},
		// The build revision the Mac wrapper records; the pod's daemon builds
		// the collector, and a host daemon's nil raises nothing (gt-autq32,
		// gt-xz1bwr).
		{kind: attention.KindStaleWrapper, collect: s.collectStaleWrapper},
		// The maintenance outcome the pre-roll step recorded; a record older
		// than updateMaintenanceItemMaxAge raises nothing (gt-b3dag7,
		// gt-3y4ete).
		{kind: attention.KindUpdateMaintenance, collect: s.collectUpdateMaintenance},
		// An update roll the maintenance flag has held for the pre-roll bound,
		// or a person's roll hold sat for the notice bound or unreadable (gt-b3v1zz, gt-l40n9t).
		{kind: attention.KindUpdateRollHeld, collect: s.collectUpdateRollHeld},
		// A person's sweep hold that is set, or unreadable, with no minimum age (gt-pp9070).
		{kind: attention.KindSweepHeld, collect: s.collectSweepHeld},
		// A parked update Job launch, naming the commit and its failure while
		// the park is held; it raises nothing once the park clears (gt-76vc7o).
		{kind: attention.KindUpdateJobParked, collect: s.collectUpdateJobParked},
		// One item per parked reconciler duty, the alert its failed cycle
		// raises until the overseer acknowledges it (gt-uk2n37).
		{kind: attention.KindDutyFailed, collect: s.collectDutyFailed},
		// A heartbeat step whose recovered panic is inside the last hour
		// (gt-2gtjpn).
		{kind: attention.KindHeartbeatStepPanic, collect: s.collectHeartbeatStepPanic},
		// A landing rig whose repo .om.json rubric omits an om default (gt-qhk1ri).
		{kind: attention.KindOMRubric, collect: s.collectOMRubric},
		// A bead that wrote over 5 MB of events in the last 24 hours, read from
		// the events-weight records (gt-0ark2i).
		{kind: attention.KindBeadEventsHeavy, collect: s.collectBeadEventsHeavy},
		// An events-weight record that is unreadable, stale or absent while the
		// export patrol runs (gt-ic48c4).
		{kind: attention.KindEventsWeightUnreadable, collect: s.collectEventsWeightUnreadable},
	}, s.questionCollectors()...)
}

// collectOverrunBlind raises the blind overrun guard's one low item at three
// ticks in a row that dropped a seat for an unreadable bead, naming the stored
// seats and first error; with no daemon it raises nothing (gt-0vl1d4).
func (s *attentionSources) collectOverrunBlind(context.Context) ([]attention.Item, error) {
	if s.d == nil {
		return nil, nil
	}
	item, ok := attention.OverrunBlindItem(s.d.overrunBlindStreak(), s.d.overrunBlindSeats(), s.d.overrunBlindError())
	if !ok {
		return nil, nil
	}
	return []attention.Item{item}, nil
}

// gateSlowOwned picks the gate-slow items out of the previous items a failed
// read keeps: the kind and the key prefix both have to match (gt-l0t2tg).
func gateSlowOwned(it attention.Item) bool {
	return it.Kind == attention.KindGateSlow && strings.HasPrefix(it.Key, gateSlowPrefix)
}

// collectGateRunLog raises one item while the gate-run log's last append has
// failed, keyed gate-run-log whatever the count, and none once an append succeeds.
func (s *attentionSources) collectGateRunLog(context.Context) ([]attention.Item, error) {
	msg := s.d.gateRunLog.last()
	if msg == "" {
		return nil, nil
	}
	return []attention.Item{{
		Kind:     attention.KindGateRunLog,
		Key:      "gate-run-log",
		Severity: attention.SeverityMedium,
		Summary:  "the gate-run log could not be appended: " + msg,
	}}, nil
}

// updateMaintenanceItemMaxAge is how long a recorded maintenance outcome raises
// the pre-roll item. An older record raises nothing, so one deferral does not
// stand forever (gt-3y4ete).
const updateMaintenanceItemMaxAge = 24 * time.Hour

// updateMaintenanceFutureSlack is how far ahead of the daemon's clock a record
// may be stamped and still count as now: a stamp past it is a clock step
// backwards or a hand edit, and its age would be negative (gt-6gsggy).
const updateMaintenanceFutureSlack = time.Minute

// collectUpdateRollHeld raises the maintenance-flag item past
// maintenanceFlagAlarmBound (a free flag clears the hold, gt-b3v1zz) and the
// sitting item when a person's roll hold is two hours old or unreadable (gt-l40n9t).
func (s *attentionSources) collectUpdateRollHeld(context.Context) ([]attention.Item, error) {
	if s.d == nil {
		return nil, nil
	}
	now := s.d.clk().Now()
	var items []attention.Item
	if s.d.maintenanceGCRunning.Load() {
		if since := s.d.maintenanceFlagHeld.heldSince(); !since.IsZero() && now.Sub(since) >= maintenanceFlagAlarmBound {
			items = append(items, attention.UpdateRollHeldItem(s.d.maintenanceFlagHolderName(), s.d.maintenanceRunningStep(), now.Sub(since)))
		}
	} else {
		s.d.maintenanceFlagHeld.clear()
	}
	hold, held, err := update.ReadRollHold(s.d.config.TownRoot)
	if err != nil {
		items = append(items, attention.UpdateRollHoldNoticeItem("", "", 0, err))
	} else if held && now.Sub(hold.Since) >= 2*time.Hour {
		items = append(items, attention.UpdateRollHoldNoticeItem(hold.Owner, hold.Reason, now.Sub(hold.Since), nil))
	}
	return items, nil
}

// collectSweepHeld raises the sitting item while a person's sweep hold is set,
// or when its record cannot be read; an expired or absent hold raises nothing (gt-pp9070).
func (s *attentionSources) collectSweepHeld(context.Context) ([]attention.Item, error) {
	if s.d == nil {
		return nil, nil
	}
	hold, held, err := update.ReadSweepHold(s.d.config.TownRoot, s.d.clk().Now())
	if err != nil {
		return []attention.Item{attention.SweepHoldNoticeItem("", "", time.Time{}, err)}, nil
	}
	if !held {
		return nil, nil
	}
	return []attention.Item{attention.SweepHoldNoticeItem(hold.Owner, hold.Reason, hold.Until, nil)}, nil
}

// collectUpdateMaintenance raises the item for the maintenance outcome the
// pre-roll step recorded, and nothing when the outcome is done or none ran.
// The outcome this daemon ran is read from memory first, so a failed record
// write still raises it and a stale record on disk is never raised in its
// place. A daemon holding no such outcome (the daemon the roll started) reads
// roll-maintenance.json instead: a missing record is nothing to raise; an
// unreadable, unparseable or future-stamped one returns an error and no item,
// the future-stamped one naming the file and the stamp when it is more than
// updateMaintenanceFutureSlack ahead of the daemon's clock; and a record older
// than updateMaintenanceItemMaxAge raises nothing, so one deferral does not
// stand forever. A sources value without a daemon raises nothing (gt-b3dag7,
// gt-3y4ete, gt-6gsggy).
func (s *attentionSources) collectUpdateMaintenance(context.Context) ([]attention.Item, error) {
	if s.d == nil {
		return nil, nil
	}
	if out, kept := s.d.lastRollMaintenance(); kept {
		item, ok := attention.UpdateMaintenanceItem(out.Outcome)
		if !ok {
			return nil, nil
		}
		return []attention.Item{item}, nil
	}
	path := filepath.Join(update.Dir(s.d.config.TownRoot), rollMaintenanceFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", rollMaintenanceFile, err)
	}
	var rec rollMaintenanceRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("parse %s: %w", rollMaintenanceFile, err)
	}
	now := s.d.clk().Now()
	if rec.At.Sub(now) > updateMaintenanceFutureSlack {
		return nil, fmt.Errorf("%s is stamped in the future: %s", rollMaintenanceFile, rec.At.Format(time.RFC3339))
	}
	if rec.Outcome == "" || rec.Outcome == update.MaintenanceDone {
		return nil, nil
	}
	if now.Sub(rec.At) > updateMaintenanceItemMaxAge {
		return nil, nil
	}
	item, ok := attention.UpdateMaintenanceItem(rec.Outcome)
	if !ok {
		return nil, nil
	}
	return []attention.Item{item}, nil
}

// collectUpdateJobParked raises the item a parked update Job launch stands for,
// naming the commit and the failure that parked it; it raises nothing when no
// park is held, so the queue drops the item on the pass after the park clears.
// A sources value without a daemon raises nothing (gt-76vc7o).
func (s *attentionSources) collectUpdateJobParked(context.Context) ([]attention.Item, error) {
	if s.d == nil {
		return nil, nil
	}
	sha, why := s.d.updateJobParked()
	if sha == "" {
		return nil, nil
	}
	return []attention.Item{attention.UpdateJobParkedItem(sha12(sha), why)}, nil
}

// gatewayRefusalsGrowthBar is the growth in refused calls over the hour the
// refusals item is raised above: more than five (gt-xu8fkg).
const gatewayRefusalsGrowthBar = 5

// gatewayRefusalsKey is the one item the refusals growth raises; a tick that
// stays over the bar keeps this key, and with it the item's first_seen.
const gatewayRefusalsKey = "bd-gateway-refusals"

// gatewayRefusalsProbe names the gateway's stats read in the probe-failed item
// a failed read raises (gt-dfklv5).
const gatewayRefusalsProbe = "bd gateway stats"

// collectGatewayRefusals adds this tick's refusal counts to the window and
// raises one item while the refused calls grown over the hour pass the bar,
// naming each reason and its growth. A failed read takes the probe-failed path:
// the previous refusals item is kept and the window takes no sample, so an
// unanswered hour cannot read as no refusals. An answer without the refusals
// field raises nothing and adds nothing.
func (s *attentionSources) collectGatewayRefusals(ctx context.Context) ([]attention.Item, error) {
	if s.gatewayStats == nil || s.refusalWindow == nil {
		return nil, nil
	}
	stats, err := s.gatewayStats(ctx)
	if err != nil {
		return s.hostProbeFailed(gatewayRefusalsProbe, err, attention.KindBdGatewayRefusals), nil
	}
	if !stats.RefusalsPresent {
		return nil, nil
	}
	s.refusalWindow.Add(s.now, stats.Refusals)
	growth := s.refusalWindow.Growth(s.now)
	reasons := make([]string, 0, len(growth))
	var total uint64
	for reason, n := range growth {
		if n > 0 {
			reasons = append(reasons, reason)
			total += n
		}
	}
	if total <= gatewayRefusalsGrowthBar {
		return nil, nil
	}
	sort.Strings(reasons)
	named := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		named = append(named, fmt.Sprintf("%s %d", reason, growth[reason]))
	}
	return []attention.Item{{
		Key:      gatewayRefusalsKey,
		Kind:     attention.KindBdGatewayRefusals,
		Severity: attention.SeverityMedium,
		Summary:  fmt.Sprintf("bd gateway refused %d calls in the last hour: %s", total, strings.Join(named, ", ")) + gatewayRefusalCallers(s.now, stats.RecentRefusals),
	}}, nil
}

// gatewayRefusalCallers is the "; by" part of the refusals summary: the refusals
// in recent within the hour before now, grouped by actor and verb, the largest
// first and ties by actor then verb, at most three groups. It is empty when none
// falls in the hour; an empty actor is written (none) (gt-bbibgm).
func gatewayRefusalCallers(now time.Time, recent []bdgateway.RecentRefusal) string {
	type caller struct{ actor, verb string }
	counts := make(map[caller]uint64)
	for _, r := range recent {
		if r.At.Before(now.Add(-refusalWindowSpan)) {
			continue
		}
		actor := r.Actor
		if actor == "" {
			actor = "(none)"
		}
		counts[caller{actor, r.Verb}]++
	}
	groups := make([]caller, 0, len(counts))
	for c := range counts {
		groups = append(groups, c)
	}
	sort.Slice(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		if counts[a] != counts[b] {
			return counts[a] > counts[b]
		}
		if a.actor != b.actor {
			return a.actor < b.actor
		}
		return a.verb < b.verb
	})
	if len(groups) == 0 {
		return ""
	}
	named := make([]string, 0, 3)
	for _, c := range groups[:min(len(groups), 3)] {
		named = append(named, fmt.Sprintf("%s %s %d", c.actor, c.verb, counts[c]))
	}
	return "; by " + strings.Join(named, ", ")
}

// collectBDGatewayCap runs the cap collector this source holds. A nil
// collector raises nothing and reads no error. A failed read is returned
// unchanged for the queue to treat as a failed collector.
func (s *attentionSources) collectBDGatewayCap(ctx context.Context) ([]attention.Item, error) {
	if s.gatewayCap == nil {
		return nil, nil
	}
	return s.gatewayCap.collect(ctx)
}

// collectStaleWrapper runs the stale-wrapper collector this source holds. A nil
// collector raises nothing and reads no error, as a daemon that has not built
// one yet. A failed read or judge is returned unchanged for the queue to treat
// as a failed collector, so the previous item stands (gt-autq32).
func (s *attentionSources) collectStaleWrapper(ctx context.Context) ([]attention.Item, error) {
	if s.staleWrapper == nil {
		return nil, nil
	}
	return s.staleWrapper.collect(ctx)
}

// staleWrapperSource builds the stale-wrapper collector from the pod's wrapper
// revision file, the gastown bare repository that holds the town's wrapper
// history, and this build's commit. A host daemon returns nil, since only the
// pod carries the Mac wrapper's record and a nil collector raises nothing
// (gt-xz1bwr).
func (d *Daemon) staleWrapperSource() *staleWrapperCollector {
	if !d.containerMode {
		return nil
	}
	path := filepath.Join(d.config.TownRoot, manifestdata.WrapperRevisionFile)
	return &staleWrapperCollector{
		read:    func(context.Context) ([]byte, error) { return os.ReadFile(path) },
		history: git.NewGit(constants.RigBareRepoPath(filepath.Join(d.config.TownRoot, "gastown"))),
		own:     d.buildCommit(),
	}
}

// gatewayStatsRead reads the bd gateway's counters through the workspace
// gateway's URL, token file and client: the same GET the stats panel reads, and
// one that observes nothing (bdgateway.GatewayPusher.Stats).
func (d *Daemon) gatewayStatsRead(ctx context.Context) (bdgateway.GatewayStats, error) {
	gateway := bdgateway.GatewayPusher{
		URL:       d.env(bdgateway.WorkspaceURLEnv),
		PushURL:   d.env(bdgateway.WorkspacePushURLEnv),
		TokenFile: d.env(bdgateway.WorkspaceTokenEnv),
		HTTP:      d.workspaceHTTP,
	}
	return gateway.Stats(ctx)
}

// collectRedHold raises one high item while the red hold names at least one
// reason, keyed hold:red whatever the reason count. A missing file or an empty
// record raises none. A file that cannot be read raises its own item, so the
// failure shows rather than passing as no hold; it returns no error, so the
// keep-previous path never runs for this kind. When every reason names a rig,
// only those rigs are held, so the summary opens by naming them (gt-13nl11).
func (s *attentionSources) collectRedHold(context.Context) ([]attention.Item, error) {
	rec, err := dispatch.ReadRedHold(s.d.config.TownRoot)
	var summary string
	switch {
	case err != nil:
		summary = "red hold unreadable: " + err.Error()
	case len(rec.Reasons) == 0:
		return nil, nil
	default:
		var kinds, rigs []string
		heldRig := map[string]bool{}
		holdsTown := false
		var details strings.Builder
		for _, r := range rec.Reasons {
			kinds = append(kinds, r.Label())
			switch {
			case r.Rig == "":
				holdsTown = true
			case !heldRig[r.Rig]:
				heldRig[r.Rig] = true
				rigs = append(rigs, r.Rig)
			}
			if r.Detail != "" {
				details.WriteString("; " + r.Label() + ": " + r.Detail)
			}
			if len(r.CureBeads) > 0 {
				details.WriteString(" (cure: " + strings.Join(r.CureBeads, ", ") + ")")
			}
		}
		prefix := "dispatch held by the red hold: "
		if !holdsTown {
			sort.Strings(rigs)
			prefix = "dispatch to " + strings.Join(rigs, ", ") + " held by the red hold: "
		}
		summary = prefix + strings.Join(kinds, ", ") + details.String()
	}
	return []attention.Item{{Key: "hold:red", Kind: attention.KindRedHoldHeld,
		Severity: attention.SeverityHigh, Summary: summary}}, nil
}

// dutyJobPrefix names a reconciler duty row's job. internal/jobs imports this
// package, so the prefix is repeated rather than shared: the two must stay the
// same literal "duty:" (gt-ubzyds).
const dutyJobPrefix = "duty:"

// attentionSources builds the production reads. The bead lists go through the
// daemon's own read-only work-bead client, so the queue never writes to
// beads; the slot picture and the bd timing are the daemon's own probes.
func (d *Daemon) attentionSources(now time.Time) *attentionSources {
	s := &attentionSources{
		d:             d,
		now:           now,
		report:        d.lastTownHealth,
		reworkNotes:   map[string]reworkNote{},
		host:          d.hostProbes,
		envShadowed:   d.envShadowed,
		patrolFailure: d.currentPatrolFailure(),
		gateExemptFor: d.attentionGateExemptFor(),
	}
	if s.host == nil {
		forgejoBaseURL := d.forgejoBaseURL
		if forgejoBaseURL == nil {
			forgejoBaseURL = d.townForgejoBaseURL
		}
		s.host = attentionHostProbes(d.config.TownRoot, os.Getenv, forgejoBaseURL, d.controlNodeDisk)
	}
	s.landingRigs = d.attentionLandingRigs
	s.omConfig = d.omConfigRead
	if s.omConfig == nil {
		s.omConfig = func(rig string) ([]byte, error) {
			return readRigOMConfig(d.config.TownRoot, rig, d.omSkewGit)
		}
	}
	overseerCfg := d.loadOperationalConfig().GetOverseerConfig()
	s.backlog = backlogLimits{threshold: overseerCfg.ReviewBacklogThresholdV(), rise: overseerCfg.ReviewBacklogRiseV()}
	s.questions = d.productionQuestionReads()
	s.overseer = d.productionOverseerReads()
	s.dispatchIdle = d.dispatchIdle.Status
	s.dispatchHold = d.specDispatchTownHold
	s.landingHold = d.landingHoldAnyReason
	s.updateIdle = d.updateNothingDue
	s.dispatchHeldAt = func() time.Time {
		if held := d.specDispatchHeldAt.Load(); held != nil {
			return *held
		}
		return time.Time{}
	}
	s.schedulerStore = d.schedulerStoreFor()
	s.outboxUnfiled = d.productionOutboxUnfiled()
	s.outboxApplyFailed = d.outboxApplyFailures
	s.notifyContacts = d.productionNotifyContacts()
	// The start time comes from the state file the running daemon writes at
	// startup, the same source townhealth reads; a missing or unreadable state
	// is an unknown start, which skips nothing (gt-h9gvol).
	s.daemonStartedAt = func() time.Time {
		st, err := LoadState(d.config.TownRoot)
		if err != nil {
			return time.Time{}
		}
		return st.StartedAt
	}
	// A patrol that is off raises nothing, so its items clear rather than
	// outliving the setting that asked for them.
	if d.isPatrolActive("bird_reports") {
		s.birdReports = d.birdReportStale.observed
	}
	s.jobList = d.jobListFrom(JobListSource)
	// A duty row is not a patrol of its own: the reconciler writes it, so it
	// is off exactly when the reconciler patrol is off (gt-ubzyds).
	s.patrolOff = func(name string) bool {
		if strings.HasPrefix(name, dutyJobPrefix) {
			return d.patrolOffReason("reconciler") != ""
		}
		return d.patrolOffReason(name) != ""
	}
	// The drift compare runs through the 15 minute cache, so a heartbeat between
	// runs reads the last answer, failure included, and the compare is called
	// no sooner than the next run (gt-menvlj).
	s.clusterDriftEnabled = func() bool {
		cfg := d.patrol()
		return cfg != nil && cfg.Patrols.ClusterDriftEnabled()
	}
	s.clusterDriftAnswer = func(ctx context.Context) (clusterDriftResult, error) {
		return d.clusterDriftCache.Answer(ctx, now, d.clusterDriftRun())
	}
	s.clusterDriftStarting = func() bool { return d.clusterDriftStarting(now) }
	s.cacheTrimNoOp = d.cacheTrimNoOp.observed
	s.doltImage = d.doltImage.observed
	s.doltGrants = d.doltGrants.observed
	s.pairReady = d.pairReady.observed
	// A patrol that is off raises nothing and has no tick to read, so the
	// collector carries no read and the queue clears its items.
	if d.isPatrolActive("image_pins") {
		s.imagePins = d.imagePinsAttention.observed
	}
	if d.isPatrolActive(imagePinLayersPatrol) {
		record := imagePinLayersFindingsPath(d.config.TownRoot)
		s.imagePinLayers = func() ([]attention.Item, error) { return imagePinLayersObserved(record) }
	}
	// A polecat-health pass that is off raises nothing, so its items clear
	// rather than outliving the patrol that asked for them (gt-q6hafz).
	if d.isPatrolActive("polecat-health") {
		s.seatUnreachable = d.seatUnreachable.observed
	}
	s.redMain = func(ctx context.Context, rig string) ([]*beads.Issue, error) {
		return d.rigWorkBeads(rig).List(beads.ListOptions{
			Status: "open", Label: landworker.LabelRedMain, Priority: -1, Limit: 0,
		})
	}
	s.escalations = func(ctx context.Context) ([]*beads.Issue, error) {
		return listOpenEscalations(ctx, d.escalationBeads())
	}
	// The escalation records live in the town database; the bead one names as
	// its related_bead belongs to the rig its prefix routes to.
	s.escalationBead = func(_ context.Context, id string) (*beads.Issue, error) {
		rig := beads.GetRigNameForPrefix(d.config.TownRoot, beads.ExtractPrefix(id))
		if rig == "" {
			return nil, nil
		}
		return d.rigWorkBeads(rig).Show(id)
	}
	s.rework = func(ctx context.Context, rig string) ([]*beads.Issue, error) {
		var out []*beads.Issue
		// No status filter: a candidate is anything IsActionable, so a bead
		// parked on a blocker or claimed for the rework still counts, and a
		// closed one is dropped by the collector (healthSources.actionableBeads
		// reads the same way, gt-tk2xd).
		// A landing left for a person carries whichever person label the
		// writer or the operator set; the count reads all of them (gt-zjel5).
		for _, label := range []string{land.LabelRework, land.LabelNeedsHuman, land.LabelNeedsOverseer, land.LabelNeedsOperator} {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			issues, err := d.rigWorkBeads(rig).List(beads.ListOptions{
				Label: label, Priority: -1, Limit: 0,
			})
			if err != nil {
				return nil, err
			}
			out = append(out, issues...)
		}
		return out, nil
	}
	s.submitted = func(ctx context.Context, rig string) ([]*beads.Issue, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return d.rigWorkBeads(rig).List(beads.ListOptions{
			Label: land.LabelReadyToLand, Priority: -1, Limit: 0,
		})
	}
	s.reworkNote = func(ctx context.Context, rig, id string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		is, err := d.rigWorkBeads(rig).Show(id)
		if err != nil {
			return "", err
		}
		return is.Notes, nil
	}
	s.holdRigs = d.getKnownRigs
	s.holdBeads = func(ctx context.Context, rig, label string) ([]*beads.Issue, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return d.rigWorkBeads(rig).List(beads.ListOptions{Label: label, Priority: -1, Limit: 0})
	}
	s.holdBead = func(_ context.Context, rig, id string) (*beads.Issue, error) {
		return d.rigWorkBeads(rig).Show(id)
	}
	s.slots = func() (slot.Report, error) {
		pool := slot.PoolFromConfig(d.loadOperationalConfig().GetContainerGateConfig())
		return slot.StatusPoolLocksOnly(d.config.TownRoot, pool)
	}
	s.pidAlive = attentionPIDAlive
	s.bdLatency = d.measureBDLatency
	s.refusals = func() ([]attention.Refusal, error) {
		return attention.ReadRefusals(d.config.TownRoot)
	}
	s.refusalBead = func(ctx context.Context, rig, id string) (*beads.Issue, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return d.rigWorkBeads(rig).Show(id)
	}
	s.landingState = d.landingStates.get
	s.readyToLand = d.attentionReadyToLand
	s.tierSweep = func(rig string) (tierSweepState, error) {
		return readTierSweepState(d.config.TownRoot, rig)
	}
	s.tierSweepRigs = func() []string {
		if !d.isPatrolActive("tier_sweep") {
			return nil
		}
		return tierSweepRigs(d.patrol(), d.getKnownRigs())
	}
	s.tierSweepInFlight = func(rig string) (tierSweepInFlightMark, error) {
		return readTierSweepInFlight(d.config.TownRoot, rig)
	}
	s.seats = func() ([]townhealth.Seat, error) { return d.attentionSeats(now) }
	s.seatWork = d.attentionSeatWork
	// One reader per tick: its ps and tmux reads are cached for the cycle, so
	// every quiet seat this tick judges shares them.
	s.gateRunning = attentionGateRunning(newOverrunGateReader(d).running)
	s.remoteTip = func(rig string) (string, error) {
		rigPath := filepath.Join(d.config.TownRoot, rig)
		branch, err := rigDefaultBranch(rigPath)
		if err != nil {
			// Fail closed: a config.json that does not decode names no branch,
			// so there is no tip to read (gt-v4r0x).
			return "", fmt.Errorf("%s: %w", filepath.Join(rigPath, "config.json"), err)
		}
		return d.gitAt(constants.RigBareRepoPath(rigPath)).
			RemoteBranchTip("origin", branch)
	}
	s.landedCommit = d.attentionLandedCommit
	s.commitInfo = d.attentionCommitInfo
	s.riskLandings = d.attentionRiskLandings
	s.riskIssue = func(ctx context.Context, rig, id string) (*beads.Issue, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return d.rigWorkBeads(rig).Show(id)
	}
	s.riskIssues = d.attentionRiskIssues
	// The measure reads the town's own extract under .runtime/metrics, the
	// file the metrics step writes, through the metrics package's file seams.
	s.storyPointsDrift = func(now time.Time) (metrics.StoryPointsDriftRead, error) {
		return metrics.ReadStoryPointsDrift(metrics.OSEnv(d.config.TownRoot), now)
	}
	s.storyPointsAdoptions = func() ([]storyPointsAdoptionLine, error) {
		return readStoryPointsAdoptionLog(storyPointsAdoptionLogPath(d.config.TownRoot))
	}
	s.storyPointsWeeklyFailed = func() (*storyPointsWeeklyFailure, error) {
		return readStoryPointsWeeklyFailure(filepath.Join(d.config.TownRoot, ".runtime", "storypoints", "weekly.failed"))
	}
	s.townStateOmitted = func() ([]attention.TownStateOmittedFile, error) {
		return readTownStateOmitted(d.config.TownRoot)
	}
	// The refusal window outlives the tick, so it is the Daemon's. The stats
	// read exists only when a gateway is configured: a town without one raises
	// nothing and its item clears.
	s.refusalWindow = &d.gatewayRefusals
	if d.env(bdgateway.WorkspaceURLEnv) != "" {
		s.gatewayStats = d.gatewayStatsRead
		// The cap tracker's base outlives the tick, so the collector is the
		// Daemon's, as the refusal window is (gt-01bka3). Its stats read is bound
		// once, under the collector's lock, so a later tick never rewrites a
		// field a collect may be reading.
		d.gatewayCap.mu.Lock()
		if d.gatewayCap.stats == nil {
			d.gatewayCap.stats = d.gatewayStatsRead
		}
		if d.gatewayCap.logf == nil {
			d.gatewayCap.logf = d.logger.Printf
		}
		d.gatewayCap.mu.Unlock()
		s.gatewayCap = &d.gatewayCap
		// The unreachable base outlives the tick too; bound once under its lock.
		d.gatewayUnreachable.mu.Lock()
		if d.gatewayUnreachable.stats == nil {
			d.gatewayUnreachable.stats = d.gatewayStatsRead
		}
		d.gatewayUnreachable.mu.Unlock()
		s.gatewayUnreachable = &d.gatewayUnreachable
		// The workspace-push collector reads the reconcile loop's last push
		// outcome. workspaceDrift is set only when startWorkspaceReconcile starts
		// the loop, which also needs the workspace_reconcile patrol enabled; when
		// it is nil the collector stays nil and raises nothing (gt-jpu1s0).
		if d.workspaceDrift != nil {
			s.workspacePush = &d.workspaceDrift.push
		}
	}
	// Only the pod carries the Mac wrapper's revision, so only the pod's
	// daemon builds this collector; a host daemon's nil raises nothing
	// (gt-xz1bwr).
	s.staleWrapper = d.staleWrapperSource()
	// The extract read walks the town's .runtime/metrics, where the daily run
	// writes one directory per day (internal/metrics/extract.go).
	s.metricsExtract = func(now time.Time) (metricsExtractRead, error) {
		return readMetricsExtract(d.config.TownRoot, now)
	}
	d.productionRiskAudit(s)
	return s
}

// attentionRiskIssues reads the work beads ids of rig in one batched call when
// the reader has one (the production client does), and one at a time when it
// does not (gt-5req0).
func (d *Daemon) attentionRiskIssues(ctx context.Context, rig string, ids []string) (map[string]*beads.Issue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rd := d.rigWorkBeads(rig)
	if batch, ok := rd.(interface {
		ShowMultiple(ids []string) (map[string]*beads.Issue, error)
	}); ok {
		return batch.ShowMultiple(ids)
	}
	out := make(map[string]*beads.Issue, len(ids))
	for _, id := range ids {
		issue, err := rd.Show(id)
		if err != nil {
			return nil, err
		}
		out[id] = issue
	}
	return out, nil
}

// attentionRiskLandings reads the rig's landing records landed at or after
// since: the risk-path collector's window over the landings file the landing
// worker writes.
//
// Unparsable lines fail the read rather than being skipped: each record is a
// risk-path item and part of the count the review-backlog rule reads, and a
// count short by a landing can clear a standing backlog item (gt-8mm0g).
// land.Since reports those lines through Logf instead of failing.
func (d *Daemon) attentionRiskLandings(rig string, since time.Time) ([]land.LandingRecord, error) {
	f, err := land.RigLandingsFile(d.config.TownRoot, rig)
	if err != nil {
		return nil, err
	}
	var unreadable string
	f.Logf = func(format string, args ...any) { unreadable = fmt.Sprintf(format, args...) }
	recs, err := f.Since(since)
	if err != nil {
		return nil, err
	}
	if unreadable != "" {
		// land's warning names the file, the count and a snippet of the first
		// line; the error says what that costs the count's reader.
		d.logger.Printf("attention: %s", unreadable)
		return nil, errors.New("the landings file has lines this read could not parse, so its count of open reviews is short")
	}
	return recs, nil
}

// attentionReadyToLand reads the rig's actionable gt:ready-to-land beads: the
// same list the landing worker's pass works, filtered the same way
// (landworker.Worker.pass), so the queue-stuck item and the worker never
// disagree about whether there is anything waiting. The oldest submission
// among them is the age queue-stuck judges, by land.SubmittedAt — the clock
// the worker orders the queue by (gt-m36as).
func (d *Daemon) attentionReadyToLand(ctx context.Context, rig string) (readyQueue, error) {
	if err := ctx.Err(); err != nil {
		return readyQueue{}, err
	}
	issues, err := d.rigWorkBeads(rig).List(beads.ListOptions{
		Label: land.LabelReadyToLand, Priority: -1, Limit: 0,
	})
	if err != nil {
		return readyQueue{}, err
	}
	var q readyQueue
	for _, is := range issues {
		if is == nil || !beads.IssueStatus(strings.TrimSpace(is.Status)).IsActionable() {
			continue
		}
		q.count++
		t := land.SubmittedAt(is)
		if t.IsZero() {
			continue
		}
		if q.oldest.IsZero() || t.Before(q.oldest) {
			q.oldest, q.bead = t, is.ID
		}
	}
	return q, nil
}

// attentionSeats walks the town's seat records the way townhealth does, with
// the same evidence window, so the stall item and the health report judge the
// same samples. It samples nothing itself (gt-vsct7.3): the walk reads the
// intent records the liveness sampler already writes.
func (d *Daemon) attentionSeats(now time.Time) ([]townhealth.Seat, error) {
	th, _, err := d.loadOperationalConfig().GetHealthSettings().Resolve()
	if err != nil {
		th = townhealth.DefaultThresholds()
	}
	return (&healthSources{d: d, evidence: th.SeatEvidence, now: now}).Seats()
}

// attentionLandingLimits is the town's configured landing wait limits, the
// compiled defaults when the health block is broken (the config field reports
// that). The queue-stuck collector scales these with the queue's depth the
// same way the townhealth landing field does, so the two read the same
// limits (gt-cpefw).
func (d *Daemon) attentionLandingLimits() townhealth.Limits {
	th, _, err := d.loadOperationalConfig().GetHealthSettings().Resolve()
	if err != nil {
		th = townhealth.DefaultThresholds()
	}
	return th.Landing
}

// attentionGateExemptFor is the ceiling on the polecat-stall item's gate
// exemption: the gate time one sling may bank, the ceiling the overrun guard
// applies (overrunGateAllowance). The two read the same configured bound, so a
// gate the guard counts as stuck is one this item reports too; a gate that
// does not return is a stuck seat, not an infinite silence (gt-mcvyw0).
func (d *Daemon) attentionGateExemptFor() time.Duration {
	pc := d.patrol()
	_, stopAfter := overrunGuardThresholds(pc)
	return overrunGateAllowance(pc, stopAfter)
}

// attentionLandingStuckBudget is how long the in-flight landing's stage may
// run before the pass running it is wedged: the stage's own timeout — the CI
// wait, om's review — plus one pass interval of slack. A landing that
// outlives the stage it is running is wedged; one that is merely farther along
// in a healthy pipeline is not (gt-84gcp). A stage the pipeline reports no
// timeout for, the fast work before om runs, is judged against the whole
// landing budget instead.
func (d *Daemon) attentionLandingStuckBudget(stage string) time.Duration {
	cfg := landingWorkerConfig(d.patrol())
	switch stage {
	case land.StageCI:
		return landingCIBudget() + townhealth.LandingPassInterval
	case land.StageOM:
		return landingOMBudget(cfg) + townhealth.LandingPassInterval
	}
	return townhealth.LandingWaitBudget
}

// attentionSeatWork reports whether the polecat holds assigned open work.
func (d *Daemon) attentionSeatWork(rig, name string) (bool, error) {
	assignee := rig + "/polecats/" + name
	holds, err := seatHoldsOpenWork(func(status string) ([]*beads.Issue, error) {
		return d.assignedWork(rig, assignee, status)
	})
	if err != nil {
		return false, fmt.Errorf("%s: %w", assignee, err)
	}
	return holds, nil
}

// seatHoldsOpenWork reports whether list answers any work bead in a status a
// sling sets (Daemon.hasAssignedOpenWork's set) that is not submitted for
// landing: a seat whose bead carries gt:ready-to-land has finished its turn
// and awaits the landing worker, so it is not stalled on work in hand
// (gt-kd866f). The read's error is kept, so an unanswered query is UNKNOWN
// rather than "no work", which would quietly clear a real stall (townhealth's
// UNKNOWN rule).
func seatHoldsOpenWork(list func(status string) ([]*beads.Issue, error)) (bool, error) {
	for _, status := range []string{"hooked", "in_progress", "open"} {
		issues, err := list(status)
		if err != nil {
			return false, fmt.Errorf("bd list --status=%s: %w", status, err)
		}
		for _, issue := range issues {
			if polecat.IsSubmittedWork(issue) {
				continue
			}
			return true, nil
		}
	}
	return false, nil
}

// attentionLandedCommit reports whether the rig's landings file records sha as
// a landed commit: the landing worker's own record that the tip was its doing
// (gt-vsct7.3).
func (d *Daemon) attentionLandedCommit(rig, sha string) (bool, error) {
	f, err := land.RigLandingsFile(d.config.TownRoot, rig)
	if err != nil {
		return false, err
	}
	recs, err := f.Recent(attentionLandingRecords)
	if err != nil {
		return false, err
	}
	for _, rec := range recs {
		if rec.LandedCommit == sha {
			return true, nil
		}
	}
	return false, nil
}

// attentionCommitInfo describes a commit in the rig repo. An unreadable commit
// is empty, not an error: the tip of a direct push is usually a commit the
// local repo has never seen, and the item is still worth raising without the
// author and subject.
func (d *Daemon) attentionCommitInfo(rig, sha string) (string, string) {
	rigPath := filepath.Join(d.config.TownRoot, rig)
	author, subject, err := git.NewGit(constants.RigBareRepoPath(rigPath)).CommitAuthorSubject(sha)
	if err != nil {
		return "", ""
	}
	return author, subject
}

// attentionLandingRigs are the rigs whose landing beads the collectors read;
// none when the landing worker is off. It is the same set townhealth's
// landing sources walk (healthSources.landingRigs).
func (d *Daemon) attentionLandingRigs() []string {
	if !d.isPatrolActive("landing_worker") {
		return nil
	}
	return landingWorkerRigs(d.patrol(), d.getKnownRigs())
}

func (d *Daemon) rigWorkBeads(rig string) workBeadReader {
	return d.workBeads(d.workBeadsEnv(rig), attentionBeadTimeout)
}

// measureBDLatency times one bd read of the town's open beads: the canary the
// bd-slow collector watches. The clock is the daemon's, so a test with a fake
// clock measures zero.
func (d *Daemon) measureBDLatency(ctx context.Context) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	start := d.clk().Now()
	_, err := d.workBeads(bdReadOnlyRoutingEnv(d.config.TownRoot), attentionBeadTimeout).
		List(beads.ListOptions{Status: "open", Priority: -1, Limit: 1})
	return d.clk().Now().Sub(start), err
}

// collectRedMain raises one item per open red-main bead, the beads the
// red-main owner files for a package that stayed red on main (gt-v4ssj.4).
// An item clears when the bead closes: the read lists open beads only.
func (s *attentionSources) collectRedMain(ctx context.Context) ([]attention.Item, error) {
	var out []attention.Item
	for _, rig := range s.landingRigs() {
		issues, err := s.redMain(ctx, rig)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rig, err)
		}
		prefix := landworker.RedMainTitle(rig, "")
		for _, is := range issues {
			if is == nil {
				continue
			}
			key, ok := strings.CutPrefix(is.Title, prefix)
			if !ok || key == "" {
				key = is.ID
			}
			out = append(out, attention.Item{
				Key:      "red-main:" + rig + ":" + key,
				Kind:     attention.KindRedMain,
				Severity: attention.SeverityHigh,
				Rig:      rig,
				Bead:     is.ID,
				Summary:  is.Title,
			})
		}
	}
	return out, nil
}

// collectMainUnknown raises one item per landing rig whose red-main check has
// judged main UNKNOWN for attentionMainUnknownRuns runs in a row, whatever the
// cause (gt-8ceklp). The streak is the landing worker's record (gt-4nz0bj). A
// rig whose streak is short or back at zero raises nothing, so its item clears.
// An unreadable state fails the collector, which keeps the previous items.
func (s *attentionSources) collectMainUnknown(_ context.Context) ([]attention.Item, error) {
	var out []attention.Item
	for _, rig := range s.landingRigs() {
		st, err := fileMainState{path: RedMainStatePath(s.d.config.TownRoot, rig)}.Load()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rig, err)
		}
		if st.UnknownRuns < attentionMainUnknownRuns {
			continue
		}
		out = append(out, attention.Item{
			Key:      "main-unknown:" + rig,
			Kind:     attention.KindMainUnknown,
			Severity: attention.SeverityHigh,
			Rig:      rig,
			SHA:      st.UnknownCommit,
			Summary:  mainUnknownSummary(st),
		})
	}
	return out, nil
}

// mainUnknownSummary says how many runs main has gone unjudged, why, and at
// which commit. A streak with no recorded cause says so rather than printing
// an empty cause between the colons.
func mainUnknownSummary(st landworker.MainState) string {
	cause := st.UnknownCause
	if cause == "" {
		cause = "no cause recorded"
	}
	return fmt.Sprintf("main UNKNOWN for %d runs at %s: %s; the rerun could not run",
		st.UnknownRuns, shortSHA(st.UnknownCommit), cause)
}

// collectEscalations raises one item per open escalation record, read through
// the same pinned query as the town-health escalation field (gt-9k2bx).
func (s *attentionSources) collectEscalations(ctx context.Context) ([]attention.Item, error) {
	issues, err := s.escalations(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]attention.Item, 0, len(issues))
	// The condition each listed escalation is logged for on this pass. It
	// replaces the previous pass's map even when every line is suppressed: an
	// escalation that stops holding, or whose text is fixed, drops its entry,
	// so its next refusal or failed read is said again (gt-l7wyt).
	logged := make(map[string]string, len(issues))
	for _, is := range issues {
		if is == nil {
			continue
		}
		summary := is.Title
		if summary == "" {
			summary = "escalation " + is.ID
		}
		owner, waiting := s.escalationOwner(ctx, is, logged)
		out = append(out, attention.Item{
			Key:       "esc:" + is.ID,
			Kind:      attention.KindEscalation,
			Severity:  attention.SeverityHigh,
			Bead:      is.ID,
			Owner:     owner,
			WaitingOn: waiting,
			Summary:   summary,
		})
	}
	s.escalationLogs = logged
	return out, nil
}

// escalationOwner names the owner of the bead an escalation record relates to,
// and what the escalation waits on: that bead's assignee. No related bead, no
// assignee, or a failed read of the bead leaves both empty, and the escalation
// is still raised (gt-sxmqs).
//
// logged is this pass's record of what each escalation was logged for, so a
// refusal or failed read that has not changed is said once (gt-l7wyt).
func (s *attentionSources) escalationOwner(ctx context.Context, esc *beads.Issue, logged map[string]string) (owner, waiting string) {
	related := strings.TrimSpace(beads.ParseEscalationFields(esc.Description).RelatedBead)
	if related == "" || s.escalationBead == nil {
		return "", ""
	}
	// related_bead is author-written text and it is handed to bd as an
	// argument, so a value not shaped like a bead ID is refused here rather
	// than sent to bd show: a leading '-' would read as a flag and a sentence
	// would read as a bead that does not exist (gt-sbaqz).
	if !beads.IsBeadIDToken(related) {
		s.logEscalationOnce(logged, esc.ID, "refused\x00"+related,
			"attention: escalation %s: related_bead %q is not a bead ID, not read", esc.ID, related)
		return "", ""
	}
	is, err := s.escalationBead(ctx, related)
	if err != nil {
		// The escalation is the alarm; naming its bead's owner is what is lost
		// when that read fails, so the item is raised without the owner line.
		// The failure is logged rather than dropped: a routing or store fault
		// that leaves every escalation ownerless must be visible (gt-sbaqz).
		// A fault that holds is said when it starts; the item stays raised on
		// every pass, so what repeats is the alarm, not this line (gt-l7wyt).
		s.logEscalationOnce(logged, esc.ID, "read\x00"+related,
			"attention: escalation %s: reading related bead %s: %v", esc.ID, related, err)
		return "", ""
	}
	if is == nil {
		return "", ""
	}
	owner = strings.TrimSpace(is.Assignee)
	if owner == "" {
		return "", ""
	}
	return owner, "escalated, owned by " + owner
}

// logEscalationOnce says one escalation's log-worthy condition unless the last
// pass said the same condition for it. The condition is the refusal or the
// failed read, keyed on the related value, so a changed value is said again
// while a fault that holds is not. It is recorded on this pass either way, so
// the next pass compares against what holds now (gt-l7wyt).
func (s *attentionSources) logEscalationOnce(logged map[string]string, escID, condition, format string, args ...any) {
	logged[escID] = condition
	if s.escalationLogs[escID] == condition {
		return
	}
	s.d.logger.Printf(format, args...)
}

// collectRejectedTwice raises one item per actionable rework bead whose notes
// record at least attentionRejectedTwice MERGE REJECTION blocks: the landing
// loop has refused it twice, so the next round is a polecat session and a gate
// run spent on a bead that is not converging (gt-28ibg). The key carries the
// rejection count, so an ack covers one round and the next rejection is a new
// item (gt-r1dek8). It clears when the bead lands or closes, because the read
// lists open, actionable beads only.
//
// The notes are read with one bd show per candidate, cached by updated_at:
// the list carries no notes, and a bead that has not changed since the last
// tick cannot have gained a rejection.
func (s *attentionSources) collectRejectedTwice(ctx context.Context) ([]attention.Item, error) {
	var out []attention.Item
	for _, rig := range s.landingRigs() {
		issues, err := s.rework(ctx, rig)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rig, err)
		}
		for _, is := range issues {
			if is == nil || !beads.IssueStatus(strings.TrimSpace(is.Status)).IsActionable() {
				continue
			}
			d, err := s.rejectionDigest(ctx, rig, is)
			if err != nil {
				return nil, err
			}
			n := d.count
			if n < attentionRejectedTwice {
				continue
			}
			// The waiting-on line names an owner's rework. A bead nobody owns
			// waits on a person, so it stays empty and classifies as act.
			owner := strings.TrimSpace(is.Assignee)
			waiting := ""
			if owner != "" {
				waiting = fmt.Sprintf("rework by %s, attempt %d", owner, n)
			}
			out = append(out, attention.Item{
				Key:       fmt.Sprintf("rework:%s:%d", is.ID, n),
				Kind:      attention.KindRejectedTwice,
				Severity:  attention.SeverityHigh,
				Rig:       rig,
				Bead:      is.ID,
				Owner:     owner,
				WaitingOn: waiting,
				Summary:   fmt.Sprintf("%s rejected %d times", is.ID, n),
			})
		}
	}
	return out, nil
}

// collectReviewRejected raises one item per actionable bead that the rework or
// the submitted list names and whose notes record an om review rejection: the
// bead's owner bird has findings to act on, and the overseer relays them the
// same hour instead of reading the pod log (gt-r3vmgc). An item from the
// previous pass is kept when no list gives its bead, so a re-slung bead
// survives on no list and its ack is not dropped (gt-fkd7jx). The key is per
// bead and rejection, so a rejection is one item and the next rejection is a
// new one. It clears when the bead lands or closes.
func (s *attentionSources) collectReviewRejected(ctx context.Context) ([]attention.Item, error) {
	var out []attention.Item
	for _, rig := range s.landingRigs() {
		issues, err := s.rework(ctx, rig)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rig, err)
		}
		// gt done moves a resubmitted bead to gt:ready-to-land, so the submitted
		// list keeps its item raised until the bead lands (gt-hobj1z).
		if s.submitted != nil {
			more, err := s.submitted(ctx, rig)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", rig, err)
			}
			issues = append(issues, more...)
		}
		// A re-slung bead is on no list, so keep its previous item while its
		// bead is actionable and its notes hold the review rejection (gt-fkd7jx).
		held, err := s.heldRejectionBeads(ctx, rig, issues)
		if err != nil {
			return nil, err
		}
		issues = append(issues, held...)
		seen := map[string]bool{}
		for _, is := range issues {
			if is == nil || seen[is.ID] || !beads.IssueStatus(strings.TrimSpace(is.Status)).IsActionable() {
				continue
			}
			seen[is.ID] = true
			d, err := s.rejectionDigest(ctx, rig, is)
			if err != nil {
				return nil, err
			}
			if d.review == 0 {
				continue
			}
			// The owner is the bird that filed the bead, else the bird it is
			// assigned to. Neither names one, so the summary says unknown.
			owner := birdOwner(is.CreatedBy)
			if owner == "" {
				owner = birdOwner(is.Assignee)
			}
			ownerText := owner
			if owner == "" {
				ownerText = "unknown"
			}
			summary := fmt.Sprintf("%s review rejected (count %d), owner %s", is.ID, d.review, ownerText)
			if d.finding != "" {
				summary += ": " + land.NoteField(d.finding)
			}
			out = append(out, attention.Item{
				Key:      fmt.Sprintf("review-rejected:%s:%d", is.ID, d.review),
				Kind:     attention.KindReviewRejected,
				Severity: attention.SeverityHigh,
				Rig:      rig,
				Bead:     is.ID,
				Owner:    owner,
				Summary:  summary,
			})
		}
	}
	return out, nil
}

// heldRejectionBeads reads the previous review-rejected beads of rig that listed
// did not give: a re-slung bead is on no list, so its item and ack would be lost
// (gt-e2xtd5).
func (s *attentionSources) heldRejectionBeads(ctx context.Context, rig string, listed []*beads.Issue) ([]*beads.Issue, error) {
	have := map[string]bool{}
	for _, is := range listed {
		if is != nil {
			have[is.ID] = true
		}
	}
	var out []*beads.Issue
	for _, it := range s.prev.Items {
		if it.Kind != attention.KindReviewRejected || it.Rig != rig || it.Bead == "" || have[it.Bead] {
			continue
		}
		have[it.Bead] = true
		is, err := s.holdBead(ctx, rig, it.Bead)
		if err != nil && !errors.Is(err, beads.ErrNotFound) {
			return nil, fmt.Errorf("%s: %s: %w", rig, it.Bead, err)
		}
		if err == nil && is != nil {
			out = append(out, is)
		}
	}
	return out, nil
}

// birdOwner is the bird an actor names when it has the form town/crew/NAME and
// NAME is not the overseer. Any other actor, a polecat's or the overseer's, is
// no bird, so an owner is never guessed from it (gt-r3vmgc).
func birdOwner(actor string) string {
	parts := strings.Split(strings.TrimSpace(actor), "/")
	if len(parts) != 3 || parts[0] != "town" || parts[1] != "crew" {
		return ""
	}
	if parts[2] == "" || parts[2] == attention.HumanAddress {
		return ""
	}
	return parts[2]
}

// rejectionDigest is one candidate's rejection digest, from notes the list
// already carried when it has them, else from the cache, else from one bd
// show recorded in the cache.
func (s *attentionSources) rejectionDigest(ctx context.Context, rig string, is *beads.Issue) (reworkNote, error) {
	if is.Notes != "" {
		return digestRejections(is.Notes), nil
	}
	if c, ok := s.reworkNotes[is.ID]; ok && c.updatedAt == is.UpdatedAt {
		return c, nil
	}
	notes, err := s.reworkNote(ctx, rig, is.ID)
	if err != nil {
		return reworkNote{}, fmt.Errorf("%s: %w", is.ID, err)
	}
	d := digestRejections(notes)
	d.updatedAt = is.UpdatedAt
	if s.reworkNotes == nil {
		s.reworkNotes = map[string]reworkNote{}
	}
	s.reworkNotes[is.ID] = d
	return d, nil
}

// digestRejections reads notes' rejection blocks: every block for the loop's
// count, the om review ones for the review count, and the first major finding's
// title off the latest review block.
func digestRejections(notes string) reworkNote {
	d := reworkNote{count: land.RejectionBlocks(notes)}
	reviews := land.RejectionsOfKind(notes, string(land.RejectReview))
	d.review = len(reviews)
	if d.review > 0 {
		d.finding = reviewTitle(reviews[d.review-1].Findings)
	}
	return d
}

// reviewTitle is the title of the first finding om graded major, or else the
// first critical one (a critical finding refuses a landing at any score). It is
// "" when the block carries neither.
func reviewTitle(findings []land.Finding) string {
	for _, want := range []string{"major", "critical"} {
		for _, f := range findings {
			if strings.EqualFold(strings.TrimSpace(f.Severity), want) {
				return strings.TrimSpace(f.Title)
			}
		}
	}
	return ""
}

// collectSlotHeld raises one item per container-build slot held longer than
// attentionSlotHeld: the read is the same slot picture townhealth's slot
// field reads (gt-a8kx), so a held slot is one condition reported in two
// places, never two different pictures.
func (s *attentionSources) collectSlotHeld(ctx context.Context) ([]attention.Item, error) {
	rep, err := s.slots()
	if err != nil {
		return nil, err
	}
	var out []attention.Item
	for _, st := range rep.Slots {
		if !st.Held || st.Owner == nil || st.Owner.AcquiredAt.IsZero() {
			continue
		}
		held := s.now.Sub(st.Owner.AcquiredAt)
		if held < attentionSlotHeld {
			continue
		}
		name := slotName(st)
		out = append(out, attention.Item{
			Key:      "slot:" + name,
			Kind:     attention.KindSlotHeld,
			Severity: attention.SeverityHigh,
			Summary:  fmt.Sprintf("slot %s held %s", name, townhealth.Short(held)),
		})
	}
	return out, nil
}

// collectSlotDeadHolder raises one item per held slot whose owner process is
// gone: the flock is stale, so the slot is held by nobody and every suite
// waits on it.
func (s *attentionSources) collectSlotDeadHolder(ctx context.Context) ([]attention.Item, error) {
	rep, err := s.slots()
	if err != nil {
		return nil, err
	}
	var out []attention.Item
	for _, st := range rep.Slots {
		if !st.Held || st.Owner == nil || st.Owner.PID <= 0 || s.pidAlive(st.Owner.PID) {
			continue
		}
		name := slotName(st)
		out = append(out, attention.Item{
			Key:      "slot-dead:" + name,
			Kind:     attention.KindSlotDeadHolder,
			Severity: attention.SeverityHigh,
			Summary:  fmt.Sprintf("slot %s held by dead pid %d", name, st.Owner.PID),
		})
	}
	return out, nil
}

// slotName is a slot row's display name.
func slotName(st slot.SlotState) string {
	if st.Name != "" {
		return st.Name
	}
	return fmt.Sprintf("slot%d", st.Index)
}

// collectBDSlow raises one item when the town's bead reads are slow: this
// tick's health report judged Dolt red, the collector's own bd read took
// longer than attentionBDSlow, or the read did not answer at all. It is the
// one collector whose subject is the beads plane itself, so a town whose reads
// have stopped answering shows up in the queue before its alarms do.
//
// The report is read before the timing probe, and a failed read raises the
// item rather than returning the error: that failure is the condition this
// collector reports — bd, or the Dolt under it, is down — and an error would
// leave the queue silent in exactly the case it exists for (gt-cuzjj).
func (s *attentionSources) collectBDSlow(ctx context.Context) ([]attention.Item, error) {
	f, red := doltRed(s.report)
	slow, err := s.bdLatency(ctx)
	var summary string
	switch {
	case red:
		summary = "dolt " + f.Value
		if f.Detail != "" {
			summary += ": " + f.Detail
		}
	case err != nil:
		// The error's text is not the summary: bd repeats its stderr, and a
		// queue row is one line.
		summary = "bd read failed"
	case slow >= attentionBDSlow:
		summary = "bd read took " + townhealth.Short(slow)
	}
	if summary == "" {
		return nil, nil
	}
	return []attention.Item{{
		Key:      "bd-slow",
		Kind:     attention.KindBDSlow,
		Severity: attention.SeverityHigh,
		Summary:  summary,
	}}, nil
}

// collectRevertRefused raises one item per gt done refusal still standing: a
// refusal recorded in the last attentionRefusalWindow whose bead is not closed
// and has not since been submitted to land at another head. A refusal is the
// strongest signal a polecat is destroying work other people merged (gt-63sz),
// and until this it lived only in the refused pane.
func (s *attentionSources) collectRevertRefused(ctx context.Context) ([]attention.Item, error) {
	refusals, err := s.refusals()
	if err != nil {
		return nil, err
	}
	var out []attention.Item
	for _, ref := range refusals {
		if ref.Bead == "" || ref.Head == "" || s.now.Sub(ref.TS) >= attentionRefusalWindow {
			continue
		}
		issue, err := s.refusalBead(ctx, ref.Rig, ref.Bead)
		if errors.Is(err, beads.ErrNotFound) {
			// A bead purged since the refusal is gone, not an unanswered read:
			// clear the item rather than stall the kind on a dead id.
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ref.Bead, err)
		}
		// The bead closing, or a later submission at a different head, is the
		// clear: either the work landed another way or was redone after the
		// refusal, so the reverted-branch alarm no longer holds.
		if issue == nil || beads.IssueStatus(strings.TrimSpace(issue.Status)).IsTerminal() {
			continue
		}
		if w, ok := land.ParseReadyNote(issue.Notes); ok && w.Head != "" && w.Head != ref.Head {
			continue
		}
		out = append(out, attention.Item{
			Key:      "refused:" + ref.Bead + ":" + head12(ref.Head),
			Kind:     attention.KindRevertRefused,
			Severity: attention.SeverityHigh,
			Rig:      ref.Rig,
			Bead:     ref.Bead,
			SHA:      ref.Head,
			Summary:  ref.Summary,
		})
	}
	return out, nil
}

// head12 is the 12-character head a refusal item is keyed by.
func head12(head string) string {
	if len(head) > 12 {
		return head[:12]
	}
	return head
}

// doltRed returns the report's Dolt field when the report judged it red.
func doltRed(r *townhealth.Report) (townhealth.Field, bool) {
	if r == nil {
		return townhealth.Field{}, false
	}
	for _, f := range r.Fields {
		if f.Name == townhealth.FieldDolt && f.Verdict == townhealth.Red {
			return f, true
		}
	}
	return townhealth.Field{}, false
}

// attentionPIDAlive reports whether pid names a live process. A pid this
// process may not signal still exists, so it counts as alive; only a pid
// whose probe says no such process is gone.
func attentionPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return isProcessAlive(p)
}

// collectLandingStuck raises one item per rig whose in-flight landing has
// outlived the stage it is running: the daemon's copy of the landing-worker
// STUCK-INFLIGHT check, read from the Active and Stage callbacks the worker
// already makes rather than by tailing the log (gt-vsct7.3). A pass is judged
// against its own stage's timeout plus one pass interval of slack, so a
// landing that is legitimately working — om, then the gate — is never an
// item, however long the pipeline as a whole takes (gt-84gcp). A pass on no
// reported stage, the fast work before om runs, is judged against the whole
// landing budget instead. The item clears on its own: the next tick
// returns no item once the pass moves to another bead or ends.
func (s *attentionSources) collectLandingStuck(ctx context.Context) ([]attention.Item, error) {
	var out []attention.Item
	for _, rig := range s.landingRigs() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := s.landingState(rig)
		if p.bead == "" || p.since.IsZero() {
			continue
		}
		// A reported stage is judged by its own clock, so the gate's minutes
		// do not count against the review that follows it; the bead's clock
		// covers the work before the gate, where no stage has been reported.
		age, stage := s.now.Sub(p.since), ""
		if p.stage != "" && !p.stageSince.IsZero() {
			age, stage = s.now.Sub(p.stageSince), p.stage
		}
		if age <= s.d.attentionLandingStuckBudget(stage) {
			continue
		}
		summary := fmt.Sprintf("%s in flight %s", p.bead, townhealth.Short(age))
		if stage != "" {
			summary = fmt.Sprintf("%s in the %s stage %s", p.bead, stage, townhealth.Short(age))
		}
		out = append(out, attention.Item{
			Key:      "landing-stuck:" + rig + ":" + p.bead,
			Kind:     attention.KindLandingStuck,
			Severity: attention.SeverityHigh,
			Rig:      rig,
			Bead:     p.bead,
			Summary:  summary,
		})
	}
	return out, nil
}

// collectQueueStuck raises one item per rig whose oldest ready-to-land
// submission has waited past its queue's wait allowance: the daemon's copy of
// queue-watch STUCK-QUEUE. The allowance is townhealth.LandingWaitLimits, the
// landing wait budget scaled by the queue's depth, so a healthy serial queue
// of two or three behind a loaded gate is not an item (gt-cpefw); it is the
// same limits the health field judges, so the alert and the health line
// cannot disagree. It judges the waiting bead's own age, not the time since
// the rig last landed, so it does not measure an idle town (gt-m36as).
func (s *attentionSources) collectQueueStuck(ctx context.Context) ([]attention.Item, error) {
	base := s.d.attentionLandingLimits()
	var out []attention.Item
	for _, rig := range s.landingRigs() {
		q, err := s.readyToLand(ctx, rig)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rig, err)
		}
		if q.count == 0 || q.oldest.IsZero() {
			// Nothing waiting, or no submission time to judge one by: an
			// unreadable stamp is the landing field's to report, not this
			// collector's to guess at.
			continue
		}
		waited := s.now.Sub(q.oldest)
		allowance := townhealth.LandingWaitLimits(base, q.count).Red
		if allowance <= 0 || waited <= allowance {
			continue
		}
		out = append(out, attention.Item{
			Key:      "queue-stuck:" + rig,
			Kind:     attention.KindQueueStuck,
			Severity: attention.SeverityHigh,
			Rig:      rig,
			Bead:     q.bead,
			Summary:  fmt.Sprintf("%s waiting %s with %d ready-to-land", q.bead, townhealth.Short(waited), q.count),
		})
	}
	return out, nil
}

// readyQueue is a rig's waiting landing work: how many actionable
// ready-to-land beads wait, and when the oldest of them was submitted.
type readyQueue struct {
	count int
	// oldest is the oldest submission time; zero when nothing waits, or when
	// no waiting bead carries a readable one.
	oldest time.Time
	// bead is the bead oldest belongs to; "" when oldest is zero.
	bead string
}

// collectPolecatStall raises one item per running polecat whose progress
// evidence has not changed for attentionPolecatStall, which holds assigned
// open work and which is not inside its own gate (gt-vsct7.3, gt-nh2dgf): the
// daemon's copy of the polecat-stall monitor, read from the intent record the
// liveness sampler already writes rather than from a fresh pane capture. It is
// the queue's one low-severity item: a stalled seat costs a session, not a
// town.
//
// The walk has already dropped every seat whose sample is missing or older
// than the evidence window, so this reads evidence and holds back nothing.
func (s *attentionSources) collectPolecatStall(ctx context.Context) ([]attention.Item, error) {
	seats, err := s.seats()
	if err != nil {
		return nil, err
	}
	var out []attention.Item
	for _, seat := range seats {
		if !seat.Run || seat.Frozen {
			continue
		}
		role, name, named := strings.Cut(seat.Name, "/")
		if !named || role != constants.RolePolecat || seat.Rig == "" {
			continue
		}
		if seat.Changed.IsZero() {
			continue
		}
		quiet := s.now.Sub(seat.Changed)
		if quiet <= attentionPolecatStall {
			continue
		}
		// A gate runs go test plus make lint for several minutes, longer with
		// four seats compiling at once, so a seat that is quiet inside its own
		// gate is doing what its bead told it to do (gt-nh2dgf). The exemption
		// is bounded by the gate time one sling may bank, the overrun guard's
		// ceiling: past it a gate that has not returned is a stuck seat, and
		// the quiet is an item again (gt-mcvyw0). A gate state that cannot be
		// read is not an exemption: the item is raised, the direction the
		// overrun guard takes.
		if s.gateRunning != nil {
			inGate, err := s.gateRunning(seat.Rig, name)
			if err != nil {
				s.d.logger.Printf("attention: cannot read the gate state for %s/%s, raising its stall: %v", seat.Rig, name, err)
				inGate = false
			}
			if inGate && quiet <= s.gateExemptFor {
				continue
			}
		}
		holds, err := s.seatWork(seat.Rig, name)
		if err != nil {
			return nil, err
		}
		if !holds {
			continue
		}
		out = append(out, attention.Item{
			Key:      "stall:" + seat.Rig + "/" + name,
			Kind:     attention.KindPolecatStall,
			Severity: attention.SeverityLow,
			Rig:      seat.Rig,
			Summary:  fmt.Sprintf("%s silent %s with work in hand", name, townhealth.Short(quiet)),
		})
	}
	return out, nil
}

// collectSeatFinishedLingering raises one low item per seat whose record says
// done, whose last work bead reads closed, and which has stood that way
// longer than attentionSeatFinishedLinger (gt-klpqb3, gt-qj3fvz): the turn
// ended and its work landed, yet the walk still lists the seat. Done is the
// state a COMPLETED exit writes; stuck is the state a DEFERRED or ESCALATED
// exit writes (done.DoneTurnState), so either ends a turn.
//
// A seat whose intent record is held (desired park, or frozen) is judged the
// same way whatever its turn state (gt-s4ywbt): the overrun guard parks a
// seat by writing that record and leaves the state as the turn left it, so a
// seat the town parked and never ended is a finished seat nobody ended too.
// Its last bead closed and its record old enough is the item, and its summary
// says parked, whatever the state. The intent is read for every seat that
// reaches the judgment: one small file read per seat per tick. The item's
// summary otherwise names the state it judged. A seat
// whose bead is open is rework with its branch preserved and never raises.
//
// A seat's failed read is not the collection's: an unreadable intent record, a
// work bead that cannot be shown, and a record with no update time each skip
// that seat alone, keeping its previous item when the last tick raised one, so
// the other seats are still judged (gt-ujxfez). A tick that skips any seat logs
// one line naming each skipped seat and the read that failed (gt-w797qr). The
// seat walk is the collection's own read, so a walk that cannot be listed still
// fails it and the queue keeps every previous item.
//
// The age is the record's last write (patrolscan.AgentRecord.UpdatedAt), so a
// later write to the record of a finished seat restarts the window: the item
// clears and only comes back once that write is itself older than
// attentionSeatFinishedLinger.
func (s *attentionSources) collectSeatFinishedLingering(_ context.Context) ([]attention.Item, error) {
	seats, err := s.seats()
	if err != nil {
		return nil, err
	}
	h := &patrolScanHost{d: s.d}
	var out []attention.Item
	// unjudged names each seat this tick skipped and the read that failed: the
	// one line the tick logs (gt-w797qr).
	var unjudged []string
	for _, seat := range seats {
		role, name, named := strings.Cut(seat.Name, "/")
		if !named || role != constants.RolePolecat || seat.Rig == "" {
			continue
		}
		key := "seat-finished:" + seat.Rig + "/" + name
		skip := func(why error) {
			unjudged = append(unjudged, seat.Rig+"/"+name+" not judged: "+why.Error())
			out = keepSeatFinished(s.prev, key, out)
		}
		rec, err := h.AgentRecord(seat.Rig, name)
		if err != nil {
			skip(err)
			continue
		}
		state := beads.AgentState(strings.TrimSpace(rec.State))
		// The intent is read for every seat that reaches the judgment: a held
		// seat is judged whatever its state, and an unreadable record skips this
		// seat alone, keeping its previous item (gt-s4ywbt).
		irec, err := intent.Read(s.d.config.TownRoot, supervisor.IntentSeat(supervisor.SeatFor(seat.Rig, constants.RolePolecat, name)))
		if err != nil {
			skip(err)
			continue
		}
		judged := string(state)
		if irec.Held() {
			judged = "parked"
		} else if state != beads.AgentStateDone && state != beads.AgentStateStuck {
			continue
		}
		if rec.LastSourceIssue == "" {
			continue
		}
		issue, err := h.readBeads(seat.Rig).Show(rec.LastSourceIssue)
		if err == nil && issue == nil {
			err = fmt.Errorf("%s reads as no bead", rec.LastSourceIssue)
		}
		if err != nil {
			skip(err)
			continue
		}
		if beads.IssueStatus(issue.Status) != beads.StatusClosed {
			continue
		}
		// The age is the record's last write. A record that carries none cannot
		// be judged: the seat is skipped rather than its age read as zero (which
		// would raise every time).
		if rec.UpdatedAt.IsZero() {
			skip(errors.New("record has no update time"))
			continue
		}
		done := s.now.Sub(rec.UpdatedAt)
		if done <= attentionSeatFinishedLinger {
			continue
		}
		out = append(out, attention.Item{
			Key:      key,
			Kind:     attention.KindSeatFinishedLingering,
			Severity: attention.SeverityLow,
			Rig:      seat.Rig,
			Bead:     rec.LastSourceIssue,
			Summary:  fmt.Sprintf("%s/%s %s %s on %s", seat.Rig, name, judged, townhealth.Short(done), rec.LastSourceIssue),
		})
	}
	if len(unjudged) > 0 {
		s.d.logger.Printf("attention: seat-finished: %s; the others are judged", strings.Join(unjudged, "; "))
	}
	return out, nil
}

// keepSeatFinished is what a seat the rule cannot judge keeps: its own
// previous item, if the last tick raised one, so a read that breaks does not
// clear an item already reported (gt-ujxfez).
func keepSeatFinished(prev attention.State, key string, out []attention.Item) []attention.Item {
	if it, ok := attention.Find(prev, key); ok {
		return append(out, it)
	}
	return out
}

// attentionGateRunning adapts the overrun guard's gate read to the seats the
// attention walk holds: the walk knows the rig and the polecat's bare name,
// and the guard asks by overrunSeat (overrun_guard_gate.go).
func attentionGateRunning(running func(overrunSeat) (bool, error)) func(rig, name string) (bool, error) {
	return func(rig, name string) (bool, error) {
		return running(overrunSeat{Rig: rig, Polecat: name})
	}
}

// collectRiskPaths raises risk:<bead>:<head12> for each landing in the last
// attentionRiskPathWindow whose record names a risk path, unless the work
// bead's notes carry an "OVERSEER REVIEW <that head> PASS" line, or a
// WAIVED or AUDITED line with its reason (land.HasOverseerReviewNote). It is the label land.Land writes as
// gt:overseer-review-wanted made visible as something to do: a landed bead is
// closed, and the review it asks for comes after, so this item outlives the
// close.
//
// A FAIL does not clear the item: the review found a defect, so the item
// stays, with a summary that says so and names the finding beads the FAIL line
// covers, until a later PASS for the same head (gt-86uzs).
//
// Its severity is review debt's, judged by attention.RiskPathSeverity from the
// verdict and the work bead's own priority: the queue holds dozens of these at
// once, and only a failed review of a P1 landing is an incident (gt-zevjx).
//
// The bead read is cached per rig and bead for the tick, so a bead landed twice
// in the window costs one bd show. The cache lives for the one collector call:
// a review note written between ticks must be seen on the next, so nothing
// carries over.
//
// Like the other landing collectors it reads only the rigs whose landing
// worker is on (attentionLandingRigs): a town with landings disabled has no
// landing picture to report, and this item is part of that picture.
//
// A bead read that fails (a slow or failed bd show) skips that bead alone: the
// rest of the window is still judged, and the landing whose read failed keeps
// the item it already had, so a failed read never clears a review that is owed
// (gt-pqpq8). The collector returns an error only when every bead read failed or
// the context is done, which is what collectAttention carries forward. A bead
// that keeps failing is logged when it starts failing, not on every tick.
func (s *attentionSources) collectRiskPaths(ctx context.Context) ([]attention.Item, error) {
	s.riskOpen, s.riskCounted = 0, false
	var out []attention.Item
	reads := map[string]riskRead{}
	skipped := map[string]bool{}
	var firstErr error
	beadReads, beadFails := 0, 0
	since := s.now.Add(-attentionRiskPathWindow)
	for _, rig := range s.landingRigs() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		recs, err := s.riskLandings(rig, since)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rig, err)
		}
		// The rig's beads the audit has not read this tick, in batched reads of
		// at most riskReadChunkSize (gt-12mix, gt-h3vez0).
		rigReads := s.riskReads(ctx, rig, recs)
		for _, rec := range recs {
			if rec.BeadID == "" || rec.Head == "" || len(rec.RiskPaths) == 0 {
				continue
			}
			key := "risk:" + rec.BeadID + ":" + sha12(rec.Head)
			cacheKey := rig + "\x00" + rec.BeadID
			read, ok := reads[cacheKey]
			if !ok {
				read = rigReads[rec.BeadID]
				reads[cacheKey] = read
				beadReads++
				if err := read.err; err != nil {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return nil, ctxErr
					}
					beadFails++
					if firstErr == nil {
						firstErr = fmt.Errorf("%s: %w", rec.BeadID, err)
					}
					skipped[cacheKey] = true
					if !s.riskSkipped[cacheKey] {
						s.d.logger.Printf("attention: collector risk-path: skipping %s this tick: %v", rec.BeadID, err)
					}
				}
			}
			if read.err != nil {
				if it, ok := attention.Find(s.prev, key); ok {
					out = append(out, it)
				}
				continue
			}
			issue := read.issue
			if issue == nil {
				continue
			}
			notes := issue.Notes
			if land.HasOverseerReviewNote(notes, rec.Head) {
				continue
			}
			verdict, _ := land.OverseerReviewVerdict(notes, rec.Head)
			wanted := "overseer review wanted"
			if verdict == land.OverseerReviewFail {
				wanted = "overseer review FAILED; rework needed, then a PASS"
				if f := land.OverseerReviewFindings(notes, rec.Head); len(f) > 0 {
					wanted = fmt.Sprintf("overseer review FAILED (findings %s); rework needed, then a PASS", strings.Join(f, ","))
				}
			}
			out = append(out, attention.Item{
				Key:  key,
				Kind: attention.KindRiskPath,
				Severity: attention.RiskPathSeverity(attention.RiskPathEvidence{
					Failed:   verdict == land.OverseerReviewFail,
					Priority: issue.Priority,
				}),
				Rig:      rig,
				Bead:     rec.BeadID,
				SHA:      rec.Head,
				LandedAt: rec.LandedAt,
				Summary:  riskPathSummary(rec, riskPathList(rec.RiskPaths), wanted),
			})
		}
	}
	// Recorded only when the pass ran to its end: an early return leaves last
	// tick's skips in place, so the next tick logs only what it has not logged.
	s.riskSkipped = skipped
	if beadReads > 0 && beadFails == beadReads {
		return nil, fmt.Errorf("every bead read failed, first: %w", firstErr)
	}
	// Published only when every rig and every bead read: a failed rig returned
	// above, and a count short by a bead whose read failed is not one the
	// backlog rule may clear a standing item on (gt-8mm0g).
	s.riskOpen, s.riskCounted = len(out), beadFails == 0
	return out, nil
}

// riskPathSummary words a risk-path item, naming the commit count when its paths cover more than one (gt-dhun8o).
func riskPathSummary(rec land.LandingRecord, paths, wanted string) string {
	if rec.Commits > 1 {
		return fmt.Sprintf("%s landed head %s (%d commits) touching %s; %s", rec.BeadID, sha12(rec.Head), rec.Commits, paths, wanted)
	}
	return fmt.Sprintf("%s landed %s touching %s; %s", rec.BeadID, sha12(rec.Head), paths, wanted)
}

// riskReadChunkSize is how many landing records one risk-path bead read
// carries. A rig's qualified records can name hundreds of beads, and one bd
// read of every id at once timed out under load (gt-4vuv24); a chunk at a
// time keeps one slow read to one chunk.
const riskReadChunkSize = 50

// riskReadChunks cuts need into consecutive chunks of at most
// riskReadChunkSize records, keeping their order and every record once. An
// empty need gives no chunk: there is nothing to read.
func riskReadChunks(need []land.LandingRecord) [][]land.LandingRecord {
	var chunks [][]land.LandingRecord
	for len(need) > 0 {
		n := len(need)
		if n > riskReadChunkSize {
			n = riskReadChunkSize
		}
		chunks = append(chunks, need[:n])
		need = need[n:]
	}
	return chunks
}

// riskReads reads rig's qualifying landing beads for the collector: each
// distinct bead once, from the audit's read of this tick when it has one,
// otherwise in batched calls of at most riskReadChunkSize records. A bead in a
// chunk whose read failed carries that chunk's error; a bead the read did not
// return and no error explains is a bead with no issue. Chunking keeps one slow
// read to its own records instead of failing every bead of the window (gt-h3vez0).
func (s *attentionSources) riskReads(ctx context.Context, rig string, recs []land.LandingRecord) map[string]riskRead {
	out := map[string]riskRead{}
	var need []land.LandingRecord
	for _, rec := range recs {
		if rec.BeadID == "" || rec.Head == "" || len(rec.RiskPaths) == 0 {
			continue
		}
		if _, done := out[rec.BeadID]; done {
			continue
		}
		if issue, ok := s.tickIssues[rig+"\x00"+rec.BeadID]; ok {
			out[rec.BeadID] = riskRead{issue: issue}
			continue
		}
		out[rec.BeadID] = riskRead{}
		need = append(need, rec)
	}
	if len(need) == 0 {
		return out
	}
	for _, chunk := range riskReadChunks(need) {
		issues, err := s.riskIssuesBatch(ctx, rig, chunk)
		for _, rec := range chunk {
			if issue, ok := issues[rec.BeadID]; ok {
				out[rec.BeadID] = riskRead{issue: issue}
			} else if err != nil {
				out[rec.BeadID] = riskRead{err: err}
			}
		}
	}
	return out
}

// riskRead is one work bead's read as collectRiskPaths holds it for the tick:
// the issue, or the error that failed the read.
type riskRead struct {
	issue *beads.Issue
	err   error
}

// collectTierSweepRed raises one item per rig and tier whose last sweep
// verdict is RED (gt-vsct7.5), read from the sweep job's own record and dated
// at the tip that verdict was taken at. The item clears on the next GREEN of
// that tier, because that is what rewrites the record's verdict; nothing
// clears it by hand, and a Partial cycle that never reached the tier leaves the
// RED standing (gt-euxf1).
func (s *attentionSources) collectTierSweepRed(ctx context.Context) ([]attention.Item, error) {
	var out []attention.Item
	for _, rig := range s.tierSweepRigs() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		st, err := s.tierSweep(rig)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rig, err)
		}
		for tier, res := range st.Tiers {
			if res.Verdict != tierSweepRed {
				continue
			}
			out = append(out, attention.Item{
				Key:      "sweep:" + rig + ":" + tier,
				Kind:     attention.KindTierSweepRed,
				Severity: attention.SeverityHigh,
				Rig:      rig,
				SHA:      res.SHA,
				Summary:  fmt.Sprintf("tier sweep %s %s RED (%d failed%s)%s", rig, tier, res.Failed, tierSweepFailureNames(res.FailedNames), tierSweepCauseNote(res.Cause)),
			})
		}
	}
	return out, nil
}

// collectTierSweepStarved raises one item per rig and tier a stage has starved
// tierSweepStarvedAlertAfter cycles in a row (gt-r2e0h): the tier's verdict is
// then stale, and a regression in it stays hidden behind an earlier stage that
// keeps the tier from running. Its key is its own, so it stands beside a RED
// item for the same tier rather than replacing it, and a cycle that judges the
// tier clears the count that raised it. Its kind and low severity are its own
// too: the tier is unmeasured, not known bad, and a red verdict raises the RED
// item on its own.
func (s *attentionSources) collectTierSweepStarved(ctx context.Context) ([]attention.Item, error) {
	var out []attention.Item
	for _, rig := range s.tierSweepRigs() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		st, err := s.tierSweep(rig)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rig, err)
		}
		for tier, cycles := range st.Starved {
			if cycles < tierSweepStarvedAlertAfter {
				continue
			}
			out = append(out, attention.Item{
				Key:      "sweep-starved:" + rig + ":" + tier,
				Kind:     attention.KindTierSweepStarved,
				Severity: attention.SeverityLow,
				Rig:      rig,
				SHA:      st.Tiers[tier].SHA,
				Summary: fmt.Sprintf("tier sweep %s %s starved %d cycles in a row (last verdict %s)",
					rig, tier, cycles, tierSweepStarvedVerdict(st.Tiers[tier])),
			})
		}
	}
	return out, nil
}

// collectTierSweepStuck raises one item while the cycle the tier sweep's guard
// holds has run past tierSweepStuckAfter (gt-gg9hv.37): every later trigger
// starts nothing, and the daemon's own state is the only record of the cycle.
// The reconciler clears the item on the first tick after the cycle ends,
// because the guard then observes no cycle to report.
func (s *attentionSources) collectTierSweepStuck(context.Context) ([]attention.Item, error) {
	if s.d == nil || !s.d.tierSweepRunning.Load() {
		return nil, nil
	}
	started := s.d.tierSweepStartedAt.Load()
	if started == 0 {
		return nil, nil
	}
	age := s.now.Sub(time.Unix(0, started))
	if age < tierSweepStuckAfter {
		return nil, nil
	}
	step := s.d.tierSweepStepName()
	if step == "" {
		step = "unknown"
	}
	return []attention.Item{{
		Key:      tierSweepStuckKey,
		Kind:     attention.KindTierSweepStuck,
		Severity: attention.SeverityHigh,
		Summary:  fmt.Sprintf("tier sweep cycle running %s, step %s", age.Round(time.Minute), step),
	}}, nil
}

// collectTierBudget raises the daily unit tier time-budget verdict and, while
// the tier_sweep patrol runs, the stale item from gastown's budget record beside the sweep record (hq-jk295); a read error is the collector's.
func (s *attentionSources) collectTierBudget(context.Context) ([]attention.Item, error) {
	path := filepath.Join(filepath.Dir(tierSweepStatePath(s.d.config.TownRoot, "gastown")), "gastown-budget.json")
	rec, err := tiersweep.ReadBudgetRecord(path)
	if err != nil {
		return nil, err
	}
	var items []attention.Item
	if item, ok := attention.TierBudgetItem(rec); ok {
		items = append(items, item)
	}
	if s.d.isPatrolActive("tier_sweep") {
		if item, ok := attention.TierBudgetStaleItem(rec, s.now); ok {
			items = append(items, item)
		}
	}
	return items, nil
}

// collectTierSweepGuardUnreadable raises one item per rig whose tier-sweep
// guard read failed at its last launch (gt-gg9hv.56). The cycle deferred
// without a verdict, so no RED item stands for it: the item names the read and
// the first line of its stderr, and it clears when a cycle's guards answer.
func (s *attentionSources) collectTierSweepGuardUnreadable(ctx context.Context) ([]attention.Item, error) {
	if s.d == nil {
		return nil, nil
	}
	var out []attention.Item
	for _, rig := range s.tierSweepRigs() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		u := s.d.tierSweepGuardReads.get(rig)
		if u == nil {
			continue
		}
		out = append(out, attention.Item{
			Key:      "tier-sweep-guard-unreadable:" + rig,
			Kind:     attention.KindTierSweepGuardUnreadable,
			Severity: attention.SeverityLow,
			Rig:      rig,
			Summary: fmt.Sprintf("tier sweep %s: %s failed (exit %d): %s; the cycle is deferred, and the cluster access it needs is recorded in deploy/k8s/sweep-rbac.yaml",
				rig, u.Argv0Verb, u.ExitCode, u.FirstLine),
		})
	}
	return out, nil
}

// collectTierSweepImagesRetryExhausted raises one item per rig whose record has
// spent tierSweepImagesRetryMax early re-runs on its green commit and whose
// images are not known to have published (gt-yhvp5m). Nothing retries the build
// until the hourly cycle then, and the commit has no daemon or polecat images
// to roll onto. The item names the rig, the green commit, the retries spent and
// the answer it read.
//
// Only a published answer clears it: a failed run raises it, and so does an
// answer the pair check does not hold, because a read that has not reached the
// commit is no proof of a success and must not clear a raised item (gt-opkfch).
// A cycle whose images run succeeded clears the count (tierSweepImagesRetryRecorded
// reads the published pair), and a new green sha moves the count with it.
func (s *attentionSources) collectTierSweepImagesRetryExhausted(ctx context.Context) ([]attention.Item, error) {
	if s.d == nil {
		return nil, nil
	}
	var out []attention.Item
	for _, rig := range s.tierSweepRigs() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		st, err := s.tierSweep(rig)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rig, err)
		}
		if st.LastGreenSHA == "" || st.ImagesRetrySHA != st.LastGreenSHA ||
			st.ImagesRetries < tierSweepImagesRetryMax {
			continue
		}
		answer := s.d.tierSweepImagesAnswerFor(rig, st.LastGreenSHA)
		if answer == tierSweepImagesPublished {
			continue
		}
		why := "the build still failed"
		if answer == tierSweepImagesUnanswered {
			why = "the pair check holds no answer for the run"
		}
		sha12 := greenRefShortSHA(st.LastGreenSHA)
		out = append(out, attention.Item{
			Key:      "tier-sweep-images-retry-exhausted:" + rig + ":" + sha12,
			Kind:     attention.KindTierSweepImagesRetryExhausted,
			Severity: attention.SeverityHigh,
			Rig:      rig,
			SHA:      st.LastGreenSHA,
			Summary: fmt.Sprintf("images retries exhausted on %s for green %s: %d early re-runs ran and %s, so the commit waits for the hourly cycle",
				rig, sha12, st.ImagesRetries, why),
		})
	}
	return out, nil
}

// tierSweepStarvedVerdict is the verdict a starved tier is still carrying, for
// the starved item's summary; a tier no cycle ever judged carries none.
func tierSweepStarvedVerdict(res tierSweepTierResult) string {
	if res.Verdict == "" {
		return "none"
	}
	return res.Verdict
}

// riskPathList is a landing's risk paths as one line, capped so a landing that
// swept a whole directory does not fill the queue row.
func riskPathList(paths []string) string {
	const shown = 3
	if len(paths) <= shown {
		return strings.Join(paths, " ")
	}
	return fmt.Sprintf("%s +%d more", strings.Join(paths[:shown], " "), len(paths)-shown)
}

// tierSweepFailureNames renders a RED tier's failing units for an item
// summary: the first few by name, with a count for the rest.
func tierSweepFailureNames(names []string) string {
	if len(names) == 0 {
		return ""
	}
	const shown = 3
	head := names
	rest := ""
	if len(head) > shown {
		head, rest = head[:shown], fmt.Sprintf(" and %d more", len(names)-shown)
	}
	return ": " + strings.Join(head, ", ") + rest
}
