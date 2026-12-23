package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/specdispatch"
)

// specCandidateFixtureSize is the candidate count the call counts below are
// measured over: the size of the live candidate phase the bead was filed from
// (86 candidates at 12:37, gt-km9jt).
const specCandidateFixtureSize = 80

// specCandidateReadsBeforeGTKM9JT is the bd reads one tick's candidate scan
// made over the fixture before this change: the one details batch per rig plus
// one children read per candidate, eighty-one in all. It was measured at
// b4f678ef (the main this branch was cut from) through the counting store:
// details batches 1, children reads 80. TestSpecCandidateScanBeforeTheMemory
// measures the same number again with the verdict memory off and the pre-change
// per-bead children wiring, so the second tick is compared against a count this
// harness still measures rather than the fixture size restated.
const specCandidateReadsBeforeGTKM9JT = 81

// specCandidateFixture is eighty ready beads in one rig, as the board lists
// them.
func specCandidateFixture() []*beads.Issue {
	issues := make([]*beads.Issue, 0, specCandidateFixtureSize)
	for i := 0; i < specCandidateFixtureSize; i++ {
		issues = append(issues, &beads.Issue{
			ID:        fmt.Sprintf("gt-cand-%02d", i),
			Title:     fmt.Sprintf("Bead %d", i),
			Type:      "task",
			Status:    "open",
			Priority:  2,
			CreatedAt: "2026-09-29T10:00:00Z",
			UpdatedAt: fmt.Sprintf("2026-09-30T00:%02d:00Z", i),
		})
	}
	return issues
}

// specCandidateBoardRead runs the production intake over issues.
func specCandidateBoardRead(t *testing.T, issues []*beads.Issue) specBoardRead {
	t.Helper()
	read := specCandidates(specTown(t), 2, func(string) ([]*beads.Issue, error) { return issues, nil })
	if len(read.Errors) != 0 {
		t.Fatalf("board errors = %v", read.Errors)
	}
	return read
}

// verdictTick is one town's candidate scan: a fake board whose rows carry an
// updated_at and dependency count the memory can key on, a counting store for
// the details read, and a counting grouped reader for the children.
type verdictTick struct {
	root string
	rows map[string]string
	deps map[string]int
	// extra are candidates the board read carries beyond the fake's own, for a
	// bead the fake's candidate filter would hold out of it (a refusal).
	extra  []specCandidate
	f      *fakeSpecTown
	db     *beadsfake.Fake
	store  *countingStore
	reads  *specTickReads
	groups int
	kidIDs [][]string
	kids   map[string][]*beads.Issue
	kidErr error
	env    specDispatchEnv
	// lintOver is the size gate the tick runs with, zero off.
	lintOver float64
}

// newVerdictTick is a tick over n clean beads. No seat is free, so every
// candidate is skipped at the seat choice: the tick runs every check up to the
// sling and hooks nothing between ticks (gt-myexrt).
func newVerdictTick(t *testing.T, n int) *verdictTick {
	t.Helper()
	v := &verdictTick{
		root:  t.TempDir(),
		rows:  map[string]string{},
		deps:  map[string]int{},
		reads: newSpecTickReads(),
		kids:  map[string][]*beads.Issue{},
	}
	db := beadsfake.New()
	f := newFakeSpecTown()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("gt-cand-%02d", i)
		f.specs[id] = cleanSpec(id, 2, "2026-09-29T10:00:00Z")
		v.rows[id] = fmt.Sprintf("2026-09-30T00:%02d:00Z", i)
		db.Seed(beads.Issue{ID: id, Design: "design of " + id})
	}
	v.f = f
	v.db = db
	v.store = newCountingStore(db)
	memory := newSpecAnnotatedTick(v.root, "daemon-1", func(string) beads.Client { return nil }).memory
	v.env = v.wire(f, newSpecCandidateVerdicts(memory,
		specCandidateInputsFor(f.env().Template, f.env().ShapeGate, f.env().MaxPriority, f.env().StoryPointLintOver,
			func(string) *specdispatch.TargetTree { return nil }, nil)))
	return v
}

// wire is the tick's candidate wiring over f: the board rows the memory keys
// on, the details read through the counting store, and the grouped children
// read through the counting reader.
func (v *verdictTick) wire(f *fakeSpecTown, verdicts *specCandidateVerdicts) specDispatchEnv {
	f.seats = []specdispatch.Seat{{Agent: "deepseek-flash", Cap: specCandidateFixtureSize + 1}}
	env := f.env()
	env.StoryPointLintOver = v.lintOver
	// The tick's own read ledger, as a fresh tick gets: the next tick must not
	// be served from the last tick's reads.
	reads := newSpecTickReads()
	v.reads = reads
	env.Reads = reads
	// The pool has free seats, so a tick with none would refuse every candidate
	// before its children are read (gt-n3l0sm). Each fixture candidate is pinned
	// to an agent the pool has no seat for instead: it reaches the seat choice
	// and is skipped there, after the checks above it (the children read
	// included), and none is hooked between ticks. The per-tick limit is set
	// above every fixture candidate so it never stops the walk (gt-myexrt).
	env.PerTick = specCandidateFixtureSize + 1
	env.Verdicts = verdicts
	board := env.Candidates
	var children func(beadID string) ([]specdispatch.Child, error)
	env.Candidates = func() specBoardRead {
		read := board()
		read.Candidates = append(read.Candidates, v.extra...)
		for i := range read.Candidates {
			id := read.Candidates[i].Spec.ID
			read.Candidates[i].UpdatedAt = v.rows[id]
			read.Candidates[i].DepCount = v.deps[id]
			read.Candidates[i].Spec.Labels = append(append([]string(nil), read.Candidates[i].Spec.Labels...), specdispatch.AgentLabelPrefix+"ghost")
		}
		// The details read fills the design and the admission edges from the
		// store, exactly as the tick's own wiring does.
		read = specBoardDetails(reads, func(string) beads.Client { return v.store }, read, verdicts)
		if verdicts != nil && verdicts.memory != nil {
			verdicts.memory.observe(read)
		}
		children = specCandidateChildren(v.root, reads, read.Candidates, verdicts, v.childRead)
		return read
	}
	env.Children = func(id string) ([]specdispatch.Child, error) {
		if children == nil {
			return nil, fmt.Errorf("children read before the board")
		}
		return children(id)
	}
	return env
}

// setBlocker gives id a blocking edge on blocker, which stands at status, and
// moves the board row's dependency count: the edge and its status are the
// details read's to answer, the count the board's.
func (v *verdictTick) setBlocker(t *testing.T, id, blocker, status string) {
	t.Helper()
	v.db.Seed(beads.Issue{ID: blocker, Status: status})
	if err := v.db.AddDependency(id, blocker); err != nil {
		t.Fatalf("adding the blocking edge: %v", err)
	}
	v.deps[id] = 1
}

// setBlockerStatus moves a blocker's status, leaving the dependent's row alone.
func (v *verdictTick) setBlockerStatus(blocker, status string) {
	v.db.Seed(beads.Issue{ID: blocker, Status: status})
}

// retown runs the same memory over a changed town: the next tick the daemon
// would make after an operator's edit.
func (v *verdictTick) retown(f *fakeSpecTown) specDispatchEnv {
	return v.retownWith(f, v.env.Verdicts)
}

// retownWith is retown over a given verdict memory, for a tick whose rules (and
// so whose inputs) differ.
func (v *verdictTick) retownWith(f *fakeSpecTown, verdicts *specCandidateVerdicts) specDispatchEnv {
	return v.wire(f, verdicts)
}

// labelledTown is the next tick's town over the same rows, with id's labels set.
func (v *verdictTick) labelledTown(id string, labels ...string) *fakeSpecTown {
	f := newFakeVerdictTown(v)
	s := f.specs[id]
	s.Labels = labels
	f.specs[id] = s
	return f
}

// childRead is the grouped children reader: it counts the grouped calls and
// answers from kids, or fails with kidErr.
func (v *verdictTick) childRead(_ string, ids []string) (map[string][]*beads.Issue, error) {
	v.groups++
	v.kidIDs = append(v.kidIDs, append([]string(nil), ids...))
	if v.kidErr != nil {
		return nil, v.kidErr
	}
	// bd keys every parent it was asked about, an empty list for a childless one.
	out := map[string][]*beads.Issue{}
	for _, id := range ids {
		out[id] = v.kids[id]
		if out[id] == nil {
			out[id] = []*beads.Issue{}
		}
	}
	return out, nil
}

// A tick over eighty candidates costs one details batch and one grouped
// children view. A second tick over the unchanged rows reads no edge at all,
// since no candidate has a blocking edge, and still reads the children of every
// candidate in one grouped view: a child added to a childless parent does not
// move the parent's row, so the memory cannot say the parent is still childless
// (gt-km9jt, gt-qcl61).
func TestSpecCandidateVerdictsSecondTickReadsNoEdgesButChildren(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, specCandidateFixtureSize)

	first := runSpecDispatchCycle(v.env)
	if len(first.Skipped) != specCandidateFixtureSize {
		t.Fatalf("first tick skipped %d candidates, want all %d held for lack of a seat", len(first.Skipped), specCandidateFixtureSize)
	}
	if len(v.store.multis) != 1 || len(v.store.multis[0]) != specCandidateFixtureSize {
		t.Fatalf("first tick's details batches = %v, want the one batch over the fixture", v.store.multis)
	}
	chunks := specCandidateFixtureSize / specChildrenChunkSize
	if v.groups != chunks || len(v.kidIDs[0]) != specChildrenChunkSize {
		t.Fatalf("first tick's children reads = %d calls %v, want %d chunks of %d (gt-0kwle3)", v.groups, v.kidIDs, chunks, specChildrenChunkSize)
	}
	if got := v.reads.Calls(); got != 1+chunks {
		t.Errorf("first tick counted %d bd reads, want the details view and %d chunked children views", got, chunks)
	}

	second := runSpecDispatchCycle(v.retown(newFakeVerdictTown(v)))
	if len(second.Skipped) != specCandidateFixtureSize {
		t.Fatalf("second tick skipped %d candidates, want all %d held for lack of a seat", len(second.Skipped), specCandidateFixtureSize)
	}
	if len(v.store.multis) != 1 {
		t.Errorf("the second tick's details batches = %v, want none: no candidate has an edge to read", v.store.multis)
	}
	if v.groups != 2*chunks {
		t.Errorf("the second tick's children reads = %d calls, want %d chunked views over the fixture", v.groups-chunks, chunks)
	}
	if got := v.reads.Calls(); got != chunks {
		t.Errorf("the second tick counted %d bd reads, want its %d chunked children views only", got, chunks)
	}
	// The phase costs at most half the bd reads a tick made before this change,
	// over the same fixture (gt-km9jt).
	if got := v.reads.Calls(); got > specCandidateReadsBeforeGTKM9JT/2 {
		t.Errorf("the second tick cost %d bd reads, want at most half the pre-change %d", got, specCandidateReadsBeforeGTKM9JT)
	}
}

// newFakeVerdictTown is a fresh fake over the same bead ids as a tick, for the
// next tick over a town whose decisions are unchanged.
func newFakeVerdictTown(v *verdictTick) *fakeSpecTown {
	f := newFakeSpecTown()
	for id := range v.rows {
		f.specs[id] = cleanSpec(id, 2, "2026-09-29T10:00:00Z")
	}
	return f
}

// The scan with no verdict memory and the pre-change per-bead children wiring
// costs the old number of bd reads, counted at the store: one details batch and
// one children read per candidate (gt-km9jt).
func TestSpecCandidateScanBeforeTheMemoryReadsChildrenPerBead(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, specCandidateFixtureSize)
	// No memory: every candidate is decided, and the children are read one bead
	// at a time the way the scan read them before this change.
	v.env.Verdicts = nil
	v.env.Children = func(id string) ([]specdispatch.Child, error) {
		kids, err := v.store.Children(id)
		if err != nil {
			return nil, err
		}
		return childSpecs(kids), nil
	}
	runSpecDispatchCycle(v.env)
	if got, want := len(v.store.multis)+v.store.children, specCandidateReadsBeforeGTKM9JT; got != want {
		t.Errorf("the pre-change wiring cost %d bd reads over the fixture, want the %d measured at b4f678ef", got, want)
	}
}

// TestSpecCandidateVerdictsKeyOnTheRigList pins that a verdict is keyed on the
// town's rig names: the same rig under another rig list is another input, so a
// verdict stored before the other-rig check is decided again, and the same list
// in another order is not (gt-qotsst).
func TestSpecCandidateVerdictsKeyOnTheRigList(t *testing.T) {
	t.Parallel()
	none := func(string) *specdispatch.TargetTree { return nil }
	tmpl := specdispatch.LoadTemplate("")
	inputs := func(rigs []string) specCandidateInputs {
		return specCandidateInputsFor(tmpl, "warn", 2, 0, none, rigs)("gastown")
	}
	before := inputs(nil)
	withOm := inputs([]string{"gastown", "om"})
	if before == withOm {
		t.Fatalf("a verdict under no rig list and under [gastown om] has the same key: %+v", before)
	}
	if again := inputs([]string{"gastown", "om"}); again != withOm {
		t.Errorf("the same rig list keyed differently: %+v and %+v", again, withOm)
	}
}

// The size gate is one of the knobs a verdict was decided under: a clean
// verdict reached with lint_over_minutes off is not served to the tick that
// runs with it set (gt-mtzx6s).
func TestSpecCandidateVerdictsKeyOnTheSizeGate(t *testing.T) {
	t.Parallel()
	none := func(string) *specdispatch.TargetTree { return nil }
	tmpl := specdispatch.LoadTemplate("")
	off := specCandidateInputsFor(tmpl, "warn", 2, 0, none, nil)("gastown")
	on := specCandidateInputsFor(tmpl, "warn", 2, 11, none, nil)("gastown")
	if off == on {
		t.Fatalf("a verdict with the size gate off and at 11 has the same key: %+v", off)
	}
	if again := specCandidateInputsFor(tmpl, "warn", 2, 11, none, nil)("gastown"); again != on {
		t.Errorf("the same size gate keyed differently: %+v and %+v", again, on)
	}
}

// A candidate whose row moved is read again, and the verdict the tick reaches
// is the new one: an edit that unshapes the bead is refused at the next tick
// (gt-km9jt).
func TestSpecCandidateVerdictsAreRereadWhenTheBeadIsEdited(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	id := "gt-cand-00"
	if r := runSpecDispatchCycle(v.env); len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, specdispatch.SkipNoSeat) {
		t.Fatalf("first tick skipped %+v, want the seat hold", r.Skipped)
	}

	f := newFakeVerdictTown(v)
	shapeless := cleanSpec(id, 2, "2026-09-29T10:00:00Z")
	shapeless.Description = "## Goal\nonly a goal\n"
	f.specs[id] = shapeless
	v.rows[id] = "2026-09-30T01:00:00Z"

	r := runSpecDispatchCycle(v.retown(f))
	if len(v.store.multis) != 2 {
		t.Fatalf("the tick after the edit made %d details reads, want the moved bead read again", len(v.store.multis))
	}
	if len(r.Refused) != 1 || !strings.Contains(r.Refused[0].Line, "section missing") {
		t.Errorf("the tick after the edit refused %+v, want the missing section named", r.Refused)
	}
}

// A label added after a refusal is seen at the next tick on the same row: the
// size-ok the overseer adds dispatches the bead (gt-j1vazj).
func TestSpecCandidateVerdictsAreRereadWhenTheLabelsChange(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	const id = "gt-cand-00"
	// The size gate at 10, keyed as the tick's inputs key it.
	v.lintOver = 10
	v.env = v.wire(v.f, newSpecCandidateVerdicts(v.env.Verdicts.memory, specCandidateInputsFor(v.env.Template,
		v.env.ShapeGate, v.env.MaxPriority, 10, func(string) *specdispatch.TargetTree { return nil }, nil)))

	const refusal = "spec lint refused: size: sp-minutes:10.3 is at or over lint_over_minutes 10"
	first := runSpecDispatchCycle(v.retown(v.labelledTown(id, "rework", "sp-minutes:10.3")))
	if len(first.Refused) != 1 || !strings.Contains(first.Refused[0].Line, refusal) {
		t.Fatalf("first tick refused %+v, want %q", first.Refused, refusal)
	}

	r := runSpecDispatchCycle(v.retown(v.labelledTown(id, "rework", "sp-minutes:10.3", "size-ok")))
	if len(r.Refused) != 0 || len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, specdispatch.SkipNoSeat) {
		t.Errorf("the tick after size-ok refused %+v, skipped %+v; want it past the size gate to the seat hold", r.Refused, r.Skipped)
	}
}

// The same labels in another order are the same verdict, served (gt-j1vazj).
func TestSpecCandidateVerdictsServeTheSameLabelSetInAnyOrder(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	const id = "gt-cand-00"
	runSpecDispatchCycle(v.retown(v.labelledTown(id, "rework", "sp-minutes:10.3", "size-ok")))
	if len(v.store.multis) != 1 {
		t.Fatalf("first tick made %d details reads, want the one that decided the bead", len(v.store.multis))
	}

	runSpecDispatchCycle(v.retown(v.labelledTown(id, "size-ok", "sp-minutes:10.3", "rework")))
	if len(v.store.multis) != 1 {
		t.Errorf("the reordered labels made a details read, want the record served: %v", v.store.multis)
	}
}

// A record from before the labels field is not served, and is decided again (gt-j1vazj).
func TestSpecCandidateVerdictsDecideALabellessRecordAgain(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	const id = "gt-cand-00"
	runSpecDispatchCycle(v.env)

	entry := v.env.Verdicts.memory.verdicts[id]
	entry.Labels = ""
	v.env.Verdicts.memory.verdicts[id] = entry

	runSpecDispatchCycle(v.retown(newFakeVerdictTown(v)))
	if len(v.store.multis) != 2 || v.lastBatch() != id {
		t.Errorf("the tick after a labelless record read %v, want the candidate read in full", v.store.multis)
	}
}

// A blocking edge added between two ticks is seen at the next one, though the
// bead's own fields did not move and its stored label and shape verdict still
// applies: the admission edges are the details read's, fresh every tick
// (gt-km9jt).
func TestSpecCandidateVerdictsSeeAnAddedEdge(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	id := "gt-cand-00"
	runSpecDispatchCycle(v.env)

	v.setBlocker(t, id, "gt-blocker", string(beads.StatusOpen))

	r := runSpecDispatchCycle(v.retown(v.f))
	if len(v.store.multis) != 2 {
		t.Fatalf("the tick after the edge made %d details reads, want the bead read again", len(v.store.multis))
	}
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, "blocked") {
		t.Errorf("the tick after the edge skipped %+v, want the admission refusal", r.Skipped)
	}
}

// A tick whose knobs differ reads every candidate again: the verdict is a
// function of the bead and the rules it was decided under, not of the bead
// alone (gt-km9jt).
func TestSpecCandidateVerdictsAreRereadWhenTheRulesChange(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	runSpecDispatchCycle(v.env)

	tighter := v.retownWith(newFakeVerdictTown(v), newSpecCandidateVerdicts(v.env.Verdicts.memory,
		specCandidateInputsFor(specdispatch.Template{Sections: append(append([]string(nil), v.env.Template.Sections...), "Notes"), Source: "built-in"},
			v.env.ShapeGate, v.env.MaxPriority, v.env.StoryPointLintOver, func(string) *specdispatch.TargetTree { return nil }, nil)))
	tighter.Template = specdispatch.Template{Sections: append(append([]string(nil), v.env.Template.Sections...), "Notes"), Source: "built-in"}

	r := runSpecDispatchCycle(tighter)
	if len(v.store.multis) != 2 {
		t.Fatalf("the tick under a new template made %d details reads, want every candidate read again", len(v.store.multis))
	}
	if len(r.Refused) != 1 || !strings.Contains(r.Refused[0].Line, "Notes") {
		t.Errorf("the tick under a new template refused %+v, want the new section named", r.Refused)
	}
}

// A candidate blocked at one tick is eligible at the next once its blocker
// closes: the blocker's change does not move the dependent's row, so the edges
// must be the tick's own read, never a served verdict (gt-km9jt).
func TestSpecCandidateVerdictsSeeABlockerClose(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	id := "gt-cand-00"
	v.setBlocker(t, id, "gt-blocker", string(beads.StatusOpen))

	if r := runSpecDispatchCycle(v.retown(v.f)); len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, "blocked") {
		t.Fatalf("first tick skipped %+v, want the admission refusal", r.Skipped)
	}

	// The blocker closes; the dependent's own row does not move.
	v.setBlockerStatus("gt-blocker", string(beads.StatusClosed))
	r := runSpecDispatchCycle(v.retown(v.f))
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, specdispatch.SkipNoSeat) {
		t.Errorf("the tick after the blocker closed skipped %+v, want the bead freed as far as the seat hold", r.Skipped)
	}
}

// A candidate free at one tick is blocked at the next once a blocker reopens:
// serving the edge verdict from the memory would sling it over the reopened
// blocker (gt-km9jt).
func TestSpecCandidateVerdictsSeeABlockerReopen(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	id := "gt-cand-00"
	// The edge is on the bead from the start, closed, so the dependency count
	// never moves: only the blocker's status does.
	v.setBlocker(t, id, "gt-blocker", string(beads.StatusClosed))

	if r := runSpecDispatchCycle(v.retown(v.f)); len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, specdispatch.SkipNoSeat) {
		t.Fatalf("first tick skipped %+v, want the bead free of blockers as far as the seat hold", r.Skipped)
	}

	// The blocker reopens; the dependent's own row does not move.
	v.setBlockerStatus("gt-blocker", string(beads.StatusOpen))
	r := runSpecDispatchCycle(v.retown(v.f))
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, "blocked") {
		t.Errorf("the tick after the blocker reopened skipped %+v, want the admission refusal", r.Skipped)
	}
}

// A candidate the board refuses on its own fields costs no details read once
// its unchanged row's refusal is known, and is read again the moment the row
// moves (gt-km9jt).
func TestSpecCandidateRefusalSkipsTheDetailsRead(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 0)
	id := "gt-held"
	// The hold is in the design, which only the details read carries: the row
	// itself reads as an ordinary open bead.
	v.extra = []specCandidate{{Spec: cleanSpec(id, 2, "2026-09-29T10:00:00Z"), Rig: "gastown"}}
	v.rows[id] = "2026-09-30T00:00:00Z"
	v.db.Seed(beads.Issue{ID: id, Design: "do not redispatch"})

	first := runSpecDispatchCycle(v.env)
	if len(first.Skipped) != 1 || !strings.Contains(first.Skipped[0].Line, specdispatch.SkipNotEligible) {
		t.Fatalf("first tick skipped %+v, want the hold's refusal", first.Skipped)
	}
	if len(v.store.multis) != 1 {
		t.Fatalf("first tick made %d details reads, want the one that found the hold", len(v.store.multis))
	}

	runSpecDispatchCycle(v.retown(v.f))
	if len(v.store.multis) != 1 {
		t.Errorf("the unchanged refused candidate cost a details read at the next tick")
	}

	// The row moves; the refusal is decided again from a fresh read.
	v.rows[id] = "2026-09-30T01:00:00Z"
	r := runSpecDispatchCycle(v.retown(v.f))
	if len(v.store.multis) != 2 {
		t.Errorf("the moved refused candidate was not read again")
	}
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, specdispatch.SkipNotEligible) {
		t.Errorf("the moved candidate skipped %+v, want the same refusal", r.Skipped)
	}
}

// A refused candidate never reaches the container hold, so an open child under
// it holds nothing: the cycle skips it at the eligibility check, and its
// children are not asked for (specCandidateChildren leaves it unread). The
// refusal is named on every tick, not a container hold (gt-qcl61).
func TestSpecCandidateRefusedCandidateNeverReachesTheChildrenHold(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 0)
	id := "gt-held"
	v.extra = []specCandidate{{Spec: cleanSpec(id, 2, "2026-09-29T10:00:00Z"), Rig: "gastown"}}
	v.rows[id] = "2026-09-30T00:00:00Z"
	v.db.Seed(beads.Issue{ID: id, Design: "do not redispatch"})
	v.kids[id] = []*beads.Issue{{ID: id + ".1", Status: "open"}}

	first := runSpecDispatchCycle(v.env)
	if len(first.Skipped) != 1 || !strings.Contains(first.Skipped[0].Line, specdispatch.SkipNotEligible) {
		t.Fatalf("first tick skipped %+v, want the hold's refusal", first.Skipped)
	}

	r := runSpecDispatchCycle(v.retown(v.f))
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, specdispatch.SkipNotEligible) {
		t.Errorf("the tick after the refusal skipped %+v, want the refusal and not the container hold", r.Skipped)
	}
	if len(r.Errors) != 0 {
		t.Errorf("the tick after the refusal reported errors %v, want none", r.Errors)
	}
}

// A child's change is seen by the very next tick: the container hold reads the
// child set fresh each tick, never from a memory keyed on the parent's row
// (gt-km9jt).
func TestSpecCandidateChildrenSeeAChildChangeAtTheNextTick(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	id := "gt-cand-00"
	v.kids[id] = []*beads.Issue{{ID: id + ".1", Status: "open"}}

	if r := runSpecDispatchCycle(v.env); len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, specdispatch.SkipContainer) {
		t.Fatalf("first tick skipped %+v, want the container hold", r.Skipped)
	}

	v.kids[id] = []*beads.Issue{{ID: id + ".1", Status: "closed"}}
	r := runSpecDispatchCycle(v.retown(newFakeVerdictTown(v)))
	if len(r.Skipped) != 1 || strings.Contains(r.Skipped[0].Line, specdispatch.SkipContainer) {
		t.Errorf("the tick after the child closed skipped %+v, want the container freed", r.Skipped)
	}
}

// The grouped children read answers eighty candidates in chunks of eight, and a
// grouped read that fails falls back to one read per bead so only the bead that
// cannot be read reports (gt-km9jt).
func TestSpecCandidateChildrenReadGrouped(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	read := specCandidateBoardRead(t, specCandidateFixture())
	reads := newSpecTickReads()

	var groups int
	grouped := specCandidateChildren(root, reads, read.Candidates, nil, func(_ string, ids []string) (map[string][]*beads.Issue, error) {
		groups++
		// bd keys every parent it was asked about, an empty list for a childless one.
		out := make(map[string][]*beads.Issue, len(ids))
		for _, id := range ids {
			out[id] = []*beads.Issue{}
		}
		return out, nil
	})
	for _, c := range read.Candidates {
		if kids, err := grouped(c.Spec.ID); err != nil || len(kids) != 0 {
			t.Fatalf("children %s = %v, %v; want the empty set", c.Spec.ID, kids, err)
		}
	}
	if want := len(read.Candidates) / specChildrenChunkSize; groups != want {
		t.Errorf("%d candidates cost %d chunked reads, want %d (chunks of %d, gt-0kwle3)", len(read.Candidates), groups, want, specChildrenChunkSize)
	}

	// A grouped read that fails falls back per bead and reports only the bead it
	// cannot answer.
	failing := specCandidateChildren(root, reads, read.Candidates, nil, func(_ string, ids []string) (map[string][]*beads.Issue, error) {
		if len(ids) > 1 {
			return nil, fmt.Errorf("bd show: boom")
		}
		if ids[0] == "gt-cand-07" {
			return nil, fmt.Errorf("bd show: gone")
		}
		return map[string][]*beads.Issue{ids[0]: {}}, nil
	})
	if _, err := failing("gt-cand-00"); err != nil {
		t.Fatalf("a bead the fallback answered errored: %v", err)
	}
	if _, err := failing("gt-cand-07"); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("the bead the fallback could not answer = %v, want its own error", err)
	}
}

// The memory outlives a tick through the annotations file: a verdict saved by
// one tick is served to the next, and a bead the board no longer lists is
// dropped (gt-km9jt).
func TestSpecCandidateVerdictsPersistAndPrune(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 2)
	runSpecDispatchCycle(v.env)
	v.env.Verdicts.memory.save()

	reloaded := newSpecAnnotatedTick(v.root, "daemon-1", func(string) beads.Client { return nil }).memory
	if len(reloaded.verdicts) != 2 {
		t.Fatalf("the saved memory holds %d verdicts, want 2", len(reloaded.verdicts))
	}

	f := newFakeSpecTown()
	f.specs["gt-cand-00"] = cleanSpec("gt-cand-00", 2, "2026-09-29T10:00:00Z")
	next := v.wire(f, newSpecCandidateVerdicts(reloaded, v.env.Verdicts.inputs))
	runSpecDispatchCycle(next)
	reloaded.save()

	if _, ok := reloaded.verdicts["gt-cand-01"]; ok {
		t.Errorf("the memory still holds a bead the board no longer lists")
	}
	if _, ok := reloaded.verdicts["gt-cand-00"]; !ok {
		t.Errorf("the memory dropped a bead the board still lists")
	}
}

// An eligible record without a shape is never served — the tick that wrote it
// never got past the admission check — while a shaped one for an unchanged row
// is, and a row that moved is never served (gt-km9jt).
func TestSpecCandidateVerdictsServeOnlyAShapedRecordOfTheSameRow(t *testing.T) {
	t.Parallel()
	memory := newSpecAnnotatedTick(t.TempDir(), "daemon-1", func(string) beads.Client { return nil }).memory
	verdicts := newSpecCandidateVerdicts(memory, func(string) specCandidateInputs { return specCandidateInputs{} })
	c := specCandidate{Spec: specdispatch.Spec{ID: "gt-x"}, Rig: "gastown", UpdatedAt: "2026-09-30T00:00:00Z"}

	verdicts.record(c, specCandidateVerdict{Eligible: true})
	if _, served := verdicts.lookUp(c); served {
		t.Errorf("a record with no shape was served to the next tick")
	}
	verdicts.record(c, specCandidateVerdict{Eligible: true, Shaped: true})
	if _, served := verdicts.lookUp(c); !served {
		t.Errorf("an eligible, shaped verdict for an unchanged row was not served")
	}
	if _, served := verdicts.lookUp(specCandidate{Spec: specdispatch.Spec{ID: "gt-x"}, Rig: "gastown", UpdatedAt: "2026-09-30T00:01:00Z"}); served {
		t.Errorf("a verdict was served to a row that moved")
	}
	if _, served := verdicts.lookUp(specCandidate{Spec: specdispatch.Spec{ID: "gt-x"}, Rig: "gastown", UpdatedAt: "2026-09-30T00:00:00Z", DepCount: 1}); served {
		t.Errorf("a verdict was served to a row whose dependency count moved")
	}
}

// A candidate the tick found ineligible is remembered as such: its details are
// not read again, and the next tick skips it with the same reason (gt-km9jt).
func TestSpecCandidateVerdictsRememberAnIneligibleRow(t *testing.T) {
	t.Parallel()
	memory := newSpecAnnotatedTick(t.TempDir(), "daemon-1", func(string) beads.Client { return nil }).memory
	verdicts := newSpecCandidateVerdicts(memory, func(string) specCandidateInputs { return specCandidateInputs{} })
	c := specCandidate{Spec: specdispatch.Spec{ID: "gt-x"}, Rig: "gastown", UpdatedAt: "2026-09-30T00:00:00Z"}
	verdicts.record(c, specCandidateVerdict{Skip: "label needs-human"})

	entry, served := verdicts.lookUp(c)
	if !served || entry.Eligible || entry.Skip != "label needs-human" {
		t.Errorf("the ineligible verdict = %+v served=%v, want the stored refusal", entry, served)
	}
}

// The memory's file is the annotations file the tick already saves, so a tick
// with no owner keeps no verdicts either (gt-km9jt).
func TestSpecCandidateVerdictsWithoutAnOwnerAreNotRemembered(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := dispatch.SpecAnnotatedPath(root)
	memory := loadSpecAnnotated(path, "")
	verdicts := newSpecCandidateVerdicts(memory, func(string) specCandidateInputs { return specCandidateInputs{} })
	c := specCandidate{Spec: specdispatch.Spec{ID: "gt-x"}, UpdatedAt: "2026-09-30T00:00:00Z"}
	verdicts.record(c, specCandidateVerdict{Eligible: true, Shaped: true})
	memory.save()

	if reloaded := loadSpecAnnotated(path, "daemon-1"); len(reloaded.verdicts) != 0 {
		t.Errorf("a tick with no owner left %d verdicts behind", len(reloaded.verdicts))
	}
}

// A parent missing from a SUCCESSFUL grouped read is read alone and never read
// as "no children" from the group: a held container's children must not vanish
// from the container hold. beads.ChildrenOf drops a childless parent, so a single
// read that succeeds and has no entry for the parent means it has none
// (gt-k3me9); only a failed read is an error. Mutation: taking the grouped
// absence as an empty child set turns the first row red; reading the single
// read's absence as an error turns the last row red.
func TestSpecCandidateChildrenAbsentParentIsReadAloneNotEmpty(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	read := specCandidateBoardRead(t, specCandidateFixture())
	const parent = "gt-cand-05"
	child := &beads.Issue{ID: "gt-child-1", Status: "open"}

	var singles []string
	children := specCandidateChildren(root, newSpecTickReads(), read.Candidates, nil, func(_ string, ids []string) (map[string][]*beads.Issue, error) {
		out := make(map[string][]*beads.Issue, len(ids))
		for _, id := range ids {
			if id == parent && len(ids) > 1 {
				continue // the grouped read leaves this parent out
			}
			out[id] = []*beads.Issue{}
		}
		if len(ids) == 1 && ids[0] == parent {
			singles = append(singles, ids[0])
			out[parent] = []*beads.Issue{child}
		}
		return out, nil
	})
	kids, err := children(parent)
	if err != nil || len(kids) != 1 || kids[0].ID != "gt-child-1" {
		t.Fatalf("children(%s) = %v, %v; want the child the single read found, not an empty set", parent, kids, err)
	}
	if len(singles) != 1 {
		t.Errorf("the absent parent was read alone %d times, want once", len(singles))
	}
	if kids, err := children("gt-cand-00"); err != nil || len(kids) != 0 {
		t.Errorf("an answered childless parent = %v, %v; want the empty set", kids, err)
	}

	// The read has nothing for the parent even alone, as beads.ChildrenOf answers
	// for a childless parent: no children and no error. Without this the whole
	// dispatcher stalls on every childless candidate (gt-k3me9).
	silent := specCandidateChildren(root, newSpecTickReads(), read.Candidates, nil, func(_ string, ids []string) (map[string][]*beads.Issue, error) {
		out := make(map[string][]*beads.Issue, len(ids))
		for _, id := range ids {
			if id != parent {
				out[id] = []*beads.Issue{}
			}
		}
		return out, nil
	})
	if kids, err := silent(parent); err != nil || len(kids) != 0 {
		t.Errorf("a parent the read drops as childless = %v, %v; want no children and no error", kids, err)
	}

	// A failed single read is that bead's error, and only that bead's.
	failing := specCandidateChildren(root, newSpecTickReads(), read.Candidates, nil, func(_ string, ids []string) (map[string][]*beads.Issue, error) {
		out := make(map[string][]*beads.Issue, len(ids))
		for _, id := range ids {
			if id == parent && len(ids) == 1 {
				return nil, errors.New("bd show: database locked")
			}
			if id != parent {
				out[id] = []*beads.Issue{}
			}
		}
		return out, nil
	})
	if _, err := failing(parent); err == nil || !strings.Contains(err.Error(), "database locked") {
		t.Errorf("a parent whose single read fails = %v, want that error", err)
	}
	if kids, err := failing("gt-cand-00"); err != nil || len(kids) != 0 {
		t.Errorf("a neighbour of the failing parent = %v, %v; want the empty set", kids, err)
	}
}

// lastBatch is the ids of the store's most recent batched read, joined.
func (v *verdictTick) lastBatch() string {
	return strings.Join(v.store.multis[len(v.store.multis)-1], ",")
}

// skipLines is a tick's skip lines in order, joined.
func skipLines(r specDispatchReport) string {
	lines := make([]string, 0, len(r.Skipped))
	for _, s := range r.Skipped {
		lines = append(lines, s.Line)
	}
	return strings.Join(lines, "\n")
}

// A memorised dependent whose blocker reopens is held at the next tick: a
// candidate with a blocking edge is read in full each tick, since the reopen
// moves nothing in its row (gt-km9jt, gt-qcl61).
func TestSpecCandidateVerdictsHoldAMemorisedDependentWhenItsBlockerReopens(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	v.setBlocker(t, "gt-cand-00", "gt-blocker", string(beads.StatusClosed))

	if r := runSpecDispatchCycle(v.retown(v.f)); len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, specdispatch.SkipNoSeat) {
		t.Fatalf("first tick skipped %+v, want the bead free of blockers as far as the seat hold", r.Skipped)
	}

	v.setBlockerStatus("gt-blocker", string(beads.StatusOpen))
	r := runSpecDispatchCycle(v.retown(v.f))
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, "blocked") {
		t.Errorf("the tick after the blocker reopened skipped %+v, want the admission refusal", r.Skipped)
	}
	if len(v.store.multis) != 2 || v.lastBatch() != "gt-cand-00" {
		t.Errorf("the tick after the blocker reopened read %v, want its one batch to be the candidate's own", v.store.multis)
	}
}

// A memorised dependent is freed at the next tick once its blocker closes again,
// after a reopen the memory also saw: both directions come from the tick's own
// read of the edges, never from a stale verdict (gt-km9jt, gt-qcl61).
func TestSpecCandidateVerdictsFreeAMemorisedDependentWhenItsBlockerCloses(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	v.setBlocker(t, "gt-cand-00", "gt-blocker", string(beads.StatusClosed))
	runSpecDispatchCycle(v.retown(v.f))

	v.setBlockerStatus("gt-blocker", string(beads.StatusOpen))
	if r := runSpecDispatchCycle(v.retown(v.f)); len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, "blocked") {
		t.Fatalf("the tick after the blocker reopened skipped %+v, want the admission refusal", r.Skipped)
	}

	v.setBlockerStatus("gt-blocker", string(beads.StatusClosed))
	r := runSpecDispatchCycle(v.retown(v.f))
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, specdispatch.SkipNoSeat) {
		t.Errorf("the tick after the blocker closed again skipped %+v, want the bead freed as far as the seat hold", r.Skipped)
	}
	if len(v.store.multis) != 3 || v.lastBatch() != "gt-cand-00" {
		t.Errorf("the tick after the blocker closed again read %v, want its one batch to be the candidate's own", v.store.multis)
	}
}

// An edge swapped for another of the same count moves neither the dependent's
// updated_at (bd keeps it when an edge changes) nor its dependency_count, so the
// memory cannot see it; the tick reads a candidate with a blocking edge in full
// and holds the bead on the new blocker (gt-qcl61).
func TestSpecCandidateVerdictsSeeASameCountEdgeSwap(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	const id = "gt-cand-00"
	v.setBlocker(t, id, "gt-old", string(beads.StatusClosed))
	if r := runSpecDispatchCycle(v.retown(v.f)); len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, specdispatch.SkipNoSeat) {
		t.Fatalf("first tick skipped %+v, want the bead free of blockers as far as the seat hold", r.Skipped)
	}

	v.db.Seed(beads.Issue{ID: "gt-new", Status: string(beads.StatusOpen)})
	if err := v.db.RemoveDependency(id, "gt-old"); err != nil {
		t.Fatalf("removing the old edge: %v", err)
	}
	if err := v.db.AddDependency(id, "gt-new"); err != nil {
		t.Fatalf("adding the new edge: %v", err)
	}
	r := runSpecDispatchCycle(v.retown(v.f))
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, "blocked") || !strings.Contains(r.Skipped[0].Line, "gt-new") {
		t.Errorf("the tick after the swap skipped %+v, want the bead held on gt-new", r.Skipped)
	}
	fresh := runSpecDispatchCycle(v.wire(v.f, nil))
	if got, want := skipLines(r), skipLines(fresh); got != want {
		t.Errorf("after the swap the memory's skips %q, want the fresh read's %q", got, want)
	}
}

// The memory's answer matches a fresh read at every blocker state, both
// directions in turn (gt-km9jt): the same skip lines with the memory and with
// none.
func TestSpecCandidateVerdictsMatchAFreshReadAcrossBlockerChanges(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	v.setBlocker(t, "gt-cand-00", "gt-blocker", string(beads.StatusClosed))

	for _, status := range []beads.IssueStatus{beads.StatusOpen, beads.StatusClosed, beads.StatusOpen, beads.StatusClosed} {
		v.setBlockerStatus("gt-blocker", string(status))
		remembered := runSpecDispatchCycle(v.retown(v.f))
		fresh := runSpecDispatchCycle(v.wire(v.f, nil))
		if got, want := skipLines(remembered), skipLines(fresh); got != want {
			t.Errorf("blocker %s: the memory's skips %q, want the fresh read's %q", status, got, want)
		}
	}
}

// A record written before the edges field existed has none: it is read as
// unremembered and decided fresh, and the tick writes the new record with it
// (gt-km9jt).
func TestSpecCandidateVerdictsReadAnEdgelessRecordAsUnremembered(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	const id = "gt-cand-00"
	runSpecDispatchCycle(v.env)

	// The file as an earlier tick wrote it: the same record with no edges field.
	raw, err := json.Marshal(v.env.Verdicts.memory.verdicts[id])
	if err != nil {
		t.Fatalf("marshalling the record: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("reading the record back as fields: %v", err)
	}
	delete(fields, "edges")
	old, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("marshalling the earlier record: %v", err)
	}
	var entry specCandidateVerdict
	if err := json.Unmarshal(old, &entry); err != nil {
		t.Fatalf("reading an earlier record: %v", err)
	}
	v.env.Verdicts.memory.verdicts[id] = entry

	runSpecDispatchCycle(v.retown(v.f))
	if len(v.store.multis) != 2 || v.lastBatch() != id {
		t.Errorf("the tick after an edgeless record read %v, want the candidate read in full", v.store.multis)
	}
	if v.env.Verdicts.memory.verdicts[id].Edges == nil {
		t.Errorf("the tick did not keep the edges of the candidate it decided fresh")
	}
}

// A container whose children read fails is not dispatched on that tick: the
// read's error is reported, and the next tick reads the children again and holds
// the container (gt-km9jt).
func TestSpecCandidateChildrenAFailedReadIsReadAgainNextTick(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	const id = "gt-cand-00"
	v.kids[id] = []*beads.Issue{{ID: id + ".1", Status: "open"}}
	v.kidErr = errors.New("bd show: database locked")

	r := runSpecDispatchCycle(v.env)
	if len(r.Errors) != 1 || !strings.Contains(r.Errors[0], "cannot read children") {
		t.Fatalf("first tick errors = %v, want the unreadable children named", r.Errors)
	}

	v.kidErr = nil
	r = runSpecDispatchCycle(v.retown(v.f))
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, specdispatch.SkipContainer) {
		t.Errorf("the tick after the failed read skipped %+v, want the container held", r.Skipped)
	}
}

// A remembered eligible candidate's children are read every tick, not only a
// container's: the memory keeps no childless verdict, so the grouped read names
// all three candidates on the second tick too, and the container is still held
// while its child is open (gt-qcl61).
func TestSpecCandidateVerdictsReadEveryCandidatesChildrenEachTick(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 3)
	const parent = "gt-cand-01"
	v.kids[parent] = []*beads.Issue{{ID: parent + ".1", Status: "open"}}
	runSpecDispatchCycle(v.env)
	if len(v.kidIDs) != 1 || len(v.kidIDs[0]) != 3 {
		t.Fatalf("first tick's children reads = %v, want one over the three fresh candidates", v.kidIDs)
	}

	r := runSpecDispatchCycle(v.retown(newFakeVerdictTown(v)))
	if len(v.kidIDs) != 2 || len(v.kidIDs[1]) != 3 {
		t.Errorf("the second tick's children reads = %v, want one over all three candidates", v.kidIDs)
	}
	if !strings.Contains(skipLines(r), parent+": "+specdispatch.SkipHeld) {
		t.Errorf("the second tick skipped %q, want the container held while its child is open", skipLines(r))
	}
}

// A child added to a candidate the memory remembers as childless is seen at the
// next tick: the parent's row does not move when a child is added, so only a
// read of its children can hold it (gt-qcl61).
func TestSpecCandidateChildrenAddedToARememberedChildlessParentIsHeld(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	const id = "gt-cand-00"
	if r := runSpecDispatchCycle(v.env); len(r.Skipped) != 1 || strings.Contains(r.Skipped[0].Line, specdispatch.SkipContainer) {
		t.Fatalf("first tick skipped %+v, want the childless candidate held for lack of a seat only", r.Skipped)
	}

	v.kids[id] = []*beads.Issue{{ID: id + ".1", Status: "open"}}
	r := runSpecDispatchCycle(v.retown(newFakeVerdictTown(v)))
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, specdispatch.SkipContainer) {
		t.Errorf("the tick after a child was added skipped %+v, want the container held", r.Skipped)
	}
}

// A container held by its open child, whose blocker then closes, is held as a
// container and not dispatched: the blocked tick decides nothing to remember,
// so the freed tick reads the children in full (gt-qcl61).
func TestSpecCandidateBlockedContainerIsHeldOnceItsBlockerCloses(t *testing.T) {
	t.Parallel()
	v := newVerdictTick(t, 1)
	const id = "gt-cand-00"
	v.kids[id] = []*beads.Issue{{ID: id + ".1", Status: "open"}}
	v.setBlocker(t, id, "gt-blocker", string(beads.StatusOpen))
	if r := runSpecDispatchCycle(v.env); len(r.Skipped) != 1 || strings.Contains(r.Skipped[0].Line, specdispatch.SkipContainer) {
		t.Fatalf("first tick skipped %+v, want the blocked candidate held by its blocker", r.Skipped)
	}

	v.setBlockerStatus("gt-blocker", string(beads.StatusClosed))
	r := runSpecDispatchCycle(v.retown(newFakeVerdictTown(v)))
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, specdispatch.SkipContainer) {
		t.Errorf("the tick after the blocker closed skipped %+v, want the container held", r.Skipped)
	}
}

// A ready chore is refused by the dispatcher's type rule and is reported as one
// not-eligible skip line naming its refusal, so the tick log says why it took no
// seat. A ready P5 task is refused by the priority ceiling too, but it is backlog
// and prints no line, or every backlog bead would print one on every tick
// (gt-jr5elm). The P2 task beside them is the candidate.
func TestSpecCandidatesReportTypeRefusalAndSkipBacklog(t *testing.T) {
	t.Parallel()
	board := []*beads.Issue{
		{ID: "gt-chore", Type: "chore", Status: "open", Priority: 2},
		{ID: "gt-p5", Type: "task", Status: "open", Priority: 5},
		{ID: "gt-open", Type: "task", Status: "open", Priority: 2},
	}
	got := specCandidates(specTown(t), 2, func(string) ([]*beads.Issue, error) { return board, nil })
	if len(got.Errors) != 0 {
		t.Fatalf("errors = %v", got.Errors)
	}
	if len(got.Candidates) != 1 || got.Candidates[0].Spec.ID != "gt-open" {
		t.Fatalf("candidates = %+v, want gt-open alone", got.Candidates)
	}
	want := map[string]string{
		"gt-chore": "type chore",
	}
	if len(got.Skipped) != len(want) {
		t.Fatalf("skipped = %+v, want one line per refusal", got.Skipped)
	}
	for _, e := range got.Skipped {
		reason, ok := want[e.Bead]
		if !ok {
			t.Errorf("unexpected skip entry %+v", e)
			continue
		}
		if wantLine := fmt.Sprintf("%s: %s (%s)", e.Bead, specdispatch.SkipNotEligible, reason); e.Line != wantLine {
			t.Errorf("skip line = %q, want %q", e.Line, wantLine)
		}
	}
}

// A bead refused as an agent or epic kind, as assigned, or as deferred gets no
// skip line: those refusals are the bead's own state or kind, and reporting them
// would print one line per such bead on every tick (gt-jr5elm).
func TestSpecCandidatesStaySilentOnKindAndStateRefusals(t *testing.T) {
	t.Parallel()
	board := []*beads.Issue{
		{ID: "gt-epic", Type: "epic", Status: "open", Priority: 2},
		{ID: "gt-agent", Type: "task", Status: "open", Priority: 2, Labels: []string{"gt:agent"}},
		{ID: "gt-assigned", Type: "task", Status: "open", Priority: 2, Assignee: "gastown/polecats/ruby"},
		{ID: "gt-deferred", Type: "task", Status: "deferred", Priority: 2},
	}
	got := specCandidates(specTown(t), 2, func(string) ([]*beads.Issue, error) { return board, nil })
	if len(got.Errors) != 0 {
		t.Fatalf("errors = %v", got.Errors)
	}
	if len(got.Candidates) != 0 {
		t.Errorf("candidates = %+v, want none", got.Candidates)
	}
	if len(got.Skipped) != 0 {
		t.Errorf("skipped = %+v, want no line for kind or state refusals", got.Skipped)
	}
}

// The dry run prints the type refusal in its skipped section and no line for the
// backlog bead: the report is built from the production candidate read, and no
// bead is slung (gt-jr5elm).
func TestSpecDispatchDryRunReportsTypeRefusalNotBacklog(t *testing.T) {
	t.Parallel()
	townRoot := specTown(t)
	board := []*beads.Issue{
		{ID: "gt-chore", Type: "chore", Status: "open", Priority: 2},
		{ID: "gt-p5", Type: "task", Status: "open", Priority: 5},
	}
	f := newFakeSpecTown()
	env := f.env()
	env.DryRun = true
	env.Candidates = func() specBoardRead {
		return specCandidates(townRoot, 2, func(string) ([]*beads.Issue, error) { return board, nil })
	}
	r := runSpecDispatchCycle(env)
	if len(f.slung) != 0 {
		t.Fatalf("dry run slung %v", f.slung)
	}
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	printSpecDispatchReport(cmd, r)
	if want := "gt-chore: not eligible (type chore)"; !strings.Contains(out.String(), want) {
		t.Errorf("dry-run output %q does not carry %q; skipped = %+v", out.String(), want, r.Skipped)
	}
	if strings.Contains(out.String(), "gt-p5") {
		t.Errorf("dry-run output %q names the backlog bead gt-p5; skipped = %+v", out.String(), r.Skipped)
	}
}

// A backlog bead past the priority ceiling is refused every tick and prints no
// skip line: the board read reports nothing for it, so a busy backlog stays out
// of the tick log (gt-jr5elm).
func TestSpecCandidatesStaySilentOnBacklogPriority(t *testing.T) {
	t.Parallel()
	board := []*beads.Issue{
		{ID: "gt-p5", Type: "task", Status: "open", Priority: 5},
		{ID: "gt-p4", Type: "task", Status: "open", Priority: 4},
	}
	got := specCandidates(specTown(t), 2, func(string) ([]*beads.Issue, error) { return board, nil })
	if len(got.Errors) != 0 {
		t.Fatalf("errors = %v", got.Errors)
	}
	if len(got.Candidates) != 0 {
		t.Errorf("candidates = %+v, want none", got.Candidates)
	}
	if len(got.Skipped) != 0 {
		t.Errorf("skipped = %+v, want no line for backlog priority", got.Skipped)
	}
}

// The first request reads its chunk in one call, a later request inside the
// chunk reads nothing, and the 9th wanted candidate costs a second call
// (gt-0kwle3). Restoring the whole-rig group read makes the first call carry
// all ten ids.
func TestTickEffChunkedChildren(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	read := specCandidateBoardRead(t, specCandidateFixture())
	var calls [][]string
	children := specCandidateChildren(root, newSpecTickReads(), read.Candidates[:10], nil, func(_ string, ids []string) (map[string][]*beads.Issue, error) {
		calls = append(calls, append([]string(nil), ids...))
		out := make(map[string][]*beads.Issue, len(ids))
		for _, id := range ids {
			out[id] = []*beads.Issue{}
		}
		return out, nil
	})
	ask := func(i int) {
		t.Helper()
		if _, err := children(read.Candidates[i].Spec.ID); err != nil {
			t.Fatalf("children %s: %v", read.Candidates[i].Spec.ID, err)
		}
	}
	ask(0)
	if len(calls) != 1 || len(calls[0]) != specChildrenChunkSize {
		t.Fatalf("the first request made calls %v, want one call of %d ids", calls, specChildrenChunkSize)
	}
	ask(5)
	if len(calls) != 1 {
		t.Errorf("a request inside the chunk made a call: %v", calls)
	}
	ask(8)
	if len(calls) != 2 || len(calls[1]) != 2 {
		t.Errorf("the 9th candidate made calls %v, want a second call of the 2 left", calls)
	}
}
