package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/backend"
	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/hmhints"
	"github.com/steveyegge/gastown/internal/imagedrift"
	"github.com/steveyegge/gastown/internal/installpending"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/lock"
	"github.com/steveyegge/gastown/internal/models"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/presubmit"
	rigpkg "github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/sling"
	"github.com/steveyegge/gastown/internal/specdispatch"
	"github.com/steveyegge/gastown/internal/storypoints"
	"github.com/steveyegge/gastown/internal/storypoints/estimate"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/workspace"
)

// Spec dispatcher (gt-4k3fj.5, gt-4k3fj.8.8).
//
// `gt spec lint <id>` validates one work bead's shape against the D10 spec
// template and prints one line (--json prints every refusal). `gt spec
// dispatch` is one tick of the dispatcher: every ready, unassigned work bead
// of a dispatchable type (task/bug/feature) across operational rigs, at or
// above the operator's priority ceiling, in priority/created/id order, is
// linted and — when it clears the shape gate and a seat is free — slung through
// executeSling in-process. The label spec and type feature are retired and
// accepted-but-ignored (gt-mmsr2): neither admits or refuses a bead now. The
// daemon's spec_dispatch ticker runs `gt spec dispatch --json` on its cadence
// (internal/cmd imports internal/daemon, so the call cannot go the other way).
//
// This is the dispatcher that replaced the seat-refill plugin (gt-4k3fj.8.8):
// the pool's seats (polecat_pool.seats) and the town's total
// (polecat_pool.max_total, gt-bcpj5), the operator's
// ceiling (polecat_pool.max_priority) and the shape gate
// (polecat_pool.shape_gate) all come from the same keys the plugin read, so the
// town dispatches the same beads it did before the move.
//
// A rig whose red-main owner has a revert in flight holds that rig's red-main
// beads out of the candidate set: a seat spent on the fix forward would race
// the revert over the same package (gt-zkdwt).
//
// A bead the patrol tick readied after its polecat died carries the branch its
// work survives on (patrol_scan's resume_branch note). The dispatch resumes
// that branch — the equivalent of `gt sling --branch` — so the reopened work
// continues where it stopped instead of starting a second polecat from main
// (gt-gzhin.3).
//
// Seat accounting counts every live polecat session plus the in-flight seat
// claims other slings hold, whoever slung them. A hand-run sling lands in that
// same count, so the ticker never pushes past a cap another path already filled
// — it skips the tick instead.

const (
	specDispatchActor       = "daemon/spec-dispatch"
	specDispatchNotePrefix  = "spec-dispatch: "
	defaultSpecMaxPerTick   = 0 // 0: as many as there are free seats
	specLintExitRefused     = 1
	specLintExitNeedsPlan   = 2
	specDispatchCallerLabel = "spec-dispatch"
	// specShapeLabel is what a refuse-mode shape gate labels a bead whose
	// shape the lint rejected; a bead routed to the planner wears
	// specdispatch.NeedsPlanningLabel (gt-cq5gb, carried over from seat-refill).
	specShapeLabel = "needs-shape"
	// specPlanNeedsPlan and specPlanProposed are the two states a spec the
	// lint routes to planning is reported in: no plan proposal yet, and a
	// proposal the operator files by hand (gt-4k3fj.14).
	specPlanNeedsPlan = "needs plan"
	specPlanProposed  = "plan proposed"
	// specStaleReason is the skip reason for a candidate the last-moment
	// re-read before its sling no longer admits: the board's read is a
	// snapshot, so a submission or another holder can take the bead between
	// that read and the seat being spent (gt-01gix).
	specStaleReason = "the ready board read is stale"
)

var (
	specDispatchJSON         bool
	specDispatchDryRun       bool
	specLintJSON             bool
	specLintTemplate         string
	specLintEstimate         bool
	specLintAllowUnestimated bool
)

var specCmd = &cobra.Command{
	Use:     "spec",
	GroupID: GroupWork,
	Short:   "Lint and dispatch spec beads (D10 template)",
	RunE:    requireSubcommand,
}

var specLintCmd = &cobra.Command{
	Use:   "lint <bead-id>...",
	Short: "Check a work bead's shape against the spec template; exit 0 when clean",
	Long: `Check a work bead's shape against the spec template — the same lint the
spec dispatcher runs before it allocates a seat.

The required "## " sections are the template file's when that file exists:
daemon.patrols.spec_dispatch.template in settings/config.json, else
~/.claude/docs/agents/spec-template.md. No such file is needed — with no
template file, or one carrying no "## " heading, the built-in sections are
checked instead: Goal, Constraints, Out of scope, Gate and Size.

  - every required "## " section present and non-empty
  - 1-6 acceptance items (3-6 preferred)
  - Size is one worker, one MR
  - the bead's own sp-minutes label is under
    daemon.patrols.spec_dispatch.story_points.lint_over_minutes, when that
    setting is above 0: a bead at or over it is refused and told to split. A
    bead labeled size-ok, or whose sp-rung is none, passes, and so does a label
    that does not read (the lint warns that the gate did not run). The lint
    reads the label already on the bead and never estimates by itself.
  - a Size Change line declaring more added lines than
    daemon.patrols.spec_dispatch.story_points.lint_budget_max_lines, when that
    setting is above 0: the bead is refused and told to split by package or
    test group. A size-ok rework is also not held to the change budget: the
    maximum does not refuse it, though a Change line that does not read, or is
    missing when daemon.patrols.spec_dispatch.story_points.lint_budget_required
    asks for one, still does.

A work bead carrying no sp-minutes label at all is refused: the filer is told
to run gt spec lint <bead-id> --estimate or gt spec estimate <bead-id>. A bead
whose sp-rung is none passes — the estimate answered that no estimate could be
made. A label that does not read, or two that disagree, is refused too, naming
the estimate run that rewrites it. --allow-unestimated turns those refusals off
for a caller linting a bead that cannot have an estimate yet.

To have the estimate made first, run gt spec lint <bead-id> --estimate: it runs
the same estimate gt spec estimate makes (writing the sp: labels and the note),
then checks them. The lint makes that run only when --estimate asks for it, and
cuts it off at ` + specLintEstimateWait.String() + `: a run still going at the
bound is refused as a timeout, not waited out. An estimate that fails, or makes
none, is reported as a refusal naming its error: a bead the estimate could not
judge is not a small one.

Shape is a property of every work bead: the lint checks a task, bug or feature
the same way and never refuses one for its type. The label spec is retired: it
is accepted and ignored. Epics, agent beads (gt:agent) and wisps are refused
as "not a work bead" without reading a shape.

Several bead ids run in one process: each bead lints in turn, its verdict line
printed in order, and the exit code is the worst of them. --json and --graph
describe one bead, so each refuses more than one id.

Prints one line naming the bead and the first missing field. --json prints
{id, ok, needs_planning, refusals[], advice[], warnings[], hints[]} instead,
listing every failure; advice, warnings and hints are present only when there
are lines to show. A human-form run that does not exit 0 also writes the
required skeleton to stderr — every section with a one-phrase hint and the
command that re-lints the bead.

A bead whose text names three or more paths on the target branch's risk list
(internal/land/riskpaths.txt) gets one WARN line saying one risk path per bead.
The warning changes neither the verdict line nor the exit code.

A bead whose Goal or Constraints names a probe, guard, hold, drain, install,
lock, lease, gc step or heartbeat, and whose acceptance list says nothing about
what happens when it fails, also gets one "advice:" line on stderr. Advice is
printed after the verdict and changes neither the verdict line nor the exit
code.

A bead whose text mentions a slow or timed-out test also gets the town's top
three prior records (from hm) on stderr, under a "hint:" heading. The hint is
advice: it never changes the verdict line or the exit code, and an hm that is
missing or slow prints nothing.

Exit codes:
  0  clean: the dispatcher would slot it
  1  refused: a required field is missing, or --estimate's estimator failed
  2  needs planning: label needs-planning, a Size that says planning, or more
     than 6 acceptance items`,
	Args:          cobra.MinimumNArgs(1),
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE:          runSpecLint,
}

var specDispatchCmd = &cobra.Command{
	Use:   "dispatch",
	Short: "Run one spec-dispatcher tick (the daemon's spec_dispatch patrol)",
	Long: `Run one tick of the spec dispatcher.

Candidates are ready, unassigned, open task/bug/feature beads in every
operational rig, numbered at or above polecat_pool.max_priority's ceiling
(default 2) and ordered by priority, then created_at, then id. Epics, agent
beads, wisps and the other runtime families are never candidates; the retired
label spec and type feature are accepted and ignored (gt-mmsr2). Beads labeled
gt:ready-to-land, overseer-only, operator-only, needs-overseer, gt:needs-overseer,
needs-operator, gt:needs-operator, or deferred are never taken, and neither is a
bead submitted for landing whose READY TO LAND block has reached the read before
the label (gt-kr5xv). overseer-only means the overseer acts or vets first and the
dispatcher skips the bead; operator-only means only the operator can settle it,
and the overseer sets it after trying. needs-overseer and needs-operator are the
escalation labels for those two; land writes them with the gt: prefix, and both
spellings hold. The old human-only, needs-human and gt:needs-human labels still
hold the same way until they are retired. Each candidate is linted (see gt spec
lint), and polecat_pool.shape_gate says what the verdict does:

  - off: no lint runs; the bead is dispatched like any other
  - warn (the default): a bead the lint refuses is held — skipped with the
    reason "unshaped: <fields>" and left ready for the next tick — and the
    verdict is left on it as one comment (SHAPE: ...). A bead that needs
    planning is held too, labeled needs-planning, and the tick names which
    planning state it is in — "needs plan" while it waits for a plan job's
    PLAN PROPOSAL, "plan proposed" once that block is in its notes and only
    the operator can file the children (gt-4k3fj.14, gt-tod3q). A bead labeled
    spec-shape-waived waives the lint and dispatches anyway
  - refuse: as warn, and a refused bead also wears the needs-shape label; the
    needs-planning bead is held exactly as under warn (gt-tod3q). Under either
    gate the tick spawns no planner (the planner was retired, gt-4rizh), so a
    held bead waits for the operator

Beads labeled red-main are held while the red-main owner is reverting the
breakage they were filed for: the landing worker records a revert in flight in
the rig's red-main state file (<town>/.runtime/red-main/<rig>.json), and that
rig's red-main beads stay ready instead of racing the revert with a fix
forward. The hold lifts when the revert lands or is rejected, so the next tick
takes them again (gt-zkdwt).

A candidate is not held for content overlap with work a seat already has in
hand, and the tick does not defer a sling for one either: beads that name the
same tests or files are slung like any others, and a rebase conflict at landing
costs less than a seat left waiting (gt-e1ufo). A manual gt sling still refuses
an overlap unless --force is given.

A clean candidate is re-read once more immediately before its sling and dropped
if the bead has changed since the board was read — a submission in that window
would otherwise be slung to a seat already landing it, and a re-read that fails
holds the candidate for the next tick rather than slinging blind (gt-01gix).
One that still holds is slung onto a free seat within the budget, drawn at
random among the agents with a free, open seat in polecat_pool.seats. A bead
carrying an agent:<name> label draws only among that agent's seats, and waits
when that seat is closed or full.

Every dispatch's sling args tell the polecat to test install paths in a
temporary INSTALL_DIR.

With --background-slings the tick runs no sling: it prints each one it planned
under "pending", and the daemon runs them as gt spec sling while the next tick
goes on. --in-flight names the slings still running, so the tick leaves their
beads alone and counts their seats as taken (gt-5h70s).

Budget comes from polecat_pool in settings/config.json (seats, max_total,
timezone, min_spawn_gap) and daemon.patrols.spec_dispatch
in settings/config.json (max_per_tick).
A town that has not run gt config migrate still keeps that patrol block in
mayor/daemon.json. Both blocks are read on every tick, so a seat added, moved or
closed applies at the next tick — no daemon restart. A block that does not parse
stops the tick: it dispatches nothing until a read works, rather than run with
the seat the bad block dropped. The operator hold file and ESTOP stop the tick.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runSpecDispatch,
}

func init() {
	specLintCmd.Flags().StringVar(&specLintTemplate, "template", "", "Spec template path (default daemon.patrols.spec_dispatch.template in settings/config.json, else ~/.claude/docs/agents/spec-template.md)")
	specLintCmd.Flags().BoolVar(&specLintJSON, "json", false, "Print {id, ok, needs_planning, refusals[], advice[], warnings[], hints[]} instead of one line")
	specLintCmd.Flags().BoolVar(&specLintGraph, "graph", false, "Treat <bead-id> as an epic: print one line per cross-bead finding in its children and exit 1 on any finding but a duplicate test name (--json prints {epic, findings[]})")
	specLintCmd.Flags().BoolVar(&specLintEstimate, "estimate", false, fmt.Sprintf("Run the bead's story-point estimate first (the same run gt spec estimate makes) and check the sp-minutes label it writes; the run is cut off at %s and refused as a timeout, and a failing estimate is a refusal naming its error", specLintEstimateWait))
	specLintCmd.Flags().BoolVar(&specLintAllowUnestimated, "allow-unestimated", false, "Accept a bead carrying no readable sp-minutes label instead of refusing it: for a caller that lints a bead which cannot have an estimate yet")
	specDispatchCmd.Flags().BoolVar(&specDispatchJSON, "json", false, "Output the tick report as JSON")
	specDispatchCmd.Flags().BoolVar(&specDispatchDryRun, "dry-run", false, "Decide and report without slinging, labeling or commenting")
	specSplitCmd.Flags().BoolVar(&specSplitDryRun, "dry-run", false, "Print the two piece drafts and write nothing")
	specCmd.AddCommand(specLintCmd, specDispatchCmd, specSplitCmd)
	rootCmd.AddCommand(specCmd)
}

// specPlanState is what a needs-planning spec is waiting on: the plan job's
// PLAN PROPOSAL block in its notes means the operator's turn (gt-4k3fj.13,
// gt-4k3fj.14).
func specPlanState(notes string) string {
	if specdispatch.HasPlanProposal(notes) {
		return specPlanProposed
	}
	return specPlanNeedsPlan
}

// specPlanLine is the tick's line for a needs-planning spec: the state, and
// what the state means for the next reader.
func specPlanLine(id, state, reason string) string {
	if state == specPlanProposed {
		return fmt.Sprintf("%s: %s: the %s block in its notes is the operator's to file", id, state, specdispatch.PlanProposalMarker)
	}
	return fmt.Sprintf("%s: %s: %s", id, state, reason)
}

// specPlanNote is the text behind specPlanLine, left on the bead once per
// state: the PLAN PROPOSAL block appearing is what earns the second note.
func specPlanNote(key, state, reason string) string {
	if state == specPlanProposed {
		return key + ": the plan job proposed its children; nothing is filed from a proposal"
	}
	return fmt.Sprintf("%s: %s; a plan job proposes the children into the notes and files nothing", key, reason)
}

// specPlanHold takes a spec that needs planning off the dispatch path under
// every gate that holds one — warn as well as refuse (gt-tod3q). The tick
// reports the bead by its planning state, labels it needs-planning, and
// comments once per state. Nothing is spawned: the planner was retired
// (gt-4rizh), and a planner files nothing from a proposal anyway (gt-4k3fj.13,
// gt-4k3fj.14). The caller always skips the sling.
func specPlanHold(report *specDispatchReport, env specDispatchEnv, c specCandidate, full specdispatch.Spec, verdict specdispatch.LintVerdict) {
	state := specPlanState(full.Notes)
	report.Planning = append(report.Planning, specDispatchEntry{Bead: full.ID, Rig: c.Rig, Line: specPlanLine(full.ID, state, verdict.Reason)})
	if env.DryRun {
		return
	}
	if !full.HasLabel(specdispatch.NeedsPlanningLabel) {
		if err := env.AddLabel(full.ID, specdispatch.NeedsPlanningLabel); err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("%s: label: %v", full.ID, err))
		}
	}
	key := fmt.Sprintf("%s%s: %s", specDispatchNotePrefix, full.ID, state)
	if err := env.Annotate(full.ID, key, specPlanNote(key, state, verdict.Reason)); err != nil {
		report.Errors = append(report.Errors, fmt.Sprintf("%s: annotate: %v", full.ID, err))
	}
}

// specFromIssue reduces a bead to the fields the lint reads.
func specFromIssue(issue *beads.Issue) specdispatch.Spec {
	if issue == nil {
		return specdispatch.Spec{}
	}
	return specdispatch.Spec{
		ID:           issue.ID,
		Title:        issue.Title,
		Type:         issue.Type,
		Status:       issue.Status,
		CloseReason:  issue.CloseReason,
		Assignee:     issue.Assignee,
		Priority:     issue.Priority,
		CreatedAt:    issue.CreatedAt,
		CreatedBy:    issue.CreatedBy,
		Labels:       issue.Labels,
		Metadata:     issue.Metadata,
		Description:  issue.Description,
		Design:       issue.Design,
		Notes:        issue.Notes,
		Acceptance:   issue.AcceptanceCriteria,
		CommentCount: issue.CommentCount,
		Ephemeral:    issue.Ephemeral,

		SubmittedForLanding: specLiveLandingRequest(issue.Notes),
	}
}

// specLiveLandingRequest reports whether notes carry a landing request that
// nothing later settled: a complete READY TO LAND block after the last LANDING
// RECORD and the last MERGE REJECTION. gt done writes that block with the
// gt:ready-to-land label in one update (internal/done markReadyToLand); the
// label is the half of an answer known to go missing (gt-q6zoo), which leaves
// the notes as the signal that survives. Holding on the block keeps such a
// bead off the candidate board and out of a sling (gt-kr5xv). A land or a rejection written after the block settles it,
// so a landed bead and a rework are left to their own paths.
func specLiveLandingRequest(notes string) bool {
	if _, ok := land.ParseReadyNote(notes); !ok {
		return false
	}
	submitted := strings.LastIndex(notes, land.ReadyNoteMarker+"\n")
	settled := strings.LastIndex(notes, land.LandingNoteMarker)
	if rejected := strings.LastIndex(notes, land.MergeRejectionNoteMarker); rejected > settled {
		settled = rejected
	}
	return submitted > settled
}

// showSpec reads one bead in full (bd show), routed by its prefix.
func showSpec(townRoot, beadID string) (specdispatch.Spec, error) {
	return showSpecWith(nil, beadID, func(id string) (*beads.Issue, error) { return showBead(townRoot, id) })
}

// specBeadUnreadError marks a bead read that failed for a reason other than bd
// saying the bead does not exist, so the lint reports it as a failure (gt-hplot6).
type specBeadUnreadError struct{ err error }

func (e specBeadUnreadError) Error() string { return e.err.Error() }
func (e specBeadUnreadError) Unwrap() error { return e.err }

// showSpecWith is showSpec through the tick's ledger when reads is one, so a
// bead the tick already read is not read again (gt-u8rbh).
func showSpecWith(reads *specTickReads, beadID string, read func(id string) (*beads.Issue, error)) (specdispatch.Spec, error) {
	issue, err := reads.show(beadID, func() (*beads.Issue, error) { return read(beadID) })
	if err != nil {
		// Only bd saying the bead does not exist makes it not found; any other
		// failed read did not learn that the bead is absent and must not report
		// it as gone (gt-hplot6).
		if errors.Is(err, beads.ErrNotFound) {
			return specdispatch.Spec{}, fmt.Errorf("bead %s not found: %w", beadID, err)
		}
		return specdispatch.Spec{}, specBeadUnreadError{fmt.Errorf("bead %s could not be read: %w", beadID, err)}
	}
	return specFromIssue(issue), nil
}

// specTickReads is one tick's read ledger: a bead any read of the tick fetched
// is served from here, and every read that reaches bd is counted (gt-u8rbh).
// It lives for one tick; the pre-sling re-read (specDispatchEnv.ShowFresh)
// bypasses it. A nil ledger reads through and counts nothing.
type specTickReads struct {
	mu    sync.Mutex
	shows map[string]*beads.Issue
	calls int
	// phase is the phase the tick has entered (specPhase*), and phaseCalls the
	// calls made under each one, so the daemon's 'tick took' line can name what
	// a phase costs in bd calls as well as in time (gt-139dp).
	phase      string
	phaseCalls map[string]int
	// late is the ids an earlier tick's chunk left unread because its read timed
	// out, kept in a file across ticks (gt-6f2yal). Nil keeps none.
	late *specLateIDs
}

// The phases a tick counts its reads under, named as the 'tick took' line
// names its times.
const (
	specPhaseRoster     = "roster"
	specPhaseBoard      = "board"
	specPhaseCandidates = "candidates"
)

// specLateIDs is the ids whose chunk read timed out in an earlier tick. Every
// tick is its own process, so they are kept in a file; the next tick reads them
// after the ids that are not late (specChildrenChunk). A path of "" keeps no
// file, as a dry run must write nothing.
type specLateIDs struct {
	path  string
	ids   map[string]bool
	dirty bool
	err   error
}

// specLateChildrenPath is where the ticks keep the late ids, beside the other
// state a tick keeps across ticks.
func specLateChildrenPath(townRoot string) string {
	return filepath.Join(townRoot, "daemon", "spec_children_late.json")
}

// loadSpecLateIDs reads the file at path. A missing file holds no ids; one that
// cannot be read or parsed holds none either and says why in err, so the tick
// reads in list order and reports the file rather than reading it as clean.
func loadSpecLateIDs(path string) *specLateIDs {
	l := &specLateIDs{path: path, ids: map[string]bool{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return l
	}
	var file struct {
		IDs []string `json:"ids"`
	}
	if err == nil {
		err = json.Unmarshal(data, &file)
	}
	if err != nil {
		l.err = fmt.Errorf("spec children late ids %s: %w", path, err)
		return l
	}
	for _, id := range file.IDs {
		l.ids[id] = true
	}
	return l
}

// save writes the ids when they changed, and does nothing with no path.
func (l *specLateIDs) save() error {
	if l == nil || l.path == "" || !l.dirty {
		return nil
	}
	if err := atomicfile.EnsureDirAndWriteJSON(l.path, map[string][]string{"ids": slices.Sorted(maps.Keys(l.ids))}); err != nil {
		return fmt.Errorf("spec children late ids %s: %w", l.path, err)
	}
	l.dirty = false
	return nil
}

// lateIDs is a copy of the late ids, for specChildrenChunk to read.
func (r *specTickReads) lateIDs() map[string]bool {
	if r == nil || r.late == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.late.ids)
}

// leaveLate records that a chunk read's answer for ids was a timeout (true) or
// an answer, a failure included (false): the first leaves them for the next
// tick, the second takes them off the late list.
func (r *specTickReads) leaveLate(ids []string, timedOut bool) {
	if r == nil || r.late == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range ids {
		if r.late.ids[id] != timedOut {
			r.late.dirty = true
		}
		if timedOut {
			r.late.ids[id] = true
		} else {
			delete(r.late.ids, id)
		}
	}
}

func newSpecTickReads() *specTickReads {
	return &specTickReads{shows: map[string]*beads.Issue{}, phaseCalls: map[string]int{}}
}

// call counts one bd call the tick issued outside show and the client below.
func (r *specTickReads) call() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.count()
	r.mu.Unlock()
}

// count adds one call to the ledger. The caller holds the lock: every write to
// the per-phase counters and the total happens under it, so a read made
// concurrently by show and ShowMultiple cannot tear them.
func (r *specTickReads) count() {
	r.calls++
	if r.phase != "" {
		r.phaseCalls[r.phase]++
	}
}

// setPhase makes name the phase the ledger counts calls under until the next
// setPhase or endPhase. An empty name leaves calls uncounted by phase.
func (r *specTickReads) setPhase(name string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.phase = name
	r.mu.Unlock()
}

// endPhase leaves no phase current and returns how many calls were made under
// the one that was.
func (r *specTickReads) endPhase() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.phaseCalls[r.phase]
	r.phase = ""
	return n
}

// Calls is how many bd calls the tick has issued through the ledger.
func (r *specTickReads) Calls() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// show returns bead id from the ledger, or runs read (one bd call) and keeps
// what it returned. The lock is not held across the read, which is the slow
// part; the map and the counters are touched either side of it, under the lock.
func (r *specTickReads) show(id string, read func() (*beads.Issue, error)) (*beads.Issue, error) {
	if r == nil {
		return read()
	}
	r.mu.Lock()
	issue, ok := r.shows[id]
	r.mu.Unlock()
	if ok {
		return issue, nil
	}
	issue, err := read()
	r.mu.Lock()
	r.count()
	if err == nil && issue != nil {
		r.shows[id] = issue
	}
	r.mu.Unlock()
	return issue, err
}

// client is store with the ledger in front of its reads: Show and ShowMultiple
// answer from beads the tick already read and ask bd only for the rest, and
// every call that does reach bd is counted.
func (r *specTickReads) client(store beads.Client) beads.Client {
	if r == nil {
		return store
	}
	return specTickClient{Client: store, reads: r}
}

// specTickClient is a beads.Client whose reads go through a specTickReads.
type specTickClient struct {
	beads.Client
	reads *specTickReads
}

func (c specTickClient) Show(id string) (*beads.Issue, error) {
	return c.reads.show(id, func() (*beads.Issue, error) { return c.Client.Show(id) })
}

// ShowMultiple reads only the ids the ledger does not hold. Like the store's
// own, it returns what it found beside the error of a group that failed.
func (c specTickClient) ShowMultiple(ids []string) (map[string]*beads.Issue, error) {
	out := make(map[string]*beads.Issue, len(ids))
	var missing []string
	c.reads.mu.Lock()
	for _, id := range ids {
		if issue, ok := c.reads.shows[id]; ok {
			out[id] = issue
		} else {
			missing = append(missing, id)
		}
	}
	c.reads.mu.Unlock()
	if len(missing) == 0 {
		return out, nil
	}
	found, err := c.Client.ShowMultiple(missing)
	c.reads.mu.Lock()
	defer c.reads.mu.Unlock()
	c.reads.count()
	for id, issue := range found {
		out[id] = issue
		if issue != nil {
			c.reads.shows[id] = issue
		}
	}
	return out, err
}

func (c specTickClient) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	// The roster's fan-out reads several rigs at once, so this ledger write
	// races another rig's without the lock count requires (gt-0mzpm).
	c.reads.mu.Lock()
	c.reads.count()
	c.reads.mu.Unlock()
	return c.Client.List(opts)
}

func (c specTickClient) Children(parentID string) ([]*beads.Issue, error) {
	c.reads.mu.Lock()
	c.reads.count()
	c.reads.mu.Unlock()
	return c.Client.Children(parentID)
}

// specChildren reads a bead's direct children and reduces them to what the
// container rule reads (gt-gektq). The read is slingStores.children, whose
// comment says why it is bd's view and not the raw dependency scan.
func specChildren(townRoot, beadID string) ([]specdispatch.Child, error) {
	issues, err := slingStores{}.children(townRoot, beadID)
	if err != nil {
		return nil, err
	}
	return childSpecs(issues), nil
}

// childSpecs reduces a child set to what the container rule reads.
func childSpecs(issues []*beads.Issue) []specdispatch.Child {
	out := make([]specdispatch.Child, 0, len(issues))
	for _, issue := range issues {
		out = append(out, specdispatch.Child{ID: issue.ID, Status: issue.Status})
	}
	return out
}

// specChildrenRead is the children read of one rig's candidates for a store
// that answers no SQL: one ChildrenOf for the ids, then one ShowMultiple for the
// ids ChildrenOf left out. specChildrenReader is what the tick calls; it takes
// the SQL read for a store that has one.
// ChildrenOf drops a childless parent (beads.parseChildrenMapJSON), so an id it
// leaves out is either childless or unresolved; ShowMultiple tells them apart,
// since it returns exactly the ids that exist. A childless id that exists is
// keyed with an empty list, and an id neither read answers has no key.
func specChildrenRead(c beads.Client, ids []string) (map[string][]*beads.Issue, error) {
	kids, err := c.ChildrenOf(ids...)
	if err != nil {
		return nil, err
	}
	if kids == nil {
		kids = map[string][]*beads.Issue{}
	}
	var absent []string
	for _, id := range ids {
		if _, ok := kids[id]; !ok {
			absent = append(absent, id)
		}
	}
	if len(absent) == 0 {
		return kids, nil
	}
	exist, err := c.ShowMultiple(absent)
	if err != nil {
		return nil, err
	}
	for id := range exist {
		kids[id] = []*beads.Issue{}
	}
	return kids, nil
}

// sqlReader is the SQL surface specChildrenFromSQL asks: a bd store answering a declared beadsql statement.
type sqlReader interface {
	SQLCSV(query beadsql.Query) ([][]string, error)
}

// specChildrenFromSQL reads the children of ids in one SQL call, each parent
// keyed to its children as issues with an id and status. A childless parent the
// database holds is keyed empty, and an id it does not hold has no key, as
// specChildrenRead answers.
func specChildrenFromSQL(c sqlReader, ids []string) (map[string][]*beads.Issue, error) {
	rows, err := c.SQLCSV(beadsql.ChildStatuses(ids...))
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 {
		rows = rows[1:] // SQLCSV keeps the header record, which is no parent
	}
	statuses, err := beadsql.ParseChildStatuses(rows)
	if err != nil {
		return nil, err
	}
	kids := make(map[string][]*beads.Issue, len(statuses))
	for parent, children := range statuses {
		is := make([]*beads.Issue, 0, len(children))
		for _, child := range children {
			is = append(is, &beads.Issue{ID: child.ID, Status: child.Status})
		}
		kids[parent] = is
	}
	return kids, nil
}

// specChildrenReader is the default children read of specCandidateChildren: the
// rig's database at dir, read through stores. A store that answers SQLCSV is
// read through specChildrenFromSQL, one call per chunk at about 100 to 200 ms;
// one without it is read through specChildrenRead, whose per-bead bd show costs
// 350 to 923 ms (gt-ci4bf3). A SQL read that fails for any reason but the
// deadline falls back to specChildrenRead for the same chunk, so a schema
// change slows the tick rather than stopping it; a timed-out chunk makes no
// second call and waits for the next tick (gt-jvv9do, gt-qrz8rm). The tick
// passes the zero value; a test passes a store that counts its reads.
func specChildrenReader(stores slingStores) func(dir string, ids []string) (map[string][]*beads.Issue, error) {
	return func(dir string, ids []string) (map[string][]*beads.Issue, error) {
		store := stores.pinnedAt(dir)
		reader, ok := store.(sqlReader)
		if !ok {
			return specChildrenRead(store, ids)
		}
		kids, err := specChildrenFromSQL(reader, ids)
		if err != nil && !isBDTimeout(err) {
			return specChildrenRead(store, ids)
		}
		return kids, err
	}
}

// specCandidateChildren is the tick's children read for the candidates of a
// board read: one bd view per rig the candidates live in, answered per bead,
// with a per-bead fallback when the grouped read fails so one unreadable bead
// does not cost the whole rig its children (gt-km9jt). A candidate the verdict
// memory refuses is not read at all (see childrenWanted). Every other candidate
// is read fresh each tick: a child's change does not move its parent's row, and
// a child added to a childless parent does not move the parent's row either, so
// no remembered child set could be trusted to hold the container hold.
//
// The default read keeps the childless parents a resolved answer names (see
// specChildrenRead), so only an id with no key is read alone. Almost every
// candidate is childless, and a read that drops those would cost each of them a
// second bd call (gt-4u2gt).
func specCandidateChildren(townRoot string, reads *specTickReads, cands []specCandidate, verdicts *specCandidateVerdicts, read func(dir string, ids []string) (map[string][]*beads.Issue, error)) func(beadID string) ([]specdispatch.Child, error) {
	byDir := map[string][]string{}
	unread := map[string]bool{}
	for _, c := range cands {
		if !verdicts.childrenWanted(c) {
			unread[c.Spec.ID] = true
			continue
		}
		dir := resolveBeadDirFromTownRoot(townRoot, c.Spec.ID)
		byDir[dir] = append(byDir[dir], c.Spec.ID)
	}
	if read == nil {
		read = specChildrenReader(slingStores{})
	}
	var mu sync.Mutex
	kids := map[string][]specdispatch.Child{}
	errs := map[string]error{}
	// readIDs holds every id a read has been made for this tick, a failed read
	// included, so an id is read at most once (gt-0kwle3).
	readIDs := map[string]bool{}
	return func(beadID string) ([]specdispatch.Child, error) {
		mu.Lock()
		defer mu.Unlock()
		if unread[beadID] {
			return nil, nil
		}
		dir := resolveBeadDirFromTownRoot(townRoot, beadID)
		if !readIDs[beadID] {
			// The read is the chunk the loop's request opens, not the whole rig:
			// the loop usually stops after a few candidates (gt-0kwle3).
			ids := specChildrenChunk(byDir[dir], beadID, readIDs, specChildrenChunkSize, reads.lateIDs())
			for _, id := range ids {
				readIDs[id] = true
			}
			reads.call()
			group, err := read(dir, ids)
			reads.leaveLate(ids, isBDTimeout(err))
			switch {
			case isBDTimeout(err):
				// A timed-out chunk read is the gateway's cap, not one bad
				// parent: each id is left for the next tick rather than read
				// alone at two bd calls each (gt-qrz8rm).
				for _, id := range ids {
					errs[id] = errSpecChildrenTimeout
				}
			case err != nil:
				// One parent the grouped read could not answer fails the whole
				// read, so each bead is read alone: the rest still get their
				// children and only the unreadable bead reports. With the default
				// read each alone read is two bd calls, so a failed rig costs
				// about two calls per candidate. A failure is rare, and the
				// per-bead read keeps one unreadable bead from failing the rest
				// (gt-4u2gt).
				for _, id := range ids {
					reads.call()
					single, readErr := read(dir, []string{id})
					if readErr != nil {
						errs[id] = readErr
						continue
					}
					kids[id] = childSpecs(single[id])
				}
			}
			for id, is := range group {
				kids[id] = childSpecs(is)
			}
			if err == nil {
				// The grouped read keys a childless parent that exists with an
				// empty list (specChildrenRead and specChildrenFromSQL both
				// key it empty), so a parent missing from a
				// successful answer is one bd did not resolve. It is read
				// alone: a read of the one parent that succeeds and still has no
				// entry for it means bd has no children for it, and a failed
				// read is that bead's error. Reading the grouped absence as "no
				// children" would hide a held container's children from the
				// container hold (gt-k3me9).
				for _, id := range ids {
					if _, answered := group[id]; answered {
						continue
					}
					reads.call()
					single, readErr := read(dir, []string{id})
					if readErr != nil {
						errs[id] = readErr
						continue
					}
					kids[id] = childSpecs(single[id])
				}
			}
		}
		if err := errs[beadID]; err != nil {
			return nil, err
		}
		return kids[beadID], nil
	}
}

// specChildrenChunkSize bounds one children read: the grouped read of every
// wanted candidate is one 11 to 30 s call (gt-8gvizh).
const specChildrenChunkSize = 8

// errSpecChildrenTimeout is what every id of a chunk reports when its read
// timed out: the read's own end, not one bad parent, so the ids are left for
// the next tick rather than retried one bead at a time (gt-qrz8rm).
var errSpecChildrenTimeout = errors.New("children read timed out")

// isBDTimeout reports whether err is a bd call the deadline ended: one that
// wraps context.DeadlineExceeded, or the gateway's kill, which exits 124
// (gt-qrz8rm).
func isBDTimeout(err error) bool {
	return err != nil && (errors.Is(err, context.DeadlineExceeded) || exitCodeOf(err) == 124)
}

// specChildrenChunk is the read that serves the loop when it reaches asked:
// asked, then the unread wanted ids after it in order, until the chunk holds
// size ids or the list ends. An asked id the list does not hold is read alone.
//
// late optionally holds the ids an earlier tick's chunk left unread because its
// read timed out (the tick that keeps them passes them here, gt-6f2yal): they
// fill the chunk only after the ids that are not late, so a parent whose chunk
// keeps timing out cannot hold the front of every tick. No set, or an empty
// one, keeps the list order. Only the first set is read.
func specChildrenChunk(wanted []string, asked string, read map[string]bool, size int, late ...map[string]bool) []string {
	chunk := []string{asked}
	var lateIDs map[string]bool
	if len(late) > 0 {
		lateIDs = late[0]
	}
	if at := slices.Index(wanted, asked); at >= 0 {
		rest := wanted[at+1:]
		// Two passes: the ids that are not late fill the chunk first, so this
		// tick reaches past a chunk that keeps timing out (gt-6f2yal).
		for _, id := range rest {
			if len(chunk) >= size {
				break
			}
			if !read[id] && !lateIDs[id] {
				chunk = append(chunk, id)
			}
		}
		for _, id := range rest {
			if len(chunk) >= size {
				break
			}
			if !read[id] && lateIDs[id] {
				chunk = append(chunk, id)
			}
		}
	}
	return chunk
}

// specHoldKnobs is the dispatcher's own settings the peer-hold question reads:
// the candidate filter's priority ceiling, and the shape gate with the
// template it lints against. Reading them from the town is the caller's
// (specHoldKnobsFrom), so the hold rule itself is a function of the bead and
// these values.
type specHoldKnobs struct {
	MaxPriority int
	ShapeGate   string
	Template    specdispatch.Template
	// Backoff answers why the automatic dispatcher is resting beadID after a
	// failed session start, "" when it is not (dispatch.StartupBackoff). It is
	// the one hold the tick keeps outside the bead that can last an hour, so
	// the guard has to read it. Nil is a caller that never wired the reader,
	// not a bead with no record: the guard cannot tell a resting bead from a
	// dispatchable one, answers "not held", and refuses the resting bead's
	// whole cluster for as long as it rests — the standoff the answer exists
	// to end (gt-mqa3r). specPeerHeldFrom says so on Warn rather than skipping
	// the question in silence.
	Backoff func(beadID string) string
	// Target reads the files the branch beadID's rig lands on holds, for the
	// shape gate's path check (gt-7t1im). The guard asks what the tick asks, so
	// a peer whose Constraints name a file the branch never got is held here
	// too. Nil is a caller that never wired the reader: the lint then refuses a
	// peer naming a file, which holds its cluster rather than reading the peer
	// as next.
	Target func(beadID string) *specdispatch.TargetTree
	// Rig names beadID's own rig, for the lint's other-rig check (gt-qotsst).
	// Nil names no rig, so every known rig counts as another for the peer.
	Rig func(beadID string) string
	// TownRigs is the town's rig names the other-rig check reads, sorted
	// (gt-qotsst). Nil still refuses a path into another rig; it only leaves
	// the prose advisory unable to name the rigs.
	TownRigs []string
	// Warn is where a question left unanswered because its inputs would not
	// read says so; nil falls back to specHoldWarn, so a knob set built by hand
	// cannot make an unanswered question silent.
	Warn io.Writer
}

// warnWriter is where this knob set's unanswered questions go: its own writer,
// or the package's stderr one when a caller built the knobs by hand. Nil must
// not mean silence: an unanswered question reads as "not held", and that
// silent answer is the fail-open the reporting exists to make visible.
func (k specHoldKnobs) warnWriter() io.Writer {
	if k.Warn == nil {
		return specHoldWarn
	}
	return k.Warn
}

// target asks the knob set for beadID's target inventory. A set built without
// the reader answers nil, which the lint refuses a file-naming bead for: the
// peer is held rather than read as next on a check that never ran.
func (k specHoldKnobs) target(beadID string) *specdispatch.TargetTree {
	if k.Target == nil {
		return nil
	}
	return k.Target(beadID)
}

// rig asks the knob set for beadID's own rig. A set built without the reader
// answers "", which the other-rig check reads as no rig of its own.
func (k specHoldKnobs) rig(beadID string) string {
	if k.Rig == nil {
		return ""
	}
	return k.Rig(beadID)
}

// specHoldKnobsFrom reads the knobs from the town's settings — the same keys
// runSpecDispatch reads them from. The second result is false when those
// settings will not load, which leaves the hold question unanswered rather
// than answered wrongly — and says so on warn, since an unanswered question
// disables every peer hold. The knobs carry warn on for the reads that follow.
func specHoldKnobsFrom(townRoot string, warn io.Writer) (specHoldKnobs, bool) {
	path := config.TownSettingsPath(townRoot)
	ts, err := config.LoadOrCreateTownSettings(path)
	if err != nil {
		warnSpecHoldUnread(warn, "town settings "+path, err)
		return specHoldKnobs{}, false
	}
	rigs, err := specTownRigs(townRoot)
	if err != nil {
		warnSpecHoldUnread(warn, "the town's rig list", err)
		return specHoldKnobs{}, false
	}
	sd := loadSpecDispatchConfig(townRoot)
	knobs := specHoldKnobs{
		Warn:        warn,
		MaxPriority: ts.PolecatPool.GetMaxPriority(),
		ShapeGate:   ts.PolecatPool.GetShapeGate(),
		Backoff:     func(beadID string) string { return dispatch.StartupBackoff(townRoot, beadID) },
		Target:      cachedSpecTarget(townRoot, openRigTree),
		Rig:         func(beadID string) string { return specBeadRig(townRoot, beadID) },
		TownRigs:    rigs,
	}
	if knobs.ShapeGate != specdispatch.ShapeGateOff {
		knobs.Template = specdispatch.LoadTemplate(specTemplatePath(sd))
	}
	return knobs, true
}

// specPeerHeldFrom reports why the spec dispatcher would not sling peer, and
// "" when the peer is a bead it would take. It asks the questions the tick asks
// of a candidate before spending a seat: the candidate filter
// (specdispatch.Eligible), whether a working seat already holds the peer's
// defect (specPeerHeldBySeat), the startup backoff, readiness — the ready query
// lists only beads whose blocking dependencies have all resolved, so a peer
// with one still open is never reached at all — the formula declaration, the
// shape gate's verdict, and the container rule. The sling-time overlap guard
// asks this of an unstarted peer, so a cluster whose head is held dispatches
// its next eligible bead instead of none (gt-00gee, gt-mknmb).
//
// The questions read the peer's own pool row rather than the bead: the fields
// they need are the ones a pool fetch already holds (sling.Readiness), so a
// peer costs the guard no bd read. The two exceptions carry their inputs: the
// child set, because bd's parent-child view unions the issue and wisp tables
// which the pool's flat listing does not, so it is read here from the database
// the pool came from; and the held set specPeerHeldBySeat weighs, which is
// reduced from the pool the guard is already reading.
//
// Whether a working seat holds the peer, and the startup backoff, are answered
// because both outlast a tick: a peer resting after a failed session start is
// not the dispatcher's next move for up to an hour (gt-mqa3r), and a peer a
// working seat already has in hand is skipped until that seat closes. Either
// one read as next refuses its whole cluster for as long as it holds. Answering
// whether a working seat holds the peer is also what keeps the backoff answer
// from lapsing into that refusal: once a rest ends the peer is next again, and
// if live work held it all along, the hold — not the rest — is why it cannot be
// slung (gt-36qvt).
//
// A hold the tick decides from its own state that lifts within a tick or two —
// seat availability, the per-tick limit, a red-main revert in flight — is not
// answered: the peer it holds is one the cluster should still wait for.
//
// Nor is a hold that holds every bead of a rig together, such as a parked or
// docked rig: the comparison pool is the candidate's own rig, so such a hold
// can never tell a peer apart from the bead being slung. Nor is the tick's
// other formula skip, a declaration the rig has no formula for (gt-j5cr2):
// answering that one needs the formula-existence query the row cannot give,
// and asking it would spend a bd read per weighed peer on a hold that is rare
// and self-clearing, since whoever renamed the formula names the new one in
// the bead.
//
// Unknown is not held: a peer whose row a degraded pool fetch left unread, and
// a child set that will not read, answer "" and the guard keeps refusing. That
// reads wrong as a delayed dispatch, where the other answer reads wrong as two
// seats on one defect.
func specPeerHeldFrom(store beads.Client, knobs specHoldKnobs, peer sling.Duplicate, pool []sling.Duplicate) string {
	spec := specFromPeer(peer)
	if ok, why := specdispatch.Eligible(spec, knobs.MaxPriority); !ok {
		return why
	}
	// Whether a working seat holds the peer comes before the backoff skip, so
	// the reason reported is the first that holds it.
	if why := specPeerHeldBySeat(peer, pool); why != "" {
		return why
	}
	// The startup backoff is a throttle the tick keeps outside the bead: a head
	// resting for up to an hour is not the dispatcher's next move, so it must
	// not refuse its whole cluster for the length of its rest (gt-mqa3r). A
	// nil reader is a caller that never wired the question; skipping it reads
	// the resting head as next and refuses the cluster, so it is reported as
	// the unanswered read it is rather than passed over in silence.
	if knobs.Backoff == nil {
		warnSpecHoldUnread(knobs.warnWriter(), "the startup backoff", errors.New("no backoff reader configured"))
	} else if why := knobs.Backoff(peer.ID); why != "" {
		return why
	}
	// A peer's open blockers keep it off the ready board the dispatcher draws
	// from, so the query never slings it however eligible it is, and ranking it
	// ahead of a candidate refuses the rest of its cluster until the dependency
	// closes (gt-mknmb).
	if why := specPeerBlocked(peer.Ready.OpenBlockers); why != "" {
		return why
	}
	// A declaration the tick cannot read is a skip: the bead stays ready and is
	// never slung with a declaration the dispatcher could not parse (gt-j5cr2).
	// Left unasked here, a head in that state answered "the dispatcher would
	// sling it" and so refused every lower-ranked bead sharing its test for as
	// long as its declaration stayed broken, while it was itself never slung —
	// the cluster's whole tail waiting on a bead the dispatcher cannot take
	// (gt-7cmjp). The declaration is the row's own labels and vars section, so
	// the question costs the guard no read.
	if _, err := specdispatch.FormulaRunOf(spec); err != nil {
		return err.Error()
	}
	if knobs.ShapeGate != specdispatch.ShapeGateOff && !spec.HasLabel(specdispatch.ShapeWaivedLabel) {
		spec.Target = knobs.target(peer.ID)
		spec.Rig = knobs.rig(peer.ID)
		spec.TownRigs = knobs.TownRigs
		if verdict := specdispatch.Lint(spec, knobs.Template); !verdict.Clean() {
			// The first refusal, as the lint's own one-line verdict names it:
			// the whole ShapeNote can run to every missing section, and this
			// reason is printed per overlapping bead in the guard's report.
			return verdict.Field + ": " + verdict.Reason
		}
	}
	children, err := store.Children(peer.ID)
	if err != nil {
		warnSpecHoldUnread(knobs.warnWriter(), "children of "+peer.ID, err)
		return ""
	}
	spec.Children = childSpecs(children)
	return specdispatch.OpenChildHold(spec)
}

// specPeerHeldBySeat asks whether a working seat already has the defect a peer
// names: why it does, "" when none does. The held set is reduced from the
// guard's own pool by heldBeadFrom, the rule that says which beads hold, so the
// question costs no bd read, and the peer's own text is reduced by specHoldFiles
// and extractOverlapRefs, so the two sides cannot disagree about one defect.
//
// Without this question the peer-hold answer lapses the moment a rest ends: the
// peer stops resting, the guard reads it as next, and it refuses the whole
// cluster behind a peer that live work will hold for as long as that work runs
// (gt-36qvt).
func specPeerHeldBySeat(peer sling.Duplicate, pool []sling.Duplicate) string {
	if len(pool) == 0 {
		return ""
	}
	held := make([]specdispatch.HeldBead, 0, len(pool))
	for _, other := range pool {
		if other.ID == peer.ID || !specSeatHolds(other.Status) {
			continue
		}
		if h, ok := heldBeadFrom(other); ok {
			held = append(held, h)
		}
	}
	if len(held) == 0 {
		return ""
	}
	// The peer's own priority decides whether the hold takes it: an urgent peer
	// the tick would sling despite an overlap is next, so the guard refuses the
	// candidate behind it exactly as it does for an unheld peer (gt-iydx1).
	return specdispatch.HeldOverlap(specHoldFiles(peer.Refs.Files, peer.Ready.Description, peer.Refs.Text), peer.Refs.Tests, peer.Priority, held).Reason
}

// specSeatHolds reports whether a bead in status is one a working seat has in
// hand: the statuses the guard peer question reads (specHeldStatuses).
func specSeatHolds(status string) bool {
	for _, s := range specHeldStatuses {
		if status == s {
			return true
		}
	}
	return false
}

// warnSpecHoldUnread tells the operator a peer-hold question went unanswered
// because what it reads would not load, so the peer counts as not held. The
// production caller passes stderr, so it cannot corrupt a stdout report.
func warnSpecHoldUnread(w io.Writer, what string, err error) {
	if w == nil {
		return
	}
	fmt.Fprintf(w, "%s spec peer-hold check degraded: could not read %s, treating the peer as not held: %v\n",
		style.Dim.Render("Warning:"), what, err)
}

// maxNamedBlockers bounds the blockers a blocked reason names, so one widely
// blocked bead does not turn a hold line into a wall.
const maxNamedBlockers = 3

// specBlocked names why the tick may not sling a candidate: sling.Admit's
// reasons, which name the status each blocker was read with, under the prefix
// its skip line carries (gt-ndad8).
func specBlocked(blockers []string) string {
	return specNamedBlockers(specdispatch.SkipBlocked, blockers)
}

// specPeerBlocked names the blocking dependencies that keep a peer off the
// ready board, and "" when it has none open: the dispatcher's draw is that
// board, so a peer the query leaves out is never slung however eligible it is,
// and ranking it ahead of a candidate refuses the rest of its cluster until the
// dependency closes (gt-mknmb).
func specPeerBlocked(open []string) string {
	return specNamedBlockers(specdispatch.SkipPeerBlocked, open)
}

// specNamedBlockers joins at most maxNamedBlockers ids under prefix.
func specNamedBlockers(prefix string, named []string) string {
	if len(named) == 0 {
		return ""
	}
	more := 0
	if len(named) > maxNamedBlockers {
		more = len(named) - maxNamedBlockers
		named = named[:maxNamedBlockers]
	}
	reason := prefix + strings.Join(named, ", ")
	if more > 0 {
		reason += fmt.Sprintf(" (+%d more)", more)
	}
	return reason
}

// specFromPeer is the peer's pool row as the dispatcher's predicates read it:
// the row's own fields plus the readiness half the pool fetch recovered for it.
// It is specFromIssue's set but for the child set (specPeerHeldFrom reads that)
// and the ephemeral flag, which a pool listing does not carry.
func specFromPeer(peer sling.Duplicate) specdispatch.Spec {
	return specdispatch.Spec{
		ID:          peer.ID,
		Title:       peer.Title,
		Type:        peer.IssueType,
		Status:      peer.Status,
		Assignee:    peer.Ready.Assignee,
		Priority:    peer.Priority,
		CreatedAt:   peer.CreatedAt,
		Labels:      peer.Ready.Labels,
		Description: peer.Ready.Description,
		Design:      peer.Ready.Design,
		Notes:       peer.Ready.Notes,
		Acceptance:  peer.Ready.Acceptance,

		SubmittedForLanding: specLiveLandingRequest(peer.Ready.Notes),
	}
}

// specPeerHeldPinned is specPeerHeldFrom against the rig's own beads, the
// shape the overlap guard asks it in: the knobs come from the town, the peer's
// children from the database its comparison pool came from, and the working
// seats' beads from that same pool.
func specPeerHeldPinned(stores slingStores, townRoot, beadsDir string, peer sling.Duplicate, pool []sling.Duplicate) string {
	return specPeerHeldPinnedTo(specHoldWarn, stores, townRoot, beadsDir, peer, pool)
}

// specHoldWarn is stderr, each distinct warning once: the guard asks the hold
// question for every peer, and a corrupt settings file fails it identically
// for all of them.
var specHoldWarn io.Writer = &onceWriter{w: os.Stderr}

// onceWriter passes each distinct write through to w once and drops repeats.
type onceWriter struct {
	w    io.Writer
	mu   sync.Mutex
	seen map[string]bool
}

func (o *onceWriter) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.seen[string(p)] {
		return len(p), nil
	}
	if o.seen == nil {
		o.seen = map[string]bool{}
	}
	o.seen[string(p)] = true
	return o.w.Write(p)
}

// specPeerHeldPinnedTo is specPeerHeldPinned with the writer its warnings go to.
func specPeerHeldPinnedTo(warn io.Writer, stores slingStores, townRoot, beadsDir string, peer sling.Duplicate, pool []sling.Duplicate) string {
	knobs, ok := specHoldKnobsFrom(townRoot, warn)
	if !ok {
		return ""
	}
	return specPeerHeldFrom(stores.pinnedAt(beadsDir), knobs, peer, pool)
}

// runSpecLintSeveral is gt spec lint with two or more ids: each bead lints in
// order, and the command answers the worst code rather than stopping at a
// refusal. --json and --graph describe one bead, so each refuses more than one
// id before any lint runs (gt-afq2ui).
func runSpecLintSeveral(args []string, asJSON, graph bool, one func(id string) int) error {
	if asJSON {
		return errors.New("--json prints one bead's report; gt spec lint takes one bead id with --json")
	}
	if graph {
		return errors.New("--graph checks one epic's children; gt spec lint takes one bead id with --graph")
	}
	if code := lintEachBead(args, one); code != 0 {
		return NewSilentExit(code)
	}
	return nil
}

func runSpecLint(cmd *cobra.Command, args []string) error {
	townRoot, _ := workspace.FindFromCwd()
	return runSpecLintOn(cmd, args, townRoot, specLintGraph, slingStores{})
}

// runSpecLintOn is runSpecLint with the town root, the --graph flag and the
// stores given, so a test can drive the graph branch through fake stores.
func runSpecLintOn(cmd *cobra.Command, args []string, townRoot string, graph bool, stores slingStores) error {
	return runSpecLintOnWith(cmd, args, townRoot, graph, stores, specLintEstimate, specLintAllowUnestimated)
}

// runSpecLintOnWith is runSpecLintOn with --estimate's and --allow-unestimated's
// flag values given, so a test drives the flags without swapping the package
// variables.
func runSpecLintOnWith(cmd *cobra.Command, args []string, townRoot string, graph bool, stores slingStores, withEstimate, allowUnestimated bool) error {
	if len(args) > 1 {
		return runSpecLintSeveral(args, specLintJSON, graph, func(id string) int {
			err := runSpecLintOnWith(cmd, []string{id}, townRoot, false, stores, withEstimate, allowUnestimated)
			code, ok := IsSilentExit(err)
			if err != nil && !ok {
				// A failure that is not a verdict would otherwise be lost: the
				// several-bead run has one return, and lintEachBead carries only
				// its code.
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: spec lint failed: %v\n", id, err)
				code = specLintExitRefused
			}
			return code
		})
	}
	if graph {
		// --graph checks an epic's children, so there is no one bead for
		// --estimate to estimate; the pair is refused rather than silently
		// dropping the estimate (gt-5ynb86).
		if withEstimate {
			return errors.New("--estimate estimates one bead; --graph checks an epic's children, so there is no one bead to estimate")
		}
		return runSpecGraph(cmd.OutOrStdout(), cmd.ErrOrStderr(), stores, townRoot, args[0], specLintJSON)
	}
	// The dispatch block is read once: it holds both the template path and the
	// story-point size gate the lint applies (gt-mtzx6s).
	sd := loadSpecDispatchConfig(townRoot)
	path := specLintTemplate
	if path == "" {
		path = specTemplatePath(sd)
	}
	// The settings are read before the bead: a config the accessor refuses is
	// the answer the lint has, and no bead read changes it (gt-p2zuge).
	opts, err := specLintOptsFor(sd, townRoot, withEstimate, allowUnestimated, cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	read := specBlockerRead(nil, func(id string) (*beads.Issue, error) { return showBead(townRoot, id) })
	spec, specErr := specForLint(townRoot, args[0], func(id string) (specdispatch.Spec, error) { return showSpec(townRoot, id) }, read, openRigTree)
	return runSpecLintAtWith(cmd.OutOrStdout(), cmd.ErrOrStderr(), townRoot, args[0], spec, specErr, path, hmHintSource(nil), specLintJSON, time.Now(), opts)
}

// specForLint reads beadID for gt spec lint with the target inventory the
// lint's path check reads (gt-7t1im). A bead that did not read is linted on its
// read failure alone, so no inventory is asked for it.
//
// A bead with a Files section also gets the paths its open transitive blockers
// create, so a Files "modify:" path an open blocker adds passes the check
// (gt-hgt9j.12). read is that walk's read: specBlockerRead over bd in
// runSpecLint, a seeded graph in a test. A blocker the walk cannot read returns
// its error here, and the lint refuses the bead on it: a graph read as empty
// would refuse the path. A blocker whose Files section does not parse holds the
// dependent bead the same way, and that is intended — a section that does not
// parse is not a blocker that creates no path, so the walk cannot answer and
// the bead is refused rather than passed on a graph it could not read.
func specForLint(townRoot, beadID string, show func(string) (specdispatch.Spec, error), read func(string) (specdispatch.Spec, []string, error), open treeOpener) (specdispatch.Spec, error) {
	spec, err := show(beadID)
	if err != nil {
		return spec, err
	}
	// The rig list is read here and not defaulted: a registry that will not
	// load refuses the lint, since the advisory cannot tell which names are
	// rigs without it, and a town with an unreadable registry is not an empty
	// one (gt-qotsst).
	rigs, err := specTownRigs(townRoot)
	if err != nil {
		return spec, fmt.Errorf("cannot read the town's rig list: %w", err)
	}
	spec.Rig = specBeadRig(townRoot, beadID)
	spec.TownRigs = rigs
	spec.Target = specLintTarget(townRoot, beadID, open)
	spec.RiskPaths, spec.RiskPathsErr = specRiskPaths(spec, spec.Target)
	return specWithBlockerCreates(spec, read, beadID)
}

// specRiskPaths is the paths a bead's text names that match the risk list at
// the target branch, and why the list could not be read. The text is the
// bead's title, description and acceptance, the whole of what a filer writes
// about the work. internal/land does the matching, so the lint warns about
// exactly the paths a landing would label (docs/design/rework-program.md,
// lever 2).
func specRiskPaths(spec specdispatch.Spec, target *specdispatch.TargetTree) ([]string, string) {
	if target == nil {
		// No branch was read, so the check did not run: name that rather than
		// reading an unread branch as one with no risk list.
		return nil, "the target branch was not read"
	}
	if target.Err != "" {
		// The inventory read failed, so specTargetTree never got to the risk
		// list: carry that reason rather than letting the empty globs read as a
		// branch with no risk list.
		return nil, target.Err
	}
	if target.RiskGlobsErr != "" {
		return nil, target.RiskGlobsErr
	}
	if len(target.RiskGlobs) == 0 {
		return nil, ""
	}
	text := spec.Title + "\n" + spec.Description + "\n" + spec.Acceptance
	return land.MatchRiskPaths(target.RiskGlobs, specdispatch.PathTokens(text)), ""
}

// specFollowupBudget is a rig's follow-up budget, the added lines and files an
// om-followup bead's change may spend, read as gt done reads it: the rig's
// merge_queue settings, or land's defaults for a rig that sets none. A rig the
// resolver does not know reads the defaults, as an unset budget does
// (gt-hixqtv). internal/land imports internal/specdispatch, so the lint is
// handed these numbers here rather than reading them there.
func specFollowupBudget(townRoot, rig string) (maxAdded, maxFiles int) {
	maxAdded, maxFiles = land.DefaultFollowupMaxAddedLines, land.DefaultFollowupMaxFiles
	if mq := rigpkg.ResolveMergeQueueConfig(townRoot, rig); mq != nil {
		maxAdded, maxFiles = mq.GetFollowupMaxAddedLines(maxAdded), mq.GetFollowupMaxFiles(maxFiles)
	}
	return maxAdded, maxFiles
}

// specBeadRig is the rig beadID belongs to, by its ID prefix: the rig the lint's
// other-rig check treats as the bead's own. Empty for a town bead or an unknown
// prefix (gt-qotsst).
func specBeadRig(townRoot, beadID string) string {
	return beads.GetRigNameForPrefix(townRoot, beads.ExtractPrefix(beadID))
}

// specTownRigs is the town's rig names, sorted, from the rig registry. A town
// with no registry has none; a registry that will not load is an error, never
// an empty list, so the rig names the other-rig check narrows to are not read
// as absent (gt-qotsst).
func specTownRigs(townRoot string) ([]string, error) {
	rc, err := config.LoadRigsConfigOrEmpty(constants.MayorRigsPath(townRoot))
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rc.Rigs))
	for name := range rc.Rigs {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// specLintTarget is the target-branch inventory gt spec lint checks beadID's
// Constraints against (gt-7t1im). A bead of no rig, a town bead included, gets
// a tree carrying that error rather than none: the lint then holds a bead
// naming a path with the error named.
func specLintTarget(townRoot, beadID string, open treeOpener) *specdispatch.TargetTree {
	rig := beads.GetRigNameForPrefix(townRoot, beads.ExtractPrefix(beadID))
	if rig == "" {
		return &specdispatch.TargetTree{Err: "no rig holds " + beadID}
	}
	return specTargetTree(filepath.Join(townRoot, rig), open)
}

// cachedSpecTarget is specLintTarget keyed by rig and read once per caller: the
// overlap guard asks it of every peer in a cluster, and a rig's branch does not
// change inside one question. A bead of no rig is answered per bead, since the
// error names it.
func cachedSpecTarget(townRoot string, open treeOpener) func(beadID string) *specdispatch.TargetTree {
	trees := map[string]*specdispatch.TargetTree{}
	return func(beadID string) *specdispatch.TargetTree {
		rig := beads.GetRigNameForPrefix(townRoot, beads.ExtractPrefix(beadID))
		if rig == "" {
			return specLintTarget(townRoot, beadID, open)
		}
		tree, ok := trees[rig]
		if !ok {
			tree = specLintTarget(townRoot, beadID, open)
			trees[rig] = tree
		}
		return tree
	}
}

// treeReader reads a revision's file inventory and one file from it: a
// *git.Git in a tick, a fake in a test.
type treeReader interface {
	TreeFileBlobs(rev string) (map[string]string, error)
	ShowFileAtRev(ref, path string) (string, error)
}

// treeOpener opens the treeReader of a repo directory.
type treeOpener func(repoDir string) treeReader

// openRigTree reads a rig repo's inventories with git.
func openRigTree(repoDir string) treeReader { return git.NewGitWithDir(repoDir, "") }

// specTargetTree is the inventory the lint checks a rig's Constraints paths
// against: the branch the rig's landings target, read from the repo under
// rigPath (gt-7t1im). Every failure is carried in the tree and never dropped: a
// tree that could not be read must not read as one holding no files.
//
// origin's branch is read first, the local one only when origin has none: a
// local main can lag the branch a landing worker targets, and reading it would
// refuse a bead whose prerequisite has already landed.
func specTargetTree(rigPath string, open treeOpener) *specdispatch.TargetTree {
	branch, err := land.RigDefaultBranch(rigPath)
	if err != nil {
		return &specdispatch.TargetTree{Err: "cannot read the rig's default branch: " + firstErrLine(err)}
	}
	// The config names the branch, so a name that is not one literal revision is
	// held before it reaches git: a leading "-" is read as an option and ".."
	// as a range, and neither is a branch a rig reads files from.
	if !validTargetBranch(branch) {
		return &specdispatch.TargetTree{Branch: branch, Err: fmt.Sprintf("the rig's default branch %q is not a branch name", branch)}
	}
	repo := rigPruneRepoDir(rigPath)
	if repo == "" {
		return &specdispatch.TargetTree{Branch: branch, Err: "no git repo under " + rigPath}
	}
	reader := open(repo)
	var lastErr error
	for _, ref := range []string{"origin/" + branch, branch} {
		blobs, err := reader.TreeFileBlobs(ref)
		if err != nil {
			lastErr = err
			continue
		}
		files := make(map[string]struct{}, len(blobs))
		for path := range blobs {
			files[path] = struct{}{}
		}
		tree := &specdispatch.TargetTree{Branch: branch, Files: files}
		tree.RiskGlobs, tree.RiskGlobsErr = specRiskGlobs(reader, ref)
		// ReadersOf greps the same ref; a reader that cannot grep leaves it nil, and
		// a grep that fails is carried as its error.
		if grepper, ok := reader.(interface {
			GrepFilesAtRev(rev string, needles ...string) ([]string, error)
		}); ok {
			tree.ReadersOf = func(p string) ([]string, error) {
				return grepper.GrepFilesAtRev(ref, p)
			}
		}
		tree.PinnedBy = specPinnedBy(reader, ref)
		return tree
	}
	return &specdispatch.TargetTree{Branch: branch, Err: fmt.Sprintf("cannot read %s in %s: %s", branch, repo, firstErrLine(lastErr))}
}

// specRiskGlobs reads the risk list from the same ref the target inventory came
// from, with the loader the landing worker uses (internal/land): a submission
// cannot unlist its own paths, and the lint and the landing read one file one
// way. A list absent at ref is no globs and no error, as land.RiskPathGlobs
// answers; any other failure is carried so the lint names a check that did not
// run instead of passing it.
func specRiskGlobs(reader treeReader, ref string) ([]string, string) {
	text, err := reader.ShowFileAtRev(ref, land.RiskPathsFile)
	if errors.Is(err, git.ErrNotAtRef) {
		return nil, ""
	}
	if err != nil {
		return nil, firstErrLine(err)
	}
	return land.ParseRiskPathGlobs(text), ""
}

// specPinnedBy maps each Go file docs/design/pod-engine.md lists call lines from to that
// document, read at the same ref as the inventory with presubmit.PinnedFiles,
// the parse the inventory test reads. A document absent at ref is an empty map
// and no error, as the risk list is. Any other read or parse failure also
// leaves the map empty and raises nothing: the pinned-doc warning is advice, so
// a failed read is not a warning the lint must name (gt-g3axjd.1).
func specPinnedBy(reader treeReader, ref string) map[string]string {
	pinned := map[string]string{}
	text, err := reader.ShowFileAtRev(ref, presubmit.PodEngineDoc)
	if err != nil {
		return pinned
	}
	files, err := presubmit.PinnedFiles(text)
	if err != nil {
		return pinned
	}
	for _, f := range files {
		if strings.HasSuffix(f, ".go") {
			pinned[f] = presubmit.PodEngineDoc
		}
	}
	return pinned
}

// validTargetBranch reports whether name can be handed to git as one branch
// revision. The name comes from a rig's config.json, so it is checked before
// the read: a leading "-" would be taken as an ls-tree option, and ".." or
// "^"/"~" (refused below as not a branch-name character) would be taken as a
// revision range or another ref, not the branch a landing targets (gt-7t1im).
func validTargetBranch(name string) bool {
	if name == "" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, ".") {
		return false
	}
	if strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".lock") || strings.Contains(name, "..") {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_', r == '-', r == '.', r == '/':
		default:
			return false
		}
	}
	return true
}

// specLintReport is the --json shape for one bead, so a shell caller can read
// the verdict without parsing prose: ok is the exit-0 route, needs_planning
// the exit-2 route, and refusals lists every shape failure in check order.
type specLintReport struct {
	ID            string                 `json:"id"`
	OK            bool                   `json:"ok"`
	NeedsPlanning bool                   `json:"needs_planning"`
	Refusals      []specdispatch.Refusal `json:"refusals"`
	// Advice names the gaps that are worth closing but are not refusals, so
	// they change neither ok nor the exit code. The array is omitted when
	// there is none.
	Advice []string `json:"advice,omitempty"`
	// Warnings are the lint's advisory WARN lines — the risk-path warning and
	// a risk check that could not run — which likewise change neither ok nor
	// the exit code. The array is omitted when there is none.
	Warnings []string `json:"warnings,omitempty"`
	// Hints are the town's prior records on slow tests, shown when the bead's
	// text mentions one. The array is omitted when there are none (gt-p07bw).
	Hints []hmhints.Hit `json:"hints,omitempty"`
}

// specHintLimit is how many prior records a hint shows, and specHintWords are
// the words added to the bead's title for the hm query: a bead that mentions a
// timeout names few of the words its prior records do (gt-p07bw).
const (
	specHintLimit = 3
	specHintWords = "slow tests timeout"
	// specHintTimeout bounds the hm query, so a hung hm delays the lint by at
	// most this long.
	specHintTimeout = 5 * time.Second
)

// specHintSource answers the prior-record hint for a bead's text. The
// production source queries hm; tests pass a fake so no process starts.
type specHintSource func(ctx context.Context, text string, limit int) ([]hmhints.Hit, error)

// hmHintSource returns the production specHintSource: hmhints.Query with run
// (nil runs the real hm) under specHintTimeout. run is the seam hmhints.Query
// already takes, so a test drives this wrapper with a fake and no hm process
// starts (gt-xoqk0).
func hmHintSource(run hmhints.Runner) specHintSource {
	return func(ctx context.Context, text string, limit int) ([]hmhints.Hit, error) {
		ctx, cancel := context.WithTimeout(ctx, specHintTimeout)
		defer cancel()
		return hmhints.Query(ctx, run, text, limit)
	}
}

// slowHintQuery reports whether a bead's text mentions a slow or timed-out
// test and, when it does, the query a hint source takes: the title plus the
// words its prior records are likely to use. Both the polecat's prime hint and
// the spec lint's hint build the trigger and query here, so they ask hm the
// same question (gt-jamix).
func slowHintQuery(title, description string) (string, bool) {
	if !specdispatch.SlowTextHint(title + "\n" + description) {
		return "", false
	}
	return strings.TrimSpace(title + " " + specHintWords), true
}

// specSlowHints asks hint for the top prior records on slow tests when the
// bead's text mentions one, and returns nothing otherwise. A nil source, and
// any hm failure (unavailable, timeout, bad output), is a bead without hints
// (gt-p07bw).
func specSlowHints(spec specdispatch.Spec, hint specHintSource) []hmhints.Hit {
	if hint == nil {
		return nil
	}
	query, ok := slowHintQuery(spec.Title, spec.Description)
	if !ok {
		return nil
	}
	hits, err := hint(context.Background(), query, specHintLimit)
	if err != nil {
		return nil
	}
	return hits
}

// writeSpecHints prints the prior records a hint found, one line each, under a
// heading that says why they are shown. No hits prints nothing.
func writeSpecHints(w io.Writer, hits []hmhints.Hit) {
	if len(hits) == 0 {
		return
	}
	fmt.Fprintln(w, hmSlowHintHeading)
	for _, h := range hits {
		fmt.Fprintf(w, "hint: %s\n", hmHitLine(h))
	}
}

// specLint prints the lint verdict for beadID's spec (or for showErr, the
// failure to read it) against the template at templatePath, and returns the
// exit code as a SilentExit: 0 dispatchable, specLintExitRefused,
// specLintExitNeedsPlan. With asJSON, it prints a specLintReport instead of
// the one line; the exit code is the same either way. A human-form refusal also
// writes the required skeleton to errOut, after the one-line verdict on out, so
// a refusal shows what a right bead looks like (gt-ngtev). A marked bead read
// failure is not a refusal and prints no skeleton (gt-hplot6). After the verdict
// is decided, a bead whose text mentions slow or
// timed-out tests also gets the town's top prior records on stderr (or in the
// report's hints with --json); the hint is advice and changes neither the
// verdict line nor the exit code (gt-p07bw). The report's advice lines
// (specdispatch.Advice) are printed on errOut after the verdict line in human
// form and carried in the report's advice array with --json; like the hint,
// they change neither the verdict nor the exit code.
func specLint(out, errOut io.Writer, beadID string, spec specdispatch.Spec, showErr error, templatePath string, hint specHintSource, asJSON bool) error {
	return specLintVerdict(out, errOut, beadID, spec, showErr, templatePath, hint, asJSON, specLintOpts{})
}

// specLintOpts are the settings one gt spec lint run reads besides the bead and
// the template.
type specLintOpts struct {
	// LintOverMinutes is story_points.lint_over_minutes: the size at or over
	// which the lint refuses a bead by its own sp-minutes label. Zero is off,
	// and the lint then reads no story-point label (gt-mtzx6s).
	LintOverMinutes float64
	// BudgetMaxLines is story_points.lint_budget_max_lines: the change budget
	// in added lines a bead's Size section may declare, past which the lint
	// refuses it. Zero or below is off (gt-muzkwi).
	BudgetMaxLines int
	// BudgetRequired is story_points.lint_budget_required: the lint refuses a
	// bead whose Size section declares no change budget at all. False is off
	// (gt-muzkwi).
	BudgetRequired bool
	// RequireEstimate is the lint's default: a work bead carrying no sp-minutes
	// label, or one whose labels do not read, is refused so the filer hears
	// about the missing estimate now (gt-1cx0o0, gt-uffeik).
	// --allow-unestimated turns it off for a caller linting a bead that cannot
	// have an estimate yet. False is the zero value, so a test seam or another
	// caller of the lint reads no requirement.
	RequireEstimate bool
	// Estimate is --estimate's run of one bead's estimate, nil when the flag
	// is off. It writes the labels and the note before the check, and the lint
	// reads the size that run wrote (gt-5ynb86).
	Estimate func(ctx context.Context, beadID string) (specEstimateOutcome, error)
	// EstimateWait bounds the lint's wait for Estimate; zero is
	// specLintEstimateWait, and a test sets it short (gt-floskq).
	EstimateWait time.Duration
	// ReworkLandings reads a rig's landings of the advisory window, set with
	// --estimate; nil prints no rework advice (gt-ntel2p).
	ReworkLandings func(rig string) ([]land.LandingRecord, error)
	// FollowupBudget is a rig's follow-up budget, the added lines and files
	// the lint holds an om-followup bead's Change line to, read as gt done
	// reads it (gt-hixqtv). Nil leaves both at zero, and the lint then reads
	// land's defaults.
	FollowupBudget func(rig string) (maxAdded, maxFiles int)
}

// specLintEstimateWait is the longest the lint waits for --estimate's run: the
// same specStoryPointTimeout the dispatcher gives the estimate it runs before a
// sling. The estimate has a longer budget of its own (specEstimateTimeout), so
// this shorter bound is what the lint answers to (gt-floskq).
const specLintEstimateWait = specStoryPointTimeout

// specLintOptsFrom is the settings gt spec lint runs with, read from the town's
// spec_dispatch block: the story-point size gate (gt-mtzx6s) and the change
// budget gate (gt-muzkwi). A nil block is every setting off. A change budget
// the accessor refuses stops the lint rather than running the gate off
// (gt-p2zuge).
func specLintOptsFrom(sd *config.SpecDispatchConfig) (specLintOpts, error) {
	budget, err := sd.StoryPointsLintBudgetMaxLines()
	if err != nil {
		return specLintOpts{}, err
	}
	return specLintOpts{
		LintOverMinutes: sd.StoryPointsLintOver(),
		BudgetMaxLines:  budget,
		BudgetRequired:  sd.StoryPointsLintBudgetRequired(),
	}, nil
}

// specLintOptsFor is the settings and flags one gt spec lint run reads: the
// size gate from the town's spec_dispatch block, --estimate's run when the flag
// is set (gt-5ynb86), and the estimate requirement unless --allow-unestimated
// turns it off (gt-1cx0o0). The estimate is attached only when asked for: the
// lint never makes one by default.
func specLintOptsFor(sd *config.SpecDispatchConfig, townRoot string, withEstimate, allowUnestimated bool, errw io.Writer) (specLintOpts, error) {
	opts, err := specLintOptsFrom(sd)
	if err != nil {
		return specLintOpts{}, err
	}
	opts.RequireEstimate = !allowUnestimated
	opts.FollowupBudget = func(rig string) (int, int) { return specFollowupBudget(townRoot, rig) }
	if withEstimate {
		opts.Estimate = specLintEstimateRun(townRoot, errw)
		opts.ReworkLandings = func(rig string) ([]land.LandingRecord, error) {
			return reworkLandings(openRigLandings, townRoot, rig, time.Now())
		}
	}
	return opts, nil
}

// lintOptions is the lint's own view of the settings.
func (o specLintOpts) lintOptions() specdispatch.LintOptions {
	return specdispatch.LintOptions{
		LintOverMinutes: o.LintOverMinutes,
		BudgetMaxLines:  o.BudgetMaxLines,
		BudgetRequired:  o.BudgetRequired,
		RequireEstimate: o.RequireEstimate,
	}
}

// lintOptionsFor is lintOptions with the follow-up budget of the bead's rig,
// read as gt done reads it, so the lint refuses an om-followup bead that
// declares more than the gate accepts (gt-hixqtv). lintOptions stays the
// story-point settings alone, which is what a caller with no bead rig reads.
func (o specLintOpts) lintOptionsFor(rig string) specdispatch.LintOptions {
	opts := o.lintOptions()
	if o.FollowupBudget != nil {
		opts.FollowupMaxAddedLines, opts.FollowupMaxFiles = o.FollowupBudget(rig)
	}
	return opts
}

// gt spec lint --estimate (gt-5ynb86): the lint never estimates by itself, so
// a filer who wants the answer before the bead is slung asks for the estimate
// with the flag. It is the same run gt spec estimate makes — the same labels
// and note — so the lint then reads exactly the size the estimate command
// would have written.

// specLintEstimateRun is --estimate's run of one bead's estimate: the
// estimate command's own specEstimateBead, writing the labels and the note.
// errw takes the estimate's own warnings (a Jev battery that cannot open, for
// one), as gt spec estimate writes them.
func specLintEstimateRun(townRoot string, errw io.Writer) func(ctx context.Context, beadID string) (specEstimateOutcome, error) {
	return specLintEstimateRunFor(
		func(beadID string) specEstimateStore {
			return beads.New(resolveBeadDirFromTownRoot(townRoot, beadID))
		},
		func(beadID string) specEstimateRunner {
			return specEstimateRunner{
				Estimate: estimate.Estimate,
				Deps: func() (estimate.Deps, error) {
					return specEstimateDeps(townRoot, specBeadRig(townRoot, beadID), errw)
				},
			}
		})
}

// specLintEstimateRunFor is specLintEstimateRun with the bead's store and
// runner given, so a test drives --estimate without bd, hm or Jev.
func specLintEstimateRunFor(newStore func(beadID string) specEstimateStore, runnerFor func(beadID string) specEstimateRunner) func(ctx context.Context, beadID string) (specEstimateOutcome, error) {
	return func(ctx context.Context, beadID string) (specEstimateOutcome, error) {
		return specEstimateBead(ctx, beadID, newStore(beadID), specEstimateOpts{}, runnerFor(beadID))
	}
}

// specLintEstimateFirst runs the estimate for beadID and returns spec with the
// labels the run wrote, so the lint checks the size the estimate just made
// without a second read of the bead. An estimate that errored, or whose run
// made none (this time or in the note an earlier run left), is returned as an
// error: the bead was not judged, and a bead the estimate could not judge must
// not pass as a small one.
func specLintEstimateFirst(ctx context.Context, beadID string, spec specdispatch.Spec, run func(context.Context, string) (specEstimateOutcome, error)) (specdispatch.Spec, error) {
	outcome, err := run(ctx, beadID)
	if err != nil {
		// An embedder that missed the deadline names the cause rather than the
		// raw context error, so the refusal says why the estimate was cut off
		// (gt-u1brlc).
		if errors.Is(err, estimate.ErrEmbedderBusy) {
			return spec, fmt.Errorf("embedder busy: Ollama did not answer in %s", specLintEstimateWait)
		}
		return spec, err
	}
	// A run that made no estimate — the estimator failed, its result could not
	// be labeled, or an earlier run recorded that no estimate was possible —
	// leaves the bead unjudged, so the lint refuses it rather than reading the
	// missing label as a small one.
	if outcome.Action == "none" || outcome.Rung == "none" {
		reason := outcome.Reason
		if reason == "" {
			reason = "the estimate was not made"
		}
		return spec, fmt.Errorf("no estimate: %s", reason)
	}
	return specWithEstimateLabels(spec, outcome), nil
}

// specWithEstimateLabels is spec with the labels an estimate run wrote: the
// run's stale labels dropped and its new ones added. The run wrote the same
// change to the bead; applying it here keeps the check on exactly what the run
// made rather than on a second read.
func specWithEstimateLabels(spec specdispatch.Spec, o specEstimateOutcome) specdispatch.Spec {
	labels := make([]string, 0, len(spec.Labels)+len(o.AddLabels))
	for _, l := range spec.Labels {
		if !slices.Contains(o.RemoveLabels, l) {
			labels = append(labels, l)
		}
	}
	for _, l := range o.AddLabels {
		if !slices.Contains(labels, l) {
			labels = append(labels, l)
		}
	}
	spec.Labels = labels
	return spec
}

// specLintVerdict is specLint with opts, the town's settings and flags the lint
// reads: the size gate (gt-mtzx6s) and --estimate's run, which makes the
// estimate first (gt-5ynb86). It prints the verdict and writes no ledger
// (gt-suaka3).
func specLintVerdict(out, errOut io.Writer, beadID string, spec specdispatch.Spec, showErr error, templatePath string, hint specHintSource, asJSON bool, opts specLintOpts) error {
	tmpl := specdispatch.LoadTemplate(templatePath)
	report := specLintReport{ID: beadID, Refusals: []specdispatch.Refusal{}}
	if showErr != nil {
		reason := showErr.Error()
		report.Refusals = append(report.Refusals, specdispatch.Refusal{Field: "bead", Reason: reason})
		// A bead read that failed for any reason other than absence is the lint
		// failing, not a refusal of the bead: it says "failed" and prints no
		// skeleton (gt-hplot6).
		var unread specBeadUnreadError
		if errors.As(showErr, &unread) {
			return emitSpecLint(out, errOut, tmpl, report, fmt.Sprintf("%s: spec lint failed: bead: %v", beadID, showErr), specLintExitRefused, asJSON, false)
		}
		return emitSpecLint(out, errOut, tmpl, report, fmt.Sprintf("%s: spec lint refused: bead: %v", beadID, showErr), specLintExitRefused, asJSON, true)
	}
	// --estimate estimates before the check, as gt spec estimate does, and the
	// lint then reads the labels that run wrote. A failed or absent estimate is
	// a refusal naming its error: a bead the estimate could not judge has not
	// been checked, and must not pass as a small one (gt-5ynb86).
	if opts.Estimate != nil {
		// The estimate's run is given a deadline shorter than its own
		// budget (specEstimateTimeout), so an estimator still working at the
		// lint's deadline is refused rather than waited out (gt-floskq).
		wait := opts.EstimateWait
		if wait <= 0 {
			wait = specLintEstimateWait
		}
		estCtx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		estimated, estErr := specLintEstimateFirst(estCtx, beadID, spec, opts.Estimate)
		if estErr != nil {
			reason := estErr.Error()
			report.Refusals = append(report.Refusals, specdispatch.Refusal{Field: "estimate", Reason: reason})
			return emitSpecLint(out, errOut, tmpl, report, fmt.Sprintf("%s: spec lint refused: estimate: %v", beadID, estErr), specLintExitRefused, asJSON, true)
		}
		spec = estimated
	}
	verdict := specdispatch.LintWith(spec, tmpl, opts.lintOptionsFor(spec.Rig))
	report.OK = verdict.Clean()
	report.NeedsPlanning = verdict.Route == specdispatch.RoutePlanning
	report.Refusals = append(report.Refusals, verdict.Refusals...)
	report.Warnings = verdict.Warnings
	code := specLintExitRefused
	switch verdict.Route {
	case specdispatch.RouteDispatch:
		code = 0
	case specdispatch.RoutePlanning:
		code = specLintExitNeedsPlan
	}
	// Advice and the hint are asked for only after the code is decided: both
	// are advice, so neither changes the verdict line nor the exit code. The
	// size advice reads the spec after --estimate's run, so the sp-large label
	// that run wrote — or removed — is the one the author is told about
	// (gt-9poneu).
	report.Advice = specdispatch.Advice(spec)
	if advice := specLintSizeAdvice(spec); advice != "" {
		report.Advice = append(report.Advice, advice)
	}
	if advice := specLintReworkAdvice(spec, opts.ReworkLandings); advice != "" {
		report.Advice = append(report.Advice, advice)
	}
	report.Hints = specSlowHints(spec, hint)
	if !asJSON {
		writeSpecHints(errOut, report.Hints)
	}
	return emitSpecLint(out, errOut, tmpl, report, verdict.Line(beadID), code, asJSON, true)
}

// specLintReworkAdvice is the line that says how often beads at the bead's
// estimate needed a second attempt, from the rig's landings. Empty when the
// bead has no sp estimate or the ledger holds too few landings at it; a ledger
// that cannot be read says so, so the missing figure is seen (gt-ntel2p).
func specLintReworkAdvice(s specdispatch.Spec, read func(rig string) ([]land.LandingRecord, error)) string {
	points, ok := storypoints.EstimateOf(s.Labels)
	if !ok || read == nil {
		return ""
	}
	recs, err := read(s.Rig)
	if err != nil {
		return "the rework rate could not be read: " + err.Error()
	}
	share, n, _ := land.ReworkRate(recs, points)
	line, _ := reworkAdvice(points, share, n)
	return strings.TrimPrefix(line, "advice: ")
}

// specEstimateMinutesLabelPrefix is the label prefix the estimate writes a
// bead's minutes under.
const specEstimateMinutesLabelPrefix = "sp-minutes:"

// specLintSizeAdvice is the advisory line a bead the estimate flagged sp-large
// gets: the flag marks an estimate that predicts a landing over
// storypoints.SizeFlagLines added lines, and the line names the minutes the
// estimate was made from so a filer sees both where they file (gt-9poneu).
// Empty when the bead carries no sp-large label, so a bead the
// estimate did not flag prints nothing extra. It is advice: it changes no
// verdict and no exit code.
func specLintSizeAdvice(s specdispatch.Spec) string {
	if !s.HasLabel(specEstimateSizeLabel) {
		return ""
	}
	estimate := "estimate unreadable"
	if minutes, ok := specLintSizeMinutes(s.Labels); ok {
		estimate = "estimate " + strconv.FormatFloat(minutes, 'f', -1, 64) + " min"
	}
	return fmt.Sprintf("predicted to land over %d added lines (%s); consider splitting by file group", storypoints.SizeFlagLines, estimate)
}

// specLintSizeMinutes returns the one sp-minutes:<n> value among labels. A
// label with that prefix that does not parse, or two labels that disagree,
// yields false: the advice names the estimate unreadable rather than picking a
// number the bead never declared, the reading the lint's own size gate makes
// (storyPointsMinutes in internal/specdispatch).
func specLintSizeMinutes(labels []string) (float64, bool) {
	found := false
	var minutes float64
	for _, raw := range labels {
		l := strings.TrimSpace(raw)
		if len(l) < len(specEstimateMinutesLabelPrefix) || !strings.EqualFold(l[:len(specEstimateMinutesLabelPrefix)], specEstimateMinutesLabelPrefix) {
			continue
		}
		parsed, err := storypoints.ParseLabel(strings.ToLower(l))
		if err != nil || parsed.Kind != storypoints.KindMinutes {
			return 0, false
		}
		if found && parsed.Minutes != minutes {
			return 0, false
		}
		found, minutes = true, parsed.Minutes
	}
	return minutes, found
}

// runSpecLintAt is the gt spec lint run with the town root and clock given, so
// a test can run the command with the settings of an empty specLintOpts. The
// lint writes no ledger (gt-suaka3), so it reads neither the town root nor the
// clock.
func runSpecLintAt(out, errOut io.Writer, townRoot, beadID string, spec specdispatch.Spec, showErr error, templatePath string, hint specHintSource, asJSON bool, now time.Time) error {
	return runSpecLintAtWith(out, errOut, townRoot, beadID, spec, showErr, templatePath, hint, asJSON, now, specLintOpts{})
}

// runSpecLintAtWith is runSpecLintAt with the town's settings given, so a test
// can drive the size gate through the command (gt-mtzx6s). The town root and
// clock stay in the signature for the existing callers; the lint writes no
// ledger, so it reads neither the town root nor the clock (gt-suaka3).
func runSpecLintAtWith(out, errOut io.Writer, _ string, beadID string, spec specdispatch.Spec, showErr error, templatePath string, hint specHintSource, asJSON bool, _ time.Time, opts specLintOpts) error {
	return specLintVerdict(out, errOut, beadID, spec, showErr, templatePath, hint, asJSON, opts)
}

// writeSpecAdvice prints each lint advisory on its own "advice:" line in w.
// Advice never changes the verdict or the exit code, so a caller that cannot
// write here loses only the note.
func writeSpecAdvice(w io.Writer, advice []string) {
	for _, line := range advice {
		fmt.Fprintf(w, "advice: %s\n", line)
	}
}

// writeSpecWarnings prints the lint's WARN lines, one per line, on errOut
// beside the verdict. A warning changes neither the verdict nor the exit code.
func writeSpecWarnings(w io.Writer, warnings []string) {
	for _, line := range warnings {
		fmt.Fprintf(w, "WARN: %s\n", line)
	}
}

// emitSpecLint prints one lint run's verdict. skeleton says whether a non-zero
// exit also offers the template; a lint that could not read the bead passes
// false, having no description to fix (gt-hplot6).
func emitSpecLint(out, errOut io.Writer, tmpl specdispatch.Template, report specLintReport, line string, code int, asJSON, skeleton bool) error {
	if asJSON {
		data, err := json.Marshal(report)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, string(data))
	} else {
		fmt.Fprintln(out, line)
		writeSpecWarnings(errOut, report.Warnings)
		writeSpecAdvice(errOut, report.Advice)
		if code != 0 && skeleton {
			// Best effort: the exit code carries the verdict, not this write.
			fmt.Fprintf(errOut, "%s", tmpl.Skeleton(report.ID))
		}
	}
	if code == 0 {
		return nil
	}
	return NewSilentExit(code)
}

// specDispatchReport is one tick's outcome; the daemon logs it.
type specDispatchReport struct {
	Hold       string `json:"hold,omitempty"`
	Template   string `json:"template"`
	Roster     string `json:"roster"`
	Candidates int    `json:"candidates"`
	// LabeledFailed counts the ready beads the tick found carrying
	// specdispatch.DispatchFailedLabel: they are out of the queue until the
	// label is cleared, and the health line surfaces the count (gt-q6zoo).
	LabeledFailed int `json:"labeled_failed,omitempty"`
	// DetailsFetched, DetailsCached and DetailsUnread count the pool beads
	// whose design and notes the tick showed, answered from the daemon's
	// cache, and left for a later tick by the per-tick limit (gt-l0vlf).
	DetailsFetched int                 `json:"details_fetched,omitempty"`
	DetailsCached  int                 `json:"details_cached,omitempty"`
	DetailsUnread  int                 `json:"details_unread,omitempty"`
	Dispatched     []specDispatchEntry `json:"dispatched"`
	Refused        []specDispatchEntry `json:"refused"`
	Planning       []specDispatchEntry `json:"planning"`
	Skipped        []specDispatchEntry `json:"skipped"`
	Failed         []specDispatchEntry `json:"failed"`
	// Deferred is the sling-stage part of Skipped: the candidates the tick
	// chose a seat for and whose sling was then deferred (a pool backpressure
	// refusal, a serialization failure that outlasted its retries, a sandbox
	// image or cache volume the seat lacks). The entries stay in Skipped too,
	// so the tick line and its cap count them as before; the daemon logs each
	// one on its own 'deferred:' line, where the cap cannot truncate it
	// (gt-4wcqd).
	Deferred []specDispatchEntry `json:"deferred,omitempty"`
	// Notices are lines the tick decided on but no single candidate owns,
	// logged once each (gt-wgyca).
	Notices []string `json:"notices,omitempty"`
	// Pending is the slings a --background-slings tick planned and did not run:
	// the daemon runs each as `gt spec sling` (spec_background.go, gt-5h70s).
	Pending      []specSlingJob `json:"pending,omitempty"`
	SlingsRun    int            `json:"slings_run,omitempty"`
	SlowestSling time.Duration  `json:"slowest_sling_ns,omitempty"`
	// The phase times of the tick, read on the tick's clock; the daemon logs
	// them on its 'tick took' line. A held tick runs no phase, so none is set.
	RosterTook     time.Duration `json:"roster_ns,omitempty"`
	BoardTook      time.Duration `json:"board_ns,omitempty"`
	CandidatesTook time.Duration `json:"candidates_ns,omitempty"`
	SlingTook      time.Duration `json:"sling_ns,omitempty"`
	// CandidatesSteps is what the candidates phase spent per step outside bd,
	// summed over its candidates on the tick's clock, so the cost line can name
	// the lint (gt-dld6qn); a held tick runs no candidate, so it sets none.
	CandidatesSteps map[string]time.Duration `json:"candidates_steps_ns,omitempty"`
	// The bd reads each phase made, counted by the tick's ledger; the daemon
	// logs them on its 'tick took' line beside the phase times, so a slow
	// phase is also known by how many calls it cost (gt-139dp).
	RosterCalls     int      `json:"roster_calls,omitempty"`
	BoardCalls      int      `json:"board_calls,omitempty"`
	CandidatesCalls int      `json:"candidates_calls,omitempty"`
	Errors          []string `json:"errors,omitempty"`
	// ProbedWorktrees is how many polecat worktrees the roster's dead-hooked
	// walk probed: the seats it ran the full seat read for. The daemon logs it
	// beside the tick's timing, so the probe's cost is visible (gt-gg9hv.73).
	// Nil is a tick that read no roster — a held tick, or one whose roster read
	// failed — which is not the same as a roster that probed none.
	ProbedWorktrees *int `json:"probed_worktrees,omitempty"`
}

type specDispatchEntry struct {
	Bead    string `json:"bead"`
	Rig     string `json:"rig,omitempty"`
	Agent   string `json:"agent,omitempty"`
	Polecat string `json:"polecat,omitempty"`
	// AgeDays and Filer are set on a skipped entry the shape gate holds
	// unshaped: how many whole days the bead has waited on the tick's clock,
	// and the actor that filed it. They let the dashboard and the 30-minute
	// check name the pile instead of reading a bare "unshaped" as a status.
	// Both are omitted when zero or empty, which is what an unknown value and
	// every other skip reason leave.
	AgeDays int    `json:"age_days,omitempty"`
	Filer   string `json:"filer,omitempty"`
	Line    string `json:"line"`
}

// specUnshapedEntry is the skipped entry for a bead the shape gate holds
// unshaped. Its line carries the age and filer as well as the entry's own
// fields: the daemon renders its tick line from Line, so a field alone would
// not reach it.
func specUnshapedEntry(id, rig, reason string, s specdispatch.Spec, now time.Time) specDispatchEntry {
	days, dated := specWaitDays(s.CreatedAt, now)
	e := specDispatchEntry{Bead: id, Rig: rig, Filer: s.CreatedBy}
	if dated {
		e.AgeDays = days
	}
	e.Line = fmt.Sprintf("%s: %s%s", id, reason, specWaitSuffix(days, dated, e.Filer))
	return e
}

// specWaitDays is the whole days between a bead's created_at and the tick's
// clock. dated is false when the stamp cannot be read: an unreadable date is
// not an age of zero, so the entry then carries no age at all. A stamp ahead
// of the clock is no wait at all.
func specWaitDays(createdAt string, now time.Time) (days int, dated bool) {
	created, err := time.Parse(time.RFC3339, strings.TrimSpace(createdAt))
	if err != nil {
		return 0, false
	}
	if d := int(now.Sub(created).Hours() / 24); d > 0 {
		return d, true
	}
	return 0, true
}

// specWaitSuffix renders the unshaped entry's wait as " (6d, filer <name>)",
// naming only the parts that are known. The filer is written escaped, so a
// control character in a bead's created_by cannot reach the tick line.
func specWaitSuffix(days int, dated bool, filer string) string {
	parts := make([]string, 0, 2)
	if dated {
		parts = append(parts, fmt.Sprintf("%dd", days))
	}
	if filer != "" {
		parts = append(parts, "filer "+printableUpdateStatusText(filer))
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

// specCandidate is a ready bead with the rig it lives in.
type specCandidate struct {
	Spec specdispatch.Spec
	Rig  string
	// UpdatedAt and DepCount are the board row's updated_at and dependency
	// count: the key a stored shape-and-label verdict is served against, so an
	// unchanged candidate is not read again (gt-km9jt).
	UpdatedAt string
	DepCount  int
	// Blockers are the bead's blocking edges, from the board's detail read, for
	// the admission check (sling.Admit). The ready board carries no dependency
	// rows (gt-ndad8), so an empty slice is a bead the read answered as having
	// none; a candidate whose edges could not be read is dropped before the
	// tick sees it, because a bead with no list is not a bead with no blockers
	// (specBoardDetails, gt-o70a9's rule for Admit's caller).
	Blockers []beads.IssueDep
	// Run is the formula, variables and actor the bead declares for its own
	// sling; the zero value is a bead that declares none (gt-j5cr2). The tick
	// fills it from the fresh read, before the seat is chosen.
	Run specdispatch.FormulaRun
	// order is the candidate's position among the slings of its tick, set
	// when the tick collects it; the slings run concurrently, so it is what
	// keeps a record of them in candidate order.
	order int
}

// specRoster is the live polecat picture the budget is built from: the seats
// the pool counts as taken per agent — live polecats, in-flight seat claims,
// the seats mid-landing, and the seats whose session is gone while their bead
// is still hooked (poolSeatSessions) — and the newest spawn.
type specRoster struct {
	Live map[string]int
	// DeadHooked counts, per agent, the seats inside Live that no tmux session
	// holds: a crashed polecat waiting for its supervised restart (gt-tldj4).
	DeadHooked map[string]int
	// DeadHookedClasses splits each agent's DeadHooked by the disposition class
	// its dead read named, read from the same tally (gt-ueb3g2). An agent one of
	// whose dead-hooked seats named no class carries no split: the line prints
	// the plain count rather than a blank class.
	DeadHookedClasses map[string]map[string]int
	// ParkedStale counts, per agent, the parked seats with no session that have
	// been parked past agentpause.ParkedSeatRelease. They are not in Live: the seat is
	// released, and the count says so (gt-t7k92).
	ParkedStale map[string]int
	// Unrecorded names the polecats counted under config.UnknownSeatAgent
	// because they record no agent and the seat map has several seats.
	Unrecorded []string
	Newest     time.Time
	// Draining counts, per agent, the polecats the sling's own pool check holds
	// beyond the roster: a draining session the roster read as released, which
	// the sling still counts (no known creation time to release it by), or a
	// session new since the roster read (specDrainingSessions). The tick adds
	// them to its total, so the pre-check reads the count the sling refuses on
	// (gt-97ppg).
	Draining map[string]int
	// ProbedWorktrees is how many polecat worktrees the dead-hooked walk ran
	// the full seat read for: the seats whose git state the tick measured. A
	// seat that holds no hook is skipped before that read, so this is what the
	// roster pays the worktree probe on (gt-gg9hv.73).
	ProbedWorktrees int
	// SandboxRecords are the live sandbox records this tick read: one per
	// record in the town's registry. A record outlives a seat that deferred
	// its bead, so a bead a record's Branch still names is held off a second
	// seat (gt-712i5k).
	SandboxRecords []session.SandboxRecord
	// HookedBeads names the beads the seats inside Live hook, each keyed by
	// specHookedKey (the seat's agent and the bead): a sling still running for
	// that bead on that agent is that seat, not a second one, so it adds no
	// seat to the count the dispatcher decides with (gt-75fma5).
	HookedBeads map[string]bool
	// LiveSeatNames names, as rig/polecat, the seats inside Live that hold a live
	// session, so a running sling for its bead can be matched to that seat by
	// name (gt-nih4xu). A dead-hooked, landing or claimed seat has no live
	// session and is not named; a released parked seat is not in Live at all.
	LiveSeatNames map[string]bool
	// Held names every seat counted in Live, with its state, from the same
	// seat read the count used. A picture above its cap prints them, so the
	// reading can be attributed to seats (gt-5y87fp).
	Held []specdispatch.HeldSeat
	// Counted is every seat counted in Live: the roster's own sessions and the
	// draining ones the sling-side read added. The pool reconciliation compares
	// the gateway's running sandboxes against it, so a draining seat's sandbox
	// is not named uncounted (gt-nsbeg9).
	Counted []poolSession
	// Reconcile is the pool's comparison of the gateway's running sandboxes with
	// Counted, read once per tick. The picture appends its notes, so a reading
	// that disagrees with the sandboxes says which seats it disagrees about
	// (gt-nsbeg9). The zero value is a tick that read no listing and prints
	// nothing.
	Reconcile poolReconcileNotes
}

// specDispatchEnv is every side effect a tick has, so the cycle runs on fakes
// in tests.
type specDispatchEnv struct {
	Hold func() string
	// HoldFileOnly says the operator hold file is the only hold in force, so a
	// held tick runs its estimate-ahead pass and nothing else (gt-r6lb5v). Nil,
	// or a false answer, stops the held tick at the hold: ESTOP, the boot hold
	// and the Ring stop the pass too.
	HoldFileOnly func() bool
	// HoldCandidates is the board read a held tick takes: the candidates
	// Candidates reads, with no timed-out retry, no annotation and no verdict
	// memo, so the read writes nothing. Nil reads Candidates.
	HoldCandidates func() specBoardRead
	// PendingInstall is the pending-install marker in force now, nil when no
	// install is pending: a gt install is in flight and no new sling starts
	// (installpending, gt-2rp64). It is read at the tick's clock, so a test's
	// Now judges the marker. Nil reads no marker.
	PendingInstall func(now time.Time) (*installpending.Marker, error)
	// Drift is the marker a sling refused for a lagging sandbox image leaves,
	// shared with the background sling processes (internal/imagedrift, gt-uisom).
	// The zero value records and holds nothing.
	Drift imagedrift.Store
	// StartupBackoff reports why an automatic sling of beadID must wait: its
	// last sling failed at session start and the resting window has not
	// elapsed (dispatch.StartupBackoff). Nil consults no record, which is what
	// a tick with no town to read wants.
	StartupBackoff func(beadID string) string
	Candidates     func() specBoardRead
	// Verdicts is the shape-and-label memory the scan serves an unchanged
	// candidate from (specCandidateVerdicts). Nil decides every candidate from
	// the bead it read, which is what a tick that keeps nothing does.
	Verdicts *specCandidateVerdicts
	Show     func(beadID string) (specdispatch.Spec, error)
	// ShowFresh is Show that never answers from an earlier read of the tick: the
	// last-moment re-read before a sling is the check that a submission did not
	// land in the window, so it asks bd. Nil falls back to Show (gt-u8rbh).
	ShowFresh func(beadID string) (specdispatch.Spec, error)
	// Children reads a bead's direct children for the container rule
	// (gt-gektq). The set is read here and handed to specdispatch, which never
	// queries.
	Children func(beadID string) ([]specdispatch.Child, error)
	RigHold  func(rig string) string
	// HeldRigHold is the rig holds a held tick's estimate-ahead walk checks:
	// RigHold with the operator hold file left out, since that file is the hold
	// the walk runs under (gt-r6lb5v). Nil reads RigHold, which holds more, so
	// the walk skips more beads, never fewer.
	HeldRigHold func(rig string) string
	// LandingHold gives the reason a rig's landing queue holds its candidates,
	// and the error a failed read returns (gt-e08761); nil holds nothing.
	LandingHold func(rig string) (string, error)
	// RevertInFlight is the revert the rig's red-main owner has building or
	// queued, from the state the landing worker writes; nil is none. It holds
	// that rig's red-main beads, never any other bead (gt-zkdwt).
	RevertInFlight func(rig string) *specdispatch.Revert
	Roster         func() (specRoster, error)
	// RecountSeat recounts the room an agent's sling would take, just before the
	// sling starts: the occupancy read the sling itself passes to routeWith, so
	// a seat or a town total filled since the roster read is seen before the
	// sling spends its setup on a refusal (gt-cx16fq). A cap of 0 is no bound
	// and leaves the sling's own check to decide. Nil recounts nothing, which is
	// a tick with no seat picture to re-read.
	RecountSeat func(agent string) (specSeatRecount, error)
	// Annotate adds text as a comment unless the bead already carries a
	// comment starting with key, so each kind of note lands once.
	Annotate func(beadID, key, text string) error
	AddLabel func(beadID, label string) error
	// RemoveLabel takes a label off a bead through the same seam AddLabel
	// writes with: the split route's stale drop uses it (gt-71y4v3).
	RemoveLabel func(beadID, label string) error
	// DropTimeoutRetry removes the timeout label and the kill count a sling
	// killed at its bound left on a bead. A failure of any other kind calls it,
	// so the dispatcher does not sling that bead again on a kill's retries
	// (gt-vaivp). Nil drops nothing.
	DropTimeoutRetry func(beadID string) error
	// DropContention removes the contention label and the schedule a spent
	// contention left on a bead. A failure of any other kind calls it, so the
	// bead's last reason is the failure a person clears (gt-nnq9a2). Nil drops
	// nothing.
	DropContention func(beadID string) error
	// RecordLockTimeout writes the consecutive assignee-lock-timeout count a
	// deferred sling leaves on its bead, and ClearLockTimeout drops it when the
	// bead's next outcome is not another timeout (gt-a4cdcd). A Record that
	// fails or is unwired cannot bound the retries, so the sling labels the
	// bead instead of deferring it again.
	RecordLockTimeout func(beadID string, attempts int) error
	ClearLockTimeout  func(beadID string) error
	// RecordContention writes the contention schedule a bond lost to database
	// contention leaves on its bead, and ClearContention drops it when a sling
	// dispatches the bead (gt-kmkpao). A Record that fails or is unwired is
	// reported and the bead is not labeled: the loss is the host's load, not
	// the bead's defect.
	RecordContention func(beadID string, rec specdispatch.ContentionState) error
	ClearContention  func(beadID string) error
	// LockTimeoutRecorded reports whether a bead's comments record an
	// assignee-lock timeout run still in progress (specdispatch's
	// LockTimeoutRecorded), asked when the planned count is missing: a run the
	// stored count lost still reads as the retries spent, never as a fresh
	// start (gt-a4cdcd). Nil cannot answer, and the timeout labels the bead
	// rather than deferring it on a history nothing read.
	LockTimeoutRecorded func(beadID string) (bool, error)
	// BranchOnOrigin reports whether a bead's recorded resume branch still
	// exists on the rig's origin. An error means the answer is unknown, and
	// the candidate is left for the next tick (gt-gzhin.3).
	BranchOnOrigin func(rig, branch string) (bool, error)
	// FormulaExists errors when a formula a bead declares is not one the rig
	// can sling. It is asked only for a bead that declares one (gt-j5cr2).
	FormulaExists func(rig, formula string) error
	Sling         func(c specCandidate, resumeBranch string, seat specdispatch.SeatChoice) (polecat string, err error)
	Sleep         func(time.Duration)
	Now           func() time.Time
	// Lint is a candidate's shape verdict. Nil is the lint with the tick's
	// template and settings, which is what the dispatcher runs; a test injects
	// one whose cost its clock can report (gt-dld6qn).
	Lint     func(specdispatch.Spec) specdispatch.LintVerdict
	Template specdispatch.Template
	Budget   specdispatch.Budget // agents, caps and preferences; live counts filled per tick
	PerTick  int
	// MaxInFlight is how many slings the tick runs at once
	// (spec_dispatch.max_in_flight). Zero is the code default, never
	// unbounded (gt-16pqa).
	MaxInFlight int
	DryRun      bool
	// TownRoot is the town the tick runs on: its verdict ledger lives under
	// that town's runtime directory (specdispatch.LedgerPath, gt-8thox). Empty
	// records no ledger, which is what a test that checks only what the tick
	// decided gets.
	TownRoot string
	// LedgerWarn is where a ledger the tick could not read or write says so;
	// nil is stderr. The tick itself never fails over it.
	LedgerWarn io.Writer
	// Ledger is the file operations the ledger is read and written through;
	// nil is the town's own file (specdispatch.LoadLedger and Ledger.Save). A
	// test that needs one of them to fail injects it here, instead of making
	// the host's permissions decide whether the failure happens (gt-tcsnr).
	Ledger *specLedgerFile
	// Background hands the tick's slings back in the report instead of running
	// them (specSlingJob): the daemon runs each one in the background, so the
	// tick returns once it has planned (gt-5h70s).
	Background bool
	// InFlight is the slings the daemon still has running from earlier ticks.
	// Each one counts as a taken seat, its bead is not a candidate, and its
	// files hold overlapping candidates as a hooked bead's would (gt-5h70s).
	InFlight []specInFlight
	// MaxPriority is the ceiling on a candidate's priority number
	// (polecat_pool.max_priority): a bead numbered higher is backlog.
	MaxPriority int
	// ShapeGate is what the lint's verdict does to a candidate: off runs no
	// lint, warn holds a refused bead and comments the verdict, refuse also
	// labels it needs-shape (polecat_pool.shape_gate, gt-cq5gb, gt-f8ppx).
	ShapeGate string
	// OMThreshold reads the review threshold from the rig's own .om.json: the
	// number the overrun-stop box bands (gt-b9j3o.4). 0 is a rig that sets
	// none, and an error is a read that failed, which the tick reports rather
	// than reading as 0.
	OMThreshold func(rig string) (float64, error)
	// Target reads the files the branch a rig's work lands on holds, for the
	// lint's path check (gt-7t1im). Nil asks nothing, which is what a test of
	// some other hold wants; the tick itself always wires it.
	Target func(rig string) *specdispatch.TargetTree
	// TownRigs is the town's rig names, sorted, the lint's other-rig check reads
	// (gt-qotsst). A tick sets it once from the rig registry; nil leaves the
	// prose advisory unable to name a rig, and paths are still refused.
	TownRigs []string
	// BlockerRead reads a bead's spec and the ids of its open blockers, the
	// walk specdispatch.Spec.BlockerCreates is filled from: the paths an open
	// transitive blocker creates pass the lint's Files check (gt-hgt9j.12).
	// Nil asks nothing; the lint then refuses a Files path no blocker is known
	// to create, which holds the bead rather than passing it on a graph that
	// was never read.
	BlockerRead func(beadID string) (specdispatch.Spec, []string, error)
	// Claims returns the target claims of the other beads in a candidate's
	// rig: the test files and test identifiers their own text names, with the
	// state that decides whether each holds the candidate
	// (specdispatch.TargetClaimHold, gt-n6jbw). A read that fails holds the
	// candidate, and so does a nil seam — a checker that is not wired holds
	// rather than dispatching what it never checked. A peer whose own design
	// and notes were not read holds nothing: it names no path the rule can
	// compare, and the conflict resolves at the merge (gt-dnp9c). Such a peer
	// that is in flight or slated ahead is reported as a notice
	// (specdispatch.UnreadClaimPeers), so an unknown claim cannot pass as an
	// idle seat.
	Claims func(beadID string) ([]specdispatch.Claimant, error)
	// Reads is the ledger the tick's own reads go through, so the tick can
	// name the phase each one was made under (gt-139dp). Nil counts no phase,
	// which is what a test of what the tick decided wants.
	Reads *specTickReads
	// StoryPointShadow runs the shadow estimate on each bead just before its
	// sling (story_points.shadow, gt-5d9k2f.14). Off by default; a failed or
	// timed-out estimate logs one line and the sling goes ahead.
	StoryPointShadow bool
	// StoryPointSplitOver is the split route's trigger in minutes
	// (story_points.split_over_minutes, gt-5d9k2f.18). Zero is off. When set, a
	// bead at or over it on a rung of at least two inputs is labeled for
	// splitting instead of slung.
	StoryPointSplitOver float64
	// StoryPointLintOver is the size gate's trigger in minutes
	// (story_points.lint_over_minutes, gt-mtzx6s). Zero is off. When set, the
	// lint refuses a candidate whose own sp-minutes label is at or over it, so
	// the bead is split before a seat finds out at the overrun stop.
	StoryPointLintOver float64
	// StoryPointLintBudgetMaxLines is the change budget ceiling in added lines
	// (story_points.lint_budget_max_lines, gt-muzkwi). Zero is off.
	StoryPointLintBudgetMaxLines int
	// StoryPointLintBudgetRequired refuses a candidate whose Size section
	// declares no change budget (story_points.lint_budget_required,
	// gt-muzkwi). False is off.
	StoryPointLintBudgetRequired bool
	// FollowupBudget is a rig's follow-up budget, the added lines and files the
	// lint holds an om-followup bead's Change line to, read as gt done reads it
	// (gt-hixqtv). Nil reads land's defaults, the budget a rig that configures
	// none has.
	FollowupBudget func(rig string) (maxAdded, maxFiles int)
	// StoryPointEstimate is the estimate the tick runs for a bead, under a
	// context the tick cancels on timeout. Production is specStoryPointEstimate.
	// The outcome carries the numbers the split route reads.
	StoryPointEstimate func(ctx context.Context, beadID string) (specEstimateOutcome, error)
	// EstimateAheadRead reads a shaped candidate in full, with its comments, for
	// the estimate-ahead pass (gt-hzb051). The pass runs after the slings, so
	// the comments are read fresh: an estimate the sling hook just wrote is the
	// bead's current one. The context is done once the read phase's timeout has
	// passed, so a reader stops before its next call rather than working on for
	// a tick that no longer waits. Nil leaves the pass unable to read a
	// candidate, which it logs as one line rather than reading as nothing to
	// estimate.
	EstimateAheadRead func(ctx context.Context, beadID string) (*beads.Issue, []beads.Comment, error)
	// EstimateAheadCurrent is called by the pass for each bead it read whose
	// estimate is current, so the tick can remember it and not read it again
	// while its board row is unmoved (gt-ldwxio). Nil remembers nothing.
	EstimateAheadCurrent func(beadID string)
	// EstimateAheadAfter is the timer the estimate-ahead pass's read phase
	// waits on; nil is time.After. A test injects one it controls, so a read
	// phase's timeout is driven with no wall clock, beside the estimate's own
	// After.
	EstimateAheadAfter func(d time.Duration) <-chan time.Time
	// After is the timer the story-point estimate's timeout waits on; nil is
	// time.After. A test injects one that fires at once, so no wall clock is
	// read.
	After func(d time.Duration) <-chan time.Time
}

// specLedgerFile is the verdict ledger's two file operations, so a test can
// drive the tick through a read or a write that fails without depending on the
// permissions of the host it runs on. A nil field is the real operation.
type specLedgerFile struct {
	Load func(path string) (*specdispatch.Ledger, error)
	Save func(path string, ledger *specdispatch.Ledger) error
}

// specLockTimeoutCounter is the pair of writes a bead's consecutive
// assignee-lock-timeout count lives behind, in the bead's metadata, for both
// the tick and the background sling processes that carry the count across
// ticks (gt-a4cdcd).
func specLockTimeoutCounter(townRoot string) (record func(beadID string, attempts int) error, clear func(beadID string) error) {
	store := func(id string) beads.Client {
		return beads.NewPinned(resolveBeadDirFromTownRoot(townRoot, id))
	}
	record = func(id string, attempts int) error {
		return store(id).Update(id, beads.UpdateOptions{
			SetMetadata: []string{fmt.Sprintf("%s=%d", specdispatch.LockTimeoutAttemptsKey, attempts)},
		})
	}
	clear = func(id string) error {
		return store(id).Update(id, beads.UpdateOptions{
			UnsetMetadata: []string{specdispatch.LockTimeoutAttemptsKey},
		})
	}
	return record, clear
}

// specContentionStore is the pair of writes a bead's contention schedule lives
// behind, in the bead's metadata, for both the tick and the background sling
// processes that carry the schedule across ticks (gt-kmkpao).
func specContentionStore(townRoot string) (record func(beadID string, rec specdispatch.ContentionState) error, clear func(beadID string) error) {
	store := func(id string) beads.Client {
		return beads.NewPinned(resolveBeadDirFromTownRoot(townRoot, id))
	}
	record = func(id string, rec specdispatch.ContentionState) error {
		return store(id).Update(id, beads.UpdateOptions{
			SetMetadata: []string{
				fmt.Sprintf("%s=%s", specdispatch.ContentionFirstKey, rec.First.UTC().Format(time.RFC3339)),
				fmt.Sprintf("%s=%d", specdispatch.ContentionAttemptsKey, rec.Attempts),
				fmt.Sprintf("%s=%s", specdispatch.ContentionRetryAtKey, rec.RetryAt.UTC().Format(time.RFC3339)),
			},
		})
	}
	clear = func(id string) error {
		return store(id).Update(id, beads.UpdateOptions{
			UnsetMetadata: []string{
				specdispatch.ContentionFirstKey,
				specdispatch.ContentionAttemptsKey,
				specdispatch.ContentionRetryAtKey,
			},
		})
	}
	return record, clear
}

// specDropContention clears the contention label and the schedule a bead's
// spent contention left on it, so a failure of another kind is the only reason
// it carries (gt-nnq9a2).
func specDropContention(townRoot string) func(beadID string) error {
	return func(id string) error {
		return specDropContentionFrom(beads.NewPinned(resolveBeadDirFromTownRoot(townRoot, id)), id)
	}
}

// specDropContentionFrom is specDropContention over a store the caller
// supplies, so a test runs the drop against a fake instead of a live bd.
func specDropContentionFrom(b beads.Client, beadID string) error {
	return b.Update(beadID, beads.UpdateOptions{
		RemoveLabels: []string{specdispatch.ContentionLabel},
		UnsetMetadata: []string{
			specdispatch.ContentionFirstKey,
			specdispatch.ContentionAttemptsKey,
			specdispatch.ContentionRetryAtKey,
		},
	})
}

// specContentionOf is the contention schedule a bead's metadata records, nil
// when it records none.
func specContentionOf(metadata []byte) *specdispatch.ContentionState {
	rec, ok := specdispatch.ContentionRecord(metadata)
	if !ok {
		return nil
	}
	return &rec
}

// specContentionSkipLine is the hold line for a bead whose lost bond scheduled
// a retry still ahead of now, or "" when the bead may go on. The schedule is
// read from the freshest read of the bead, so a loss written after the
// candidate read holds too (gt-6kg6xb, gt-qjlu07).
func specContentionSkipLine(id string, latest specdispatch.Spec, now time.Time) string {
	rec := specContentionOf(latest.Metadata)
	if rec == nil || !specdispatch.ContentionWaiting(*rec, now) {
		return ""
	}
	return fmt.Sprintf("%s: %s%s", id, specdispatch.SkipContentionBackoff, rec.RetryAt.UTC().Format(time.RFC3339))
}

// specSweepHeld reports whether the town's red hold records a failed tier
// sweep; a read error counts as held and an empty root reads no record.
func specSweepHeld(townRoot string) bool {
	if townRoot == "" {
		return false
	}
	rec, err := dispatch.ReadRedHold(townRoot)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(rec.Reasons, func(r dispatch.RedHoldReason) bool {
		return r.Kind == dispatch.RedHoldSweepRed || r.Kind == dispatch.RedHoldSweepNoResult
	})
}

// specTraceWaitLine decides the traced-cause wait fresh; it changes with time.
func specTraceWaitLine(id string, spec specdispatch.Spec, env specDispatchEnv) string {
	if why := specdispatch.TraceWait(spec, env.Now(), specSweepHeld(env.TownRoot)); why != "" {
		return id + ": " + why
	}
	return ""
}

// recordLockTimeout writes a bead's consecutive assignee-lock-timeout count
// through the env's writer. An env with no writer cannot bound the deferrals,
// and the caller labels the bead instead (gt-a4cdcd).
func (e specDispatchEnv) recordLockTimeout(beadID string, attempts int) error {
	if e.RecordLockTimeout == nil {
		return errors.New("no lock timeout counter is wired")
	}
	return e.RecordLockTimeout(beadID, attempts)
}

// clearLockTimeout drops a bead's consecutive assignee-lock-timeout count. An
// env with no writer never recorded one, so there is nothing to clear.
func (e specDispatchEnv) clearLockTimeout(beadID string) error {
	if e.ClearLockTimeout == nil {
		return nil
	}
	return e.ClearLockTimeout(beadID)
}

// recordContention writes a bead's contention schedule through the env's
// writer. An env with no writer is reported by the caller, which labels
// nothing: the loss is the host's, not the bead's (gt-kmkpao).
func (e specDispatchEnv) recordContention(beadID string, rec specdispatch.ContentionState) error {
	if e.RecordContention == nil {
		return errors.New("no contention store is wired")
	}
	return e.RecordContention(beadID, rec)
}

// clearContention drops a bead's contention schedule. An env with no writer
// never recorded one, so there is nothing to clear.
func (e specDispatchEnv) clearContention(beadID string) error {
	if e.ClearContention == nil {
		return nil
	}
	return e.ClearContention(beadID)
}

// lockTimeoutHistory answers whether a bead's comments record an
// assignee-lock-timeout run still in progress. An env with no reader answers an
// error: the timeout then labels the bead, because deferring it on a history
// nobody read is the unbounded retry the bound exists to stop (gt-a4cdcd).
func (e specDispatchEnv) lockTimeoutHistory(beadID string) (bool, error) {
	if e.LockTimeoutRecorded == nil {
		return false, errors.New("no lock timeout history is wired")
	}
	return e.LockTimeoutRecorded(beadID)
}

// specLockTimeoutRecorded reads a bead's comments and answers whether they
// record an assignee-lock-timeout run still in progress (gt-a4cdcd).
func specLockTimeoutRecorded(storeFor func(beadID string) beads.Client) func(beadID string) (bool, error) {
	return func(beadID string) (bool, error) {
		comments, err := storeFor(beadID).Comments(beadID)
		if err != nil {
			return false, fmt.Errorf("reading comments: %w", err)
		}
		texts := make([]string, 0, len(comments))
		for _, c := range comments {
			texts = append(texts, c.Text)
		}
		return specdispatch.LockTimeoutRecorded(texts), nil
	}
}

// lint is a candidate's shape verdict: the injected Lint when one is wired,
// else the lint with the tick's template and settings.
func (e specDispatchEnv) lint(spec specdispatch.Spec) specdispatch.LintVerdict {
	if e.Lint != nil {
		return e.Lint(spec)
	}
	return specdispatch.LintWith(spec, e.Template, e.lintOptionsFor(spec.Rig))
}

// lintOptions is the settings the tick lints a candidate with: the same
// settings gt spec lint reads, so a candidate the seat's lint would refuse is
// held here instead of slung (gt-muzkwi).
func (e specDispatchEnv) lintOptions() specdispatch.LintOptions {
	return specdispatch.LintOptions{
		LintOverMinutes: e.StoryPointLintOver,
		BudgetMaxLines:  e.StoryPointLintBudgetMaxLines,
		BudgetRequired:  e.StoryPointLintBudgetRequired,
	}
}

// lintOptionsFor is lintOptions with the follow-up budget of the candidate's
// rig, read as gt done reads it, so the tick holds an om-followup bead the
// seat's own lint would refuse (gt-hixqtv). An env with no reader falls back
// to the lint's defaults, as a rig that configures none does.
func (e specDispatchEnv) lintOptionsFor(rig string) specdispatch.LintOptions {
	opts := e.lintOptions()
	if e.FollowupBudget != nil {
		opts.FollowupMaxAddedLines, opts.FollowupMaxFiles = e.FollowupBudget(rig)
	}
	return opts
}

// inFlightCap is the number of slings the tick runs at once. An env that sets
// none runs the code default rather than unbounded (gt-16pqa).
func (e specDispatchEnv) inFlightCap() int {
	if e.MaxInFlight > 0 {
		return e.MaxInFlight
	}
	return config.DefaultSpecMaxInFlight
}

// ledgerFile is the env's ledger access, or the town's own file when it sets
// none.
func (e specDispatchEnv) ledgerFile() specLedgerFile {
	f := specLedgerFile{
		Load: specdispatch.LoadLedger,
		Save: func(path string, l *specdispatch.Ledger) error { return l.Save(path) },
	}
	if e.Ledger != nil {
		if e.Ledger.Load != nil {
			f.Load = e.Ledger.Load
		}
		if e.Ledger.Save != nil {
			f.Save = e.Ledger.Save
		}
	}
	return f
}

// target asks the env for rig's target inventory. A tick built without the
// reader lets the lint check no paths.
func (e specDispatchEnv) target(rig string) *specdispatch.TargetTree {
	if e.Target == nil {
		return nil
	}
	return e.Target(rig)
}

// withBlockerCreates fills full.BlockerCreates from the bead's open transitive
// blockers (gt-hgt9j.12). A tick built without the reader leaves the set
// unread, so a Files path no blocker is known to create is refused rather than
// passed on a graph that was never walked.
func (e specDispatchEnv) withBlockerCreates(full specdispatch.Spec) (specdispatch.Spec, error) {
	if e.BlockerRead == nil {
		return full, nil
	}
	return specWithBlockerCreates(full, e.BlockerRead, full.ID)
}

// overrunThreshold asks the env for rig's review threshold. A tick built with no
// reader is a construction error, not a rig that sets no rubric: it reports and
// flags nothing, so the gap is visible rather than silently unflagging every
// bead.
func (e specDispatchEnv) overrunThreshold(rig string) (float64, error) {
	if e.OMThreshold == nil {
		return 0, errors.New("this tick reads no review threshold")
	}
	return e.OMThreshold(rig)
}

// showFresh is the read of a bead made at the last moment before its sling.
func (e specDispatchEnv) showFresh(beadID string) (specdispatch.Spec, error) {
	if e.ShowFresh != nil {
		return e.ShowFresh(beadID)
	}
	return e.Show(beadID)
}

// specCandidateSteps sums the candidates phase's steps by name on the tick's
// clock, so the report says what the phase spends outside bd (gt-dld6qn); a
// nil timer times nothing.
type specCandidateSteps struct {
	now    func() time.Time
	totals map[string]time.Duration
}

// time runs fn and adds the clock time it took under name.
func (s *specCandidateSteps) time(name string, fn func()) {
	if s == nil {
		fn()
		return
	}
	at := s.now()
	fn()
	s.add(name, s.now().Sub(at))
}

// add sums d under name.
func (s *specCandidateSteps) add(name string, d time.Duration) {
	if s == nil {
		return
	}
	if s.totals == nil {
		s.totals = map[string]time.Duration{}
	}
	s.totals[name] += d
}

// all is the sum per step name, nil when the timer timed nothing.
func (s *specCandidateSteps) all() map[string]time.Duration {
	if s == nil {
		return nil
	}
	return s.totals
}

// runSpecDispatchCycle is one tick. It never guesses: under the default warn
// gate a bead the lint refuses is held — skipped unshaped and commented once —
// and one that needs planning is held too, labeled needs-planning and reported
// by its planning state; under refuse the refused bead is also labeled
// needs-shape, and the planning bead is held the same way. A planning bead is
// never slung under either gate (gt-tod3q): it is the planner's, and the tick
// only labels, comments and reports its state ("needs plan" or "plan proposed",
// gt-4k3fj.14). Off runs no lint. A bead labeled spec-shape-waived waives the
// lint and dispatches under any gate (gt-f8ppx). A container — a bead with at
// least one open child — is held until its children close, under any gate
// (gt-gektq), and so is a candidate whose own text names a path a bead already
// hooked to a working seat names: the same defect filed twice inside one
// dispatch window (gt-z80p9). A candidate is slung only onto a free seat that
// takes it, and a skip leaves it ready for the next tick.
func runSpecDispatchCycle(env specDispatchEnv) specDispatchReport {
	report := specDispatchReport{Template: env.Template.Source}
	defer func() { specRecordTickVerdicts(env, report) }()
	// The ledger states what this tick saw, so every way out of the tick
	// records — a held tick and a tick that read no candidates record an empty
	// set, which clears the verdicts of beads the dispatcher has since taken
	// (gt-8thox). A dry run decides without acting, so it records nothing and
	// leaves the last real tick's reasons in place.
	if hold := env.Hold(); hold != "" {
		report.Hold = hold
		// The operator hold file alone lets the estimate-ahead pass run: it
		// writes only the estimate's own labels and note, and slings nothing
		// (gt-r6lb5v). Any other hold stops the tick here, pass included.
		if env.HoldFileOnly != nil && env.HoldFileOnly() {
			report.Notices = append(report.Notices, specEstimateAheadUnderHold(env, hold)...)
		}
		return report
	}
	// A gt install in flight stops every new sling, this tick's slings
	// included, before the tick spends a read on them (gt-2rp64).
	if hold, errLine := env.installPendingStop(); hold != "" || errLine != "" {
		report.Hold = hold
		if errLine != "" {
			report.Errors = append(report.Errors, errLine)
		}
		return report
	}
	env.Reads.setPhase(specPhaseRoster)
	rosterAt := env.Now()
	roster, err := env.Roster()
	report.RosterTook = env.Now().Sub(rosterAt)
	report.RosterCalls = env.Reads.endPhase()
	if err != nil {
		// A roster that cannot be counted is not an empty one: dispatching on
		// it could exceed every cap.
		report.Errors = append(report.Errors, "roster unreadable, not dispatching: "+err.Error())
		return report
	}
	budget := env.Budget
	budget.Seats = append([]specdispatch.Seat(nil), env.Budget.Seats...)
	// Running slings match the roster's seats by bead and by assignee (gt-7vmtta).
	seats := specSlingSeats{Hooked: roster.HookedBeads, Live: roster.LiveSeatNames, Assignee: specSlingAssignees(env.Show)}
	budget.SetLive(specLiveWithInFlight(roster.Live, seats, env.InFlight))
	// The in-flight term is named apart from the roster in the picture, so a
	// count above a cap reads as a double count rather than an admission past
	// it (gt-la4r78). SetLive has set Live, which the term is part of. It names
	// only the slings SetLive added: a sling whose bead a roster seat hooks is
	// that seat, already among the live sessions, not a second seat in flight
	// (gt-75fma5).
	budget.SetInFlight(specInFlightByAgent(specInFlightAdded(env.InFlight, seats)))
	budget.SetDeadHooked(roster.DeadHooked, roster.DeadHookedClasses)
	budget.SetDraining(roster.Draining)
	// The seats the picture names: the roster's, the draining ones SetDraining
	// added and the running slings SetLive added, so a count above its cap has
	// one list entry per seat counted (gt-5y87fp).
	budget.SetHeld(specHeldSeats(roster, seats, env.InFlight))
	budget.NewestSpawn = specNewestSpawn(roster.Newest, env.InFlight)
	// The picture reads each seat's window at the tick's clock; the budget was
	// built a moment before, and its construction time is no longer the one the
	// report speaks for (gt-t8new).
	budget.Now = env.Now()
	report.Roster = specRosterPicture(budget.Picture(), roster.Reconcile)
	report.ProbedWorktrees = &roster.ProbedWorktrees
	if len(roster.Unrecorded) > 0 {
		sort.Strings(roster.Unrecorded)
		report.Notices = append(report.Notices, fmt.Sprintf(
			"roster: %d polecat(s) record no agent and count under %q, on no seat: %s",
			len(roster.Unrecorded), config.UnknownSeatAgent, strings.Join(roster.Unrecorded, ", ")))
	}

	env.Reads.setPhase(specPhaseBoard)
	boardAt := env.Now()
	read := env.Candidates()
	report.BoardTook = env.Now().Sub(boardAt)
	report.BoardCalls = env.Reads.endPhase()
	report.Errors = append(report.Errors, read.Errors...)
	report.Candidates = len(read.Candidates)
	report.LabeledFailed = read.LabeledFailed
	report.Notices = append(report.Notices, read.Retried...)
	report.Notices = append(report.Notices, read.Notices...)
	if n := specRespawnHeldNotice(read.RespawnHeld); n != "" {
		report.Notices = append(report.Notices, n)
	}
	// The read's own skips are the board-carried refusals: the tick and the
	// dry run print them beside the ones the tick finds itself (gt-k1g3e).
	report.Skipped = append(report.Skipped, read.Skipped...)
	// A bead the split route holds never reaches the candidate loop — the ready
	// query filters its label — so it is reported here, with the route's own
	// reason: the ledger entry is what the dashboard's ready row reads to say
	// why no seat takes it (gt-4yq0js).
	for _, c := range read.SplitHeld {
		// A dry run drops nothing, so a stale label's bead is still on the
		// held list here; the run says the label is stale rather than reading
		// it as the hold a writing tick would have dropped (gt-71y4v3).
		if env.DryRun && specSplitLabelStale(c.Spec.Labels, env.StoryPointSplitOver) {
			report.Notices = append(report.Notices, specSplitStaleLine(c.Spec.ID, c.Spec.Labels, env.StoryPointSplitOver)+"; a dry run removes nothing")
			continue
		}
		report.Skipped = append(report.Skipped, specDispatchEntry{Bead: c.Spec.ID, Rig: c.Rig, Line: specSplitHeldLine(c.Spec.ID, c.Spec.Labels, env.StoryPointSplitOver)})
	}
	// The tick slings at most perTick candidates. The config ceiling wins when
	// set; otherwise the bound is the free seats the roster shows, so a tick
	// fills the pool instead of three seats of nine (2026-10-21: max_per_tick
	// 3 bound 10 of 32 daytime ticks while seats turned over every 7 minutes).
	perTick := env.PerTick
	if perTick <= 0 {
		perTick = budget.FreeSeats()
	}
	var pending []specPendingSling
	// One notice per rig per tick: the revert record is the rig's, not a
	// candidate's, so a rig with several red-main beads still logs it once
	// (gt-wgyca).
	staleNoted := map[string]bool{}
	// One notice per unread peer per tick: several candidates can name the
	// same test file, and the peer's claim is what is unknown, not any one
	// candidate's (gt-dnp9c).
	unreadNoted := map[string]bool{}
	// The overrun box reads a rig's review threshold, once per rig, and its
	// failure is reported once rather than once per candidate (gt-b9j3o.4).
	thresholds := specOMThresholds{env: env, reads: map[string]specOMThresholdRead{}}
	thresholdNoted := map[string]bool{}
	inFlight := map[string]bool{}
	for _, f := range env.InFlight {
		inFlight[f.Bead] = true
	}
	// The beads this tick decides to sling, which the target-claim rule reads
	// as the ones about to be in flight. A board-carried peer the tick never
	// slates — the shape gate holds it, it needs planning, it rests out its
	// startup backoff — never gets a seat, so it must not hold the file it
	// names either (gt-n6jbw). A slated peer the sling then refuses still holds
	// its file for the rest of this tick: the claim is decided as the board is
	// walked, before the sling runs, and one tick's hold is accepted over
	// walking the board again.
	slated := make(map[string]bool)
	// The shaped candidates this tick read, in board order, for the
	// estimate-ahead pass after the slings (gt-hzb051).
	var shapedAhead []string
	// aheadRows are the candidates the estimate-ahead pass may read, by id, so a
	// bead it finds current is remembered at its own board row (gt-ldwxio).
	aheadRows := map[string]specCandidate{}

	env.Reads.setPhase(specPhaseCandidates)
	candidatesAt := env.Now()
	candidateSteps := &specCandidateSteps{now: env.Now}
	// One landing gate per tick: a held rig costs one read (gt-e08761).
	landing := newSpecLandingGate(env.LandingHold)
	for _, c := range read.Candidates {
		id := c.Spec.ID
		// A sling of an earlier tick is still running for this bead: it may not
		// have hooked it yet, so the board still shows it ready (gt-5h70s).
		if inFlight[id] {
			continue
		}
		// The spec is the board row the candidate was drawn from, so the loop
		// spends no read per candidate (gt-bqj8q). The last-moment re-read
		// before the sling is what catches a bead that changed since the board.
		full := c.Spec
		// The shape and label verdicts of a candidate whose board row has not
		// moved are the ones the last tick reached, so it is decided from the
		// record and its design is not read again (specBoardDetails). A refused
		// candidate is not read at all, and its skip is all the tick knows
		// (gt-km9jt).
		remembered, served := env.Verdicts.lookUp(c)
		eligible, why := specdispatch.Eligible(full, env.MaxPriority)
		if served {
			eligible, why = remembered.Eligible, remembered.Skip
		}
		if !eligible {
			if !served {
				env.Verdicts.record(c, specCandidateVerdict{Skip: why})
			}
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s (%s)", id, specdispatch.SkipNotEligible, why)})
			continue
		}
		// The wait is read after the remembered verdict and never recorded in
		// env.Verdicts: it changes with time (gt-acp9ho).
		if line := specTraceWaitLine(id, full, env); line != "" {
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: line})
			continue
		}
		// A held rig is skipped before any read or write of its beads, and
		// before the admission check and the per-tick limit below: the hold,
		// not a blocker or the tick's seat count, is what stops these beads, so
		// their skip line names the hold rather than a reason that would hide it
		// (gt-vty1v).
		if hold := env.RigHold(c.Rig); hold != "" {
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s %s", id, specdispatch.SkipRigHold, hold)})
			continue
		}
		// A rig whose landing queue is full is skipped before the per-tick
		// limit below, so its candidates do not spend the slots the other
		// rigs' candidates want; nothing is written (gt-e08761). An unreadable
		// queue holds nothing and reports one notice per rig (specLandingGate).
		reason, notice := landing.hold(c.Rig, full.Labels)
		if notice != "" {
			report.Notices = append(report.Notices, notice)
		}
		if reason != "" {
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s %s", id, specdispatch.SkipLandingQueue, reason)})
			continue
		}
		// A live sandbox record whose branch still names this bead is a seat
		// already on it, so a second sling would put two seats on one bead
		// (gt-712i5k). Nothing is written: the records are this tick's roster
		// read, so the bead is a candidate again once the record is gone.
		if why, held := specdispatch.LiveSeatHold(id, roster.SandboxRecords); held {
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s%s", id, specdispatch.SkipLiveSeat, why)})
			continue
		}
		// Blocked-work admission (gt-e3hl2, gt-ndad8): a bead one of whose
		// blocking edges is still unresolved is work something else has to
		// finish first, so a seat spent on it is a seat spent twice. The ready
		// board is not that check — bd's ready query reads a deferred blocker as
		// resolved, and this dispatcher does not, so a bead the board lists can
		// still be blocked (gt-ndad8) — and the board is a snapshot of a tick
		// that can run for minutes (gt-ewrtm). The edges are the board's detail
		// read (specBoardDetails), so the loop spends no read here, and a
		// candidate whose edges could not be read never reached it. A refusal is
		// a skip, not a failure: the bead stays ready and the next tick asks
		// again once the blocker closes.
		//
		// The edges are this tick's own read (specBoardDetails), never remembered.
		blockers := c.Blockers
		if why := specBlocked(sling.Admit(blockers)); why != "" {
			// Not remembered: the bead stays ready and the next tick reads its
			// edges again.
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s", id, why)})
			continue
		}
		// A bead may declare the formula that runs it. A declaration the tick
		// cannot read, or a formula the rig does not have, is a skip with its
		// reason: the bead stays ready and is never slung with the wrong
		// formula (gt-j5cr2).
		run, err := specdispatch.FormulaRunOf(full)
		if err != nil {
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s", id, err)})
			continue
		}
		if run.Declared() {
			if err := env.FormulaExists(c.Rig, run.Formula); err != nil {
				report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s: %s", id, specdispatch.SkipUnknownFormula, run.Formula)})
				continue
			}
		}
		c.Run = run
		// A red-main bead is the fix forward for a breakage the owner is
		// already undoing; a seat spent on it races the revert over the same
		// package (gt-zkdwt). The hold lifts as soon as the revert lands, is
		// rejected, or turns out never to have been filed.
		rv, staleWhy := specdispatch.ResolveRevert(env.RevertInFlight(c.Rig), env.Now())
		if staleWhy != "" && !staleNoted[c.Rig] {
			// The record is ignored, so say so once: a silent ignore hides a
			// crashed revert behind a held bead (gt-wgyca).
			staleNoted[c.Rig] = true
			report.Notices = append(report.Notices, fmt.Sprintf("%s: ignoring stale revert: %s", c.Rig, staleWhy))
		}
		if why := specdispatch.RedMainHold(full, rv); why != "" {
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s%s", id, specdispatch.SkipHeld, why)})
			continue
		}
		// The verdict is read under every gate: the gate decides what a refusal
		// does to the candidate, and the overrun box asks the lint the same
		// question a dispatcher does — is this bead shaped — with no gate at all
		// (gt-b9j3o.4). The target branch's files are the candidate's rig's: a
		// bead whose Constraints name a file the branch never got is work on a
		// base that is not there (gt-7t1im).
		var verdict specdispatch.LintVerdict
		if served {
			verdict = remembered.Shape
		} else {
			full.Target = env.target(c.Rig)
			// The other-rig check reads the bead's own rig and the town's list
			// (gt-qotsst): a bead naming another rig's path is held here.
			full.Rig = c.Rig
			full.TownRigs = env.TownRigs
			// A Files path an open blocker creates passes the path check
			// (gt-hgt9j.12). A blocker the walk could not read leaves the
			// check unanswered, so the bead is held for a later tick with the
			// error on its line, and no verdict is recorded: the read failure
			// is the tick's, not the bead's shape.
			walked, err := env.withBlockerCreates(full)
			if err != nil {
				report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %v", id, err)})
				continue
			}
			full = walked
			// The lint's target-tree path checks are the phase's own cost
			// outside bd, so they are timed by step (gt-dld6qn).
			candidateSteps.time("lint", func() { verdict = env.lint(full) })
			env.Verdicts.record(c, specCandidateVerdict{Eligible: true, Shaped: true, Shape: verdict})
		}
		// A clean verdict is the only shape the estimate-ahead pass reads: the
		// lint did not clear the others, and a candidate held before this line
		// never reached it (gt-hzb051).
		if verdict.Clean() && !(served && remembered.EstimateCurrent) {
			shapedAhead = append(shapedAhead, id)
			aheadRows[id] = c
		}
		// An sp-minutes label the gate cannot read leaves it unrun. The sling
		// decision does not change — an unknown size is never refused — but a
		// check that did not run must not pass in silence, so the tick says so
		// once for the bead, naming it, its labels and the warning (gt-mtzx6s).
		if w := specdispatch.StoryPointsSizeGateWarning(full, env.StoryPointLintOver); w != "" {
			report.Notices = append(report.Notices, fmt.Sprintf("%s: labels [%s]: %s", id, strings.Join(full.Labels, " "), w))
		}
		shapeNote := ""
		if env.ShapeGate != specdispatch.ShapeGateOff {
			switch {
			case verdict.Clean():
				// A refuse tick labels a bead needs-shape, and reshaping it leaves
				// that label behind: the tick that finds it clean takes it off, so
				// the reshape queue lists only beads still to reshape (gt-5oyjvn).
				// A dry run, a waived bead and the other gates leave it alone.
				if env.ShapeGate == specdispatch.ShapeGateRefuse && !env.DryRun && env.RemoveLabel != nil &&
					full.HasLabel(specShapeLabel) && !full.HasLabel(specdispatch.ShapeWaivedLabel) {
					if err := env.RemoveLabel(id, specShapeLabel); err != nil {
						report.Errors = append(report.Errors, fmt.Sprintf("%s: unlabel: %v", id, err))
					}
				}
			case full.HasLabel(specdispatch.ShapeWaivedLabel):
				// The operator waived this bead's shape lint (gt-f8ppx): it
				// dispatches under any gate, with the verdict left on it as the
				// one comment, in seat-refill's own note text (gt-cq5gb).
				shapeNote = verdict.ShapeNote()
			case env.ShapeGate == specdispatch.ShapeGateWarn:
				// The default gate holds a bead the lint refuses, and one that
				// needs planning, rather than slinging it (gt-f8ppx, gt-tod3q):
				// a flash polecat handed work the bead does not pin down wanders
				// off it, and a spec one worker cannot take in one MR is the
				// planner's, not a seat's. A refused bead gets the one SHAPE
				// note — written here, not on the dispatch path below, because a
				// held bead never reaches that path — and stays unlabeled in
				// warn, for the operator to shape or waive. A planning bead is
				// labeled needs-planning and commented by specPlanHold, the same
				// as under refuse.
				if verdict.Route == specdispatch.RoutePlanning {
					specPlanHold(&report, env, c, full, verdict)
					continue
				}
				if reason := verdict.UnshapedReason(); reason != "" {
					report.Skipped = append(report.Skipped, specUnshapedEntry(id, c.Rig, reason, full, env.Now()))
					if !env.DryRun {
						if note := verdict.ShapeNote(); note != "" {
							if err := env.Annotate(id, note, note); err != nil {
								report.Errors = append(report.Errors, fmt.Sprintf("%s: annotate: %v", id, err))
							}
						}
					}
					continue
				}
				shapeNote = verdict.ShapeNote()
			default:
				line := verdict.Line(id)
				switch verdict.Route {
				case specdispatch.RouteRefuse:
					report.Refused = append(report.Refused, specDispatchEntry{Bead: id, Rig: c.Rig, Line: line})
					if !env.DryRun {
						// The label is the overseer's queue of beads to reshape,
						// and a labeled bead stays a candidate: reshaping it is
						// what puts it back within the seat's reach.
						if !full.HasLabel(specShapeLabel) {
							if err := env.AddLabel(id, specShapeLabel); err != nil {
								report.Errors = append(report.Errors, fmt.Sprintf("%s: label: %v", id, err))
							}
						}
						if note := verdict.ShapeNote(); note != "" {
							if err := env.Annotate(id, note, note); err != nil {
								report.Errors = append(report.Errors, fmt.Sprintf("%s: annotate: %v", id, err))
							}
						}
					}
					continue
				case specdispatch.RoutePlanning:
					specPlanHold(&report, env, c, full, verdict)
					continue
				}
			}
		}

		// A tick with no free seat slings nothing, so the per-tick limit is
		// checked before the children read and a candidate it holds back leaves
		// its children unread (gt-myexrt).
		if len(pending)+len(report.Dispatched) >= perTick {
			limit := fmt.Sprintf("%s %d reached", specdispatch.SkipPerTickLimit, perTick)
			if perTick == 0 {
				limit = specdispatch.SkipNoSeat + " no free seat this tick"
			}
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s", id, limit)})
			continue
		}
		// With no free seat left, ChooseSeat refuses every candidate and its
		// reason does not depend on the candidate's children, so the refusal
		// comes before the children read. The per-tick limit above cannot do
		// this when the town sets a max_per_tick ceiling, because the ceiling
		// stays positive whatever the seats are: a full pool then read every
		// candidate's children before ChooseSeat refused it, 47 to 61 s a tick
		// (gt-n3l0sm).
		budget.Now = env.Now()
		if budget.FreeSeats() == 0 {
			if seat := specdispatch.ChooseSeat(budget, full); seat.Skip {
				report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s %s", id, specdispatch.SkipNoSeat, seat.Reason)})
				continue
			}
		}
		// A bead whose children are open is a container, not a unit of work:
		// its scope is already sliced into children a seat will take, so
		// spending one on the parent duplicates them (gt-gektq). An unreadable
		// child set is not an empty one — the bead might be a container — so it
		// is left for the next tick rather than slung.
		// The ready board's dependent_count cannot answer this. bd counts only
		// incoming blocks edges there, while the parent-child edge is a
		// separate type, so the count is zero for a parent whose only children
		// are parent-child ones (gt-603wu). The children view is the predicate,
		// as it is on the peer path, and it is read every tick: the memory
		// keeps no children (specCandidateChildren). A refused candidate never
		// reaches this line, since the eligibility check above skips it, so its
		// children are left unread on purpose.
		children, err := env.Children(id)
		if err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("%s: cannot read children: %v", id, err))
			continue
		}
		full.Children = children
		if why := specdispatch.OpenChildHold(full); why != "" {
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s%s", id, specdispatch.SkipHeld, why)})
			continue
		}
		// A bead whose last sling failed at session start rests out its backoff
		// before an automatic dispatcher tries it again (gt-811f6). The failed
		// sling leaves the bead open and unassigned, so without this the next
		// tick re-slings it into the same failure and spends one of its respawn
		// attempts each time. An operator's own `gt sling` is the retry the
		// backoff leaves room for and does not come through here.
		if env.StartupBackoff != nil {
			if why := env.StartupBackoff(id); why != "" {
				report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s %s", id, specdispatch.SkipStartupBackoff, why)})
				continue
			}
		}
		// A target another bead already claims: two beads that name one test
		// file are two seats on one line of it, and the losing branch conflicts
		// at rebase against the winner (gt-n6jbw). A claim set that cannot be
		// read holds the candidate rather than dispatching onto what it never
		// checked: only a positive answer that nothing claims the target
		// dispatches.
		// A candidate that names no test file claims nothing, so the other
		// beads' targets are not read for it and a failed read holds it not.
		if claim := specCandidateClaim(full); specdispatch.NamesTestFile(claim) {
			peers, err := env.claims(id)
			if err != nil {
				report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %scannot read the other beads' targets: %s", id, specdispatch.SkipHeld, firstErrLine(err))})
				continue
			}
			// An unread peer that would otherwise hold names no path the rule
			// can compare, so it holds nothing; say so rather than letting an
			// unknown claim look like an idle seat (gt-dnp9c).
			for _, peer := range specdispatch.UnreadClaimPeers(claim, peers, slated) {
				if unreadNoted[peer] {
					continue
				}
				unreadNoted[peer] = true
				report.Notices = append(report.Notices, fmt.Sprintf(
					"peer %s is in flight or slated ahead in dispatch order with a claim that could not be read; it holds no target, so a same-file conflict resolves at the merge", peer))
			}
			if why, held := specdispatch.TargetClaimHold(claim, peers, slated, env.Now()); held {
				report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s%s", id, specdispatch.SkipHeld, why)})
				continue
			}
		}
		// Re-read the clock at the choice, per candidate: the board read and the
		// holds above can carry the tick past a seat's window boundary, and the
		// snapshot taken when the budget was built is not the clock the choice
		// runs on (gt-t8new).
		budget.Now = env.Now()
		seat := specdispatch.ChooseSeat(budget, full)
		if seat.Skip {
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: fmt.Sprintf("%s: %s %s", id, specdispatch.SkipNoSeat, seat.Reason)})
			continue
		}
		// A bead readied again after its holder died carries the branch its
		// work survives on (patrol_scan's resume_branch note). Continuing that
		// branch keeps the work; a fresh sling would start a second polecat
		// from main over it (gt-gzhin.2). A size-ok rework takes its branch
		// from its last rejection block when no resume_branch note names one:
		// the rejected attempt's work is built on that branch, so a fresh sling
		// from main would redo it. A size-ok rework with no kept branch on origin
		// is held for splitting instead (gt-df6pa4); one without size-ok that has
		// lost its branch is slung fresh (gt-3wrd9x). A rework resumes the
		// branch of its newest attempt: a rejection block written after the
		// resume_branch note outranks that older note, so the next attempt
		// builds on the refused head instead of starting over (gt-pl1ne9).
		rework := full.HasLabel(land.LabelRework)
		sizeOkRework := rework && full.HasLabel(specdispatch.SizeOkLabel)
		recorded := patrolscan.ResumeBranchFromNotes(full.Notes)
		if rework {
			if rejection, ok := land.ParseRejectionNote(full.Notes); ok && rejection.Branch != "" &&
				land.LastRejectionOffset(full.Notes) > strings.LastIndex(full.Notes, patrolscan.ResumeBranchKey) {
				recorded = rejection.Branch
			}
		}
		resume, gone := "", ""
		if recorded != "" {
			exists, err := env.BranchOnOrigin(c.Rig, recorded)
			if err != nil {
				// Unknown is not gone: a failed probe must not hand preserved
				// work to a polecat starting from main.
				report.Errors = append(report.Errors, fmt.Sprintf("%s: cannot check resume branch %s: %v", id, recorded, err))
				continue
			}
			if !exists && sizeOkRework {
				line := fmt.Sprintf("%s: %ssize-ok rework has no kept branch on origin (branch %s is gone); it must be split", id, specdispatch.SkipSplitOver, recorded)
				report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: line})
				continue
			}
			if exists {
				resume = recorded
			} else {
				gone = recorded
			}
		} else if sizeOkRework {
			line := fmt.Sprintf("%s: %ssize-ok rework has no kept branch named; it must be split", id, specdispatch.SkipSplitOver)
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Line: line})
			continue
		}
		// The overrun-stop flag, decided on the seat the tick just chose
		// (gt-b9j3o.4): a bead in the box is slung as it would be, and the note
		// travels with the sling rather than being written here — a note that
		// says the bead was dispatched must not be written before the sling
		// that dispatches it. A threshold that cannot be read is reported once
		// for its rig and flags nothing: an unknown threshold is not a match.
		overrunNote := ""
		verdictOverrun, err := specdispatch.InOverrunBox(specdispatch.OverrunFacts{
			Type: full.Type, Priority: full.Priority, Shaped: verdict.Clean(), Labels: len(full.Labels),
			Model:     models.ModelFamily(seat.Agent),
			Threshold: func() (float64, error) { return thresholds.get(c.Rig) },
		})
		switch {
		case err != nil:
			if !thresholdNoted[c.Rig] {
				thresholdNoted[c.Rig] = true
				report.Errors = append(report.Errors, fmt.Sprintf("%s: cannot read the overrun box's review threshold: %v", c.Rig, err))
			}
		case verdictOverrun.Match:
			overrunNote = specdispatch.OverrunNote(models.ModelFamily(seat.Agent), verdictOverrun.Threshold)
		}
		// The warn-mode verdict goes on the bead beside its sling, once per
		// distinct verdict (seat-refill's shape_note).
		if shapeNote != "" && !env.DryRun {
			if err := env.Annotate(id, shapeNote, shapeNote); err != nil {
				report.Errors = append(report.Errors, fmt.Sprintf("%s: annotate: %v", id, err))
			}
		}
		entry := specDispatchEntry{Bead: id, Rig: c.Rig, Agent: seat.Agent}
		if env.DryRun {
			// A dry run asks the live tick's last-moment question of the same
			// read, so a contention wait is reported as held and not as
			// would-sling; a failed read holds too (gt-qjlu07).
			latest, err := env.showFresh(id)
			if err != nil {
				report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Agent: seat.Agent, Line: fmt.Sprintf("%s: %s: re-read failed: %s", id, specStaleReason, firstErrLine(err))})
				continue
			}
			if line := specContentionSkipLine(id, latest, env.Now()); line != "" {
				report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Agent: seat.Agent, Line: line})
				continue
			}
			entry.Line = fmt.Sprintf("%s: would sling to %s on %s (%s)", id, c.Rig, seat.Agent, seat.Reason)
			entry.Line += specFormulaNote(c.Run) + specResumeNote(resume, gone)
			if shapeNote != "" {
				entry.Line += "; " + shapeNote
			}
			if overrunNote != "" {
				entry.Line += "; " + overrunNote
			}
			// The candidate was ranked at the better of its own priority and
			// the priority it inherits as a blocker (gt-bqdwtb), so the line
			// says where that rank came from (gt-e1rbft).
			entry.Line += specInheritedNote(c.Spec.ID, c.Spec.Priority, read.Inherited)
			report.Dispatched = append(report.Dispatched, entry)
			slated[id] = true
			budget.Bump(seat.Agent, budget.Now)
			continue
		}

		// Everything the tick knows about this bead is a read from before the
		// seat was chosen, and a submission can land in that window (gt-ue13q,
		// gt-01gix). Re-read at the last moment and put the fresh bead through
		// the same predicate the board drew with — the label, the READY TO LAND
		// block through SubmittedForLanding, and an assignee all hold there. A
		// read that fails holds too: unknown is not eligible.
		latest, err := env.showFresh(id)
		if err != nil {
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Agent: seat.Agent, Line: fmt.Sprintf("%s: %s: re-read failed: %s", id, specStaleReason, firstErrLine(err))})
			continue
		}
		if ok, why := specdispatch.Eligible(latest, env.MaxPriority); !ok {
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Agent: seat.Agent, Line: fmt.Sprintf("%s: %s: %s", id, specStaleReason, why)})
			continue
		}
		// A label that landed after the board read holds the bead (gt-acp9ho).
		if line := specTraceWaitLine(id, latest, env); line != "" {
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Agent: seat.Agent, Line: line})
			continue
		}
		// A bead whose lost bond scheduled a retry that is still ahead waits that
		// retry out before it takes a seat (gt-6kg6xb). The schedule is read from
		// the fresh bead, so a loss written after the candidate read holds too. A
		// schedule that cannot be read has no retry time set and does not hold:
		// the later beads bound it.
		if line := specContentionSkipLine(id, latest, env.Now()); line != "" {
			report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Agent: seat.Agent, Line: line})
			continue
		}
		// The story-point step (gt-5d9k2f.14, gt-5d9k2f.18) runs on a bead the
		// tick has decided to sling, after its last-moment re-read and before
		// the sling. The shadow setting only observes; the split route reads the
		// same estimate and holds a bead over its trigger. A failed or
		// timed-out estimate is one logged line, and the bead is slung as it
		// would be without the setting. Its cost is the candidates phase's own,
		// so it is timed by step whether it slings or holds (gt-wga76n).
		if env.StoryPointShadow || env.StoryPointSplitOver > 0 {
			var step specStoryPointStepResult
			candidateSteps.time("estimate", func() { step = specStoryPointStep(env, id, latest) })
			report.Notices = append(report.Notices, step.Notices...)
			report.Errors = append(report.Errors, step.Errors...)
			if step.Hold != "" {
				report.Skipped = append(report.Skipped, specDispatchEntry{Bead: id, Rig: c.Rig, Agent: seat.Agent, Line: step.Hold})
				continue
			}
		}
		// Collected now, slung below: the seat is taken on the budget at once
		// so the next candidate's choice sees it, and the slings of one tick
		// run together instead of one after another (the sling, not the
		// reads, was the tick: 45-70 s each in series, 2026-10-21).
		c.order = len(pending)
		pending = append(pending, specPendingSling{c: c, id: id, seat: seat, resume: resume, gone: gone, shapeNote: shapeNote, overrunNote: overrunNote,
			lockTimeouts: specdispatch.LockTimeoutAttempts(latest.Metadata), contention: specContentionOf(latest.Metadata),
			inheritedNote: specInheritedNote(c.Spec.ID, c.Spec.Priority, read.Inherited), entry: entry})
		slated[id] = true
		budget.Bump(seat.Agent, budget.Now)
	}
	report.CandidatesTook = env.Now().Sub(candidatesAt)
	report.CandidatesSteps = candidateSteps.all()
	report.CandidatesCalls = env.Reads.endPhase()
	slingAt := env.Now()
	if env.Background {
		specHandOffPendingSlings(env, pending, &report)
	} else {
		specRunPendingSlings(env, pending, &report, &budget)
	}
	report.SlingTook = env.Now().Sub(slingAt)
	// The estimate-ahead pass runs after the slings, so no estimate it makes
	// can delay or change a decision the tick already took (gt-hzb051).
	env.EstimateAheadCurrent = func(id string) {
		if c, ok := aheadRows[id]; ok {
			env.Verdicts.markEstimateCurrent(c)
		}
	}
	report.Notices = append(report.Notices, specEstimateAheadPass(env, shapedAhead, slated)...)
	return report
}

// The classes the verdict ledger records a bead under (gt-8thox): the tick
// list the bead landed in. They are declared here, not in specdispatch, so the
// package that decides which list a bead goes in is the one that names it.
const (
	specVerdictSkipped  = "skipped"
	specVerdictRefused  = "refused"
	specVerdictPlanning = "planning"
	specVerdictFailed   = "failed"
	specVerdictDeferred = "deferred"
)

// specTickVerdicts folds a finished tick's decisions into ledger entries: one
// per bead the tick did not sling, carrying its class and the line it was
// reported under as the reason. The precedence is the order of the lists
// below: a bead in two of them takes the class and reason of the later one, so
// a bead the tick both skipped and deferred is recorded as deferred (gt-8thox).
// The fold is deterministic — each list keeps the report's order, and a bead
// that appears twice keeps the slot of its first appearance — but the ledger
// keys by bead, so nothing downstream depends on that order.
func specTickVerdicts(report specDispatchReport) []specdispatch.Entry {
	lists := []struct {
		class   string
		entries []specDispatchEntry
	}{
		{specVerdictSkipped, report.Skipped},
		{specVerdictRefused, report.Refused},
		{specVerdictPlanning, report.Planning},
		{specVerdictFailed, report.Failed},
		{specVerdictDeferred, report.Deferred},
	}
	var out []specdispatch.Entry
	at := map[string]int{}
	for _, l := range lists {
		for _, e := range l.entries {
			entry := specdispatch.Entry{Bead: e.Bead, Rig: e.Rig, Class: l.class, Reason: e.Line}
			if i, ok := at[e.Bead]; ok {
				out[i] = entry
				continue
			}
			at[e.Bead] = len(out)
			out = append(out, entry)
		}
	}
	return out
}

// specRecordTickVerdicts records the tick's verdicts in its town's ledger
// (gt-8thox). A tick with no town to record to, and a dry run, record nothing:
// the dry run decides without acting, so its reasons would overwrite the real
// tick's.
func specRecordTickVerdicts(env specDispatchEnv, report specDispatchReport) {
	if env.TownRoot == "" || env.DryRun {
		return
	}
	warn := env.LedgerWarn
	if warn == nil {
		warn = os.Stderr
	}
	specRecordVerdictsTo(warn, env.TownRoot, env.Now(), specTickVerdicts(report), env.ledgerFile())
}

// specVerdictLedgerLockPath is the flock that serializes the ticks writing one
// town's ledger. It sits beside the ledger rather than on it, because the
// ledger's own file is replaced by a rename, which would carry a lock taken on
// it away with the old file.
func specVerdictLedgerLockPath(path string) string { return path + ".flock" }

// specLockVerdictLedger tries the lock that makes one town's load-fold-save a
// single step, and does not wait for it: a holder that is stuck would hold up
// every later tick. Two ticks — the daemon's and an operator's `gt spec
// dispatch` — that each loaded before either saved would both fold onto the
// same file and the second save would drop the first's sighting, losing a tick
// of every verdict it held (gt-tcsnr). The second result is false when another
// tick holds the lock.
func specLockVerdictLedger(path string) (func(), bool, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, fmt.Errorf("creating the ledger directory: %w", err)
	}
	return lock.FlockTryAcquire(specVerdictLedgerLockPath(path))
}

// specRecordVerdictsTo folds one tick's entries into the verdict ledger at
// townRoot and saves it, all under the ledger's lock. A ledger it cannot read
// or write is one warning line on warn and nothing more: the ledger reports on
// the tick, and a tick that decided and slung correctly is not failed by the
// file it could not write. A ledger it could not read is left as it is rather
// than recorded onto empty, because that would reset the first-seen time of
// every verdict it holds (gt-8thox). A ledger that does not parse is the
// exception: it can never be read again, so the tick replaces it and says so,
// where leaving it would warn on every tick and heal nothing (gt-tcsnr). The
// tick moves those bytes aside first, to a sibling named for the tick's time,
// and says where they are: a replaced ledger never loses what it could not
// read. If the bytes cannot be moved aside, the ledger is not replaced.
//
// A tick that finds another tick holding the ledger records nothing and says
// so: it neither waits for that tick nor saves onto the file it is replacing.
func specRecordVerdictsTo(warn io.Writer, townRoot string, at time.Time, entries []specdispatch.Entry, file specLedgerFile) {
	path := specdispatch.LedgerPath(townRoot)
	unlock, held, err := specLockVerdictLedger(path)
	if err != nil {
		fmt.Fprintf(warn, "spec dispatch: verdict ledger not recorded: %v\n", err)
		return
	}
	if !held {
		fmt.Fprintf(warn, "spec dispatch: verdict ledger not recorded: another tick is saving it\n")
		return
	}
	defer unlock()
	ledger, err := file.Load(path)
	var corrupt *specdispatch.CorruptLedgerError
	if err != nil && !errors.As(err, &corrupt) {
		fmt.Fprintf(warn, "spec dispatch: verdict ledger not recorded: %v\n", err)
		return
	}
	var kept string
	if corrupt != nil {
		kept = path + ".corrupt-" + at.UTC().Format("20060102T150405Z")
		if err := os.Rename(path, kept); err != nil {
			fmt.Fprintf(warn, "spec dispatch: verdict ledger not recorded: keeping the unparsable ledger: %v\n", err)
			return
		}
	}
	ledger.Record(at, entries)
	if err := file.Save(path, ledger); err != nil {
		fmt.Fprintf(warn, "spec dispatch: verdict ledger not recorded: %v\n", err)
		return
	}
	if corrupt != nil {
		fmt.Fprintf(warn, "spec dispatch: verdict ledger replaced: %v; the unparsable bytes are kept at %s\n", corrupt, kept)
	}
}

// specOMThresholdRead is one rig's review-threshold read: the value, or the
// error it failed with. A failed read keeps its error rather than reading as 0,
// so the box treats it as unknown and the tick logs it (gt-b9j3o.4).
type specOMThresholdRead struct {
	value float64
	err   error
}

// specOMThresholds is a tick's memo of each rig's review threshold. The overrun
// box asks it lazily and per candidate; the file it reads does not change
// inside a tick, so the read happens once per rig.
type specOMThresholds struct {
	env   specDispatchEnv
	reads map[string]specOMThresholdRead
}

// get answers rig's review threshold, reading it on the first ask.
func (t *specOMThresholds) get(rig string) (float64, error) {
	r, ok := t.reads[rig]
	if !ok {
		r.value, r.err = t.env.overrunThreshold(rig)
		t.reads[rig] = r
	}
	return r.value, r.err
}

// specPendingSling is a candidate the tick has decided to sling: its seat is
// chosen and counted on the budget; the last-moment re-read and the sling
// itself are still to run.
type specPendingSling struct {
	c         specCandidate
	id        string
	seat      specdispatch.SeatChoice
	resume    string
	gone      string
	shapeNote string
	// overrunNote is the overrun-stop flag the sling writes on its bead once it
	// has dispatched it; empty for a bead outside the box (gt-b9j3o.4).
	overrunNote string
	// lockTimeouts is the consecutive assignee-lock-timeout count the bead
	// carried when this sling was planned (the tick's last-moment re-read, or
	// the job for a background sling): a timeout this sling hits is one more,
	// and any other outcome clears it (gt-a4cdcd).
	lockTimeouts int
	// contention is the schedule the bead carried when this sling was planned,
	// nil when it carried none: a loss this sling hits is one more attempt on
	// that schedule (gt-kmkpao).
	contention *specdispatch.ContentionState
	// inheritedNote is the dry run's inheritance note, "" when the candidate
	// inherits nothing better (gt-y0qnqh).
	inheritedNote string
	entry         specDispatchEntry
}

// specSlingOutcome is what one sling produced, applied to the report in
// candidate order after every sling of the tick has returned. The writes a
// sling owes the bead (its labels and notes) are collected here and
// made on the tick's goroutine, so the report and the bead writes keep the
// candidate order and the env's writers are never called concurrently.
type specSlingOutcome struct {
	kind  specSlingKind
	entry specDispatchEntry
	// labels are added to the bead, in order. A spent contention carries two:
	// the failed label and the contention one (gt-nnq9a2).
	labels []string
	notes  [][2]string // Annotate key, text pairs
	// recordLockTimeout is the consecutive assignee-lock-timeout count to
	// write on the bead, 0 when this outcome owes none (gt-a4cdcd).
	recordLockTimeout int
	// clearLockTimeout drops the count a bead carries: the bead succeeded on
	// this sling, or this failure or deferral broke the consecutive run.
	clearLockTimeout bool
	// recordContention is the contention schedule to write on the bead, nil
	// when this outcome owes none (gt-kmkpao).
	recordContention *specdispatch.ContentionState
	// clearContention drops the schedule a bead carries: this sling dispatched
	// it, so the contention cleared.
	clearContention bool
	// refused is set when the sling was refused before it spawned, or after it
	// rolled its spawn back: its charged seat is handed back. Any other sling
	// that did not succeed keeps the charge for the tick (gt-pto2f).
	refused bool
	// recountErr is the error line a seat recount left when it could not read
	// the seats: the tick reports it, and the sling still runs.
	recountErr string
	took       time.Duration
}

type specSlingKind int

const (
	specSlingDispatched specSlingKind = iota
	specSlingSkipped
	specSlingFailed
)

// specRunPendingSlings runs the tick's slings concurrently, one goroutine per
// pending candidate, and applies their outcomes in candidate order. At most
// env.MaxInFlight of them run at once (gt-16pqa): a sling past the cap waits
// for a slot as one frees, and none is dropped. Each is a worktree and a
// session, and the ones started together contend on the polecat pool lock and
// the Dolt writes behind it.
//
// Two slings cannot take one seat: each writes its in-flight claim under the
// pool decision lock before its session exists (gt-t8q5), and the occupancy
// each one reads is the tick's snapshot plus the live sessions and claims of
// the moment (snapshotOccupied).
//
// Each sling recounts its seat just before it starts (specSlingWithRecount), so
// a seat taken since the roster read skips the sling instead of refusing it
// after its setup (gt-cx16fq).
//
// A refused sling gives its charged seat back (gt-9x16z): the tick charged the
// seat when it collected the candidate, and the charge stays in the budget only
// while a sling of this tick may still fill it. A sling that failed in any
// other way keeps its charge until the next tick's snapshot recounts the seats.
func specRunPendingSlings(env specDispatchEnv, pending []specPendingSling, report *specDispatchReport, budget *specdispatch.Budget) {
	if len(pending) == 0 {
		return
	}
	outcomes := make([]specSlingOutcome, len(pending))
	slots := make(chan struct{}, env.inFlightCap())
	var wg sync.WaitGroup
	for i := range pending {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			outcomes[i] = specSlingWithRecount(env, pending[i])
		}(i)
	}
	wg.Wait()
	var slowest time.Duration
	for _, o := range outcomes {
		if o.took > slowest {
			slowest = o.took
		}
		// The recount ran on the sling's goroutine, so the report is written
		// here, in candidate order.
		if o.recountErr != "" {
			report.Errors = append(report.Errors, o.recountErr)
		}
		specApplyOutcome(env, report, o)
		// Only a refusal proves the sling spawned nothing. A failure or an
		// exhausted contention may have hooked the bead or started a session
		// before it returned, so their seat stays charged for this tick (gt-pto2f).
		if o.refused {
			budget.Release(o.entry.Agent)
		}
	}
	report.SlingsRun = len(pending)
	report.SlowestSling = slowest
}

// specApplyOutcome adds one sling's outcome to the report and makes the writes
// the sling owes its bead: its labels, the contention and timeout drops, and
// the notes (specSlingOutcome).
// A failed background sling goes through it too, so it labels its bead as a
// foreground failure does (gt-5h70s).
func specApplyOutcome(env specDispatchEnv, report *specDispatchReport, o specSlingOutcome) {
	switch o.kind {
	case specSlingDispatched:
		report.Dispatched = append(report.Dispatched, o.entry)
	case specSlingSkipped:
		report.Skipped = append(report.Skipped, o.entry)
		// The tick line caps its skipped list, so a deferral can land in the
		// unnamed tail; the daemon logs this list one line per entry, so
		// every deferral's bead and reason stay readable (gt-4wcqd).
		report.Deferred = append(report.Deferred, o.entry)
	case specSlingFailed:
		report.Failed = append(report.Failed, o.entry)
	}
	if o.recordLockTimeout > 0 {
		// A count that cannot be written is no bound at all: the next tick
		// would read 0 and defer the bead forever, so the bead is labeled for
		// a person instead of deferred on a retry nothing remembers (gt-a4cdcd).
		if err := env.recordLockTimeout(o.entry.Bead, o.recordLockTimeout); err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("%s: recording the lock timeout count: %v", o.entry.Bead, err))
			if len(o.labels) == 0 {
				o.labels = []string{specdispatch.DispatchFailedLabel}
			}
		}
	} else if o.clearLockTimeout {
		// A clear that fails costs the next run its fresh count, never the
		// sling's own outcome: the count that stays can only make a later
		// timeout label the bead earlier.
		if err := env.clearLockTimeout(o.entry.Bead); err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("%s: clearing the lock timeout count: %v", o.entry.Bead, err))
		}
	}
	if o.recordContention != nil {
		// A schedule that cannot be written is reported and labels nothing:
		// the bead was deferred anyway, so the loss costs only its record
		// (gt-kmkpao).
		if err := env.recordContention(o.entry.Bead, *o.recordContention); err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("%s: recording the contention retry: %v", o.entry.Bead, err))
		}
	} else if o.clearContention {
		// A clear that fails leaves a stale schedule on the bead: the error is
		// reported, and the sling's own outcome stands (gt-kmkpao).
		if err := env.clearContention(o.entry.Bead); err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("%s: clearing the contention retry: %v", o.entry.Bead, err))
		}
	}
	for _, label := range o.labels {
		if err := env.AddLabel(o.entry.Bead, label); err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("%s: label: %v", o.entry.Bead, err))
		}
	}
	if slices.Contains(o.labels, specdispatch.DispatchFailedLabel) {
		// A failure that is not a kill at the bound spends the retries an
		// earlier kill left on the bead: its label stays for a person, as any
		// other failure's does (gt-vaivp).
		if env.DropTimeoutRetry != nil {
			if err := env.DropTimeoutRetry(o.entry.Bead); err != nil {
				report.Errors = append(report.Errors, fmt.Sprintf("%s: dropping the timeout retry: %v", o.entry.Bead, err))
			}
		}
		// A failure of another kind also ends a contended run: the schedule
		// would otherwise hold the bead past the pause under a reason that is
		// no longer its own (gt-nnq9a2).
		if !slices.Contains(o.labels, specdispatch.ContentionLabel) && env.DropContention != nil {
			if err := env.DropContention(o.entry.Bead); err != nil {
				report.Errors = append(report.Errors, fmt.Sprintf("%s: dropping the contention retry: %v", o.entry.Bead, err))
			}
		}
	}
	for _, n := range o.notes {
		if err := env.Annotate(o.entry.Bead, n[0], n[1]); err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("%s: annotate: %v", o.entry.Bead, err))
		}
	}
}

// specSeatRecount is the room picture a recount reads just before a sling: the
// agent's seat and the town's total, each with its cap. A cap of 0 bounds
// nothing, so an agent with no seat (or a closed one) answers only the town's
// total, and an absent max_total leaves the seat's cap to decide.
type specSeatRecount struct {
	Seat     int
	Cap      int
	Total    int
	MaxTotal int
}

// specSlingWithRecount recounts the room the planned sling will take, then
// starts it. The roster is a snapshot read 15 to 25 s before the slings, so a
// seat or a town total it showed free can be filled by the time the sling
// counts: the sling then spends its setup and is refused at the pool check
// (gt-cx16fq). A recount that finds no room skips the sling before it starts,
// and the skip hands the charged seat back. The town's total is answered first,
// as choosePoolAgent decides it. A recount that cannot read the seats is
// reported and the sling runs as before, since the sling's own pool check still
// counts.
func specSlingWithRecount(env specDispatchEnv, p specPendingSling) specSlingOutcome {
	start := env.Now()
	if env.RecountSeat != nil {
		r, err := env.RecountSeat(p.seat.Agent)
		skip := func(line string) specSlingOutcome {
			entry := p.entry
			entry.Line = line
			return specSlingOutcome{kind: specSlingSkipped, entry: entry, refused: true, took: env.Now().Sub(start)}
		}
		switch {
		case err != nil:
			o := specSlingOne(env, p)
			o.recountErr = fmt.Sprintf("%s: cannot list the seats before the sling (%v); dispatching anyway", p.id, err)
			return o
		case r.MaxTotal > 0 && r.Total >= r.MaxTotal:
			return skip(fmt.Sprintf("%s: no seat (recounted %d/%d across every seat before the sling)", p.id, r.Total, r.MaxTotal))
		case r.Cap > 0 && r.Seat >= r.Cap:
			return skip(fmt.Sprintf("%s: no seat (recounted %d/%d before the sling)", p.id, r.Seat, r.Cap))
		}
	}
	return specSlingOne(env, p)
}

// specSlingOne is one sling with its contention retries; the last-moment
// re-read already passed on the tick goroutine. It calls nothing that writes
// the bead; the outcome says what the tick should write.
func specSlingOne(env specDispatchEnv, p specPendingSling) specSlingOutcome {
	start := env.Now()
	id, c, seat, entry := p.id, p.c, p.seat, p.entry
	// driftNote says the hold check failed (an unreadable marker); it rides on
	// the sling's line, whatever the outcome, so the failure is seen.
	driftNote := ""
	done := func(o specSlingOutcome) specSlingOutcome {
		o.took = env.Now().Sub(start)
		if driftNote != "" {
			o.entry.Line += " (" + driftNote + ")"
		}
		// Any outcome that is not this tick's assignee-lock timeout ends the
		// bead's consecutive run: it either dispatched the bead or failed, held
		// or deferred it for a reason of another kind (gt-a4cdcd).
		if p.lockTimeouts > 0 && o.recordLockTimeout == 0 {
			o.clearLockTimeout = true
		}
		// A sling that reached a session ended the contended run, so the
		// schedule the plan read is cleared (gt-kmkpao).
		if o.kind == specSlingDispatched && p.contention != nil {
			o.clearContention = true
		}
		return o
	}
	// A refusal for the lagging image stands for HoldFor: the slings behind it
	// are not tried, so none creates a molecule it would burn (gt-uisom).
	held, line, note := env.imageDriftSkip(id, seat.Agent)
	driftNote = note
	if held {
		entry.Line = line
		return done(specSlingOutcome{kind: specSlingSkipped, entry: entry})
	}
	var polecat string
	attempts, err := specdispatch.RetryOnContention(specdispatch.RetryAttempts, env.Sleep, rand.New(rand.NewSource(env.Now().UnixNano())), func() error { //nolint:gosec // G404: backoff jitter
		var slingErr error
		polecat, slingErr = env.Sling(c, p.resume, seat)
		return slingErr
	})
	if err != nil {
		// A sandbox image that lags the installed gt is the seat's precondition,
		// cleared by rebuilding the image; the label this path would add would
		// hold the bead out of the queue until an operator cleared it. The
		// attempt may have hooked the bead before the refusal, so the seat stays
		// charged for this tick (gt-pto2f), and the next tick slings it again.
		if errors.Is(err, session.ErrImageDrift) {
			entry.Line = fmt.Sprintf("%s: sling deferred, the sandbox image lags the installed gt (it is rebuilt after an install): %s", id, firstErrLine(err))
			if markErr := env.Drift.Write(env.Now(), seat.Agent); markErr != nil {
				entry.Line += fmt.Sprintf(" (image-drift marker not written: %v)", markErr)
			}
			return done(specSlingOutcome{kind: specSlingSkipped, entry: entry})
		}
		// A rig's cache volume that cannot be created is the seat's precondition
		// too, not the bead's. It is deferred for the same reason as the drift
		// above (gt-td6pl).
		if errors.Is(err, session.ErrCacheVolume) {
			entry.Line = fmt.Sprintf("%s: sling deferred, the sandbox cache volume cannot be created: %s", id, firstErrLine(err))
			return done(specSlingOutcome{kind: specSlingSkipped, entry: entry})
		}
		// A sandbox pod the scheduler could not place is the seat's precondition
		// too. The sling's rollback released the placement, so the bead goes back
		// to the queue for the next tick, and the label this path would add would
		// hold it out until an operator cleared it (gt-nq3ngd).
		if errors.Is(err, session.ErrSandboxUnplaceable) {
			entry.Line = fmt.Sprintf("%s: sling deferred, the sandbox pod could not be placed: %s", id, firstErrLine(err))
			return done(specSlingOutcome{kind: specSlingSkipped, entry: entry})
		}
		// A held sandbox name is the seat's precondition, not the bead's: the next
		// tick slings the bead again once the sandbox is gone (gt-uq19mj).
		if errors.Is(err, session.ErrSandboxNameHeld) {
			entry.Line = fmt.Sprintf("%s: sling deferred, the gateway still holds a sandbox of the seat's name: %s", id, firstErrLine(err))
			return done(specSlingOutcome{kind: specSlingSkipped, entry: entry})
		}
		if isSpecSlingRefusal(err) {
			entry.Line = fmt.Sprintf("%s: sling deferred: %s", id, firstErrLine(err))
			return done(specSlingOutcome{kind: specSlingSkipped, entry: entry, refused: true})
		}
		// Contention that outlasted this sling's retries while the schedule's
		// window still holds is a deferral, not a failure: the label this path
		// would add excludes the bead until an operator clears it, and
		// contention clears by itself. The next tick's fresh re-read refuses a
		// bead with an assignee, so a sling that hooked the bead before its
		// error is not slung twice (gt-9x16z). The attempt may have hooked it,
		// so the seat stays charged for this tick (gt-pto2f). The loss is dated
		// on the bead's schedule: the attempt and the time its retry is owed
		// (gt-kmkpao).
		if specdispatch.IsSerializationFailure(err) {
			planned := specdispatch.ContentionState{}
			if p.contention != nil {
				planned = *p.contention
			}
			next, exhausted := specdispatch.ContentionNext(planned, env.Now())
			if !exhausted {
				entry.Line = fmt.Sprintf("%s: sling deferred, database contention, retry at %s (attempt %d)",
					id, next.RetryAt.Format(time.RFC3339), next.Attempts)
				return done(specSlingOutcome{kind: specSlingSkipped, entry: entry, recordContention: &next})
			}
			// A spent schedule is the host's contention outlasting every retry
			// the bead is owed: it is held for a person under its own label,
			// beside the failed one, and the time a retry is owed is dated on it
			// (gt-nnq9a2). The note promises nothing past that: the reader that
			// re-admits the bead once retry_at has passed is gt-5udj56's work.
			// A schedule that cannot be read is held the same way, so a run
			// nothing can trust is never retried blind. A retry_at that cannot
			// be written leaves the bead labeled and held, which is the
			// fail-safe side (the apply reports it).
			next.RetryAt = env.Now().Add(specdispatch.ContentionPause)
			retryAt := next.RetryAt.Format(time.RFC3339)
			why := fmt.Sprintf("database contention outlasted the %s schedule; held under %s, retry_at %s",
				specdispatch.ContentionWindow, specdispatch.ContentionLabel, retryAt)
			excluded := fmt.Sprintf("excluded from the queue until label %s is cleared", specdispatch.DispatchFailedLabel)
			failLine := fmt.Sprintf("%s: dispatch failed, %s: %s; %s", id, why, failureSummary(err), excluded)
			entry.Line = failLine
			note := specDispatchNotePrefix + failLine
			return done(specSlingOutcome{
				kind:             specSlingFailed,
				entry:            entry,
				labels:           []string{specdispatch.DispatchFailedLabel, specdispatch.ContentionLabel},
				recordContention: &next,
				notes:            [][2]string{{note, note}},
			})
		}
		// A sling whose store did not answer (bd's store_unavailable exit, or a
		// read the store went silent on) failed on the store's stall, not on the
		// bead. The label this path would add holds a P0 bead out of the queue
		// until a person clears it, so the store's failure defers the bead and
		// the next tick slings it again once the store answers (gt-m7h3xn).
		if beads.IsStoreUnavailable(err) {
			entry.Line = fmt.Sprintf("%s: sling deferred, the store did not answer: %s", id, firstErrLine(err))
			return done(specSlingOutcome{kind: specSlingSkipped, entry: entry})
		}
		// A sling whose bd gateway did not answer failed on the town's gateway,
		// not on the bead. The label this path would add holds the bead out of
		// the queue until a person clears it, so the gateway's failure defers the
		// bead and the next tick slings it again once the gateway answers
		// (gt-209vxx).
		if gatewayDownTextShape.MatchString(err.Error()) {
			entry.Line = fmt.Sprintf("%s: sling deferred, the bd gateway did not answer: %s", id, firstErrLine(err))
			return done(specSlingOutcome{kind: specSlingSkipped, entry: entry})
		}
		// A bond that could not take the town bond lock within its wait never
		// reached bd, so this is not Dolt contention and no retry of it can
		// duplicate a write (gt-ye21). It is a deferral all the same: the queue
		// that outlasted the bound is the town's load, not the bead's, and the
		// sling gave the respawn it charged back (gt-8d38p). The next tick slings
		// the bead again once the bond queue drains.
		if errors.Is(err, ErrBondLockTimeout) {
			entry.Line = fmt.Sprintf("%s: sling deferred, the town bond lock did not free: %s", id, firstErrLine(err))
			return done(specSlingOutcome{kind: specSlingSkipped, entry: entry})
		}
		// A hook write another actor's hold refused leaves the bead with its
		// holder: defer it unlabelled and let the next tick sling it (gt-0ndhcw).
		if errors.Is(err, ErrBeadHeld) {
			entry.Line = fmt.Sprintf("%s: sling deferred, the bead is held by another actor: %s", id, firstErrLine(err))
			return done(specSlingOutcome{kind: specSlingSkipped, entry: entry})
		}
		// Another sling of the bead holds its lock: that sling is the bead's
		// assignment in progress, so the bead stays unlabeled for the next tick (gt-n8osqa).
		if errors.Is(err, ErrBeadSlingHeld) {
			entry.Line = fmt.Sprintf("%s: sling deferred, another sling of the bead holds its lock: %s", id, firstErrLine(err))
			return done(specSlingOutcome{kind: specSlingSkipped, entry: entry})
		}
		// An assignee lock that never freed is the seat's contention, not the
		// bead's defect: two slings admitted to one seat can pick the same free
		// polecat name, and only one of them holds that polecat's hook write.
		// The label this path would write next holds the bead out of the queue
		// until a person clears it, so a lone timeout defers the bead and the
		// next tick slings it again; the timeout that reaches
		// LockTimeoutRetries consecutive runs is a lock that really is stuck,
		// and it labels the bead (gt-a4cdcd).
		if errors.Is(err, ErrAssigneeLockTimeout) {
			lockAttempts := p.lockTimeouts + 1
			why := fmt.Sprintf("%s's hook write lock stayed held on %d ticks in a row, so it is stuck",
				seat.Agent, lockAttempts)
			// A planned count of zero is a bead whose record holds none: it has
			// not timed out since its last success, or the count was lost. Its
			// comments decide, so a lost count cannot restart the run (gt-a4cdcd).
			if p.lockTimeouts == 0 {
				recorded, historyErr := env.lockTimeoutHistory(id)
				switch {
				case historyErr != nil:
					lockAttempts = specdispatch.LockTimeoutRetries
					why = fmt.Sprintf("%s's hook write lock stayed held, and its timeout history could not be read (%v), so the run cannot be deferred again",
						seat.Agent, historyErr)
				case recorded:
					lockAttempts = specdispatch.LockTimeoutRetries
					why = fmt.Sprintf("%s's hook write lock stayed held once more while its stored count was gone, so the run cannot be deferred again",
						seat.Agent)
				}
			}
			if lockAttempts < specdispatch.LockTimeoutRetries {
				entry.Line = fmt.Sprintf("%s: sling deferred, %s's hook write lock stayed held for its whole wait (%d of %d): %s",
					id, seat.Agent, lockAttempts, specdispatch.LockTimeoutRetries, firstErrLine(err))
				// The comment is the record the count cannot be when the write
				// is lost: it lands once per run and reads as a run in progress
				// (specdispatch.LockTimeoutRecorded).
				marker := fmt.Sprintf("%s%s: sling deferred, %s's hook write lock stayed held", specDispatchNotePrefix, id, seat.Agent)
				return done(specSlingOutcome{kind: specSlingSkipped, entry: entry, recordLockTimeout: lockAttempts,
					notes: [][2]string{{marker, specDispatchNotePrefix + entry.Line}}})
			}
			excluded := fmt.Sprintf("excluded from the queue until label %s is cleared", specdispatch.DispatchFailedLabel)
			failLine := fmt.Sprintf("%s: dispatch failed, %s: %s; %s", id, why, failureSummary(err), excluded)
			entry.Line = failLine
			note := specDispatchNotePrefix + failLine
			// recordLockTimeout stays 0, so done() clears the count: a person
			// who clears this label gives the bead a fresh set of retries.
			return done(specSlingOutcome{kind: specSlingFailed, entry: entry, labels: []string{specdispatch.DispatchFailedLabel}, notes: [][2]string{{note, note}}})
		}
		// A failed sling is not known to have spawned nothing: a hook or a
		// session start can fail after it took effect, and the rollback is
		// best-effort. Its seat stays charged for this tick (gt-pto2f).
		excluded := fmt.Sprintf("excluded from the queue until label %s is cleared", specdispatch.DispatchFailedLabel)
		failLine := fmt.Sprintf("%s: dispatch failed, left unassigned: %s; %s", id, failureSummary(err), excluded)
		entry.Line = failLine
		note := specDispatchNotePrefix + failLine
		return done(specSlingOutcome{kind: specSlingFailed, entry: entry, labels: []string{specdispatch.DispatchFailedLabel}, notes: [][2]string{{note, note}}})
	}
	entry.Polecat = polecat
	entry.Line = fmt.Sprintf("%s: slung to %s/%s on %s (%s)", id, c.Rig, polecat, seat.Agent, seat.Reason)
	// A sling that reached a session proves this seat's image is current.
	if clearErr := env.Drift.ClearFor(seat.Agent); clearErr != nil {
		entry.Line += fmt.Sprintf(" (image-drift marker not cleared: %v)", clearErr)
	}
	entry.Line += specFormulaNote(c.Run) + specResumeNote(p.resume, p.gone)
	if attempts > 1 {
		entry.Line += fmt.Sprintf(" after %d attempts", attempts)
	}
	if p.shapeNote != "" {
		entry.Line += "; " + p.shapeNote
	}
	o := specSlingOutcome{kind: specSlingDispatched}
	if p.overrunNote != "" {
		// The flag rides the outcome, not the tick: the note says the bead was
		// dispatched, and a sling that deferred or failed dispatched nothing
		// (gt-b9j3o.4).
		entry.Line += "; " + p.overrunNote
		o.notes = append(o.notes, [2]string{specdispatch.OverrunNoteKey, p.overrunNote})
	}
	entry.Line += p.inheritedNote
	o.entry = entry
	if p.gone != "" {
		note := fmt.Sprintf("%s%s: resume branch %s is gone from origin; dispatched fresh (gt-gzhin.3)", specDispatchNotePrefix, id, p.gone)
		o.notes = append(o.notes, [2]string{note, note})
	}
	return done(o)
}

// specHoldFiles is the file set the peer-hold question reads for one bead: the
// paths its text names, minus the reference documents its Constraints section
// does not list as work (gt-6t44f). A bead whose Constraints section is missing,
// empty or unparsed keeps every path: it has not said which cited documents it
// changes, and an unknown set is not an empty one (gt-zs8fq). The sling-time
// guard keeps every named path either way. A Constraints section that names no
// path (a follow-up's fixed text) counts the documents its Goal names as the
// work instead (gt-1e5s8).
// A missing or empty Goal leaves that work unknown too, so it keeps every path
// as well (gt-zs8fq). text is the bead's own words the files were extracted
// from (contentRefs.Text): a path every mention of which carries the
// (read-only) marker is not work and drops out (gt-5v13p).
func specHoldFiles(files []string, description, text string) []string {
	sections := specdispatch.Sections(description)
	constraints, ok := sections["constraints"]
	if !ok || constraints == "" {
		return files
	}
	listed := extractContentRefs(constraints).Files
	if len(listed) == 0 {
		if sections["goal"] == "" {
			return files
		}
		listed = extractContentRefs(sections["goal"]).Files
	}
	return specdispatch.HoldFiles(files, listed, text)
}

// specHeldStatuses are the statuses that mean a working seat holds the bead:
// the sling hooks it, and the polecat's claim makes it in_progress.
var specHeldStatuses = []string{beads.StatusHooked, string(beads.StatusInProgress)}

// heldBeadFrom reduces one compared bead to the fields the peer-hold question
// reads, or reports false when no working seat holds it. An epic is not held: its
// prose enumerates its children's files, so a claimed epic or wayfinder map
// would otherwise hold every ready child that names one (the sling-time guard
// skips epics for the same reason, findDuplicateMatches). Nor is a bead no
// polecat seat holds (specdispatch.WorksSeat, gt-xrog0, gt-asvow).
//
// The guard's peer-hold question is the one caller that reduces through here,
// so a seat that holds a peer is read the same way whenever it is asked.
func heldBeadFrom(c duplicateCandidate) (specdispatch.HeldBead, bool) {
	if c.IsEpic() || !specdispatch.WorksSeat(c.Ready.Assignee, c.Ready.Labels) {
		return specdispatch.HeldBead{}, false
	}
	return specdispatch.HeldBead{
		ID:       c.ID,
		Assignee: c.Ready.Assignee,
		Paths:    specHoldFiles(c.Refs.Files, c.Ready.Description, c.Refs.Text),
		Tests:    c.Refs.Tests,
	}, true
}

// specFormulaNote names the formula a bead declared, for the tick's dispatched
// and dry-run lines; a bead that declares none adds nothing (gt-j5cr2).
func specFormulaNote(run specdispatch.FormulaRun) string {
	if !run.Declared() {
		return ""
	}
	return ", formula " + run.Formula
}

// specResumeNote names the branch a dispatch continues, or the recorded
// branch that was gone, for the tick's dispatched line.
func specResumeNote(resume, gone string) string {
	switch {
	case resume != "":
		return "; resumed " + resume
	case gone != "":
		return "; resume branch " + gone + " gone"
	}
	return ""
}

// specInheritedNote names the effective priority a blocker took from the bead
// it holds up, for the dry run's would-sling line (gt-e1rbft). Only an entry
// that beats the candidate's own priority is named: that is the condition
// specdispatch.OrderWith ranks by, so a candidate the seam saw but did not
// boost, or one it saw not at all, reads as unchanged.
func specInheritedNote(id string, own int, inherited map[string]specdispatch.Inherited) string {
	e, ok := inherited[id]
	if !ok || e.Priority >= own {
		return ""
	}
	return fmt.Sprintf("; P%d by inheritance from %s", e.Priority, e.From)
}

func isSpecSlingRefusal(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errPoolBackpressure) {
		return true
	}
	_, ok := dispatch.SlingRefusalReason(err.Error())
	return ok
}

func firstErrLine(err error) string {
	s := strings.TrimSpace(err.Error())
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// failureSummary names a multi-line error's reason, which git prints after a
// progress line that alone hides the "fatal:" or "error:" that killed it
// (gt-g976yz). Lines are trimmed, blanks dropped, and after the first the tail
// is the last "fatal:", else last "error:", else last non-"hint:" line, or none
// when only hints follow; the result is "first | tail", or the first alone.
func failureSummary(err error) string {
	var lines []string
	for _, raw := range strings.Split(err.Error(), "\n") {
		if s := strings.TrimSpace(raw); s != "" {
			lines = append(lines, s)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	rest := lines[1:]
	for _, prefix := range []string{"fatal:", "error:", ""} {
		for i := len(rest) - 1; i >= 0; i-- {
			line := rest[i]
			if prefix == "" {
				if !strings.HasPrefix(line, "hint:") {
					return lines[0] + " | " + line
				}
				continue
			}
			if strings.HasPrefix(line, prefix) {
				return lines[0] + " | " + line
			}
		}
	}
	return lines[0]
}

// specBudgetFor is the tick's budget: one seat per entry of polecat_pool.seats,
// in the loader's order (sorted by agent name). A bead with no agent:<name>
// label draws uniformly among the agents with a free, open seat; a labeled
// bead goes only to that agent's seat and waits when it is closed or full
// (gt-mukgk).
//
// polecat_pool.max_total, when set, caps the seats together on top of each
// seat's own cap: a town whose agents are each inside their cap still has the
// total to answer to (gt-bcpj5).
func specBudgetFor(townRoot string, ts *config.TownSettings, now time.Time) (specdispatch.Budget, error) {
	if ts == nil {
		return specdispatch.Budget{}, nil
	}
	return specBudgetFromSeats(ts, now, config.AgentResolver(townRoot, ts))
}

// specBudgetFromSeats builds the seat list from polecat_pool.seats: one seat per
// agent, in the loader's order (sorted by agent name). A seat's window is
// carried on the seat and read at choice time against Budget.Now, so a seat
// shut then takes no spawn while still counting its live polecats and saying
// when it opens (gt-t8new). known is the loader's agent resolver
// (config.AgentResolver). A map the loader rejects is an error: the daemon
// checked it at start, so a tick that meets one dispatches nothing rather than
// run on part of the list.
func specBudgetFromSeats(ts *config.TownSettings, now time.Time, known func(agent string) bool) (specdispatch.Budget, error) {
	var b specdispatch.Budget
	pool := ts.PolecatPool
	b.MinSpawnGap = pool.MinSpawnGapD()
	b.MaxTotal = pool.GetMaxTotal()
	seats, err := config.Seats(ts, known)
	if err != nil {
		return b, fmt.Errorf("reading the seat map: %w", err)
	}
	// Now is the construction time: a picture drawn before the tick refreshes it
	// reads each window as of the seats' read (gt-t8new).
	b.Now = now
	for _, s := range seats {
		seat := specdispatch.Seat{Agent: s.Agent, Cap: s.Cap, PinnedOnly: s.PinnedOnly}
		// Copy a window only when there is one: a typed nil *Window stored in
		// the SeatWindow interface would read as a window and be called on.
		if s.Window != nil {
			seat.Window = s.Window
		}
		b.Seats = append(b.Seats, seat)
	}
	return b, nil
}

// specRosterFrom counts the seats the pool counts as taken (live polecats,
// in-flight seat claims, seats mid-landing, and dead-hooked seats) per agent.
// A dead-hooked seat also counts in DeadHooked, so the picture can say why a
// full seat shows fewer live sessions than its number (gt-tldj4); it has no
// spawn time, so it never arms the stagger. A parkedStale seat is not counted
// in Live; it is counted in ParkedStale (gt-t7k92). Each seat counted in Live
// contributes the bead its hook names to HookedBeads, so a running sling for
// that bead can be seen as the same seat (gt-75fma5).
//
// A polecat that records no agent is counted on the seat map's only seat, and
// under config.UnknownSeatAgent when the map has several: the tick lists it
// (Unrecorded) and never counts it on a seat it may not hold (gt-mukgk).
func specRosterFrom(sessions []poolSession, ts *config.TownSettings) specRoster {
	r := specRoster{Live: map[string]int{}, DeadHooked: map[string]int{}, ParkedStale: map[string]int{}}
	var unrecorded string
	if ts != nil {
		unrecorded = ts.PolecatPool.UnrecordedAgent()
	}
	seats := make([]poolSession, len(sessions))
	for i, s := range sessions {
		if s.agent == "" {
			s.agent = unrecorded
		}
		seats[i] = s
	}
	occupied := poolOccupancy(seats)
	for agent, t := range occupied.ByAgent {
		r.Live[agent] = t.Total
		if t.DeadHooked > 0 {
			r.DeadHooked[agent] = t.DeadHooked
			if split := namedClassSplit(t.DeadHookedByClass); split != nil {
				if r.DeadHookedClasses == nil {
					r.DeadHookedClasses = map[string]map[string]int{}
				}
				r.DeadHookedClasses[agent] = split
			}
		}
	}
	for _, s := range seats {
		if s.agent == config.UnknownSeatAgent {
			r.Unrecorded = append(r.Unrecorded, s.name)
		}
		if s.parkedStale {
			r.ParkedStale[s.agent]++
			continue
		}
		r.Held = append(r.Held, specdispatch.HeldSeat{Agent: s.agent, Name: poolHeldSeatName(s), State: poolHeldSeatState(s)})
		// The bead a seat inside Live hooks is accounted for by that seat, so
		// a running sling for it must not add another (gt-75fma5). A released
		// parked seat is skipped above: it counts nothing, so it hooks nothing.
		if s.hookedBead != "" {
			if r.HookedBeads == nil {
				r.HookedBeads = map[string]bool{}
			}
			r.HookedBeads[specHookedKey(s.agent, s.hookedBead)] = true
		}
		// A seat with a live session is named by its polecat, so a sling still
		// running for it is matched to that seat by name (gt-nih4xu). A claim
		// names no polecat, so seatKey is empty for it and it is never named.
		if key := s.seatKey(); key != "" && !s.deadHooked && !s.landing {
			if r.LiveSeatNames == nil {
				r.LiveSeatNames = map[string]bool{}
			}
			r.LiveSeatNames[key] = true
		}
		if s.created.After(r.Newest) {
			r.Newest = s.created
		}
	}
	return r
}

// specRosterOf is the tick's roster: the seats the roster read (specRosterFrom),
// plus the draining polecats the sling's own pool check holds beyond them. The
// sling's check reads occupied (snapshotOccupied over the same snapshot), and
// poolHeldCount counts it, so the tick's total and the sling's total come from
// one occupancy read. A failed read is an error, not an empty count: a tick
// that cannot see what a sling will count does not dispatch (gt-97ppg).
func specRosterOf(seats poolSeatSnapshot, ts *config.TownSettings, occupied func() ([]poolSession, error)) (specRoster, error) {
	roster := specRosterFrom(seats.sessions, ts)
	roster.ProbedWorktrees = seats.probed
	held, err := occupied()
	if err != nil {
		return specRoster{}, fmt.Errorf("counting the seats a sling will see: %w", err)
	}
	drainingSeats := specDrainingSessions(seats.sessions, held)
	draining := specRosterFrom(drainingSeats, ts)
	roster.Draining = draining.Live
	// The draining seats count in the tick's total, so the picture names them
	// too: a list one entry short of the count would explain nothing (gt-5y87fp).
	roster.Held = append(roster.Held, draining.Held...)
	// The reconciliation compares the counted seats as the total counts them,
	// so a draining seat's running sandbox is its own seat and not an uncounted
	// one (gt-nsbeg9).
	roster.Counted = append(append([]poolSession(nil), seats.sessions...), drainingSeats...)
	return roster, nil
}

// specRosterStep is a tick's Roster step: the seat snapshot is read once and
// kept for the tick's slings through keep, and the roster is counted over one
// sling-side occupancy read that occupied builds from that snapshot. The read
// happens once per tick, not once per candidate: specRosterOf calls it exactly
// once, and the cycle calls this once (gt-97ppg). A failed read is an error, so
// the tick reports it and dispatches nothing on it.
func specRosterStep(read func() (poolSeatSnapshot, error), ts *config.TownSettings, occupied func(poolSeatSnapshot) func() ([]poolSession, error), keep func(poolSeatSnapshot)) (specRoster, error) {
	seats, err := read()
	if err != nil {
		return specRoster{}, fmt.Errorf("listing polecat seats: %w", err)
	}
	keep(seats)
	return specRosterOf(seats, ts, occupied(seats))
}

// specDispatchRoster is the tick's Roster step over one town. The seat snapshot
// and the sling-side occupancy read the same lister, the occupancy once per tick
// (specRosterStep), so a test can drive the wiring with fakes (gt-97ppg).
func specDispatchRoster(reads *specTickReads, townRoot string, ts *config.TownSettings, lister func() sessionLister, storeFor func(dir string) beads.Client, snapshot *atomic.Pointer[poolSeatSnapshot], reconcile poolReconcileReads) func() (specRoster, error) {
	return func() (specRoster, error) {
		roster, err := specRosterStep(
			func() (poolSeatSnapshot, error) {
				return specRosterSnapshotWith(reads, townRoot, ts.PolecatPool, lister(), storeFor, time.Now)
			},
			ts,
			func(seats poolSeatSnapshot) func() ([]poolSession, error) {
				return snapshotOccupied(seats, poolSeatAgentFor(townRoot), func() sessionLister { return recordRoleListerFor(townRoot, lister()) }, sandboxSeatDeathsFor(townRoot), time.Now)
			},
			// Kept for the slings: each one's seat decision reads this
			// snapshot plus the live sessions and claims of its moment
			// (snapshotOccupied) instead of every polecat directory again.
			func(seats poolSeatSnapshot) { snapshot.Store(&seats) },
		)
		if err != nil {
			return specRoster{}, err
		}
		// The live sandbox records, read once per tick so the candidate check
		// costs no read per bead: a record still names the bead its seat
		// deferred, and a listing that fails is not an empty one
		// (gt-712i5k).
		records, err := specLiveSandboxRecords(townRoot)
		if err != nil {
			return specRoster{}, fmt.Errorf("listing live sandbox records: %w", err)
		}
		roster.SandboxRecords = records
		// The gateway's running sandboxes against the seats counted above, read
		// once for the tick. A listing that cannot be read is the note that says
		// so, never a failed roster: the tick dispatches as it would without it
		// (gt-nsbeg9).
		roster.Reconcile = reconcile.notes(roster.Counted)
		return roster, nil
	}
}

// specLiveSandboxRecords reads every sandbox record in townRoot's registry,
// whose branches may still name a ready bead (gt-712i5k). A record's presence
// is its liveness: the entry is removed when the sandbox is deleted, so one the
// listing saw and the read no longer finds holds nothing (gt-oz7ops). A missing
// registry is no record; an entry that names no sandbox, or a record that
// cannot be read, is an error, never an empty set.
func specLiveSandboxRecords(townRoot string) ([]session.SandboxRecord, error) {
	entries, err := os.ReadDir(session.SandboxRegistryDir(townRoot))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []session.SandboxRecord
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		// ReadSandboxRecord answers ok=false both for a record removed since
		// the listing and for a name that cannot name a sandbox, so the shape
		// is refused here: a file in the registry that names no sandbox is a
		// registry the tick cannot interpret, not a record gone (gt-oz7ops).
		if !session.ValidSandboxSessionName(name) {
			return nil, fmt.Errorf("sandbox registry entry %s does not name a sandbox", e.Name())
		}
		rec, ok, err := session.ReadSandboxRecord(townRoot, name)
		if err != nil {
			return nil, fmt.Errorf("reading sandbox record %s: %w", e.Name(), err)
		}
		if !ok {
			// The listing is a moment behind the read: a record removed in
			// between names no sandbox now, so it holds nothing (gt-oz7ops).
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}

// specRecountSeatFor is the tick's seat recount over one town: the occupancy read
// a sling passes to routeWith (snapshotOccupied over the picture
// specDispatchRoster kept), taken again just before each planned sling starts
// (specSlingWithRecount, gt-cx16fq). It returns the agent's seat and cap and the
// town's live polecats against max_total. An agent with no seat, or one whose
// cap is 0, still answers the town's total: a request for any agent adds one of
// the polecats max_total bounds (gt-bcpj5). The caps are known even when the
// listing fails, so they ride with the error, which says the counts are not.
func specRecountSeatFor(townRoot string, pool *config.PolecatPool, lister func() sessionLister, snapshot *atomic.Pointer[poolSeatSnapshot], now func() time.Time) func(agent string) (specSeatRecount, error) {
	return func(agent string) (specSeatRecount, error) {
		seat, hasSeat := poolSeatOf(pool, agent)
		maxTotal := pool.GetMaxTotal()
		if (!hasSeat || seat.Cap <= 0) && maxTotal <= 0 {
			return specSeatRecount{}, nil
		}
		seats := poolSeatSnapshot{}
		if kept := snapshot.Load(); kept != nil {
			seats = *kept
		}
		sessions, err := snapshotOccupied(seats, poolSeatAgentFor(townRoot), func() sessionLister { return recordRoleListerFor(townRoot, lister()) }, sandboxSeatDeathsFor(townRoot), now)()
		if err != nil {
			return specSeatRecount{Cap: seat.Cap, MaxTotal: maxTotal}, err
		}
		return specRecountOf(pool, agent, sessions), nil
	}
}

// specRecountOf counts the room agent's sling would take over sessions: the
// agent's seat and the town's total, through the same counts choosePoolAgent
// refuses on. One set of sessions gives one count on the recount and the pool
// check alike (gt-12boj6).
func specRecountOf(pool *config.PolecatPool, agent string, sessions []poolSession) specSeatRecount {
	seat, hasSeat := poolSeatOf(pool, agent)
	r := specSeatRecount{Total: poolHeldCount(sessions), MaxTotal: pool.GetMaxTotal()}
	if hasSeat {
		r.Seat, r.Cap = poolSeatCount(agent, sessions), seat.Cap
	}
	return r
}

// specDrainingSessions is the sling-side occupancy beyond the roster: each held
// session the roster did not already count. Both reads name an occupancy the
// same way (specOccupancyKey), so one occupancy is counted once however many
// entries describe it: a seat the roster counted dead-hooked and the listing
// now shows live, a seat claim the roster holds, and a polecat session whose
// role names no seat. What remains is the draining session the roster released
// and the sling still counts, and any session new since the roster read
// (gt-97ppg).
//
// held never carries a seat claim: snapshotOccupied lists tmux sessions and the
// roster's dead and landing seats, and the sling reads claims under its own
// lock. An in-flight sling enters the total once, through specLiveWithInFlight,
// and its entry has no key that could match a session. The one overlap left is a
// sling that spawned between the roster read and the listing: it counts in both
// terms for one tick, which errs toward fewer slings (gt-97ppg).
func specDrainingSessions(rosterSeats, held []poolSession) []poolSession {
	counted := map[string]bool{}
	for _, s := range rosterSeats {
		counted[specOccupancyKey(s)] = true
	}
	var out []poolSession
	for _, s := range held {
		key := specOccupancyKey(s)
		if counted[key] {
			continue
		}
		counted[key] = true
		out = append(out, s)
	}
	return out
}

// specOccupancyKey names what a session holds, the same way on the roster and on
// the sling's read: its pool seat, or, for a session that names no seat (a seat
// claim, or a polecat whose GT_ROLE does not parse), its own name. A key of ""
// would let every such session collide with every other one.
func specOccupancyKey(s poolSession) string {
	if key := s.seatKey(); key != "" {
		return "seat " + key
	}
	return "session " + s.name
}

// loadSpecDispatchConfig returns daemon.json's patrols.spec_dispatch, or nil.
// It reads nil for a block that does not parse as well as for an absent one, so
// it is for a caller that has a fallback: gt spec lint falls back to the
// operator's default template. The tick reads through readSpecDispatchConfig.
func loadSpecDispatchConfig(townRoot string) *config.SpecDispatchConfig {
	if townRoot == "" {
		return nil
	}
	if pc := daemon.LoadPatrolConfig(townRoot); pc != nil && pc.Patrols != nil {
		return pc.Patrols.SpecDispatch
	}
	return nil
}

// readSpecDispatchConfig is the tick's read of patrols.spec_dispatch, telling
// an absent block (nil, nil) from one that does not parse (nil, err): the tick
// stops on a block it cannot read rather than run on a picture that silently
// lost the second seat (gt-jdnab).
func readSpecDispatchConfig(townRoot string) (*config.SpecDispatchConfig, error) {
	if townRoot == "" {
		return nil, nil
	}
	pc, err := daemon.ReadPatrolConfig(townRoot)
	if err != nil {
		return nil, err
	}
	if pc == nil || pc.Patrols == nil {
		return nil, nil
	}
	return pc.Patrols.SpecDispatch, nil
}

// specTickTown reads the two files a tick runs on: the town settings that hold
// the pool seat and the patrol block that holds the second one. Both are read
// per tick, so a seat the operator changed is the seat the next tick runs with
// (gt-jdnab); a patrol block that does not parse is an error rather than an
// absent one, which is what stops the tick.
func specTickTown(townRoot string) (*config.TownSettings, *config.SpecDispatchConfig, error) {
	ts, err := config.LoadOrCreateTownSettings(config.TownSettingsPath(townRoot))
	if err != nil {
		return nil, nil, fmt.Errorf("loading town settings: %w", err)
	}
	sd, err := readSpecDispatchConfig(townRoot)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the seat settings: %w", err)
	}
	return ts, sd, nil
}

// specTemplatePath is the one resolver for the spec template path: the
// spec_dispatch template field, else the operator's default file. Lint and
// dispatch both use it so they check one shape.
func specTemplatePath(sd *config.SpecDispatchConfig) string {
	configured := ""
	if sd != nil {
		configured = sd.Template
	}
	return specdispatch.ResolveTemplatePath(configured)
}

func runSpecDispatch(cmd *cobra.Command, _ []string) error {
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return err
	}
	report, err := runSpecDispatchAt(townRoot)
	if err != nil {
		return err
	}
	if specDispatchJSON {
		out, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), string(out))
		return nil
	}
	printSpecDispatchReport(cmd, report)
	return nil
}

// runSpecDispatchAt runs one tick of the spec dispatcher over the town rooted
// at townRoot, reporting what it decided (specDispatchEnv). It is the tick
// itself, with the town resolution and the output left to runSpecDispatch, so
// the tick a seat file stops is the tick a test can run.
func runSpecDispatchAt(townRoot string) (specDispatchReport, error) {
	return runSpecDispatchAtWith(townRoot, os.Getenv(dispatch.SpecDetailOwnerEnv), specDispatchDryRun)
}

// specWireStoryPoints fills the tick's story-point fields from the town's
// dispatch config in one call, so the settings' read has a test of its own: the
// operator hold stops a tick before the candidate loop that uses the fields, so
// a whole-tick test cannot reach them (gt-cgsivu). A change budget the accessor
// refuses stops the tick rather than running the gate off (gt-p2zuge).
func specWireStoryPoints(env *specDispatchEnv, sd *config.SpecDispatchConfig, townRoot string) error {
	budget, err := sd.StoryPointsLintBudgetMaxLines()
	if err != nil {
		return err
	}
	// The story-point settings read from the same block as the other
	// spec_dispatch knobs, and have no environment variable (gt-5d9k2f.14,
	// gt-5d9k2f.18).
	env.StoryPointShadow = sd.StoryPointsShadow()
	env.StoryPointSplitOver = sd.StoryPointsSplitOver()
	// The size gate that refuses an over-estimate bead at lint time lives in
	// the same block (gt-mtzx6s), and so does the change budget gate
	// (gt-muzkwi).
	env.StoryPointLintOver = sd.StoryPointsLintOver()
	env.StoryPointLintBudgetMaxLines = budget
	env.StoryPointLintBudgetRequired = sd.StoryPointsLintBudgetRequired()
	env.StoryPointEstimate = specStoryPointEstimate(townRoot)
	return nil
}

// specOperatorHoldOnly reports whether the operator hold file is the only hold
// on the town: the file is present, and no other source holds (town ESTOP, the
// boot hold, the Ring, or a missing town root). An unreadable hold file is not
// present, so it stops the tick like every other hold (gt-r6lb5v).
func specOperatorHoldOnly(townRoot string) bool {
	if _, err := os.Stat(dispatch.HoldFilePath(townRoot)); err != nil {
		return false
	}
	for _, s := range dispatch.HoldView(townRoot).Sources {
		if s.Name != dispatch.OperatorHoldSource && s.Reason != "" {
			return false
		}
	}
	return true
}

// specHeldRigHold is the rig-hold read of a held tick's estimate-ahead walk: the
// holds on one rig, with the operator hold file left out, since that file is the
// hold the walk runs under (gt-r6lb5v). Town ESTOP and the boot hold still hold
// here, as they stop the tick before the walk.
func specHeldRigHold(townRoot string) func(rig string) string {
	return func(rig string) string {
		return dispatch.RigHoldIgnoring(townRoot, rig, dispatch.OperatorHoldSource)
	}
}

// specTickReadersFor returns the tick's ready and children reads over one
// SpecTrackerBoards holder that lives for this tick alone. open opens a rig's
// store: the tick passes the backend.Open closure, and a test passes its own, so
// the wiring is driven without a town or a tracker. A Dolt rig reads through
// specReadyBoard and specChildrenReader (gt-kmhms5).
func specTickReadersFor(townRoot string, open func(townRoot, beadsDir string) (beads.Client, error)) (func(rigPath string) ([]*beads.Issue, error), func(dir string, ids []string) (map[string][]*beads.Issue, error)) {
	boards := NewSpecTrackerBoards(townRoot, open)
	return specTickReaders(boards, specReadyBoard, specChildrenReader(slingStores{}))
}

// runSpecDispatchAtWith is runSpecDispatchAt with the daemon that started the
// tick and the dry-run flag given, so a test drives the census wiring without
// the process environment (gt-139dp).
func runSpecDispatchAtWith(townRoot, owner string, dryRun bool) (specDispatchReport, error) {
	start := time.Now()
	inFlight, err := parseSpecInFlight(specDispatchInFlight)
	if err != nil {
		return specDispatchReport{}, err
	}
	ts, sd, err := specTickTown(townRoot)
	if err != nil {
		return specDispatchReport{}, err
	}
	// A registry that will not load fails the tick, so the rig names the
	// advisory reads are never taken as none by mistake (gt-qotsst).
	townRigs, err := specTownRigs(townRoot)
	if err != nil {
		return specDispatchReport{}, fmt.Errorf("cannot read the town's rig list: %w", err)
	}
	tmplPath := specTemplatePath(sd)
	perTick := defaultSpecMaxPerTick
	if sd != nil && sd.MaxPerTick > 0 {
		perTick = sd.MaxPerTick
	}
	// The roster's seat picture, kept for the slings of this tick.
	var snapshot atomic.Pointer[poolSeatSnapshot]
	// The sandbox phase line of each sling that starts a sandbox session (gt-0uh64).
	slingTraces := &specSlingTraces{}
	// The gateway's stale seat sandboxes, read once for this tick's slings and
	// logged to the same notice list (gt-zapy97). A town with no sandbox
	// profile runs no gateway, so the read is skipped.
	staleSeats := newTownSpecStaleSeats(townRoot, slingTraces, time.Now, len(ts.Sandboxes) > 0)
	if slingActor == "" {
		slingActor = specDispatchActor
	}
	maxPriority := ts.PolecatPool.GetMaxPriority()

	budget, err := specBudgetFor(townRoot, ts, time.Now())
	if err != nil {
		return specDispatchReport{}, err
	}
	// The tick's bd reads, kept for the tick alone (gt-u8rbh).
	reads := newSpecTickReads()
	// The ids a chunk read timed out on in an earlier tick, read after the
	// others; a dry run keeps no file (gt-6f2yal).
	reads.late = loadSpecLateIDs(specLateChildrenPath(townRoot))
	if dryRun {
		reads.late.path = ""
	}
	// The consecutive assignee-lock-timeout count, read on the bead's fresh
	// read and written back when a timeout defers it (gt-a4cdcd).
	recordLockTimeout, clearLockTimeout := specLockTimeoutCounter(townRoot)
	// The contention schedule, written when a lost bond defers the bead and
	// cleared when a sling dispatches it (gt-kmkpao).
	recordContention, clearContention := specContentionStore(townRoot)
	// The revert beads the tick read, kept for the tick alone so a rig with an
	// open revert costs it one bd read (gt-kuax8).
	reverts := newSpecRevertBeads()
	// Each rig's docked label, read once for the whole tick: the board scan and
	// every sling behind it ask the same question of the same rig, and the
	// answer cannot change before the tick ends (gt-ze7z5). The read is left in
	// a per-rig verdict file so the next tick can serve it instead of reading
	// the identity bead again (gt-ejxjh).
	docked := newRigDockedMemo(nil)
	// The pool's design and notes, kept across the daemon's ticks (gt-l0vlf).
	details := specDetailCacheFor(townRoot, owner)
	specDetailCache.Store(details)
	// The held beads already annotated, kept across the daemon's ticks.
	annotations := newSpecAnnotatedTick(townRoot, owner, func(id string) beads.Client {
		reads.call()
		return beads.New(resolveBeadDirFromTownRoot(townRoot, id))
	})
	// The install job writes its marker under the same daemon dir this reader
	// resolves, so the tick and the job agree on the file (gt-vc34c).
	pendingInstall := installpending.StoreFor(townRoot)
	// Each rig's target inventory, read once per tick: the lint asks it per
	// candidate, and the files a branch holds do not change inside a tick
	// (gt-7t1im).
	targets := map[string]*specdispatch.TargetTree{}
	targetOf := func(rig string) *specdispatch.TargetTree {
		if tree, ok := targets[rig]; ok {
			return tree
		}
		tree := specTargetTree(filepath.Join(townRoot, rig), openRigTree)
		targets[rig] = tree
		return tree
	}
	// Each rig's follow-up budget, read once per tick: the lint asks it per
	// candidate, and a rig's merge_queue settings do not change inside a tick
	// (gt-hixqtv).
	followups := map[string][2]int{}
	followupBudgetOf := func(rig string) (int, int) {
		if b, ok := followups[rig]; ok {
			return b[0], b[1]
		}
		added, files := specFollowupBudget(townRoot, rig)
		followups[rig] = [2]int{added, files}
		return added, files
	}
	template := specdispatch.LoadTemplate(tmplPath)
	// The shape-and-label verdicts of the candidates the scan already read,
	// kept across the daemon's ticks beside the annotations (gt-km9jt).
	verdicts := newSpecCandidateVerdicts(annotations.memory,
		specCandidateInputsFor(template, ts.PolecatPool.GetShapeGate(), maxPriority, sd.StoryPointsLintOver(), targetOf, townRigs))
	// The tick's ready and children reads: a tracker rig is read once per tick,
	// and a Dolt rig reads as before (gt-kmhms5).
	ready, childrenRead := specTickReadersFor(townRoot, func(root, beadsDir string) (beads.Client, error) {
		// Store is an interface, so a nil Store converts to a nil Client.
		return backend.Open(root, beadsDir, backend.FromEnv(os.Getenv))
	})
	// The tick's children read, grouped per rig once the board is known.
	var children func(beadID string) ([]specdispatch.Child, error)
	// The split route's trigger, read once: the board read drops a split label
	// the bead's own estimate has outlived (gt-71y4v3).
	splitOver := sd.StoryPointsSplitOver()
	// board is the candidate read both the tick and a held tick take: the ready
	// rows and their details. retry is the timed-out sling retry, nil on a read
	// that must write nothing; memo is the verdict memo, nil on the same read;
	// drop is the stale split label's drop, nil on the same read.
	board := specTickBoard(specTickBoardDeps{
		townRoot:    townRoot,
		maxPriority: maxPriority,
		reads:       reads,
		ready:       ready,
		rigStatus:   docked.parkedOrDocked,
		heads: specTickHeadsHold(townRoot, townRigs, slingStores{}, func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "spec dispatch: "+format+"\n", args...)
		}),
		memory: annotations.memory,
		now:    time.Now,
		detailStore: func(rig string) beads.Client {
			return beads.NewPinned(beads.ResolveBeadsDir(filepath.Join(townRoot, rig)))
		},
		rigs: townRigs,
		blocked: func(beadsDir string) ([]*beads.Issue, error) {
			return beads.NewPinned(beadsDir).Blocked()
		},
	})
	env := specDispatchEnv{
		Hold:           func() string { return dispatch.OperatorHold(townRoot) },
		FollowupBudget: followupBudgetOf,
		PendingInstall: func(now time.Time) (*installpending.Marker, error) { return pendingInstall.Pending(now) },
		Drift:          imagedrift.StoreFor(townRoot),
		StartupBackoff: func(id string) string { return dispatch.StartupBackoff(townRoot, id) },
		Candidates: func() specBoardRead {
			// A dry run writes nothing, so it reports the labeled beads as
			// held: the clear is a real retry the run would make, and a preview
			// must not leave the beads changed (gt-vaivp).
			var retry *specTimeoutRetry
			if !specDispatchDryRun {
				retry = &specTimeoutRetry{
					due: func(rigPath string) (specRetryDue, error) {
						reads.call()
						return specTimedOutRetriesIn(rigPath, time.Now())
					},
					clear:       specRetryTimedOutSling,
					respawnGate: specRespawnGateIn(townRoot),
				}
			}
			// The stale split label's drop (gt-71y4v3): its note and the label
			// write are the tick's own, so a dry run drops nothing and the
			// held list reports the stale label instead.
			var drop specSplitStaleDrop
			if splitOver > 0 && !dryRun {
				drop = specSplitStaleDropper(splitOver, false, annotations.annotate, func(id, label string) error {
					return poolBeadLabelRemove(townRoot, id, label)
				})
			}
			read := board(retry, verdicts, drop)
			annotations.observe(read)
			children = specCandidateChildren(townRoot, reads, read.Candidates, verdicts, childrenRead)
			return read
		},
		// A held tick reads the same board with no retry to clear, no memo to
		// fill, no stale label to drop and no annotation to observe, so the
		// read writes no bead; it records only the tick's quiet-rig memory.
		HoldCandidates: func() specBoardRead { return board(nil, nil, nil) },
		HoldFileOnly:   func() bool { return specOperatorHoldOnly(townRoot) },
		Verdicts:       verdicts,
		Show: func(id string) (specdispatch.Spec, error) {
			return showSpecWith(reads, id, func(id string) (*beads.Issue, error) { return showBead(townRoot, id) })
		},
		ShowFresh: func(id string) (specdispatch.Spec, error) { return showSpec(townRoot, id) },
		// The children of every candidate in one bd view per rig, read fresh
		// each tick: a child closed or added without moving its parent's row is
		// still seen by the next tick's container hold (gt-km9jt, gt-qcl61).
		Children: func(id string) ([]specdispatch.Child, error) {
			if children == nil {
				reads.call()
				return specChildren(townRoot, id)
			}
			return children(id)
		},
		// The target-claim rule's peer set comes from the guard's own pool, so a
		// sling that reuses the cached pool costs no read of its own (gt-n6jbw).
		Claims:      specClaimsMemo(townRoot),
		RigHold:     func(rig string) string { return dispatch.RigHold(townRoot, rig) },
		HeldRigHold: specHeldRigHold(townRoot),
		RevertInFlight: specRevertInFlight(townRoot, reads, reverts, func(name string) beads.Client {
			return beads.NewPinned(beads.ResolveBeadsDir(filepath.Join(townRoot, name)))
		}),
		LandingHold: specLandingHold(townRoot, reads, func(rigPath string) dispatchMRLister {
			return beads.NewPinned(beads.ResolveBeadsDir(rigPath))
		}),
		// The same seat picture `gt daemon dispatch-check` nudges from:
		// live sessions, in-flight claims, and seats mid-landing. Two
		// pictures of one pool is how the dispatcher ends up slinging into
		// a seat the nudge just called free (gt-thy6r).
		Roster:      specDispatchRoster(reads, townRoot, ts, newPoolSessionLister, func(dir string) beads.Client { return beads.New(dir) }, &snapshot, poolReconcileTownReads(townRoot)),
		RecountSeat: specRecountSeatFor(townRoot, ts.PolecatPool, newPoolSessionLister, &snapshot, time.Now),
		Annotate:    annotations.annotate,
		AddLabel: func(id, label string) error {
			return poolBeadLabelAdd(townRoot, id, label)
		},
		RemoveLabel: func(id, label string) error {
			return poolBeadLabelRemove(townRoot, id, label)
		},
		DropTimeoutRetry: func(id string) error {
			return beads.NewPinned(resolveBeadDirFromTownRoot(townRoot, id)).Update(id, beads.UpdateOptions{
				RemoveLabels:  []string{specdispatch.TimeoutLabel},
				UnsetMetadata: []string{specdispatch.TimeoutAttemptsKey},
			})
		},
		RecordLockTimeout: recordLockTimeout,
		ClearLockTimeout:  clearLockTimeout,
		RecordContention:  recordContention,
		ClearContention:   clearContention,
		DropContention:    specDropContention(townRoot),
		LockTimeoutRecorded: specLockTimeoutRecorded(func(id string) beads.Client {
			reads.call()
			return beads.New(resolveBeadDirFromTownRoot(townRoot, id))
		}),
		BranchOnOrigin: func(rig, branch string) (bool, error) {
			return polecat.BranchOnOrigin(filepath.Join(townRoot, rig), branch)
		},
		FormulaExists: func(rig, formula string) error {
			return verifyFormulaExists(formula, filepath.Join(townRoot, rig), townRoot)
		},
		Sling: func(c specCandidate, resumeBranch string, seat specdispatch.SeatChoice) (string, error) {
			// The trace starts on the job's first line, so everything the sling
			// does — the seat picture it reads, the engine's stages, the spawn's
			// seat claim and the sandbox's phases — is timed on one timeline
			// (gt-7nctk). A nil trace here would leave the pre-sling work out.
			// Each phase is also written to stderr as it ends, so a sling killed
			// at its bound leaves its phase times (gt-ojc5t3).
			trace := newSpecSlingTrace(time.Now, os.Stderr)
			var occupied func() ([]poolSession, error)
			if seats := snapshot.Load(); seats != nil {
				occupied = snapshotOccupied(*seats, poolSeatAgentFor(townRoot), func() sessionLister { return recordRoleListerFor(townRoot, newPoolSessionLister()) }, sandboxSeatDeathsFor(townRoot), time.Now)
			}
			name, err := slingSpec(townRoot, c, resumeBranch, seat, occupied, trace, docked, staleSeats.get(), townRegistry().PrefixForRig)
			slingTraces.add(specSlingTraceLine(c.Spec.ID, seat.Agent, trace, err))
			return name, err
		},
		Sleep:       time.Sleep,
		Now:         time.Now,
		Template:    template,
		Budget:      budget,
		PerTick:     perTick,
		MaxInFlight: sd.InFlightCap(),
		DryRun:      dryRun,
		// The verdict ledger the dashboard reads, under this town's runtime
		// directory (gt-8thox).
		TownRoot: townRoot,

		Reads: reads,

		Background: specDispatchBackground,
		InFlight:   inFlight,

		MaxPriority: maxPriority,
		ShapeGate:   ts.PolecatPool.GetShapeGate(),
		// The overrun box bands the reviewer's own threshold, read from the
		// rig's checkout — the tree its landings are reviewed from
		// (gt-b9j3o.4).
		OMThreshold: func(rig string) (float64, error) {
			return land.OMThreshold(filepath.Join(townRoot, rig))
		},
		Target:   targetOf,
		TownRigs: townRigs,
		// A blocker the walk reads is served from this tick's ledger when the
		// candidate's own row already read it (gt-hgt9j.12).
		BlockerRead: specBlockerRead(reads, func(id string) (*beads.Issue, error) { return showBead(townRoot, id) }),
		// The estimate-ahead pass reads the bead through this tick's ledger and
		// its comments fresh after the slings, so an estimate the sling hook
		// wrote this tick is the bead's current one (gt-hzb051).
		EstimateAheadRead: specEstimateAheadRead(reads,
			func(id string) (*beads.Issue, error) { return showBead(townRoot, id) },
			func(id string) ([]beads.Comment, error) {
				return beads.New(resolveBeadDirFromTownRoot(townRoot, id)).Comments(id)
			}),
	}
	if err := specWireStoryPoints(&env, sd, townRoot); err != nil {
		return specDispatchReport{}, err
	}
	report := runSpecDispatchCycle(env)
	report.Notices = append(report.Notices, slingTraces.notices()...)
	annotations.save()
	// A late-ids file the tick could not read or keep is reported here, as the
	// detail cache's is: stderr is discarded on a successful tick.
	if err := reads.late.err; err != nil {
		report.Errors = append(report.Errors, err.Error())
	}
	if err := reads.late.save(); err != nil {
		report.Errors = append(report.Errors, err.Error())
	}
	report.DetailsFetched, report.DetailsCached, report.DetailsUnread = details.Counts()
	// A cache the tick could not read or keep is reported here, not on stderr:
	// the daemon discards a successful tick's stderr, and a cache that silently
	// stops being saved leaves every later tick cold (gt-aaa5a).
	report.Errors = append(report.Errors, details.Errors()...)
	if taken := details.TakenOver(); taken != "" {
		report.Notices = append(report.Notices, taken)
	}
	if report.Hold == "" {
		// The slings of a background tick run after it, so they are no part of
		// its cost. The bd subprocess time is read once here, at the end of the
		// tick, so the counters hold every call the tick made (gt-d2hzix).
		bdCalls, bdTotal, bdSlowest := tickCallTime()
		report.Notices = append(report.Notices, specTickCost(reads, time.Since(start), report.SlingsRun, report.SlowestSling, bdCalls, bdTotal, bdSlowest, report.CandidatesSteps))
	}
	// The census is written for the daemon that started the tick, so it can log
	// the subprocess's calls under its own census line; a failure to write it is
	// reported rather than read as no calls (gt-139dp).
	if err := specWriteCensus(townRoot, owner, dryRun); err != nil {
		report.Errors = append(report.Errors, "bd census rows not written: "+err.Error())
	}
	return report, nil
}

// specWriteCensus writes the tick's bd census rows to the town's census file
// (dispatch.SpecCensusPath) for the daemon that started it to log. A tick run by
// hand has no owner to write for, and a dry run is not the tick whose calls the
// daemon reports, so neither writes any (gt-139dp).
func specWriteCensus(townRoot, owner string, dryRun bool) error {
	if owner == "" || dryRun {
		return nil
	}
	return beads.WriteCensusSink(dispatch.SpecCensusPath(townRoot), beads.CensusSnapshotAndReset())
}

// tickCallTime reads the bd subprocess time the tick spent, as calls, their
// total and the slowest; a test supplies a reading instead of running bd (gt-d2hzix).
var tickCallTime = beads.CallTimeSnapshotAndReset

// specTickCost is the tick's one cost line. It counts the reads the tick makes
// itself. The sling path, the pre-sling re-read and the writes are not counted.
// bdTotal is the time inside the tick's bd subprocesses, summed, so parallel calls can exceed its wall time (gt-9oo03n).
// steps is the candidates phase's own time per step, named in name order so the line reads the same from run to run (gt-3xfcel).
func specTickCost(reads *specTickReads, took time.Duration, slings int, slowest time.Duration, bdCalls int, bdTotal, bdSlowest time.Duration, steps map[string]time.Duration) string {
	line := fmt.Sprintf("tick cost: %d bd read call(s) outside the sling path in %s", reads.Calls(), took.Round(time.Millisecond))
	if bdCalls > 0 {
		line += fmt.Sprintf("; bd time summed %s in %d subprocess(es), slowest %s", bdTotal.Round(time.Millisecond), bdCalls, bdSlowest.Round(time.Millisecond))
	}
	if slings > 0 {
		line += fmt.Sprintf("; %d sling(s) in parallel, slowest %s", slings, slowest.Round(time.Millisecond))
	}
	if len(steps) > 0 {
		names := make([]string, 0, len(steps))
		for name := range steps {
			names = append(names, name)
		}
		sort.Strings(names)
		named := make([]string, 0, len(names))
		for _, name := range names {
			named = append(named, fmt.Sprintf("%s %s", name, steps[name].Round(time.Millisecond)))
		}
		line += "; candidate steps " + strings.Join(named, ", ")
	}
	return line
}

// newSpecSlingTrace starts a sling's trace and reports each phase to w as it
// ends, so a sling killed at its bound keeps the phases it completed
// (gt-p97r7p, gt-ojc5t3). The sling's report is still read from stdout.
func newSpecSlingTrace(now func() time.Time, w io.Writer) *session.SandboxTrace {
	trace := session.NewSandboxTrace(now)
	trace.ReportTo(w)
	return trace
}

// specSlingTraceLine is the line a sling that started a sandbox session adds to
// the tick's log: its phases with their durations, then how the sling ended. It
// is "" for a sling that touched no sandbox, so a tmux seat adds nothing. A
// multi-line error is summarized by failureSummary, which keeps its reason on
// the same one log line (gt-csltr, gt-g976yz).
func specSlingTraceLine(beadID, agent string, trace *session.SandboxTrace, err error) string {
	summary := trace.Summary()
	if summary == "" {
		return ""
	}
	outcome := "started"
	if err != nil {
		outcome = "error: " + failureSummary(err)
	}
	return fmt.Sprintf("sling %s seat %s: %s; outcome: %s", beadID, agent, summary, outcome)
}

// specSlingTraces collects the sling lines of one tick. The slings run in
// parallel, so it is locked, and its lines come back sorted so the log reads the
// same from run to run.
type specSlingTraces struct {
	mu    sync.Mutex
	lines []string
}

func (s *specSlingTraces) add(line string) {
	if line == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, line)
}

func (s *specSlingTraces) notices() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]string(nil), s.lines...)
	sort.Strings(out)
	return out
}

// specSandboxListTimeout bounds the one gateway listing a tick's sling eats, so
// a gateway that hangs costs the sling this read and no more.
const specSandboxListTimeout = 15 * time.Second

// specStaleSeats is a tick's one read of the gateway's sandbox listing: the
// names whose sandbox sits in a failure phase, which a sling must not draw
// (gt-zapy97). Slings run in parallel and each may retry, so the read is held
// for the tick and the stale names are logged once.
type specStaleSeats struct {
	once sync.Once
	list func(ctx context.Context) ([]sandbox.Entry, error)
	// sandboxed is false for a town that names no sandbox profile: no gateway
	// runs there, so the listing is not asked for.
	sandboxed bool
	traces    *specSlingTraces
	now       func() time.Time
	guard     *daemon.SeatNameGuard
	// recorded answers whether a seat record names a sandbox; nil holds no
	// unrecorded name (a memo built without a town).
	recorded func(sandbox string) (bool, error)
}

// newSpecStaleSeats returns the memo a tick or a background job reads its one
// listing through; sandboxed says whether the town names a sandbox profile.
func newSpecStaleSeats(traces *specSlingTraces, now func() time.Time, sandboxed bool) *specStaleSeats {
	return &specStaleSeats{list: specGatewaySandboxes, sandboxed: sandboxed, traces: traces, now: now}
}

// newTownSpecStaleSeats is newSpecStaleSeats for a town's tick, asking the
// town's seat records which stopped sandboxes have a seat behind them (gt-nk5sja).
func newTownSpecStaleSeats(townRoot string, traces *specSlingTraces, now func() time.Time, sandboxed bool) *specStaleSeats {
	s := newSpecStaleSeats(traces, now, sandboxed)
	s.recorded = func(name string) (bool, error) {
		_, ok, err := session.ReadSandboxRecord(townRoot, name)
		return ok, err
	}
	return s
}

// specTownRunsSandboxes reports whether the town names a sandbox profile, the
// only way a seat's sandbox exists in a gateway. A settings file that cannot be
// read is not a town without sandboxes: the listing is tried and its own failure
// is logged, so an unreadable file cannot silently turn the check off
// (gt-zapy97).
func specTownRunsSandboxes(townRoot string) bool {
	ts, err := config.LoadTownSettings(config.TownSettingsPath(townRoot))
	if err != nil {
		return true
	}
	return ts != nil && len(ts.Sandboxes) > 0
}

// specGatewaySandboxes is the tick's listing, bounded by
// specSandboxListTimeout through the listing the attention collector also
// reads.
func specGatewaySandboxes(ctx context.Context) ([]sandbox.Entry, error) {
	return daemon.GatewaySandboxListing(ctx, &sandbox.CLI{}, specSandboxListTimeout)
}

// get returns the guard, or nil when the listing could not be read or there is
// no gateway to ask. A failed read never holds a sling: a gateway that does not
// answer would otherwise stop every dispatch, so the tick logs the blindness
// once and slings as before (gt-zapy97).
func (s *specStaleSeats) get() *daemon.SeatNameGuard {
	s.once.Do(func() {
		if !s.sandboxed {
			return
		}
		entries, err := s.list(context.Background())
		if err != nil {
			s.traces.add("stale seat sandbox check skipped, slinging as before: " + firstErrLine(err))
			return
		}
		s.guard = daemon.NewSeatNameGuard(entries, s.now())
		for _, err := range s.guard.HoldUnrecorded(entries, s.recorded, s.now()) {
			s.traces.add(firstErrLine(err))
		}
		for _, f := range s.guard.Findings() {
			s.traces.add(f.Line())
		}
	})
	return s.guard
}

// specRosterSnapshotWith is the seat picture poolSeatSessions draws, with its
// polecat-state reads batched per rig and read through the tick's ledger, and
// the seats that read released kept beside it for the tick's slings
// (snapshotOccupied). The session lister, the store for a directory and the
// clock are passed in, so a test can run this wiring over a fake. The time it
// began is taken before any session is listed, so a session created after it
// counts as new.
func specRosterSnapshotWith(reads *specTickReads, townRoot string, pool *config.PolecatPool, lister sessionLister, storeFor func(dir string) beads.Client, now func() time.Time) (poolSeatSnapshot, error) {
	store := func(dir string) beads.Client { return reads.client(storeFor(dir)) }
	batch := newPoolSeatBatch(townRoot,
		func(rigName string) beads.Client { return store(filepath.Join(townRoot, rigName)) },
		func(bd beads.Client, id string) (*beads.Issue, error) { return bd.Show(id) })
	// The landing seats' beads are read from the batch where it already holds
	// them, so a tick with a seat mid-landing spends no town-wide read on it
	// (gt-4efmk).
	work := batch.landingWork(store(townRoot))
	return rosterSnapshotOn(batch, work, townRoot, pool, lister, now)
}

// rosterSnapshotOn is the roster read over an assembled batch: the rigs the
// seat read will ask the batch about are read at once first (readRigs), then
// the seat picture is read. It is the seam the fan-out's tests drive, so they
// read the roster the dispatcher reads rather than the batch alone (gt-0mzpm).
func rosterSnapshotOn(batch *poolSeatBatch, work poolSeatWorkFunc, townRoot string, pool *config.PolecatPool, lister sessionLister, now func() time.Time) (poolSeatSnapshot, error) {
	rigs, err := rosterRigNames(townRoot, pool)
	if err != nil {
		return poolSeatSnapshot{}, err
	}
	if err := batch.readRigs(rigs); err != nil {
		return poolSeatSnapshot{}, err
	}
	return poolSeatSnapshotWith(lister, townRoot, batch.disposition, work, pool, now)
}

// rosterRigNames names the rigs the seat picture reads: the known rigs whose
// polecat directory holds a polecat, and the known rigs a live sandbox record
// names, when the dead-hooked walk reads them, which needs the pool to own seats
// and a town to read. Those are the rigs whose batches can be read before their
// first seat is asked about; a rig with no polecat directory holds no seat the
// walk can find, so reading one spends bd calls the seat read would not have
// made (gt-0mzpm). A sandbox seat has no polecat directory in the town, so its
// record keeps its rig read (gt-qrm3vj). A record listing that fails is an
// error, never the absence of records. An unlistable rig is kept and its error
// returned with the names (gt-khp9zg, gt-vg9vyi).
func rosterRigNames(townRoot string, pool *config.PolecatPool) ([]string, error) {
	if townRoot == "" || !poolOwnsSeats(pool) {
		return nil, nil
	}
	rigs, err := knownRigNames(townRoot)
	if err != nil {
		return nil, err
	}
	records, err := specLiveSandboxRecords(townRoot)
	if err != nil {
		return nil, fmt.Errorf("listing live sandbox records: %w", err)
	}
	kept, first := rigsWithPolecatDirs(townRoot, rigs)
	// A rig a record names is read even with no polecat directory, in the
	// registry's order: its sandbox seat has none in the town, and the
	// directory filter alone would hide it (gt-qrm3vj).
	read := make(map[string]bool, len(kept)+len(records))
	for _, rig := range kept {
		read[rig] = true
	}
	for _, rec := range records {
		read[rec.Rig] = true
	}
	out := make([]string, 0, len(rigs))
	for _, rig := range rigs {
		if read[rig] {
			out = append(out, rig)
		}
	}
	return out, first
}

// rigsWithPolecatDirs returns the names in rigs whose rig holds a polecat
// directory with at least one polecat in it, in the order rigs lists them: a rig
// with no polecat directory, or one holding none, has no seat the roster's read
// can find (gt-khp9zg). The directory is listed as the read lists it
// (listPolecatDirectoryNames). A rig whose directory cannot be listed is kept,
// not dropped, and the first listing error is returned with the answer.
func rigsWithPolecatDirs(townRoot string, rigs []string) (kept []string, first error) {
	for _, rig := range rigs {
		names, err := listPolecatDirectoryNames(filepath.Join(townRoot, rig))
		if err != nil && first == nil {
			first = fmt.Errorf("listing polecats in %s: %w", rig, err)
		}
		if err != nil || len(names) > 0 {
			kept = append(kept, rig)
		}
	}
	return kept, first
}

// poolSeatSnapshotWith reads poolSeatSessionsWith through a recorder of the
// seats the disposition releases, so a tick's slings can count them free too.
func poolSeatSnapshotWith(lister sessionLister, townRoot string, disposition polecatDispositionFunc, work poolSeatWorkFunc, pool *config.PolecatPool, now func() time.Time) (poolSeatSnapshot, error) {
	at := now()
	recorded, released := releasedSeatRecorder(disposition)
	sessions, probed, err := poolSeatSessionsProbedWith(lister, townRoot, recorded, work, pool)
	if err != nil {
		return poolSeatSnapshot{}, err
	}
	return poolSeatSnapshot{sessions: sessions, released: released(), at: at, probed: probed}, nil
}

func printSpecDispatchReport(cmd *cobra.Command, r specDispatchReport) {
	w := cmd.OutOrStdout()
	if r.Hold != "" {
		fmt.Fprintf(w, "spec dispatch held: %s\n", r.Hold)
		return
	}
	summary := fmt.Sprintf("spec dispatch: %d candidate(s)", r.Candidates)
	if r.LabeledFailed > 0 {
		summary += fmt.Sprintf(", %d held by %s", r.LabeledFailed, specdispatch.DispatchFailedLabel)
	}
	fmt.Fprintf(w, "%s; roster %s; template %s\n", summary, r.Roster, r.Template)
	// The worktree probes the roster paid for, so a tick that stopped probing
	// seats no hook holds says so where its cost is read (gt-gg9hv.73). A tick
	// that read no roster has no count to report.
	if r.ProbedWorktrees != nil {
		fmt.Fprintf(w, "roster probed %d worktrees\n", *r.ProbedWorktrees)
	}
	for _, group := range []struct {
		name    string
		entries []specDispatchEntry
	}{{"dispatched", r.Dispatched}, {"refused", r.Refused}, {"planning", r.Planning}, {"skipped", r.Skipped}, {"failed", r.Failed}} {
		for _, e := range group.entries {
			fmt.Fprintf(w, "  %-10s %s\n", group.name, e.Line)
		}
	}
	for _, n := range r.Notices {
		fmt.Fprintf(w, "  %-10s %s\n", "note", n)
	}
	for _, e := range r.Errors {
		fmt.Fprintf(w, "  error      %s\n", e)
	}
}

// specRevertInFlight is the tick's RevertInFlight hook: the revert a rig's
// red-main owner has building or queued, with the bead it names read once per
// rig and bead in the tick (gt-kuax8). It is named so a test drives the hook
// the tick calls — read, cache and all — rather than only the helper behind it.
func specRevertInFlight(townRoot string, reads *specTickReads, reverts *specRevertBeads, storeFor func(rig string) beads.Client) func(rig string) *specdispatch.Revert {
	return func(rig string) *specdispatch.Revert {
		return rigRevertInFlight(townRoot, rig, func(beadID string) bool {
			return revertBeadOpen(rig, beadID, reads, reverts, storeFor)
		})
	}
}

// specLandingHold is the tick's LandingHold hook: the reason a rig's landing
// queue holds its candidates (gt-2jr9t0), read through the guard's ceiling so
// the tick and gt sling ask one question (gt-p0fst1). The lister is built from
// listerFor so a test answers the queue without a rig's beads database, and
// the read is counted on the tick's ledger. The count sits where the lister is
// built, which ceiling reaches only for a rig with a limit set: a rig with no
// limit makes no queue read and counts none (gt-3oiyx8).
func specLandingHold(townRoot string, reads *specTickReads, listerFor func(rigPath string) dispatchMRLister) func(rig string) (string, error) {
	guard := slingBackpressure{
		lister: func(rigPath string) dispatchMRLister {
			reads.call()
			return listerFor(rigPath)
		},
	}
	return func(rig string) (string, error) {
		return guard.landingHold(townRoot, rig)
	}
}

// rigRevertInFlight reads the revert a rig's red-main owner has building or
// queued from the state file the landing worker keeps for that rig
// (daemon.RedMainStatePath). A missing or unreadable file is no revert: the
// owner writes the state only while a revert is in flight, so a read error
// must not hold a rig's red-main beads out of the candidate set forever
// (gt-zkdwt). A malformed state is the same silence, by specdispatch.ParseRevert.
//
// A record whose bead is filed only holds while that bead is open: a closed
// or missing bead means the revert already finished — or never started — and
// holding on it would strand the rig (gt-wgyca). beadOpen is that question,
// passed in so a test can answer it without a rig's beads database.
func rigRevertInFlight(townRoot, rig string, beadOpen func(beadID string) bool) *specdispatch.Revert {
	if rig == "" {
		return nil
	}
	raw, err := os.ReadFile(daemon.RedMainStatePath(townRoot, rig))
	if err != nil {
		return nil
	}
	rv := specdispatch.ParseRevert(raw)
	if rv == nil || rv.Bead == "" {
		return rv
	}
	if !beadOpen(rv.Bead) {
		return nil
	}
	return rv
}

// revertBeadOpen reports whether the revert bead the state records is still
// open in the rig's beads, read once per rig and bead in the tick (gt-kuax8).
// Its complement — closed, missing, or unreadable, the last fail-open like the
// state read above — is not an open revert.
func revertBeadOpen(rig, beadID string, reads *specTickReads, reverts *specRevertBeads, storeFor func(rig string) beads.Client) bool {
	is, err := reverts.show(rig, beadID, func() (*beads.Issue, error) {
		reads.call()
		return storeFor(rig).Show(beadID)
	})
	if err != nil || is == nil {
		return false
	}
	return revertStatusOpen(is.Status)
}

// specRevertBeads is one tick's reads of the revert beads its RevertInFlight
// hook asks about, keyed by rig and bead id so repeated calls in a tick spend
// one bd read (gt-kuax8). A read that failed is not kept: the next call asks
// again.
type specRevertBeads struct {
	mu     sync.Mutex
	issues map[specRevertBeadKey]*beads.Issue
}

// specRevertBeadKey names one revert bead in the rig that holds it.
type specRevertBeadKey struct {
	rig    string
	beadID string
}

func newSpecRevertBeads() *specRevertBeads {
	return &specRevertBeads{issues: map[specRevertBeadKey]*beads.Issue{}}
}

// show returns beadID from the tick's reads, or runs read (one bd call) and
// keeps what it returned. The lock is not held across the read, which is the
// slow part.
func (r *specRevertBeads) show(rig, beadID string, read func() (*beads.Issue, error)) (*beads.Issue, error) {
	if r == nil {
		return read()
	}
	key := specRevertBeadKey{rig: rig, beadID: beadID}
	r.mu.Lock()
	is, ok := r.issues[key]
	r.mu.Unlock()
	if ok {
		return is, nil
	}
	is, err := read()
	if err != nil || is == nil {
		return is, err
	}
	r.mu.Lock()
	r.issues[key] = is
	r.mu.Unlock()
	return is, nil
}

// revertStatusOpen reports whether a revert bead's status still counts as an
// open revert. Only a closed or tombstoned bead does not.
func revertStatusOpen(status string) bool {
	return !beads.IssueStatus(strings.TrimSpace(status)).IsTerminal()
}

// specBoard reads one rig's ready board. It is a parameter of specCandidates
// rather than a package var so a test can serve a fake board without swapping
// process state (internal/testpolicy's no-global-swap).
type specBoard func(rigPath string) ([]*beads.Issue, error)

// specBoardRead is one tick's read of the ready boards: the eligible
// candidates, the ready beads the spec-dispatch-failed label is holding out of
// the queue, and the rigs whose boards could not be read.
type specBoardRead struct {
	Candidates []specCandidate
	// LabeledFailed counts the ready beads the tick found carrying
	// specdispatch.DispatchFailedLabel. They are out of the queue until the
	// label is cleared, and the count is the operator's signal that a bead is
	// stuck there (gt-q6zoo).
	LabeledFailed int
	// Skipped are the refusals of the board-carried labels
	// (specdispatch.BoardCarriedLabels): a bead the dispatcher leaves alone for
	// a reason the operator has to read, reported instead of dropped unseen
	// (gt-k1g3e). The tick appends them to its own skip lines.
	Skipped []specDispatchEntry
	// SplitHeld are the ready beads wearing the split label, which the ready
	// query filters out of the board and specReadyBoard reads apart. The tick
	// reports each one as skipped with the split route's reason, so the ledger
	// and the dashboard row for it say why no seat takes it (gt-4yq0js).
	SplitHeld []specCandidate
	// Retried names the beads whose failure label the read cleared so they could
	// be slung again (specTimedOutRetries). The tick logs them as notices.
	Retried []string
	// Notices are the lines the read itself logged: the split route's stale
	// drop reports what it did with a label there (gt-71y4v3).
	Notices []string
	// RespawnHeld names the beads a kill at the bound left labeled whose retries
	// remain but whose respawn budget is spent, so the read left them labeled
	// instead of retrying them. The tick reports them once.
	RespawnHeld []string
	// Inherited is the effective priority the inherited seam gave each blocker
	// the candidate order used (gt-6dzat3). nil when no seam was wired.
	Inherited map[string]specdispatch.Inherited
	// InheritedFailed names the rigs whose blocked list the inherited seam could
	// not read, with the error each returned. Those rigs' blockers were ordered
	// at their own priority, so the failure is carried rather than dropped.
	InheritedFailed map[string]error
	Errors          []string
}

// specCandidates reads every operational rig's ready work beads and keeps the
// eligible ones, ordered across rigs. A rig whose board cannot be read is
// reported and skipped; the rest still dispatch. maxPriority is the operator's
// ceiling on a candidate's priority number — the same value the per-candidate
// re-check uses.
func specCandidates(townRoot string, maxPriority int, board specBoard) specBoardRead {
	return specCandidatesWith(townRoot, maxPriority, board, IsRigParkedOrDocked)
}

// quietSkip is the quiet-rig answer for the scan's skip seam (gt-qw374d): nil
// when heads is nil, so a tick with no hashes reads every rig, and nil when
// memory is nil, so an unwired memory never skips a rig. Otherwise the skip
// answers memory.rigQuiet for each rig under heads, as of now.
func quietSkip(memory *specAnnotated, heads map[string]beadsql.RigHash, now time.Time) func(rig string) bool {
	if heads == nil || memory == nil {
		return nil
	}
	return func(rig string) bool {
		return memory.rigQuiet(rig, heads, now)
	}
}

// recordRigRead writes one rig's board read into the quiet-rig memory: the hashes
// the tick held for the rig, the time of the read and the number of ready beads it
// listed (an upper bound on its candidates, so a rig with one is never quiet), so the next tick can ask memory.rigQuiet (gt-pa5zu3). It writes nothing
// for a nil memory, which has nowhere to write, and for nil hashes, where
// noteRigRead would store an empty hash for a rig the tick holds none for
// (gt-mr74gi), and for a rig absent from heads, which would store the same empty
// hash (gt-314i6w). The tick's board closure calls it after each ready read.
func recordRigRead(memory *specAnnotated, heads map[string]beadsql.RigHash, rig string, candidates int, at time.Time) {
	if memory == nil || heads == nil {
		return
	}
	hash, ok := heads[rig]
	if !ok {
		return
	}
	memory.noteRigRead(rig, hash, at, candidates)
}

// specTickHeads is the tick's one read of the rigs' hashes (gt-mery73): the
// hashes rigHeads answers when store answers SQLCSV, and nil when it cannot. A
// failed read logs the unreadable line and returns nil, which quietSkip reads
// as no hashes, so every rig is read rather than skipped on hashes the tick does
// not hold. A store that does not answer SQLCSV has no heads to read and returns
// nil with no line.
func specTickHeads(townRoot string, rigs []string, store any, logf func(string, ...any)) map[string]beadsql.RigHash {
	reader, ok := store.(sqlReader)
	if !ok {
		return nil
	}
	heads, err := rigHeads(townRoot, rigs, reader)
	if err != nil {
		logf("rig heads unreadable: %v; reading every rig", err)
		return nil
	}
	return heads
}

// newTickHeads is the tick's hold on its rigs' hashes (gt-wdpcy8): the first call
// runs read, and every later call in the tick answers what it gave, so the hashes
// are read once however many board reads the tick takes. A read that gave nothing
// is held as nothing and is not asked again: a tick that could not read the
// hashes reads every rig rather than asking the store a second time.
func newTickHeads(read func() map[string]beadsql.RigHash) func() map[string]beadsql.RigHash {
	var once sync.Once
	var heads map[string]beadsql.RigHash
	return func() map[string]beadsql.RigHash {
		once.Do(func() { heads = read() })
		return heads
	}
}

// specTickHeadsHold is the tick's one read of the rigs' hashes, held for every
// board read in the tick: the first call reads through the first rig that is not
// on the tracker (every rig database answers the one statement), later calls
// answer the same map. A tracker rig answers no SQLCSV, so it cannot carry the
// read. A town with no rigs, or none off the tracker, holds nil with no read. A
// store with no SQLCSV yields nil with no log line, on purpose: gt-mery73 says
// "nil without a line when the store has no SQLCSV".
func specTickHeadsHold(townRoot string, rigs []string, stores slingStores, logf func(string, ...any)) func() map[string]beadsql.RigHash {
	return newTickHeads(func() map[string]beadsql.RigHash {
		for _, rig := range rigs {
			if onTracker, err := beads.RigOnTracker(townRoot, rig); err == nil && !onTracker {
				return specTickHeads(townRoot, rigs, stores.pinnedAt(filepath.Join(townRoot, rig)), logf)
			}
		}
		return nil
	})
}

// specTickBoardDeps is what the tick's board closure works through: production
// passes the real reads and a test passes counting ones.
type specTickBoardDeps struct {
	townRoot    string
	maxPriority int
	reads       *specTickReads
	// ready reads one rig's ready beads; rigStatus says whether the rig is parked
	// or docked.
	ready     func(rigPath string) ([]*beads.Issue, error)
	rigStatus func(townRoot, rigName string) (bool, string)
	// heads is the tick's held hashes and memory the quiet-rig memory: a rig the
	// memory calls quiet under those hashes is not read.
	heads  func() map[string]beadsql.RigHash
	memory *specAnnotated
	now    func() time.Time
	// detailStore opens a rig's store for the candidates' details.
	detailStore func(rig string) beads.Client
	// rigs are the town's rigs, the set the inherited seam reads a blocked
	// list from each tick.
	rigs []string
	// blocked reads one beads directory's blocked list; production is bd's
	// Blocked, a test counts the reads.
	blocked func(beadsDir string) ([]*beads.Issue, error)
}

// specTickBoard builds the board closure the tick and a held tick both take
// (gt-wdpcy8, gt-j9pew3): each read takes the held hashes and passes the quiet-rig
// answer over them to the scan as its skip, so a rig the memory calls quiet gets
// no ready read; each ready read that succeeds is recorded in that memory.
//
// What a skipped rig can miss: rigQuiet answers true only when the rig's head and
// working hashes are both present and equal to the memory's, the memory's last read
// found no candidate and that read is under five minutes old; nil hashes or a nil
// memory skip nothing. So the worst case is a rig whose readiness changed with no
// change to its own database (a deferral date passing, a blocker closing in
// another rig): it waits up to five minutes for its next read.
//
// The candidate order takes the inherited seam over every rig's blocked list
// (gt-4cpx5s): the seam reads all of dp.rigs, including a board with no candidate.
// A rig whose hashes still hold and whose stored list is under five minutes old
// gets that list instead of a blocked call (gt-bbtsi4, through reusedBlockedReader).
// Its opener is its own, as detailStore's is; the ready board keeps no handle to share.
func specTickBoard(dp specTickBoardDeps) func(retry *specTimeoutRetry, memo *specCandidateVerdicts, drop specSplitStaleDrop) specBoardRead {
	return func(retry *specTimeoutRetry, memo *specCandidateVerdicts, drop specSplitStaleDrop) specBoardRead {
		heads := dp.heads()
		skip := quietSkip(dp.memory, heads, dp.now())
		read := specCandidatesDropping(dp.townRoot, dp.maxPriority, func(rigPath string) ([]*beads.Issue, error) {
			dp.reads.call()
			issues, err := dp.ready(rigPath)
			// The hashes are the ones held before the rig was read, so a change
			// during the read shows on the next tick (gt-eu5n6o). A failed or
			// partial read records nothing. Every rigPath is the town root joined
			// with the rig's name, which is the key heads carries.
			if err == nil {
				recordRigRead(dp.memory, heads, filepath.Base(rigPath), len(issues), dp.now())
			}
			return issues, err
		}, dp.rigStatus, retry, drop, skip, inheritedSeam(dp.rigs, reusedBlockedReader(dp.memory, heads, dp.now, inheritedBlockedReader(dp.townRoot, dp.blocked))))
		return specBoardDetails(dp.reads, dp.detailStore, read, memo)
	}
}

// specCandidatesWith is specCandidates with the rig's park-and-dock check
// passed in, so a test can hand the read a verdict bd cannot be made to give
// (gt-6d06g).
func specCandidatesWith(townRoot string, maxPriority int, board specBoard, rigStatus func(townRoot, rigName string) (bool, string)) specBoardRead {
	return specCandidatesRetrying(townRoot, maxPriority, board, rigStatus, nil, nil)
}

// specCandidatesRetrying is specCandidatesWith plus retry, the read of a rig's
// beads a killed-at-its-bound sling left labeled and whose retries remain: the
// tick slings such a bead again instead of waiting for a person (gt-vaivp).
//
// skip is the quiet-rig seam (gt-w2xa0f): the last parameter, with exactly this
// type. nil means every rig is read, as before. A rig skip answers true for gets
// no board read at all, so the board is not asked for its beads (gt-svzybb). The
// board read carries that rig's split-held list, and a rig with no candidate is
// never re-read for its full beads, so such a rig gets no split-held or duplicate
// read either (gt-rd87eq).
func specCandidatesRetrying(townRoot string, maxPriority int, board specBoard, rigStatus func(townRoot, rigName string) (bool, string), retry *specTimeoutRetry, skip func(rig string) bool) specBoardRead { //nolint:unparam // no production caller passes a non-nil skip yet; the quiet-rig memory connects it
	return specCandidatesDropping(townRoot, maxPriority, board, rigStatus, retry, nil, skip, nil)
}

// specCandidatesDropping is specCandidatesRetrying with drop, the tick's
// removal of a split label the bead's own estimate has outlived (gt-71y4v3).
// The drop runs before the bead is classified, so a stale bead is a candidate
// of this tick like any other and a label that is not stale stays held as
// before. nil drops nothing, which is what a tick that must write nothing and
// a test that reads the board alone pass. skip is applied before the board is
// read, so a skipped rig's beads are never asked for (gt-svzybb).
//
// inherited is the inherited-priority seam (gt-6dzat3): it answers each
// blocker's effective priority and the rigs it could not read. The candidates
// are ordered at the better of their own priority and the inherited one. nil
// means no inheritance, which orders exactly as before.
func specCandidatesDropping(townRoot string, maxPriority int, board specBoard, rigStatus func(townRoot, rigName string) (bool, string), retry *specTimeoutRetry, drop specSplitStaleDrop, skip func(rig string) bool, inherited func() (map[string]specdispatch.Inherited, map[string]error)) specBoardRead {
	var read specBoardRead
	names, err := knownRigNames(townRoot)
	if err != nil {
		read.Errors = []string{err.Error()}
		return read
	}
	var specs []specdispatch.Spec
	rigOf := map[string]string{}
	updatedAt := map[string]string{}
	depCount := map[string]int{}
	labeled := map[string]bool{}
	// skipped counts the rigs the skip seam answered for, so the tick says the
	// board was not read for them rather than passing their absence in silence
	// (gt-i3wvfv).
	skipped := 0
	for _, name := range names {
		rigPath := filepath.Join(townRoot, name)
		if _, err := os.Stat(rigPath); err != nil {
			continue
		}
		// The rig is held either way, but an unverified rig is reported: its
		// park state could not be read, so the tick log has to say the rig was
		// held for lack of a verdict, not that it is parked (gt-6d06g).
		if blocked, why := rigStatus(townRoot, name); blocked {
			if why == sling.RigStatusUnverified {
				read.Errors = append(read.Errors, fmt.Sprintf("%s: rig status unverified, not dispatching", name))
			}
			continue
		}
		if !hasBeadsDatabase(beads.ResolveBeadsDir(rigPath)) {
			continue
		}
		if skip != nil && skip(name) {
			skipped++
			continue
		}
		issues, err := board(rigPath)
		if err != nil {
			read.Errors = append(read.Errors, fmt.Sprintf("%s: %v", name, err))
			// A partial board keeps its ready rows; any other failure holds the
			// rig out of this tick.
			var partial *specPartialBoardError
			if !errors.As(err, &partial) {
				continue
			}
		}
		// The rig's retry set is read on the first labeled bead the board
		// holds, once: a rig whose board holds none pays nothing for it.
		var retries specRetryDue
		var retryErr error
		probed := false
		for _, issue := range issues {
			s := specFromIssue(issue)
			// A bead the failed label is holding is counted, not taken: the
			// count is what the health line surfaces, and Eligible would drop
			// it from candidacy anyway (gt-q6zoo). A bead slung again after the
			// read cleared its label is a candidate of this tick.
			if s.HasLabel(specdispatch.DispatchFailedLabel) {
				if retry != nil && !probed {
					probed = true
					retries, retryErr = retry.due(rigPath)
					// A bead whose contention schedule could not be read is not
					// in the retry set; the line says which and why, so the hold
					// is an answer the operator can act on rather than a silent
					// absence (gt-5udj56).
					read.Errors = append(read.Errors, retries.Errors...)
					if retryErr != nil {
						read.Errors = append(read.Errors, fmt.Sprintf("%s: cannot tell which labeled beads the dispatcher may retry: %v", name, retryErr))
					}
				}
				// A retry set that could not be read is no answer: only a bead
				// the set names is slung again, so a failed read holds every
				// labeled bead out rather than retrying on a guess.
				if retryErr != nil || retry == nil || !retries.Due[s.ID] {
					labeled[s.ID] = true
					continue
				}
				if retry.respawnGate != nil {
					held, warnings := retry.respawnGate(s.ID)
					read.Errors = append(read.Errors, warnings...)
					if held {
						labeled[s.ID] = true
						read.RespawnHeld = append(read.RespawnHeld, s.ID)
						continue
					}
				}
				contended := s.HasLabel(specdispatch.ContentionLabel)
				if err := retry.clear(rigPath, s.ID); err != nil {
					read.Errors = append(read.Errors, fmt.Sprintf("%s: %v", s.ID, err))
					labeled[s.ID] = true
					continue
				}
				// The row was read with the labels on it and the store no
				// longer carries them: the failed label holds a bead out, and a
				// contention bead's clear removes its own label beside it.
				s.Labels = slices.DeleteFunc(s.Labels, func(l string) bool {
					return l == specdispatch.DispatchFailedLabel || l == specdispatch.ContentionLabel
				})
				if contended {
					read.Retried = append(read.Retried, fmt.Sprintf("%s: cleared %s and %s for a retry of a contention pause that is over", s.ID, specdispatch.DispatchFailedLabel, specdispatch.ContentionLabel))
				} else {
					read.Retried = append(read.Retried, fmt.Sprintf("%s: cleared %s for a retry of a sling killed at its bound", s.ID, specdispatch.DispatchFailedLabel))
				}
			}
			// A split label the bead's own estimate has outlived is stale: a
			// bird re-estimated the bead under the trigger and left the label,
			// which now holds the bead off the board for no reason (gt-07z6ay).
			// The drop leaves the route's note and takes the label off before
			// the bead is classified, so a stale bead is offered to this tick's
			// candidate scan; a label that is not stale, and one whose drop
			// failed, stays on and the bead stays held (gt-71y4v3).
			if drop != nil && s.HasLabel(specdispatch.SplitLabel) && specdispatch.NotWorkBead(s) == "" {
				dropped, line, dropErr := drop(issue)
				if line != "" {
					read.Notices = append(read.Notices, line)
				}
				if dropErr != nil {
					read.Errors = append(read.Errors, fmt.Sprintf("%s: %v", s.ID, dropErr))
				}
				if dropped {
					s.Labels = slices.DeleteFunc(s.Labels, func(l string) bool { return l == specdispatch.SplitLabel })
				}
			}
			// The split route's record is reported as the route's own hold
			// rather than as one more excluded label: its reason names the
			// estimate and the trigger, which is what the dashboard's row for
			// the bead shows. It is read before Eligible because Eligible
			// refuses the label and names neither, and only for the beads the
			// ready board carries: an epic or a bookkeeping record wears the
			// label without ever having been the dispatcher's work (gt-4yq0js).
			if s.HasLabel(specdispatch.SplitLabel) && specdispatch.NotWorkBead(s) == "" {
				read.SplitHeld = append(read.SplitHeld, specCandidate{Spec: s, Rig: name, UpdatedAt: issue.UpdatedAt, DepCount: issue.DependencyCount})
				continue
			}
			// The ready board is a snapshot: the full bead is re-read before
			// any decision. A refusal is dropped here, and a refusal of a
			// board-carried label is reported instead: the operator's label is
			// what holds the bead, so the tick log and the dry run say so
			// rather than leaving the bead an unexplained absence (gt-k1g3e).
			// A type refusal is reported too, for the same reason: the operator
			// filed the bead expecting a seat (gt-jr5elm). So is a live READY
			// TO LAND block with no excluded label, so a withdrawn submission
			// is not an unexplained absence (gt-sm6ds0). A backlog priority
			// refusal is not, or it would print a line for every backlog bead on
			// every tick.
			if ok, why := specdispatch.Eligible(s, maxPriority); !ok {
				if specdispatch.BoardCarried(s) || specdispatch.ReportableRefusal(s) {
					read.Skipped = append(read.Skipped, specDispatchEntry{Bead: s.ID, Rig: name, Line: fmt.Sprintf("%s: %s (%s)", s.ID, specdispatch.SkipNotEligible, why)})
				}
				continue
			}
			if _, dup := rigOf[s.ID]; dup {
				continue
			}
			rigOf[s.ID] = name
			updatedAt[s.ID] = issue.UpdatedAt
			depCount[s.ID] = issue.DependencyCount
			specs = append(specs, s)
		}
	}
	var eff map[string]specdispatch.Inherited
	if inherited != nil {
		eff, read.InheritedFailed = inherited()
	}
	specdispatch.OrderWith(specs, eff)
	read.Inherited = eff
	read.Candidates = make([]specCandidate, 0, len(specs))
	for _, s := range specs {
		read.Candidates = append(read.Candidates, specCandidate{Spec: s, Rig: rigOf[s.ID], UpdatedAt: updatedAt[s.ID], DepCount: depCount[s.ID]})
	}
	read.LabeledFailed = len(labeled)
	if skipped > 0 {
		read.Notices = append(read.Notices, fmt.Sprintf("%d quiet rig(s) skipped this tick, not read for their beads", skipped))
	}
	// A rig whose blocked list the inherited seam could not read ordered its
	// blockers at their own priority, which looks like a successful read. Name
	// the rig and the error, sorted by rig so the tick log reads the same
	// however the seam's map iterates (gt-x64phi), and pass the error through
	// firstErrLine, the formatter the tick's other read-error lines use, so a
	// multi-line read failure names its first line only (gt-a6xfgr).
	for _, rig := range slices.Sorted(maps.Keys(read.InheritedFailed)) {
		read.Notices = append(read.Notices, fmt.Sprintf("priority inheritance unavailable for %s: %s", rig, firstErrLine(read.InheritedFailed[rig])))
	}
	return read
}

// specRetryDue is the retry probe's answer: Due names the beads the dispatcher
// may sling again, and Errors names the labeled beads whose contention schedule
// could not be read, which stay held rather than being retried on a guess.
type specRetryDue struct {
	Due    map[string]bool
	Errors []string
}

// specTimeoutRetry is the read's answer for beads a failed sling left labeled:
// due names, in one list call per rig, the beads the dispatcher retries by
// itself — a kill at the bound with a retry left (gt-vaivp) or a spent
// contention schedule whose pause has passed (gt-5udj56) — and clear removes
// one such bead's labels so it can be slung again. Both are passed in, so a
// test drives the decision and the write without a live bd. nil retries
// nothing and leaves every labeled bead held.
type specTimeoutRetry struct {
	due   func(rigPath string) (specRetryDue, error)
	clear func(rigPath, beadID string) error
	// respawnGate settles the bead's submitted round, then reports whether its
	// respawn budget is still spent. A held bead is not retried: the spawn would
	// refuse it after the sling had paid for its duplicate check and seat
	// decision, and the label stays until a person resets the count (gt sling
	// respawn-reset). warnings are what the settle could not do; the read
	// reports them, since the gate prints nothing. nil holds no bead back.
	respawnGate func(beadID string) (held bool, warnings []string)
}

// specTimedOutRetriesIn is the retry probe over the rig's own store.
func specTimedOutRetriesIn(rigPath string, now time.Time) (specRetryDue, error) {
	return specTimedOutRetriesFrom(beads.NewPinned(beads.ResolveBeadsDir(rigPath)), now)
}

// specTimedOutRetriesFrom is specTimedOutRetriesIn over a store the caller
// supplies, so a test runs the probe against a fake instead of a live bd.
//
// The probe reads the beads the failed label holds, in one list call, and
// answers which of them the dispatcher may sling again: a sling killed at its
// bound while a retry remains (gt-vaivp), or a spent contention schedule whose
// pause has passed (gt-5udj56). A contention record that cannot be read leaves
// its bead held, and the line saying so goes to the caller's log: a schedule
// nothing can trust is never retried blind.
func specTimedOutRetriesFrom(b beads.Client, now time.Time) (specRetryDue, error) {
	issues, err := b.List(beads.ListOptions{
		Labels: []string{specdispatch.DispatchFailedLabel},
		Limit:  0,
	})
	if err != nil {
		return specRetryDue{}, fmt.Errorf("listing the beads a failed sling left labeled: %w", err)
	}
	retries := specRetryDue{Due: make(map[string]bool, len(issues))}
	for _, issue := range issues {
		if _, retry := specdispatch.RetryAfterTimeout(issue.Labels, issue.Metadata); retry {
			retries.Due[issue.ID] = true
			continue
		}
		if !slices.Contains(issue.Labels, specdispatch.ContentionLabel) {
			continue
		}
		rec, recorded := specdispatch.ContentionRecord(issue.Metadata)
		if !recorded || rec.Spent {
			retries.Errors = append(retries.Errors, fmt.Sprintf("%s: the contention schedule cannot be read, so the bead stays held", issue.ID))
			continue
		}
		if specdispatch.ContentionPauseOver(rec, now) {
			retries.Due[issue.ID] = true
		}
	}
	return retries, nil
}

// specRetryTimedOutSling clears the labels a failed sling left on a bead the
// dispatcher retries by itself. A bead killed at its bound loses the failed
// label; the timeout label and the kill count stay, so the next kill counts on
// from them (gt-vaivp). A bead held under an exhausted contention schedule (a
// readable record whose window has passed) loses both that label and the failed
// one, and the schedule goes with them: its pause is over, so the bead starts
// its next run as if it had never contended (gt-5udj56). The caller passes a
// contention bead only once its readable record's retry time has passed; a
// record that cannot be read stays held and is not cleared here.
func specRetryTimedOutSling(rigPath, beadID string) error {
	return specRetryTimedOutSlingFrom(beads.NewPinned(beads.ResolveBeadsDir(rigPath)), beadID)
}

// specRetryTimedOutSlingFrom is specRetryTimedOutSling over a store the caller
// supplies, so a test runs the clear against a fake instead of a live bd. The
// bead is read first, so what the clear removes is what it wears now rather
// than what the probe saw a write earlier. A bead that cannot be read is an
// error, and the caller leaves its labels on.
func specRetryTimedOutSlingFrom(b beads.Client, beadID string) error {
	issue, err := b.Show(beadID)
	if err != nil {
		return fmt.Errorf("reading the bead to retry: %w", err)
	}
	if issue == nil {
		return fmt.Errorf("reading the bead to retry: no bead %s", beadID)
	}
	if !slices.Contains(issue.Labels, specdispatch.ContentionLabel) {
		if err := b.Update(beadID, beads.UpdateOptions{RemoveLabels: []string{specdispatch.DispatchFailedLabel}}); err != nil {
			return fmt.Errorf("clearing the failed label: %w", err)
		}
		return nil
	}
	if err := b.Update(beadID, beads.UpdateOptions{
		RemoveLabels: []string{specdispatch.DispatchFailedLabel, specdispatch.ContentionLabel},
		UnsetMetadata: []string{
			specdispatch.ContentionFirstKey,
			specdispatch.ContentionAttemptsKey,
			specdispatch.ContentionRetryAtKey,
		},
	}); err != nil {
		return fmt.Errorf("clearing the contention retry: %w", err)
	}
	return nil
}

// specRespawnGateIn answers specTimeoutRetry.respawnGate from the town's respawn
// state: the same count the spawn refuses on (admitSlingRespawn), so a bead the
// spawn would refuse is not slung to be refused.
func specRespawnGateIn(townRoot string) func(beadID string) (bool, []string) {
	return specRespawnGateFrom(slingStores{}, townRoot)
}

// specRespawnGateFrom is specRespawnGateIn over the stores the caller supplies,
// so a test runs the gate against a fake instead of a live bd.
//
// The spawn discounts the rounds behind a bead's newest submission before it
// reads the limit (admitSlingRespawn); a gate that read the count bare would
// hold a rework bead whose last round submitted, which the sling would have
// admitted (gt-gil3z). The settle writes: it clears the count the next sling
// would clear anyway, and the retry this gate admits is that sling. Because
// the gate settles before it reads, it is named for that, not for the limit.
func specRespawnGateFrom(stores slingStores, townRoot string) func(beadID string) (bool, []string) {
	return func(beadID string) (bool, []string) {
		_, warnings := clearRespawnForSubmittedRound(stores, townRoot, beadID)
		return polecat.ShouldBlockRespawn(townRoot, beadID), warnings
	}
}

// specRespawnHeldNotice is the tick's one line for the beads a kill at the
// bound left labeled whose respawn budget is spent: they are not slung again
// until a person resets the count. "" when there are none.
func specRespawnHeldNotice(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	return fmt.Sprintf("%d bead(s) held by the respawn limit, not retried: %s; reset with gt sling respawn-reset <bead> once the cause is fixed",
		len(ids), strings.Join(ids, " "))
}

// specBoardDetails fills the two things a board row cannot: the design the lint
// reads, which a row may leave out, and the blocking edges the admission check
// runs sling.Admit on, which a row never carries (gt-ndad8). The rig's own
// store answers both, with one ShowMultiple per rig over the candidates that
// need them — never one show per candidate (gt-bqj8q). A design the row already
// carries is kept as it is; the edges are the read's, because a row that says
// nothing about dependencies is not a row that says there are none.
//
// A candidate the memory remembers needs no design: its shape and label verdict
// are served. One with no blocking edge (dependency_count 0, most of the board)
// reads nothing. One with an edge is read in full like a fresh candidate: a
// blocker that closes or reopens, or an edge swapped for another of the same
// count, moves neither the dependent's row nor its dependency_count, so the
// edges are never remembered (gt-km9jt, gt-qcl61).
//
// A candidate the read does not answer is dropped with its error: the edges are
// unread, and a bead with no list is not a bead with no blockers (gt-o70a9). It
// waits for the next tick rather than dispatching blind.
//
// A candidate the board itself refuses — an excluded label, a status, an
// assignee — costs no read once its unchanged row's refusal is known: it is
// never slung, so it needs neither the design nor the edges.
func specBoardDetails(reads *specTickReads, storeFor func(rig string) beads.Client, read specBoardRead, verdicts *specCandidateVerdicts) specBoardRead {
	var fresh []int
	for i, c := range read.Candidates {
		if verdicts.refused(c) {
			continue
		}
		if _, ok := verdicts.lookUp(c); ok && c.DepCount == 0 {
			continue
		}
		fresh = append(fresh, i)
	}
	var rigs []string
	byRig := map[string][]int{}
	for _, i := range fresh {
		rig := read.Candidates[i].Rig
		if _, seen := byRig[rig]; !seen {
			rigs = append(rigs, rig)
		}
		byRig[rig] = append(byRig[rig], i)
	}
	dropped := map[int]bool{}
	for _, rig := range rigs {
		idx := byRig[rig]
		ids := make([]string, 0, len(idx))
		for _, i := range idx {
			ids = append(ids, read.Candidates[i].Spec.ID)
		}
		issues, err := reads.client(storeFor(rig)).ShowMultiple(ids)
		for _, i := range idx {
			id := read.Candidates[i].Spec.ID
			issue := issues[id]
			if issue == nil {
				dropped[i] = true
				reason := "not found"
				if err != nil {
					reason = firstErrLine(err)
				}
				read.Errors = append(read.Errors, fmt.Sprintf("%s: cannot read design and blockers: %s", id, reason))
				continue
			}
			if read.Candidates[i].Spec.Design == "" {
				read.Candidates[i].Spec.Design = issue.Design
			}
			read.Candidates[i].Blockers = issue.Dependencies
		}
	}
	if len(dropped) == 0 {
		return read
	}
	kept := make([]specCandidate, 0, len(read.Candidates)-len(dropped))
	for i, c := range read.Candidates {
		if !dropped[i] {
			kept = append(kept, c)
		}
	}
	read.Candidates = kept
	return read
}

// specReadyOptions is the dispatcher's board query: unassigned work beads,
// with the dispatcher's exclusions and the town's non-dispatchable families
// filtered server-side, unlimited. The retired label spec and type feature are
// not queried on (gt-mmsr2); the non-work types (an epic, the runtime
// families) are excluded instead, so the board holds work beads only.
//
// A board-carried label is deliberately not among the server-side exclusions:
// the board must carry the beads it holds so the tick can count them and name
// them in its skip line, and the health line can show the count (gt-q6zoo,
// gt-k1g3e). Eligible still keeps them out of the candidate set.
//
// The count is read from this board, not a second query, because bd ready
// --json hydrates each issue's labels array. The notes in internal/cmd/ready.go
// and internal/beads about `bd ready --json` carrying no labels describe the
// store-backed readers, which build their issue list from the store and never
// see this JSON. A live board captured 2026-10-02 with these exact filters
// carried labels on 61 of 72 issues (every issue that has any), and
// TestCapturedSpecBoardCarriesLabels pins the shape against a captured board
// whose labeled bead is the one the dispatcher itself labeled.
func specReadyOptions() beads.ReadyOptions {
	exclude := append([]string(nil), constants.NonDispatchableBeadLabels...)
	exclude = append(exclude, specdispatch.ReadyQueryLabels()...)
	return beads.ReadyOptions{
		Unassigned:    true,
		ExcludeLabels: exclude,
		ExcludeTypes:  specdispatch.NonWorkBeadTypes(),
		Limit:         0,
	}
}

// specReadyBoard runs the ready query in one rig, against the rig's own
// database. beads.NewPinned pins BEADS_DIR to the database resolved from that
// rig whatever database the tick's environment names, forces the read
// read-only, asks bd's stale-read bypass when the installed bd takes it, and
// carries bd's stderr into a failure.
// TestReadyFilteredCarriesThePinnedReadOnlyPolicy pins that policy on the
// ReadyFiltered query the dispatcher sends.
func specReadyBoard(rigPath string) ([]*beads.Issue, error) {
	return specReadyBoardFrom(beads.NewPinned(beads.ResolveBeadsDir(rigPath)))
}

// specReadyBoardFrom is specReadyBoard's answer for a given store. A board bd
// reports as cut is read as a partial board: the tick acts on what it got, and
// the sentinel says only that there may be more rows.
//
// The answer carries the rig's open beads wearing the split label as well. The
// ready query filters that label server-side (gt-q6zoo), so without this read
// the tick never sees a bead the split route holds and writes no skip line for
// it: the dashboard's ready row for it keeps the shape the lint gave it, with
// no reason anywhere saying why no seat takes it (gt-4yq0js). A split read that
// fails returns the ready rows with a specPartialBoardError: the rows are still
// the board, and the caller reports the failure beside them.
func specReadyBoardFrom(store beads.Client) ([]*beads.Issue, error) {
	issues, err := store.ReadyFiltered(specReadyOptions())
	var truncated *beads.ErrReadyTruncated
	if err != nil && !errors.As(err, &truncated) {
		return issues, err
	}
	return specMergeSplitHeld(store, issues)
}

// specMergeSplitHeld adds the rig's open split-label beads to a ready board
// that was read from another source, skipping any bead the board already
// carries. A split read that fails returns the board with a
// specPartialBoardError.
func specMergeSplitHeld(store beads.Client, ready []*beads.Issue) ([]*beads.Issue, error) {
	held, err := specSplitHeldFrom(store)
	if err != nil {
		return ready, &specPartialBoardError{err: err}
	}
	// A label that lands between the two reads puts the bead on both: the ready
	// row was read without it, and the split list with it. The split list is
	// the later read, so the bead is reported as the route holds it, once.
	onBoard := make(map[string]bool, len(ready))
	for _, issue := range ready {
		onBoard[issue.ID] = true
	}
	for _, issue := range held {
		if !onBoard[issue.ID] {
			ready = append(ready, issue)
		}
	}
	return ready, nil
}

// specPartialBoardError is a board whose ready rows were read and whose split
// list was not. The ready query filters the split label, so none of those rows
// is a held bead, and Eligible refuses the label on the candidate path too: the
// rows are dispatched, and the failure is reported beside them.
type specPartialBoardError struct{ err error }

func (e *specPartialBoardError) Error() string { return e.err.Error() }

func (e *specPartialBoardError) Unwrap() error { return e.err }

// specSplitHeldFrom lists the rig's open beads wearing the split label: the
// beads a person or bird cut, whose work lives on the children (hq-et8bc). They
// are read apart from the ready query because that query filters the label, and
// the tick reports each one as skipped with the route's own reason. A closed
// split parent is the split's record and not work waiting on a seat, so it is
// left out.
func specSplitHeldFrom(store beads.Client) ([]*beads.Issue, error) {
	issues, err := store.List(beads.ListOptions{Label: specdispatch.SplitLabel, Status: "open", Limit: 0})
	if err != nil {
		return nil, fmt.Errorf("listing the beads the split route holds: %w", err)
	}
	return issues, nil
}

// annotateSpecOnce adds text as a comment unless the bead already carries a
// comment starting with key, so a bead the dispatcher refuses every tick is
// annotated once. A comment list that cannot be read is an error, not "no
// comments": writing on a guess would repeat the note every tick.
func annotateSpecOnce(b beads.Client, beadID, key, text string) error {
	_, err := annotateSpecWrote(b, beadID, key, text)
	return err
}

// annotateSpecWrote is annotateSpecOnce saying whether it added the comment.
func annotateSpecWrote(b beads.Client, beadID, key, text string) (bool, error) {
	comments, err := b.Comments(beadID)
	if err != nil {
		return false, fmt.Errorf("reading comments: %w", err)
	}
	if hasCommentWithPrefix(comments, key) {
		return false, nil
	}
	if err := b.AddComment(beadID, text); err != nil {
		return false, err
	}
	return true, nil
}

func hasCommentWithPrefix(comments []beads.Comment, key string) bool {
	key = strings.TrimSpace(key)
	for _, c := range comments {
		if strings.HasPrefix(strings.TrimSpace(c.Text), key) {
			return true
		}
	}
	return false
}

// specSlingParams is the sling a spec dispatch makes. The agent is explicit; a
// failed dispatch leaves the bead unassigned for the next tick; and every
// dispatch carries the host-safety instruction. A non-empty resumeBranch is
// the gt sling --branch a recovered bead's surviving work resumes on.
//
// A bead that declares its own formula (gt-j5cr2) is slung with that formula,
// and its variables; the rig's default formula applies to every other bead.
func specSlingParams(townRoot, beadsDir, formula string, c specCandidate, resumeBranch string, seat specdispatch.SeatChoice) SlingParams {
	if c.Run.Declared() {
		formula = c.Run.Formula
	}
	return SlingParams{
		BeadID:           c.Spec.ID,
		RigName:          c.Rig,
		FormulaName:      formula,
		Vars:             c.Run.Vars,
		Agent:            seat.Agent,
		ResumeBranch:     resumeBranch,
		Args:             specdispatch.HostSafetyPrompt,
		FormulaFailFatal: true,
		CallerContext:    specDispatchCallerLabel,
		NoBoot:           true,
		// The tick slings every ready bead it reaches, overlapping or not, so the
		// sling-time guard admits an overlap rather than refusing it (gt-e1ufo).
		AdmitOverlap: true,
		TownRoot:     townRoot,
		BeadsDir:     beadsDir,
	}
}

// slingSpec dispatches one clean spec through the shared rig-dispatch path.
// The agent is explicit, so it wins over the bead's route:* labels in the
// pool; the pool still enforces its own caps and may refuse. occupied, when
// set, is the seat occupancy read the pool decision uses (the tick's
// snapshot); nil reads the town. trace times every stage of the sling, from the
// seat picture it reads to the end of the session start; nil times nothing.
// docked is the tick's memo of the rigs' docked labels, so the sling's guard
// and its spawn's guard share the tick's one read of the rig (gt-ze7z5); nil
// asks bd each time. stale, when set, names the seat names the gateway's stale
// sandboxes block; rigPrefix maps a rig to the prefix its sandbox names carry,
// and nil leaves every name drawable (gt-zapy97).
func slingSpec(townRoot string, c specCandidate, resumeBranch string, seat specdispatch.SeatChoice, occupied func() ([]poolSession, error), trace *session.SandboxTrace, docked *rigDockedMemo, stale *daemon.SeatNameGuard, rigPrefix func(rig string) string) (string, error) {
	targetBeadsDir, ok := beads.ResolveRepoAliasBeadsDir(townRoot, c.Rig)
	if !ok {
		return "", fmt.Errorf("cannot resolve rig %q beads database for %s", c.Rig, c.Spec.ID)
	}
	params := specSlingParams(townRoot, targetBeadsDir, resolveFormula("", false, townRoot, c.Rig), c, resumeBranch, seat)
	// The engine and the spawner name each stage they run on this trace, so the
	// note's total is the sling's own time rather than the sandbox's share of
	// it (gt-7nctk).
	params.Steps = trace.Steps()
	d := specSlingDeps(trace)
	if docked != nil {
		d.rigParked = docked.parkedOrDocked
	}
	d.beadInfoInTown = refuseOpenBlockers(d.beadInfoInTown)
	var staleNames []string
	if stale != nil && rigPrefix != nil {
		staleNames = stale.Polecats(rigPrefix(c.Rig))
	}
	d.spawnPolecat = specSlingSpawn(d.spawnPolecat, occupied, trace, docked, staleNames)
	result, err := d.executeSling(params)
	if err != nil {
		return "", err
	}
	if result == nil {
		return "", errors.New("sling returned no result")
	}
	return result.PolecatName, nil
}

// specSlingDeps is a spec sling's collaborators. Every bd store they open is
// counted on trace, which is what lets the note line say what each step spent
// (gt-h3bka5). extra is a caller's own store construction options; production
// passes none, and a test passes its bd seam so the sling runs without a
// database.
func specSlingDeps(trace *session.SandboxTrace, extra ...beads.Option) *slingDeps {
	return realSlingDepsFor(slingStoresOn(trace, extra...))
}

// specSlingSpawn is the spawn a spec sling asks for: the tick's trace rides it
// so the session start times the sandbox phases for the tick's log (gt-0uh64),
// and the tick's seat snapshot, when it has one, is the occupancy read the pool
// decision uses instead of listing every polecat again (gt-thy6r). The tick's
// docked memo rides it too, so the spawn's own rig guard answers from the read
// the tick already made (gt-ze7z5). staleNames are the rig's pool names whose
// gateway sandbox is stale, which the spawn's draw must pass over (gt-zapy97);
// a sling that names its seat draws nothing, so this wrapper refuses that name
// here rather than leaving the named-seat path uncovered (gt-p77cm7).
func specSlingSpawn(spawn func(string, SlingSpawnOptions) (*SpawnedPolecatInfo, error), occupied func() ([]poolSession, error), trace *session.SandboxTrace, docked *rigDockedMemo, staleNames []string) func(string, SlingSpawnOptions) (*SpawnedPolecatInfo, error) {
	return func(rigName string, opts SlingSpawnOptions) (*SpawnedPolecatInfo, error) {
		opts.trace = trace
		if occupied != nil {
			opts.occupied = occupied
		}
		if docked != nil {
			opts.rigParked = docked.parkedOrDocked
		}
		// A named sling reuses or creates exactly the polecat it names, so the
		// pool's pass over stale names never sees it (gt-p77cm7). The session
		// would die at the start, so the sling is refused instead; the refusal
		// marker makes the tick defer the bead until the sandbox is deleted.
		if opts.Name != "" && slices.Contains(staleNames, opts.Name) {
			return nil, fmt.Errorf("%s seat %s/%s is not slung to: the gateway holds a sandbox of that name in a failure phase, so the seat's session would die at the start; delete the sandbox and retry",
				dispatch.SlingRefusalMarker, rigName, opts.Name)
		}
		opts.staleSeatNames = staleNames
		return spawn(rigName, opts)
	}
}

// refuseOpenBlockers wraps the bead read a dispatch starts from so the spec
// dispatcher's sling refuses a bead that has a blocking dependency open. The
// ready board it drew the bead from is a snapshot, and a tick that runs for
// minutes can sling a bead whose blocker was added after the board was read
// (gt-ewrtm). The read is the one the sling guards already make, so the check
// costs no bd call. The refusal leads with the sling-refusal marker, so the
// tick defers the bead and the next board leaves it out until the blocker
// closes. An operator's gt sling does not run through here, and may still sling
// a blocked bead on purpose.
//
// Only the first read is checked. executeSling reads the bead again after the
// spawn to see whether a hold was written meanwhile (gt-0k7kb); that read has
// its own question and its own message, and a blocker refusal there would be
// reported as a field that "cannot be re-read". Later reads pass through.
func refuseOpenBlockers(read func(townRoot, beadID string) (*beadInfo, error)) func(townRoot, beadID string) (*beadInfo, error) {
	var started atomic.Bool
	return func(townRoot, beadID string) (*beadInfo, error) {
		info, err := read(townRoot, beadID)
		if started.Swap(true) || err != nil || info == nil {
			return info, err
		}
		if why := specBlocked(beads.UnresolvedBlockerIDs(info.Dependencies)); why != "" {
			return nil, fmt.Errorf("%s %s is %s", dispatch.SlingRefusalMarker, beadID, why)
		}
		return info, nil
	}
}

// imageDriftSkip reports whether a refusal of agent's seat for a lagging sandbox
// image stands, and the skip line for bead when it does. A marker that cannot
// be read holds nothing: the sling is tried as it was before the marker, and
// note says so for the sling's line.
func (e specDispatchEnv) imageDriftSkip(bead, agent string) (held bool, line, note string) {
	held, m, err := e.Drift.Held(e.Now(), agent)
	if err != nil {
		return false, "", "image-drift marker unreadable, not holding: " + err.Error()
	}
	if !held {
		return false, "", ""
	}
	return true, fmt.Sprintf("%s: not tried, the sandbox image lags the installed gt (a sling to %s was refused for it %s ago)",
		bead, agent, e.Now().Sub(m.At).Round(time.Second)), ""
}

// inheritedBlockedReader adapts a blocked read keyed by beads directory to the
// one keyed by rig name that inheritedSeam takes (gt-dypas4). A rig is read
// from the directory ResolveBeadsDir names under townRoot, the view bd gives
// that rig. A failed read returns the blocked func's error unchanged with no
// issues, so a partial list never passes as that rig's blocked set.
func inheritedBlockedReader(townRoot string, blocked func(beadsDir string) ([]*beads.Issue, error)) func(rig string) ([]*beads.Issue, error) {
	return func(rig string) ([]*beads.Issue, error) {
		issues, err := blocked(beads.ResolveBeadsDir(filepath.Join(townRoot, rig)))
		if err != nil {
			return nil, err
		}
		return issues, nil
	}
}
