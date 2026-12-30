package attention

import (
	"sort"
	"strings"
	"time"
)

// Handled says who deals with a transition, so a reader can tell a line that
// wants a decision from one that is only a record.
type Handled string

// The handled values.
const (
	// HandledSelfHealed: the daemon already repaired the condition itself in
	// the heartbeat that raised it.
	HandledSelfHealed Handled = "self_healed"
	// HandledOperatorAction: only the overseer or the human can resolve it.
	HandledOperatorAction Handled = "operator_action"
	// HandledInfo: nothing to decide; the line is a record. It is also what a
	// line written before these fields existed reads as.
	HandledInfo Handled = "info"
)

// RuleFlags is what a rule raises: who handles it and whether the transition
// wakes the overseer or the human.
type RuleFlags struct {
	Handled Handled
	Wake    bool
}

// Rule ids. They are stable names a reader can filter on, and the keys of the
// flags table; adding a collector means adding its rule here, which
// TestEveryRuleHasFlags enforces.
const (
	RuleRiskPath         = "landing.risk_path"
	RuleRedMain          = "main.red"
	RuleRejectedTwice    = "landing.rejected_twice"
	RuleReviewRejected   = "landing.review_rejected"
	RuleEscalation       = "escalation.open"
	RulePolecatStall     = "polecat.stall"
	RuleLandingStuck     = "landing.stuck_inflight"
	RuleQueueStuck       = "landing.queue_stuck"
	RuleDirectPush       = "main.direct_push"
	RuleSlotHeld         = "slot.held"
	RuleSlotDeadHolder   = "slot.dead_holder"
	RuleBDSlow           = "bd.slow"
	RuleTierSweepRed     = "sweep.tier_red"
	RuleTierSweepStarved = "sweep.tier_starved"
	RuleRevertRefused    = "landing.revert_refused"
	RuleBlockedMail      = "polecat.blocked"
	RuleOverrunStopped   = "polecat.overrun_stopped"
	RuleScheduledGate    = "schedule.gate_failed"
	RuleHostDiskWarn     = "host.disk_warn"
	RuleHostDiskCrit     = "host.disk_crit"
	RuleHostNodeDiskWarn = "host.node_disk_warn"
	RuleHostNodeDiskCrit = "host.node_disk_crit"
	RuleHostMemLow       = "host.mem_low"
	RuleHostForgejoDown  = "host.forgejo_down"
	// RuleHostForgejoBackup is the dump duty's rule: the newest verified backup
	// failed or is stale, so the freshness arithmetic is the alarm (gt-q8nbzp).
	RuleHostForgejoBackup = "host.forgejo_backup_stale"
	RuleHostProbe         = "host.probe_failed"
	// RuleHostBackupUpload is the backup upload duty's rule (gt-58arok).
	RuleHostBackupUpload = "host.backup_upload_stale"
	// RuleTownStateOmitted is a file the nightly town-state backup left out (gt-hxe7ua).
	RuleTownStateOmitted = "backup.town_state_omitted"
	// RuleHostDeployerCert is the deployer client certificate rule: a
	// certificate near expiry raises it (gt-icxlvd).
	RuleHostDeployerCert = "host.deployer_cert_expiring"
	// RuleOMRubric is a rig's .om.json rubric that omits one of om's default
	// criteria, or a rubric that could not be read (gt-l5hw8g).
	RuleOMRubric = "om.rubric_omits_default"
	// RuleOutboxUnfiled is a seat whose outbox request failed to file on two
	// polls in a row (gt-xpcgzb).
	RuleOutboxUnfiled = "outbox.request_unfiled"
	// RuleOutboxApplyFailed is an ended seat whose outbox result did not apply (gt-hiu6h7).
	RuleOutboxApplyFailed = "outbox.result_apply_failed"
	// RuleHostGoCacheTrim is the Go cache duty's rule: the last completed trim
	// is stale or its newest run failed, so the freshness arithmetic is the
	// alarm (gt-a0sewj).
	RuleHostGoCacheTrim = "host.gocache_trim_stale"
	// RuleHostDesktopPrune is the Docker Desktop cleanup duty's rule: the newest
	// run failed or the last good one is over 72 hours old, so Docker Desktop
	// is not being cleaned (gt-xweapi).
	RuleHostDesktopPrune = "host.desktop_prune_stale"
	// RuleHostBeadTablePublish is the bead-table publisher's rule: a publish
	// failed or the last good one is over 48 hours old (gt-9twyk1).
	RuleHostBeadTablePublish = "host.bead_table_publish_stale"
	// RuleTierSweepStuck is the tier sweep's own key: the guard's cycle, not a
	// tier's verdict (gt-gg9hv.37).
	RuleTierSweepStuck = "tier_sweep.stuck"

	// RuleTierSweepGuardUnreadable is a tier sweep's guard read that failed:
	// the cycle defers, and no tier is judged until a read answers
	// (gt-gg9hv.56).
	RuleTierSweepGuardUnreadable = "sweep.guard_unreadable"

	// RuleTierBudgetOver is the unit tier time-budget verdict: packages over
	// budget, or a run whose log could not be read (hq-jk295).
	RuleTierBudgetOver = "tier_sweep.budget"

	// RuleCacheTrimNoOp is a cache trim item: a claim trim that left the
	// sandbox disk at or over the early trim percent, a claim parked after a
	// failed trim, a CI cache over its warn figure that a trim removed nothing
	// from, or a sweep cache claim over its cap (gt-gg9hv.46).
	RuleCacheTrimNoOp = "cache.trim_noop"

	// The overseer-question rules (gt-47rea).
	RuleQuestionNew      = "question.new"
	RuleQuestionAnswered = "question.answered"
	RuleQuestionStale    = "question.stale"

	// RuleOverseerSilent is the silent-overseer rule (gt-3a6h6).
	RuleOverseerSilent = "overseer.silent"

	// RuleDispatchIdle is the idle-dispatcher rule (gt-wil0h).
	RuleDispatchIdle = "dispatch.idle"

	// RuleDispatchEmpty is the empty-queue rule: seats are free and the spec
	// dispatcher has had nothing to give them for a while (gt-0a2nq3).
	RuleDispatchEmpty = "dispatch.empty"

	// RuleDeployFailed is the failed-deploy rule (gt-hcbft).
	RuleDeployFailed = "deploy.failed"

	// RuleReviewBacklog is the review-backlog rule (gt-ee6ox).
	RuleReviewBacklog = "review.backlog"

	// RuleBirdReportStale is the late-or-missing daily bird report rule
	// (gt-cbsat).
	RuleBirdReportStale = "bird.report_stale"

	// RulePostLandUnknown is the silent post-land check rule (gt-gg9hv.7.1).
	RulePostLandUnknown = "landing.post_land_unknown"

	// RuleGreenRef is the green ref the image build reads: a push that keeps
	// failing, or a remote holding the ref at another commit (gt-gg9hv.61).
	RuleGreenRef = "sweep.green_ref"

	// RuleDoltImageBehind is the Dolt image check's rule: the town's Dolt
	// container runs an image more than one patch release behind the newest
	// release (gt-goda5m).
	RuleDoltImageBehind = "dolt.image_behind"

	// RuleDoltGrantsMissing is the rule for a served Dolt database that has no
	// SELECT grant for the bd gateway's account or its sql account (gt-eoujs9).
	RuleDoltGrantsMissing = "dolt.grants_missing"

	// RuleDeployPairReady is the pair-ready rule: the images workflow published
	// both images for a green commit newer than the running daemon, so a roll
	// can start (gt-4nlpw8).
	RuleDeployPairReady = "deploy.pair_ready"

	// RuleDeployPairUnreadable is the pair check's own failure: it could not
	// read the running commit or a rig's images, so it judged no pair
	// (gt-4nlpw8).
	RuleDeployPairUnreadable = "deploy.pair_unreadable"

	// RuleDeployPairStuck is the pair-stuck rule: a green ref newer than the
	// running daemon commit is past the stuck bound with its daemon and
	// polecat images unpublished, so no roll can start from it (gt-afwjb4).
	RuleDeployPairStuck = "deploy.pair_stuck"

	// RuleDeployPairRefused is the refused-pair rule: the pre-swap check
	// refused a green commit's pair, so the commit has no roll to start and
	// nothing retries it (gt-d6ok4r).
	RuleDeployPairRefused = "deploy.pair_refused"

	// RuleDeployPairGoListDegraded is the degraded-guard rule: the pin-drift
	// guard has run without go list for several images builds in a row, so it is
	// weaker than it is meant to be, though no pair is blocked (gt-z3q7eh).
	RuleDeployPairGoListDegraded = "deploy.pair_golist_degraded"

	// RuleDeployPairInputListGap is the input-list-gap rule: the devops input
	// list lacks directories the build imports, so the pin it feeds is checked
	// against an incomplete list (gt-l5ysx3).
	RuleDeployPairInputListGap = "deploy.pair_input_list_gap"

	// RuleDeployPairUpstreamWarn is the upstream-warn rule: the recovery source
	// of docker-mirror did not check out in the last images build (gt-89sxw5).
	RuleDeployPairUpstreamWarn = "deploy.pair_upstream_warn"

	// RuleDeployPairSkew is the skewed-pair rule: the bd commit a green
	// commit's deploy image pins carries a schema level the live database does
	// not, so the roll would start a daemon its handshake refuses (gt-qnjuqp).
	RuleDeployPairSkew = "deploy.pair_skew"

	// RuleImagesFailed is the failed-image-build rule: the images workflow's
	// newest run for a green commit ended failed or canceled, so the commit
	// has no daemon and polecat images to roll onto (gt-3vafwr).
	RuleImagesFailed = "images.failed"

	// RuleImagesUnknown is the unknown-image-build rule: the images workflow's
	// run list for a green commit with no pair could not be read, so whether the
	// build failed is not known (gt-3vafwr).
	RuleImagesUnknown = "images.unknown"

	// RuleTierSweepImagesRetryExhausted is the images-retries-exhausted rule:
	// the sweep used every early re-run on a green commit's images build and it
	// still failed, so that commit waits for the hourly cycle with no images to
	// roll onto (gt-j6cwqr).
	RuleTierSweepImagesRetryExhausted = "tier_sweep.images_retry_exhausted"

	// RuleConfigEnvShadowed is a settings daemon.env key the container's
	// environment shadowed at start: the pod's value is kept, and the stale
	// settings entry is what the overseer removes (gt-ih19g6).
	RuleConfigEnvShadowed = "config.env_shadowed"

	// RuleConfigParseFailed is the patrol config file that does not load on a
	// heartbeat reload: the daemon keeps the config it had, and the overseer
	// fixes the file (gt-6frjqf).
	RuleConfigParseFailed = "config.parse_failed"

	// RuleSandboxSeatKept is a sandbox seat the daemon keeps past its window: the
	// seat holds its pool slot and worktree, and the reason the keep gave is the
	// one the overseer has to act on (gt-l38v7r).
	RuleSandboxSeatKept = "sandbox.seat_kept"

	// RuleSeatEndNoRecord is a seat whose end found no record of its work and
	// left a marker: the town has no usage record of the seat's time, and the
	// overseer finds the record or accepts the loss (gt-oa16rk).
	RuleSeatEndNoRecord = "seat.end_no_record"

	// RuleUpdateRolledBack is an update whose check failed after a swap, so the
	// daemon was put back on its previous image: the pair the roll named did not
	// hold, and the town runs the older one until the next roll (gt-9odoqa).
	RuleUpdateRolledBack = "update.rolled_back"

	// RuleUpdateMaintenance is maintenance the roll runs first that did not
	// finish before the roll: a record the overseer reads on its next look
	// (gt-1mqpcb).
	RuleUpdateMaintenance = "update.maintenance_not_done"

	// RuleUpdateJobParked is a parked update Job launch: the roll waits until a
	// newer pair-ready commit, a hand-launched update Job or a daemon restart
	// un-parks it (gt-we2wrr).
	RuleUpdateJobParked = "update.job_parked"

	// RuleUpdateRollHeld is an update roll the maintenance flag has held too long (gt-kyhgkv).
	RuleUpdateRollHeld = "update.roll_held"

	// RuleSweepHeld is a person's sweep hold that is set, or unreadable (gt-pp9070).
	RuleSweepHeld = "sweep.held"

	// RuleUpdateRunFailed is an update run that ended failed or aborted: the
	// run stopped at that outcome and the daemon stays on the same commit until
	// the next run replaces the record (gt-7xuvfi).
	RuleUpdateRunFailed = "update.run_failed"

	// RuleHoldStale is a bead held for the overseer that nobody has released:
	// the hold must say why, and a stale one must be seen (gt-j669b4.19).
	RuleHoldStale = "hold.stale"

	// RuleBdGatewayRefusals is the bd gateway refusing calls, whether at once or
	// after the bounded wait for a slot (gt-q0eh0r).
	RuleBdGatewayRefusals = "bd_gateway.refusals"

	// RuleRedHold is the red hold rule: dispatch starts no work while the hold
	// is set, so the overseer is woken to lift it (gt-7j8krh).
	RuleRedHold = "hold.red"
	// RuleIdleUnderHold is the idle-under-hold rule: the red hold has stayed set
	// past its bound while seats sit idle and nothing lands, so the overseer is
	// woken to find what the hold is waiting on (gt-cqoyy0).
	RuleIdleUnderHold = "town.idle-under-hold"
	// RuleStoryPoints is the weekly step changing the story-point weights by
	// itself: an adoption, a revert, or a second refusal in a row, each a
	// record that the estimate the town dispatches by moved or stopped moving
	// (gt-g2dgme).
	RuleStoryPoints = "story_points.weights"
	// RuleOverrunBlind is the overrun guard's blind read: it could not read
	// beads for three ticks in a row, so no seat was judged against the
	// overrun bound (gt-uor98u).
	RuleOverrunBlind = "overrun.blind"
	// RuleJobOverdue is a maintenance job past its cadence, or one whose newest
	// run failed: a record the overseer reads on its next look (gt-toiff6).
	RuleJobOverdue = "job.overdue"
	// RuleJobOverdueWake is a job that missed two cadences, which the town
	// cannot wait for: the overseer is woken (gt-toiff6, gt-obe5qp).
	RuleJobOverdueWake = "job.overdue_wake"
	// RuleMetricsExtract is a metrics extract that is stale, gapped or
	// unreadable: the tables a digest or analysis reads no longer describe the
	// town (gt-mi4cem).
	RuleMetricsExtract = "metrics.extract"
	// RuleSandboxPending is a sandbox pod Pending and unschedulable past the
	// window: the scheduler's message says what the pod cannot get, and the
	// seat's agent never starts until it is given (gt-1gtq5g).
	RuleSandboxPending = "sandbox.pending"

	// RuleSandboxSilent is a running sandbox seat whose newest transcript is
	// past the window: the seat holds its pool slot and its bead while nothing
	// says whether its agent is working (gt-oq4ele).
	RuleSandboxSilent = "sandbox.silent"

	// RuleSeatOOM is a seat whose process was killed for memory: the agent
	// stopped mid-work, so the overseer reads where the seat went over its
	// memory before a person is woken (gt-68u2wx).
	RuleSeatOOM = "seat.oom"

	// RuleSeatSandboxStale is a seat's gateway sandbox left in a terminal
	// failure phase: every sling to the seat name it names fails until the
	// sandbox is deleted (gt-zapy97).
	RuleSeatSandboxStale = "sandbox.seat_stale"

	// RuleSeatUnreachable is a seat whose session check has failed for five
	// minutes (gt-q6hafz).
	RuleSeatUnreachable = "seat.unreachable"

	// RuleStoryPointsDrift is the story point estimator's drift below its bar,
	// and the measure that could not be read: the estimate no longer ranks
	// landings the way the measured polecat time does, so dispatch planning
	// reads a model that has moved (gt-my0o23).
	RuleStoryPointsDrift = "storypoints.drift"

	// RuleImagePinsStale is an image pin at or past the stale bound: the
	// patrol files a refresh bead well before this, so the pin is still behind
	// because that refresh has not landed (gt-01lcq2).
	RuleImagePinsStale = "image_pins.stale"

	// RuleImagePinsUnreadable is a pin's read that failed, or a whole tick
	// that did: the patrol cannot say whether any pin trails its tip
	// (gt-01lcq2).
	RuleImagePinsUnreadable = "image_pins.unreadable"

	// RuleImagePinsRefreshStuck is the refresh bead the patrol filed, sitting
	// unlanded past its bound, so the pins wait for it (gt-01lcq2).
	RuleImagePinsRefreshStuck = "image_pins.refresh_stuck"

	// RuleImagePinsDeadLayer is a layer of a digest-pinned image that its
	// registry no longer serves: the pin names an image a fresh pull cannot
	// fetch until someone re-pins it (gt-kyomsc).
	RuleImagePinsDeadLayer = "image_pins.dead_layer"

	// RuleGateSlow is a rig whose last gate runs were all over the tier bar: the
	// overseer reads the pole package and the tier seconds (gt-l0t2tg).
	RuleGateSlow = "gate.slow"

	// RuleGateRunLog is a gate-run log whose last append failed: every gate run
	// after it may be missing from the log the metrics and the gate-slow check read,
	// so the overseer is woken to read the error (gt-nwea8n).
	RuleGateRunLog = "gate.run_log"

	// RuleGateThrottle is a rig whose last gate runs could not read the runner
	// throttle: their counters say nothing about how the runner was throttled,
	// so the overseer is woken to read why (gt-rqodz6).
	RuleGateThrottle = "gate.throttle"

	// RuleSeatFinishedLingering is a finished seat the town still wants
	// running: its last turn ended and its bead is closed, and it has been left
	// in recovery past the linger bound (gt-klpqb3).
	RuleSeatFinishedLingering = "seat.finished_lingering"

	// RuleClusterDrift is a live control cluster that differs from the render
	// of the running binary by a field an image roll does not explain: a hand
	// edit has moved an object the deploy owns (gt-y705n1).
	RuleClusterDrift = "cluster.drift"

	// RuleClusterDriftUnreadable is the drift compare's own failure: it could
	// not read an object or the recorded render flags, so it judged no object
	// (gt-y705n1).
	RuleClusterDriftUnreadable = "cluster.drift_unreadable"

	// RuleBDGatewayCapHit is the bd gateway refusing calls at its concurrency
	// cap (gt-7oy397).
	RuleBDGatewayCapHit = "bd_gateway.cap_hit"

	// RuleBDGatewayUnreachable is a burst of bd calls through the gateway that
	// could not reach its database: work that did not run, loud enough to wake
	// the operator (gt-g7rdh4).
	RuleBDGatewayUnreachable = "bd_gateway.unreachable"

	// RuleBDGatewayWorkspacePush is a workspace push the bd gateway refused for
	// the whole town: the shared copy is stale until a push succeeds
	// (gt-20kvvn).
	RuleBDGatewayWorkspacePush = "bd_gateway.workspace_push"

	// RuleMainUnknown is a rig's red-main check that could not judge main for
	// several runs in a row: the verdict is unknown, and no red-main bead can
	// say so (gt-glc2yh).
	RuleMainUnknown = "main.unknown"

	// RuleFormulasStale is a town formula that differs from the copy the
	// running binary embeds: the binary runs one workflow and the town's
	// readers see another until the two are reconciled (gt-glqv7r).
	RuleFormulasStale = "formulas.stale"

	// RuleStaleWrapper is the build revision the Mac wrapper records when none
	// is recorded, the recorded one is unstamped, the town's repository lacks
	// it, or the town has moved past it: the two cannot be matched, and a
	// gt-wrap install brings the wrapper up to the build (gt-rdzf9x).
	RuleStaleWrapper = "wrapper.stale"

	// RuleDutyFailed is a reconciler duty parked after a failed cycle: it
	// starts no cycle until the overseer acknowledges the failure, so the
	// maintenance it owed does not run (gt-79mljv).
	RuleDutyFailed = "reconciler.duty_failed"

	// RuleSchedulerStoreUnreadable is a store directory the scheduler skipped
	// because it could not read it, so the sling contexts in that store were
	// not judged and the overseer is woken to read the directory (gt-janll6).
	RuleSchedulerStoreUnreadable = "scheduler.store_unreadable"
	// RuleNotifyEmailUnconfigured is escalation email that cannot be sent (gt-iw8i0d).
	RuleNotifyEmailUnconfigured = "notify.email_unconfigured"

	// RuleHeartbeatStepPanic is a heartbeat step that panicked for the tick; the
	// overseer is woken to read the panic value (gt-h32bvx).
	RuleHeartbeatStepPanic = "heartbeat.step_panic"

	// RuleBirdRejections is a crew bird over the om rejection line for seven
	// days; the overseer is told, not woken (gt-r38lj7).
	RuleBirdRejections = "bird.rejections"

	// RuleBirdDirectives is a bird that has not read the build rules (gt-0r15s5).
	RuleBirdDirectives = "bird.directives"

	// RuleBeadEventsHeavy is a bead that wrote over 5 MB of events rows in the
	// last 24 hours, so its notes should be overwritten and appending stopped
	// (gt-0ark2i).
	RuleBeadEventsHeavy = "bead.events_heavy"

	// RuleEventsWeightUnreadable is an events-weight record that cannot be read
	// or is over an hour stale, or no record while the export patrol runs, so
	// the heavy-writer count cannot be trusted (gt-ic48c4).
	RuleEventsWeightUnreadable = "bead.events_weight_unreadable"

	// RuleLandingQueued is a landing queued on a runner: the overseer reads
	// the runner before a person is woken (gt-oveazq).
	RuleLandingQueued = "landing.queued"
)

var (
	flagsWake = RuleFlags{Handled: HandledOperatorAction, Wake: true}
	flagsAsk  = RuleFlags{Handled: HandledOperatorAction}
	flagsInfo = RuleFlags{Handled: HandledInfo}
	flagsSelf = RuleFlags{Handled: HandledSelfHealed}
)

// ruleFlags is the one table of what each rule raises. A raised transition of
// a rule carries its row; a cleared transition is always info and never wakes,
// because the condition has already resolved.
var ruleFlags = map[string]RuleFlags{
	RuleRedMain:        flagsWake,
	RuleRejectedTwice:  flagsWake,
	RuleReviewRejected: flagsWake,
	RuleEscalation:     flagsWake,
	RulePolecatStall:   flagsWake,
	RuleLandingStuck:   flagsWake,
	RuleQueueStuck:     flagsWake,
	RuleDirectPush:     flagsWake,
	RuleSlotHeld:       flagsWake,
	RuleSlotDeadHolder: flagsWake,
	RuleBDSlow:         flagsWake,
	RuleTierSweepRed:   flagsWake,
	// A starved tier is a measurement that stopped, not a failure: the queue
	// is where the overseer looks for it, and a tier that is actually red
	// already raised a wake under sweep.tier_red.
	RuleTierSweepStarved: flagsAsk,
	RuleBlockedMail:      flagsWake,
	RuleScheduledGate:    flagsWake,
	RuleHostDiskCrit:     flagsWake,
	RuleHostNodeDiskCrit: flagsWake,
	RuleHostMemLow:       flagsWake,
	// A stale or failed trim costs the next go command a full trim, not the
	// town: the queue records it for the overseer's next look (gt-a0sewj).
	RuleHostGoCacheTrim: flagsAsk,
	// A Docker Desktop cleanup that failed or went stale costs disk, not the
	// town: the queue records it for the overseer's next look (gt-xweapi).
	RuleHostDesktopPrune: flagsAsk,
	// A failed or stale bead-table publish leaves mango's table out of date: the
	// queue records it for the overseer's next look (gt-9twyk1).
	RuleHostBeadTablePublish: flagsAsk,
	// A Forgejo that does not answer its health endpoint is every landing
	// stopped: the candidate gate waits on a CI verdict that cannot come.
	RuleHostForgejoDown: flagsWake,
	// A dump that failed or went stale is the town's backup falling behind: the
	// overseer repairs it before a person is woken (gt-q8nbzp).
	RuleHostForgejoBackup: flagsAsk,
	// A failed or late backup upload: the overseer reruns it (gt-58arok).
	RuleHostBackupUpload: flagsAsk,
	// The town's own backup, rerun before a person is woken (gt-hxe7ua).
	RuleTownStateOmitted: flagsAsk,
	// A deployer certificate near expiry is asked of the overseer before a
	// person is woken (gt-icxlvd).
	RuleHostDeployerCert: flagsAsk,
	// A rubric that omits a default criterion is drift om warns about on every
	// review: the overseer fixes the rig's rubric on its next look (gt-l5hw8g).
	RuleOMRubric: flagsAsk,
	// A seat's escalation is lost while its request stays unfiled, so the
	// overseer must see it within one poll interval (gt-xpcgzb).
	RuleOutboxUnfiled:     flagsAsk,
	RuleOutboxApplyFailed: flagsAsk,
	// A cycle the guard holds past its bound blocks every later cycle: the
	// tiers the sweep alone gates go unmeasured until someone looks.
	RuleTierSweepStuck: flagsWake,
	// A read the guard could not make defers the cycle; the operator grants the
	// cluster access the read needs, so it is queued rather than woken for.
	RuleTierSweepGuardUnreadable: flagsAsk,
	// Over-budget packages are a warning for the overseer's next look, not a
	// wake: nothing is broken yet (hq-jk295).
	RuleTierBudgetOver: flagsAsk,
	// A cache trim item says a cache still needs attention after its trim:
	// the queue holds it for the next overseer look, and a claim that really
	// grows already wakes host.disk_crit.
	RuleCacheTrimNoOp: flagsAsk,
	// Free seats and dispatchable beads with nothing started is work that is
	// not happening, which no rule over existing work can see.
	RuleDispatchIdle: flagsWake,
	// Free seats with nothing to dispatch for a while wakes the overseer to
	// find work for them.
	RuleDispatchEmpty: flagsWake,
	// A deploy that failed is an app that did not ship; it waits on the
	// overseer until the next run of that workflow is green.
	RuleDeployFailed: flagsWake,
	// Each risk-path item wakes on its own only after RiskPathPromoteAfter, so
	// a pile of them goes unnoticed; this rule wakes on the total.
	RuleReviewBacklog: flagsWake,
	// A late report is for the next overseer look, not a reason to wake it:
	// the queue row and the dashboard pill are what the beat reads.
	RuleBirdReportStale: flagsAsk,
	// A silent post-land check is for a person to look at, not a page: the 24
	// hour townhealth reading is the backstop behind it (gt-gg9hv.7.2).
	RulePostLandUnknown: flagsAsk,
	// A green ref the image build cannot read stops images being built at a
	// green commit, but the sweep itself is green: the overseer has it for its
	// next look, and the fails keep retrying hourly (gt-gg9hv.61).
	RuleGreenRef: flagsAsk,
	// A Dolt image behind the newest release is a container the operator can
	// pull at the next restart: it is for the overseer's next look, not a page
	// (gt-goda5m).
	RuleDoltImageBehind: flagsAsk,
	// A missing grant makes every bd read through that account fail until someone
	// grants it: it is for the overseer's next look, not a page (gt-eoujs9).
	RuleDoltGrantsMissing: flagsAsk,
	// A pair ready to roll is the one thing the overseer acts on sooner than
	// the next look: the roll starts when it can, not when someone notices
	// (gt-4nlpw8).
	RuleDeployPairReady: flagsWake,
	// A red hold stops every dispatch until it is lifted: the overseer is
	// woken to lift it (gt-7j8krh).
	RuleRedHold: flagsWake,
	// An idle hold wakes the overseer the same as a red hold does: seats stand
	// free while the hold stays set (gt-cqoyy0).
	RuleIdleUnderHold: flagsWake,
	// A pair check that cannot read is a measurement that stopped, not a
	// failure: it is queued for the overseer's next look, the same way a green
	// ref the image build cannot read is (gt-4nlpw8).
	RuleDeployPairUnreadable: flagsAsk,
	// A pair still unpublished past the stuck bound is a green commit nothing
	// rolls onto by itself, and there may be no images run to retry at all:
	// the overseer is woken to start or repair the build (gt-afwjb4).
	RuleDeployPairStuck: flagsWake,
	// A refused pair means the roll cannot start and nothing retries it: like
	// a failed image build, the overseer is woken to fix the check (gt-d6ok4r).
	RuleDeployPairRefused: flagsWake,
	// A guard running on its static list is worth a look, not a wake: no roll is
	// blocked and the counts and the closure walk still decide.
	RuleDeployPairGoListDegraded: flagsInfo,
	// The input list missing imported directories is worth a look, not a wake:
	// no roll is blocked and the item names the file to update (gt-l5ysx3).
	RuleDeployPairInputListGap: flagsInfo,
	// A recovery source that did not check out is worth a look, not a wake: no
	// roll is blocked (gt-89sxw5).
	RuleDeployPairUpstreamWarn: flagsInfo,
	// A skewed pair cannot roll and nothing retries it by itself: the overseer
	// is woken to move the bd pin or run the migration (gt-qnjuqp).
	RuleDeployPairSkew: flagsWake,
	// A green commit whose image build failed never gets the pair the roll
	// waits on, and nothing retries it by itself: the overseer is woken to
	// re-run the build or fix what broke it (gt-3vafwr).
	RuleImagesFailed: flagsWake,
	// The check could not look at a green commit's build: it is queued for the
	// overseer's next look, the way the unreadable pair check is, and is not
	// reported as a clean commit (gt-3vafwr).
	RuleImagesUnknown: flagsAsk,
	// Every early re-run is spent and the build still fails, so nothing retries
	// it before the next hourly cycle: like a first failure, the overseer is
	// woken to re-run the build or fix what broke it (gt-j6cwqr).
	RuleTierSweepImagesRetryExhausted: flagsWake,
	// The pod's value is already in force, so nothing is broken; the stale
	// settings entry is for the overseer's next look (gt-ih19g6).
	RuleConfigEnvShadowed: flagsAsk,
	// The daemon runs on the config it had, so the edit is not in force: the
	// overseer is woken to fix the file (gt-6frjqf).
	RuleConfigParseFailed: flagsWake,
	// A kept seat past its window holds a pool slot and a worktree while its
	// reason stands: the overseer is woken to act on the reason (gt-l38v7r).
	RuleSandboxSeatKept: flagsWake,
	// A seat with no record of its work is missing from the usage ledger, so
	// its time is uncounted until someone recovers or accounts for it: the
	// overseer is woken (gt-oa16rk).
	RuleSeatEndNoRecord: flagsWake,
	// A rolled-back update leaves the town on the older pair: the overseer is
	// woken to read the failed check before the next roll is due (gt-9odoqa).
	RuleUpdateRolledBack: flagsWake,
	// The roll proceeds on every outcome, so this is what happened rather than a
	// page: the item records the outcome for the overseer's next look
	// (gt-1mqpcb).
	RuleUpdateMaintenance: flagsInfo,
	// A parked update Job launch stops the roll until a newer pair-ready
	// commit, a hand-launched update Job or a daemon restart un-parks it: the
	// overseer is woken to read the failure (gt-we2wrr).
	RuleUpdateJobParked: flagsWake,
	// The overseer is woken while the maintenance flag holds a roll too long (gt-kyhgkv).
	RuleUpdateRollHeld: flagsWake,
	// A sweep hold is listed while it is set; it does not wake the overseer (gt-pp9070).
	RuleSweepHeld: flagsInfo,
	// An update run that ended failed or aborted stops the roll at that outcome
	// and the failed-run hold keeps the same commit from restarting: the
	// overseer is woken to read the failure (gt-7xuvfi).
	RuleUpdateRunFailed: flagsWake,
	// A held bead nobody has released is the overseer's to release or act on:
	// the overseer is woken, so a hold cannot sit forgotten (gt-j669b4.19).
	RuleHoldStale: flagsWake,
	// An adoption or a revert is the weekly step doing its job, and a second
	// refusal is a reading for the overseer's next look: the queue records
	// both rather than waking anyone, the way a drift reading is queued
	// (gt-my0o23, gt-g2dgme).
	RuleStoryPoints: flagsInfo,
	// A guard that cannot read beads is a measurement that stopped, not a
	// failure: the item records that no seat was judged, and it waits for the
	// overseer's next look rather than waking anyone (gt-uor98u).
	RuleOverrunBlind: flagsInfo,
	// A job past its cadence is a record for the overseer's next look; the jobs
	// the town cannot let slip raise job.overdue_wake instead (gt-toiff6).
	RuleJobOverdue: flagsInfo,
	// A job that missed two cadences has done no maintenance the town relies on:
	// the overseer is woken to restart it or find what stopped it (gt-obe5qp).
	RuleJobOverdueWake: flagsWake,
	// A stale, gapped or unreadable extract is a record, not a page: nothing
	// decides on the line itself, and the measure the extract feeds is judged
	// by its own rule, storypoints.drift (gt-my0o23, gt-mi4cem).
	RuleMetricsExtract: flagsInfo,
	// A sandbox pod the scheduler cannot place never starts its agent: the
	// overseer is woken to give it the resources or fix its request (gt-1gtq5g).
	RuleSandboxPending: flagsWake,
	// A running sandbox seat whose transcripts have stopped may have an agent
	// stuck at a prompt, holding its bead: the overseer is woken to read the
	// seat before the overrun bound stops it (gt-oq4ele).
	RuleSandboxSilent: flagsWake,
	// A seat killed for memory stopped mid-work and holds its bead: the
	// overseer is woken to restart it and read what ran past its limit
	// (gt-68u2wx).
	RuleSeatOOM: flagsWake,
	// A stale seat sandbox blocks its seat name for every sling: the overseer
	// is woken to delete the sandbox and free the name (gt-zapy97).
	RuleSeatSandboxStale: flagsWake,
	// A seat no check has reached for five minutes may hold its bead with
	// nothing running on it: the overseer is woken to read the last error and
	// release or restart the seat (gt-q6hafz).
	RuleSeatUnreachable: flagsWake,
	// A finished seat left in recovery costs a seat name, not the town: the
	// queue row is what the overseer reads on its next look, and no run is
	// blocked on the seat name while it goes unread (gt-klpqb3).
	RuleSeatFinishedLingering: flagsAsk,
	// A drift item and its unreadable twin are the estimator's own calibration
	// to look at, not a page: the next retrain is the fix, and the queue is
	// where the overseer reads it (gt-my0o23).
	RuleStoryPointsDrift: flagsAsk,
	// A question is waiting on the operator, or the operator has answered and
	// the overseer has yet to act; both are the overseer's to pick up.
	RuleQuestionNew:      flagsWake,
	RuleQuestionAnswered: flagsWake,
	// A day-old question is a record for the overseer's next look, not a
	// reason to wake it.
	RuleQuestionStale: flagsInfo,
	// A silent overseer cannot be woken by its own queue: the daemon pushes to
	// the person through the configured command instead, so the event itself
	// is a record.
	RuleOverseerSilent: flagsInfo,
	// A refusal is gt done working: the polecat is told and the bead goes
	// back. It needs an operator only if it repeats, which rejected_twice
	// catches.
	RuleRevertRefused: flagsAsk,
	// A post-landing review is queued onto the work bead for the deep review,
	// which writes the review note itself after a green sweep. The rule is
	// info; an item still unreviewed RiskPathPromoteAfter after its landing
	// is promoted to operator_action by RiskPathPromotion.
	RuleRiskPath: flagsInfo,
	// host.disk_warn becomes operator_action after DiskWarnPromoteBeats
	// consecutive heartbeats; the daemon writes that promotion as its own line.
	RuleHostDiskWarn: flagsInfo,
	// The control node's disk raises the same two levels as the town root's:
	// a warning is for the next look, a critical wakes. Unlike host.disk_warn,
	// the node warning is not promoted after a run of heartbeats; the node is
	// re-read every tick and a worsening disk raises the critical itself.
	RuleHostNodeDiskWarn: flagsInfo,
	RuleHostProbe:        flagsInfo,
	// The overrun guard stopped the polecat and handed the bead back itself.
	RuleOverrunStopped: flagsSelf,
	// A stale pin is the patrol's own reading: it asks the overseer to look at
	// why the refresh has not landed, while a landing that stalls already
	// wakes under landing.queue_stuck (gt-01lcq2).
	RuleImagePinsStale: flagsAsk,
	// A read the patrol could not make is a measurement that stopped, not a
	// failure: the next tick retries it, and it is queued for the overseer's
	// next look (gt-01lcq2).
	RuleImagePinsUnreadable: flagsAsk,
	// A refresh bead nobody lands is the landing queue's to move, which
	// landing.queue_stuck wakes for; this item names the bead the pins wait
	// on (gt-01lcq2).
	RuleImagePinsRefreshStuck: flagsAsk,
	// A dead layer is the pin itself no longer pulling rather than a run
	// that failed: the overseer re-pins the image on their next look, so it
	// queues with the other image pin rows and wakes no one (gt-kyomsc).
	RuleImagePinsDeadLayer: flagsAsk,
	// The last runs of a rig were slow for the same reason: the overseer is
	// woken to read the pole package (gt-l0t2tg).
	RuleGateSlow: flagsWake,
	// The gate-run log failing is loud for the same reason: runs go unrecorded
	// until someone reads the error (gt-nwea8n).
	RuleGateRunLog: flagsWake,
	// A throttle read failing for every run of a rig is loud the same way: the
	// counters say nothing about a runner that may be throttled until someone
	// reads why (gt-rqodz6).
	RuleGateThrottle: flagsWake,
	// A drifted cluster is the overseer's next look, not a page: it rolls the
	// cluster or reads the hand edit against the render, and no image roll is
	// blocked while it waits (gt-y705n1).
	RuleClusterDrift: flagsAsk,
	// A compare that could not read is a measurement that stopped, not a
	// failure: it queues beside the drift row, and an unread cluster is not
	// reported as one in step (gt-y705n1).
	RuleClusterDriftUnreadable: flagsAsk,
	// Callers turned away at the gateway's cap are work that did not run, so
	// the operator is woken the way an idle dispatcher wakes it (gt-7oy397).
	RuleBDGatewayCapHit: flagsWake,
	// Calls that could not reach the database are work that did not run in
	// bursts, so they wake the operator as a cap-hit does; the judge holds a
	// single failure below its threshold (gt-g7rdh4).
	RuleBDGatewayUnreachable: flagsWake,
	// Calls the gateway refused are work that did not run, so the operator is
	// woken the way the cap-hit rule wakes it (gt-q0eh0r).
	RuleBdGatewayRefusals: flagsWake,
	// A refused workspace push leaves the whole town's shared copy stale, so
	// the operator is woken the way the unreachable rule wakes it (gt-20kvvn).
	RuleBDGatewayWorkspacePush: flagsWake,
	// Callers turned away at the gateway's cap are work that did not run, so
	// the operator is woken the way an idle dispatcher wakes it (gt-7oy397).
	// A main nobody could judge blocks the landings a red one does: it carries
	// main.red's class, and the overseer is woken to find what the check could
	// not read (gt-glc2yh).
	RuleMainUnknown: flagsWake,
	// A town formula that differs from the binary's copy means the workflow
	// the binary runs is not the one the town's readers see: no run rewrites
	// the file itself, so the overseer is woken to reconcile them (gt-glqv7r).
	RuleFormulasStale: flagsWake,
	// A wrapper the town cannot match to its build may run older code on the
	// host, and nothing updates it by itself: the overseer is woken to run a
	// gt-wrap install (gt-rdzf9x).
	RuleStaleWrapper: flagsWake,
	// A parked duty runs no cycle until someone acknowledges it, so the
	// maintenance it owed stays stopped: the overseer is woken to read the
	// failure and release the duty (gt-79mljv).
	RuleDutyFailed: flagsWake,
	// A store the scheduler skipped was not judged for its sling contexts, so
	// a scheduled run in it may never start: the overseer is woken to read why
	// the directory could not be read (gt-janll6).
	RuleSchedulerStoreUnreadable: flagsWake,
	// Escalation email that cannot go out wakes the operator (gt-iw8i0d).
	RuleNotifyEmailUnconfigured: flagsWake,
	// A heartbeat step that panicked skipped its work for the tick: the overseer
	// is woken to read the panic value (gt-h32bvx).
	RuleHeartbeatStepPanic: flagsWake,
	RuleBirdRejections:     flagsAsk,
	RuleBirdDirectives:     flagsAsk,
	// A heavy bead is the town's own note to rewrite on the overseer's next
	// look, not a page, so it queues without waking (gt-0ark2i).
	RuleBeadEventsHeavy: flagsAsk,
	// An untrusted heavy-writer count is the town's own record to repair, queued
	// for the overseer's next look (gt-ic48c4).
	RuleEventsWeightUnreadable: flagsAsk,
	// A landing queued on a runner is the town's own runner to clear: the
	// overseer is woken to read it (gt-oveazq).
	RuleLandingQueued: flagsWake,
}

// DiskWarnPromoteBeats is how many consecutive heartbeats host.disk_warn must
// hold before it becomes an operator_action that wakes.
const DiskWarnPromoteBeats = 3

// RiskPathPromoteAfter is how long after its landing a risk-path item may stay
// unreviewed before it becomes an operator_action that wakes. A red sweep
// gates the deep review off, so without this an unreviewed landing would stay
// info for good.
const RiskPathPromoteAfter = 3 * time.Hour

// Flags returns the flags of rule, and whether the table has a row for it. An
// unknown rule reads as info and no wake, as a line written before the fields
// existed does.
func Flags(rule string) (RuleFlags, bool) {
	f, ok := ruleFlags[rule]
	if !ok {
		return flagsInfo, false
	}
	return f, true
}

// Rules returns every rule id in the flags table, sorted.
func Rules() []string {
	out := make([]string, 0, len(ruleFlags))
	for r := range ruleFlags {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// kindRules maps a kind to its rule id. The disk kinds are keyed by the item
// instead (RuleFor), because each raises two rules.
var kindRules = map[Kind]string{
	KindRiskPath:                      RuleRiskPath,
	KindRedMain:                       RuleRedMain,
	KindRejectedTwice:                 RuleRejectedTwice,
	KindReviewRejected:                RuleReviewRejected,
	KindEscalation:                    RuleEscalation,
	KindPolecatStall:                  RulePolecatStall,
	KindLandingStuck:                  RuleLandingStuck,
	KindQueueStuck:                    RuleQueueStuck,
	KindDirectPush:                    RuleDirectPush,
	KindSlotHeld:                      RuleSlotHeld,
	KindSlotDeadHolder:                RuleSlotDeadHolder,
	KindBDSlow:                        RuleBDSlow,
	KindTierSweepRed:                  RuleTierSweepRed,
	KindTierSweepStarved:              RuleTierSweepStarved,
	KindTierSweepStuck:                RuleTierSweepStuck,
	KindTierSweepGuardUnreadable:      RuleTierSweepGuardUnreadable,
	KindTierBudgetOver:                RuleTierBudgetOver,
	KindCacheTrimNoOp:                 RuleCacheTrimNoOp,
	KindRevertRefused:                 RuleRevertRefused,
	KindBlockedMail:                   RuleBlockedMail,
	KindOverrunStopped:                RuleOverrunStopped,
	KindScheduledGate:                 RuleScheduledGate,
	KindHostMem:                       RuleHostMemLow,
	KindHostGoCacheTrim:               RuleHostGoCacheTrim,
	KindHostDesktopPrune:              RuleHostDesktopPrune,
	KindHostBeadTablePublish:          RuleHostBeadTablePublish,
	KindHostForgejo:                   RuleHostForgejoDown,
	KindHostForgejoBackup:             RuleHostForgejoBackup,
	KindHostBackupUpload:              RuleHostBackupUpload,
	KindTownStateOmitted:              RuleTownStateOmitted,
	KindHostDeployerCert:              RuleHostDeployerCert,
	KindOMRubric:                      RuleOMRubric,
	KindOutboxUnfiled:                 RuleOutboxUnfiled,
	KindOutboxApplyFailed:             RuleOutboxApplyFailed,
	KindConfigEnvShadowed:             RuleConfigEnvShadowed,
	KindConfigParseFailed:             RuleConfigParseFailed,
	KindHostProbe:                     RuleHostProbe,
	KindQuestionNew:                   RuleQuestionNew,
	KindQuestionAnswered:              RuleQuestionAnswered,
	KindQuestionStale:                 RuleQuestionStale,
	KindOverseerSilent:                RuleOverseerSilent,
	KindDispatchIdle:                  RuleDispatchIdle,
	KindDispatchEmpty:                 RuleDispatchEmpty,
	KindDeployFailed:                  RuleDeployFailed,
	KindReviewBacklog:                 RuleReviewBacklog,
	KindBirdReportStale:               RuleBirdReportStale,
	KindPostLandUnknown:               RulePostLandUnknown,
	KindGreenRef:                      RuleGreenRef,
	KindDoltImageBehind:               RuleDoltImageBehind,
	KindDoltGrantsMissing:             RuleDoltGrantsMissing,
	KindDeployPairReady:               RuleDeployPairReady,
	KindRedHoldHeld:                   RuleRedHold,
	KindIdleUnderHold:                 RuleIdleUnderHold,
	KindDeployPairUnreadable:          RuleDeployPairUnreadable,
	KindDeployPairStuck:               RuleDeployPairStuck,
	KindDeployPairRefused:             RuleDeployPairRefused,
	KindDeployPairGoListDegraded:      RuleDeployPairGoListDegraded,
	KindDeployPairInputListGap:        RuleDeployPairInputListGap,
	KindDeployPairUpstreamWarn:        RuleDeployPairUpstreamWarn,
	KindDeployPairSkew:                RuleDeployPairSkew,
	KindImagesFailed:                  RuleImagesFailed,
	KindImagesUnknown:                 RuleImagesUnknown,
	KindTierSweepImagesRetryExhausted: RuleTierSweepImagesRetryExhausted,
	KindSandboxSeatKept:               RuleSandboxSeatKept,
	KindSeatEndNoRecord:               RuleSeatEndNoRecord,
	KindUpdateRolledBack:              RuleUpdateRolledBack,
	KindUpdateMaintenance:             RuleUpdateMaintenance,
	KindUpdateJobParked:               RuleUpdateJobParked,
	KindUpdateRollHeld:                RuleUpdateRollHeld,
	KindSweepHeld:                     RuleSweepHeld,
	KindUpdateRunFailed:               RuleUpdateRunFailed,
	KindHoldStale:                     RuleHoldStale,
	KindBdGatewayRefusals:             RuleBdGatewayRefusals,
	KindStoryPoints:                   RuleStoryPoints,
	KindOverrunBlind:                  RuleOverrunBlind,
	KindJobOverdue:                    RuleJobOverdue,
	KindMetricsExtract:                RuleMetricsExtract,
	KindSandboxPending:                RuleSandboxPending,
	KindSandboxSilent:                 RuleSandboxSilent,
	KindSeatOOM:                       RuleSeatOOM,
	KindSeatSandboxStale:              RuleSeatSandboxStale,
	KindSeatUnreachable:               RuleSeatUnreachable,
	KindSeatFinishedLingering:         RuleSeatFinishedLingering,
	KindStoryPointsDrift:              RuleStoryPointsDrift,
	KindImagePinsStale:                RuleImagePinsStale,
	KindImagePinsUnreadable:           RuleImagePinsUnreadable,
	KindImagePinsRefreshStuck:         RuleImagePinsRefreshStuck,
	KindImagePinsDeadLayer:            RuleImagePinsDeadLayer,
	KindGateSlow:                      RuleGateSlow,
	KindGateRunLog:                    RuleGateRunLog,
	KindGateThrottleUnread:            RuleGateThrottle,
	KindClusterDrift:                  RuleClusterDrift,
	KindClusterDriftUnreadable:        RuleClusterDriftUnreadable,
	KindBDGatewayCapHit:               RuleBDGatewayCapHit,
	KindBDGatewayUnreachable:          RuleBDGatewayUnreachable,
	KindBDGatewayWorkspacePush:        RuleBDGatewayWorkspacePush,
	KindMainUnknown:                   RuleMainUnknown,
	KindFormulasStale:                 RuleFormulasStale,
	KindStaleWrapper:                  RuleStaleWrapper,
	KindDutyFailed:                    RuleDutyFailed,
	KindSchedulerStoreUnreadable:      RuleSchedulerStoreUnreadable,
	KindNotifyEmailUnconfigured:       RuleNotifyEmailUnconfigured,
	KindHeartbeatStepPanic:            RuleHeartbeatStepPanic,
	KindBirdRejections:                RuleBirdRejections,
	KindBirdDirectives:                RuleBirdDirectives,
	KindBeadEventsHeavy:               RuleBeadEventsHeavy,
	KindEventsWeightUnreadable:        RuleEventsWeightUnreadable,
	KindLandingQueued:                 RuleLandingQueued,
}

// jobOverdueWakePrefix is the key a job that missed two cadences raises under
// job.overdue_wake; every other job-overdue key is the info record (gt-obe5qp).
const jobOverdueWakePrefix = "job-overdue:wake:"

// JobOverdueWakePrefix is the key prefix a job that missed two cadences raises
// under job.overdue_wake, so the daemon that builds the key and the rule that
// reads it share one value (gt-liofkr).
const JobOverdueWakePrefix = jobOverdueWakePrefix

// RuleFor is the rule id of an item. A disk collector's key is its rule
// (host.disk_warn or host.disk_crit, host.node_disk_warn or
// host.node_disk_crit), a job-overdue item whose key starts with
// jobOverdueWakePrefix raises job.overdue_wake, and every other kind has one
// rule. An item of a kind with no rule yields "".
func RuleFor(it Item) string {
	if it.Kind == KindHostDisk || it.Kind == KindHostNodeDisk {
		return it.Key
	}
	if it.Kind == KindJobOverdue && strings.HasPrefix(it.Key, jobOverdueWakePrefix) {
		return RuleJobOverdueWake
	}
	return kindRules[it.Kind]
}

// EffectiveHandled returns the handled value of e, reading a line written
// before the field existed as info.
func (e Event) EffectiveHandled() Handled {
	if e.Handled == "" {
		return HandledInfo
	}
	return e.Handled
}
