package attention

import "strings"

// Owner is who has to act on an item: the human, or an agent that can resolve
// it without one. The dashboard tags every row with it and the push channel
// reads it, so one rule decides both what a reader sees and what wakes the
// human.
type Owner string

// The owners.
const (
	// OwnerOperator is the human — the operator: the item waits on a decision or
	// an action only they can take.
	OwnerOperator Owner = "operator"
	// OwnerOverseer is an agent: it triages the item itself. An escalation reaches
	// the human only by what its route sends when it is filed (email).
	OwnerOverseer Owner = "overseer"
)

// HumanAddress is the address the human's own session escalates from. The mail
// router resolves @overseer to the person (internal/mail/router.go), and an
// escalation filed from the town root, with no GT_ROLE and no GT_POLECAT, is
// sent as "overseer" too (internal/cmd/mail_identity.go).
const HumanAddress = "overseer"

// ruleOwners is the owner table: one row per rule in rules.go, and the one
// place that decides whether an item waits on the human or on the overseer.
// Every rule has a row — TestEveryRuleHasAnOwner fails for a rule added to the
// flags table without one — so the fallback below answers only for a rule this
// binary has never seen, one a newer daemon wrote.
//
// The three rules a row cannot decide alone are noted at their rows:
// escalation.open reads the escalation (EscalationOwner), and the two question
// states belong to whoever owes the next move, which the row states.
var ruleOwners = map[string]Owner{
	// A question is filed for the human to answer. question.answered is the
	// overseer's: the human has answered it, and the overseer owes the next
	// move, so handing it back to the human would be a row nobody can clear.
	RuleQuestionNew:      OwnerOperator,
	RuleQuestionStale:    OwnerOperator,
	RuleQuestionAnswered: OwnerOverseer,
	// The physical machine, and the services outside the town that run on it:
	// no agent frees disk or memory, or restarts the stack containers or the
	// Forgejo instance every landing waits on.
	RuleHostDiskWarn:     OwnerOperator,
	RuleHostDiskCrit:     OwnerOperator,
	RuleHostNodeDiskWarn: OwnerOperator,
	RuleHostNodeDiskCrit: OwnerOperator,
	RuleHostMemLow:       OwnerOperator,
	RuleHostForgejoDown:  OwnerOperator,
	RuleHostProbe:        OwnerOperator,
	// The Go cache trim is the town's own maintenance to restart or repair
	// before a person is woken.
	RuleHostGoCacheTrim: OwnerOverseer,
	// The Mac test run is the town's own test duty to repair before a person is
	// woken.
	RuleHostMacTests: OwnerOverseer,
	// The Docker Desktop cleanup is the town's own maintenance to restart or
	// repair before a person is woken.
	RuleHostDesktopPrune: OwnerOverseer,
	// A failed or stale bead-table publish is the town's own publisher to repair
	// before a person is woken.
	RuleHostBeadTablePublish: OwnerOverseer,
	// A failed or stale dump is the town's own backup to rerun and verify
	// before a person is woken.
	RuleHostForgejoBackup: OwnerOverseer,
	// The town's own backup upload, rerun before a person is woken.
	RuleHostBackupUpload: OwnerOverseer,
	// The town's own nightly backup, rerun before a person is woken.
	RuleTownStateOmitted: OwnerOverseer,
	// A deployer certificate near expiry is the town's own credential, so the
	// overseer handles it before a person is woken.
	RuleHostDeployerCert: OwnerOverseer,
	// A rig's rubric is the town's own config to fix: the overseer adds the
	// missing criteria before a person is woken.
	RuleOMRubric: OwnerOverseer,
	// A seat's lost escalation is the overseer's to triage before a person is
	// woken.
	RuleOutboxUnfiled:     OwnerOverseer,
	RuleOutboxApplyFailed: OwnerOverseer,
	// A silent overseer cannot wake itself; the daemon pushes to the human
	// instead.
	RuleOverseerSilent: OwnerOperator,
	// Rework through the second rejection is routine; the overseer decides what
	// a bead that keeps failing becomes (a rework brief, a waiver, a split). An
	// escalation the third rejection raises that the overseer cannot settle
	// reaches the human through EscalationOwner.
	RuleRejectedTwice: OwnerOverseer,
	// The first om refusal of a bead wakes the overseer, which relays the
	// findings to the bird that owns the bead the same hour.
	RuleReviewRejected: OwnerOverseer,
	// An escalation is the human's only when the overseer cannot resolve it, and
	// only the escalation says whether that is so. EscalationOwner reads that
	// off it; this row is the family default, for the escalation.open item that
	// carries no raiser, and is the one owner a row corrects per item rather
	// than reads off the table.
	RuleEscalation: OwnerOverseer,
	// Everything below is the town looking after itself: a landing, a polecat,
	// a schedule or the host's own dispatch, which the overseer triages first.
	RuleRiskPath:         OwnerOverseer,
	RuleRedMain:          OwnerOverseer,
	RulePolecatStall:     OwnerOverseer,
	RuleLandingStuck:     OwnerOverseer,
	RuleQueueStuck:       OwnerOverseer,
	RuleDirectPush:       OwnerOverseer,
	RuleSlotHeld:         OwnerOverseer,
	RuleSlotDeadHolder:   OwnerOverseer,
	RuleBDSlow:           OwnerOverseer,
	RuleTierSweepRed:     OwnerOverseer,
	RuleTierSweepStarved: OwnerOverseer,
	RuleTierSweepStuck:   OwnerOverseer,
	// A guard read the sweep could not make defers the cycle: the overseer
	// triages it, and the cluster access the read needs is the operator's to
	// grant.
	RuleTierSweepGuardUnreadable: OwnerOverseer,
	RuleTierBudgetOver:           OwnerOverseer,
	RuleRevertRefused:            OwnerOverseer,
	RuleBlockedMail:              OwnerOverseer,
	RuleOverrunStopped:           OwnerOverseer,
	RuleDispatchIdle:             OwnerOverseer,
	// An empty queue is the overseer's to find work for.
	RuleDispatchEmpty: OwnerOverseer,
	// A deploy that did not ship is work, not a decision: the overseer re-runs
	// it or finds what stopped it, and the operator hears about it only if it
	// stays failed.
	RuleDeployFailed: OwnerOverseer,
	// A review queue is the overseer's to work down.
	RuleReviewBacklog: OwnerOverseer,
	// A late report is chased by the overseer, which the birds answer to.
	RuleBirdReportStale: OwnerOverseer,
	// A silent post-land check is a missing CI run or a mismatched context
	// name: the overseer looks at the workflow before a person is woken.
	RulePostLandUnknown: OwnerOverseer,
	// A trim that left its claim over the cap is the town's own maintenance to
	// look at: the overseer chases the image or the Job, and the person hears
	// about it only if the disk itself fills.
	RuleCacheTrimNoOp: OwnerOverseer,
	// A green ref the image build cannot read is the sweeper's own repository
	// and remote to look at before it reaches a person.
	RuleGreenRef: OwnerOverseer,
	// A Dolt image behind the newest release is the town's own container to
	// pull, which the overseer chases before a person is woken.
	RuleDoltImageBehind: OwnerOverseer,
	// A missing grant is the town's own database access to repair, which the
	// overseer does before a person is woken.
	RuleDoltGrantsMissing: OwnerOverseer,
	// A pair ready to roll is the overseer's to act on: the wake names the pair
	// and the commit it is for.
	RuleDeployPairReady: OwnerOverseer,
	// Lifting the red hold is the overseer's before a person is woken: it fixes
	// what set the hold and starts dispatch again.
	RuleRedHold: OwnerOverseer,
	// The overseer owns the cure unless the operator reserved it in words: an
	// idle hold is lifted by the overseer before a person is woken.
	RuleIdleUnderHold: OwnerOverseer,
	// A pair check that cannot read is the overseer's to look at: while it is
	// broken, no roll is reported as ready.
	RuleDeployPairUnreadable: OwnerOverseer,
	// A pair unpublished past the stuck bound is the town's own image build to
	// start or repair: the overseer acts on it before a person is woken.
	RuleDeployPairStuck: OwnerOverseer,
	// A pair the pre-swap check refused is the town's own update to fix: the
	// overseer finds what failed the check before a person is woken.
	RuleDeployPairRefused:        OwnerOverseer,
	RuleDeployPairGoListDegraded: OwnerOverseer,
	// An input list missing imported directories is the town's own list to
	// update: the item names the file, and the overseer fixes it before a
	// person is woken.
	RuleDeployPairInputListGap: OwnerOverseer,
	// The recovery source of docker-mirror missing a checkout is the town's own
	// image build input to fix, which the overseer does before a person is
	// woken.
	RuleDeployPairUpstreamWarn: OwnerOverseer,
	// A pair whose bd schema level the database does not carry is the town's own
	// pin or migration to fix: the overseer acts on it before a person is woken.
	RuleDeployPairSkew: OwnerOverseer,
	// A green commit whose image build failed is the town's own workflow to
	// look at: the overseer re-runs it or finds what stopped it before a person
	// is woken.
	RuleImagesFailed: OwnerOverseer,
	// A green commit whose build status could not be read is the overseer's to
	// look at, the same as the unreadable pair check.
	RuleImagesUnknown: OwnerOverseer,
	// A green commit whose images build outlived every early re-run is the
	// town's own workflow to look at, the same as its first failure: the
	// overseer re-runs it or finds what stopped it before a person is woken.
	RuleTierSweepImagesRetryExhausted: OwnerOverseer,
	// A stale daemon.env entry the container shadows is the overseer's to
	// remove from settings; the person is not woken for it.
	RuleConfigEnvShadowed: OwnerOverseer,
	// The settings file is the overseer's to fix, the same as the stale
	// daemon.env entry above.
	RuleConfigParseFailed: OwnerOverseer,
	// A kept sandbox seat is the town's own seat to look at: the overseer reads
	// the keep reason and acts on it before a person is woken.
	RuleSandboxSeatKept: OwnerOverseer,
	// A seat with no record of its work is the town's own ledger to repair: the
	// overseer finds the record or accepts the loss before a person is woken.
	RuleSeatEndNoRecord: OwnerOverseer,
	// A rolled-back update is the overseer's to read: it names the failed check
	// and decides whether the roll is tried again.
	RuleUpdateRolledBack: OwnerOverseer,
	// Maintenance left undone before a roll is the overseer's to read: it finds
	// what stopped it before the next roll.
	RuleUpdateMaintenance: OwnerOverseer,
	// A parked update Job launch is the overseer's to read: it names the
	// failure, and one of three events un-parks the roll.
	RuleUpdateJobParked: OwnerOverseer,
	// A roll the maintenance flag holds too long is the overseer's to release.
	RuleUpdateRollHeld: OwnerOverseer,
	// A person's sweep hold is the overseer's to read or release while it is set,
	// and its unreadable record is the town's own file to look at.
	RuleSweepHeld: OwnerOverseer,
	// A failed or aborted update run is the overseer's to read: it names the
	// outcome, the step and the detail, and decides whether the roll is tried
	// again.
	RuleUpdateRunFailed: OwnerOverseer,
	// A stale hold is the overseer's to release: it reads the hold's reason and
	// releases the label or closes the bead.
	RuleHoldStale: OwnerOverseer,
	// The gateway refused calls: the overseer finds the caller that was turned
	// away and why before a person is woken.
	RuleBdGatewayRefusals: OwnerOverseer,
	// A story-point weights change is the town's own estimator to watch: the
	// overseer reads why a weight moved by itself, or why adoption keeps
	// refusing, before a person is woken.
	RuleStoryPoints: OwnerOverseer,
	// A guard that cannot read beads is the town's own dependency to look at:
	// the overseer finds what bd could not answer before a person is woken.
	RuleOverrunBlind: OwnerOverseer,
	// An overdue job is the town's own maintenance to restart or repair before a
	// person is woken, and its waking twin is the same job.
	RuleJobOverdue:     OwnerOverseer,
	RuleJobOverdueWake: OwnerOverseer,
	// A stale, gapped or unreadable metrics extract is the town's own run to
	// look at: the overseer reads why the extract stopped or what its read could
	// not see before a person is woken.
	RuleMetricsExtract: OwnerOverseer,
	// A sandbox pod the scheduler cannot place is the town's own pool to look
	// at: the overseer gives the pod what its request needs, or lowers the
	// request, before a person is woken.
	RuleSandboxPending: OwnerOverseer,
	// A silent sandbox seat is the town's own seat to look at: the overseer
	// reads whether its agent is working or stuck before a person is woken.
	RuleSandboxSilent: OwnerOverseer,
	// A seat killed for memory is the town's own seat to restart and to read
	// why it ran past its limit, before a person is woken.
	RuleSeatOOM: OwnerOverseer,
	// A stale seat sandbox is the town's own gateway object to delete before a
	// person is woken: the overseer frees the seat name it blocks.
	RuleSeatSandboxStale: OwnerOverseer,
	// An unreadable seat is the town's own seat to look at: the overseer reads
	// the last error and restarts or releases it.
	RuleSeatUnreachable: OwnerOverseer,
	// A drifted estimator is the town's own model to watch: the overseer reads
	// the reading and starts the retrain, or finds what stopped the extract.
	RuleStoryPointsDrift: OwnerOverseer,
	// The image pins are the town's own pin file to keep current: the overseer
	// reads why a refresh has not landed, or what the pin read could not see.
	RuleImagePinsStale:        OwnerOverseer,
	RuleImagePinsUnreadable:   OwnerOverseer,
	RuleImagePinsRefreshStuck: OwnerOverseer,
	// A layer the registry no longer serves is the town's own pin file to
	// move: the overseer re-pins the image to one the registry still hands
	// out.
	RuleImagePinsDeadLayer: OwnerOverseer,
	// A slow gate is the town's own run to look at: the overseer reads the pole
	// package and the tier seconds before a person is woken.
	RuleGateSlow: OwnerOverseer,
	// A failing gate-run log is the town's own file to read and repair: the
	// overseer reads the error before a person is woken.
	RuleGateRunLog: OwnerOverseer,
	// A throttle nobody could read is the town's own read to unblock: the
	// overseer reads why the counters were not taken before a person is woken.
	RuleGateThrottle: OwnerOverseer,
	// A finished seat left in the walk is the town's own seat to end: the
	// overseer reads why the end did not happen and ends it.
	RuleSeatFinishedLingering: OwnerOverseer,
	// A drifted cluster is the town's own deploy to put back in step: the
	// overseer rolls it or reads the hand edit against the render.
	RuleClusterDrift: OwnerOverseer,
	// An unreadable cluster is the town's own read to unblock: the overseer
	// finds the grant or the object the compare could not read before a person
	// is woken.
	RuleClusterDriftUnreadable: OwnerOverseer,
	// A gateway at its cap is the town's own bd load to look at: the overseer
	// finds the caller that held the slots before a person is woken.
	RuleBDGatewayCapHit: OwnerOverseer,
	// Calls that could not reach the database are the town's own bd path to
	// look at: the overseer finds what the gateway or Dolt could not answer
	// before a person is woken.
	RuleBDGatewayUnreachable: OwnerOverseer,
	// A refused workspace push leaves the town's shared bd copy stale: the
	// overseer reads the push error and retries it before a person is woken.
	RuleBDGatewayWorkspacePush: OwnerOverseer,
	// A gateway at its cap is the town's own bd load to look at: the overseer
	// finds the caller that held the slots before a person is woken.
	// A gateway at its cap is the town's own bd load to look at: the overseer
	// finds the caller that held the slots before a person is woken.
	// An unjudged main is the town's own check to unblock: the overseer finds
	// what the red-main run could not read before a person is woken.
	RuleMainUnknown: OwnerOverseer,
	// A town formula that differs from the binary's embedded copy is the
	// town's own file to reconcile with the binary: the overseer moves one
	// side or re-reads why they diverged before a person is woken.
	RuleFormulasStale: OwnerOverseer,
	// A Mac wrapper the town cannot match to its build is the town's own
	// install to refresh: the overseer runs a gt-wrap install or reads why the
	// wrapper records no commit before a person is woken.
	RuleStaleWrapper: OwnerOverseer,
	// A duty parked after a failed cycle is the town's own maintenance to look
	// at: the overseer reads the failure and releases the duty before a person
	// is woken.
	RuleDutyFailed: OwnerOverseer,
	// A store the scheduler skipped is the town's own directory to read: the
	// overseer finds why it could not be read before a person is woken.
	RuleSchedulerStoreUnreadable: OwnerOverseer,
	// Only the operator can give the escalation email its credential.
	RuleNotifyEmailUnconfigured: OwnerOperator,
	// A heartbeat step that panicked is the overseer's to read: the panic value
	// names the step to look at before the next tick runs it again.
	RuleHeartbeatStepPanic: OwnerOverseer,
	// A bird over the rejection line is the overseer's to act on.
	RuleBirdRejections: OwnerOverseer,
	// A bird that has not read the build rules is the overseer's to tell.
	RuleBirdDirectives: OwnerOverseer,
	// A bead writing over 5 MB of events a day is the town's own note to
	// rewrite, so the overseer fixes it before a person is woken.
	RuleBeadEventsHeavy: OwnerOverseer,
	// An untrusted events-weight count is the town's own record to repair, so
	// the overseer fixes it before a person is woken.
	RuleEventsWeightUnreadable: OwnerOverseer,
	// A landing queued on a runner is the town's own queue to clear, which the
	// overseer does before a person is woken.
	RuleLandingQueued: OwnerOverseer,
}

// humanFamilies are the rule families the table gives the human as a whole:
// host readings and escalations. They answer for a rule the table has no row
// for, so a host or escalation rule a newer daemon writes reaches the human's
// panel rather than the overseer's. escalation.open is the one row that
// overrides its own family, because only the escalation says who raised it
// (EscalationOwner).
var humanFamilies = []string{"host.", "escalation."}

// RuleOwner returns the owner of rule. A rule the table has no row for reads by
// its family: a host reading or an escalation is the human's, and everything
// else is the overseer's, as a line written before the owner table existed
// reads. A newer daemon's host rule that fell to the overseer would be a
// reading about the machine nothing wakes the person for, which is why the
// families are not all read the same way.
func RuleOwner(rule string) Owner {
	if o, ok := ruleOwners[rule]; ok {
		return o
	}
	for _, family := range humanFamilies {
		if strings.HasPrefix(rule, family) {
			return OwnerOperator
		}
	}
	return OwnerOverseer
}

// EscalationOwner returns the owner of an escalation raised by the address
// escalatedBy: the human's when the human's own session raised it, since only
// the human decides what reaches the human, and the overseer's when a polecat,
// a crew session or the daemon raised it, which the overseer triages first.
func EscalationOwner(escalatedBy string) Owner {
	if IsHumanAddress(escalatedBy) {
		return OwnerOperator
	}
	return OwnerOverseer
}

// IsHumanAddress reports whether an agent address names the human's own
// session, the one session that speaks for the person.
func IsHumanAddress(address string) bool {
	address = strings.TrimSpace(address)
	return address == HumanAddress || strings.HasSuffix(address, "/"+HumanAddress)
}
