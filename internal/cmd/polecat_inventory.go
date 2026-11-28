package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
)

const polecatSessionKeySep = "\x00"

// polecatSessionSet indexes live polecat sessions by rig and polecat name.
// Created is only populated when the set was built with a session lister (see
// newPolecatSessionSetFromNames); a seat's agent comes from its intent record,
// never from the session.
type polecatSessionSet map[string]polecatSessionEntry

type polecatSessionEntry struct {
	Name    string
	Created time.Time
}

type polecatInventoryItem struct {
	Rig   string
	Name  string
	Agent string
	// Spawning is the spawn grace verdict (see polecatSpawnFacts): work is
	// assigned, no session is live yet, and the agent bead is still inside its
	// startup window — so this polecat is starting up, not stalled.
	Spawning bool
	State    polecat.State
	Issue    string
	// MRID/MRStatus are the polecat's merge request as resolved by one bulk
	// rig-wide join (see polecatMRIndex). MRID is empty when the rig has no MR
	// for this polecat at all — MRStatus is then empty too, not "missing".
	MRID           string
	MRStatus       string
	CleanupStatus  string
	ActiveMR       string
	Branch         string
	SessionRunning bool
	SessionName    string
	Disposition    polecat.WorkstateDisposition
	// CleanupStatusSource/GitStateSource/GitStateReason are the provenance of
	// the two cleanup inputs above, copied from Disposition: cleanup_status is
	// always a recorded hint, while the git facts are live whenever a probe ran
	// (see polecat.CleanupStatusSourceRecorded / polecat.GitStateSource*).
	CleanupStatusSource string
	GitStateSource      string
	GitStateReason      string
}

// polecatInventoryEnv carries the per-rig facts the list path has and the
// capacity path does not: one rig-wide merge-request index, the agent-bead
// facts the spawn grace is measured against, and the seat's agent. The zero
// value means "no MR source, no grace, no agent" and reproduces the
// pre-gt-2540 states.
type polecatInventoryEnv struct {
	MRs polecatMRIndex
	// Agent is the agent the seat's intent record names — the one source for a
	// seat's facts — read by polecatListInventoryEnv. The capacity path passes
	// the zero value: it reports counts, not rows, and names no agent.
	Agent string
	Spawn polecatSpawnFacts
	// WorktreePath is the polecat's git worktree, probed live so the reuse
	// verdict re-derives from measured git state instead of the recorded
	// cleanup_status hint (claude-41j.1 D9). Empty means "no live probe" — the
	// recorded hint stays authoritative, which is what the counts-only capacity
	// projection (applyAgentFieldsToCapacitySnapshot) wants: it reports counts,
	// not reuse decisions, so it must not pay a git subprocess per polecat on
	// the admission path. Falling back to the recorded hint there errs *toward*
	// recovery-blocked, i.e. it under-reports free slots rather than
	// over-admitting; the actual reuse gate (Manager.ReuseDecisionForPolecat)
	// does probe.
	WorktreePath string
	// RigPath is the seat's rig root, whose config names the branch its
	// landings target. Empty leaves the landed probe reading the remote's
	// HEAD, which is the wrong branch wherever the rig configures another.
	RigPath string
	// GitProbeLocalOnly drops the network from the worktree probe: branch
	// preservation is read from the rig's local remote-tracking refs instead of
	// an ls-remote against the remote. The list path sets it, because it pays
	// this probe once per seat and status consumers poll it — an ls-remote per
	// seat is what pushed `gt polecat list --all` past 90s (gt-8q0s). It is a
	// cost trade, not a verdict vocabulary: both probes judge the same facts
	// and differ only in the branch tip they judge, so they disagree in both
	// directions wherever this clone's refs drift from the remote (gt-dt0k).
	// Before setting this for a caller whose verdict gates a single
	// irreversible action, read git.BranchPreservationStatusLocal — it states
	// where that boundary falls.
	GitProbeLocalOnly bool
	// probe measures WorktreePath; nil means probePolecatWorktree. Tests set
	// it to canned states so the verdict runs without a repository.
	probe func(worktreePath string, localOnly bool) polecat.LiveGitState
	// SandboxSeat answers the git state of a sandbox seat from the gateway,
	// since its host worktree is a stale leftover; nil — the zero value, and
	// what the capacity path passes — leaves every seat to the worktree probe
	// (gt-a0x2w).
	SandboxSeat sandboxSeatProbe
	// openWorkLanded opens the repository the landed probe reads; nil means
	// the worktree's own git. Tests set it to a modeled repository.
	openWorkLanded workLandedOpener
	// IssueSource resolves the bead ids this seat's facts depend on: the ones
	// the active_mr policy looks up (the MR itself and its source issue), and
	// the bead a hook_bead reference names. Nil — the zero value, and what the
	// capacity path passes — leaves both reading the same fail-closed
	// "status=unverified" they read before there was a source at all, so
	// admission still pays no beads call per polecat.
	IssueSource polecat.IssueReader
	// Parked is the refusal reason when the polecat carries an agentpause
	// marker (polecat.ParkedReuseBlocker), empty when it does not. A parked
	// slot is skipped by the reuse path (gt-0r29l), so the verdict must not
	// advertise it as reusable (gt-q6nrm). Both the list and the capacity
	// projection read the marker — it is a file read, not a subprocess.
	Parked string
}

// polecatActiveMRReader resolves the active_mr policy's two lookups from the
// two places that actually hold them: the rig-wide merge-request index for MR
// ids, the rig's beads database for everything else (a source issue).
//
// MRs are ephemeral wisps — a per-polecat `bd show` finds them unreliably,
// which is why the index exists — while a source issue is an ordinary bead only
// the database has. An index that never loaded answers nothing rather than
// "gone": "the queue does not have it" is a claim only a queue that was read
// can make, and the policy fails closed on an error.
type polecatActiveMRReader struct {
	index polecatMRIndex
	bd    polecat.IssueReader
}

func (r polecatActiveMRReader) Show(issueID string) (*beads.Issue, error) {
	if mr := r.index.byID[issueID]; mr != nil {
		return mr, nil
	}
	if !r.index.loaded {
		return nil, errPolecatMRIndexUnreadable
	}
	if r.bd != nil {
		return r.bd.Show(issueID)
	}
	return nil, beads.ErrNotFound
}

// errPolecatMRIndexUnreadable reports a merge-request index that was never
// read. It is deliberately not beads.ErrNotFound: the active_mr policy treats
// "not found" as "the MR wisp is gone", and a queue nobody managed to read
// cannot say that.
var errPolecatMRIndexUnreadable = errors.New("rig merge-request index was not read")

// landedProbe supplies the active_mr policy's git evidence for a gone-or-closed
// MR: the polecat's work already contained in the integration branch on origin.
// A run with no worktree to measure (the counts-only capacity projection)
// returns nil, which the policy reads as "no evidence" without spawning git.
func (e polecatInventoryEnv) landedProbe(branch string) polecat.LandedEvidenceProbe {
	if strings.TrimSpace(e.WorktreePath) == "" {
		return nil
	}
	worktree := e.WorktreePath
	return func() polecat.LandedEvidence { return polecat.ProbeWorkLandedOnRef(worktree, branch, "origin") }
}

// polecatSpawnFacts dates the agent bead's most recent write. SpawnGrace
// compares it against the window the town's witness thresholds give a starting
// session (HeartbeatStartupGrace, default 5m).
type polecatSpawnFacts struct {
	UpdatedAt time.Time
	Grace     time.Duration
	Now       time.Time
}

// spawning reports whether this polecat's agent bead still reads as starting up.
func (f polecatSpawnFacts) spawning(agentState string) bool {
	return polecat.SpawnGrace(agentState, f.UpdatedAt, f.Now, f.Grace)
}

type polecatActiveWorkEvidence struct {
	BlocksCleanup        bool
	RequiresRestart      bool
	CountsTowardCapacity bool
	Blocker              string
	AssignedIssue        string
	// Submitted: the assigned issue is gt:ready-to-land. gt done ended the
	// session on purpose, so a dead session is state submitted, not stalled
	// (gt-obbx2).
	Submitted bool
}

func newPolecatSessionSet(reg *session.PrefixRegistry, sessionNames []string) polecatSessionSet {
	return newPolecatSessionSetFromNames(reg, nil, sessionNames)
}

// newPolecatSessionSetFromNames indexes sessions by rig/polecat and, when a
// lister is supplied, records when each session was created. A seat's agent is
// not read from the session: the intent record is its one source (see
// polecatSeatAgent), so a sandbox seat whose environment the host cannot read
// still names one. Callers that only need liveness (capacity) pass a nil
// lister and skip the per-session tmux reads. reg supplies the rig prefixes
// session names are parsed with.
func newPolecatSessionSetFromNames(reg *session.PrefixRegistry, t sessionLister, sessionNames []string) polecatSessionSet {
	sessions := make(polecatSessionSet, len(sessionNames))
	for _, sessionName := range sessionNames {
		rigName, polecatName, ok := parsePolecatSessionName(reg, sessionName)
		if !ok {
			continue
		}
		entry := polecatSessionEntry{Name: sessionName}
		if t != nil {
			if created, err := t.GetSessionCreatedTime(sessionName); err == nil {
				entry.Created = created
			}
		}
		sessions[polecatSessionKey(rigName, polecatName)] = entry
	}
	return sessions
}

// loadPolecatSessionSet lists live sessions once and enriches every polecat
// session with its creation time.
func loadPolecatSessionSet(reg *session.PrefixRegistry, t sessionLister) (polecatSessionSet, error) {
	names, err := t.ListSessions()
	if err != nil {
		return nil, err
	}
	return newPolecatSessionSetFromNames(reg, t, names), nil
}

func (s polecatSessionSet) lookup(rigName, polecatName string) (string, bool) {
	entry, ok := s.session(rigName, polecatName)
	return entry.Name, ok
}

func (s polecatSessionSet) session(rigName, polecatName string) (polecatSessionEntry, bool) {
	if s == nil {
		return polecatSessionEntry{}, false
	}
	entry, ok := s[polecatSessionKey(rigName, polecatName)]
	return entry, ok
}

// polecatsForRig returns the names of rigName's polecats that have a session,
// sorted. The set parsed each session name when it was built, so callers need
// no prefix registry to recover the polecat.
func (s polecatSessionSet) polecatsForRig(rigName string) []string {
	if len(s) == 0 {
		return nil
	}
	var names []string
	keyPrefix := rigName + polecatSessionKeySep
	for key := range s {
		if polecatName, ok := strings.CutPrefix(key, keyPrefix); ok {
			names = append(names, polecatName)
		}
	}
	sort.Strings(names)
	return names
}

func polecatSessionKey(rigName, polecatName string) string {
	return rigName + polecatSessionKeySep + polecatName
}

// hookBeadDispositionForInventory resolves a hook_bead reference through the
// shared ClassifyHookBead policy, so the list's reading of a hook cannot drift
// from check-recovery's or the reuse gate's (gt-eqiid).
//
// A nil source skips the lookup and answers fail-closed with the wording this
// path used before it could resolve anything. That is the counts-only capacity
// projection's case: it is a capacity question, not a reuse decision, and
// paying a beads call per polecat on the admission path is exactly what
// polecatListInventoryEnv exists to avoid.
// assignedBeadTerminalForInventory reports whether the bead a seat is assigned
// to is terminal, the fact that lets the classifier stop counting a finished
// seat's leftover commits against dispatch capacity (gt-b9ud0).
//
// The bead is the one agentSourceIssueHint names — the live assigned issue,
// else the source-issue hint the agent bead records — the same resolution the
// reuse gate (Manager.workstateInputForPolecat) and the active_mr policy use,
// so no two readers disagree about which bead "assigned" means. A live assigned
// issue is non-terminal by construction (assessPolecatAssignedIssueWork drops
// terminal beads), and a hint that is the hook reference reuses the hook lookup
// this seat's caller already made; only a distinct recorded hint costs a read.
// With no issue source — the counts-only capacity projection — terminality is
// unproven and the answer is false, the fail-closed side for an accounting
// change.
func assignedBeadTerminalForInventory(source polecat.IssueReader, itemIssue string, fields *beads.AgentFields, hookBead string, hookDisposition polecat.HookBeadDisposition) bool {
	if source == nil || itemIssue != "" {
		return false
	}
	hint := agentSourceIssueHint(itemIssue, fields)
	switch {
	case hint == "":
		return false
	case hint == hookBead:
		return hookDisposition.Terminal
	}
	issue, err := source.Show(hint)
	if err != nil || issue == nil {
		return false
	}
	return beads.IssueStatus(issue.Status).IsTerminal()
}

func hookBeadDispositionForInventory(source polecat.IssueReader, hookBead string) polecat.HookBeadDisposition {
	if source == nil {
		return polecat.HookBeadDisposition{Blocker: "hook_bead=" + hookBead + " status=unverified"}
	}
	// An empty hook is safe whatever the source holds, so it is classified
	// without a bd show of the empty id (gt-9bjd3: one per idle polecat).
	if hookBead == "" {
		return polecat.ClassifyHookBead("", nil, nil)
	}
	issue, err := source.Show(hookBead)
	return polecat.ClassifyHookBead(hookBead, issue, err)
}

// polecatHookBatchReader is the bead client the list path reads hook beads
// through: one Show for a single id, and ShowMultiple for a rig's ids at once.
type polecatHookBatchReader interface {
	polecat.IssueReader
	ShowMultiple(ids []string) (map[string]*beads.Issue, error)
}

// polecatHookIssues serves a rig's bead lookups from one batched read
// (gt-9bjd3). The seats used to Show each polecat's hook, active MR and source
// issue one id at a time, one bd process per polecat. An id the batch returned
// is answered from memory. Any other id goes to source: a batch can skip an id
// it did answer for, so absence from the batch is never read as not found. A
// missing id costs one read; a found id costs none. A failed batch sends every
// id to source, as before.
type polecatHookIssues struct {
	source polecat.IssueReader
	issues map[string]*beads.Issue
}

// newPolecatHookIssues reads hookIDs in one ShowMultiple call. Duplicates and
// empty ids cost nothing: the batch is over distinct non-empty ids only.
func newPolecatHookIssues(batch polecatHookBatchReader, hookIDs []string) polecatHookIssues {
	h := polecatHookIssues{source: batch}
	distinct := make(map[string]bool, len(hookIDs))
	for _, id := range hookIDs {
		if id != "" {
			distinct[id] = true
		}
	}
	if len(distinct) == 0 {
		return h
	}
	ids := make([]string, 0, len(distinct))
	for id := range distinct {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	issues, err := batch.ShowMultiple(ids)
	if err != nil {
		return h
	}
	h.issues = issues
	return h
}

func (h polecatHookIssues) Show(id string) (*beads.Issue, error) {
	if issue, ok := h.issues[id]; ok {
		return issue, nil
	}
	return h.source.Show(id)
}

func buildPolecatInventoryItem(rigName, polecatName string, fields *beads.AgentFields, activeWork *beads.Issue, sessions polecatSessionSet, env polecatInventoryEnv) polecatInventoryItem {
	return buildPolecatInventoryItemFromEvidence(rigName, polecatName, fields, assessPolecatAssignedIssueWork(activeWork), sessions, env)
}

func buildPolecatInventoryItemFromEvidence(rigName, polecatName string, fields *beads.AgentFields, activeWorkEvidence polecatActiveWorkEvidence, sessions polecatSessionSet, env polecatInventoryEnv) polecatInventoryItem {
	entry, running := sessions.session(rigName, polecatName)
	item := polecatInventoryItem{
		Rig:            rigName,
		Name:           polecatName,
		Agent:          env.Agent,
		State:          polecat.StateIdle,
		SessionRunning: running,
		SessionName:    entry.Name,
	}

	agentState := ""
	if fields != nil {
		agentState = strings.TrimSpace(fields.AgentState)
		item.MRID, item.MRStatus = env.MRs.statusFor(fields.ActiveMR, polecatName)
	}
	spawning := env.Spawn.spawning(agentState)
	item.Spawning = spawning

	facts := polecat.WorkstateFacts{State: polecat.StateIdle, HookBeadSafe: true}
	if fields != nil {
		// gt-ui2x: the bead was actually read here — see
		// ResolveIgnoreCleanupStatus's agentBeadRead/liveGitProbeRan branch.
		// Without this, a missing cleanup_status that the reuse gate
		// (Manager.WorkstateDispositionForPolecat) has cleared would still
		// display as NEEDS_RECOVERY here.
		facts.AgentBeadRead = true
		item.CleanupStatus = strings.TrimSpace(fields.CleanupStatus)
		item.ActiveMR = strings.TrimSpace(fields.ActiveMR)
		item.Branch = strings.TrimSpace(fields.Branch)
		switch beads.AgentState(strings.TrimSpace(fields.AgentState)) {
		case beads.AgentStateDone:
			item.State = polecat.StateDone
		}
		facts.CleanupStatus = polecat.CleanupStatus(item.CleanupStatus)
		facts.PushFailed = fields.PushFailed
		facts.MRFailed = fields.MRFailed
		facts.Branch = item.Branch
		facts.ActiveMR = item.ActiveMR
	}

	// claude-41j.1 D9: measure the worktree before deciding anything that
	// depends on git, so the verdict (and the review-needed rewrite below)
	// re-derives from live state. The recorded cleanup_status remains the
	// input when no probe target is available; the source label records which
	// of the two actually fed the decision.
	sandboxLive, sandboxSeat := polecat.LiveGitState{}, false
	if env.SandboxSeat != nil && fields != nil {
		sandboxLive, sandboxSeat = env.SandboxSeat(strings.TrimSpace(fields.Agent), polecatSessionNameIn(rigName, polecatName))
		if sandboxSeat {
			// A gone sandbox seat is judged from what survives on the host, its
			// worktree or the shared repo's branch ref; a running one or a
			// gateway error passes through (gt-zgoo3).
			sandboxLive = polecat.SandboxSeatHostGitState(sandboxLive, env.WorktreePath, env.RigPath, strings.TrimSpace(fields.Branch))
		}
	}
	if env.WorktreePath != "" || sandboxSeat {
		live := sandboxLive
		if !sandboxSeat {
			probe := env.probe
			if probe == nil {
				probe = probePolecatWorktree
			}
			live = probe(env.WorktreePath, env.GitProbeLocalOnly)
		}
		live.ApplyFacts(&facts)
		if live.Branch != "" {
			// A live branch supersedes the recorded one, the same way live git
			// supersedes a recorded dirty status: the bead's branch field is
			// another stale-able self-report.
			item.Branch = live.Branch
		}
	}

	if !activeWorkEvidence.BlocksCleanup && fields != nil {
		activeWorkEvidence = assessPolecatAgentStateWork(beads.AgentState(strings.TrimSpace(fields.AgentState)))
		if !running && !spawning && agentStateOutlivesWork(fields, env) {
			activeWorkEvidence = polecatActiveWorkEvidence{}
		}
	}

	if activeWorkEvidence.BlocksCleanup {
		item.Issue = activeWorkEvidence.AssignedIssue
		if activeWorkEvidence.RequiresRestart || activeWorkEvidence.CountsTowardCapacity {
			switch {
			case running && item.State == polecat.StateDone && activeWorkEvidence.Submitted && !facts.PushFailed && !facts.MRFailed:
				// A done agent_state outranks the listed session: a sandbox
				// stays listed after gt done, so a listed session alone does
				// not make a finished seat a worker (gt-fuyk2b). A failed push
				// or MR keeps it working below — gt done never delivered it.
				item.State = polecat.StateSubmitted
			case running:
				item.State = polecat.StateWorking
			case activeWorkEvidence.Submitted:
				item.State = polecat.StateSubmitted
			case spawning:
				// Dispatched seconds ago and not up yet: a session that is
				// still booting, not a stall to restart (gt-yteq).
				item.State = polecat.StateSpawning
			default:
				item.State = polecat.StateStalled
			}
		} else if running && polecat.RecordedCleanupBlocks(polecat.CleanupStatus(item.CleanupStatus), facts.GitStateSource) {
			item.State = polecat.StateReviewNeeded
		}
		facts.ActiveWorkBlocker = activeWorkEvidence.Blocker
		facts.ActiveWorkCountsTowardCapacity = activeWorkEvidence.CountsTowardCapacity
	} else if item.State == polecat.StateIdle && running && polecat.RecordedCleanupBlocks(polecat.CleanupStatus(item.CleanupStatus), facts.GitStateSource) {
		item.State = polecat.StateReviewNeeded
	}

	hookBead := ""
	hookDisposition := polecat.HookBeadDisposition{}
	if fields != nil {
		hookBead = strings.TrimSpace(fields.HookBead)
	}
	if hookBead != "" && !activeWorkEvidence.BlocksCleanup {
		// The same classifier check-recovery and the reuse gate read, so a
		// seat the recovery report clears is not still flagged here as an
		// unverified hook (gt-eqiid). The disposition is kept: the terminality
		// read below reuses the lookup this already paid for.
		hookDisposition = hookBeadDispositionForInventory(env.IssueSource, hookBead)
		if hookDisposition.Safe {
			facts.HookBeadSubmitted = hookDisposition.Submitted
		} else {
			facts.ActiveWorkBlocker = hookDisposition.Blocker
		}
	}
	// Only a seat whose git facts were measured live can be told its remaining
	// at-risk evidence is preserved commits (gt-b9ud0). Without a probe the
	// facts are the recorded ones and gitSafe is true by omission, so a
	// terminal bead on top of them would waive a recorded dirty/stash/unpushed
	// status nobody measured — turning a seat with real uncommitted work into a
	// reusable, safe-to-nuke one. The callers that reach here with a source
	// (the list path) are the ones that probe.
	if facts.GitStateSource == polecat.GitStateSourceLive {
		facts.AssignedBeadTerminal = assignedBeadTerminalForInventory(env.IssueSource, item.Issue, fields, hookBead, hookDisposition)
	}
	// The list pays no beads call per seat unless there is leftover work to
	// explain, which is why this runs only for a seat holding commits; the
	// check-recovery path, which reads one seat, runs it for the reason too.
	applyLiveWorkLandedToWorkstateFacts(&facts, env.openWorkLanded, env.WorktreePath, env.RigPath, env.IssueSource, hookBead, item.Branch)
	if item.ActiveMR != "" {
		// The decision is the shared active_mr policy, so what the list shows
		// agrees with the reuse gate (Manager.ReuseDecisionForPolecat) and with
		// `gt polecat check-recovery`; the index's status label stays in the
		// blocker string because it is the vocabulary the retired `gt mq list` used.
		//
		// gt-wprt: a pointer whose wisp is gone used to block unconditionally,
		// which read as idle-pr-open forever and refused every spawn once the
		// rig hit its directory cap. The landed probe is the evidence that
		// clears it; capacity passes no source and no worktree, so it keeps
		// failing closed exactly as before.
		mrStatus := item.MRStatus
		if mrStatus == "" {
			mrStatus = "unknown"
		}
		assessment := polecat.AssessActiveMRWithLandedEvidence(env.IssueSource, polecat.ActiveMRInput{
			ActiveMR:        item.ActiveMR,
			SourceIssueHint: agentSourceIssueHint(item.Issue, fields),
		}, env.landedProbe(item.Branch))
		if assessment.Pending {
			facts.ActiveMRBlocker = "active_mr=" + item.ActiveMR + " status=" + mrStatus
		}
	}

	facts.State = item.State
	item.Disposition = polecat.DecideWorkstate(polecat.NewWorkstateInput(facts))
	if env.Parked != "" {
		item.Disposition = item.Disposition.WithParked(env.Parked)
	}
	// The disposition is the one place the verdict's fact provenance is
	// labeled (labelFactSources) — copy it rather than re-deriving it here.
	item.CleanupStatusSource = item.Disposition.CleanupStatusSource
	item.GitStateSource = item.Disposition.GitStateSource
	item.GitStateReason = item.Disposition.GitStateReason
	// A spawning seat's hook_bead is a claim, not yet assigned work (gt-9d12ys).
	item.Issue = polecatAssignedIssue(item.State, item.Issue)
	return item
}

// probePolecatWorktree measures one polecat worktree, picking the probe's
// fidelity from the caller's cost budget. The branch is the only place the two
// probes differ, and both classify a failed probe the same way. The cheap one
// is not a faster copy of the live answer — it reads preservation from this
// clone's tracking refs, so it reports more unpreserved work than the live
// probe when a ref was never fetched and less when a ref outlives its remote
// branch (gt-dt0k); see git.BranchPreservationStatusLocal.
func probePolecatWorktree(worktreePath string, localOnly bool) polecat.LiveGitState {
	if localOnly {
		return polecat.ProbeLiveGitStateLocal(worktreePath)
	}
	return polecat.ProbeLiveGitState(worktreePath)
}

// polecatListInventoryEnv is the per-seat fact set `gt polecat list` carves
// out of its per-rig queries. It is a named function because one field in it
// is a performance contract rather than a verdict input, and that choice is
// worth being able to assert on directly (see TestPolecatListInventoryEnvProbe).
func polecatListInventoryEnv(rigPath, rigName, polecatName string, mrIndex polecatMRIndex, issueSource polecat.IssueReader, spawn polecatSpawnFacts) polecatInventoryEnv {
	return polecatInventoryEnv{
		// A sandbox seat's host worktree is a stale leftover: its git state
		// comes from the gateway (gt-a0x2w).
		SandboxSeat: sandboxSeatProbeFor(filepath.Dir(rigPath), nil),
		// A rig lives directly under the town root, which is where the seat's
		// intent record lives.
		Agent: polecatSeatAgent(filepath.Dir(rigPath), rigName, polecatName),
		// Status consumers poll this command, so it must not pay a network
		// round trip per seat: the probe reads branch preservation from the
		// rig's local refs instead of running an ls-remote per seat (gt-8q0s).
		GitProbeLocalOnly: true,
		MRs:               mrIndex,
		// The active_mr policy resolves MR ids through the index it already has
		// and source issues through the rig's database, and a hook_bead
		// reference is an ordinary bead in that same database; the counts-only
		// capacity path passes neither.
		IssueSource: issueSource,
		Spawn:       spawn,
		// claude-41j.1 D9: probe the worktree so the listed verdict re-derives
		// from live git rather than the recorded hint. An unresolvable path (no
		// worktree behind the directory) leaves the probe off, and the verdict
		// stays on the recorded hint.
		WorktreePath: resolvePolecatWorktree(filepath.Join(rigPath, "polecats"), polecatName, rigName),
		RigPath:      rigPath,
		// A rig lives directly under the town root (see
		// applyRigOccupancyToCapacitySnapshot, which joins them the same way).
		Parked: parkedReason(filepath.Dir(rigPath), rigName, polecatName),
	}
}

// polecatSeatAgent is the agent a seat runs, from its intent record — the one
// source for a seat's facts, written when the sling starts the session
// (intent.MarkSlung). The live session's GT_AGENT is deliberately not read: it
// comes back empty for a sandbox seat, whose session the host cannot inspect,
// while the record still names the agent.
//
// An unreadable record reads as one naming no agent: the list has no log to
// warn through, and the row (and the dashboard's dash) already displays an
// unknown agent that way.
func polecatSeatAgent(townRoot, rigName, polecatName string) string {
	rec, _ := intent.Read(townRoot, polecatIntentSeat(rigName, polecatName))
	return strings.TrimSpace(rec.Agent)
}

// parkedReason is polecat.ParkedReuseBlocker without the boolean: "" means the
// polecat is not parked.
func parkedReason(townRoot, rigName, polecatName string) string {
	reason, _ := polecat.ParkedReuseBlocker(townRoot, rigName, polecatName)
	return reason
}

// polecatSeat is one row of the list output, in output order, together with
// the facts needed to build it. The list path collects these serially (the
// per-rig queries are one-per-rig, not one-per-seat) and then resolves them on
// the pool, so a seat carries its inputs rather than being built where it is
// discovered.
type polecatSeat struct {
	rigName       string
	name          string
	fields        *beads.AgentFields
	activeWork    *beads.Issue
	activeWorkErr error
	sessions      polecatSessionSet
	env           polecatInventoryEnv
	// decided holds a row that needs no probing at all — an orphan tmux session,
	// which is classified from session/bead presence alone. Set means resolve
	// returns it untouched.
	decided *PolecatListItem
}

// resolve builds this seat's output row. It is called on the probe pool, so it
// must not touch shared state: it reads its own captured facts and writes
// nothing but its return value.
func (s polecatSeat) resolve() PolecatListItem {
	if s.decided != nil {
		return *s.decided
	}
	return buildPolecatSeatItem(s.rigName, s.name, s.fields, s.activeWork, s.activeWorkErr, s.sessions, s.env)
}

// buildPolecatSeatItem assembles one polecat's list row from its agent-bead
// facts and a live probe of its worktree. activeWorkErr is the rig-wide
// active-work query's error, carried per seat so a rig whose work could not be
// read reports every seat as unverified rather than as idle.
func buildPolecatSeatItem(rigName, name string, fields *beads.AgentFields, activeWork *beads.Issue, activeWorkErr error, sessions polecatSessionSet, env polecatInventoryEnv) PolecatListItem {
	item := buildPolecatInventoryItem(rigName, name, fields, activeWork, sessions, env)
	if activeWorkErr != nil {
		item = buildPolecatInventoryItemFromEvidence(rigName, name, fields, polecatActiveWorkLookupError(activeWorkErr), sessions, env)
	}
	disposition := item.Disposition
	state := effectivePolecatState(PolecatListItem{
		State:                item.State,
		Issue:                item.Issue,
		SessionRunning:       item.SessionRunning,
		CountsTowardCapacity: disposition.CountsTowardCapacity,
	}, item.Spawning)
	return PolecatListItem{
		Rig:                  rigName,
		Name:                 name,
		Agent:                item.Agent,
		State:                state,
		Issue:                item.Issue,
		MRID:                 item.MRID,
		MRStatus:             item.MRStatus,
		CleanupStatus:        item.CleanupStatus,
		ActiveMR:             item.ActiveMR,
		CleanupStatusSource:  item.CleanupStatusSource,
		GitStateSource:       item.GitStateSource,
		GitStateReason:       item.GitStateReason,
		Branch:               item.Branch,
		Verdict:              disposition.Verdict,
		Reason:               disposition.Reason,
		Reusable:             disposition.Reusable,
		SafeToNuke:           disposition.SafeToNuke,
		NeedsRecovery:        disposition.NeedsRecovery,
		NeedsMQSubmit:        disposition.NeedsMQSubmit,
		MQStatus:             disposition.MQStatus,
		CountsTowardCapacity: disposition.CountsTowardCapacity,
		ReuseStatus:          disposition.ReuseStatus,
		Blockers:             disposition.Blockers,
		SessionRunning:       item.SessionRunning,
		SessionName:          item.SessionName,
	}
}

// polecatSeatPoolSize bounds how many units of `gt polecat list` work run
// concurrently. It governs two pools, both of which are waiting on
// subprocesses rather than burning CPU:
//
//   - seats, in resolvePolecatSeats: each seat spawns several git subprocesses
//     against its own worktree (gt-8q0s)
//   - rigs, in buildAllRigSeats: each rig pays a handful of Dolt CLI round
//     trips, so this is also the ceiling on concurrent `bd` processes a
//     `--all` listing starts (gt-92zx)
//
// For the seat pool it is the knob that keeps a large town from forking
// hundreds of git processes in one burst: at 47 seats an unbounded fan-out is
// ~300 concurrent processes. Retuning it for one workload moves the other, so
// check both before changing it.
//
// The width is capped at four, and the cap is a measurement, not a guess. A
// probe is a fork/exec of git or bd from a process whose heap already holds
// the rig's beads, and parallel forks of a large process contend in the
// kernel: on a 24-core macOS host `gt polecat list --all` (30 polecats, three
// rigs) took 0.8s wall at any width from 4 to 12, but 4.0s of system CPU at 12
// (spiking past 11s when the host was busy), 2.6s at 6, 1.8s at 4 and 1.6s at
// 3. Below 3 the wall time starts to grow. The extra width bought nothing but
// kernel time, and that time competes with the landing gate for CPU. Retuning
// it for one workload moves the other, so check both before changing it.
func polecatSeatPoolSize() int {
	size := runtime.GOMAXPROCS(0) * 2
	if size < 2 {
		size = 2
	}
	if size > 4 {
		size = 4
	}
	return size
}

// resolvePolecatSeats builds every seat's row, probing at most
// polecatSeatPoolSize worktrees at once. Results land in slot order, so the
// output is byte-for-byte what a serial loop produced; only the measuring is
// concurrent. A single seat, or a one-core host, falls back to the serial path
// rather than paying for goroutines that cannot overlap.
//
// CONCURRENT-USE PRECONDITION: each seat is built on its own goroutine, so
// everything a seat's build reaches for must tolerate concurrent use. That is
// satisfied today by construction rather than by luck, and it is worth stating
// because the failure would be silent: the worktree probe spawns git, and the
// beads facts come from a shared *beads.Beads whose reads are sync.Once-guarded
// or pure (getTownRoot, getResolvedBeadsDir) with the queries themselves
// running as `bd` subprocesses, so Show touches no shared storage. Anything
// added here that shares mutable state (a cached cursor, say) has to be made
// safe first.
func resolvePolecatSeats(seats []polecatSeat) []PolecatListItem {
	items := make([]PolecatListItem, len(seats))
	workers := polecatSeatPoolSize()
	if workers > len(seats) {
		workers = len(seats)
	}
	if workers <= 1 {
		for i := range seats {
			items[i] = seats[i].resolve()
		}
		return items
	}

	// A shared cursor rather than a static split: seats are not uniform —
	// probing a worktree that is mid-rebase costs more than probing a clean one
	// — so whoever finishes first should take the next seat.
	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= len(seats) {
					return
				}
				items[i] = seats[i].resolve()
			}
		}()
	}
	wg.Wait()
	return items
}

// MR status values reported on PolecatListItem.MRStatus. They are the
// vocabulary the retired `gt mq list` used for a queue entry (open, ready,
// blocked) plus the two ways an MR leaves the queue and "missing" for an
// active_mr pointer whose bead is gone (reaped after the reaper's retention
// window, or never in this rig's database).
const (
	polecatMRStatusOpen     = "open"
	polecatMRStatusReady    = "ready"
	polecatMRStatusBlocked  = "blocked"
	polecatMRStatusMerged   = "merged"
	polecatMRStatusRejected = "rejected"
	polecatMRStatusMissing  = "missing"
)

// polecatMRLister is the slice of beads the inventory reads for MR state; an
// interface so tests can substitute a fake without a Dolt server.
type polecatMRLister interface {
	ListMergeRequests(opts beads.ListOptions) ([]*beads.Issue, error)
}

// polecatMRIndex is one rig's merge-request beads, read ONCE per list run and
// then looked up per polecat. MRs are ephemeral wisps: a per-polecat `bd show`
// neither finds them reliably nor scales, which is the blindness this replaces.
type polecatMRIndex struct {
	// loaded records that the rig-wide query actually answered. Without it an
	// unreadable queue (or no query at all) would be indistinguishable from
	// "this polecat has no MR", and the inventory would report "missing" —
	// a claim about a queue nobody managed to read.
	loaded bool
	// byID holds every MR the rig returned, so a polecat's own active_mr
	// resolves even after it left the queue (merged/rejected).
	byID map[string]*beads.Issue
	// byWorker holds only MRs still in the queue, keyed by MRFields.Worker
	// (the polecat name the branch carries). Restricted to open MRs so a stale
	// merged MR cannot be reported as a polecat's current work.
	byWorker map[string]*beads.Issue
}

// loadPolecatMRIndex issues the rig's one bulk merge-request query. Status
// "all" (not just open) so a polecat whose MR merged or was rejected reports
// how it ended instead of looking like a missing bead; the retired
// `gt mq list` read the same set with --status all.
func loadPolecatMRIndex(bd polecatMRLister, rigName string) (polecatMRIndex, error) {
	mrs, err := bd.ListMergeRequests(beads.ListOptions{
		Status:   "all",
		Label:    "gt:merge-request",
		Rig:      rigName,
		Priority: -1, // no priority filter
	})
	if err != nil {
		return polecatMRIndex{}, err
	}
	return buildPolecatMRIndex(rigName, mrs), nil
}

// buildPolecatMRIndex indexes merge requests for one rig. MRs are wisps shared
// across every rig in the Dolt server, so an MR that names a different rig is
// dropped — including in the worker index, where two rigs could otherwise
// collide on the same polecat name (a polecat's name is only unique per rig).
func buildPolecatMRIndex(rigName string, mrs []*beads.Issue) polecatMRIndex {
	index := polecatMRIndex{
		loaded:   true,
		byID:     make(map[string]*beads.Issue, len(mrs)),
		byWorker: make(map[string]*beads.Issue, len(mrs)),
	}
	for _, mr := range mrs {
		if mr == nil || mr.ID == "" {
			continue
		}
		var worker string
		if fields := beads.ParseMRFields(mr); fields != nil {
			if fields.Rig != "" && !strings.EqualFold(fields.Rig, rigName) {
				continue
			}
			worker = strings.TrimSpace(fields.Worker)
		}
		index.byID[mr.ID] = mr
		if worker == "" || beads.IssueStatus(mr.Status).IsTerminal() {
			continue
		}
		if current := index.byWorker[worker]; current == nil || mrIsNewerThan(mr, current) {
			index.byWorker[worker] = mr
		}
	}
	return index
}

// mrIsNewerThan orders two MRs for the same worker. Several can be open at once
// after a re-submission; the newest is the one that describes the current work.
// Unparseable or equal timestamps keep the incumbent, so the pick is stable
// rather than dependent on the lister's order.
func mrIsNewerThan(mr, current *beads.Issue) bool {
	newer := beads.ParseIssueTime(mr.CreatedAt)
	older := beads.ParseIssueTime(current.CreatedAt)
	return !newer.IsZero() && newer.After(older)
}

// statusFor resolves one polecat's merge request: the agent bead's active_mr
// pointer first (that is the authoritative link), then the rig's open MRs by
// worker for a polecat whose pointer was stale or already cleared. A pointer
// with no bead behind it, in a queue that was read, is "missing"; a polecat
// with no MR at all reports neither id nor status.
//
// An index that never loaded reports nothing at all rather than "missing":
// "the queue does not have it" is a claim only a queue that was read can make.
func (ix polecatMRIndex) statusFor(activeMR, worker string) (id, status string) {
	if !ix.loaded {
		return "", ""
	}
	activeMR = strings.TrimSpace(activeMR)
	worker = strings.TrimSpace(worker)
	if mr := ix.byID[activeMR]; mr != nil {
		return mr.ID, polecatMRStatusFor(mr)
	}
	if mr := ix.byWorker[worker]; mr != nil {
		return mr.ID, polecatMRStatusFor(mr)
	}
	if activeMR == "" {
		return "", ""
	}
	return activeMR, polecatMRStatusMissing
}

// polecatMRStatusFor classifies an MR bead the way the retired `gt mq list`
// presented the queue: an open MR with unresolved dependencies is
// blocked, one the refinery has claimed (assignee set) is open — in flight —
// and one free of both is ready. A terminal MR reports how it ended: merged for
// a merge, rejected for every other close reason (rejected, conflict,
// superseded), since the queue will never take it.
func polecatMRStatusFor(mr *beads.Issue) string {
	if mr == nil {
		return polecatMRStatusMissing
	}
	if beads.IssueStatus(mr.Status).IsTerminal() {
		if strings.EqualFold(mrCloseReason(mr), "merged") {
			return polecatMRStatusMerged
		}
		return polecatMRStatusRejected
	}
	if beads.HasUnresolvedBlockers(mr) {
		return polecatMRStatusBlocked
	}
	if strings.TrimSpace(mr.Assignee) != "" {
		return polecatMRStatusOpen
	}
	return polecatMRStatusReady
}

// mrCloseReason prefers the description's close_reason field (what the refinery
// writes) over the bead's own column.
func mrCloseReason(mr *beads.Issue) string {
	if fields := beads.ParseMRFields(mr); fields != nil && strings.TrimSpace(fields.CloseReason) != "" {
		return strings.TrimSpace(fields.CloseReason)
	}
	return strings.TrimSpace(mr.CloseReason)
}

var polecatSummaryWorkStatuses = []beads.IssueStatus{
	beads.IssueStatusHooked,
	beads.StatusInProgress,
	beads.StatusOpen,
	beads.StatusBlocked,
	beads.StatusDeferred,
}

var polecatSummaryWorkStatusRank = func() map[string]int {
	ranks := make(map[string]int, len(polecatSummaryWorkStatuses))
	for i, status := range polecatSummaryWorkStatuses {
		ranks[string(status)] = i
	}
	return ranks
}()

// listActivePolecatWorkByName maps each polecat of rigName to the work bead
// that keeps it from being reclaimed.
//
// The rig's own store is listed first, but a hook can live in another store:
// a bead slung from the town carries the hq- prefix and never appears in the
// rig listing. hooks (polecat name -> the hook_bead on its agent bead, see
// polecatHookBeads) closes that gap: every hook the listing did not return is
// read through prefix routing and judged the same way, so a polecat hooked to
// an hq- bead carries the same assigned_work blocker as one hooked to a
// rig-local bead (gt-3ur1a). The bead stays the authority — a stale hook_bead
// whose bead no longer names this polecat as assignee is ignored.
func listActivePolecatWorkByName(bd beads.Client, rigName string, hooks map[string]string) (map[string]*beads.Issue, error) {
	byName := make(map[string]*beads.Issue)
	issues, err := bd.ListIssueStatuses(polecatSummaryWorkStatuses...)
	if err != nil {
		return nil, err
	}
	listed := make(map[string]struct{}, len(issues))
	for _, issue := range issues {
		listed[issue.ID] = struct{}{}
		recordPolecatWork(byName, rigName, issue)
	}

	var unlisted []string
	seen := make(map[string]struct{}, len(hooks))
	for _, hookID := range hooks {
		if _, ok := listed[hookID]; ok {
			continue
		}
		if _, ok := seen[hookID]; ok {
			continue
		}
		seen[hookID] = struct{}{}
		unlisted = append(unlisted, hookID)
	}
	if len(unlisted) == 0 {
		return byName, nil
	}
	sort.Strings(unlisted)
	hooked, err := bd.ShowMultiple(unlisted)
	if err != nil {
		return nil, fmt.Errorf("resolving hook beads outside the rig listing: %w", err)
	}
	for _, issue := range hooked {
		recordPolecatWork(byName, rigName, issue)
	}
	return byName, nil
}

// recordPolecatWork files issue under the polecat it is assigned to, keeping
// the highest-ranked issue when a polecat holds several.
func recordPolecatWork(byName map[string]*beads.Issue, rigName string, issue *beads.Issue) {
	if !assessPolecatAssignedIssueWork(issue).BlocksCleanup {
		return
	}
	name, ok := polecatNameFromAssignee(rigName, issue.Assignee)
	if !ok {
		return
	}
	if current := byName[name]; current == nil || polecatSummaryIssueRank(issue) < polecatSummaryIssueRank(current) {
		byName[name] = issue
	}
}

// polecatHookBeads returns each named polecat's hook_bead, read from its agent
// bead in agents. Polecats with no agent bead or no hook are left out.
func polecatHookBeads(names []string, agentBeadID func(name string) string, agents map[string]*beads.Issue) map[string]string {
	hooks := make(map[string]string)
	for _, name := range names {
		fields := parsePolecatAgentFields(agents[agentBeadID(name)])
		if fields == nil {
			continue
		}
		if hook := strings.TrimSpace(fields.HookBead); hook != "" {
			hooks[name] = hook
		}
	}
	return hooks
}

func polecatSummaryIssueRank(issue *beads.Issue) int {
	if issue == nil {
		return len(polecatSummaryWorkStatuses)
	}
	if rank, ok := polecatSummaryWorkStatusRank[issue.Status]; ok {
		return rank
	}
	return len(polecatSummaryWorkStatuses)
}

func polecatNameFromAssignee(rigName, assignee string) (string, bool) {
	prefix := rigName + "/polecats/"
	if !strings.HasPrefix(assignee, prefix) {
		return "", false
	}
	name := strings.TrimPrefix(assignee, prefix)
	if name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return name, true
}

func assessPolecatAssignedIssueWork(issue *beads.Issue) polecatActiveWorkEvidence {
	if issue == nil || beads.IsAgentBead(issue) || beads.IsProtectedBead(issue) || beads.IssueStatus(issue.Status).IsTerminal() {
		return polecatActiveWorkEvidence{}
	}
	requiresRestart := polecatSummaryIssueRequiresRestart(beads.IssueStatus(issue.Status))
	return polecatActiveWorkEvidence{
		BlocksCleanup:        true,
		RequiresRestart:      requiresRestart,
		CountsTowardCapacity: requiresRestart,
		Blocker:              fmt.Sprintf("assigned_work=%s status=%s", issue.ID, issue.Status),
		AssignedIssue:        issue.ID,
		Submitted:            polecat.IsSubmittedWork(issue),
	}
}

func polecatSummaryIssueRequiresRestart(status beads.IssueStatus) bool {
	switch status {
	case beads.IssueStatusHooked, beads.StatusInProgress, beads.StatusOpen:
		return true
	default:
		return false
	}
}

func assessPolecatAgentStateWork(state beads.AgentState) polecatActiveWorkEvidence {
	if state == "" || state == beads.AgentStateIdle || state == beads.AgentStateDone || state == beads.AgentStateNuked {
		return polecatActiveWorkEvidence{}
	}
	if state.IsActive() {
		return polecatActiveWorkEvidence{
			BlocksCleanup:        true,
			RequiresRestart:      true,
			CountsTowardCapacity: true,
			Blocker:              fmt.Sprintf("agent_state=%s", state),
		}
	}
	if state.ProtectsFromCleanup() || state == beads.AgentStateEscalated {
		return polecatActiveWorkEvidence{
			BlocksCleanup: true,
			Blocker:       fmt.Sprintf("agent_state=%s", state),
		}
	}
	return polecatActiveWorkEvidence{}
}

// agentStateOutlivesWork reports whether an agent_state that blocks cleanup
// (working, running, patrolling, or spawning past its grace; or a protective
// stuck, awaiting_gate, paused or escalated) is a record that outlived its
// work: no session is up, no live bead is assigned to the seat, and the hook
// reference the agent bead still carries names nothing at risk. A session
// that died without gt done leaves the state behind, and reading it as live
// work makes the seat a stall the witness may restart, raising a session on
// debris (gt-is9jb, the agent_state counterpart of gt-eqiid).
//
// A protective state is waived on the same evidence: `gt polecat check-recovery`
// never reads agent_state, so a finished seat left stuck read SAFE_TO_NUKE
// there and NEEDS_RECOVERY active-work here (gt-gdm14). Waiving the state
// drops only the agent_state blocker; dirty files, unpushed commits and a live
// hook bead still block through their own facts.
//
// It answers from the same ClassifyHookBead the hook-reference check reads, so
// the two cannot disagree about what a hook names. Without an issue source the
// hook cannot be read, so the state keeps counting: the counts-only capacity
// projection stays fail-closed, as it is for hook references.
func agentStateOutlivesWork(fields *beads.AgentFields, env polecatInventoryEnv) bool {
	if env.IssueSource == nil {
		return false
	}
	return hookBeadDispositionForInventory(env.IssueSource, strings.TrimSpace(fields.HookBead)).Safe
}

func polecatActiveWorkLookupError(err error) polecatActiveWorkEvidence {
	if err == nil {
		return polecatActiveWorkEvidence{}
	}
	return polecatActiveWorkEvidence{
		BlocksCleanup: true,
		Blocker:       fmt.Sprintf("assigned_work status=lookup_error: %v", err),
	}
}

func parsePolecatAgentFields(issue *beads.Issue) *beads.AgentFields {
	if issue == nil {
		return nil
	}
	fields := beads.ParseAgentFields(issue.Description)
	fields.AgentState = beads.ResolveAgentState(issue.Description, issue.AgentState)
	return fields
}

// resolvePolecatWorktree determines the worktree path for a polecat,
// mirroring the canonical clonePath logic in polecat/session_manager.go.
func resolvePolecatWorktree(polecatsDir, polecatName, rigName string) string {
	// New structure: polecats/<name>/<rigname>/
	newPath := filepath.Join(polecatsDir, polecatName, rigName)
	if info, err := os.Stat(newPath); err == nil && info.IsDir() {
		return newPath
	}

	// Old structure: polecats/<name>/ (backward compat)
	oldPath := filepath.Join(polecatsDir, polecatName)
	if info, err := os.Stat(oldPath); err == nil && info.IsDir() {
		gitPath := filepath.Join(oldPath, ".git")
		if _, err := os.Stat(gitPath); err == nil {
			return oldPath
		}
	}

	return "" // No valid worktree found
}
