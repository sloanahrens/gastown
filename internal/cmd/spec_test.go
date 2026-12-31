package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/beads/trackerclient"
	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/hmhints"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/sling"
	"github.com/steveyegge/gastown/internal/specdispatch"
	"github.com/steveyegge/gastown/internal/townconfig"
)

const specTestDescription = "## Goal\nA thing.\n\n## Constraints\nGo.\n\n## Out of scope\nNone.\n\n## Gate\nmake gate\n\n## Size\none worker, one MR"

// specTestAcceptance is the acceptance list a shapely test bead carries: the
// lint's minimum is three items.
const specTestAcceptance = "- [ ] a\n- [ ] b\n- [ ] c"

// specConstraints is specTestDescription with its Constraints body replaced by
// body, or the section dropped when body is nil, so a fixture that changes that
// section does not depend on the wording it replaces.
func specConstraints(body *string) string {
	var out []string
	in := false
	for _, line := range strings.Split(specTestDescription, "\n") {
		if name, ok := strings.CutPrefix(line, "## "); ok {
			in = strings.EqualFold(strings.TrimSpace(name), "Constraints")
			if in && body == nil {
				continue
			}
			out = append(out, line)
			if in {
				out = append(out, *body)
			}
			continue
		}
		if !in {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// cleanSpec is a plain work bead: type task, no labels. Shape is the whole
// gate, so it must be dispatchable as it stands.
func cleanSpec(id string, priority int, created string) specdispatch.Spec {
	return specdispatch.Spec{
		ID: id, Title: "Add " + id, Type: "task", Status: "open", Priority: priority, CreatedAt: created,
		Description: specTestDescription, Acceptance: specTestAcceptance,
	}
}

// fakeSpecTown records every side effect a dispatcher tick makes.
type fakeSpecTown struct {
	specs     map[string]specdispatch.Spec
	order     []string
	roster    specRoster
	rosterErr error
	hold      string
	rigHold   map[string]string
	// rigOf is each bead's rig; a bead absent here is in gastown, the rig most
	// fixtures use.
	rigOf  map[string]string
	revert map[string]*specdispatch.Revert
	// children is each bead's direct child set, and childErrs a per-bead
	// children read failure, for the container rule.
	children map[string][]specdispatch.Child
	// blockers is each bead's blocking edges as the board's detail read returns
	// them, for the admission check. The fake hands them to the tick
	// whole, so specBoardDetails, which fills them in production, is outside its
	// path: TestSpecDispatchAdmitsOnTheEdgesTheBoardDetailsReadFilled covers that
	// wiring. An id absent here is a bead whose read answered no
	// dependencies.
	blockers map[string][]beads.IssueDep
	// showOverride is the full read the tick sees when it differs from the
	// board snapshot: the board lagged a note the read carries.
	// An id absent here falls back to specs, so the common case needs no entry.
	showOverride map[string]specdispatch.Spec
	// showSeq is what a bead's successive reads return, consumed in order with
	// the last entry repeating: the first read is the tick's re-check of the
	// board snapshot, the one before the sling is the last-moment re-read.
	// An id absent here reads from showOverride, then specs.
	showSeq   map[string][]specRead
	childErrs map[string]error
	slingErrs map[string][]error // per bead, consumed in order
	slung     []string
	// slingSeats is the seat each sling went to, positionally with slung.
	slingSeats []specdispatch.SeatChoice
	// slungResume is the resume branch each sling carried, positionally with
	// slung: "" when the dispatch started fresh.
	slungResume []string
	// slungRuns is the formula, vars and actor each sling carried, positionally
	// with slung.
	slungRuns []specdispatch.FormulaRun
	// missingFormulas names the formulas FormulaExists refuses.
	missingFormulas map[string]bool
	// originBranches is what BranchOnOrigin finds, keyed "rig/branch"; an
	// absent key is a branch that is gone from origin.
	originBranches map[string]bool
	originErr      error
	notes          map[string][]string
	labels         map[string][]string
	sleeps         int
	// lockTimeoutWriteErr fails the consecutive assignee-lock-timeout count's
	// write for the bead it names, so a test drives the path where the count
	// cannot be recorded and the bead has to be labeled instead.
	lockTimeoutWriteErr map[string]error
	// contentionWriteErr fails the contention schedule's write for the bead it
	// names, so a test drives the path where the schedule cannot be recorded.
	contentionWriteErr map[string]error
	// clearContentionErr fails the contention schedule's clear for the bead it
	// names, so a test drives the path where a stale schedule cannot be taken
	// off a bead that dispatched anyway.
	clearContentionErr map[string]error
	// lockTimeoutHistoryErr fails the read of the bead's lock-timeout history,
	// so a test drives the path where the dispatcher cannot tell a lost count
	// from a fresh bead.
	lockTimeoutHistoryErr error
	// unlabelErrs fails the split label's removal for the bead it names, so a
	// test drives the path where the stale label cannot be taken off and the
	// bead has to stay held.
	unlabelErrs map[string]error
	// unlabels records each label removal the fake's remove seam made, in order.
	unlabels     []string
	slingRecords []specSlingRecord
	// mu guards the fields the tick's concurrent slings touch (the show
	// sequence, the sling record, sleeps); the rest run on the tick goroutine.
	mu sync.Mutex
	// seats overrides the tick's budget seats; nil is the default pool, which
	// reserves no label and so holds a needs-pro bead.
	seats []specdispatch.Seat
	// maxTotal is polecat_pool.max_total as the tick reads it: 0 is a town
	// with no total cap, which is what the budget tests without one get.
	maxTotal int
	// omThreshold is each rig's review threshold as the overrun box reads it,
	// omThresholdErr a rig whose read fails, and omThresholdReads how many
	// times the tick asked for each rig. A rig in neither map
	// sets no threshold.
	omThreshold      map[string]float64
	omThresholdErr   map[string]error
	omThresholdReads map[string]int
	// targets is each rig's target inventory as the lint's path check reads it.
	// A rig absent here asks no path question, which is what a
	// fixture that does not care about one gets.
	targets map[string]*specdispatch.TargetTree
	// claims is the target-claim peer set the tick reads for a candidate, keyed
	// by that candidate's id; an absent key is a rig that holds no other bead's
	// claim. claimErr fails the read for every candidate.
	claims   map[string][]specdispatch.Claimant
	claimErr error
	// aheadComments is each bead's comments as the estimate-ahead pass reads
	// them; an id absent here has none.
	aheadComments map[string][]beads.Comment
	// aheadErr fails the estimate-ahead pass's read of the bead it names.
	aheadErr map[string]error
	// aheadReads names the beads the estimate-ahead pass read, in order.
	aheadReads []string
}

// specTestNow is the tick clock every dispatch test runs at.
var specTestNow = time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

// specRead is one full read of a bead: the spec Show returns, or the error it
// fails with, so a sequence can pin a bead that changes between the tick's
// re-check and the sling.
type specRead struct {
	spec specdispatch.Spec
	err  error
}

// specSlingRecord is one sling the fake saw, kept in candidate order.
type specSlingRecord struct {
	order  int
	id     string
	seat   specdispatch.SeatChoice
	resume string
	run    specdispatch.FormulaRun
}

// rigOfBead is id's rig, gastown unless the test says otherwise.
func (f *fakeSpecTown) rigOfBead(id string) string {
	if rig := f.rigOf[id]; rig != "" {
		return rig
	}
	return "gastown"
}

func newFakeSpecTown(specs ...specdispatch.Spec) *fakeSpecTown {
	f := &fakeSpecTown{specs: map[string]specdispatch.Spec{}, rigHold: map[string]string{}, revert: map[string]*specdispatch.Revert{},
		slingErrs: map[string][]error{}, originBranches: map[string]bool{}, notes: map[string][]string{}, labels: map[string][]string{},
		children: map[string][]specdispatch.Child{}, childErrs: map[string]error{}, showSeq: map[string][]specRead{}, blockers: map[string][]beads.IssueDep{},
		omThreshold: map[string]float64{}, omThresholdErr: map[string]error{}, omThresholdReads: map[string]int{},
		aheadComments: map[string][]beads.Comment{}, aheadErr: map[string]error{},
		lockTimeoutWriteErr: map[string]error{}, contentionWriteErr: map[string]error{},
		clearContentionErr: map[string]error{},
		unlabelErrs:        map[string]error{}}
	for _, s := range specs {
		f.specs[s.ID] = s
	}
	return f
}

// dropContention takes the contention label and the schedule off a bead, as
// production's specDropContentionFrom does. It removes the
// label and the three contention keys and nothing else, so a test can assert
// that the bead's other labels and metadata survive. A test wires it as the
// env's writer: the fake's own env drops nothing by default, so a test that
// asserts the drop is the one that asked for it.
func (f *fakeSpecTown) dropContention(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.specs[id]
	fields := map[string]any{}
	if len(s.Metadata) > 0 {
		if err := json.Unmarshal(s.Metadata, &fields); err != nil {
			return err
		}
	}
	delete(fields, specdispatch.ContentionFirstKey)
	delete(fields, specdispatch.ContentionAttemptsKey)
	delete(fields, specdispatch.ContentionRetryAtKey)
	if len(fields) == 0 {
		s.Metadata = nil
	} else {
		meta, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		s.Metadata = meta
	}
	s.Labels = slices.DeleteFunc(s.Labels, func(l string) bool { return l == specdispatch.ContentionLabel })
	f.specs[id] = s
	f.labels[id] = slices.DeleteFunc(f.labels[id], func(l string) bool { return l == specdispatch.ContentionLabel })
	return nil
}

// productionCandidates is the tick's candidate read run through the production
// board read: specCandidatesDropping over specReadyBoardFrom, with the fake's
// split beads on the split list and its other beads on the ready list, and the
// split route's trigger applied through the fake's own note and label seams.
// The split route's classification is then the production one, not a copy the
// fake keeps. A trigger of 0 drops nothing.
func (f *fakeSpecTown) productionCandidates(t *testing.T, splitOver float64, dryRun bool) func() specBoardRead {
	t.Helper()
	townRoot := specTown(t)
	notDocked := func(string, string) (bool, string) { return false, "" }
	return func() specBoardRead {
		store := &specReadyStub{}
		for _, s := range f.specs {
			issue := issueOfSpec(s)
			if s.HasLabel(specdispatch.SplitLabel) {
				store.split = append(store.split, &issue)
			} else {
				store.issues = append(store.issues, &issue)
			}
		}
		var drop specSplitStaleDrop
		if splitOver > 0 && !dryRun {
			drop = specSplitStaleDropper(splitOver, false, f.annotateOnce, f.removeLabel)
		}
		return specCandidatesDropping(townRoot, 2, func(string) ([]*beads.Issue, error) { return specReadyBoardFrom(store) }, notDocked, nil, drop, nil, nil)
	}
}

// annotateOnce is the fake's once-keyed annotate seam: a comment whose key is
// already on the bead is not written a second time.
func (f *fakeSpecTown) annotateOnce(id, key, text string) error {
	for _, n := range f.notes[id] {
		if strings.HasPrefix(n, key) {
			return nil
		}
	}
	f.notes[id] = append(f.notes[id], text)
	return nil
}

// removeLabel takes a label off a bead and records the write, as production's
// poolBeadLabelRemove does. A bead whose write the test failed keeps its label.
func (f *fakeSpecTown) removeLabel(id, label string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.unlabelErrs[id]; err != nil {
		return err
	}
	s := f.specs[id]
	s.Labels = slices.DeleteFunc(s.Labels, func(l string) bool { return l == label })
	f.specs[id] = s
	f.labels[id] = slices.DeleteFunc(f.labels[id], func(l string) bool { return l == label })
	f.unlabels = append(f.unlabels, id+":"+label)
	return nil
}

// specDispatchTestInFlight is the fixture's sling cap: above every candidate
// count a fake town is built with, so the fixture's tests that predate the cap
// keep running their candidates at once. A test about the cap sets
// env.MaxInFlight itself.
const specDispatchTestInFlight = 64

func (f *fakeSpecTown) env() specDispatchEnv {
	seats := f.seats
	if seats == nil {
		seats = []specdispatch.Seat{
			{Agent: "deepseek-flash", Cap: 2},
			{Agent: "claude-sonnet", Cap: 2},
		}
	}
	// A fixed seed keeps the seat draw the same on every run.
	budget := specdispatch.Budget{Seats: seats, MaxTotal: f.maxTotal, Rand: rand.New(rand.NewSource(1))}
	return specDispatchEnv{
		// A cap no fixture candidate count reaches, so a test that is not
		// about the cap runs its candidates as it always did. A test that
		// measures the cap sets MaxInFlight itself.
		MaxInFlight: specDispatchTestInFlight,
		Hold:        func() string { return f.hold },
		Candidates: func() specBoardRead {
			var list []specdispatch.Spec
			var skipped []specDispatchEntry
			labeled := 0
			for _, s := range f.specs {
				if s.HasLabel(specdispatch.DispatchFailedLabel) {
					labeled++
					continue
				}
				if ok, why := specdispatch.Eligible(s, 2); ok {
					list = append(list, s)
				} else if specdispatch.BoardCarried(s) {
					// specCandidates reports a board-carried refusal rather
					// than dropping it unseen.
					skipped = append(skipped, specDispatchEntry{Bead: s.ID, Rig: f.rigOfBead(s.ID), Line: fmt.Sprintf("%s: not eligible (%s)", s.ID, why)})
				}
			}
			specdispatch.Order(list)
			sort.Slice(skipped, func(i, j int) bool { return skipped[i].Bead < skipped[j].Bead })
			out := make([]specCandidate, 0, len(list))
			for _, s := range list {
				out = append(out, specCandidate{Spec: s, Rig: f.rigOfBead(s.ID), Blockers: f.blockers[s.ID]})
			}
			return specBoardRead{Candidates: out, LabeledFailed: labeled, Skipped: skipped}
		},
		Show: func(id string) (specdispatch.Spec, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if seq := f.showSeq[id]; len(seq) > 0 {
				r := seq[0]
				if len(seq) > 1 {
					f.showSeq[id] = seq[1:]
				}
				return r.spec, r.err
			}
			if s, ok := f.showOverride[id]; ok {
				return s, nil
			}
			s, ok := f.specs[id]
			if !ok {
				return s, errors.New("not found")
			}
			return s, nil
		},
		Children: func(id string) ([]specdispatch.Child, error) {
			if err := f.childErrs[id]; err != nil {
				return nil, err
			}
			return f.children[id], nil
		},
		RigHold: func(rig string) string { return f.rigHold[rig] },
		OMThreshold: func(rig string) (float64, error) {
			f.omThresholdReads[rig]++
			if err := f.omThresholdErr[rig]; err != nil {
				return 0, err
			}
			return f.omThreshold[rig], nil
		},
		RevertInFlight: func(rig string) *specdispatch.Revert { return f.revert[rig] },
		Target:         func(rig string) *specdispatch.TargetTree { return f.targets[rig] },
		Claims: func(beadID string) ([]specdispatch.Claimant, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.claimErr != nil {
				return nil, f.claimErr
			}
			return f.claims[beadID], nil
		},
		BranchOnOrigin: func(rig, branch string) (bool, error) {
			if f.originErr != nil {
				return false, f.originErr
			}
			return f.originBranches[rig+"/"+branch], nil
		},
		FormulaExists: func(_, name string) error {
			if f.missingFormulas[name] {
				return errors.New("formula not found")
			}
			return nil
		},
		Roster: func() (specRoster, error) { return f.roster, f.rosterErr },
		// The fake town has no seat picture to re-read, so every planned sling
		// passes the recount; a test that wants one sets it.
		RecountSeat: func(agent string) (specSeatRecount, error) { return specSeatRecount{}, nil },
		// The estimate-ahead pass reads the bead from the fake's own specs,
		// with the comments the test set.
		EstimateAheadRead: func(_ context.Context, id string) (*beads.Issue, []beads.Comment, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.aheadReads = append(f.aheadReads, id)
			if err := f.aheadErr[id]; err != nil {
				return nil, nil, err
			}
			issue := specAheadIssue(f.specs[id])
			issue.Dependencies = f.blockers[id]
			return &issue, f.aheadComments[id], nil
		},
		Annotate: func(id, key, text string) error {
			for _, n := range f.notes[id] {
				if strings.HasPrefix(n, key) {
					return nil
				}
			}
			f.notes[id] = append(f.notes[id], text)
			return nil
		},
		AddLabel: func(id, label string) error {
			f.labels[id] = append(f.labels[id], label)
			s := f.specs[id]
			s.Labels = append(s.Labels, label)
			f.specs[id] = s
			return nil
		},
		RemoveLabel: f.removeLabel,
		// The bead's metadata is the fake's own record: the count a deferred
		// sling writes is read back by the next tick's fresh read, as bd's
		// metadata is.
		RecordLockTimeout: func(id string, attempts int) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if err := f.lockTimeoutWriteErr[id]; err != nil {
				return err
			}
			s := f.specs[id]
			s.Metadata = fmt.Appendf(nil, `{%q:%d}`, specdispatch.LockTimeoutAttemptsKey, attempts)
			f.specs[id] = s
			return nil
		},
		ClearLockTimeout: func(id string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			s := f.specs[id]
			s.Metadata = nil
			f.specs[id] = s
			return nil
		},
		// The bead's metadata carries the contention schedule the same way:
		// the next tick's fresh read parses back what a deferred sling wrote.
		RecordContention: func(id string, rec specdispatch.ContentionState) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if err := f.contentionWriteErr[id]; err != nil {
				return err
			}
			s := f.specs[id]
			s.Metadata = fmt.Appendf(nil, `{%q:%q,%q:%d,%q:%q}`,
				specdispatch.ContentionFirstKey, rec.First.UTC().Format(time.RFC3339),
				specdispatch.ContentionAttemptsKey, rec.Attempts,
				specdispatch.ContentionRetryAtKey, rec.RetryAt.UTC().Format(time.RFC3339))
			f.specs[id] = s
			return nil
		},
		ClearContention: func(id string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if err := f.clearContentionErr[id]; err != nil {
				return err
			}
			s := f.specs[id]
			s.Metadata = nil
			f.specs[id] = s
			return nil
		},
		// The bead's comments are the fake's notes: the marker a deferral
		// writes is what the next read of the history finds.
		LockTimeoutRecorded: func(id string) (bool, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.lockTimeoutHistoryErr != nil {
				return false, f.lockTimeoutHistoryErr
			}
			return specdispatch.LockTimeoutRecorded(f.notes[id]), nil
		},
		Sling: func(c specCandidate, resumeBranch string, seat specdispatch.SeatChoice) (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if errs := f.slingErrs[c.Spec.ID]; len(errs) > 0 {
				f.slingErrs[c.Spec.ID] = errs[1:]
				if errs[0] != nil {
					return "", errs[0]
				}
			}
			// The tick's slings run concurrently; the record keeps candidate
			// order through c.order so the assertions on it stay exact.
			f.slingRecords = append(f.slingRecords, specSlingRecord{order: c.order, id: c.Spec.ID, seat: seat, resume: resumeBranch, run: c.Run})
			sort.SliceStable(f.slingRecords, func(i, j int) bool { return f.slingRecords[i].order < f.slingRecords[j].order })
			f.slung, f.slingSeats, f.slungResume, f.slungRuns = nil, nil, nil, nil
			for _, rec := range f.slingRecords {
				f.slung = append(f.slung, rec.id)
				f.slingSeats = append(f.slingSeats, rec.seat)
				f.slungResume = append(f.slungResume, rec.resume)
				f.slungRuns = append(f.slungRuns, rec.run)
			}
			s := f.specs[c.Spec.ID]
			s.Status, s.Assignee = "hooked", "gastown/polecats/p"
			f.specs[c.Spec.ID] = s
			return "p", nil
		},
		Sleep:    func(time.Duration) { f.mu.Lock(); f.sleeps++; f.mu.Unlock() },
		Now:      func() time.Time { return specTestNow },
		Template: specdispatch.Template{Sections: specdispatch.DefaultSections, Source: "built-in"},
		Budget:   budget,
		PerTick:  1,
		// The strict gate, so a test that cares about a refusal says so with
		// its fixture rather than by opting out of the town's default (warn).
		MaxPriority: 2,
		ShapeGate:   specdispatch.ShapeGateRefuse,
	}
}

func TestSpecDispatchSlingsInDeterministicOrder(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(
		cleanSpec("gt-late", 2, "2026-09-29T12:00:00Z"),
		cleanSpec("gt-urgent", 1, "2026-09-29T13:00:00Z"),
		cleanSpec("gt-early", 2, "2026-09-29T10:00:00Z"),
	)
	env := f.env()
	env.PerTick = 3
	r := runSpecDispatchCycle(env)
	if got := strings.Join(f.slung, " "); got != "gt-urgent gt-early gt-late" {
		t.Fatalf("slung %q, want priority then created order", got)
	}
	if len(r.Dispatched) != 3 {
		t.Fatalf("report = %+v", r)
	}
	// The seat draw is random among the mix's free seats, so the agents are
	// not fixed; no seat may exceed its cap, and every sling takes one.
	counts := map[string]int{}
	for _, seat := range f.slingSeats {
		counts[seat.Agent]++
	}
	if counts["deepseek-flash"]+counts["claude-sonnet"] != 3 {
		t.Errorf("seats = %+v, want three slings on the mix's agents", f.slingSeats)
	}
	for agent, n := range counts {
		if n > 2 {
			t.Errorf("seat %s took %d slings, past its cap of 2", agent, n)
		}
	}
}

// The shape gate is the operator's (polecat_pool.shape_gate, gt-cq5gb): warn
// holds a bead the lint refuses and leaves the verdict on it once, refuse also
// labels the held bead needs-shape, off runs no lint at all, and a bead the
// operator waived with spec-shape-waived dispatches under any gate.
func TestSpecDispatchShapeGate(t *testing.T) {
	t.Parallel()
	shapeless := func() specdispatch.Spec {
		s := cleanSpec("gt-bad", 1, "2026-09-29T10:00:00Z")
		s.Description = strings.Replace(s.Description, "## Gate\nmake gate", "", 1)
		return s
	}
	const refusedLine = "gt-bad: spec lint refused: ## Gate: section missing"

	t.Run("warn holds and notes", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(shapeless())
		env := f.env()
		env.ShapeGate = specdispatch.ShapeGateWarn
		r := runSpecDispatchCycle(env)
		if len(f.slung) != 0 || len(r.Dispatched) != 0 {
			t.Fatalf("warn slung a refused bead: slung %v report %+v", f.slung, r)
		}
		if len(r.Skipped) != 1 || r.Skipped[0].Line != "gt-bad: unshaped: ## Gate (1d)" {
			t.Fatalf("skipped = %+v, want one unshaped hold", r.Skipped)
		}
		if len(f.labels["gt-bad"]) != 0 {
			t.Errorf("warn must not label the bead: %v", f.labels["gt-bad"])
		}
		if n := f.notes["gt-bad"]; len(n) != 1 || !strings.HasPrefix(n[0], "SHAPE: ## Gate: section missing") {
			t.Errorf("notes = %v, want one SHAPE note", n)
		}
		// A second tick holds and reports the bead again, but writes no second
		// note for the same verdict.
		r = runSpecDispatchCycle(env)
		if len(r.Skipped) != 1 {
			t.Fatalf("second tick skipped = %+v", r.Skipped)
		}
		if n := f.notes["gt-bad"]; len(n) != 1 {
			t.Errorf("verdict noted %d times, want once", len(n))
		}
	})

	t.Run("waived slings despite the refusal", func(t *testing.T) {
		t.Parallel()
		for _, gate := range []string{specdispatch.ShapeGateWarn, specdispatch.ShapeGateRefuse} {
			waived := shapeless()
			waived.Labels = []string{specdispatch.ShapeWaivedLabel}
			f := newFakeSpecTown(waived)
			env := f.env()
			env.ShapeGate = gate
			r := runSpecDispatchCycle(env)
			if len(f.slung) != 1 || len(r.Dispatched) != 1 || len(r.Skipped) != 0 || len(r.Refused) != 0 {
				t.Fatalf("%s gate held a waived bead: slung %v report %+v", gate, f.slung, r)
			}
			if len(f.labels["gt-bad"]) != 0 {
				t.Errorf("%s gate labeled a waived bead: %v", gate, f.labels["gt-bad"])
			}
			if n := f.notes["gt-bad"]; len(n) != 1 || !strings.HasPrefix(n[0], "SHAPE: ## Gate: section missing") {
				t.Errorf("%s gate notes = %v, want one SHAPE note", gate, n)
			}
			if !strings.Contains(r.Dispatched[0].Line, "SHAPE: ## Gate: section missing") {
				t.Errorf("%s dispatch line %q must carry the verdict", gate, r.Dispatched[0].Line)
			}
		}
	})

	t.Run("refuse skips and labels", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(shapeless())
		r := runSpecDispatchCycle(f.env()) // the fixture's gate is refuse
		if len(f.slung) != 0 || len(r.Refused) != 1 || r.Refused[0].Line != refusedLine {
			t.Fatalf("slung %v refused %+v", f.slung, r.Refused)
		}
		if got := f.labels["gt-bad"]; len(got) != 1 || got[0] != "needs-shape" {
			t.Errorf("labels = %v, want needs-shape once", got)
		}
		if n := f.notes["gt-bad"]; len(n) != 1 || !strings.HasPrefix(n[0], "SHAPE: ## Gate: section missing") {
			t.Errorf("notes = %v, want one SHAPE note", n)
		}
	})

	t.Run("off runs no lint", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(shapeless())
		env := f.env()
		env.ShapeGate = specdispatch.ShapeGateOff
		r := runSpecDispatchCycle(env)
		if len(f.slung) != 1 || len(r.Refused) != 0 || len(f.notes) != 0 || len(f.labels) != 0 {
			t.Fatalf("off gate still gated: slung %v report %+v notes %v labels %v", f.slung, r, f.notes, f.labels)
		}
	})
}

// A bead the refuse gate labeled needs-shape keeps the label until it lints
// clean, and the tick that finds it clean takes the label off, so the overseer's
// reshape queue lists only the beads still to reshape.
func TestSpecDispatchShapeGateDropsAStaleNeedsShape(t *testing.T) {
	t.Parallel()
	stale := func() specdispatch.Spec {
		s := cleanSpec("gt-ok", 1, "2026-09-29T10:00:00Z")
		s.Labels = []string{specShapeLabel}
		return s
	}

	t.Run("clean bead drops the label and is slung", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(stale())
		r := runSpecDispatchCycle(f.env())
		if len(f.unlabels) != 1 || f.unlabels[0] != "gt-ok:needs-shape" {
			t.Fatalf("unlabels = %v, want the stale label removed once", f.unlabels)
		}
		if len(f.slung) != 1 || len(r.Dispatched) != 1 {
			t.Fatalf("slung %v report %+v, want the clean bead slung", f.slung, r)
		}
	})

	t.Run("dry run keeps the label", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(stale())
		env := f.env()
		env.DryRun = true
		runSpecDispatchCycle(env)
		if len(f.unlabels) != 0 {
			t.Fatalf("dry run removed labels: %v", f.unlabels)
		}
		if got := f.specs["gt-ok"].Labels; !slices.Contains(got, specShapeLabel) {
			t.Errorf("dry run dropped the label: %v", got)
		}
	})

	t.Run("failed removal is reported and the bead still slings", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(stale())
		f.unlabelErrs["gt-ok"] = errors.New("label write refused")
		r := runSpecDispatchCycle(f.env())
		if len(r.Errors) != 1 || r.Errors[0] != "gt-ok: unlabel: label write refused" {
			t.Fatalf("errors = %q, want one unlabel error", r.Errors)
		}
		if len(f.slung) != 1 {
			t.Fatalf("slung %v, want the clean bead still slung", f.slung)
		}
	})
}

// A held unshaped bead spends no seat and does not block the shaped beads
// behind it: the hold is a skip, not a stop (gt-f8ppx acceptance 4).
func TestSpecDispatchUnshapedHoldSpendsNoSeat(t *testing.T) {
	t.Parallel()
	bad := cleanSpec("gt-bad", 1, "2026-09-29T10:00:00Z")
	bad.Description = strings.Replace(bad.Description, "## Gate\nmake gate", "", 1)
	good := cleanSpec("gt-good", 2, "2026-09-29T11:00:00Z")
	f := newFakeSpecTown(bad, good)
	env := f.env()
	env.ShapeGate = specdispatch.ShapeGateWarn
	env.PerTick = 1 // the held bead must not spend the one slot
	r := runSpecDispatchCycle(env)
	if got := strings.Join(f.slung, " "); got != "gt-good" {
		t.Fatalf("slung %q, want only the shaped bead", got)
	}
	if len(r.Skipped) != 1 || r.Skipped[0].Bead != "gt-bad" {
		t.Fatalf("skipped = %+v, want the unshaped bead held", r.Skipped)
	}
	if len(r.Dispatched) != 1 || r.Dispatched[0].Bead != "gt-good" {
		t.Fatalf("dispatched = %+v, want the shaped bead behind the hold", r.Dispatched)
	}
}

// specFromIssue copies the actor that filed the bead: the unshaped hold shows
// it as the pile's filer.
func TestSpecCreatedByFilledFromIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		issue *beads.Issue
		want  string
	}{
		{"an agent filed it", &beads.Issue{ID: "gt-x", CreatedBy: "town/crew/overseer"}, "town/crew/overseer"},
		{"no filer recorded", &beads.Issue{ID: "gt-y"}, ""},
		{"nil issue", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := specFromIssue(tc.issue).CreatedBy; got != tc.want {
				t.Errorf("CreatedBy = %q, want %q", got, tc.want)
			}
		})
	}
}

// specUnshapedBead is an unshaped bead created days before the tick clock and
// filed by an agent, as the board read reduces it.
func specUnshapedBead(id string, created time.Time) specdispatch.Spec {
	s := cleanSpec(id, 1, created.Format(time.RFC3339))
	s.Description = strings.Replace(s.Description, "## Gate\nmake gate", "", 1)
	issue := issueOfSpec(s)
	issue.CreatedBy = "town/crew/overseer"
	return specFromIssue(&issue)
}

// An unshaped bead's skipped entry says how many whole days it has waited, on
// the tick's clock.
func TestSpecUnshapedAgeDays(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(specUnshapedBead("gt-bad", specTestNow.Add(-6*24*time.Hour)))
	env := f.env()
	env.ShapeGate = specdispatch.ShapeGateWarn
	r := runSpecDispatchCycle(env)
	if len(r.Skipped) != 1 || r.Skipped[0].Bead != "gt-bad" {
		t.Fatalf("skipped = %+v, want the unshaped hold", r.Skipped)
	}
	e := r.Skipped[0]
	if e.AgeDays != 6 {
		t.Errorf("AgeDays = %d, want 6", e.AgeDays)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal entry: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal entry: %v", err)
	}
	if got := fields["age_days"]; got != float64(6) {
		t.Errorf("age_days = %v in %s, want 6", got, raw)
	}
}

// An unshaped bead's skipped entry names who filed it, and its line ends with
// the age and filer, which is what the daemon tick line renders.
func TestSpecUnshapedAgeFilerShown(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(specUnshapedBead("gt-bad", specTestNow.Add(-6*24*time.Hour)))
	env := f.env()
	env.ShapeGate = specdispatch.ShapeGateWarn
	r := runSpecDispatchCycle(env)
	if len(r.Skipped) != 1 || r.Skipped[0].Bead != "gt-bad" {
		t.Fatalf("skipped = %+v, want the unshaped hold", r.Skipped)
	}
	e := r.Skipped[0]
	if e.Filer != "town/crew/overseer" {
		t.Errorf("Filer = %q, want the town filer", e.Filer)
	}
	const want = " (6d, filer town/crew/overseer)"
	if !strings.HasSuffix(e.Line, want) {
		t.Errorf("line = %q, want it to end with %q", e.Line, want)
	}
}

// A skip that is not a shape hold carries neither the age nor the filer: the
// fields name the unshaped pile alone.
func TestSpecUnshapedAgeOmittedForOtherReasons(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(
		cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"),
		cleanSpec("gt-b", 2, "2026-09-29T11:00:00Z"),
	)
	env := f.env()
	env.PerTick = 1 // one bead slings; the other is skipped for the limit
	r := runSpecDispatchCycle(env)
	if len(r.Skipped) != 1 || r.Skipped[0].Bead != "gt-b" {
		t.Fatalf("skipped = %+v, want the bead over the limit", r.Skipped)
	}
	raw, err := json.Marshal(r.Skipped[0])
	if err != nil {
		t.Fatalf("marshal entry: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal entry: %v", err)
	}
	for _, key := range []string{"age_days", "filer"} {
		if _, ok := fields[key]; ok {
			t.Errorf("%s is set on a non-shape skip: %s", key, raw)
		}
	}
}

// An unreadable created_at is not shown as an age of zero, and a stamp ahead
// of the tick's clock is no wait at all.
func TestSpecUnshapedAgeUnreadable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		created string
		want    string
	}{
		{"unreadable stamp is no age", "not-a-date", "gt-bad: unshaped: ## Gate (filer town/crew/overseer)"},
		{"a future stamp is no wait", specTestNow.Add(48 * time.Hour).Format(time.RFC3339), "gt-bad: unshaped: ## Gate (0d, filer town/crew/overseer)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := cleanSpec("gt-bad", 1, tc.created)
			s.Description = strings.Replace(s.Description, "## Gate\nmake gate", "", 1)
			issue := issueOfSpec(s)
			issue.CreatedBy = "town/crew/overseer"
			f := newFakeSpecTown(specFromIssue(&issue))
			env := f.env()
			env.ShapeGate = specdispatch.ShapeGateWarn
			r := runSpecDispatchCycle(env)
			if len(r.Skipped) != 1 || r.Skipped[0].Bead != "gt-bad" {
				t.Fatalf("skipped = %+v, want the unshaped hold", r.Skipped)
			}
			if got := r.Skipped[0].Line; got != tc.want {
				t.Errorf("line = %q, want %q", got, tc.want)
			}
			if got := r.Skipped[0].AgeDays; got != 0 {
				t.Errorf("AgeDays = %d, want none", got)
			}
		})
	}
}

// specUnshapedWithStamp is an unshaped spec whose created_at and created_by are
// given as written, so a test controls the stamp the age reads and the filer
// the line names.
func specUnshapedWithStamp(created, filer string) specdispatch.Spec {
	s := cleanSpec("gt-bad", 1, created)
	s.Description = strings.Replace(s.Description, "## Gate\nmake gate", "", 1)
	issue := issueOfSpec(s)
	issue.CreatedBy = filer
	return specFromIssue(&issue)
}

// The age is read from the stamp bd stores: RFC3339 with fractional seconds and
// a zone offset, not the whole-second UTC stamp the other fixtures write.
func TestSpecUnshapedAgeReadsStoredStamp(t *testing.T) {
	t.Parallel()
	zone := time.FixedZone("CDT", -5*60*60)
	created := specTestNow.Add(-6*24*time.Hour - 654321*time.Microsecond).In(zone).Format(time.RFC3339Nano)
	f := newFakeSpecTown(specUnshapedWithStamp(created, "town/crew/overseer"))
	env := f.env()
	env.ShapeGate = specdispatch.ShapeGateWarn
	r := runSpecDispatchCycle(env)
	if len(r.Skipped) != 1 || r.Skipped[0].Bead != "gt-bad" {
		t.Fatalf("skipped = %+v, want the unshaped hold", r.Skipped)
	}
	e := r.Skipped[0]
	if e.AgeDays != 6 {
		t.Errorf("AgeDays = %d for created_at %q, want 6", e.AgeDays, created)
	}
	const want = "gt-bad: unshaped: ## Gate (6d, filer town/crew/overseer)"
	if e.Line != want {
		t.Errorf("line = %q, want %q", e.Line, want)
	}
}

// A filer name that carries a control character is written escaped in the tick
// line, so it cannot drive the terminal or start a line of its own.
func TestSpecUnshapedAgeFilerEscaped(t *testing.T) {
	t.Parallel()
	const filer = "town/crew/over\x1b[31mseer\nforged: ok"
	f := newFakeSpecTown(specUnshapedWithStamp(specTestNow.Add(-6*24*time.Hour).Format(time.RFC3339), filer))
	env := f.env()
	env.ShapeGate = specdispatch.ShapeGateWarn
	r := runSpecDispatchCycle(env)
	if len(r.Skipped) != 1 || r.Skipped[0].Bead != "gt-bad" {
		t.Fatalf("skipped = %+v, want the unshaped hold", r.Skipped)
	}
	const want = `gt-bad: unshaped: ## Gate (6d, filer town/crew/over\x1b[31mseer\nforged: ok)`
	if got := r.Skipped[0].Line; got != want {
		t.Errorf("line = %q, want %q", got, want)
	}
}

// A bead parked for a person or by a ruling never reaches the sling: the
// dispatcher reads the shared hold rule over the fresh bead and holds it out of
// the candidate set, so no tick spends a sling the guard then refuses.
// The intake is a filter, so the drop is silent — the assertion
// that matters is that no attempt was made.
func TestSpecDispatchHoldsParkedBeads(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		edit func(*specdispatch.Spec)
	}{
		// The spelling the landing worker writes, and the one the ready args'
		// exclude list never carried.
		{"gt:needs-human", func(s *specdispatch.Spec) { s.Labels = []string{"gt:needs-human"} }},
		{"operator", func(s *specdispatch.Spec) { s.Labels = []string{"operator"} }},
		{"design ruling", func(s *specdispatch.Spec) { s.Design = "do not redispatch: park it." }},
		{"notes ruling", func(s *specdispatch.Spec) { s.Notes = "do not redispatch" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z")
			tc.edit(&s)
			f := newFakeSpecTown(s)
			r := runSpecDispatchCycle(f.env())
			if len(f.slung) != 0 || len(r.Dispatched) != 0 || len(r.Skipped) != 0 {
				t.Fatalf("a parked bead was taken: slung %v skipped %+v report %+v", f.slung, r.Skipped, r)
			}
		})
	}
}

// The control: the same tick still slings a bead that carries no hold, so the
// cases above are not passing because the tick did nothing at all.
func TestSpecDispatchSlingsAnUnheldBead(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	r := runSpecDispatchCycle(f.env())
	if len(f.slung) != 1 || f.slung[0] != "gt-a" || len(r.Dispatched) != 1 {
		t.Fatalf("slung %v report %+v, want the unheld bead taken", f.slung, r)
	}
}

// needs-pro was the pro seat's selector. The reserved seat is retired, so the
// shared rule's hold on the label stands and the tick dispatches nothing.
func TestSpecDispatchHoldsNeedsPro(t *testing.T) {
	t.Parallel()
	pro := cleanSpec("gt-pro", 1, "2026-09-29T10:00:00Z")
	pro.Labels = []string{"needs-pro"}

	f := newFakeSpecTown(pro)
	r := runSpecDispatchCycle(f.env())
	if len(f.slung) != 0 || len(r.Dispatched) != 0 {
		t.Fatalf("slung %v report %+v, want a needs-pro bead held", f.slung, r)
	}
}

// A bead whose children are open is a container, so it is held under any gate
// and spends no seat; one whose children have all closed is a unit of work
// again.
func TestSpecDispatchOpenChildrenHoldTheContainer(t *testing.T) {
	t.Parallel()
	container := cleanSpec("gt-container", 1, "2026-09-29T10:00:00Z")
	landed := cleanSpec("gt-landed", 2, "2026-09-29T11:00:00Z")

	t.Run("open child holds, under the off gate too", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(container)
		f.children["gt-container"] = []specdispatch.Child{
			{ID: "gt-container.1", Status: "open"},
			{ID: "gt-container.2", Status: "closed"},
		}
		env := f.env()
		env.ShapeGate = specdispatch.ShapeGateOff // shape is no gate; the container rule still is
		r := runSpecDispatchCycle(env)
		if len(f.slung) != 0 || len(r.Dispatched) != 0 {
			t.Fatalf("slung a container: slung %v report %+v", f.slung, r)
		}
		want := "gt-container: held: container: open child gt-container.1"
		if len(r.Skipped) != 1 || r.Skipped[0].Line != want {
			t.Fatalf("skipped = %+v, want %q", r.Skipped, want)
		}
	})

	t.Run("all children closed slings", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(container, landed)
		f.children["gt-container"] = []specdispatch.Child{
			{ID: "gt-container.1", Status: "closed"},
			{ID: "gt-container.2", Status: "tombstone"},
		}
		r := runSpecDispatchCycle(f.env())
		if got := strings.Join(f.slung, " "); got != "gt-container" {
			t.Fatalf("slung %q, want the container whose children all landed", got)
		}
		if len(r.Dispatched) != 1 || r.Dispatched[0].Bead != "gt-container" {
			t.Fatalf("dispatched = %+v", r.Dispatched)
		}
	})

	t.Run("an unreadable child set holds", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(container)
		f.childErrs["gt-container"] = errors.New("bd children: boom")
		r := runSpecDispatchCycle(f.env())
		if len(f.slung) != 0 {
			t.Fatalf("slung a bead whose children could not be read: %v", f.slung)
		}
		if len(r.Errors) != 1 || !strings.Contains(r.Errors[0], "cannot read children") {
			t.Fatalf("errors = %+v, want one children-read failure", r.Errors)
		}
	})

	// containerFromRow draws the candidate from a ready-board row, so the two
	// cases below run on what the board actually hands the tick: a row whose
	// dependent_count is zero because bd counts blocks edges only.
	containerFromRow := func(t *testing.T, dependentCount int) specdispatch.Spec {
		t.Helper()
		desc, err := json.Marshal(specTestDescription)
		if err != nil {
			t.Fatal(err)
		}
		accept, err := json.Marshal(specTestAcceptance)
		if err != nil {
			t.Fatal(err)
		}
		rows := fmt.Sprintf(`[{"id":"gt-container","issue_type":"task","status":"open","priority":1,`+
			`"created_at":"2026-09-29T10:00:00Z","description":%s,"acceptance_criteria":%s,"dependent_count":%d}]`,
			desc, accept, dependentCount)
		issues, _, err := beads.DecodeReadyBoard([]byte(rows))
		if err != nil || len(issues) != 1 {
			t.Fatalf("decode board: %d issues, %v", len(issues), err)
		}
		return specFromIssue(issues[0])
	}

	t.Run("a row that counts no dependents still reads its children", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(containerFromRow(t, 0))
		f.children["gt-container"] = []specdispatch.Child{{ID: "gt-container.1", Status: "open"}}
		r := runSpecDispatchCycle(f.env())
		if len(f.slung) != 0 || len(r.Dispatched) != 0 {
			t.Fatalf("slung a parent the board row counted childless: slung %v report %+v", f.slung, r)
		}
		want := "gt-container: held: container: open child gt-container.1"
		if len(r.Skipped) != 1 || r.Skipped[0].Line != want {
			t.Fatalf("skipped = %+v, want %q", r.Skipped, want)
		}
	})

	t.Run("a row that counts no dependents still holds an unreadable child set", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(containerFromRow(t, 0))
		f.childErrs["gt-container"] = errors.New("bd children: boom")
		r := runSpecDispatchCycle(f.env())
		if len(f.slung) != 0 {
			t.Fatalf("slung a bead whose children could not be read: %v", f.slung)
		}
		if len(r.Errors) != 1 || !strings.Contains(r.Errors[0], "cannot read children") {
			t.Fatalf("errors = %+v, want one children-read failure", r.Errors)
		}
	})
}

// specHoldFiles drops a cited claude/docs standard once the bead's Constraints
// section parses, listed or not: the standards tree lives in ~/.claude and no
// polecat edits it. A section that is missing, empty or unparsed
// leaves the bead's paths unread, so the doc stays in the hold set.
func TestSpecHoldFilesDropsDocOnlyWhenConstraintsParse(t *testing.T) {
	t.Parallel()
	const standard = "claude/docs/standards/test-engineering.md"
	cases := []struct {
		name        string
		description string
		want        []string
	}{
		{"no Constraints section", "## Goal\nA thing.", []string{standard}},
		{"empty Constraints section", "## Goal\nA thing.\n\n## Constraints\n", []string{standard}},
		{"unparsed Constraints heading", "## Goal\nA thing.\n\n## Constraint:\nGo.", []string{standard}},
		{"Constraints does not list the doc", "## Goal\nA thing.\n\n## Constraints\nGo.", []string{}},
		{"Constraints lists the standard", "## Goal\nA thing.\n\n## Constraints\nUpdate " + standard + ".", []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := specHoldFiles([]string{standard}, c.description, c.description); fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Errorf("specHoldFiles = %v, want %v", got, c.want)
			}
		})
	}
}

// A Constraints section that names no path leaves the files a follow-up changes
// unstated, so the reference doc its Goal names is the work and stays held. A
// Constraints section that names other paths keeps the rule that a cited doc is
// read, not changed.
// A bead with no Goal, or an empty one, leaves that work unknown too, so the doc
// stays held.
func TestSpecHoldFilesKeepsGoalDocsWhenConstraintsNameNoPath(t *testing.T) {
	t.Parallel()
	const doc = "docs/reference.md"
	cases := []struct {
		name        string
		description string
		want        []string
	}{
		{"Constraints names no path", "## Goal\nRewrite " + doc + ".\n\n## Constraints\nKeep the gate green.", []string{doc}},
		{"Goal does not name the doc", "## Goal\nA thing.\n\n## Constraints\nKeep the gate green.", []string{}},
		{"Constraints names another path", "## Goal\nRewrite " + doc + ".\n\n## Constraints\nChange only internal/cmd/spec.go.", []string{}},
		{"Goal section is missing", "## Constraints\nKeep the gate green.", []string{doc}},
		{"Goal section is empty", "## Goal\n\n## Constraints\nKeep the gate green.", []string{doc}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := specHoldFiles([]string{doc}, c.description, c.description); !reflect.DeepEqual(got, c.want) {
				t.Errorf("specHoldFiles = %v, want %v", got, c.want)
			}
		})
	}
}

// --dry-run holds an unshaped bead too: it reports the unshaped reason and
// writes nothing (gt-f8ppx acceptance 1).
func TestSpecDispatchDryRunHoldsUnshaped(t *testing.T) {
	t.Parallel()
	bad := cleanSpec("gt-bad", 1, "2026-09-29T10:00:00Z")
	bad.Description = strings.Replace(bad.Description, "## Gate\nmake gate", "", 1)
	f := newFakeSpecTown(bad)
	env := f.env()
	env.ShapeGate = specdispatch.ShapeGateWarn
	env.DryRun = true
	r := runSpecDispatchCycle(env)
	if len(r.Skipped) != 1 || r.Skipped[0].Line != "gt-bad: unshaped: ## Gate (1d)" {
		t.Fatalf("skipped = %+v, want the unshaped hold", r.Skipped)
	}
	if len(f.slung) != 0 || len(f.notes) != 0 || len(f.labels) != 0 {
		t.Fatalf("dry run had side effects: slung %v notes %v labels %v", f.slung, f.notes, f.labels)
	}
}

func TestSpecDispatchPerTickLimit(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 2, "2026-09-29T10:00:00Z"), cleanSpec("gt-b", 2, "2026-09-29T11:00:00Z"))
	r := runSpecDispatchCycle(f.env())
	if len(f.slung) != 1 || f.slung[0] != "gt-a" || len(r.Skipped) != 1 {
		t.Fatalf("slung %v skipped %+v", f.slung, r.Skipped)
	}
}

// A rig whose landing queue is full is skipped before the per-tick limit, so
// the devops bead behind two gastown beads still takes the tick's one slot and
// each gastown bead carries the landing-queue line, unwritten.
// Without the gate the first gastown bead takes the slot.
func TestSpecTickLandingQueue(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 2, "2026-09-29T10:00:00Z"), cleanSpec("gt-b", 2, "2026-09-29T10:01:00Z"), cleanSpec("gt-c", 2, "2026-09-29T10:02:00Z"))
	f.rigOf = map[string]string{"gt-c": "devops"}
	env := f.env()
	env.PerTick = 1
	env.LandingHold = func(rig string) (string, error) {
		if rig == "gastown" {
			return "3 ready-to-land beads", nil
		}
		return "", nil
	}
	r := runSpecDispatchCycle(env)
	if len(f.slung) != 1 || f.slung[0] != "gt-c" {
		t.Fatalf("slung %v, want only the devops bead gt-c", f.slung)
	}
	if len(r.Skipped) != 2 {
		t.Fatalf("skipped %+v, want the two held gastown beads", r.Skipped)
	}
	for _, s := range r.Skipped {
		if !strings.Contains(s.Line, specdispatch.SkipLandingQueue+" 3 ready-to-land beads") {
			t.Errorf("%s: line %q, want the landing-queue line", s.Bead, s.Line)
		}
		if len(f.labels[s.Bead]) != 0 || len(f.notes[s.Bead]) != 0 {
			t.Errorf("%s: a held bead was written: labels %v notes %v", s.Bead, f.labels[s.Bead], f.notes[s.Bead])
		}
	}
}

// An unreadable landing queue holds nothing: the candidate is slung and the
// gate's notice reaches the report.
func TestSpecTickLandingQueueReadFailure(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-d", 2, "2026-09-29T10:00:00Z"))
	env := f.env()
	env.LandingHold = func(string) (string, error) { return "", errors.New("bd list: refused") }
	r := runSpecDispatchCycle(env)
	if len(f.slung) != 1 || f.slung[0] != "gt-d" {
		t.Fatalf("slung %v, want gt-d: an unreadable queue holds nothing", f.slung)
	}
	if n := strings.Join(r.Notices, "\n"); !strings.Contains(n, "cannot read the landing queue, dispatching without the limit: bd list: refused") {
		t.Errorf("notices %q, want the landing queue's read notice", r.Notices)
	}
}

// A tick with no free seat slings nothing, so it reads no candidate's
// children: the per-tick limit holds each candidate back before the children
// read.
func TestTickEffNoSeatReadsNoChildren(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(
		cleanSpec("gt-c00", 2, "2026-09-29T10:00:00Z"),
		cleanSpec("gt-c01", 2, "2026-09-29T10:01:00Z"),
		cleanSpec("gt-c02", 2, "2026-09-29T10:02:00Z"),
	)
	// Every seat is at its cap, so the tick's default limit is zero free seats.
	f.roster = specRoster{Live: map[string]int{"deepseek-flash": 2, "claude-sonnet": 2}}
	env := f.env()
	env.PerTick = 0
	reads := 0
	env.Children = func(string) ([]specdispatch.Child, error) {
		reads++
		return nil, nil
	}
	r := runSpecDispatchCycle(env)
	if reads != 0 {
		t.Fatalf("children read %d times with no free seat, want none", reads)
	}
	if len(f.slung) != 0 || len(r.Dispatched) != 0 {
		t.Fatalf("slung %v, dispatched %d; want none", f.slung, len(r.Dispatched))
	}
	if len(r.Skipped) != 3 {
		t.Fatalf("skipped %d candidates, want 3: %+v", len(r.Skipped), r.Skipped)
	}
	for _, s := range r.Skipped {
		if !strings.Contains(s.Line, specdispatch.SkipNoSeat) {
			t.Errorf("%s: line %q, want the no-seat line", s.Bead, s.Line)
		}
	}
}

// With one free seat the first clean candidate takes it, so only its children
// are read and the other two carry the per-tick-limit line.
func TestTickEffOneSeatReadsOneChildren(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(
		cleanSpec("gt-c00", 2, "2026-09-29T10:00:00Z"),
		cleanSpec("gt-c01", 2, "2026-09-29T10:01:00Z"),
		cleanSpec("gt-c02", 2, "2026-09-29T10:02:00Z"),
	)
	env := f.env()
	env.PerTick = 1
	var read []string
	env.Children = func(id string) ([]specdispatch.Child, error) {
		read = append(read, id)
		return nil, nil
	}
	r := runSpecDispatchCycle(env)
	if len(read) != 1 || read[0] != "gt-c00" {
		t.Fatalf("children read for %v, want only gt-c00", read)
	}
	if len(f.slung) != 1 || f.slung[0] != "gt-c00" {
		t.Fatalf("slung %v, want only gt-c00", f.slung)
	}
	if len(r.Skipped) != 2 {
		t.Fatalf("skipped %d candidates, want 2: %+v", len(r.Skipped), r.Skipped)
	}
	for _, s := range r.Skipped {
		if !strings.Contains(s.Line, specdispatch.SkipPerTickLimit) {
			t.Errorf("%s: line %q, want the per-tick-limit line", s.Bead, s.Line)
		}
	}
}

// The town sets spec_dispatch.max_per_tick (3 in the live config), and that
// ceiling must not lift the free-seat bound: with every seat at its cap the
// tick still reads no candidate's children.
func TestTickEffCeilingNoSeatReadsNoChildren(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(
		cleanSpec("gt-c00", 2, "2026-09-29T10:00:00Z"),
		cleanSpec("gt-c01", 2, "2026-09-29T10:01:00Z"),
		cleanSpec("gt-c02", 2, "2026-09-29T10:02:00Z"),
	)
	f.roster = specRoster{Live: map[string]int{"deepseek-flash": 2, "claude-sonnet": 2}}
	env := f.env()
	env.PerTick = 3
	reads := 0
	env.Children = func(string) ([]specdispatch.Child, error) {
		reads++
		return nil, nil
	}
	r := runSpecDispatchCycle(env)
	if reads != 0 {
		t.Fatalf("children read %d times with no free seat and a ceiling of 3, want none", reads)
	}
	if len(f.slung) != 0 || len(r.Dispatched) != 0 {
		t.Fatalf("slung %v, dispatched %d; want none", f.slung, len(r.Dispatched))
	}
	if len(r.Skipped) != 3 {
		t.Fatalf("skipped %d candidates, want 3: %+v", len(r.Skipped), r.Skipped)
	}
	for _, s := range r.Skipped {
		if !strings.Contains(s.Line, specdispatch.SkipNoSeat) {
			t.Errorf("%s: line %q, want the no-seat line", s.Bead, s.Line)
		}
	}
}

// With one free seat and the same ceiling of 3, the first clean candidate
// takes the seat and the rest are refused for want of a seat before their
// children are read.
func TestTickEffCeilingOneSeatReadsOneChildren(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(
		cleanSpec("gt-c00", 2, "2026-09-29T10:00:00Z"),
		cleanSpec("gt-c01", 2, "2026-09-29T10:01:00Z"),
		cleanSpec("gt-c02", 2, "2026-09-29T10:02:00Z"),
	)
	f.roster = specRoster{Live: map[string]int{"deepseek-flash": 1, "claude-sonnet": 2}}
	env := f.env()
	env.PerTick = 3
	var read []string
	env.Children = func(id string) ([]specdispatch.Child, error) {
		read = append(read, id)
		return nil, nil
	}
	r := runSpecDispatchCycle(env)
	if len(read) != 1 || read[0] != "gt-c00" {
		t.Fatalf("children read for %v, want only gt-c00", read)
	}
	if len(f.slung) != 1 || f.slung[0] != "gt-c00" {
		t.Fatalf("slung %v, want only gt-c00", f.slung)
	}
	if len(r.Skipped) != 2 {
		t.Fatalf("skipped %d candidates, want 2: %+v", len(r.Skipped), r.Skipped)
	}
	for _, s := range r.Skipped {
		if !strings.Contains(s.Line, specdispatch.SkipNoSeat) {
			t.Errorf("%s: line %q, want the no-seat line", s.Bead, s.Line)
		}
	}
}

// A container at the head of the board does not take the one free seat: its
// open child holds it, so the next clean candidate is dispatched.
func TestTickEffContainerKeepsTheSlot(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(
		cleanSpec("gt-c00", 2, "2026-09-29T10:00:00Z"),
		cleanSpec("gt-c01", 2, "2026-09-29T10:01:00Z"),
		cleanSpec("gt-c02", 2, "2026-09-29T10:02:00Z"),
	)
	f.children["gt-c00"] = []specdispatch.Child{{ID: "gt-c00.1", Status: "open"}}
	env := f.env()
	env.PerTick = 1
	r := runSpecDispatchCycle(env)
	if len(f.slung) != 1 || f.slung[0] != "gt-c01" {
		t.Fatalf("slung %v, want only gt-c01", f.slung)
	}
	wantHeld := "gt-c00: held: container: open child gt-c00.1"
	if len(r.Skipped) != 2 || r.Skipped[0].Line != wantHeld {
		t.Fatalf("skipped = %+v, want %q then the per-tick-limit line for gt-c02", r.Skipped, wantHeld)
	}
	if !strings.Contains(r.Skipped[1].Line, specdispatch.SkipPerTickLimit) {
		t.Errorf("gt-c02: line %q, want the per-tick-limit line", r.Skipped[1].Line)
	}
}

// The chunk starts at the asked id, not at the head of the wanted list, so the
// loop pays for the candidate it reached and the ones after it.
func TestTickEffChunkSelection(t *testing.T) {
	t.Parallel()
	wanted := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"}
	for _, tc := range []struct {
		name  string
		asked string
		read  map[string]bool
		size  int
		want  string
	}{
		{"asked plus seven", "c", nil, 8, "cdefghij"},
		{"skips ids already read", "c", map[string]bool{"d": true, "f": true}, 8, "ceghijk"},
		{"fewer at the end", "j", nil, 8, "jk"},
		{"asked is last", "k", nil, 8, "k"},
		{"asked is not wanted", "z", nil, 8, "z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := strings.Join(specChildrenChunk(wanted, tc.asked, tc.read, tc.size), ""); got != tc.want {
				t.Errorf("specChildrenChunk(asked %s) = %q, want %q", tc.asked, got, tc.want)
			}
		})
	}
}

func TestSpecDispatchRefusesAndAnnotatesOnce(t *testing.T) {
	t.Parallel()
	bad := cleanSpec("gt-bad", 1, "2026-09-29T10:00:00Z")
	bad.Description = strings.Replace(bad.Description, "## Gate\nmake gate", "", 1)
	f := newFakeSpecTown(bad)
	for i := 0; i < 3; i++ {
		r := runSpecDispatchCycle(f.env())
		if len(r.Refused) != 1 || r.Refused[0].Line != "gt-bad: spec lint refused: ## Gate: section missing" {
			t.Fatalf("tick %d: refused = %+v", i, r.Refused)
		}
	}
	if len(f.slung) != 0 {
		t.Fatalf("refused spec was slung: %v", f.slung)
	}
	if n := len(f.notes["gt-bad"]); n != 1 {
		t.Fatalf("annotated %d times, want once: %v", n, f.notes["gt-bad"])
	}
}

func TestSpecDispatchRoutesPlanningWithoutSpawning(t *testing.T) {
	t.Parallel()
	big := cleanSpec("gt-big", 1, "2026-09-29T10:00:00Z")
	big.Acceptance = strings.Repeat("- [ ] x\n", 8)
	labeled := cleanSpec("gt-plan", 1, "2026-09-29T11:00:00Z")
	labeled.Labels = append(labeled.Labels, "needs-planning")
	f := newFakeSpecTown(big, labeled)
	r := runSpecDispatchCycle(f.env())
	runSpecDispatchCycle(f.env())
	if len(f.slung) != 0 || len(r.Planning) != 2 {
		t.Fatalf("slung %v planning %+v", f.slung, r.Planning)
	}
	if got := f.labels["gt-big"]; len(got) != 1 || got[0] != "needs-planning" {
		t.Errorf("oversized spec labels added = %v, want needs-planning once", got)
	}
	if got := f.labels["gt-plan"]; len(got) != 0 {
		t.Errorf("already-labeled spec relabeled: %v", got)
	}
	if len(f.notes["gt-big"]) != 1 || len(f.notes["gt-plan"]) != 1 {
		t.Errorf("planning notes = %v", f.notes)
	}
}

// The default warn gate holds a spec that needs planning just as it holds one
// the lint refuses: the planning spec is never slung, wears
// needs-planning, and is commented by its planning state, while a shape-refused
// spec keeps warn's old behaviour — held with one SHAPE comment and no label —
// and a clean spec behind both still takes its seat.
func TestSpecDispatchWarnGateHoldsPlanning(t *testing.T) {
	t.Parallel()
	big := cleanSpec("gt-big", 1, "2026-09-29T10:00:00Z")
	big.Acceptance = strings.Repeat("- [ ] x\n", 8)
	bad := cleanSpec("gt-bad", 2, "2026-09-29T10:30:00Z")
	bad.Description = strings.Replace(bad.Description, "## Gate\nmake gate", "", 1)
	good := cleanSpec("gt-good", 2, "2026-09-29T11:00:00Z")
	f := newFakeSpecTown(big, bad, good)
	env := f.env()
	env.ShapeGate = specdispatch.ShapeGateWarn
	env.PerTick = 2 // the two holds must not spend a seat
	r := runSpecDispatchCycle(env)

	if got := strings.Join(f.slung, " "); got != "gt-good" {
		t.Fatalf("slung %q, want only the clean bead", got)
	}
	if len(r.Planning) != 1 || r.Planning[0].Bead != "gt-big" || !strings.Contains(r.Planning[0].Line, specPlanNeedsPlan) {
		t.Fatalf("planning = %+v, want gt-big held for a plan", r.Planning)
	}
	if got := f.labels["gt-big"]; len(got) != 1 || got[0] != specdispatch.NeedsPlanningLabel {
		t.Errorf("planning labels = %v, want needs-planning once", got)
	}
	if n := f.notes["gt-big"]; len(n) != 1 || !strings.HasPrefix(n[0], specDispatchNotePrefix+"gt-big: "+specPlanNeedsPlan) {
		t.Errorf("planning notes = %v, want one planning note", n)
	}
	if got := f.labels["gt-bad"]; len(got) != 0 {
		t.Errorf("warn labeled a shape-refused bead: %v", got)
	}
	if n := f.notes["gt-bad"]; len(n) != 1 || !strings.HasPrefix(n[0], "SHAPE: ## Gate: section missing") {
		t.Errorf("shape notes = %v, want one SHAPE note", n)
	}
	// A second tick reports the planning bead again without a second note.
	r = runSpecDispatchCycle(env)
	if len(r.Planning) != 1 || len(f.notes["gt-big"]) != 1 || len(f.notes["gt-bad"]) != 1 {
		t.Errorf("second tick planning = %+v notes %v", r.Planning, f.notes)
	}
}

// TestSpecDispatchReportsPlanState: the tick says which of the two planning
// states a spec is in — waiting for a plan job's proposal, or carrying one the
// operator files — instead of naming a planner that is not built.
func TestSpecDispatchReportsPlanState(t *testing.T) {
	t.Parallel()
	waiting := cleanSpec("gt-wait", 1, "2026-09-29T10:00:00Z")
	waiting.Labels = append(waiting.Labels, "needs-planning")
	proposed := cleanSpec("gt-done", 1, "2026-09-29T11:00:00Z")
	proposed.Labels = append(proposed.Labels, "needs-planning")
	proposed.Notes = specdispatch.PlanProposalMarker + "\nSpec: gt-done\nChildren: 2\n"
	f := newFakeSpecTown(waiting, proposed)
	r := runSpecDispatchCycle(f.env())
	if len(r.Planning) != 2 {
		t.Fatalf("planning = %+v, want both specs reported", r.Planning)
	}
	line := map[string]string{}
	for _, e := range r.Planning {
		line[e.Bead] = e.Line
	}
	if !strings.Contains(line["gt-wait"], "needs plan") {
		t.Errorf("gt-wait line = %q, want the needs-plan state", line["gt-wait"])
	}
	if !strings.Contains(line["gt-done"], "plan proposed") {
		t.Errorf("gt-done line = %q, want the plan-proposed state", line["gt-done"])
	}
	for _, l := range line {
		if strings.Contains(l, "gt-4k3fj.7") || strings.Contains(l, "not built") {
			t.Errorf("line %q still reports a planner that is not built", l)
		}
	}
	// The two states leave two different notes, so the bead's history says
	// when the proposal arrived.
	if len(f.notes["gt-wait"]) != 1 || !strings.HasPrefix(f.notes["gt-wait"][0], specDispatchNotePrefix+"gt-wait: needs plan") {
		t.Errorf("gt-wait notes = %v", f.notes["gt-wait"])
	}
	if len(f.notes["gt-done"]) != 1 || !strings.HasPrefix(f.notes["gt-done"][0], specDispatchNotePrefix+"gt-done: plan proposed") {
		t.Errorf("gt-done notes = %v", f.notes["gt-done"])
	}
}

func TestSpecSlingParams(t *testing.T) {
	t.Parallel()
	c := specCandidate{Spec: cleanSpec("gt-a", 1, ""), Rig: "gastown"}
	p := specSlingParams("/town", "/town/gastown/.beads", "mol-polecat-work", c, "", specdispatch.SeatChoice{Agent: "claude-sonnet"})
	if p.Agent != "claude-sonnet" || !p.NoBoot || !p.FormulaFailFatal ||
		p.RigName != "gastown" || p.FormulaName != "mol-polecat-work" || !strings.Contains(p.Args, "temporary INSTALL_DIR") {
		t.Fatalf("params = %+v", p)
	}
	if p.ResumeBranch != "" {
		t.Errorf("ResumeBranch = %q, want empty for a bead with no recorded branch", p.ResumeBranch)
	}
	// The resume branch is the gt sling --branch the recovered work continues on.
	p = specSlingParams("/town", "/town/gastown/.beads", "mol-polecat-work", c, "polecat/mica/gt-a+mu1", specdispatch.SeatChoice{Agent: "claude-sonnet"})
	if p.ResumeBranch != "polecat/mica/gt-a+mu1" {
		t.Errorf("ResumeBranch = %q, want the recorded branch", p.ResumeBranch)
	}
}

// formulaSpecBead is a clean spec that declares its formula.
func formulaSpecBead(id string, labels []string, vars string) specdispatch.Spec {
	s := cleanSpec(id, 1, "2026-09-29T10:00:00Z")
	s.Labels = labels
	if vars != "" {
		s.Description += "\n\n## Formula vars\n" + vars
	}
	return s
}

// TestSpecDispatchSlingsADeclaredFormula: a bead labelled formula:<name> is
// slung with that formula and its vars, and a bead without the label is slung
// exactly as before.
func TestSpecDispatchSlingsADeclaredFormula(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(
		formulaSpecBead("gt-plain", []string{"formula:mol-deep-review"}, "scope=all\n# note\nrig=gastown"),
		func() specdispatch.Spec {
			s := formulaSpecBead("gt-sched", []string{"formula:mol-deep-review", "scheduled:deep-review"}, "scope=week")
			s.CreatedAt = "2026-09-29T11:00:00Z"
			return s
		}(),
		func() specdispatch.Spec {
			s := cleanSpec("gt-none", 1, "2026-09-29T12:00:00Z")
			s.Description += "\n\n## Formula vars\nignored=without-a-label"
			return s
		}(),
	)
	env := f.env()
	env.PerTick = 3
	r := runSpecDispatchCycle(env)
	if got := strings.Join(f.slung, " "); got != "gt-plain gt-sched gt-none" {
		t.Fatalf("slung %q; report = %+v", got, r)
	}
	want := []specdispatch.FormulaRun{
		{Formula: "mol-deep-review", Vars: []string{"scope=all", "rig=gastown"}},
		{Formula: "mol-deep-review", Vars: []string{"scope=week"}},
		{},
	}
	if !reflect.DeepEqual(f.slungRuns, want) {
		t.Errorf("runs = %+v, want %+v", f.slungRuns, want)
	}
	if !strings.Contains(r.Dispatched[0].Line, ", formula mol-deep-review") || strings.Contains(r.Dispatched[2].Line, "formula") {
		t.Errorf("lines = %q", []string{r.Dispatched[0].Line, r.Dispatched[2].Line})
	}

	// The params the production Sling closure builds carry them to the engine.
	p := specSlingParams("/town", "/town/gastown/.beads", "mol-polecat-work", specCandidate{Spec: f.specs["gt-sched"], Rig: "gastown", Run: want[1]}, "", specdispatch.SeatChoice{Agent: "claude-sonnet"})
	if p.FormulaName != "mol-deep-review" || !reflect.DeepEqual(p.Vars, []string{"scope=week"}) ||
		!strings.Contains(p.Args, "temporary INSTALL_DIR") || !p.FormulaFailFatal {
		t.Errorf("params = %+v", p)
	}
	p = specSlingParams("/town", "/town/gastown/.beads", "mol-polecat-work", specCandidate{Spec: f.specs["gt-none"], Rig: "gastown"}, "", specdispatch.SeatChoice{Agent: "claude-sonnet"})
	if p.FormulaName != "mol-polecat-work" || len(p.Vars) != 0 {
		t.Errorf("unlabelled params = %+v", p)
	}
}

// TestSpecDispatchSkipsABadFormulaDeclaration: a declaration the tick cannot
// read, or a formula the rig lacks, is a skip with its reason; the bead is not
// slung, not labelled failed, and stays ready.
func TestSpecDispatchSkipsABadFormulaDeclaration(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(
		formulaSpecBead("gt-badvars", []string{"formula:mol-deep-review"}, "scope=all\noops"),
		formulaSpecBead("gt-nokey", []string{"formula:mol-deep-review"}, "=x"),
		formulaSpecBead("gt-nofm", []string{"formula:mol-gone"}, "a=1"),
	)
	f.missingFormulas = map[string]bool{"mol-gone": true}
	env := f.env()
	env.PerTick = 3
	r := runSpecDispatchCycle(env)
	if len(f.slung) != 0 || len(r.Dispatched) != 0 || len(r.Failed) != 0 {
		t.Fatalf("slung %v; report = %+v", f.slung, r)
	}
	lines := map[string]string{}
	for _, e := range r.Skipped {
		lines[e.Bead] = e.Line
	}
	for id, want := range map[string]string{
		"gt-badvars": "gt-badvars: bad formula vars: oops",
		"gt-nokey":   "gt-nokey: bad formula vars: =x",
		"gt-nofm":    "gt-nofm: unknown formula: mol-gone",
	} {
		if lines[id] != want {
			t.Errorf("%s skip = %q, want %q", id, lines[id], want)
		}
		if len(f.labels[id]) != 0 {
			t.Errorf("%s labelled %v, want none: a skipped bead is never lost", id, f.labels[id])
		}
	}
}

// TestSpecDispatchDryRunShowsTheFormula: the dry run names the formula beside
// the seat.
func TestSpecDispatchDryRunShowsTheFormula(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(formulaSpecBead("gt-a", []string{"formula:mol-deep-review"}, "k=v"))
	env := f.env()
	env.DryRun = true
	r := runSpecDispatchCycle(env)
	if len(r.Dispatched) != 1 || len(f.slung) != 0 {
		t.Fatalf("slung %v; report = %+v", f.slung, r)
	}
	// The seat draw is random among the mix's free seats, so the line's agent
	// is not fixed; it names the agent, its seat and the formula.
	if got := r.Dispatched[0].Line; !strings.HasPrefix(got, "gt-a: would sling to gastown on ") ||
		!strings.Contains(got, " (seat ") || !strings.HasSuffix(got, "), formula mol-deep-review") {
		t.Errorf("line = %q", got)
	}
}

// TestSpecDryRunInheritance: the dry run's would-sling line names the priority
// a blocker takes by inheritance and the bead that gave it, and an ordinary
// candidate's line is unchanged. The read is the production one
// over the inherited seam, so the source id comes from a blocked read as the
// tick's own does.
func TestSpecDryRunInheritance(t *testing.T) {
	t.Parallel()
	lines := func(t *testing.T, inherited func() (map[string]specdispatch.Inherited, map[string]error)) map[string]string {
		t.Helper()
		f := newFakeSpecTown(
			cleanSpec("gt-blocker", 2, "2026-09-01T00:00:00Z"),
			cleanSpec("gt-plain", 2, "2026-09-02T00:00:00Z"),
		)
		store := &specReadyStub{}
		for _, s := range f.specs {
			issue := issueOfSpec(s)
			store.issues = append(store.issues, &issue)
		}
		env := f.env()
		env.DryRun = true
		env.PerTick = 2
		env.Candidates = func() specBoardRead {
			return specCandidatesDropping(specTown(t), 2, func(string) ([]*beads.Issue, error) { return specReadyBoardFrom(store) }, notDocked, nil, nil, nil, inherited)
		}
		r := runSpecDispatchCycle(env)
		if len(f.slung) != 0 {
			t.Fatalf("slung %v; a dry run slings nothing", f.slung)
		}
		if len(r.Dispatched) != 2 {
			t.Fatalf("dispatched = %+v, want both candidates", r.Dispatched)
		}
		out := map[string]string{}
		for _, e := range r.Dispatched {
			out[e.Bead] = e.Line
		}
		return out
	}
	plainLine := func(t *testing.T, got string) {
		t.Helper()
		if !strings.HasPrefix(got, "gt-plain: would sling to gastown on ") {
			t.Errorf("gt-plain line = %q, want the would-sling line", got)
		}
		if strings.Contains(got, "inheritance") {
			t.Errorf("gt-plain line = %q, want no inheritance note: it blocks nothing", got)
		}
	}

	t.Run("a blocker names the priority and source it inherited", func(t *testing.T) {
		blocked := []*beads.Issue{{ID: "gt-blocked", Priority: 0, BlockedBy: []string{"gt-blocker"}}}
		got := lines(t, inheritedSeam([]string{"gastown"}, func(string) ([]*beads.Issue, error) { return blocked, nil }))
		if want := "; P0 by inheritance from gt-blocked"; !strings.HasSuffix(got["gt-blocker"], want) {
			t.Errorf("gt-blocker line = %q, want the %q suffix", got["gt-blocker"], want)
		}
		plainLine(t, got["gt-plain"])
	})

	t.Run("an entry that does not beat the candidate's own priority leaves the line unchanged", func(t *testing.T) {
		seam := func() (map[string]specdispatch.Inherited, map[string]error) {
			return map[string]specdispatch.Inherited{"gt-blocker": {Priority: 2, From: "gt-blocked"}}, nil
		}
		got := lines(t, seam)
		if strings.Contains(got["gt-blocker"], "inheritance") {
			t.Errorf("gt-blocker line = %q, want no note: P2 is its own priority", got["gt-blocker"])
		}
		plainLine(t, got["gt-plain"])
	})
}

// TestSpecDispatchLiveLineNamesInheritance: a live tick names, on the line of a
// candidate it ranked by inheritance, the priority and the bead it took it from,
// as the dry run does. A background tick names it on the
// background-sling line and on the slung line of the job that runs later. A
// candidate that inherits nothing keeps its lines unchanged.
func TestSpecDispatchLiveLineNamesInheritance(t *testing.T) {
	t.Parallel()
	const note = "; P0 by inheritance from gt-blocked"
	// run ticks over the production candidate read and the inherited seam, so
	// gt-blocker inherits P0 from gt-blocked and gt-plain inherits nothing.
	run := func(t *testing.T, f *fakeSpecTown, background bool) specDispatchReport {
		store := &specReadyStub{}
		for _, s := range f.specs {
			issue := issueOfSpec(s)
			store.issues = append(store.issues, &issue)
		}
		blocked := []*beads.Issue{{ID: "gt-blocked", Priority: 0, BlockedBy: []string{"gt-blocker"}}}
		env := f.env()
		env.Background, env.PerTick = background, 2
		env.Candidates = func() specBoardRead {
			return specCandidatesDropping(specTown(t), 2, func(string) ([]*beads.Issue, error) { return specReadyBoardFrom(store) }, notDocked, nil, nil, nil, inheritedSeam([]string{"gastown"}, func(string) ([]*beads.Issue, error) { return blocked, nil }))
		}
		return runSpecDispatchCycle(env)
	}
	// expectNote checks the two candidates' lines: gt-blocker's ends with the
	// note, gt-plain's names no inheritance.
	expectNote := func(t *testing.T, entries []specDispatchEntry) {
		t.Helper()
		if len(entries) != 2 {
			t.Fatalf("entries = %+v, want both candidates", entries)
		}
		for _, e := range entries {
			if e.Bead == "gt-blocker" && !strings.HasSuffix(e.Line, note) {
				t.Errorf("gt-blocker line = %q, want the %q suffix", e.Line, note)
			}
			if e.Bead == "gt-plain" && strings.Contains(e.Line, "inheritance") {
				t.Errorf("gt-plain line = %q, want no inheritance note: it inherits nothing", e.Line)
			}
		}
	}
	newTown := func() *fakeSpecTown {
		return newFakeSpecTown(cleanSpec("gt-blocker", 2, "2026-09-01T00:00:00Z"), cleanSpec("gt-plain", 2, "2026-09-02T00:00:00Z"))
	}

	t.Run("the foreground slung line", func(t *testing.T) {
		t.Parallel()
		expectNote(t, run(t, newTown(), false).Dispatched)
	})
	t.Run("the background-sling line and the job's slung line", func(t *testing.T) {
		t.Parallel()
		f := newTown()
		planned := run(t, f, true)
		expectNote(t, planned.Dispatched)

		raw, err := json.Marshal(planned)
		if err != nil {
			t.Fatal(err)
		}
		var wire struct{ Pending []specSlingJob }
		if err := json.Unmarshal(raw, &wire); err != nil || len(wire.Pending) != 2 {
			t.Fatalf("report did not carry the jobs: %v %s", err, raw)
		}
		var slung []specDispatchEntry
		for _, job := range wire.Pending {
			slung = append(slung, runSpecSlingJob(f.env(), job).Dispatched...)
		}
		expectNote(t, slung)
	})
}

// TestSpecDispatchResumesARecordedBranch: a bead the patrol tick readied after
// its polecat died is slung onto the branch its work survives on, and the tick
// line names it.
func TestSpecDispatchResumesARecordedBranch(t *testing.T) {
	t.Parallel()
	const branch = "polecat/mica/gt-a+mu1"
	recovered := cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z")
	recovered.Notes = "some note\n" + patrolscan.ResumeBranchNote(branch) + "\n"
	f := newFakeSpecTown(recovered)
	f.originBranches["gastown/"+branch] = true

	r := runSpecDispatchCycle(f.env())
	if got := strings.Join(f.slungResume, "|"); got != branch {
		t.Fatalf("slung resume branches = %q, want %q (slung %v)", got, branch, f.slung)
	}
	if len(r.Dispatched) != 1 || !strings.Contains(r.Dispatched[0].Line, "resumed "+branch) {
		t.Fatalf("dispatched = %+v, want the line to name the resumed branch", r.Dispatched)
	}
	if n := f.notes["gt-a"]; len(n) != 0 {
		t.Errorf("notes = %v, want none: the branch exists, so nothing was lost", n)
	}
}

// TestSpecDispatchSlingsFreshWhenTheBranchIsGone: a recorded branch that no
// longer exists on origin cannot be resumed; the bead is slung fresh and a
// comment records the loss.
func TestSpecDispatchSlingsFreshWhenTheBranchIsGone(t *testing.T) {
	t.Parallel()
	const branch = "polecat/mica/gt-a+mu1"
	recovered := cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z")
	recovered.Notes = patrolscan.ResumeBranchNote(branch)
	f := newFakeSpecTown(recovered)

	r := runSpecDispatchCycle(f.env())
	if len(f.slung) != 1 || f.slungResume[0] != "" {
		t.Fatalf("slung %v resume %v, want a fresh sling", f.slung, f.slungResume)
	}
	if len(r.Dispatched) != 1 || !strings.Contains(r.Dispatched[0].Line, "resume branch "+branch+" gone") {
		t.Fatalf("dispatched = %+v, want the line to name the gone branch", r.Dispatched)
	}
	if n := f.notes["gt-a"]; len(n) != 1 || !strings.Contains(n[0], branch) || !strings.Contains(n[0], "gone from origin") {
		t.Fatalf("notes = %v, want one comment recording the gone branch", n)
	}
	// The comment lands once, not once per tick.
	runSpecDispatchCycle(f.env())
	if n := f.notes["gt-a"]; len(n) != 1 {
		t.Errorf("notes = %v, want the gone comment written once", n)
	}
}

// TestSpecDispatchSlingsFreshWithoutAResumeLine: a bead with no resume_branch
// note dispatches exactly as before — a fresh sling and no comment.
func TestSpecDispatchSlingsFreshWithoutAResumeLine(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	r := runSpecDispatchCycle(f.env())
	if len(f.slung) != 1 || f.slungResume[0] != "" || len(f.notes) != 0 {
		t.Fatalf("slung %v resume %v notes %v, want a plain fresh sling", f.slung, f.slungResume, f.notes)
	}
	if len(r.Dispatched) != 1 || strings.Contains(r.Dispatched[0].Line, "resum") {
		t.Fatalf("dispatched = %+v, want no resume note", r.Dispatched)
	}
}

// TestSpecDispatchSizeOkRework: a rework is slung onto the branch its last
// rejection names when it is on origin, and a size-ok rework is held for
// splitting when it has no kept branch.
func TestSpecDispatchSizeOkRework(t *testing.T) {
	t.Parallel()
	const branch = "polecat/mica/gt-a+mu1"
	rejection := func(branch string) string {
		return land.FormatRejectionNote(land.RejectionNote{Attempt: 1, Branch: branch, Reason: "gate refused"})
	}
	sizeOkRework := func(notes string) specdispatch.Spec {
		s := cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z")
		s.Labels = []string{land.LabelRework, specdispatch.SizeOkLabel}
		s.Notes = notes
		return s
	}

	t.Run("the last rejection block's branch on origin is resumed", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(sizeOkRework(rejection(branch)))
		f.originBranches["gastown/"+branch] = true

		r := runSpecDispatchCycle(f.env())
		if got := strings.Join(f.slungResume, "|"); got != branch {
			t.Fatalf("slung %v resume %q, want the rejection branch %q", f.slung, got, branch)
		}
		if len(r.Dispatched) != 1 || !strings.Contains(r.Dispatched[0].Line, "resumed "+branch) {
			t.Fatalf("dispatched = %+v, want the line to name the resumed branch", r.Dispatched)
		}
	})

	t.Run("a size-ok rework with no kept branch is held for splitting", func(t *testing.T) {
		t.Parallel()
		rows := []struct{ name, note string }{
			{"no branch named", ""},
			{"the branch is gone", rejection(branch)},
		}
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				f := newFakeSpecTown(sizeOkRework(row.note))
				r := runSpecDispatchCycle(f.env())
				if len(f.slung) != 0 {
					t.Fatalf("slung %v, want none: the size-ok rework has no kept branch", f.slung)
				}
				if len(r.Skipped) != 1 ||
					!strings.Contains(r.Skipped[0].Line, "size-ok rework has no kept branch") ||
					!strings.Contains(r.Skipped[0].Line, "must be split") {
					t.Fatalf("skipped = %+v, want the no-kept-branch split line", r.Skipped)
				}
			})
		}
	})

	t.Run("a failed origin probe is an error and no sling", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(sizeOkRework(rejection(branch)))
		f.originErr = errors.New("origin unreachable")

		r := runSpecDispatchCycle(f.env())
		if len(f.slung) != 0 {
			t.Fatalf("slung %v, want none: the branch could not be checked", f.slung)
		}
		if len(r.Errors) != 1 || !strings.Contains(r.Errors[0], "cannot check resume branch") {
			t.Fatalf("report = %+v, want one error naming the uncheckable branch", r)
		}
	})

	// reworkOnly is a rework without size-ok: no split hold applies to it.
	reworkOnly := func(notes string) specdispatch.Spec {
		s := sizeOkRework(notes)
		s.Labels = []string{land.LabelRework}
		return s
	}

	t.Run("a rework without size-ok whose last rejection names a branch on origin is resumed", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(reworkOnly(rejection(branch)))
		f.originBranches["gastown/"+branch] = true

		r := runSpecDispatchCycle(f.env())
		if got := strings.Join(f.slungResume, "|"); got != branch {
			t.Fatalf("slung %v resume %q, want the rejection branch %q", f.slung, got, branch)
		}
		if len(r.Dispatched) != 1 || !strings.Contains(r.Dispatched[0].Line, "resumed "+branch) {
			t.Fatalf("dispatched = %+v, want the line to name the resumed branch", r.Dispatched)
		}
	})

	t.Run("a rework without size-ok whose branch is gone is slung fresh", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(reworkOnly(rejection(branch)))

		r := runSpecDispatchCycle(f.env())
		if len(f.slung) != 1 || f.slungResume[0] != "" {
			t.Fatalf("slung %v resume %v, want a fresh sling: the branch is gone", f.slung, f.slungResume)
		}
		if len(r.Dispatched) != 1 || !strings.Contains(r.Dispatched[0].Line, "resume branch "+branch+" gone") {
			t.Fatalf("dispatched = %+v, want the line to name the gone branch", r.Dispatched)
		}
	})

	t.Run("a rejection newer than the resume_branch note wins", func(t *testing.T) {
		t.Parallel()
		const recorded = "polecat/mica/gt-a+mu2"
		f := newFakeSpecTown(reworkOnly(patrolscan.ResumeBranchNote(recorded) + "\n" + rejection(branch)))
		f.originBranches["gastown/"+recorded] = true
		f.originBranches["gastown/"+branch] = true

		runSpecDispatchCycle(f.env())
		if got := strings.Join(f.slungResume, "|"); got != branch {
			t.Fatalf("slung %v resume %q, want the newer rejection's %q", f.slung, got, branch)
		}
	})

	t.Run("a resume_branch note newer than the last rejection wins", func(t *testing.T) {
		t.Parallel()
		const recorded = "polecat/mica/gt-a+mu2"
		f := newFakeSpecTown(reworkOnly(rejection(branch) + "\n" + patrolscan.ResumeBranchNote(recorded)))
		f.originBranches["gastown/"+recorded] = true
		f.originBranches["gastown/"+branch] = true

		runSpecDispatchCycle(f.env())
		if got := strings.Join(f.slungResume, "|"); got != recorded {
			t.Fatalf("slung %v resume %q, want the newer note's %q", f.slung, got, recorded)
		}
	})

	t.Run("a bead without rework ignores its rejection block", func(t *testing.T) {
		t.Parallel()
		s := cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z")
		s.Notes = rejection(branch)
		f := newFakeSpecTown(s)
		f.originBranches["gastown/"+branch] = true

		r := runSpecDispatchCycle(f.env())
		if len(f.slung) != 1 || f.slungResume[0] != "" {
			t.Fatalf("slung %v resume %v, want today's fresh sling: no rework, no resume branch", f.slung, f.slungResume)
		}
		if len(r.Dispatched) != 1 || strings.Contains(r.Dispatched[0].Line, "resum") {
			t.Fatalf("dispatched = %+v, want no resume note", r.Dispatched)
		}
	})
}

// TestSpecDispatchReworkWaiver: an over-limit rework whose kept branch adds
// under 400 lines is waived automatically, and the dispatcher slings it onto
// that branch only while the branch is on origin. The same bead with the branch
// gone is held for splitting, while an under-limit rework whose branch is gone
// is slung fresh. Over the split trigger an under-limit rework resumes its kept
// branch when it is on origin and is held for splitting when it is gone.
func TestSpecDispatchReworkWaiver(t *testing.T) {
	t.Parallel()
	const branch = "polecat/mica/gt-a+mu1"
	rejection := func(added int) string {
		return land.FormatRejectionNote(land.RejectionNote{Attempt: 1, Branch: branch, Reason: "gate refused", AddedLines: added})
	}
	waivedRework := func(added int, estimate string) specdispatch.Spec {
		s := cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z")
		s.Labels = []string{land.LabelRework, estimate, "sp-rung:all"}
		s.Notes = rejection(added)
		s.KeptBranchAdded = added
		return s
	}
	overLimit := func(added int) specdispatch.Spec { return waivedRework(added, "sp-minutes:40") }
	underLimit := func(added int) specdispatch.Spec { return waivedRework(added, "sp-minutes:5") }
	envOver := func(f *fakeSpecTown) specDispatchEnv {
		env := f.env()
		env.StoryPointLintOver = 11
		return env
	}
	autoWaived := func(s specdispatch.Spec) bool {
		return specdispatch.AutoWaived(s, specdispatch.Sections(s.Description)["size"], envOver(newFakeSpecTown()).lintOptionsFor("gastown"))
	}
	if !autoWaived(overLimit(300)) || autoWaived(underLimit(100)) {
		t.Fatalf("AutoWaived = %t for overLimit(300), %t for underLimit(100), want true and false", autoWaived(overLimit(300)), autoWaived(underLimit(100)))
	}
	splitEnv := func(f *fakeSpecTown) specDispatchEnv {
		env := envOver(f)
		env.After = neverTimer
		env.StoryPointSplitOver = 11
		env.StoryPointEstimate = func(context.Context, string) (specEstimateOutcome, error) {
			return splitOutcome("estimated", 13, 20, "all", ""), nil
		}
		return env
	}

	t.Run("an over-limit rework whose kept branch is on origin resumes it", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(overLimit(300))
		f.originBranches["gastown/"+branch] = true

		r := runSpecDispatchCycle(envOver(f))
		if got := strings.Join(f.slungResume, "|"); got != branch {
			t.Fatalf("slung %v resume %q, want the kept branch %q", f.slung, got, branch)
		}
		if len(r.Dispatched) != 1 || !strings.Contains(r.Dispatched[0].Line, "resumed "+branch) {
			t.Fatalf("dispatched = %+v, want the line to name the resumed branch", r.Dispatched)
		}
	})

	t.Run("an over-limit rework whose kept branch is gone is held for splitting", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(overLimit(300))

		r := runSpecDispatchCycle(envOver(f))
		if len(f.slung) != 0 {
			t.Fatalf("slung %v, want none: the waived rework has no kept branch", f.slung)
		}
		if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, "must be split") {
			t.Fatalf("skipped = %+v, want the must-split line", r.Skipped)
		}
	})

	t.Run("an under-limit rework whose kept branch is gone is slung fresh", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(underLimit(100))

		r := runSpecDispatchCycle(envOver(f))
		if len(f.slung) != 1 || f.slungResume[0] != "" {
			t.Fatalf("slung %v resume %v, want a fresh sling: the branch is gone", f.slung, f.slungResume)
		}
		if len(r.Dispatched) != 1 || !strings.Contains(r.Dispatched[0].Line, "resume branch "+branch+" gone") {
			t.Fatalf("dispatched = %+v, want the line to name the gone branch", r.Dispatched)
		}
	})

	t.Run("the automatic waiver writes no split label and no split note", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(overLimit(300))
		f.originBranches["gastown/"+branch] = true
		env := splitEnv(f)
		r := runSpecDispatchCycle(env)

		if len(f.slung) != 1 || f.slungResume[0] != branch {
			t.Fatalf("slung %v resume %v, want the waived rework resumed on %q", f.slung, f.slungResume, branch)
		}
		if len(splitHoldLines(r.Skipped)) != 0 {
			t.Fatalf("skipped = %+v, want no split hold", r.Skipped)
		}
		if slices.Contains(f.labels["gt-a"], specdispatch.SplitLabel) || len(splitNotes(f, "gt-a")) != 0 {
			t.Fatalf("labels = %v, notes = %q, want no split label or note", f.labels["gt-a"], splitNotes(f, "gt-a"))
		}
		if got := splitSlungLabels(f, "gt-a"); !slices.Equal(got, []string{"sp-slung:size-ok"}) {
			t.Fatalf("sp-slung labels = %q, want exactly [sp-slung:size-ok]", got)
		}
	})

	t.Run("a rework ReworkWaived passes but AutoWaived does not resumes its kept branch over the split trigger", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(underLimit(100))
		f.originBranches["gastown/"+branch] = true
		env := splitEnv(f)
		r := runSpecDispatchCycle(env)

		if len(f.slung) != 1 || f.slungResume[0] != branch {
			t.Fatalf("slung %v resume %v, want the rework resumed on %q", f.slung, f.slungResume, branch)
		}
		if got := splitSlungLabels(f, "gt-a"); !slices.Equal(got, []string{"sp-slung:size-ok"}) {
			t.Fatalf("sp-slung labels = %q, want exactly [sp-slung:size-ok]", got)
		}
		if slices.Contains(f.labels["gt-a"], specdispatch.SplitLabel) || len(splitHoldLines(r.Skipped)) != 0 {
			t.Fatalf("labels = %v skipped = %+v, want no split label or hold", f.labels["gt-a"], r.Skipped)
		}
	})

	t.Run("a rework ReworkWaived passes but AutoWaived does not is held when its kept branch is gone", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(underLimit(100))
		env := splitEnv(f)
		r := runSpecDispatchCycle(env)

		if len(f.slung) != 0 {
			t.Fatalf("slung %v, want none: the gone-branch rework is held for splitting", f.slung)
		}
		if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, "held for splitting") {
			t.Fatalf("skipped = %+v, want the split hold line", r.Skipped)
		}
		if !slices.Contains(f.labels["gt-a"], specdispatch.SplitLabel) {
			t.Fatalf("labels = %v, want %s written", f.labels["gt-a"], specdispatch.SplitLabel)
		}
		if got := splitSlungLabels(f, "gt-a"); len(got) != 0 {
			t.Fatalf("sp-slung labels = %q, want none", got)
		}
	})
}

// TestSpecDispatchHoldsACandidateWhenOriginCannotBeChecked: a resume branch
// that cannot be verified is unknown, not gone, so the bead is left for the
// next tick instead of being handed to a polecat starting from main.
func TestSpecDispatchHoldsACandidateWhenOriginCannotBeChecked(t *testing.T) {
	t.Parallel()
	recovered := cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z")
	recovered.Notes = patrolscan.ResumeBranchNote("polecat/mica/gt-a+mu1")
	f := newFakeSpecTown(recovered)
	f.originErr = errors.New("origin unreachable")

	r := runSpecDispatchCycle(f.env())
	if len(f.slung) != 0 {
		t.Fatalf("slung %v, want none: the branch could not be checked", f.slung)
	}
	if len(r.Errors) != 1 || !strings.Contains(r.Errors[0], "cannot check resume branch") {
		t.Fatalf("report = %+v, want one error naming the uncheckable branch", r)
	}
}

func TestSpecDispatchRespectsCapsAndRoster(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.roster = specRoster{Live: map[string]int{"deepseek-flash": 2, "claude-sonnet": 2}}
	r := runSpecDispatchCycle(f.env())
	if len(f.slung) != 0 || !strings.Contains(r.Skipped[0].Line, "seats full") {
		t.Fatalf("slung %v skipped %+v", f.slung, r.Skipped)
	}
	if r.Roster != "deepseek-flash 2/2, claude-sonnet 2/2" {
		t.Errorf("roster = %q", r.Roster)
	}

	f = newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.rosterErr = errors.New("no tmux server")
	r = runSpecDispatchCycle(f.env())
	if len(f.slung) != 0 || len(r.Errors) != 1 {
		t.Fatalf("an unreadable roster must not dispatch: slung %v report %+v", f.slung, r)
	}

	f = newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	env := f.env()
	env.Budget.MinSpawnGap = 4 * time.Minute
	f.roster = specRoster{Newest: env.Now().Add(-time.Minute)}
	if runSpecDispatchCycle(env); len(f.slung) != 0 {
		t.Fatalf("min_spawn_gap ignored: slung %v", f.slung)
	}
}

// gt-zkdwt: the dispatcher slung a red-main bead while the red-main owner's
// revert of the same breakage was in flight, sending a polecat to fix forward
// in parallel with the revert that supersedes it.
func TestSpecDispatchHoldsRedMainBeadsWhileARevertIsInFlight(t *testing.T) {
	t.Parallel()
	redMain := cleanSpec("gt-red", 1, "2026-09-29T10:00:00Z")
	redMain.Labels = []string{specdispatch.LabelRedMain}

	// The revert is building or queued: the fix-forward bead is not a
	// candidate, and nothing is written on it.
	f := newFakeSpecTown(redMain)
	f.revert["gastown"] = &specdispatch.Revert{Culprit: "gt-cul", StartedAt: specTestNow.Add(-5 * time.Minute)}
	r := runSpecDispatchCycle(f.env())
	if len(f.slung) != 0 {
		t.Fatalf("slung the red-main bead while a revert was in flight: %v", f.slung)
	}
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, "gt-cul") {
		t.Fatalf("report = %+v; want one skip naming the culprit", r)
	}
	if len(f.notes["gt-red"]) != 0 || len(f.labels["gt-red"]) != 0 {
		t.Fatalf("held bead commented or labeled: notes %v, labels %v", f.notes, f.labels)
	}

	// A landed, rejected or never-filed revert leaves no state, and the bead
	// is a candidate again.
	f = newFakeSpecTown(redMain)
	if r := runSpecDispatchCycle(f.env()); len(f.slung) != 1 {
		t.Fatalf("slung %v, want the red-main bead once no revert is in flight (report %+v)", f.slung, r)
	}
}

// The hold is the red-main bead's alone: other work in the rig keeps
// dispatching while the owner reverts.
func TestSpecDispatchHoldsOnlyRedMainBeads(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-plain", 1, "2026-09-29T10:00:00Z"))
	f.revert["gastown"] = &specdispatch.Revert{Culprit: "gt-cul", StartedAt: specTestNow.Add(-5 * time.Minute)}
	if r := runSpecDispatchCycle(f.env()); len(f.slung) != 1 {
		t.Fatalf("slung %v, want the plain bead dispatched beside a revert in flight (report %+v)", f.slung, r)
	}
}

// gt-wgyca: a revert record left behind with no bead — a crash mid-build, or
// one closed by hand — held the rig's red-main beads with nothing to expire
// it. A bead-less record past the age is ignored, and the tick says so once,
// naming the culprit and how long it has sat.
func TestSpecDispatchIgnoresAStaleRevertRecord(t *testing.T) {
	t.Parallel()
	redMain := cleanSpec("gt-red", 1, "2026-09-29T10:00:00Z")
	redMain.Labels = []string{specdispatch.LabelRedMain}

	f := newFakeSpecTown(redMain)
	f.revert["gastown"] = &specdispatch.Revert{Culprit: "gt-cul", StartedAt: specTestNow.Add(-31 * time.Minute)}
	r := runSpecDispatchCycle(f.env())
	if len(f.slung) != 1 {
		t.Fatalf("slung %v, want the red-main bead once the record is stale (report %+v)", f.slung, r)
	}
	if len(r.Skipped) != 0 {
		t.Fatalf("stale record still held a bead: %+v", r.Skipped)
	}
	if len(r.Notices) != 1 || !strings.Contains(r.Notices[0], "gt-cul") || !strings.Contains(r.Notices[0], "31 minutes") {
		t.Fatalf("notices = %v, want one naming the culprit and its age", r.Notices)
	}

	// A record with no start time at all is the same stale: it cannot prove
	// the build it describes is still running.
	f = newFakeSpecTown(redMain)
	f.revert["gastown"] = &specdispatch.Revert{Culprit: "gt-cul"}
	r = runSpecDispatchCycle(f.env())
	if len(f.slung) != 1 || len(r.Notices) != 1 || !strings.Contains(r.Notices[0], "gt-cul") {
		t.Fatalf("slung %v notices %v; want the bead dispatched with one notice", f.slung, r.Notices)
	}
}

// The state read is the dispatcher's only view of the revert: absent,
// malformed and revert-free states all mean "no revert", so a rig whose state
// cannot be read never loses its red-main beads for good.
func TestRigRevertInFlightReadsTheStateFile(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	dir := filepath.Join(town, ".runtime", "red-main")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	open := func(string) bool { return true }
	silent := func(string) bool { return false }
	if rv := rigRevertInFlight(town, "gastown", open); rv != nil {
		t.Fatalf("absent state = %+v, want nil", rv)
	}
	state := filepath.Join(dir, "gastown.json")
	if err := os.WriteFile(state, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rv := rigRevertInFlight(town, "gastown", open); rv != nil {
		t.Fatalf("malformed state = %+v, want nil", rv)
	}
	if err := os.WriteFile(state, []byte(`{"last_green":"aaa","revert":{"culprit":"gt-cul","bead":"gt-rv"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if rv := rigRevertInFlight(town, "gastown", open); rv == nil || rv.Culprit != "gt-cul" || rv.Bead != "gt-rv" {
		t.Fatalf("state = %+v, want the revert of gt-cul as gt-rv", rv)
	}
	// A closed or missing revert bead is a revert that already finished, or
	// one a crash never filed: the record is dead and holds nothing.
	if rv := rigRevertInFlight(town, "gastown", silent); rv != nil {
		t.Fatalf("closed or missing bead = %+v, want nil", rv)
	}
	// A building revert carries no bead, so no bead status can rule it out.
	if err := os.WriteFile(state, []byte(`{"revert":{"culprit":"gt-cul","started_at":"2026-09-30T11:59:00Z"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if rv := rigRevertInFlight(town, "gastown", silent); rv == nil || rv.Culprit != "gt-cul" {
		t.Fatalf("building revert = %+v, want the revert of gt-cul", rv)
	}
}

// A revert bead holds only while it is open: a closed one is a revert that
// already landed or was rejected, and a dispatcher that kept holding on it
// would strand the rig's red-main beads.
func TestRevertStatusOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status string
		open   bool
	}{
		{status: "open", open: true},
		{status: "in_progress", open: true},
		{status: "hooked", open: true},
		{status: "closed"},
		{status: "tombstone"},
		{status: " closed "},
	} {
		if got := revertStatusOpen(tc.status); got != tc.open {
			t.Errorf("revertStatusOpen(%q) = %v, want %v", tc.status, got, tc.open)
		}
	}
}

func TestSpecDispatchHoldsAndExclusions(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.hold = "town ESTOP active"
	if r := runSpecDispatchCycle(f.env()); r.Hold == "" || len(f.slung) != 0 {
		t.Fatalf("hold ignored: %+v", r)
	}

	f = newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.rigHold["gastown"] = "rig ESTOP"
	if runSpecDispatchCycle(f.env()); len(f.slung) != 0 {
		t.Fatalf("rig hold ignored")
	}

	var excluded []specdispatch.Spec
	for i, label := range []string{"gt:ready-to-land", "needs-human"} {
		s := cleanSpec("gt-x"+string(rune('a'+i)), 1, "2026-09-29T10:00:00Z")
		s.Labels = append(s.Labels, label)
		excluded = append(excluded, s)
	}
	deferred := cleanSpec("gt-deferred", 1, "2026-09-29T10:00:00Z")
	deferred.Status = "deferred"
	excluded = append(excluded, deferred)
	f = newFakeSpecTown(excluded...)
	if r := runSpecDispatchCycle(f.env()); len(f.slung) != 0 || r.Candidates != 0 {
		t.Fatalf("excluded beads considered: slung %v report %+v", f.slung, r)
	}

	// The reviewer label was retired with the role: it is on no
	// exclusion list and routes nothing, so a bead still wearing it dispatches
	// as ordinary ready work. An operator with held beads re-labels them.
	retired := cleanSpec("gt-retired-label", 1, "2026-09-29T10:00:00Z")
	retired.Labels = append(retired.Labels, "needs-mayor-review")
	f = newFakeSpecTown(retired)
	if r := runSpecDispatchCycle(f.env()); len(f.slung) != 1 {
		t.Fatalf("the retired label still held a bead: slung %v report %+v", f.slung, r)
	}
}

// A rig held out of new dispatches has its candidate skipped while another
// rig's bead in the same tick is dispatched: the tick reads the hold record
// off the registry (dispatch.RigHold), so the hold stops gastown and leaves
// devops alone (gt-vty1v acceptance 3).
func TestSpecDispatchHeldRigSkipsOnlyItsCandidates(t *testing.T) {
	t.Parallel()
	townRoot := specTown(t)
	data, err := json.Marshal(&config.RigsConfig{Version: 1, Rigs: map[string]config.RigEntry{"gastown": {}, "devops": {}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := townconfig.Hold(townRoot, "gastown", config.RigDispatchHold{
		Since: specTestNow, By: "Test Operator", Reason: "drain the landing backlog",
	}); err != nil {
		t.Fatal(err)
	}

	f := newFakeSpecTown(
		cleanSpec("gt-held", 1, "2026-09-29T10:00:00Z"),
		cleanSpec("dv-open", 1, "2026-09-29T11:00:00Z"),
	)
	f.rigOf = map[string]string{"gt-held": "gastown", "dv-open": "devops"}
	env := f.env()
	env.RigHold = func(rig string) string { return dispatch.RigHold(townRoot, rig) }
	env.PerTick = 2

	report := runSpecDispatchCycle(env)

	if len(f.slung) != 1 || f.slung[0] != "dv-open" {
		t.Errorf("slung = %v, want the devops candidate alone", f.slung)
	}
	if len(report.Skipped) != 1 || report.Skipped[0].Bead != "gt-held" || report.Skipped[0].Rig != "gastown" {
		t.Fatalf("skipped = %+v, want the held gastown candidate alone", report.Skipped)
	}
	line := report.Skipped[0].Line
	if !strings.Contains(line, specdispatch.SkipRigHold) || !strings.Contains(line, "drain the landing backlog") ||
		!strings.Contains(line, "gt rig release gastown") {
		t.Errorf("skip line = %q, want a rig hold naming the reason and the release command", line)
	}
}

// A bead whose last sling failed at session start rests out its backoff before
// the tick tries it again, while a bead with no failure record is dispatched as
// usual. The failed sling left the bead open and unassigned, so
// without the check every tick re-slings it into the same failure.
func TestSpecDispatchStartupBackoff(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := dispatch.RecordStartupFailure(townRoot, "gt-resting", "startup blocked: trust dialog"); err != nil {
		t.Fatal(err)
	}
	f := newFakeSpecTown(
		cleanSpec("gt-resting", 1, "2026-09-29T10:00:00Z"),
		cleanSpec("gt-fresh", 1, "2026-09-29T10:00:00Z"),
	)
	env := f.env()
	env.PerTick = 2
	env.StartupBackoff = func(id string) string { return dispatch.StartupBackoff(townRoot, id) }
	r := runSpecDispatchCycle(env)

	if len(f.slung) != 1 || f.slung[0] != "gt-fresh" {
		t.Fatalf("slung %v, want only gt-fresh: a resting bead waits out its backoff", f.slung)
	}
	want := "gt-resting: " + specdispatch.SkipStartupBackoff
	if len(r.Skipped) != 1 || !strings.HasPrefix(r.Skipped[0].Line, want) || !strings.Contains(r.Skipped[0].Line, "trust dialog") {
		t.Fatalf("skipped = %+v, want one line starting %q naming the failure", r.Skipped, want)
	}
}

// A bead resting out its backoff leaves the tick before it takes a seat, so the
// seat it would have used is still free: a bead pinned to the same agent and one
// pinned to another both dispatch on their own seat.
func TestSpecDispatchStartupBackoffLeavesTheSeatFree(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := dispatch.RecordStartupFailure(townRoot, "gt-resting", "startup blocked: trust dialog"); err != nil {
		t.Fatal(err)
	}
	pinned := func(id, agent string) specdispatch.Spec {
		s := cleanSpec(id, 1, "2026-09-29T10:00:00Z")
		s.Labels = []string{"agent:" + agent}
		return s
	}
	f := newFakeSpecTown(
		pinned("gt-resting", "deepseek-flash"),
		pinned("gt-same", "deepseek-flash"),
		pinned("gt-other", "claude-sonnet"),
	)
	env := f.env()
	env.PerTick = 3
	env.StartupBackoff = func(id string) string { return dispatch.StartupBackoff(townRoot, id) }
	r := runSpecDispatchCycle(env)

	seats := map[string]string{}
	for i, id := range f.slung {
		seats[id] = f.slingSeats[i].Agent
	}
	if len(f.slung) != 2 || seats["gt-same"] != "deepseek-flash" || seats["gt-other"] != "claude-sonnet" {
		t.Fatalf("slung %v onto %v, want gt-same on deepseek-flash and gt-other on claude-sonnet", f.slung, f.slingSeats)
	}
	if len(r.Skipped) != 1 || r.Skipped[0].Bead != "gt-resting" {
		t.Fatalf("skipped = %+v, want only gt-resting", r.Skipped)
	}
}

func TestSpecDispatchRetriesDoltContention(t *testing.T) {
	t.Parallel()
	contention := errors.New("formula failed: bd mol bond: Error 1213 (40001): serialization failure")

	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.slingErrs["gt-a"] = []error{contention, contention}
	r := runSpecDispatchCycle(f.env())
	if len(f.slung) != 1 || f.sleeps != 2 || !strings.Contains(r.Dispatched[0].Line, "after 3 attempts") {
		t.Fatalf("slung %v sleeps %d report %+v", f.slung, f.sleeps, r.Dispatched)
	}
}

// Contention that outlasts every retry is a deferral, not a failure: the next
// tick repeats the dispatch, since the bead is still unassigned. The label the
// failure path adds excludes the bead until an operator clears it,
// which is wrong for a bead the contention itself cleared.
func TestSpecDispatchContentionThatOutlastsItsRetriesIsADeferral(t *testing.T) {
	t.Parallel()
	contention := errors.New("formula failed: bd mol bond: Error 1213 (40001): serialization failure")
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	for i := 0; i < specdispatch.RetryAttempts; i++ {
		f.slingErrs["gt-a"] = append(f.slingErrs["gt-a"], contention)
	}
	r := runSpecDispatchCycle(f.env())
	if len(f.slung) != 0 || len(r.Failed) != 0 || len(r.Deferred) != 1 {
		t.Fatalf("slung %v failed %+v deferred %+v, want one deferral and no failure", f.slung, r.Failed, r.Deferred)
	}
	if line := r.Deferred[0].Line; !strings.Contains(line, "database contention") || !strings.Contains(line, "retry at 2026-09-30T12:00:05Z (attempt 1)") {
		t.Errorf("deferral line = %q", line)
	}
	if n := len(f.notes["gt-a"]); n != 0 {
		t.Errorf("annotated %d times, want none: the bead is not held out of the queue", n)
	}
	if got := f.labels["gt-a"]; len(got) != 0 {
		t.Errorf("labels = %v, want none: %s must not stick after contention clears", got, specdispatch.DispatchFailedLabel)
	}
	// The bead is still a candidate, so the next tick slings it once the
	// contention is gone. That tick runs at the retry time the deferral wrote
	// (five seconds on): before it, the bead waits out its backoff.
	later := f.env()
	later.Now = func() time.Time { return specTestNow.Add(5 * time.Second) }
	if r := runSpecDispatchCycle(later); len(r.Dispatched) != 1 || len(f.slung) != 1 {
		t.Errorf("next tick: dispatched %+v, slung %v; want the bead slung", r.Dispatched, f.slung)
	}
}

// A sandbox image that lags the installed gt refuses the sling for the seat's
// sake, not the bead's: the dispatcher defers it, adds no failed label and no
// note, and the next tick slings it once the image is rebuilt. Any other sling
// failure still labels the bead.
func TestSpecDispatchImageDriftIsADeferralAndOtherFailuresAreNot(t *testing.T) {
	t.Parallel()
	drift := fmt.Errorf("starting polecat session: %w", fmt.Errorf("starting session: %w", session.ErrImageDrift))
	cases := []struct {
		name         string
		err          error
		wantFailed   int
		wantDeferred int
		wantLabel    bool
	}{
		{"image_drift_defers", drift, 0, 1, false},
		{"another_failure_labels", errors.New("starting polecat session: tmux: no server"), 1, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
			f.slingErrs["gt-a"] = []error{tc.err}
			r := runSpecDispatchCycle(f.env())
			if len(r.Failed) != tc.wantFailed || len(r.Deferred) != tc.wantDeferred || len(f.slung) != 0 {
				t.Fatalf("failed %+v deferred %+v slung %v; want %d failed and %d deferred", r.Failed, r.Deferred, f.slung, tc.wantFailed, tc.wantDeferred)
			}
			if got := len(f.labels["gt-a"]) > 0; got != tc.wantLabel {
				t.Errorf("labels = %v, want label added = %v", f.labels["gt-a"], tc.wantLabel)
			}
			if tc.wantLabel {
				return
			}
			if n := len(f.notes["gt-a"]); n != 0 {
				t.Errorf("annotated %d times, want none: the bead is not held out of the queue", n)
			}
			if line := r.Deferred[0].Line; !strings.Contains(line, "image lags the installed gt") || !strings.Contains(line, session.ErrImageDrift.Error()) {
				t.Errorf("deferral line = %q, want it to name the drift", line)
			}
			// Still a candidate: the next tick slings it once the image matches.
			if r := runSpecDispatchCycle(f.env()); len(r.Dispatched) != 1 || len(f.slung) != 1 {
				t.Errorf("next tick: dispatched %+v, slung %v; want the bead slung", r.Dispatched, f.slung)
			}
		})
	}
}

// A rig's cache volume that cannot be created defers the bead the way a drifted
// image does: no failed label, no note, and the next tick slings it once the
// volume exists.
func TestSpecDispatchCacheVolumeIsADeferralNotAFailure(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.slingErrs["gt-a"] = []error{fmt.Errorf("starting polecat session: %w", fmt.Errorf("creating sandbox: %w", session.ErrCacheVolume))}
	r := runSpecDispatchCycle(f.env())
	if len(r.Failed) != 0 || len(r.Deferred) != 1 || len(f.slung) != 0 {
		t.Fatalf("failed %+v deferred %+v slung %v; want 0 failed and 1 deferred", r.Failed, r.Deferred, f.slung)
	}
	if n := len(f.labels["gt-a"]); n != 0 {
		t.Errorf("labels = %v, want no spec-dispatch-failed label", f.labels["gt-a"])
	}
	if n := len(f.notes["gt-a"]); n != 0 {
		t.Errorf("annotated %d times, want none", n)
	}
	if line := r.Deferred[0].Line; !strings.Contains(line, "cache volume cannot be created") {
		t.Errorf("deferral line = %q, want it to name the volume", line)
	}
	if r := runSpecDispatchCycle(f.env()); len(r.Dispatched) != 1 || len(f.slung) != 1 {
		t.Errorf("next tick: dispatched %+v, slung %v; want the bead slung", r.Dispatched, f.slung)
	}
}

// A sandbox pod the scheduler could not place defers the bead the way a missing
// cache volume does: no failed label, no note, and the next tick slings it once
// the cluster has room.
func TestSpecDispatchUnplaceablePodIsADeferralNotAFailure(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.slingErrs["gt-a"] = []error{fmt.Errorf("starting polecat session: %w", fmt.Errorf("starting session: %w", session.ErrSandboxUnplaceable))}
	r := runSpecDispatchCycle(f.env())
	if len(r.Failed) != 0 || len(r.Deferred) != 1 || len(f.slung) != 0 {
		t.Fatalf("failed %+v deferred %+v slung %v; want 0 failed and 1 deferred", r.Failed, r.Deferred, f.slung)
	}
	if n := len(f.labels["gt-a"]); n != 0 {
		t.Errorf("labels = %v, want no spec-dispatch-failed label", f.labels["gt-a"])
	}
	if n := len(f.notes["gt-a"]); n != 0 {
		t.Errorf("annotated %d times, want none", n)
	}
	if line := r.Deferred[0].Line; !strings.Contains(line, "pod could not be placed") {
		t.Errorf("deferral line = %q, want it to name the placement", line)
	}
	if r := runSpecDispatchCycle(f.env()); len(r.Dispatched) != 1 || len(f.slung) != 1 {
		t.Errorf("next tick: dispatched %+v, slung %v; want the bead slung", r.Dispatched, f.slung)
	}
}

// A sandbox name the gateway still holds defers the bead like an unplaceable pod.
// A sling error that does not wrap the refusal still labels it.
func TestSpecDispatchNameHeldIsADeferralNotAFailure(t *testing.T) {
	t.Parallel()
	nameHeld := fmt.Errorf("starting polecat session: creating sandbox dv-rudder: %w: %w", session.ErrSandboxNameHeld, errors.New("being deleted"))
	for _, tc := range []struct {
		name     string
		err      error
		deferred bool
	}{
		{"name_held_defers", nameHeld, true},
		{"other_failure_labels", errors.New("starting polecat session: quota exceeded"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
			f.slingErrs["gt-a"] = []error{tc.err}
			r := runSpecDispatchCycle(f.env())
			if labeled := slices.Contains(f.labels["gt-a"], specdispatch.DispatchFailedLabel); labeled == tc.deferred {
				t.Errorf("labels = %v, want %s added = %v", f.labels["gt-a"], specdispatch.DispatchFailedLabel, !tc.deferred)
			}
			if !tc.deferred {
				return
			}
			if len(r.Failed) != 0 || len(r.Deferred) != 1 || len(f.slung) != 0 || len(f.notes["gt-a"]) != 0 {
				t.Fatalf("failed %+v deferred %+v slung %v notes %v; want 0 failed, 1 deferred, no note", r.Failed, r.Deferred, f.slung, f.notes["gt-a"])
			}
			if line := r.Deferred[0].Line; !strings.Contains(line, "still holds a sandbox of the seat's name") {
				t.Errorf("deferral line = %q, want it to name the held seat name", line)
			}
		})
	}
}

// A bond that could not take the town bond lock within its wait never reached
// bd, so it is not Dolt contention, but it defers the bead the way contention
// does: the queue that outlasted the bound is the town's load, not the bead's,
// and the sling gave back the respawn it charged for it. The
// dispatcher adds no failed label and no note, and the next tick slings the
// bead once the bond queue drains. A formula failure that is not the lock still
// labels the bead.
func TestSpecDispatchBondLockTimeoutIsADeferral(t *testing.T) {
	t.Parallel()
	// Wrapped the way the sling returns it: instantiating the formula, then
	// the bond under it.
	lockTimeout := fmt.Errorf("instantiating formula mol-polecat-work: %w",
		fmt.Errorf("bonding: spawning and attaching proto: %w", ErrBondLockTimeout))
	for _, tc := range []struct {
		name         string
		err          error
		wantFailed   int
		wantDeferred int
		wantLabel    bool
	}{
		{"bond_lock_timeout_defers", lockTimeout, 0, 1, false},
		{"another_formula_failure_labels", errors.New("instantiating formula mol-polecat-work: unknown var"), 1, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
			f.slingErrs["gt-a"] = []error{tc.err}
			r := runSpecDispatchCycle(f.env())
			if len(r.Failed) != tc.wantFailed || len(r.Deferred) != tc.wantDeferred || len(f.slung) != 0 {
				t.Fatalf("failed %+v deferred %+v slung %v; want %d failed and %d deferred", r.Failed, r.Deferred, f.slung, tc.wantFailed, tc.wantDeferred)
			}
			if got := slices.Contains(f.labels["gt-a"], specdispatch.DispatchFailedLabel); got != tc.wantLabel {
				t.Errorf("labels = %v, want %s added = %v", f.labels["gt-a"], specdispatch.DispatchFailedLabel, tc.wantLabel)
			}
			if tc.wantLabel {
				return
			}
			if n := len(f.notes["gt-a"]); n != 0 {
				t.Errorf("annotated %d times, want none: the bead is not held out of the queue", n)
			}
			if line := r.Deferred[0].Line; !strings.Contains(line, "town bond lock did not free") {
				t.Errorf("deferral line = %q, want it to name the bond lock", line)
			}
			// Still a candidate: the next tick slings it once the queue drains.
			if r := runSpecDispatchCycle(f.env()); len(r.Dispatched) != 1 || len(f.slung) != 1 {
				t.Errorf("next tick: dispatched %+v, slung %v; want the bead slung", r.Dispatched, f.slung)
			}
		})
	}
}

// A sling whose hook write loses the assignee-lock race is the seat's
// contention, not the bead's defect: one timeout defers the bead with no
// failed label and the next tick slings it again, the third consecutive
// timeout labels it because the lock really is stuck, and any other failure
// labels at once as it always has.
func TestSpecDispatchLockTimeoutIsTransient(t *testing.T) {
	t.Parallel()
	const seat = "sbx-flash"
	// Wrapped the way the engine returns it (internal/sling: "serializing hook
	// write for %s: %w").
	lockTimeout := fmt.Errorf("serializing hook write for gastown/polecats/sbx-flash-1: %w", ErrAssigneeLockTimeout)

	t.Run("one timeout defers and requeues", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
		f.seats = []specdispatch.Seat{{Agent: seat, Cap: 1}}
		f.slingErrs["gt-a"] = []error{lockTimeout}
		r := runSpecDispatchCycle(f.env())

		if len(r.Failed) != 0 || len(r.Deferred) != 1 {
			t.Fatalf("failed %+v deferred %+v, want one deferral and no failure", r.Failed, r.Deferred)
		}
		if got := f.labels["gt-a"]; len(got) != 0 {
			t.Fatalf("labels = %v, want none: the bead keeps its place in the queue", got)
		}
		if line := r.Deferred[0].Line; !strings.Contains(line, seat) || !strings.Contains(line, "(1 of 3)") {
			t.Errorf("deferral line = %q, want the seat named and the count 1 of 3", line)
		}
		if got := specdispatch.LockTimeoutAttempts(f.specs["gt-a"].Metadata); got != 1 {
			t.Errorf("recorded count = %d, want 1", got)
		}
		// Still a candidate: the next tick slings it, and that success clears
		// the count.
		if r := runSpecDispatchCycle(f.env()); len(r.Dispatched) != 1 || len(f.slung) != 1 {
			t.Fatalf("next tick: dispatched %+v, slung %v; want the bead slung", r.Dispatched, f.slung)
		}
		if got := specdispatch.LockTimeoutAttempts(f.specs["gt-a"].Metadata); got != 0 {
			t.Errorf("count after the successful sling = %d, want 0", got)
		}
	})

	t.Run("third consecutive timeout labels", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(withLockTimeouts(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"), 2))
		f.seats = []specdispatch.Seat{{Agent: seat, Cap: 1}}
		f.slingErrs["gt-a"] = []error{lockTimeout}
		r := runSpecDispatchCycle(f.env())

		if len(r.Failed) != 1 || len(r.Deferred) != 0 {
			t.Fatalf("failed %+v deferred %+v, want the third timeout to fail the sling", r.Failed, r.Deferred)
		}
		if !slices.Contains(f.labels["gt-a"], specdispatch.DispatchFailedLabel) {
			t.Fatalf("labels = %v, want %s: a stuck lock has to surface", f.labels["gt-a"], specdispatch.DispatchFailedLabel)
		}
		if line := r.Failed[0].Line; !strings.Contains(line, "3 ticks in a row") {
			t.Errorf("failure line = %q, want it to say why the label was added", line)
		}
		// The count is cleared so a person who clears the label gives the bead
		// a fresh set of retries.
		if got := specdispatch.LockTimeoutAttempts(f.specs["gt-a"].Metadata); got != 0 {
			t.Errorf("count after the label = %d, want 0", got)
		}
	})

	t.Run("another failure labels at once", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(withLockTimeouts(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"), 1))
		f.seats = []specdispatch.Seat{{Agent: seat, Cap: 1}}
		f.slingErrs["gt-a"] = []error{errors.New("starting polecat session: tmux: boom")}
		r := runSpecDispatchCycle(f.env())

		if len(r.Failed) != 1 || len(r.Deferred) != 0 {
			t.Fatalf("failed %+v deferred %+v, want the failure to label the bead", r.Failed, r.Deferred)
		}
		if !slices.Contains(f.labels["gt-a"], specdispatch.DispatchFailedLabel) {
			t.Fatalf("labels = %v, want %s", f.labels["gt-a"], specdispatch.DispatchFailedLabel)
		}
		// A different failure breaks the run, so no stale count survives it.
		if got := specdispatch.LockTimeoutAttempts(f.specs["gt-a"].Metadata); got != 0 {
			t.Errorf("count after another failure = %d, want 0", got)
		}
	})

	// A count that cannot be written is no bound: without it the next tick
	// would read 0 and defer the bead forever, so the bead is labeled instead.
	t.Run("an unwritable count labels the bead", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
		f.seats = []specdispatch.Seat{{Agent: seat, Cap: 1}}
		f.slingErrs["gt-a"] = []error{lockTimeout}
		f.lockTimeoutWriteErr = map[string]error{"gt-a": errors.New("bd update: store busy")}
		r := runSpecDispatchCycle(f.env())

		if !slices.Contains(f.labels["gt-a"], specdispatch.DispatchFailedLabel) {
			t.Fatalf("labels = %v, want %s when the count cannot be recorded", f.labels["gt-a"], specdispatch.DispatchFailedLabel)
		}
		if len(r.Errors) != 1 || !strings.Contains(r.Errors[0], "recording the lock timeout count") {
			t.Errorf("errors = %v, want the failed write reported", r.Errors)
		}
	})

	// An env with no counter at all cannot bound the retries either: the
	// timeout it cannot record labels the bead rather than deferring it on a
	// count nothing remembers.
	t.Run("an unwired counter labels the bead", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
		f.seats = []specdispatch.Seat{{Agent: seat, Cap: 1}}
		f.slingErrs["gt-a"] = []error{lockTimeout}
		env := f.env()
		env.RecordLockTimeout = nil
		r := runSpecDispatchCycle(env)

		if !slices.Contains(f.labels["gt-a"], specdispatch.DispatchFailedLabel) {
			t.Fatalf("labels = %v, want %s when no count can be recorded", f.labels["gt-a"], specdispatch.DispatchFailedLabel)
		}
		if len(r.Errors) != 1 || !strings.Contains(r.Errors[0], "no lock timeout counter is wired") {
			t.Errorf("errors = %v, want the unwired counter reported", r.Errors)
		}
	})

	// The second consecutive timeout is still inside the bound: the bead keeps
	// its place in the queue and the count moves to 2.
	t.Run("the second timeout still defers", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(withLockTimeouts(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"), 1))
		f.seats = []specdispatch.Seat{{Agent: seat, Cap: 1}}
		f.slingErrs["gt-a"] = []error{lockTimeout}
		r := runSpecDispatchCycle(f.env())

		if len(r.Failed) != 0 || len(r.Deferred) != 1 {
			t.Fatalf("failed %+v deferred %+v, want one deferral and no failure", r.Failed, r.Deferred)
		}
		if got := f.labels["gt-a"]; len(got) != 0 {
			t.Fatalf("labels = %v, want none inside the bound", got)
		}
		if got := specdispatch.LockTimeoutAttempts(f.specs["gt-a"].Metadata); got != 2 {
			t.Errorf("recorded count = %d, want 2", got)
		}
		if line := r.Deferred[0].Line; !strings.Contains(line, "(2 of 3)") {
			t.Errorf("deferral line = %q, want the count 2 of 3", line)
		}
	})

	// The count the sling adds to is the one the bead's last-moment read
	// returned, not the one the board carried: the two reads are 45 s apart and
	// the count is written in between.
	t.Run("the count rides the last-moment read", func(t *testing.T) {
		t.Parallel()
		board := cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z")
		f := newFakeSpecTown(board)
		f.seats = []specdispatch.Seat{{Agent: seat, Cap: 1}}
		f.slingErrs["gt-a"] = []error{lockTimeout}
		// The board carried the bead without a count; the read just before the
		// sling sees the two earlier timeouts written since.
		f.showSeq["gt-a"] = []specRead{{spec: withLockTimeouts(board, 2)}}
		r := runSpecDispatchCycle(f.env())

		if len(r.Failed) != 1 || len(r.Deferred) != 0 {
			t.Fatalf("failed %+v deferred %+v, want the last-moment count to reach the bound", r.Failed, r.Deferred)
		}
		if !slices.Contains(f.labels["gt-a"], specdispatch.DispatchFailedLabel) {
			t.Fatalf("labels = %v, want %s: the board's stale count must not restart the run", f.labels["gt-a"], specdispatch.DispatchFailedLabel)
		}
	})

	// A bead whose count is gone is not a bead that never timed out: the run
	// its comments record is still the run, so the next timeout labels it
	// rather than starting over.
	t.Run("a lost count over a recorded timeout labels the bead", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
		f.seats = []specdispatch.Seat{{Agent: seat, Cap: 1}}
		f.slingErrs["gt-a"] = []error{lockTimeout}
		f.notes["gt-a"] = []string{fmt.Sprintf("%sgt-a: sling deferred, %s's hook write lock stayed held for its whole wait (2 of 3): serializing hook write: timed out",
			specDispatchNotePrefix, seat)}
		r := runSpecDispatchCycle(f.env())

		if len(r.Failed) != 1 || len(r.Deferred) != 0 {
			t.Fatalf("failed %+v deferred %+v, want the run to surface", r.Failed, r.Deferred)
		}
		if !slices.Contains(f.labels["gt-a"], specdispatch.DispatchFailedLabel) {
			t.Fatalf("labels = %v, want %s for a run whose count was lost", f.labels["gt-a"], specdispatch.DispatchFailedLabel)
		}
		if line := r.Failed[0].Line; !strings.Contains(line, "stored count was gone") {
			t.Errorf("failure line = %q, want it to say the stored count was gone", line)
		}
	})

	// A history that cannot be read is no clean history: the bead is labeled
	// rather than deferred on a run nothing measured.
	t.Run("an unreadable history labels the bead", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
		f.seats = []specdispatch.Seat{{Agent: seat, Cap: 1}}
		f.slingErrs["gt-a"] = []error{lockTimeout}
		f.lockTimeoutHistoryErr = errors.New("bd comments: store busy")
		r := runSpecDispatchCycle(f.env())

		if !slices.Contains(f.labels["gt-a"], specdispatch.DispatchFailedLabel) {
			t.Fatalf("labels = %v, want %s when the history cannot be read", f.labels["gt-a"], specdispatch.DispatchFailedLabel)
		}
		if line := r.Failed[0].Line; !strings.Contains(line, "history could not be read") {
			t.Errorf("failure line = %q, want it to say why the bead was labeled", line)
		}
	})

	// An env with no history reader cannot tell a lost count from a fresh
	// bead, so the timeout labels rather than deferring on an unread history.
	t.Run("an unwired history reader labels the bead", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
		f.seats = []specdispatch.Seat{{Agent: seat, Cap: 1}}
		f.slingErrs["gt-a"] = []error{lockTimeout}
		env := f.env()
		env.LockTimeoutRecorded = nil
		r := runSpecDispatchCycle(env)

		if !slices.Contains(f.labels["gt-a"], specdispatch.DispatchFailedLabel) {
			t.Fatalf("labels = %v, want %s when no history can be read", f.labels["gt-a"], specdispatch.DispatchFailedLabel)
		}
		if line := r.Failed[0].Line; !strings.Contains(line, "no lock timeout history is wired") {
			t.Errorf("failure line = %q, want the unwired reader named", line)
		}
	})

	// The deferral's comment is the record the lost count cannot be: it names
	// the run without reaching the label, so the next read finds it.
	t.Run("a deferral records the run in its comments", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
		f.seats = []specdispatch.Seat{{Agent: seat, Cap: 1}}
		f.slingErrs["gt-a"] = []error{lockTimeout}
		runSpecDispatchCycle(f.env())

		if got := f.notes["gt-a"]; len(got) != 1 || !strings.Contains(got[0], specdispatch.LockTimeoutPhrase) {
			t.Fatalf("notes = %v, want one comment recording the timeout run", got)
		}
		if !specdispatch.LockTimeoutRecorded(f.notes["gt-a"]) {
			t.Error("the recorded run reads as no run: a lost count would restart it")
		}
	})
}

// withLockTimeouts is a spec whose bead metadata records n consecutive
// assignee-lock timeouts, as the dispatcher's own write leaves them.
func withLockTimeouts(s specdispatch.Spec, n int) specdispatch.Spec {
	s.Metadata = fmt.Appendf(nil, `{%q:%d}`, specdispatch.LockTimeoutAttemptsKey, n)
	return s
}

// lockTimeoutCommentsUnreadable is a store whose comments read is refused, the
// failure a lock-timeout history read must report rather than answer as a bead
// with no run.
type lockTimeoutCommentsUnreadable struct{ *beadsfake.Fake }

func (lockTimeoutCommentsUnreadable) Comments(string) ([]beads.Comment, error) {
	return nil, errors.New("bd comments refused")
}

// The lock-timeout history read answers what the bead's comments say: a bead
// with no deferral comment has no run, and one that carries the dispatcher's
// deferral line does.
func TestSpecLockTimeoutRecordedReadsTheBeadsComments(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-a", Status: "open"})
	read := specLockTimeoutRecorded(func(string) beads.Client { return db })

	if recorded, err := read("gt-a"); err != nil || recorded {
		t.Fatalf("a bead with no comments = %v, %v; want no run and no error", recorded, err)
	}
	deferred := fmt.Sprintf("%sgt-a: sling deferred, sbx-flash's %s for its whole wait (1 of 3): timed out",
		specDispatchNotePrefix, specdispatch.LockTimeoutPhrase)
	if err := db.AddComment("gt-a", deferred); err != nil {
		t.Fatal(err)
	}
	if recorded, err := read("gt-a"); err != nil || !recorded {
		t.Fatalf("a bead with a deferral comment = %v, %v; want the run in progress", recorded, err)
	}
}

// A refused comments read is an error, not "no run": answering a run the read
// never saw would defer the bead on a history nobody read.
func TestSpecLockTimeoutRecordedReportsAnUnreadableHistory(t *testing.T) {
	t.Parallel()
	read := specLockTimeoutRecorded(func(string) beads.Client {
		return lockTimeoutCommentsUnreadable{beadsfake.New()}
	})
	recorded, err := read("gt-a")
	if err == nil || !strings.Contains(err.Error(), "reading comments") {
		t.Fatalf("err = %v, want the refused comments read", err)
	}
	if recorded {
		t.Error("recorded = true for a read that failed: an unread history is not a run")
	}
}

func TestSpecDispatchPoolRefusalIsASkip(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.slingErrs["gt-a"] = []error{&poolBackpressureError{Reason: "pool: seat full (2/2) -> no seat"}}
	r := runSpecDispatchCycle(f.env())
	if len(r.Skipped) != 1 || len(r.Failed) != 0 || len(f.notes["gt-a"]) != 0 || f.sleeps != 0 {
		t.Fatalf("pool refusal handled as failure: %+v notes %v", r, f.notes)
	}
}

// The tick charges a seat when it collects a candidate, so the next candidate
// of the tick sees it taken. A refused sling spawns no polecat and hands the
// seat back. A sling that fails in any other way may have hooked the bead or
// started a session before it returned, so its seat stays charged for the tick,
// and the next tick's snapshot recounts it.
func TestSpecRunPendingSlingsReleasesTheSeatASlingLeftEmpty(t *testing.T) {
	t.Parallel()
	overlap := fmt.Errorf("sling refused: %w", errSlingDuplicateContent)
	contention := errors.New("formula failed: bd mol bond: Error 1213 (40001): serialization failure")
	outlastedRetries := make([]error, specdispatch.RetryAttempts)
	for i := range outlastedRetries {
		outlastedRetries[i] = contention
	}
	cases := []struct {
		name          string
		slingErrs     []error
		spawnThenFail bool
		wantLive      int
	}{
		{name: "the overlap guard refuses the sling", slingErrs: []error{overlap}},
		{name: "the pool refuses the sling", slingErrs: []error{&poolBackpressureError{Reason: "pool: seat full (2/2) -> no seat"}}},
		{name: "contention outlasts every retry", slingErrs: outlastedRetries, wantLive: 1},
		{name: "the sling fails outright", slingErrs: []error{errors.New("sling failed: bd update: boom")}, wantLive: 1},
		{name: "the sandbox image lags the installed gt", slingErrs: []error{fmt.Errorf("starting polecat session: %w", session.ErrImageDrift)}, wantLive: 1},
		{name: "the sling fails after it spawned a polecat", spawnThenFail: true, wantLive: 1},
		{name: "the sling spawns a polecat", wantLive: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
			if len(tc.slingErrs) > 0 {
				f.slingErrs["gt-a"] = tc.slingErrs
			}
			env := f.env()
			if tc.spawnThenFail {
				env.Sling = func(specCandidate, string, specdispatch.SeatChoice) (string, error) {
					return "nux", errors.New("session failed: tmux: boom")
				}
			}
			budget := specdispatch.Budget{
				Seats: []specdispatch.Seat{{Agent: "deepseek-flash", Cap: 3}},
				Now:   specTestNow,
			}
			// The charge the collection loop made for this candidate.
			budget.Bump("deepseek-flash", specTestNow)
			pending := []specPendingSling{{
				id:    "gt-a",
				c:     specCandidate{Spec: f.specs["gt-a"], Rig: "gastown"},
				seat:  specdispatch.SeatChoice{Agent: "deepseek-flash"},
				entry: specDispatchEntry{Bead: "gt-a", Rig: "gastown", Agent: "deepseek-flash"},
			}}
			var report specDispatchReport
			specRunPendingSlings(env, pending, &report, &budget)
			if got := budget.Seats[0].Live; got != tc.wantLive {
				t.Errorf("seat live = %d, want %d", got, tc.wantLive)
			}
			if got := budget.LiveTotal; got != tc.wantLive {
				t.Errorf("live total = %d, want %d", got, tc.wantLive)
			}
		})
	}
}

// A tick plans its slings from a roster read 15 to 25 s earlier, so a seat it
// showed free can be taken by the time the sling starts. Each sling recounts its
// seat just before it starts: one that no longer fits is skipped with the count
// it saw and hands its charged seat back; one that still fits runs as before; and
// a recount that cannot read the seats is reported while the sling runs, since
// the sling's own pool check still counts.
func TestSpecPendingSlingRecountsItsSeatBeforeItStarts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		recount   func(agent string) (specSeatRecount, error)
		wantSling bool
		wantLine  string // the skip line, when the sling is skipped
		wantErr   string // the error line, when the recount cannot read
	}{
		{
			name:     "the seat was taken since the roster",
			recount:  func(string) (specSeatRecount, error) { return specSeatRecount{Seat: 2, Cap: 2}, nil },
			wantLine: "gt-a: no seat (recounted 2/2 before the sling)",
		},
		{
			name: "the town's total was reached since the roster",
			recount: func(string) (specSeatRecount, error) {
				return specSeatRecount{Seat: 1, Cap: 2, Total: 3, MaxTotal: 3}, nil
			},
			wantLine: "gt-a: no seat (recounted 3/3 across every seat before the sling)",
		},
		{
			name: "the seat still has room",
			recount: func(string) (specSeatRecount, error) {
				return specSeatRecount{Seat: 1, Cap: 2, Total: 2, MaxTotal: 3}, nil
			},
			wantSling: true,
		},
		{
			name:      "the seats cannot be read",
			recount:   func(string) (specSeatRecount, error) { return specSeatRecount{Cap: 2}, errors.New("tmux: boom") },
			wantSling: true,
			wantErr:   "gt-a: cannot list the seats before the sling (tmux: boom); dispatching anyway",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
			env := f.env()
			asked := ""
			env.RecountSeat = func(agent string) (specSeatRecount, error) {
				asked = agent
				return tc.recount(agent)
			}
			budget := specdispatch.Budget{
				Seats: []specdispatch.Seat{{Agent: "deepseek-flash", Cap: 2}},
				Now:   specTestNow,
			}
			// The charge the collection loop made for this candidate.
			budget.Bump("deepseek-flash", specTestNow)
			pending := []specPendingSling{{
				id:    "gt-a",
				c:     specCandidate{Spec: f.specs["gt-a"], Rig: "gastown"},
				seat:  specdispatch.SeatChoice{Agent: "deepseek-flash", Reason: "seat deepseek-flash 2/2"},
				entry: specDispatchEntry{Bead: "gt-a", Rig: "gastown", Agent: "deepseek-flash"},
			}}
			var report specDispatchReport
			specRunPendingSlings(env, pending, &report, &budget)
			if asked != "deepseek-flash" {
				t.Errorf("the recount asked about %q, want the planned seat's agent", asked)
			}
			if gotSling := len(f.slung) == 1; gotSling != tc.wantSling {
				t.Fatalf("sling started = %v, want %v (report %+v)", gotSling, tc.wantSling, report)
			}
			if tc.wantSling {
				if len(report.Dispatched) != 1 {
					t.Errorf("dispatched = %+v, want the sling's line", report.Dispatched)
				}
				if budget.Seats[0].Live != 1 || budget.LiveTotal != 1 {
					t.Errorf("seat live = %d, total = %d, want the charge kept for 1", budget.Seats[0].Live, budget.LiveTotal)
				}
			} else {
				if len(report.Skipped) != 1 || report.Skipped[0].Line != tc.wantLine {
					t.Errorf("skipped = %+v, want only %q", report.Skipped, tc.wantLine)
				}
				if budget.Seats[0].Live != 0 || budget.LiveTotal != 0 {
					t.Errorf("seat live = %d, total = %d, want the seat handed back", budget.Seats[0].Live, budget.LiveTotal)
				}
			}
			if tc.wantErr == "" {
				if len(report.Errors) != 0 {
					t.Errorf("errors = %v, want none", report.Errors)
				}
			} else if len(report.Errors) != 1 || report.Errors[0] != tc.wantErr {
				t.Errorf("errors = %v, want only %q", report.Errors, tc.wantErr)
			}
		})
	}
}

// A dispatch that fails for a reason it cannot clear itself leaves the queue
// under the spec-dispatch-failed label, and the tick says exactly that: the
// bead id, the reason, and the label that holds it out.
func TestSpecDispatchFailureNamesTheExclusion(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.slingErrs["gt-a"] = []error{errors.New("rig gastown is down")}
	r := runSpecDispatchCycle(f.env())
	if len(r.Failed) != 1 {
		t.Fatalf("failed = %+v, want one entry", r.Failed)
	}
	for _, want := range []string{"gt-a", "rig gastown is down", specdispatch.DispatchFailedLabel, "excluded from the queue"} {
		if !strings.Contains(r.Failed[0].Line, want) {
			t.Errorf("failure line %q missing %q", r.Failed[0].Line, want)
		}
	}
	if got := f.labels["gt-a"]; len(got) != 1 || got[0] != specdispatch.DispatchFailedLabel {
		t.Fatalf("labels = %v, want %s once", got, specdispatch.DispatchFailedLabel)
	}
	notes := f.notes["gt-a"]
	if len(notes) != 1 || !strings.Contains(notes[0], specdispatch.DispatchFailedLabel) {
		t.Errorf("bead notes = %v, want one naming the label", notes)
	}

	// The label is what excludes it: the next tick reads the bead, counts it
	// and takes no candidate from it.
	r = runSpecDispatchCycle(f.env())
	if r.Candidates != 0 || r.LabeledFailed != 1 || len(r.Dispatched) != 0 {
		t.Errorf("next tick = %d candidate(s), %d labeled-failed, %d dispatched; want 0, 1, 0", r.Candidates, r.LabeledFailed, len(r.Dispatched))
	}
}

// A sling-stage deferral is the reason a chosen candidate did not go out, and
// the tick line caps its skip list, so a deferral in the tail read as "+N more"
// and neither the bead nor the reason survived in the log. The
// report carries the sling-stage part of Skipped on its own so the daemon can
// log one line per deferral, while Skipped stays exactly as it was, so the tick
// line counts and truncates as before.
func TestSpecDispatchDeferralIsReportedOutsideTheSkipList(t *testing.T) {
	t.Parallel()
	t.Run("a deferred sling is reported beside the unchanged skip", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
		f.slingErrs["gt-a"] = []error{fmt.Errorf("%s gt-a is held (label needs-human): the hold was written after this dispatch read the bead", dispatch.SlingRefusalMarker)}
		r := runSpecDispatchCycle(f.env())
		if len(r.Deferred) != 1 || r.Deferred[0].Bead != "gt-a" || !strings.Contains(r.Deferred[0].Line, "is held") {
			t.Fatalf("deferred = %+v, want gt-a's deferral with its reason", r.Deferred)
		}
		if len(r.Skipped) != 1 || r.Skipped[0].Line != r.Deferred[0].Line {
			t.Errorf("skipped = %+v, want the deferral still listed unchanged so the tick line reads as before", r.Skipped)
		}
	})

	t.Run("a failed sling is not a deferral", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
		// A failure the bead cannot clear itself is logged under failed, and no
		// deferred line repeats it.
		f.slingErrs["gt-a"] = []error{errors.New("rig gastown is down")}
		r := runSpecDispatchCycle(f.env())
		if len(r.Failed) != 1 || len(r.Deferred) != 0 {
			t.Fatalf("failed = %+v deferred = %+v, want one failure and no deferral", r.Failed, r.Deferred)
		}
	})

	t.Run("a dry run reports neither", func(t *testing.T) {
		t.Parallel()
		f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
		f.slingErrs["gt-a"] = []error{fmt.Errorf("%s gt-a is held (label needs-human): the hold was written after this dispatch read the bead", dispatch.SlingRefusalMarker)}
		env := f.env()
		env.DryRun = true
		r := runSpecDispatchCycle(env)
		if len(r.Deferred) != 0 || len(r.Failed) != 0 || len(r.Dispatched) != 1 {
			t.Fatalf("dry run = %+v, want one would-sling and nothing deferred or failed", r)
		}
	})
}

// Clearing the label retries the bead. When the retry fails for another reason,
// the bead carries both notes, and the same reason failing again adds none.
func TestSpecDispatchFailureNoteFollowsTheReason(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	retry := func(reason string) {
		s := f.specs["gt-a"]
		s.Labels = nil
		f.specs["gt-a"] = s
		f.slingErrs["gt-a"] = []error{errors.New(reason)}
		if r := runSpecDispatchCycle(f.env()); len(r.Failed) != 1 {
			t.Fatalf("%s: failed = %+v, want one entry", reason, r.Failed)
		}
	}
	retry("rig gastown is down")
	retry("rig gastown is down")
	retry("no polecat slot")

	notes := f.notes["gt-a"]
	if len(notes) != 2 || !strings.Contains(notes[0], "rig gastown is down") || !strings.Contains(notes[1], "no polecat slot") {
		t.Errorf("bead notes = %q, want one per distinct reason, in order", notes)
	}
}

// A bead that already carries the note an earlier dispatcher wrote keeps it as
// the one note for that reason, and a retry that fails differently adds one.
func TestSpecDispatchFailureNoteOnABeadWithTheOldNote(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	old := fmt.Sprintf("%sgt-a: dispatch failed, left unassigned: rig gastown is down; excluded from the queue until label %s is cleared", specDispatchNotePrefix, specdispatch.DispatchFailedLabel)
	f.notes["gt-a"] = []string{old}
	retry := func(reason string) {
		s := f.specs["gt-a"]
		s.Labels = nil
		f.specs["gt-a"] = s
		f.slingErrs["gt-a"] = []error{errors.New(reason)}
		if r := runSpecDispatchCycle(f.env()); len(r.Failed) != 1 {
			t.Fatalf("%s: failed = %+v, want one entry", reason, r.Failed)
		}
	}
	retry("rig gastown is down")
	if notes := f.notes["gt-a"]; len(notes) != 1 || notes[0] != old {
		t.Fatalf("notes after the same reason = %q, want only the old note", notes)
	}
	retry("no polecat slot")
	if notes := f.notes["gt-a"]; len(notes) != 2 || notes[0] != old || !strings.Contains(notes[1], "no polecat slot") {
		t.Errorf("notes after a new reason = %q, want the old note then one for the new reason", notes)
	}
}

// assertFailedLineCarriesBoth checks the failed line and bead note each carry every want.
func assertFailedLineCarriesBoth(t *testing.T, f *fakeSpecTown, r specDispatchReport, wants ...string) {
	t.Helper()
	if len(r.Failed) != 1 || len(f.notes["gt-a"]) != 1 {
		t.Fatalf("failed = %+v, notes = %q, want one entry and its note", r.Failed, f.notes["gt-a"])
	}
	for _, got := range []string{r.Failed[0].Line, f.notes["gt-a"][0]} {
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Errorf("line = %q, want it to contain %q", got, want)
			}
		}
	}
}

// A spawn failure's error is several lines, git's progress line first and the
// error it died of last; the dispatch-failed line and the bead's spec-dispatch
// note must carry both.
func TestDispatchFailedLineKeepsLastErrorLine(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.slingErrs["gt-a"] = []error{errors.New("failed to spawn polecat: creating worktree: git worktree: Preparing worktree (new branch 'x')\nfatal: a lock is held")}
	assertFailedLineCarriesBoth(t, f, runSpecDispatchCycle(f.env()), "Preparing worktree", "fatal: a lock is held")
}

// The contention-failure line carries the first line and tail too: the bead's
// contention schedule is spent, so its loss fails rather than defers.
func TestDispatchFailedLineContentionKeepsLastErrorLine(t *testing.T) {
	t.Parallel()
	spec := cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z")
	spec.Metadata = contentionMetadata(specTestNow.Add(-11*time.Minute), 1, specTestNow.Add(-time.Minute))
	f := newFakeSpecTown(spec)
	f.slingErrs["gt-a"] = slices.Repeat([]error{errors.New("formula failed: bd mol bond: Error 1213 (40001): serialization failure\nretrying\nfatal: deadlock found")}, specdispatch.RetryAttempts)
	assertFailedLineCarriesBoth(t, f, runSpecDispatchCycle(f.env()), "serialization failure", "fatal: deadlock found")
}

// The stuck-assignee-lock failure line carries the first line and tail too: two
// recorded timeouts make this third one reach the bound.
func TestDispatchFailedLineAssigneeLockKeepsLastErrorLine(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(withLockTimeouts(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"), 2))
	f.seats = []specdispatch.Seat{{Agent: "sbx-flash", Cap: 1}}
	f.slingErrs["gt-a"] = []error{fmt.Errorf("serializing hook write for gastown/polecats/sbx-flash-1: %w\nerror: lock wait timeout", ErrAssigneeLockTimeout)}
	assertFailedLineCarriesBoth(t, f, runSpecDispatchCycle(f.env()), "serializing hook write", "error: lock wait timeout")
}

// failureSummary keeps a multi-line error's reason on its first line: git
// prints a progress line first and the reason ("fatal:" or "error:") after it,
// and a trailing "hint:" never replaces the reason.
func TestFailureSummary(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, text, want string }{
		{"one line is returned alone", "boom", "boom"},
		{"blank lines only give nothing", "   \n\t\n  ", ""},
		{"three lines and a trailing blank keep the first and last", "  first  \n  second  \n  third  \n\n", "first | third"},
		{"an error line outranks a hint after it", "Preparing worktree (new branch 'x')\nerror: failed to lock\nhint: see 'git help'", "Preparing worktree (new branch 'x') | error: failed to lock"},
		{"a fatal line outranks an error line after it", "Preparing worktree (new branch 'x')\nfatal: dead\nerror: also dead", "Preparing worktree (new branch 'x') | fatal: dead"},
		{"only hints after the first leave it alone", "Preparing worktree (new branch 'x')\nhint: try again\nhint: run git gc", "Preparing worktree (new branch 'x')"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := failureSummary(errors.New(tt.text)); got != tt.want {
				t.Errorf("failureSummary(%q) = %q, want %q", tt.text, got, tt.want)
			}
		})
	}
}

func TestSpecDispatchDryRunTouchesNothing(t *testing.T) {
	t.Parallel()
	bad := cleanSpec("gt-bad", 1, "2026-09-29T10:00:00Z")
	bad.Type = "epic" // not a work bead, so not a candidate
	good := cleanSpec("gt-good", 1, "2026-09-29T11:00:00Z")
	f := newFakeSpecTown(good)
	f.specs["gt-bad"] = bad // not eligible; exercised via the Show path below
	env := f.env()
	env.DryRun = true
	r := runSpecDispatchCycle(env)
	if len(f.slung) != 0 || len(f.notes) != 0 || len(f.labels) != 0 {
		t.Fatalf("dry run had side effects: slung %v notes %v labels %v", f.slung, f.notes, f.labels)
	}
	if len(r.Dispatched) != 1 || !strings.Contains(r.Dispatched[0].Line, "would sling") {
		t.Fatalf("dry run report = %+v", r)
	}
}

// TestSpecDispatchHoldsAtTheTownTotal is the town cap on top of the seats'
// own: the pool seat has room and the other seat is full, and the
// town's total is what holds the bead — the state two agents each inside their
// own cap produced, 5 live polecats where 3 was wanted. The picture the tick
// reports names the total, so the operator reads the cap that held it.
func TestSpecDispatchHoldsAtTheTownTotal(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.maxTotal = 3
	f.roster = specRoster{Live: map[string]int{"deepseek-flash": 1, "claude-sonnet": 2}}
	r := runSpecDispatchCycle(f.env())
	if len(f.slung) != 0 {
		t.Fatalf("slung %v, want none: the town is at its total", f.slung)
	}
	if len(r.Skipped) != 1 || r.Skipped[0].Line != "gt-a: no seat: over the town total: 3/3 live polecats across every seat" {
		t.Fatalf("skipped = %+v, want the town total named", r.Skipped)
	}
	if r.Roster != "deepseek-flash 1/2, claude-sonnet 2/2, total 3/3" {
		t.Errorf("roster = %q, want the total in the picture", r.Roster)
	}

	// One polecat leaves, and the seat that has room spends it: the total is
	// the only thing that was holding the bead.
	f.roster = specRoster{Live: map[string]int{"deepseek-flash": 1, "claude-sonnet": 1}}
	r = runSpecDispatchCycle(f.env())
	if len(f.slung) != 1 || len(r.Skipped) != 0 {
		t.Fatalf("slung %v skipped %+v, want the dispatch a town under its total takes", f.slung, r.Skipped)
	}
}

// TestSpecDispatchNamesEveryHeldSeatAboveTheCap is gt-5y87fp: a roster of nine
// seats against a cap of eight names every seat inside the count, from the same
// seat read the count used, so the list has one entry per seat counted and the
// reading can be attributed rather than guessed at.
func TestSpecDispatchNamesEveryHeldSeatAboveTheCap(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.seats = []specdispatch.Seat{{Agent: "deepseek-flash", Cap: 8}}
	session := func(name string) poolSession {
		return poolSession{name: "gt-" + name, agent: "deepseek-flash", rig: "gastown", polecat: name}
	}
	f.roster = specRosterFrom([]poolSession{
		session("alpha"), session("bravo"), session("charlie"),
		session("delta"), session("echo"), session("foxtrot"),
		{name: "landing/gastown/golf", agent: "deepseek-flash", rig: "gastown", polecat: "golf", landing: true},
		{name: "dead/gastown/hotel", agent: "deepseek-flash", rig: "gastown", polecat: "hotel", deadHooked: true},
		{name: "pool-claim/c1", agent: "deepseek-flash", claim: true},
	}, nil)

	r := runSpecDispatchCycle(f.env())
	want := "deepseek-flash 9/8 (8 live + 1 with no session) (held: gastown/alpha:session, gastown/bravo:session, " +
		"gastown/charlie:session, gastown/delta:session, gastown/echo:session, gastown/foxtrot:session, " +
		"gastown/golf:landing, gastown/hotel:with no session, pool-claim/c1:claim)"
	if r.Roster != want {
		t.Fatalf("roster = %q, want %q", r.Roster, want)
	}
	held := r.Roster[strings.Index(r.Roster, "held: ")+len("held: "):]
	if got := len(strings.Split(strings.TrimSuffix(held, ")"), ", ")); got != 9 {
		t.Errorf("the tick line names %d seats, its count is 9", got)
	}
}

// deadClassedSessions is the tally the class split is read from: three
// dead-hooked seats on agent "a", two idle-submitted and one
// idle-recovery-needed.
func deadClassedSessions() []poolSession {
	return []poolSession{
		{name: "dead/gastown/a", agent: "a", deadHooked: true, deadClass: "idle-submitted"},
		{name: "dead/gastown/b", agent: "a", deadHooked: true, deadClass: "idle-submitted"},
		{name: "dead/gastown/c", agent: "a", deadHooked: true, deadClass: "idle-recovery-needed"},
	}
}

// TestSpecRosterCarriesDeadHookedClasses pins the split the roster carries per
// agent beside its dead-hooked count. A dead-hooked seat whose read
// named no class counts under "": the agent carries no split, since a blank
// class name is not one the tick line can print.
func TestSpecRosterCarriesDeadHookedClasses(t *testing.T) {
	t.Parallel()
	r := specRosterFrom(deadClassedSessions(), nil)
	want := map[string]map[string]int{"a": {"idle-submitted": 2, "idle-recovery-needed": 1}}
	if !reflect.DeepEqual(r.DeadHookedClasses, want) {
		t.Fatalf("DeadHookedClasses = %v, want %v", r.DeadHookedClasses, want)
	}
	if got := r.DeadHooked["a"]; got != 3 {
		t.Fatalf("DeadHooked = %d, want 3: the split is carried beside the count, never instead of it", got)
	}
	unclassed := append(deadClassedSessions(), poolSession{name: "dead/gastown/d", agent: "a", deadHooked: true})
	if r := specRosterFrom(unclassed, nil); r.DeadHookedClasses != nil || r.DeadHooked["a"] != 4 {
		t.Fatalf("an unclassed seat carried a split %v for %d dead-hooked seats, want none for 4",
			r.DeadHookedClasses, r.DeadHooked["a"])
	}
}

// TestSpecTickLineNamesTheDeadHookedClasses is the tick line's half: the split
// the roster carries reaches the picture the tick reports, so a seat whose
// sessions died reads why it holds its number.
func TestSpecTickLineNamesTheDeadHookedClasses(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown()
	f.seats = []specdispatch.Seat{{Agent: "a", Cap: 4}}
	f.roster = specRosterFrom(deadClassedSessions(), nil)

	r := runSpecDispatchCycle(f.env())
	if want := "a 3/4 (0 live + 3 with no session (2 idle-submitted, 1 idle-recovery-needed))"; r.Roster != want {
		t.Fatalf("roster = %q, want %q", r.Roster, want)
	}
}

// specSeatTown is town settings whose pool holds seats. Each seat's agent is
// defined in agents, so the loader's known-agent check (the one a tick reads
// through) passes without a settings file on disk.
func specSeatTown(seats map[string]config.SeatConfig) *config.TownSettings {
	ts := config.NewTownSettings()
	ts.Agents = map[string]*config.RuntimeConfig{}
	for agent := range seats {
		ts.Agents[agent] = &config.RuntimeConfig{Command: "claude"}
	}
	ts.PolecatPool = &config.PolecatPool{Seats: seats}
	return ts
}

// The town's total reaches the tick's budget from polecat_pool.max_total.
// An absent key and a written 0 are the same town — one with no
// total cap — which is why every reader tests the value above zero.
func TestSpecBudgetCarriesTheTownTotal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		maxTotal *int
		want     int
	}{
		{"absent", nil, 0},
		{"0", intPtr(0), 0},
		{"4", intPtr(4), 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ts := specSeatTown(map[string]config.SeatConfig{"deepseek-flash": {Cap: 3}})
			ts.PolecatPool.MaxTotal = tc.maxTotal
			b, err := specBudgetFor("", ts, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if b.MaxTotal != tc.want {
				t.Errorf("budget MaxTotal = %d, want %d", b.MaxTotal, tc.want)
			}
		})
	}
}

// The tick's budget is one seat per entry of the seat map at its own cap, in
// the loader's order, with the pool's spawn gap. A cap of 0 is a closed seat:
// it is listed at 0 and takes nothing, where the retired max_seats read 0 as a
// default of 2.
func TestSpecBudgetForSeats(t *testing.T) {
	t.Parallel()
	ts := specSeatTown(map[string]config.SeatConfig{"deepseek-flash": {Cap: 3}})
	ts.PolecatPool.MinSpawnGap = "4m"

	b, err := specBudgetFor("", ts, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Picture(); got != "deepseek-flash 0/3" || b.MinSpawnGap != 4*time.Minute {
		t.Fatalf("one seat = %q gap %v", got, b.MinSpawnGap)
	}

	ts = specSeatTown(map[string]config.SeatConfig{"deepseek-flash": {Cap: 3}, "claude-sonnet": {Cap: 1}, "claude-haiku": {Cap: 0}})
	b, err = specBudgetFor("", ts, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Picture(); got != "claude-haiku 0/0, claude-sonnet 0/1, deepseek-flash 0/3" {
		t.Fatalf("three seats = %q, want every seat by name with its own cap", got)
	}
	if b.Seats[0].FreeAt(b.Now) {
		t.Errorf("a seat with a cap of 0 takes a spawn: %+v", b.Seats[0])
	}
}

// A pool with no seat has none for the dispatcher to fill: the pool's own
// admission point says the same (choosePoolAgent). A seat map the loader
// rejects stops the tick's budget rather than running on part of the list.
func TestSpecBudgetWithoutAPoolSeat(t *testing.T) {
	t.Parallel()
	ts := config.NewTownSettings()
	for name, pool := range map[string]*config.PolecatPool{
		"nil pool":       nil,
		"empty pool":     {},
		"max_total only": {MaxTotal: intPtr(3)},
	} {
		ts.PolecatPool = pool
		b, err := specBudgetFor("", ts, time.Now())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := b.Picture(); got != "no seats" {
			t.Errorf("%s = %q, want no seats", name, got)
		}
	}

	if b, err := specBudgetFor("", nil, time.Now()); err != nil || b.Picture() != "no seats" {
		t.Errorf("nil settings = %q, %v, want no seats", b.Picture(), err)
	}

	ts.PolecatPool = &config.PolecatPool{Seats: map[string]config.SeatConfig{"no-such-agent": {Cap: 1}}}
	if _, err := specBudgetFor("", ts, time.Now()); err == nil || !strings.Contains(err.Error(), "polecat_pool.seats.no-such-agent") {
		t.Errorf("an unknown agent = %v, want the loader's message naming the seat", err)
	}
}

func intPtr(n int) *int { return &n }

func TestSpecRosterCountsByAgent(t *testing.T) {
	t.Parallel()
	ts := config.NewTownSettings()
	ts.PolecatPool = seatPool("deepseek-flash", 3)
	now := time.Now()
	r := specRosterFrom([]poolSession{
		{name: "a", agent: "claude-sonnet", created: now.Add(-time.Hour)},
		{name: "b", agent: "deepseek-flash", created: now.Add(-2 * time.Hour)},
		{name: "c", agent: "", created: now.Add(-time.Minute)}, // the pool's only seat
		{name: "pool-claim/x", agent: "deepseek-flash", created: now.Add(-30 * time.Second)},
	}, ts)
	if r.Live["claude-sonnet"] != 1 || r.Live["deepseek-flash"] != 3 || !r.Newest.Equal(now.Add(-30*time.Second)) {
		t.Fatalf("roster = %+v", r)
	}
}

// TestSpecRosterCountsDeadHookedSeats pins gt-tldj4's roster half: a seat whose
// session is gone while its bead is still hooked counts in Live and is broken
// out in DeadHooked, so the tick line can say why a seat reads full with fewer
// live sessions. Its zero spawn time must not arm the stagger.
func TestSpecRosterCountsDeadHookedSeats(t *testing.T) {
	t.Parallel()
	ts := config.NewTownSettings()
	ts.PolecatPool = seatPool("deepseek-flash", 3)
	now := time.Now()
	r := specRosterFrom([]poolSession{
		{name: "gt-live", agent: "deepseek-flash", created: now.Add(-time.Hour)},
		{name: "dead/gastown/ember", agent: "deepseek-flash", deadHooked: true},
	}, ts)
	if r.Live["deepseek-flash"] != 2 {
		t.Fatalf("a dead-hooked seat counts toward the cap: %+v", r)
	}
	if r.DeadHooked["deepseek-flash"] != 1 {
		t.Fatalf("the dead-hooked seat must be broken out: %+v", r)
	}
	if !r.Newest.Equal(now.Add(-time.Hour)) {
		t.Fatalf("a dead seat has no spawn time and must not arm the stagger: Newest = %v", r.Newest)
	}
}

// TestSpecRosterCarriesTheNamesOfItsLiveSeats pins that a live seat is named
// rig/polecat, so a running sling can be matched to it. A dead-hooked
// seat has no live session and is not named.
func TestSpecRosterCarriesTheNamesOfItsLiveSeats(t *testing.T) {
	t.Parallel()
	r := specRosterFrom([]poolSession{
		{name: "gt-ember", agent: "deepseek-flash", rig: "gastown", polecat: "ember"},
		{name: "gt-jade", agent: "deepseek-flash", rig: "gastown", polecat: "jade"},
		{name: "dead/gastown/mariner", agent: "deepseek-flash", rig: "gastown", polecat: "mariner", deadHooked: true},
	}, nil)
	if want := map[string]bool{"gastown/ember": true, "gastown/jade": true}; !reflect.DeepEqual(r.LiveSeatNames, want) {
		t.Fatalf("LiveSeatNames = %v, want %v", r.LiveSeatNames, want)
	}
}

// TestSpecRosterLiveSeatNamesLeaveOutParkedStaleSeats pins that a released parked
// seat, which is not in Live, is not named live either.
func TestSpecRosterLiveSeatNamesLeaveOutParkedStaleSeats(t *testing.T) {
	t.Parallel()
	r := specRosterFrom([]poolSession{
		{name: "gt-ember", agent: "deepseek-flash", rig: "gastown", polecat: "ember"},
		{name: "dead/gastown/mariner", agent: "deepseek-flash", rig: "gastown", polecat: "mariner", parkedStale: true},
	}, nil)
	if want := map[string]bool{"gastown/ember": true}; !reflect.DeepEqual(r.LiveSeatNames, want) {
		t.Fatalf("LiveSeatNames = %v, want %v", r.LiveSeatNames, want)
	}
}

// TestSpecRosterLiveSeatNamesLeaveOutLandingSeats pins that a seat mid-landing is
// not named live: its polecat has run gt done, so a sling for its bead is not
// that seat.
func TestSpecRosterLiveSeatNamesLeaveOutLandingSeats(t *testing.T) {
	t.Parallel()
	r := specRosterFrom([]poolSession{
		{name: "gt-ember", agent: "deepseek-flash", rig: "gastown", polecat: "ember"},
		{name: "landing/gastown/jade", agent: "deepseek-flash", rig: "gastown", polecat: "jade", landing: true},
	}, nil)
	if want := map[string]bool{"gastown/ember": true}; !reflect.DeepEqual(r.LiveSeatNames, want) {
		t.Fatalf("LiveSeatNames = %v, want %v", r.LiveSeatNames, want)
	}
}

func TestSpecLintCommandExitCodes(t *testing.T) {
	t.Parallel()
	tmpl := filepath.Join(t.TempDir(), "spec-template.md")
	if err := os.WriteFile(tmpl, []byte("--description=\"## Goal\n## Constraints\n## Out of scope\n## Gate\n## Size\n\""), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, json, want string
		code             int
	}{
		// A task with no spec label lints clean: shape is the whole gate.
		{"clean", `[{"id":"gt-ok","issue_type":"task","status":"open","description":"` + jsonEscape(specTestDescription) + `","acceptance_criteria":"- [ ] a"}]`, "gt-ok: spec lint ok", 0},
		{"refused", `[{"id":"gt-no","issue_type":"bug","status":"open","description":"## Goal\nx"}]`, "gt-no: spec lint refused: ## Constraints: section missing", 1},
		{"planning", `[{"id":"gt-pl","issue_type":"task","status":"open","labels":["needs-planning"],"description":"` + jsonEscape(specTestDescription) + `","acceptance_criteria":"- [ ] a"}]`, "gt-pl: spec needs planning: label needs-planning", 2},
		{"not a work bead", `[{"id":"gt-epic","issue_type":"epic","status":"open","description":"` + jsonEscape(specTestDescription) + `","acceptance_criteria":"- [ ] a"}]`, "gt-epic: spec lint refused: not a work bead: type epic", 1},
		{"unreadable bead", "", "gt-gone: spec lint refused: bead: bead gt-gone not found: issue not found", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			beadID := strings.SplitN(tc.want, ":", 2)[0]
			var spec specdispatch.Spec
			var showErr error
			if tc.json == "" {
				// A bead bd says does not exist: carry the sentinel.
				showErr = fmt.Errorf("bead %s not found: %w", beadID, beads.ErrNotFound)
			} else {
				var issues []beads.Issue
				if err := json.Unmarshal([]byte(tc.json), &issues); err != nil {
					t.Fatal(err)
				}
				spec = specFromIssue(&issues[0])
			}
			var out, errOut bytes.Buffer
			err := specLint(&out, &errOut, beadID, spec, showErr, tmpl, nil, false)
			code, _ := IsSilentExit(err)
			if err != nil && code == 0 {
				t.Fatalf("unexpected error %v", err)
			}
			if code != tc.code {
				t.Errorf("exit code = %d, want %d", code, tc.code)
			}
			if got := strings.TrimSpace(out.String()); got != tc.want {
				t.Errorf("output = %q, want %q", got, tc.want)
			}
			// A non-zero exit carries the skeleton on stderr; a clean bead
			// prints nothing extra.
			stderr := errOut.String()
			if code == 0 {
				if stderr != "" {
					t.Errorf("clean bead wrote to stderr: %q", stderr)
				}
				return
			}
			for _, want := range append([]string{"Acceptance"}, specdispatch.DefaultSections...) {
				if !strings.Contains(stderr, "## "+want+"\n") {
					t.Errorf("stderr is missing section %q:\n%s", want, stderr)
				}
			}
			if !strings.Contains(stderr, "run gt spec lint "+beadID+" again.") {
				t.Errorf("stderr is missing the re-lint command:\n%s", stderr)
			}
		})
	}
}

// TestSpecLintBeadReadFailure pins that only bd saying the bead does not exist
// refuses a bead read: any other failed read is the lint failing — "failed",
// exit 1, no skeleton — because it never learned what the bead says.
func TestSpecLintBeadReadFailure(t *testing.T) {
	t.Parallel()
	tmpl := specHintTemplate(t)
	cases := []struct {
		name     string
		readErr  error
		wantLine string
		wantSk   bool
	}{
		{"store did not answer", fmt.Errorf("show gt-gone: %w", beads.ErrStoreUnavailable), "gt-gone: spec lint failed: bead: bead gt-gone could not be read: show gt-gone: the database behind bd did not answer", false},
		{"bd said not found", fmt.Errorf("show gt-gone: %w", beads.ErrNotFound), "gt-gone: spec lint refused: bead: bead gt-gone not found: show gt-gone: issue not found", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec, showErr := showSpecWith(nil, "gt-gone", func(string) (*beads.Issue, error) { return nil, tc.readErr })
			if showErr == nil {
				t.Fatal("showSpecWith returned no error for a failed read")
			}
			var out, errOut bytes.Buffer
			err := specLint(&out, &errOut, "gt-gone", spec, showErr, tmpl, nil, false)
			if code, _ := IsSilentExit(err); code != 1 {
				t.Fatalf("exit code = %d, want 1 (%v)", code, err)
			}
			if got := strings.TrimSpace(out.String()); got != tc.wantLine {
				t.Errorf("output = %q, want %q", got, tc.wantLine)
			}
			if got := strings.Contains(errOut.String(), "## Goal"); got != tc.wantSk {
				t.Errorf("skeleton printed = %v, want %v (stderr: %q)", got, tc.wantSk, errOut.String())
			}
		})
	}
}

// gt spec lint --json prints {id, ok, needs_planning, refusals[]} so a shell
// caller can act on every refusal, with the exit codes unchanged.
func TestSpecLintJSONReport(t *testing.T) {
	t.Parallel()
	tmpl := filepath.Join(t.TempDir(), "spec-template.md")
	if err := os.WriteFile(tmpl, []byte("--description=\"## Goal\n## Constraints\n## Out of scope\n## Gate\n## Size\n\""), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name         string
		json         string
		wantOK       bool
		wantPlanning bool
		wantFields   string
		wantExit     int
	}{
		{
			name:       "clean",
			json:       `[{"id":"gt-ok","issue_type":"task","status":"open","description":"` + jsonEscape(specTestDescription) + `","acceptance_criteria":"- [ ] a"}]`,
			wantOK:     true,
			wantFields: "",
			wantExit:   0,
		},
		{
			name:       "refused lists every failure",
			json:       `[{"id":"gt-nope","issue_type":"task","status":"open","description":"## Goal\nx"}]`,
			wantOK:     false,
			wantFields: "## Constraints|## Out of scope|## Gate|## Size|acceptance",
			wantExit:   1,
		},
		{
			name:         "planning",
			json:         `[{"id":"gt-pl","issue_type":"task","status":"open","labels":["needs-planning"],"description":"` + jsonEscape(specTestDescription) + `","acceptance_criteria":"- [ ] a"}]`,
			wantOK:       false,
			wantPlanning: true,
			wantFields:   "",
			wantExit:     2,
		},
		{
			name:       "not a work bead",
			json:       `[{"id":"gt-epic","issue_type":"epic","status":"open","description":"` + jsonEscape(specTestDescription) + `","acceptance_criteria":"- [ ] a"}]`,
			wantOK:     false,
			wantFields: "not a work bead",
			wantExit:   1,
		},
		{
			// A live wisp (bd show gt-wisp-pbug9, 2026-10-02): type molecule,
			// ephemeral true, a clean-looking description. Must still refuse.
			name:       "wisp",
			json:       `[{"id":"gt-wisp-x","issue_type":"molecule","ephemeral":true,"status":"open","description":"` + jsonEscape(specTestDescription) + `","acceptance_criteria":"- [ ] a"}]`,
			wantOK:     false,
			wantFields: "not a work bead",
			wantExit:   1,
		},
		{
			name:       "unreadable bead",
			json:       "",
			wantOK:     false,
			wantFields: "bead",
			wantExit:   1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			beadID := "gt-gone"
			spec := specdispatch.Spec{}
			var showErr error
			if tc.json != "" {
				var issues []beads.Issue
				if err := json.Unmarshal([]byte(tc.json), &issues); err != nil {
					t.Fatal(err)
				}
				beadID, spec = issues[0].ID, specFromIssue(&issues[0])
			} else {
				// A bead bd says does not exist: carry the sentinel.
				showErr = fmt.Errorf("bead %s not found: %w", beadID, beads.ErrNotFound)
			}
			var out, errOut bytes.Buffer
			err := specLint(&out, &errOut, beadID, spec, showErr, tmpl, nil, true)
			code, _ := IsSilentExit(err)
			if code != tc.wantExit {
				t.Fatalf("exit code = %d, want %d (%v)", code, tc.wantExit, err)
			}
			if errOut.Len() != 0 {
				t.Errorf("--json wrote the skeleton to stderr: %q", errOut.String())
			}
			var got specLintReport
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("output is not JSON: %v\n%s", err, out.String())
			}
			if got.ID != beadID || got.OK != tc.wantOK || got.NeedsPlanning != tc.wantPlanning {
				t.Errorf("report = %+v, want id %s ok %v planning %v", got, beadID, tc.wantOK, tc.wantPlanning)
			}
			var fields []string
			for _, r := range got.Refusals {
				if r.Reason == "" {
					t.Errorf("refusal %+v has no reason", r)
				}
				fields = append(fields, r.Field)
			}
			if strings.Join(fields, "|") != tc.wantFields {
				t.Errorf("refusal fields = %q, want %q", strings.Join(fields, "|"), tc.wantFields)
			}
			if got.Refusals == nil {
				t.Error("refusals must serialize as [], not null")
			}
		})
	}
}

// specHintFake is a specHintSource that records every query and answers with
// hits or err, so no hm process starts.
type specHintFake struct {
	hits  []hmhints.Hit
	err   error
	calls []string
}

func (f *specHintFake) source(_ context.Context, text string, limit int) ([]hmhints.Hit, error) {
	f.calls = append(f.calls, fmt.Sprintf("%q limit %d", text, limit))
	return f.hits, f.err
}

// specHintTemplate is the minimal spec template the hint tests load.
func specHintTemplate(t *testing.T) string {
	t.Helper()
	tmpl := filepath.Join(t.TempDir(), "spec-template.md")
	if err := os.WriteFile(tmpl, []byte("--description=\"## Goal\n## Constraints\n## Out of scope\n## Gate\n## Size\n\""), 0o644); err != nil {
		t.Fatal(err)
	}
	return tmpl
}

// threeHintHits is a hint source's answer: three prior records in rank order.
var threeHintHits = []hmhints.Hit{
	{Rank: 1, Kind: "doc", ID: "doc-a", Title: "first"},
	{Rank: 2, Kind: "bead", ID: "gt-b", Title: "second"},
	{Rank: 3, Kind: "bead", ID: "gt-c", Title: "third"},
}

// A bead whose text mentions a timeout gets up to three prior records on
// stderr, and the verdict line and exit code are exactly what they are without
// the hint.
func TestSpecLintHintsDoNotChangeTheVerdict(t *testing.T) {
	t.Parallel()
	tmpl := specHintTemplate(t)
	rows := []struct {
		name string
		spec specdispatch.Spec
		code int
	}{
		{"clean", cleanSpec("gt-ok", 2, "2026-01-01"), 0},
		{"refused", func() specdispatch.Spec {
			s := cleanSpec("gt-no", 2, "2026-01-01")
			s.Description = "## Goal\nx"
			return s
		}(), 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			slow := row.spec
			slow.Title += ": a test timed out at 600s"
			fake := &specHintFake{hits: threeHintHits}
			var withOut, withErr bytes.Buffer
			err := specLint(&withOut, &withErr, slow.ID, slow, nil, tmpl, fake.source, false)
			code, _ := IsSilentExit(err)
			if code != row.code {
				t.Fatalf("exit code with hints = %d, want %d", code, row.code)
			}
			var plainOut, plainErr bytes.Buffer
			err = specLint(&plainOut, &plainErr, slow.ID, slow, nil, tmpl, nil, false)
			plainCode, _ := IsSilentExit(err)
			if plainCode != code || plainOut.String() != withOut.String() {
				t.Fatalf("a hint changed the verdict: with %q/%d, without %q/%d",
					withOut.String(), code, plainOut.String(), plainCode)
			}
			want := "hint: this bead mentions slow or timed-out tests; prior records:\n" +
				"hint: hm #1 doc doc-a: first\n" +
				"hint: hm #2 bead gt-b: second\n" +
				"hint: hm #3 bead gt-c: third\n"
			if !strings.HasPrefix(withErr.String(), want) {
				t.Errorf("stderr = %q, want it to start with %q", withErr.String(), want)
			}
			if len(fake.calls) != 1 {
				t.Fatalf("source called %d times, want 1", len(fake.calls))
			}
			// The query is the title plus the slow-test words, three hits.
			if !strings.Contains(fake.calls[0], slow.Title+" slow tests timeout") {
				t.Errorf("query = %q, want the title plus %q", fake.calls[0], "slow tests timeout")
			}
			if !strings.Contains(fake.calls[0], "limit 3") {
				t.Errorf("query = %q, want limit 3", fake.calls[0])
			}
		})
	}
}

// A bead whose text does not mention a slow or timed-out test never asks the
// hint source.
func TestSpecLintHintsOnlyForSlowText(t *testing.T) {
	t.Parallel()
	tmpl := specHintTemplate(t)
	fake := &specHintFake{hits: threeHintHits}
	var out, errOut bytes.Buffer
	err := specLint(&out, &errOut, "gt-ok", cleanSpec("gt-ok", 2, "2026-01-01"), nil, tmpl, fake.source, false)
	if code, _ := IsSilentExit(err); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("a bead with no slow-test words asked the source %d times: %q", len(fake.calls), fake.calls)
	}
	if errOut.Len() != 0 {
		t.Errorf("stderr = %q, want empty", errOut.String())
	}
}

// A hint source that fails (unavailable, timed out, bad output) prints nothing
// and leaves the verdict and exit code alone.
func TestSpecLintHintSourceFailureIsSilent(t *testing.T) {
	t.Parallel()
	tmpl := specHintTemplate(t)
	rows := []struct {
		name string
		err  error
	}{
		{"error", errors.New("hm query: exit status 1")},
		{"unavailable", fmt.Errorf("wrapped: %w", hmhints.ErrUnavailable)},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			slow := cleanSpec("gt-ok", 2, "2026-01-01")
			slow.Title = "slow test timed out"
			// Hits with an error are a source contract violation; they must
			// still print nothing.
			fake := &specHintFake{hits: threeHintHits, err: row.err}
			var out, errOut bytes.Buffer
			err := specLint(&out, &errOut, slow.ID, slow, nil, tmpl, fake.source, false)
			if code, _ := IsSilentExit(err); code != 0 {
				t.Fatalf("exit code = %d, want 0", code)
			}
			if got := strings.TrimSpace(out.String()); got != "gt-ok: spec lint ok" {
				t.Errorf("verdict = %q, want unchanged", got)
			}
			if errOut.Len() != 0 {
				t.Errorf("a failed hint wrote to stderr: %q", errOut.String())
			}
			if len(fake.calls) != 1 {
				t.Errorf("source called %d times, want 1", len(fake.calls))
			}
		})
	}
}

// A source that answers with no hits prints nothing, not even the heading.
func TestSpecLintEmptyHintsPrintNothing(t *testing.T) {
	t.Parallel()
	tmpl := specHintTemplate(t)
	slow := cleanSpec("gt-ok", 2, "2026-01-01")
	slow.Title = "slow test timed out"
	fake := &specHintFake{}
	var out, errOut bytes.Buffer
	if err := specLint(&out, &errOut, slow.ID, slow, nil, tmpl, fake.source, false); err != nil {
		t.Fatalf("specLint: %v", err)
	}
	if errOut.Len() != 0 {
		t.Errorf("an empty hint wrote to stderr: %q", errOut.String())
	}
}

// --json carries the hints in the report and prints none of them to stderr; a
// source with no hits leaves the array out.
func TestSpecLintJSONCarriesHints(t *testing.T) {
	t.Parallel()
	tmpl := specHintTemplate(t)
	t.Run("hits", func(t *testing.T) {
		slow := cleanSpec("gt-ok", 2, "2026-01-01")
		slow.Title = "slow test timed out"
		fake := &specHintFake{hits: threeHintHits}
		var out, errOut bytes.Buffer
		err := specLint(&out, &errOut, slow.ID, slow, nil, tmpl, fake.source, true)
		if code, _ := IsSilentExit(err); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if errOut.Len() != 0 {
			t.Errorf("--json wrote hints to stderr: %q", errOut.String())
		}
		var got specLintReport
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("output is not JSON: %v\n%s", err, out.String())
		}
		if !reflect.DeepEqual(got.Hints, threeHintHits) {
			t.Errorf("hints = %+v, want %+v", got.Hints, threeHintHits)
		}
	})
	t.Run("no hits omits the array", func(t *testing.T) {
		slow := cleanSpec("gt-ok", 2, "2026-01-01")
		slow.Title = "slow test timed out"
		fake := &specHintFake{}
		var out, errOut bytes.Buffer
		err := specLint(&out, &errOut, slow.ID, slow, nil, tmpl, fake.source, true)
		if code, _ := IsSilentExit(err); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if strings.Contains(out.String(), `"hints"`) {
			t.Errorf("a source with no hits still wrote a hints array: %s", out.String())
		}
	})
}

// hmHintSource is the production specHintSource. Its runner is the seam
// hmhints.Query already takes, so these tests drive the real wrapper with a
// fake and no hm process starts.

// The wrapper hands the query a context bound by specHintTimeout, so a hung hm
// delays the lint by at most that long.
func TestSpecHintSourceBoundsTheQuery(t *testing.T) {
	t.Parallel()
	var bounded bool
	var remaining time.Duration
	run := func(ctx context.Context, _ []string) ([]byte, error) {
		deadline, ok := ctx.Deadline()
		bounded = ok
		if ok {
			remaining = time.Until(deadline)
		}
		return []byte(`[]`), nil
	}
	if _, err := hmHintSource(run)(context.Background(), "slow tests", 3); err != nil {
		t.Fatalf("hmHintSource: %v", err)
	}
	if !bounded {
		t.Fatal("hmhints.Query ran without a deadline; the wrapper did not bound the query")
	}
	if remaining <= 0 || remaining > specHintTimeout {
		t.Errorf("query deadline was %v away, want within (0, %v]", remaining, specHintTimeout)
	}
}

// The wrapper returns the hits hmhints.Query parsed from the runner's answer.
func TestSpecHintSourceReturnsTheQueryHits(t *testing.T) {
	t.Parallel()
	run := func(context.Context, []string) ([]byte, error) {
		return []byte(`[{"rank":1,"score":0.9,"kind":"bead","rig":"gastown","id":"gt-a","title":"first"}]`), nil
	}
	hits, err := hmHintSource(run)(context.Background(), "slow tests", 3)
	if err != nil {
		t.Fatalf("hmHintSource: %v", err)
	}
	want := []hmhints.Hit{{Rank: 1, Score: 0.9, Kind: "bead", Rig: "gastown", ID: "gt-a", Title: "first"}}
	if !reflect.DeepEqual(hits, want) {
		t.Fatalf("hmHintSource = %+v, want %+v", hits, want)
	}
}

// A failed query is returned, never swallowed: the caller decides that a hint
// failure is silent.
func TestSpecHintSourceReturnsTheQueryError(t *testing.T) {
	t.Parallel()
	run := func(context.Context, []string) ([]byte, error) {
		return nil, hmhints.ErrUnavailable
	}
	if _, err := hmHintSource(run)(context.Background(), "slow tests", 3); !errors.Is(err, hmhints.ErrUnavailable) {
		t.Fatalf("hmHintSource error = %v, want hmhints.ErrUnavailable in its chain", err)
	}
}

// TestSpecOrderByInheritance is the candidate read's order through the
// inherited-priority seam. A ready P2 the seam says inherits P0 ranks
// ahead of an older ready P2; a nil seam orders by own priority and age as
// before; and the failed rigs the seam reports reach the read.
func TestSpecOrderByInheritance(t *testing.T) {
	t.Parallel()
	board := []*beads.Issue{
		{ID: "gt-old", Type: "task", Status: "open", Priority: 2, CreatedAt: "2026-09-01T00:00:00Z"},
		{ID: "gt-new", Type: "task", Status: "open", Priority: 2, CreatedAt: "2026-09-20T00:00:00Z"},
	}
	readWith := func(t *testing.T, inherited func() (map[string]specdispatch.Inherited, map[string]error)) specBoardRead {
		t.Helper()
		return specCandidatesDropping(specTown(t), 2, func(string) ([]*beads.Issue, error) { return board, nil }, notDocked, nil, nil, nil, inherited)
	}
	order := func(read specBoardRead) []string {
		ids := make([]string, 0, len(read.Candidates))
		for _, c := range read.Candidates {
			ids = append(ids, c.Spec.ID)
		}
		return ids
	}

	t.Run("an inherited P0 ranks ahead of an older P2", func(t *testing.T) {
		seam := func() (map[string]specdispatch.Inherited, map[string]error) {
			return map[string]specdispatch.Inherited{"gt-new": {Priority: 0, From: "gt-blocked"}}, nil
		}
		got := readWith(t, seam)
		if want := []string{"gt-new", "gt-old"}; !slices.Equal(order(got), want) {
			t.Fatalf("order = %v, want %v", order(got), want)
		}
		if got.Inherited["gt-new"].Priority != 0 {
			t.Errorf("read.Inherited = %+v, want gt-new at P0", got.Inherited)
		}
	})

	t.Run("a nil seam orders by own priority and age", func(t *testing.T) {
		got := readWith(t, nil)
		if want := []string{"gt-old", "gt-new"}; !slices.Equal(order(got), want) {
			t.Fatalf("order = %v, want %v", order(got), want)
		}
		if got.Inherited != nil || got.InheritedFailed != nil {
			t.Errorf("Inherited = %+v, InheritedFailed = %+v, want both nil", got.Inherited, got.InheritedFailed)
		}
	})

	t.Run("a failed rig from the seam reaches the read", func(t *testing.T) {
		errBlocked := errors.New("blocked list unreadable")
		seam := func() (map[string]specdispatch.Inherited, map[string]error) {
			return nil, map[string]error{"gastown": errBlocked}
		}
		got := readWith(t, seam)
		if !errors.Is(got.InheritedFailed["gastown"], errBlocked) {
			t.Errorf("InheritedFailed = %+v, want gastown carrying %v", got.InheritedFailed, errBlocked)
		}
		if want := []string{"gt-old", "gt-new"}; !slices.Equal(order(got), want) {
			t.Errorf("order = %v, want %v with no inheritance", order(got), want)
		}
	})
}

// TestSpecCandidatesInheritedFailed is the candidate read's report of the rigs
// the inherited seam could not read: each failed rig gets one
// notice naming the rig and its error, sorted by rig name, and a read with no
// failure adds none, so a failed rig no longer looks like a successful one.
func TestSpecCandidatesInheritedFailed(t *testing.T) {
	t.Parallel()
	board := []*beads.Issue{
		{ID: "gt-old", Type: "task", Status: "open", Priority: 2, CreatedAt: "2026-09-01T00:00:00Z"},
	}
	readWith := func(t *testing.T, inherited func() (map[string]specdispatch.Inherited, map[string]error)) specBoardRead {
		t.Helper()
		return specCandidatesDropping(specTown(t), 2, func(string) ([]*beads.Issue, error) { return board, nil }, notDocked, nil, nil, nil, inherited)
	}
	seam := func(failed map[string]error) func() (map[string]specdispatch.Inherited, map[string]error) {
		return func() (map[string]specdispatch.Inherited, map[string]error) { return nil, failed }
	}

	tests := []struct {
		name   string
		failed map[string]error
		want   []string
	}{
		{
			name:   "one failed rig is named with its error",
			failed: map[string]error{"gastown": errors.New("blocked list unreadable")},
			want:   []string{"priority inheritance unavailable for gastown: blocked list unreadable"},
		},
		{
			name: "two failed rigs are named in rig-name order",
			failed: map[string]error{
				"zeta":  errors.New("connection refused"),
				"alpha": errors.New("timeout"),
			},
			want: []string{
				"priority inheritance unavailable for alpha: timeout",
				"priority inheritance unavailable for zeta: connection refused",
			},
		},
		{
			name:   "an empty failed map adds none",
			failed: map[string]error{},
			want:   nil,
		},
		{
			name:   "a nil failed map adds none",
			failed: nil,
			want:   nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := readWith(t, seam(tc.failed))
			if !slices.Equal(got.Notices, tc.want) {
				t.Fatalf("Notices = %q, want %q", got.Notices, tc.want)
			}
		})
	}
}

// TestSpecPriorityInheritanceUnavailable is the candidate read's report of a rig
// whose blocked list the inherited seam could not read, through the
// fake town: the tick line names that rig and its error, and the rigs whose
// blocked lists did read still order their blockers by the inherited priority.
func TestSpecPriorityInheritanceUnavailable(t *testing.T) {
	t.Parallel()
	town := specTownWithRigs(t, "gastown", "second")
	board := func(rigPath string) ([]*beads.Issue, error) {
		if filepath.Base(rigPath) == "gastown" {
			return []*beads.Issue{
				{ID: "gt-gastown", Type: "task", Status: "open", Priority: 2, CreatedAt: "2026-09-01T00:00:00Z"},
			}, nil
		}
		return []*beads.Issue{
			{ID: "gt-other", Type: "task", Status: "open", Priority: 1, CreatedAt: "2026-09-01T00:00:00Z"},
			{ID: "gt-blocker", Type: "task", Status: "open", Priority: 2, CreatedAt: "2026-09-02T00:00:00Z"},
		}, nil
	}
	errBlocked := errors.New("bd blocked failed\nfor gastown, its database did not answer")
	blocked := func(rig string) ([]*beads.Issue, error) {
		if rig == "gastown" {
			return nil, errBlocked
		}
		return []*beads.Issue{
			{ID: "gt-dep", Priority: 0, Status: "open", BlockedBy: []string{"gt-blocker"}},
		}, nil
	}
	got := specCandidatesDropping(town, 2, board, notDocked, nil, nil, nil, inheritedSeam([]string{"gastown", "second"}, blocked))
	if want := []string{"priority inheritance unavailable for gastown: bd blocked failed"}; !slices.Equal(got.Notices, want) {
		t.Fatalf("Notices = %q, want %q", got.Notices, want)
	}
	ids := make([]string, 0, len(got.Candidates))
	for _, c := range got.Candidates {
		ids = append(ids, c.Spec.ID)
	}
	if want := []string{"gt-blocker", "gt-other", "gt-gastown"}; !slices.Equal(ids, want) {
		t.Fatalf("candidate order = %v, want %v; the readable rig's blocker still inherits P0", ids, want)
	}
}

// specTownWithRigs is a temp town whose rigs registry names rigs, each operational
// with a .beads that looks like a database, so specCandidates walks it. The
// board itself is served by the specReadyBoard seam.
func specTownWithRigs(t *testing.T, rigs ...string) string {
	t.Helper()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	// mayor/town.json makes the town load as a town; without it every rig
	// reads as parked (townconfig.IsParked fails closed).
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "town.json"), []byte(`{"name":"test"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.RigsConfig{Version: 1, Rigs: map[string]config.RigEntry{}}
	for _, rig := range rigs {
		cfg.Rigs[rig] = config.RigEntry{}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, rig := range rigs {
		if err := os.MkdirAll(filepath.Join(townRoot, rig, ".beads", "dolt"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return townRoot
}

// specTown is a temp town with one operational rig whose .beads looks like a
// database, so specCandidates walks it.
func specTown(t *testing.T) string {
	t.Helper()
	return specTownWithRigs(t, "gastown")
}

// specCandidates is the dispatcher's intake, so it is the place the
// acceptance case lives: a ready, unassigned, open task/bug/feature bead
// without the retired spec label is a candidate; the skips
// (gt:ready-to-land, a READY TO LAND block with no label yet, needs-human,
// deferred, assigned), the non-work types and the operator's ceiling are not
// (gt-4k3fj.8.8 acceptance 1 and 2). The board comes from a fake store, so this
// pins the filter rather than bd's own.
func TestSpecCandidatesFromAFakeStore(t *testing.T) {
	t.Parallel()
	townRoot := specTown(t)
	fakeBoard := func(string) ([]*beads.Issue, error) {
		return []*beads.Issue{
			{ID: "gt-task", Type: "task", Status: "open", Priority: 2},
			{ID: "gt-bug", Type: "bug", Status: "open", Priority: 1},
			{ID: "gt-feature", Type: "feature", Status: "open", Priority: 3},
			{ID: "gt-chore", Type: "chore", Status: "open", Priority: 1},
			{ID: "gt-assigned", Type: "task", Status: "open", Priority: 1, Assignee: "gastown/polecats/ruby"},
			{ID: "gt-landing", Type: "task", Status: "open", Priority: 1, Labels: []string{"gt:ready-to-land"}},
			// The label-less half of the same window: the READY TO LAND block
			// is written first, so an answer that lags the label still carries
			// the block and the bead stays off the board.
			{ID: "gt-mid", Type: "task", Status: "open", Priority: 1, Notes: readyBlock("operator/x", "abc1234", "main")},
			{ID: "gt-human", Type: "task", Status: "open", Priority: 1, Labels: []string{"needs-human"}},
			{ID: "gt-deferred", Type: "task", Status: "deferred", Priority: 1},
			{ID: "gt-epic", Type: "epic", Status: "open", Priority: 1},
			{ID: "gt-p4", Type: "task", Status: "open", Priority: 4},
			{ID: "gt-stuck", Type: "task", Status: "open", Priority: 1, Labels: []string{specdispatch.DispatchFailedLabel}},
		}, nil
	}

	idList := func(cs []specCandidate) string {
		var out []string
		for _, c := range cs {
			if c.Rig != "gastown" {
				t.Errorf("candidate %s carries rig %q, want gastown", c.Spec.ID, c.Rig)
			}
			out = append(out, c.Spec.ID)
		}
		return strings.Join(out, " ")
	}

	got := specCandidates(townRoot, 2, fakeBoard)
	if len(got.Errors) != 0 {
		t.Fatalf("errors = %v", got.Errors)
	}
	if ids := idList(got.Candidates); ids != "gt-bug gt-task" {
		t.Errorf("candidates at the default ceiling = %q, want the P1 bug then the P2 task", ids)
	}
	// gt-stuck is ready, but spec-dispatch-failed holds it out of the queue:
	// the read counts it instead of taking it, so the tick can surface the
	// count.
	if got.LabeledFailed != 1 {
		t.Errorf("LabeledFailed = %d, want 1", got.LabeledFailed)
	}

	// The ceiling is the operator's (polecat_pool.max_priority): at P4 the
	// feature and the P4 task are the dispatcher's work too.
	got = specCandidates(townRoot, 4, fakeBoard)
	if ids := idList(got.Candidates); ids != "gt-bug gt-task gt-feature gt-p4" {
		t.Errorf("candidates at a P4 ceiling = %q", ids)
	}
	if got.LabeledFailed != 1 {
		t.Errorf("LabeledFailed at a P4 ceiling = %d, want 1", got.LabeledFailed)
	}
}

// A split-labelled bead is not a candidate and not a generic "not eligible"
// skip: it is carried apart so the tick can report it with the split route's
// reason, which names the estimate and the trigger.
func TestSpecCandidatesSortsASplitHeldBeadOut(t *testing.T) {
	t.Parallel()
	townRoot := specTown(t)
	board := func(string) ([]*beads.Issue, error) {
		return []*beads.Issue{
			{ID: "gt-task", Type: "task", Status: "open", Priority: 2},
			{ID: "gt-split", Type: "task", Status: "open", Priority: 1, Labels: []string{specdispatch.SplitLabel, "sp:8", "sp-rung:all", "sp-minutes:10.4"}},
		}, nil
	}

	got := specCandidates(townRoot, 2, board)
	if len(got.Candidates) != 1 || got.Candidates[0].Spec.ID != "gt-task" {
		t.Fatalf("candidates = %+v, want only the bead no route holds", got.Candidates)
	}
	if len(got.SplitHeld) != 1 || got.SplitHeld[0].Spec.ID != "gt-split" || got.SplitHeld[0].Rig != "gastown" {
		t.Fatalf("split held = %+v, want gt-split in gastown", got.SplitHeld)
	}
	if len(got.Skipped) != 0 {
		t.Errorf("skipped = %+v, want the split bead reported by the tick, not as a label refusal", got.Skipped)
	}
}

// An epic wearing the split label was never the dispatcher's work — the ready
// board leaves epics out — so the tick reports nothing for it: the split reason
// would explain a bead the dispatcher never considered.
func TestSpecCandidatesLeavesASplitEpicAlone(t *testing.T) {
	t.Parallel()
	townRoot := specTown(t)
	board := func(string) ([]*beads.Issue, error) {
		return []*beads.Issue{
			{ID: "gt-epic", Type: "epic", Status: "open", Priority: 1, Labels: []string{specdispatch.SplitLabel}},
		}, nil
	}

	got := specCandidates(townRoot, 2, board)
	if len(got.Candidates) != 0 || len(got.SplitHeld) != 0 || len(got.Skipped) != 0 {
		t.Errorf("read = %+v, want an epic the board leaves out and nothing reported for it", got)
	}
}

// A bead the spec-dispatch-failed label holds out because its sling was killed
// at its bound is slung again while its retries remain: the read clears the
// label, the bead is a candidate of this tick, and the tick says so. A labeled
// bead the retry answers no for is still counted, not taken.
func TestSpecCandidatesRetriesASlingKilledAtItsBound(t *testing.T) {
	t.Parallel()
	townRoot := specTown(t)
	board := func(string) ([]*beads.Issue, error) {
		return []*beads.Issue{
			{ID: "gt-retry", Type: "task", Status: "open", Priority: 2, Labels: []string{specdispatch.DispatchFailedLabel}},
			{ID: "gt-other", Type: "task", Status: "open", Priority: 2, Labels: []string{specdispatch.DispatchFailedLabel}},
		}, nil
	}
	var listed []string
	var cleared []string
	retry := &specTimeoutRetry{
		due: func(rigPath string) (specRetryDue, error) {
			listed = append(listed, rigPath)
			return specRetryDue{Due: map[string]bool{"gt-retry": true}}, nil
		},
		clear: func(rigPath, beadID string) error {
			cleared = append(cleared, beadID)
			return nil
		},
	}

	got := specCandidatesRetrying(townRoot, 2, board, func(string, string) (bool, string) { return false, "" }, retry, nil)
	if len(got.Candidates) != 1 || got.Candidates[0].Spec.ID != "gt-retry" {
		t.Fatalf("candidates = %+v, want the retried bead alone", got.Candidates)
	}
	if got.LabeledFailed != 1 {
		t.Errorf("LabeledFailed = %d, want the bead the retry did not clear", got.LabeledFailed)
	}
	if len(got.Retried) != 1 || !strings.Contains(got.Retried[0], "gt-retry") {
		t.Errorf("Retried = %v, want the cleared bead named", got.Retried)
	}
	if len(listed) != 1 {
		t.Errorf("the retry probe ran %d time(s), want once for the rig", len(listed))
	}
	if len(cleared) != 1 || cleared[0] != "gt-retry" {
		t.Errorf("cleared = %v, want gt-retry alone", cleared)
	}
}

// A probe that cannot be read is reported and every labeled bead stays held:
// a retry set that could not be read does not name a bead, so the tick must
// not sling one blind.
func TestSpecCandidatesReportsAFailedRetryProbe(t *testing.T) {
	t.Parallel()
	townRoot := specTown(t)
	board := func(string) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "gt-stuck", Type: "task", Status: "open", Priority: 2, Labels: []string{specdispatch.DispatchFailedLabel}}}, nil
	}
	var cleared int
	retry := &specTimeoutRetry{
		due:   func(string) (specRetryDue, error) { return specRetryDue{}, errors.New("dolt: connection refused") },
		clear: func(string, string) error { cleared++; return nil },
	}

	got := specCandidatesRetrying(townRoot, 2, board, func(string, string) (bool, string) { return false, "" }, retry, nil)
	if len(got.Candidates) != 0 {
		t.Errorf("candidates = %+v, want none for a bead whose retry set could not be read", got.Candidates)
	}
	if got.LabeledFailed != 1 {
		t.Errorf("LabeledFailed = %d, want the bead still counted as held", got.LabeledFailed)
	}
	if len(got.Errors) != 1 || !strings.Contains(got.Errors[0], "dolt: connection refused") {
		t.Errorf("errors = %v, want the failed probe named", got.Errors)
	}
	if cleared != 0 {
		t.Errorf("%d label(s) cleared on a probe that could not be read", cleared)
	}
}

// A clear that fails is reported and that bead stays held: a label that could
// not be read off still holds the bead, so it is not slung blind.
func TestSpecCandidatesReportsAFailedClear(t *testing.T) {
	t.Parallel()
	townRoot := specTown(t)
	board := func(string) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "gt-stuck", Type: "task", Status: "open", Priority: 2, Labels: []string{specdispatch.DispatchFailedLabel}}}, nil
	}
	retry := &specTimeoutRetry{
		due:   func(string) (specRetryDue, error) { return specRetryDue{Due: map[string]bool{"gt-stuck": true}}, nil },
		clear: func(string, string) error { return errors.New("dolt: connection refused") },
	}

	got := specCandidatesRetrying(townRoot, 2, board, func(string, string) (bool, string) { return false, "" }, retry, nil)
	if len(got.Candidates) != 0 || got.LabeledFailed != 1 {
		t.Errorf("candidates = %+v, LabeledFailed = %d; want the bead held", got.Candidates, got.LabeledFailed)
	}
	if len(got.Errors) != 1 || !strings.Contains(got.Errors[0], "dolt: connection refused") {
		t.Errorf("errors = %v, want the failed clear named", got.Errors)
	}
}

// specRetryTimedOutSlingFrom clears the failure label and nothing else: the
// timeout label and the kill count stay, so the next kill counts on from them
// rather than granting the bead a fresh set of retries.
func TestSpecRetryTimedOutSlingFrom(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	db.Seed(beads.Issue{
		ID:       "gt-x",
		Status:   "open",
		Labels:   []string{specdispatch.DispatchFailedLabel, specdispatch.TimeoutLabel},
		Metadata: []byte(`{"spec_dispatch_timeout_attempts":"1"}`),
	})

	if err := specRetryTimedOutSlingFrom(db, "gt-x"); err != nil {
		t.Fatalf("specRetryTimedOutSlingFrom: %v", err)
	}
	issue, err := db.Show("gt-x")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(issue.Labels, specdispatch.DispatchFailedLabel) {
		t.Errorf("labels = %v, want the failure label gone", issue.Labels)
	}
	if !slices.Contains(issue.Labels, specdispatch.TimeoutLabel) {
		t.Errorf("labels = %v, want the timeout label kept to count the next kill", issue.Labels)
	}
	if got := specdispatch.TimeoutAttempts(issue.Metadata); got != 1 {
		t.Errorf("attempts = %d, want the count kept", got)
	}
}

// failingUpdate is a store whose write fails while its reads work: the clear's
// write path has to report the failure rather than let the tick sling a bead
// whose label is still on it.
type failingUpdate struct {
	beads.Client
	err error
}

func (f failingUpdate) Update(string, beads.UpdateOptions) error { return f.err }

// A clear whose write fails reports the error.
func TestSpecRetryTimedOutSlingFromFailures(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-x", Status: "open", Labels: []string{specdispatch.DispatchFailedLabel, specdispatch.TimeoutLabel}})

	store := failingUpdate{Client: db, err: errors.New("dolt: connection refused")}
	if err := specRetryTimedOutSlingFrom(store, "gt-x"); err == nil || !strings.Contains(err.Error(), "clearing the failed label") {
		t.Errorf("err = %v, want the failed clear named", err)
	}
	issue, err := db.Show("gt-x")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(issue.Labels, specdispatch.DispatchFailedLabel) {
		t.Errorf("labels = %v, want the label still held after a failed clear", issue.Labels)
	}
}

// A probe whose list fails is an error, not an empty retry set: a set the tick
// could not read names no bead, so every labeled bead stays held instead of
// being slung on a guess.
func TestSpecTimedOutRetriesFromReportsAFailedList(t *testing.T) {
	t.Parallel()
	store := newCountingStore(beadsfake.New())
	store.failBatch = true

	if _, err := specTimedOutRetriesFrom(store, specTestNow); err == nil || !strings.Contains(err.Error(), "bd list: boom") {
		t.Errorf("err = %v, want the failed list named", err)
	}
}

// The probe is one list call for a rig, not a read per labeled bead: its cost
// stays flat as beads pile up behind the failure label.
func TestSpecTimedOutRetriesFromIsOneListCall(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	for _, id := range []string{"gt-a", "gt-b", "gt-c"} {
		db.Seed(beads.Issue{
			ID:       id,
			Status:   "open",
			Labels:   []string{specdispatch.DispatchFailedLabel, specdispatch.TimeoutLabel},
			Metadata: []byte(`{"spec_dispatch_timeout_attempts":"1"}`),
		})
	}
	// A bead killed at its bound for the last time, and one whose failure was
	// not a kill: neither may be retried.
	db.Seed(beads.Issue{ID: "gt-spent", Status: "open",
		Labels:   []string{specdispatch.DispatchFailedLabel, specdispatch.TimeoutLabel},
		Metadata: []byte(`{"spec_dispatch_timeout_attempts":"3"}`)})
	db.Seed(beads.Issue{ID: "gt-other", Status: "open", Labels: []string{specdispatch.DispatchFailedLabel}})

	store := newCountingStore(db)
	got, err := specTimedOutRetriesFrom(store, specTestNow)
	if err != nil {
		t.Fatalf("specTimedOutRetriesFrom: %v", err)
	}
	if store.lists != 1 || len(store.shows) != 0 {
		t.Errorf("the probe took %d list and %d show call(s), want one list call and no per-bead read", store.lists, len(store.shows))
	}
	due := got.Due
	want := []string{"gt-a", "gt-b", "gt-c"}
	for _, id := range want {
		if !due[id] {
			t.Errorf("due[%s] = false, want the bead retried", id)
		}
	}
	if len(due) != len(want) {
		t.Errorf("due = %v, want the three beads with a retry left", due)
	}
}

// A sling that fails for a reason of its own spends the retries an earlier kill
// at the bound left on its bead: the failure label is written, and the timeout
// label and the count go, so the dispatcher does not sling the bead again on
// the kill's retries.
func TestAFailedSlingDropsTheTimeoutRetry(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 2, "2026-09-29T12:00:00Z"))
	var dropped []string
	env := f.env()
	env.DropTimeoutRetry = func(id string) error { dropped = append(dropped, id); return nil }

	var report specDispatchReport
	specApplyOutcome(env, &report, specSlingOutcome{
		kind:   specSlingFailed,
		entry:  specDispatchEntry{Bead: "gt-a"},
		labels: []string{specdispatch.DispatchFailedLabel},
	})

	if !slices.Equal(dropped, []string{"gt-a"}) {
		t.Errorf("timeout retries dropped for %v, want gt-a", dropped)
	}
	if got := f.labels["gt-a"]; len(got) != 1 || got[0] != specdispatch.DispatchFailedLabel {
		t.Errorf("labels = %v, want the failure label alone", got)
	}
}

// A dropped retry that fails is reported, and the failure label is still on the
// bead: the bead waits for a person either way, but the tick's log says the
// retry state could not be cleared.
func TestAFailedSlingReportsAFailedTimeoutDrop(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 2, "2026-09-29T12:00:00Z"))
	env := f.env()
	env.DropTimeoutRetry = func(string) error { return errors.New("dolt: connection refused") }

	var report specDispatchReport
	specApplyOutcome(env, &report, specSlingOutcome{
		kind:   specSlingFailed,
		entry:  specDispatchEntry{Bead: "gt-a"},
		labels: []string{specdispatch.DispatchFailedLabel},
	})

	if len(report.Errors) != 1 || !strings.Contains(report.Errors[0], "dolt: connection refused") {
		t.Errorf("errors = %v, want the failed drop named", report.Errors)
	}
	if got := f.labels["gt-a"]; len(got) != 1 || got[0] != specdispatch.DispatchFailedLabel {
		t.Errorf("labels = %v, want the failure label alone", got)
	}
}

// A rig whose park state cannot be read is held out of the candidate set, and
// the read says why. An unverified rig is reported as an error line, the way a
// failed board read is, so the tick log shows it was held for lack of a
// verdict. A parked rig stays quiet: parking is the operator's choice, not a
// fault to surface.
func TestSpecCandidatesReportsAnUnverifiedRig(t *testing.T) {
	t.Parallel()
	townRoot := specTown(t)
	board := func(string) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "gt-open", Type: "bug", Status: "open", Priority: 2}}, nil
	}

	cases := []struct {
		name       string
		reason     string
		wantErrors int
	}{
		{"unverified", sling.RigStatusUnverified, 1},
		{"parked", "parked", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			blocked := func(string, string) (bool, string) { return true, tc.reason }

			got := specCandidatesWith(townRoot, 2, board, blocked)
			if len(got.Candidates) != 0 {
				t.Errorf("a blocked rig yielded candidates %+v", got.Candidates)
			}
			if len(got.Errors) != tc.wantErrors {
				t.Errorf("errors = %v, want %d line(s) for a %s rig", got.Errors, tc.wantErrors, tc.reason)
			}
		})
	}
}

// A ready, shaped bead a person labeled crew-only is skipped,
// and the read says so: the skip line names the label, so the tick log and the
// dry run show an operator why the bead never took a seat instead of dropping
// it unseen. Its unlabelled twin, same type and priority, still dispatches.
func TestSpecCandidatesSkipsCrewOnlyLabel(t *testing.T) {
	t.Parallel()
	townRoot := specTown(t)
	fakeBoard := func(string) ([]*beads.Issue, error) {
		return []*beads.Issue{
			{ID: "gt-crew", Type: "bug", Status: "open", Priority: 2, Labels: []string{specdispatch.CrewOnlyLabel}},
			{ID: "gt-open", Type: "bug", Status: "open", Priority: 2},
		}, nil
	}

	got := specCandidates(townRoot, 2, fakeBoard)
	if len(got.Errors) != 0 {
		t.Fatalf("errors = %v", got.Errors)
	}
	var ids []string
	for _, c := range got.Candidates {
		ids = append(ids, c.Spec.ID)
	}
	if joined := strings.Join(ids, " "); joined != "gt-open" {
		t.Errorf("candidates = %q, want the unlabelled twin alone", joined)
	}
	if len(got.Skipped) != 1 {
		t.Fatalf("skipped = %+v, want the one crew-only refusal", got.Skipped)
	}
	e := got.Skipped[0]
	if e.Bead != "gt-crew" || e.Rig != "gastown" {
		t.Errorf("skip entry = %+v, want gt-crew in gastown", e)
	}
	if !strings.Contains(e.Line, specdispatch.CrewOnlyLabel) {
		t.Errorf("skip line %q does not name %s", e.Line, specdispatch.CrewOnlyLabel)
	}
}

// A ready, shaped human-only bead is skipped the same way, and so is one that
// also wears rework: only a person can produce the branch of such a bead, so a
// seat on it is a session that cannot land its work whoever holds it.
// Both refusals name the label, and the unlabelled twin still dispatches.
func TestSpecCandidatesSkipsHumanOnlyLabel(t *testing.T) {
	t.Parallel()
	townRoot := specTown(t)
	fakeBoard := func(string) ([]*beads.Issue, error) {
		return []*beads.Issue{
			{ID: "gt-human", Type: "bug", Status: "open", Priority: 2, Labels: []string{dispatch.HumanOnlyLabel}},
			{ID: "gt-human-rework", Type: "bug", Status: "open", Priority: 2,
				Labels: []string{dispatch.HumanOnlyLabel, land.LabelRework}},
			{ID: "gt-open", Type: "bug", Status: "open", Priority: 2},
		}, nil
	}

	got := specCandidates(townRoot, 2, fakeBoard)
	if len(got.Errors) != 0 {
		t.Fatalf("errors = %v", got.Errors)
	}
	var ids []string
	for _, c := range got.Candidates {
		ids = append(ids, c.Spec.ID)
	}
	if joined := strings.Join(ids, " "); joined != "gt-open" {
		t.Errorf("candidates = %q, want the unlabelled twin alone", joined)
	}
	if len(got.Skipped) != 2 {
		t.Fatalf("skipped = %+v, want both human-only refusals", got.Skipped)
	}
	for _, e := range got.Skipped {
		if e.Rig != "gastown" || !strings.Contains(e.Line, dispatch.HumanOnlyLabel) {
			t.Errorf("skip entry = %+v, want a gastown line naming %s", e, dispatch.HumanOnlyLabel)
		}
	}
}

// A board-carried refusal reaches the tick's skip lines, which is where the
// operator reads the dispatcher's decision: the daemon logs them from the
// report's skipped list and prints them under --dry-run
// (internal/daemon.SpecDispatchTickLine). A crew-only bead is never slung
// under either.
func TestSpecDispatchReportsCrewOnlySkip(t *testing.T) {
	t.Parallel()
	crew := cleanSpec("gt-crew", 1, "2026-09-29T10:00:00Z")
	crew.Labels = []string{specdispatch.CrewOnlyLabel}
	for _, dryRun := range []bool{false, true} {
		f := newFakeSpecTown(crew, cleanSpec("gt-open", 2, "2026-09-29T11:00:00Z"))
		env := f.env()
		env.DryRun = dryRun
		r := runSpecDispatchCycle(env)
		var found bool
		for _, e := range r.Skipped {
			if e.Bead == "gt-crew" && strings.Contains(e.Line, specdispatch.CrewOnlyLabel) {
				found = true
			}
		}
		if !found {
			t.Errorf("dry-run=%v skipped = %+v, want a line naming %s", dryRun, r.Skipped, specdispatch.CrewOnlyLabel)
		}
		for _, id := range f.slung {
			if id == "gt-crew" {
				t.Fatalf("dry-run=%v slung the crew-only bead", dryRun)
			}
		}
		// The tick's own printout is the operator's view: the same report under
		// both flags has to carry the line.
		var out bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&out)
		printSpecDispatchReport(cmd, r)
		if !strings.Contains(out.String(), specdispatch.CrewOnlyLabel) {
			t.Errorf("dry-run=%v report output %q does not name %s", dryRun, out.String(), specdispatch.CrewOnlyLabel)
		}
	}
}

// capturedSpecBoard is the board the dispatcher reads, as the dispatcher reads
// it: the bytes of testdata/spec_ready_labels.json — a `bd ready --json`
// response captured from the live gastown rig on 2026-10-02 with the query
// specReadyOptions names — through beads.DecodeReadyBoard, the reader
// ReadyFiltered uses.
//
// The fakes elsewhere in this file hand the board a slice of beads.Issue
// values with Labels filled in, so they cannot catch a read path that never
// carries labels at all. This one starts from bd's own JSON through the
// production decoder, which is where om's critical finding lived (gt-q6zoo
// attempt 1); keeping the decoder in the path is what makes the next shape
// change in it visible here.
func capturedSpecBoard(t *testing.T) specBoard {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "spec_ready_labels.json"))
	if err != nil {
		t.Fatalf("captured board fixture: %v", err)
	}
	return func(string) ([]*beads.Issue, error) {
		issues, _, err := beads.DecodeReadyBoard(data)
		return issues, err
	}
}

// The count of beads the spec-dispatch-failed label holds comes from the ready
// board the dispatcher already reads, not a second query, so the count is real
// only if that board carries labels. `bd ready --json` does: it hydrates a
// "labels" array on every issue that has one, and the captured board has one
// bead wearing a real unrelated label and one wearing the dispatcher's own. A
// bd whose ready JSON dropped labels would fail this test (om's critical
// finding; the "bd ready --json doesn't include labels" note in ready.go
// describes the store-backed readers, which never see this JSON).
func TestCapturedSpecBoardCarriesLabels(t *testing.T) {
	t.Parallel()
	issues, err := capturedSpecBoard(t)("")
	if err != nil {
		t.Fatalf("decode the captured board: %v", err)
	}
	if len(issues) == 0 {
		t.Fatal("the captured board decoded to no issues")
	}

	var labeled, unrelated, unlabeled int
	for _, issue := range issues {
		s := specFromIssue(issue)
		switch {
		case s.HasLabel(specdispatch.DispatchFailedLabel):
			labeled++
			if issue.ID != "gt-8xk9k" {
				t.Errorf("bead %s carries %s; the fixture labels gt-8xk9k", issue.ID, specdispatch.DispatchFailedLabel)
			}
		case len(s.Labels) > 0:
			// gt-wlm2a wears "gt:task" in the capture: the array surviving
			// the decode, rather than this one label matching by accident.
			unrelated++
			if !s.HasLabel("gt:task") {
				t.Errorf("bead %s lost its captured labels: got %v", issue.ID, s.Labels)
			}
		default:
			unlabeled++
		}
	}
	if labeled != 1 || unrelated != 1 || unlabeled != 1 {
		t.Errorf("captured board decoded to %d labeled, %d unrelated-label, %d unlabeled beads; want 1 of each", labeled, unrelated, unlabeled)
	}
}

// specCandidates counts the beads the label holds in the same pass that builds
// the candidate list, from the same board. Driving it with the captured board
// is what would have caught a read path that dropped labels: the count would
// read 0 and the labeled bead would be admitted as a candidate (om, gt-q6zoo
// attempt 1).
func TestSpecCandidatesCountsTheLabeledFailedFromACapturedBoard(t *testing.T) {
	t.Parallel()
	townRoot := specTown(t)

	got := specCandidates(townRoot, 3, capturedSpecBoard(t))
	if len(got.Errors) != 0 {
		t.Fatalf("errors = %v", got.Errors)
	}
	if got.LabeledFailed != 1 {
		t.Errorf("LabeledFailed = %d, want 1: the captured board carries gt-8xk9k's labels", got.LabeledFailed)
	}
	for _, c := range got.Candidates {
		if c.Spec.ID == "gt-8xk9k" {
			t.Errorf("gt-8xk9k is a candidate; %s must hold it out of the queue", specdispatch.DispatchFailedLabel)
		}
	}
	// The three captured beads are P3, unassigned and open: the two without
	// the label are candidates at a P3 ceiling and the labeled one is not.
	if len(got.Candidates) != 2 {
		t.Errorf("candidates = %d, want the two unlabeled P3 beads", len(got.Candidates))
	}
}

// The crew-only skip is read off the same board as everything else, so it
// depends on bd's ready JSON carrying labels — the gap om found in the
// LabeledFailed count (gt-q6zoo attempt 1). Here the board is decoded from
// bd's own JSON shape, not handed over as a Go struct with Labels filled in,
// so a read path that lost the array would fail this test.
func TestSpecCandidatesSkipsCrewOnlyFromBdJSON(t *testing.T) {
	t.Parallel()
	townRoot := specTown(t)
	crewed := `{"id":"gt-crew","title":"crew one","status":"open","priority":2,"issue_type":"bug","labels":["crew-only"]}`
	twin := `{"id":"gt-open","title":"twin","status":"open","priority":2,"issue_type":"bug"}`
	board := func(string) ([]*beads.Issue, error) {
		issues, _, err := beads.DecodeReadyBoard([]byte(`{"issues":[` + crewed + `,` + twin + `]}`))
		return issues, err
	}

	got := specCandidates(townRoot, 2, board)
	if len(got.Errors) != 0 {
		t.Fatalf("errors = %v", got.Errors)
	}
	if len(got.Candidates) != 1 || got.Candidates[0].Spec.ID != "gt-open" {
		t.Errorf("candidates = %+v, want the unlabelled twin alone", got.Candidates)
	}
	if len(got.Skipped) != 1 || !strings.Contains(got.Skipped[0].Line, specdispatch.CrewOnlyLabel) {
		t.Errorf("skipped = %+v, want a line naming %s", got.Skipped, specdispatch.CrewOnlyLabel)
	}
}

// jsonEscape escapes a string for the JSON test fixtures above.
func jsonEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}

func TestHasCommentWithPrefix(t *testing.T) {
	t.Parallel()
	comments := []beads.Comment{{Text: "unrelated"}, {Text: "  spec-dispatch: gt-a: routed to the planner (gt-4k3fj.7): x"}}
	if !hasCommentWithPrefix(comments, "spec-dispatch: gt-a: routed to the planner") {
		t.Error("existing planner note not found")
	}
	if hasCommentWithPrefix(comments, "spec-dispatch: gt-a: dispatch failed") {
		t.Error("different note kind matched")
	}
}

// The failure note is written once per reason: a retry that fails for another
// reason has to leave that reason on the bead, not the first one.
func TestAnnotateSpecOnce_DispatchFailedDifferentReasonRecorded(t *testing.T) {
	t.Parallel()
	failNote := func(reason string) string {
		return fmt.Sprintf("%sgt-x: dispatch failed, left unassigned: %s", specDispatchNotePrefix, reason)
	}
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-x", Status: "open"})
	if err := db.AddComment("gt-x", failNote("reasonA")); err != nil {
		t.Fatal(err)
	}

	// The same failure on the next tick is still written once.
	if err := annotateSpecOnce(db, "gt-x", failNote("reasonA"), failNote("reasonA")); err != nil {
		t.Fatal(err)
	}
	// A different reason is a new fact about the bead.
	if err := annotateSpecOnce(db, "gt-x", failNote("reasonB"), failNote("reasonB")); err != nil {
		t.Fatal(err)
	}

	comments, err := db.Comments("gt-x")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range comments {
		got = append(got, c.Text)
	}
	want := []string{failNote("reasonA"), failNote("reasonB")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("comments = %q, want %q", got, want)
	}
}

// TestSpecReadyQuery pins the filters the dispatcher's board query carries;
// the argv they become is pinned in internal/beads (TestReadyFiltered).
func TestSpecReadyQuery(t *testing.T) {
	t.Parallel()
	opts := specReadyOptions()
	if !opts.Unassigned || opts.Limit != 0 {
		t.Errorf("ready options = %+v, want unassigned and the whole board (limit 0)", opts)
	}
	for _, want := range []string{"needs-human", "gt:ready-to-land", "gt:agent"} {
		if !slices.Contains(opts.ExcludeLabels, want) {
			t.Errorf("ready options exclude labels %q missing %q", opts.ExcludeLabels, want)
		}
	}
	for _, want := range []string{constants.EpicBeadType, "wisp"} {
		if !slices.Contains(opts.ExcludeTypes, want) {
			t.Errorf("ready options exclude types %q missing %q", opts.ExcludeTypes, want)
		}
	}
	// spec-dispatch-failed and crew-only are not excluded server-side: the
	// board carries the beads those labels hold so the tick can count them and
	// name them in its skip line, and Eligible keeps them out of the candidate
	// set.
	for _, carried := range []string{specdispatch.DispatchFailedLabel, specdispatch.CrewOnlyLabel} {
		if slices.Contains(opts.ExcludeLabels, carried) {
			t.Errorf("ready options exclude %s; the tick cannot report what it never reads", carried)
		}
	}
	// The retired label spec and type feature must not gate the board.
	if slices.Contains(opts.ExcludeLabels, "spec") || slices.Contains(opts.ExcludeTypes, "feature") {
		t.Errorf("ready options still carry the retired spec label or feature type: %+v", opts)
	}
	// The argv is fixed: the flags in this order, each exclusion list
	// comma-joined once, the whole board.
	want := []string{
		"ready", "--json", "--unassigned",
		"--exclude-label", strings.Join(opts.ExcludeLabels, ","),
		"--exclude-type", strings.Join(opts.ExcludeTypes, ","),
		"--limit", "0",
	}
	if got := beads.ReadyArgs(opts); !slices.Equal(got, want) {
		t.Errorf("ready argv = %q, want %q", got, want)
	}
}

// specReadyStub answers ReadyFiltered with a canned board and List with the
// beads the split route holds, and records the queries it was asked. Only those
// two methods run, so the rest of beads.Client stays unsatisfied.
type specReadyStub struct {
	beads.Client
	options beads.ReadyOptions
	issues  []*beads.Issue
	err     error

	listOptions beads.ListOptions
	split       []*beads.Issue
	listErr     error
}

func (s *specReadyStub) ReadyFiltered(opts beads.ReadyOptions) ([]*beads.Issue, error) {
	s.options = opts
	return s.issues, s.err
}

func (s *specReadyStub) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	s.listOptions = opts
	return s.split, s.listErr
}

// TestSpecReadyBoardReadsACutBoardAsPartial: a board bd reports as cut is the
// tick's board, not a failed tick. The sentinel says other rows may exist; the
// rows that did arrive are dispatched on.
func TestSpecReadyBoardReadsACutBoardAsPartial(t *testing.T) {
	t.Parallel()
	stub := &specReadyStub{
		issues: []*beads.Issue{{ID: "gt-a"}},
		err:    &beads.ErrReadyTruncated{Found: 100, Cap: 100, TrueCount: 373},
	}

	issues, err := specReadyBoardFrom(stub)
	if err != nil {
		t.Fatalf("specReadyBoardFrom on a cut board = %v, want the partial board and no error", err)
	}
	if len(issues) != 1 || issues[0].ID != "gt-a" {
		t.Errorf("specReadyBoardFrom = %v, want the rows the cut page carried", issues)
	}
	if !stub.options.Unassigned || stub.options.Limit != 0 {
		t.Errorf("board query = %+v, want the dispatcher's unassigned whole board", stub.options)
	}
}

// TestSpecReadyBoardReportsAFailedQuery: every other failure is the tick's, so
// the rig's error line names why the board could not be read.
func TestSpecReadyBoardReportsAFailedQuery(t *testing.T) {
	t.Parallel()
	stub := &specReadyStub{err: errors.New("bd ready: database locked")}

	if _, err := specReadyBoardFrom(stub); err == nil || !strings.Contains(err.Error(), "database locked") {
		t.Fatalf("specReadyBoardFrom err = %v, want bd's failure", err)
	}
}

// TestSpecReadyBoardCarriesTheSplitHeldBeads: the ready query filters the split
// label server-side, so the board reads those beads apart and carries them,
// which is what lets the tick report one as skipped with the route's reason.
// A bead on both reads is carried once: the label landed between
// them, and the later read is the one that saw it.
func TestSpecReadyBoardCarriesTheSplitHeldBeads(t *testing.T) {
	t.Parallel()
	stub := &specReadyStub{
		issues: []*beads.Issue{{ID: "gt-ready"}, {ID: "gt-raced"}},
		split:  []*beads.Issue{{ID: "gt-split"}, {ID: "gt-raced"}},
	}

	issues, err := specReadyBoardFrom(stub)
	if err != nil {
		t.Fatalf("specReadyBoardFrom = %v", err)
	}
	var ids []string
	for _, i := range issues {
		ids = append(ids, i.ID)
	}
	if got := strings.Join(ids, " "); got != "gt-ready gt-raced gt-split" {
		t.Errorf("board = %q, want the ready rows and the split-held bead once each", got)
	}
	if stub.listOptions.Label != specdispatch.SplitLabel || stub.listOptions.Status != "open" || stub.listOptions.Limit != 0 {
		t.Errorf("split query = %+v, want the rig's open split-labelled beads, uncapped", stub.listOptions)
	}
}

// TestSpecReadyBoardKeepsTheReadyRowsWhenTheSplitReadFails: a split list that
// cannot be read is reported, not read as a rig holding no split bead, but the
// ready rows are still the board. The split label keeps held beads off the ready
// query, so none of those rows is one of them.
func TestSpecReadyBoardKeepsTheReadyRowsWhenTheSplitReadFails(t *testing.T) {
	t.Parallel()
	stub := &specReadyStub{
		issues:  []*beads.Issue{{ID: "gt-ready"}},
		listErr: errors.New("bd list: database locked"),
	}

	issues, err := specReadyBoardFrom(stub)
	var partial *specPartialBoardError
	if !errors.As(err, &partial) || !strings.Contains(err.Error(), "the split route holds") {
		t.Fatalf("specReadyBoardFrom err = %v, want a partial board naming the split read", err)
	}
	if len(issues) != 1 || issues[0].ID != "gt-ready" {
		t.Errorf("board = %+v, want the ready rows the split read did not stop", issues)
	}
}

// A split read that fails keeps the rig's ready rows in the tick's candidates,
// and the failure is reported beside them. A ready query that fails still holds
// the whole rig out: there is no board to keep.
func TestSpecCandidatesKeepsTheReadyRowsWhenTheSplitReadFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		stub       *specReadyStub
		candidates []string
		errLine    string
	}{
		{
			name:       "split read fails",
			stub:       &specReadyStub{issues: []*beads.Issue{{ID: "gt-task", Type: "task", Status: "open", Priority: 2}}, listErr: errors.New("bd list: database locked")},
			candidates: []string{"gt-task"},
			errLine:    "the split route holds",
		},
		{
			name:    "ready query fails",
			stub:    &specReadyStub{err: errors.New("bd ready: database locked")},
			errLine: "bd ready: database locked",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			board := func(string) ([]*beads.Issue, error) { return specReadyBoardFrom(tc.stub) }
			got := specCandidates(specTown(t), 2, board)

			var ids []string
			for _, c := range got.Candidates {
				ids = append(ids, c.Spec.ID)
			}
			if strings.Join(ids, " ") != strings.Join(tc.candidates, " ") {
				t.Errorf("candidates = %q, want %q", ids, tc.candidates)
			}
			if len(got.Errors) != 1 || !strings.Contains(got.Errors[0], tc.errLine) {
				t.Errorf("errors = %q, want the failure named with %q", got.Errors, tc.errLine)
			}
		})
	}
}

// TestSpecDispatchDefersABeadHeldMidSling is the tick's half of gt-0k7kb: a
// hold can land while the sling is spawning, past every read the tick makes.
// The sling refuses at the claim (internal/sling), and the tick reads that
// while the sling is spawning, past every read the tick makes. The sling
// refuses at the claim (internal/sling, gt-0k7kb), and the tick reads that
// refusal as a deferral — skipped with a reason, left ready, no failure label
// for an operator to clear.
func TestSpecDispatchDefersABeadHeldMidSling(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.slingErrs["gt-a"] = []error{fmt.Errorf(
		"%s gt-a is held (label needs-human): the hold was written after this dispatch read the bead",
		dispatch.SlingRefusalMarker)}

	r := runSpecDispatchCycle(f.env())
	if len(f.slung) != 0 {
		t.Fatalf("a bead held mid-sling was slung: %v", f.slung)
	}
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Line, "sling deferred") {
		t.Fatalf("report = %+v, want one deferred skip", r)
	}
	if len(r.Failed) != 0 || len(f.notes["gt-a"]) != 0 {
		t.Fatalf("the refusal was handled as a failure: report %+v notes %v", r, f.notes)
	}
	if _, labeled := f.specs["gt-a"]; !labeled {
		t.Fatal("the bead left the fixture")
	}
	if got := f.specs["gt-a"]; got.HasLabel(specdispatch.DispatchFailedLabel) {
		t.Fatalf("the refused bead wears %s: it would leave the queue", specdispatch.DispatchFailedLabel)
	}
}

// TestSpecLintHelpNamesTheDaemonSection: the template default lives in the
// "daemon" section of settings/config.json once gt config migrate has run.
func TestSpecLintHelpNamesTheDaemonSection(t *testing.T) {
	t.Parallel()
	usage := specLintCmd.Flags().Lookup("template").Usage
	for name, text := range map[string]string{"Long": specLintCmd.Long, "--template": usage} {
		if strings.Contains(text, "daemon.json") {
			t.Errorf("gt spec lint %s help names the retired daemon.json: %q", name, text)
		}
		if !strings.Contains(text, "settings/config.json") {
			t.Errorf("gt spec lint %s help must name settings/config.json: %q", name, text)
		}
	}
}

// TestSpecDispatchHelpNamesTheOverseerLabels: the dispatch help names each
// overseer-first label the dispatcher skips, in every spelling it reads.
func TestSpecDispatchHelpNamesTheOverseerLabels(t *testing.T) {
	t.Parallel()
	// Match whole words, so the plain needs-overseer is not satisfied by
	// gt:needs-overseer.
	words := make(map[string]bool)
	punct := strings.NewReplacer(",", " ", ".", " ", "(", " ", ")", " ", ";", " ")
	for _, w := range strings.Fields(punct.Replace(specDispatchCmd.Long)) {
		words[w] = true
	}
	for _, want := range []string{
		"overseer-only",
		"operator-only",
		"needs-overseer",
		"gt:needs-overseer",
		"needs-operator",
		"gt:needs-operator",
	} {
		if !words[want] {
			t.Errorf("gt spec dispatch help does not name the label %q:\n%s", want, specDispatchCmd.Long)
		}
	}
}

// childrenFailBD is a store whose child read fails.
type childrenFailBD struct {
	beads.Client
	err error
}

func (b childrenFailBD) Children(string) ([]*beads.Issue, error) { return nil, b.err }

// TestOnceWriterDropsRepeats: the same settings failure, seen once per peer,
// reaches stderr once; a different warning still gets through.
func TestOnceWriterDropsRepeats(t *testing.T) {
	t.Parallel()
	var sink bytes.Buffer
	w := &onceWriter{w: &sink}
	for _, line := range []string{"settings bad\n", "settings bad\n", "children of gt-a\n", "settings bad\n"} {
		fmt.Fprint(w, line)
	}
	if got, want := sink.String(), "settings bad\nchildren of gt-a\n"; got != want {
		t.Errorf("wrote %q, want %q", got, want)
	}
}

// TestSpecPeerHeldFromWarnsOnReadFailure: a peer-hold question whose inputs will
// not read answers "not held" — the guard keeps refusing rather than guessing —
// but says so on stderr. A corrupt settings file used to disable every peer hold
// without a word.
func TestSpecPeerHeldFromWarnsOnReadFailure(t *testing.T) {
	t.Parallel()

	peer := sling.Duplicate{ID: "gt-peer", Title: "Fix TestFoo", Status: "open", Priority: 1, IssueType: "task",
		Ready: sling.Readiness{Description: specTestDescription, Acceptance: specTestAcceptance}}

	t.Run("corrupt town settings", func(t *testing.T) {
		t.Parallel()
		var warned bytes.Buffer
		townRoot := duplicateTown(t)
		writeModelsSettings(t, townRoot, "{not json")

		if got := specPeerHeldPinnedTo(&warned, slingStores{}, townRoot, filepath.Join(townRoot, "gastown", "mayor", "rig"), peer, nil); got != "" {
			t.Errorf("unreadable settings held the peer: %q, want not held", got)
		}
		if out := warned.String(); !strings.Contains(out, "config.json") || !strings.Contains(out, "not held") {
			t.Errorf("warning = %q, want one naming the settings file and the not-held answer", out)
		}
	})

	t.Run("unreadable child set", func(t *testing.T) {
		t.Parallel()
		var warned bytes.Buffer
		knobs := specHoldKnobs{MaxPriority: 2, ShapeGate: specdispatch.ShapeGateOff, Warn: &warned}
		knobs.Backoff = func(string) string { return "" }

		store := childrenFailBD{err: errors.New("dial tcp 127.0.0.1:3307: connection refused")}
		if got := specPeerHeldFrom(store, knobs, peer, nil); got != "" {
			t.Errorf("an unreadable child set held the peer: %q, want not held", got)
		}
		if out := warned.String(); !strings.Contains(out, "gt-peer") || !strings.Contains(out, "connection refused") {
			t.Errorf("warning = %q, want one naming the peer and the read error", out)
		}
	})

	// A nil backoff reader is a caller that never wired the question, not a
	// bead with no record to read: the guard reads a resting head as next and
	// refuses its whole cluster, silently, so it has to say so.
	t.Run("unwired backoff reader", func(t *testing.T) {
		t.Parallel()
		var warned bytes.Buffer
		knobs := specHoldKnobs{MaxPriority: 2, ShapeGate: specdispatch.ShapeGateOff, Warn: &warned}

		if got := specPeerHeldFrom(beadsfake.New(), knobs, peer, nil); got != "" {
			t.Errorf("a peer with no backoff reader was held: %q", got)
		}
		if out := warned.String(); !strings.Contains(out, "startup backoff") || !strings.Contains(out, "no backoff reader configured") {
			t.Errorf("warning = %q, want one naming the unanswered backoff question", out)
		}
	})

	t.Run("readable inputs stay silent", func(t *testing.T) {
		t.Parallel()
		var warned bytes.Buffer
		knobs := specHoldKnobs{MaxPriority: 2, ShapeGate: specdispatch.ShapeGateOff, Warn: &warned}
		knobs.Backoff = func(string) string { return "" }

		if got := specPeerHeldFrom(beadsfake.New(), knobs, peer, nil); got != "" {
			t.Errorf("a clean peer was held: %q", got)
		}
		if warned.Len() != 0 {
			t.Errorf("a clean read warned: %q", warned.String())
		}
	})
}

// TestSpecHoldKnobsWarnWriter: a knob set built without a writer still reports
// an unanswered question, because the answer it falls back to — "not held" —
// otherwise fails open in silence.
func TestSpecHoldKnobsWarnWriter(t *testing.T) {
	t.Parallel()
	var sink bytes.Buffer
	if got := (specHoldKnobs{Warn: &sink}).warnWriter(); got != &sink {
		t.Errorf("warnWriter() = %v, want the knob set's own writer", got)
	}
	if got := (specHoldKnobs{}).warnWriter(); got != specHoldWarn {
		t.Errorf("warnWriter() with no writer = %v, want the package's stderr writer", got)
	}
}

func TestSpecBudgetFromSeatMap(t *testing.T) {
	t.Parallel()
	ts := config.NewTownSettings()
	ts.PolecatPool = &config.PolecatPool{
		Timezone:    "UTC",
		MinSpawnGap: "4m",
		Seats: map[string]config.SeatConfig{
			"claude-sonnet":  {Cap: 3},
			"claude-haiku":   {Cap: 2},
			"deepseek-flash": {Cap: 3, Closed: "20:00-08:00"},
		},
	}
	known := func(string) bool { return true }
	night := time.Date(2026, 10, 19, 21, 0, 0, 0, time.UTC)
	b, err := specBudgetFromSeats(ts, night, known)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Seats) != 3 || b.MinSpawnGap != 4*time.Minute {
		t.Fatalf("budget = %+v", b)
	}
	// Seats come in the loader's order, and only the shut one is closed.
	if got := b.Picture(); got != "claude-haiku 0/2, claude-sonnet 0/3, deepseek-flash 0/3 (closed until 08:00)" {
		t.Fatalf("picture = %q", got)
	}
	// A closed seat still counts its live polecats.
	b.SetLive(map[string]int{"deepseek-flash": 2})
	if flash := b.Seats[2]; flash.Window == nil || !flash.Window.Closed(night) || flash.Live != 2 || flash.FreeAt(night) {
		t.Fatalf("flash = %+v", flash)
	}

	day := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	b, err = specBudgetFromSeats(ts, day, known)
	if err != nil {
		t.Fatal(err)
	}
	if b.Seats[2].Window == nil || b.Seats[2].Window.Closed(day) || !b.Seats[2].FreeAt(day) {
		t.Fatalf("flash at noon = %+v, want open", b.Seats[2])
	}
}

// A seat's pinned_only mark reaches the tick's budget, so the dispatcher's
// unlabelled draw passes it over; a map that never sets the key leaves every
// seat unmarked.
func TestSpecBudgetFromSeatMapCarriesPinnedOnly(t *testing.T) {
	t.Parallel()
	ts := config.NewTownSettings()
	ts.PolecatPool = &config.PolecatPool{
		Timezone: "UTC",
		Seats: map[string]config.SeatConfig{
			"claude-sonnet":  {Cap: 2},
			"deepseek-flash": {Cap: 1, PinnedOnly: true},
		},
	}
	known := func(string) bool { return true }
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	b, err := specBudgetFromSeats(ts, now, known)
	if err != nil {
		t.Fatal(err)
	}
	pinned := map[string]bool{}
	for _, s := range b.Seats {
		pinned[s.Agent] = s.PinnedOnly
	}
	if len(b.Seats) != 2 || !pinned["deepseek-flash"] || pinned["claude-sonnet"] {
		t.Fatalf("pinned_only by seat = %v, want deepseek-flash only", pinned)
	}

	ts.PolecatPool.Seats["deepseek-flash"] = config.SeatConfig{Cap: 1}
	b, err = specBudgetFromSeats(ts, now, known)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range b.Seats {
		if s.PinnedOnly {
			t.Fatalf("seat %s is pinned-only with no pinned_only key", s.Agent)
		}
	}
}

// The tick's budget is built from one clock read, but the choice runs on a
// later one: a tick that starts at 19:59:58 on a seat whose window shuts at
// 20:00 must not sling onto it when the board read and the pre-sling holds
// carry the choice past the boundary.
func TestSpecDispatchRechecksTheSeatWindow(t *testing.T) {
	t.Parallel()
	ts := config.NewTownSettings()
	ts.PolecatPool = &config.PolecatPool{
		Timezone: "UTC",
		Seats:    map[string]config.SeatConfig{"deepseek-flash": {Cap: 2, Closed: "20:00-08:00"}},
	}
	start := time.Date(2026, 10, 19, 19, 59, 58, 0, time.UTC)
	budget, err := specBudgetFromSeats(ts, start, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if !budget.Seats[0].FreeAt(start) {
		t.Fatalf("at the tick's start the flash seat = %+v, want open", budget.Seats[0])
	}

	f := newFakeSpecTown(cleanSpec("gt-seat", 2, "2026-09-29T10:00:00Z"))
	env := f.env()
	env.Budget = budget
	// The tick's clock advances a second on every read, so the reads before the
	// choice carry it across the boundary: the picture and the revert check run
	// at 19:59:58 and 19:59:59, and the choice runs at 20:00:00. Only a clock
	// re-read at the choice sees the window shut.
	now := start
	env.Now = func() time.Time {
		t := now
		now = now.Add(time.Second)
		return t
	}
	r := runSpecDispatchCycle(env)

	if len(f.slung) != 0 {
		t.Fatalf("slung %v onto a seat shut before the choice, want a skip", f.slung)
	}
	found := false
	for _, skip := range r.Skipped {
		if skip.Bead == "gt-seat" && strings.Contains(skip.Line, "closed until 08:00") {
			found = true
		}
	}
	if !found {
		t.Fatalf("skipped = %+v, want the seat named closed", r.Skipped)
	}
}

// The window is read in polecat_pool.timezone and the picture shows the opening
// in that zone's wall clock, whatever zone the tick's clock is in.
func TestSpecBudgetFromSeatMapShowsTheWindowInThePoolTimezone(t *testing.T) {
	t.Parallel()
	known := func(string) bool { return true }
	for _, tc := range []struct {
		name, zone string
		now        time.Time
		closed     bool
		picture    string
	}{
		{
			// 03:00 UTC is 23:00 the evening before in New York (UTC-4): shut.
			name: "west of UTC, shut", zone: "America/New_York",
			now:     time.Date(2026, 10, 19, 3, 0, 0, 0, time.UTC),
			closed:  true,
			picture: "deepseek-flash 0/3 (closed until 08:00)",
		},
		{
			// 03:00 UTC is 12:00 in Tokyo (UTC+9): open, though 03:00 UTC is
			// inside 20:00-08:00 read as UTC.
			name: "east of UTC, open", zone: "Asia/Tokyo",
			now:     time.Date(2026, 10, 19, 3, 0, 0, 0, time.UTC),
			closed:  false,
			picture: "deepseek-flash 0/3",
		},
		{
			// 12:00 UTC is 21:00 in Tokyo: shut, though noon UTC is open read as UTC.
			name: "east of UTC, shut", zone: "Asia/Tokyo",
			now:     time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC),
			closed:  true,
			picture: "deepseek-flash 0/3 (closed until 08:00)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ts := config.NewTownSettings()
			ts.PolecatPool = &config.PolecatPool{
				Timezone: tc.zone,
				Seats:    map[string]config.SeatConfig{"deepseek-flash": {Cap: 3, Closed: "20:00-08:00"}},
			}
			b, err := specBudgetFromSeats(ts, tc.now, known)
			if err != nil {
				t.Fatal(err)
			}
			if got := b.Seats[0].Window != nil && b.Seats[0].Window.Closed(tc.now); got != tc.closed {
				t.Errorf("Closed at the tick = %v, want %v", got, tc.closed)
			}
			if got := b.Picture(); got != tc.picture {
				t.Errorf("picture = %q, want %q", got, tc.picture)
			}
		})
	}
}

func TestSpecBudgetFromSeatMapRejectsWhatTheLoaderRejects(t *testing.T) {
	t.Parallel()
	ts := config.NewTownSettings()
	ts.PolecatPool = &config.PolecatPool{Seats: map[string]config.SeatConfig{"nope": {Cap: 1}}}
	_, err := specBudgetFromSeats(ts, time.Now(), config.AgentResolver("", ts))
	if err == nil || !strings.Contains(err.Error(), "polecat_pool.seats.nope") {
		t.Fatalf("err = %v, want the loader's message naming the seat", err)
	}
}

// The seat map is the whole list: the tick's budget names the agents the map
// holds, and a map emptied of its seats leaves the dispatcher with none rather
// than a default agent to spend.
func TestSpecBudgetForIsTheSeatMapAlone(t *testing.T) {
	t.Parallel()
	ts := specSeatTown(map[string]config.SeatConfig{"claude-haiku": {Cap: 1}})
	got, err := specBudgetFor("", ts, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got.Picture() != "claude-haiku 0/1" {
		t.Fatalf("picture = %q", got.Picture())
	}

	ts.PolecatPool.Seats = nil
	got, err = specBudgetFor("", ts, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got.Picture() != "no seats" {
		t.Fatalf("an emptied map = %q, want no seats", got.Picture())
	}
}

// A polecat that records no agent is listed in the tick's notices, sorted, so
// the operator sees which sessions fill no seat. A roster with none
// says nothing.
func TestSpecDispatchNoticesPolecatsWithNoRecordedAgent(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-plain", 1, "2026-09-29T10:00:00Z"))
	f.roster = specRoster{
		Live:       map[string]int{config.UnknownSeatAgent: 2},
		Unrecorded: []string{"pearl", "onyx"},
	}
	r := runSpecDispatchCycle(f.env())
	if len(r.Notices) != 1 ||
		!strings.Contains(r.Notices[0], "2 polecat(s) record no agent") ||
		!strings.Contains(r.Notices[0], "onyx, pearl") {
		t.Fatalf("notices = %v, want one naming the two polecats, sorted", r.Notices)
	}

	f = newFakeSpecTown(cleanSpec("gt-plain", 1, "2026-09-29T10:00:00Z"))
	f.roster = specRoster{Live: map[string]int{"claude-sonnet": 1}}
	if r := runSpecDispatchCycle(f.env()); len(r.Notices) != 0 {
		t.Fatalf("notices = %v, want none when every polecat records its agent", r.Notices)
	}
}

// TestSpecRosterFrom_ParkedStaleSeatIsListedNotCounted is gt-t7k92 on the
// roster: a released parked seat is not in Live, and the page names it next to
// the dead-hooked seat that still is.
func TestSpecRosterFrom_ParkedStaleSeatIsListedNotCounted(t *testing.T) {
	t.Parallel()
	ts := config.NewTownSettings()
	ts.PolecatPool = &config.PolecatPool{Seats: map[string]config.SeatConfig{"deepseek-flash": {Cap: 3}}}
	sessions := []poolSession{
		{name: "live/ember", agent: "deepseek-flash"},
		{name: "dead/gastown/jade", agent: "deepseek-flash", deadHooked: true},
		{name: "dead/gastown/mariner", agent: "deepseek-flash", parkedStale: true},
	}
	r := specRosterFrom(sessions, ts)
	if r.Live["deepseek-flash"] != 2 || r.DeadHooked["deepseek-flash"] != 1 || r.ParkedStale["deepseek-flash"] != 1 {
		t.Fatalf("roster = live %v, dead-hooked %v, parked-stale %v, want 2, 1 and 1", r.Live, r.DeadHooked, r.ParkedStale)
	}
	live := poolShowLive{live: r.Live, dead: r.DeadHooked, parked: r.ParkedStale, parkedTotal: 1, total: 2, ok: true}
	text := live.seatCount("deepseek-flash", 3)
	for _, want := range []string{"2/3", "(1 live + 1 with no session)", "(1 parked-stale)"} {
		if !strings.Contains(text, want) {
			t.Errorf("seat count %q does not contain %q", text, want)
		}
	}
	cap := 3
	if total := live.totalCount(&cap); total != "2/3 (1 parked-stale)" {
		t.Errorf("total count = %q, want %q", total, "2/3 (1 parked-stale)")
	}
	live.parkedTotal = 0
	if total := live.totalCount(&cap); total != "2/3" {
		t.Errorf("total count with nothing released = %q, want %q", total, "2/3")
	}
}

// TestSpecHoldFilesHonorsTheReadOnlyMarkerThroughTheRealExtraction drives the
// call shape the dispatcher uses: refs extracted from the bead's fields, then
// specHoldFiles with the text those refs carry. A path marked (read-only) at
// every mention drops out of the hold; the same path unmarked, or marked at
// only one of two mentions, stays held.
func TestSpecHoldFilesHonorsTheReadOnlyMarkerThroughTheRealExtraction(t *testing.T) {
	t.Parallel()
	const work, shared = "internal/foo/foo.go", "internal/bar/shared.go"
	body := func(constraints string) string {
		return "## Goal\nChange the thing.\n\n## Constraints\n" + constraints + "\n\n## Out of scope\nNothing.\n"
	}
	tests := []struct {
		name        string
		constraints string
		notes       string
		want        []string
	}{
		{"marked path drops out", "Change " + work + ". Reads " + shared + " (read-only).", "", []string{work}},
		{"unmarked path stays held", "Change " + work + ". Reads " + shared + ".", "", []string{shared, work}},
		{"a second mention without the marker keeps it held", "Change " + work + ". Reads " + shared + " (read-only).", "Also edits " + shared + ".", []string{shared, work}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			description := body(tc.constraints)
			refs := extractOverlapRefs("a bead", description, "", tc.notes)
			got := specHoldFiles(refs.Files, description, refs.Text)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("specHoldFiles = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSpecHoldReadOnlyMarkerReadsEveryTextField drives the marker through the
// two production hold sites — heldBeadFrom for a seat's held bead and
// specPeerHeldBySeat for the guard's peer question — with a path marked
// (read-only) in each text field the
// refs are extracted from. A site that stops passing its text, or an extraction
// that stops reading a field, leaves the path held and turns that subtest red;
// its unmarked twin shows the pair would otherwise hold.
func TestSpecHoldReadOnlyMarkerReadsEveryTextField(t *testing.T) {
	t.Parallel()
	const shared = "internal/cmd/spec.go"
	const seat = "gastown/polecats/capable"

	type fields struct{ title, description, design, notes string }
	// named is a bead that names shared in field, with the marker when marked
	// is set. The description keeps a parsed, non-empty Constraints section:
	// specHoldFiles reads the marker only where one exists.
	named := func(field string, marked bool) fields {
		f := fields{
			title:       "Work on the thing",
			description: "## Goal\nChange the thing.\n\n## Constraints\nTouch nothing else.\n",
			design:      "Root cause: a stale read.",
			notes:       "No notes yet.",
		}
		mention := "Read " + shared
		if marked {
			mention += " (read-only)"
		}
		mention += " first."
		switch field {
		case "title":
			f.title += "; " + mention
		case "description":
			f.description += "\n" + mention + "\n"
		case "design":
			f.design += " " + mention
		case "notes":
			f.notes += " " + mention
		}
		return f
	}
	// twoBeads reduces both beads through the production pool builder, so the
	// refs and the text each site reads come from the extraction the
	// dispatcher's own reads use, not from fields this test fills in.
	twoBeads := func(t *testing.T, held, peer fields) []duplicateCandidate {
		t.Helper()
		db := beadsfake.New()
		db.Seed(beads.Issue{ID: "gt-held", Status: beads.StatusHooked, Assignee: seat, Priority: 2,
			Title: held.title, Description: held.description, Design: held.design, Notes: held.notes})
		db.Seed(beads.Issue{ID: "gt-peer", Status: beads.StatusHooked, Priority: 2,
			Title: peer.title, Description: peer.description, Design: peer.design, Notes: peer.notes})
		got, err := listDuplicateCandidates(db, func(string, error) {}, t.TempDir(), []string{beads.StatusHooked}, time.Time{})
		if err != nil {
			t.Fatalf("listDuplicateCandidates: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("pool = %+v, want both beads", got)
		}
		return got
	}
	fromPool := func(t *testing.T, pool []duplicateCandidate, id string) duplicateCandidate {
		t.Helper()
		for _, c := range pool {
			if c.ID == id {
				return c
			}
		}
		t.Fatalf("pool %+v has no %s", pool, id)
		return duplicateCandidate{}
	}
	holds := func(paths []string) bool { return slices.Contains(paths, shared) }

	sites := []struct {
		name  string
		stays func(t *testing.T, field string, marked bool) bool
	}{
		{
			name: "heldBeadFrom",
			stays: func(t *testing.T, field string, marked bool) bool {
				t.Helper()
				held, ok := heldBeadFrom(fromPool(t, twoBeads(t, named(field, marked), named(field, false)), "gt-held"))
				if !ok {
					t.Fatal("heldBeadFrom refused a bead a polecat seat holds")
				}
				return holds(held.Paths)
			},
		},
		{
			name: "specPeerHeldBySeat/peer marks",
			stays: func(t *testing.T, field string, marked bool) bool {
				t.Helper()
				pool := twoBeads(t, named(field, false), named(field, marked))
				return specPeerHeldBySeat(fromPool(t, pool, "gt-peer"), pool) != ""
			},
		},
		{
			name: "specPeerHeldBySeat/held marks",
			stays: func(t *testing.T, field string, marked bool) bool {
				t.Helper()
				pool := twoBeads(t, named(field, marked), named(field, false))
				return specPeerHeldBySeat(fromPool(t, pool, "gt-peer"), pool) != ""
			},
		},
	}
	for _, site := range sites {
		for _, field := range []string{"title", "description", "design", "notes"} {
			t.Run(site.name+"/"+field+"/marked", func(t *testing.T) {
				t.Parallel()
				if site.stays(t, field, true) {
					t.Errorf("%s marked (read-only) in the %s still holds at %s", shared, field, site.name)
				}
			})
			t.Run(site.name+"/"+field+"/unmarked", func(t *testing.T) {
				t.Parallel()
				if !site.stays(t, field, false) {
					t.Errorf("%s named without the marker does not hold at %s, so the marked case proves nothing", shared, site.name)
				}
			})
		}
	}
}

// Two open beads that name one test and one file both dispatch in one tick: the
// tick holds neither for the other, and says nothing about a hold or a
// deferral. Landings are serial per rig and a rebase conflict costs a bounce, so
// the overlap is not worth an idle seat.
func TestSpecDispatchSlingsEveryBeadOfAnOverlappingCluster(t *testing.T) {
	t.Parallel()
	cluster := func(id, created string) specdispatch.Spec {
		s := cleanSpec(id, 2, created)
		s.Title = "host rehearsal: the red tier sweep fails (TestHostRehearsal)"
		s.Description = specTestDescription + "\n\nThe fix lands in internal/cmd/spec.go.\n"
		return s
	}
	f := newFakeSpecTown(
		cluster("gt-first", "2026-10-25T18:40:00Z"),
		cluster("gt-second", "2026-10-25T18:41:00Z"),
	)
	env := f.env()
	env.PerTick = 2
	r := runSpecDispatchCycle(env)

	slung := map[string]bool{}
	for _, id := range f.slung {
		slung[id] = true
	}
	if len(f.slung) != 2 || !slung["gt-first"] || !slung["gt-second"] {
		t.Fatalf("slung %v, want both beads of the overlapping cluster in one tick; report %+v", f.slung, r)
	}
	if len(r.Skipped) != 0 || len(r.Deferred) != 0 {
		t.Fatalf("skipped = %+v, deferred = %+v; want no hold or deferral line", r.Skipped, r.Deferred)
	}
}

// The spec dispatcher's sling admits a content overlap instead of refusing it,
// because the tick slings every ready bead it reaches. The manual
// sling never builds these params, so it keeps the refusal.
func TestSpecSlingParamsAdmitOverlap(t *testing.T) {
	t.Parallel()
	c := specCandidate{Spec: specdispatch.Spec{ID: "gt-a"}, Rig: "gastown"}
	p := specSlingParams("/town", "/town/gastown/.beads", "mol-polecat-work", c, "", specdispatch.SeatChoice{Agent: "gastown/polecats/capable"})
	if !p.AdmitOverlap {
		t.Fatal("the spec dispatcher's sling params do not admit a content overlap")
	}
}

// The tick's params reach the decision through sling.Run, not a fake: the
// overlap that refused a manual sling hooks the bead once the dispatcher's
// params carry it. Clearing AdmitOverlap on the same
// params brings the refusal back, so the flag is what the engine acts on.
func TestSpecSlingParamsDriveSlingRunPastAContentOverlap(t *testing.T) {
	t.Parallel()
	const beadID = "gt-overlap"
	// A bead hooked to a working seat, sharing the candidate's test: the
	// overlap Blocking refuses whoever the candidate is.
	overlap := func(string, string, *beadInfo) (*duplicateCandidate, []duplicateMatch, error) {
		return &duplicateCandidate{ID: beadID, Status: "open", Priority: 2},
			[]duplicateMatch{{
				Bead:        duplicateCandidate{ID: "gt-seat", Status: "hooked"},
				SharedTests: []string{"TestHostRehearsal"},
			}}, nil
	}
	for _, tc := range []struct {
		name        string
		admit       bool
		wantRefused bool
	}{
		{"the tick's params admit the overlap", true, false},
		{"the same sling without AdmitOverlap is refused", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSlingHarness(t)
			h.addBead(beadID, beadInfo{Status: "open", Title: "the red tier sweep fails (TestHostRehearsal)"})
			h.run.slingDeps.checkDuplicates = overlap

			townRoot := t.TempDir()
			params := specSlingParams(townRoot, filepath.Join(townRoot, "gastown", ".beads"), "mol-polecat-work",
				specCandidate{Spec: specdispatch.Spec{ID: beadID}, Rig: "gastown"}, "",
				specdispatch.SeatChoice{Agent: "gastown/polecats/frost"})
			// A manual sling builds its own params and leaves the flag zero;
			// the tick's are used as specSlingParams made them.
			if !tc.admit {
				params.AdmitOverlap = false
			}

			_, err := sling.Run(context.Background(), h.run.slingDeps.engineDeps(), params)

			if refused := errors.Is(err, sling.ErrDuplicateContent); refused != tc.wantRefused {
				t.Fatalf("refused = %v (err %v), want %v", refused, err, tc.wantRefused)
			}
			bead := h.bead(beadID)
			if bead == nil {
				t.Fatalf("the sling lost the bead %s", beadID)
			}
			if hooked := bead.Status == "hooked"; hooked == tc.wantRefused {
				t.Fatalf("bead %s is %q after the sling, want hooked = %v", beadID, bead.Status, !tc.wantRefused)
			}
		})
	}
}

// skipSeamRigs builds a town with four rigs and returns it with a board that
// counts each rig's read, safe if the rigs are ever read concurrently.
func skipSeamRigs(t *testing.T) (townRoot string, rigs map[string]config.RigEntry, board specBoard, reads func() map[string]int) {
	t.Helper()
	townRoot = specTown(t)
	rigs = map[string]config.RigEntry{"gastown": {}, "beads": {}, "gorge": {}, "longeye": {}}
	data, err := json.Marshal(&config.RigsConfig{Version: 1, Rigs: rigs})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	for name := range rigs {
		if err := os.MkdirAll(filepath.Join(townRoot, name, ".beads", "dolt"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	read := map[string]int{}
	board = func(rigPath string) ([]*beads.Issue, error) {
		mu.Lock()
		defer mu.Unlock()
		read[filepath.Base(rigPath)]++
		return nil, nil
	}
	reads = func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]int, len(read))
		for k, v := range read {
			out[k] = v
		}
		return out
	}
	return townRoot, rigs, board, reads
}

// TestTickEffSkipNilReadsAllRigs: with skip nil the read still reads every rig
// in the registry, as it did before the quiet-rig seam.
func TestTickEffSkipNilReadsAllRigs(t *testing.T) {
	t.Parallel()
	townRoot, rigs, board, reads := skipSeamRigs(t)
	notDocked := func(string, string) (bool, string) { return false, "" }

	got := specCandidatesRetrying(townRoot, 2, board, notDocked, nil, nil)
	if len(got.Errors) != 0 {
		t.Fatalf("Errors = %v, want none", got.Errors)
	}
	read := reads()
	for name := range rigs {
		if read[name] != 1 {
			t.Errorf("rig %s read %d time(s), want 1 (reads = %v)", name, read[name], read)
		}
	}
}

// skipRigStore is one rig's bead store for the skip seam: its ready rows are the
// rig's board, and each split-list read and each full-bead re-read of the rig is
// counted under its name.
type skipRigStore struct {
	beads.Client
	rig   string
	ready []*beads.Issue
	reads *skipRigReads
}

// skipRigReads counts the split-held list reads and the duplicate (full-bead
// re-read) reads each rig gets.
type skipRigReads struct {
	mu     sync.Mutex
	split  map[string]int
	detail map[string]int
}

func (r *skipRigReads) count(m map[string]int, rig string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m[rig]++
}

func (s *skipRigStore) ReadyFiltered(beads.ReadyOptions) ([]*beads.Issue, error) {
	return s.ready, nil
}

func (s *skipRigStore) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	if opts.Label == specdispatch.SplitLabel {
		s.reads.count(s.reads.split, s.rig)
	}
	return nil, nil
}

func (s *skipRigStore) ShowMultiple([]string) (map[string]*beads.Issue, error) {
	s.reads.count(s.reads.detail, s.rig)
	out := make(map[string]*beads.Issue, len(s.ready))
	for _, issue := range s.ready {
		out[issue.ID] = issue
	}
	return out, nil
}

// TestTickEffSkippedRigsAreNotRead: with skip true for two of four rigs, the
// production board read (the ready rows and the split-held list) and the
// candidates' full-bead re-read run for the other two only. The skipped rigs get
// neither the split-held read nor the duplicate read.
func TestTickEffSkippedRigsAreNotRead(t *testing.T) {
	t.Parallel()
	townRoot, _, _, _ := skipSeamRigs(t)
	reads := &skipRigReads{split: map[string]int{}, detail: map[string]int{}}
	stores := map[string]*skipRigStore{}
	for _, rig := range []string{"gastown", "beads", "gorge", "longeye"} {
		ready := []*beads.Issue{{ID: rig + "-task", Title: "a task", Type: "task", Status: "open", Priority: 1}}
		stores[rig] = &skipRigStore{rig: rig, ready: ready, reads: reads}
	}
	board := func(rigPath string) ([]*beads.Issue, error) {
		return specReadyBoardFrom(stores[filepath.Base(rigPath)])
	}
	storeFor := func(rig string) beads.Client { return stores[rig] }
	notDocked := func(string, string) (bool, string) { return false, "" }
	skip := func(rig string) bool { return rig == "gastown" || rig == "beads" }

	got := specBoardDetails(nil, storeFor, specCandidatesRetrying(townRoot, 2, board, notDocked, nil, skip), nil)
	if len(got.Errors) != 0 {
		t.Fatalf("Errors = %v, want none", got.Errors)
	}
	for _, rig := range []string{"gastown", "beads"} {
		if reads.split[rig] != 0 || reads.detail[rig] != 0 {
			t.Errorf("skipped rig %s: %d split-held read(s) and %d duplicate read(s), want none (split = %v, detail = %v)",
				rig, reads.split[rig], reads.detail[rig], reads.split, reads.detail)
		}
	}
	for _, rig := range []string{"gorge", "longeye"} {
		if reads.split[rig] != 1 || reads.detail[rig] != 1 {
			t.Errorf("rig %s: %d split-held read(s) and %d duplicate read(s), want 1 each (split = %v, detail = %v)",
				rig, reads.split[rig], reads.detail[rig], reads.split, reads.detail)
		}
	}
}

// TestTickEffSkippedRigsGetNoReadyRead: with skip true for two of four rigs,
// only the other two get a ready read; the skipped rigs' boards are never asked
// for.
func TestTickEffSkippedRigsGetNoReadyRead(t *testing.T) {
	t.Parallel()
	townRoot, _, board, reads := skipSeamRigs(t)
	notDocked := func(string, string) (bool, string) { return false, "" }
	skip := func(rig string) bool { return rig == "gastown" || rig == "beads" }

	got := specCandidatesRetrying(townRoot, 2, board, notDocked, nil, skip)
	if len(got.Errors) != 0 {
		t.Fatalf("Errors = %v, want none", got.Errors)
	}
	read := reads()
	for _, rig := range []string{"gastown", "beads"} {
		if read[rig] != 0 {
			t.Errorf("skipped rig %s read %d time(s), want no ready read (reads = %v)", rig, read[rig], read)
		}
	}
	for _, rig := range []string{"gorge", "longeye"} {
		if read[rig] != 1 {
			t.Errorf("rig %s read %d time(s), want 1 (reads = %v)", rig, read[rig], read)
		}
	}
}

// TestTickEffSkippedRigsAreNoticed: with skip true for two of four rigs, the read
// logs one notice naming the count, 2, and still returns the candidates of the
// two rigs it read. A skipped read must never pass in silence.
func TestTickEffSkippedRigsAreNoticed(t *testing.T) {
	t.Parallel()
	townRoot, _, _, _ := skipSeamRigs(t)
	board := func(rigPath string) ([]*beads.Issue, error) {
		rig := filepath.Base(rigPath)
		return []*beads.Issue{{ID: rig + "-task", Title: "a task", Type: "task", Status: "open", Priority: 1}}, nil
	}
	notDocked := func(string, string) (bool, string) { return false, "" }
	skip := func(rig string) bool { return rig == "gastown" || rig == "beads" }

	got := specCandidatesRetrying(townRoot, 2, board, notDocked, nil, skip)
	if len(got.Errors) != 0 {
		t.Fatalf("Errors = %v, want none", got.Errors)
	}
	var notices []string
	for _, n := range got.Notices {
		if strings.Contains(n, "skipped") {
			notices = append(notices, n)
		}
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "2") {
		t.Fatalf("skip notices = %q, want exactly one naming the count 2", notices)
	}
	ids := map[string]bool{}
	for _, c := range got.Candidates {
		ids[c.Spec.ID] = true
	}
	if len(got.Candidates) != 2 || !ids["gorge-task"] || !ids["longeye-task"] {
		t.Errorf("Candidates = %v, want the gorge and longeye candidates", ids)
	}
}

// TestTickEffNoSkipNoSkipNotice: with skip nil, or a skip that answers false for
// every rig, the read logs no skip notice, so the notice never claims a rig the
// tick read was skipped.
func TestTickEffNoSkipNoSkipNotice(t *testing.T) {
	t.Parallel()
	townRoot, _, board, _ := skipSeamRigs(t)
	notDocked := func(string, string) (bool, string) { return false, "" }
	noneSkipped := func(string) bool { return false }

	for name, skip := range map[string]func(string) bool{"nil": nil, "all false": noneSkipped} {
		got := specCandidatesRetrying(townRoot, 2, board, notDocked, nil, skip)
		for _, n := range got.Notices {
			if strings.Contains(n, "skipped") {
				t.Errorf("skip %s: notice %q, want none", name, n)
			}
		}
	}
}

// TestTickEffQuietSkip: quietSkip answers the quiet-rig memory over the tick's
// hashes. With no hashes, or no memory, it returns nil so every rig is read.
// Otherwise the skip is true only for a rig the memory calls quiet under heads.
func TestTickEffQuietSkip(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	stored := beadsql.RigHash{Head: "h1", Working: "w1"}
	memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
	memory.noteRigRead("gt", stored, base, 0)
	now := base.Add(time.Minute)

	t.Run("nil heads reads every rig", func(t *testing.T) {
		if quietSkip(memory, nil, now) != nil {
			t.Error("quietSkip with nil heads returned a skip, want nil so every rig is read")
		}
	})
	t.Run("nil memory reads every rig", func(t *testing.T) {
		if quietSkip(nil, map[string]beadsql.RigHash{"gt": stored}, now) != nil {
			t.Error("quietSkip with nil memory returned a skip, want nil so every rig is read")
		}
	})

	cases := []struct {
		name  string
		rig   string
		heads map[string]beadsql.RigHash
		want  bool
	}{
		{"quiet rig is skipped", "gt", map[string]beadsql.RigHash{"gt": stored}, true},
		{"changed rig is read", "gt", map[string]beadsql.RigHash{"gt": {Head: "h2", Working: "w1"}}, false},
		{"rig absent from heads is read", "gt", map[string]beadsql.RigHash{"be": stored}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			skip := quietSkip(memory, tc.heads, now)
			if skip == nil {
				t.Fatal("quietSkip returned nil for non-nil heads and memory, want a skip")
			}
			if got := skip(tc.rig); got != tc.want {
				t.Errorf("skip(%q) = %v, want %v", tc.rig, got, tc.want)
			}
		})
	}
}

// TestTickEffHeadsRead: specTickHeads reads the rigs' hashes once through a
// store that answers SQLCSV. A readable store gives the hashes with no log line.
// A failing read gives nil and the unreadable line, so the tick reads every rig.
// A store without SQLCSV gives nil with no line.
func TestTickEffHeadsRead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	dir := filepath.Join(town, "gastown", ".beads")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(`{"dolt_database":"gt"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rigs := []string{"gastown"}

	cases := []struct {
		name     string
		store    any
		want     map[string]beadsql.RigHash
		wantLogs []string
	}{
		{
			name: "readable store gives the hashes",
			store: sqlReaderFunc(func(beadsql.Query) ([][]string, error) {
				return [][]string{{"gt_head", "gt_working"}, {"g1", "g2"}}, nil
			}),
			want: map[string]beadsql.RigHash{"gastown": {Head: "g1", Working: "g2"}},
		},
		{
			name: "failing read gives nil and the unreadable line",
			store: sqlReaderFunc(func(beadsql.Query) ([][]string, error) {
				return nil, errors.New("connection refused")
			}),
			wantLogs: []string{"rig heads unreadable: connection refused; reading every rig"},
		},
		{
			name:  "store without SQLCSV gives nil and no line",
			store: struct{}{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs []string
			logf := func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			}
			got := specTickHeads(town, rigs, tc.store, logf)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("specTickHeads = %v, want %v", got, tc.want)
			}
			if !reflect.DeepEqual(logs, tc.wantLogs) {
				t.Errorf("log lines = %q, want %q", logs, tc.wantLogs)
			}
		})
	}
}

// TestTickEffQuietWiring drives the board closure the tick builds (specTickBoard,
// the one runSpecDispatchAtWith calls) over a counting hashes store and a counting
// ready board: two board reads in one tick read the hashes once, and a rig the
// memory calls quiet under those hashes gets no ready read. The other
// rig is read once: its empty answer is recorded, so the second read finds it quiet
// too.
func TestTickEffQuietWiring(t *testing.T) {
	t.Parallel()
	town := quietWiringTown(t)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
	memory.noteRigRead("gastown", beadsql.RigHash{Head: "g1", Working: "g2"}, now.Add(-time.Minute), 0)
	store := &sqlChildrenClient{records: [][]string{{"be_head", "be_working", "gt_head", "gt_working"}, {"b1", "b2", "g1", "g2"}}}
	var mu sync.Mutex
	ready := map[string]int{}
	board := specTickBoard(specTickBoardDeps{
		townRoot:    town,
		maxPriority: 2,
		reads:       newSpecTickReads(),
		ready: func(rigPath string) ([]*beads.Issue, error) {
			mu.Lock()
			defer mu.Unlock()
			ready[filepath.Base(rigPath)]++
			return nil, nil
		},
		rigStatus:   func(string, string) (bool, string) { return false, "" },
		heads:       specTickHeadsHold(town, []string{"beads", "gastown"}, slingStores{pinned: func(string) slingStore { return store }}, func(string, ...any) {}),
		memory:      memory,
		now:         func() time.Time { return now },
		detailStore: func(string) beads.Client { return nil },
	})

	for i := 0; i < 2; i++ {
		if got := board(nil, nil, nil); len(got.Errors) != 0 {
			t.Fatalf("board read %d: Errors = %v, want none", i+1, got.Errors)
		}
	}
	if store.sql != 1 {
		t.Errorf("the tick read the hashes %d times across two board reads, want 1", store.sql)
	}
	mu.Lock()
	defer mu.Unlock()
	if ready["gastown"] != 0 {
		t.Errorf("the quiet rig gastown got %d ready read(s), want 0 (reads = %v)", ready["gastown"], ready)
	}
	if ready["beads"] != 1 {
		t.Errorf("the rig beads got %d ready read(s) over two board reads, want 1: an empty answer makes it quiet (reads = %v)", ready["beads"], ready)
	}
}

// quietWiringTown is the town the quiet-wiring tests drive: rigs gastown (db gt) and beads (db be).
func quietWiringTown(t *testing.T) string {
	t.Helper()
	town := specTown(t)
	rigs := map[string]config.RigEntry{"gastown": {}, "beads": {}}
	data, err := json.Marshal(&config.RigsConfig{Version: 1, Rigs: rigs})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, "mayor", "rigs.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	for rig, db := range map[string]string{"gastown": "gt", "beads": "be"} {
		dir := filepath.Join(town, rig, ".beads")
		if err := os.MkdirAll(filepath.Join(dir, "dolt"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(`{"dolt_database":"`+db+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return town
}

// A tick over a tracker rig reads its candidates and their children through the
// tracker board: the ready read feeds specTickBoard, the children read feeds
// specCandidateChildren, and both reads take the forms the tick passes, the rig
// root and the rig's beads directory. The holder keys the rig by its name, so
// the board is requested once for both forms, and no Dolt fallback (a bd read)
// is reached.
func TestSpecTickReadsATrackerRigThroughTheBoard(t *testing.T) {
	t.Parallel()
	town := specTownWithRigs(t, "gastown")
	writeRoutes(t, town, `{"prefix":"gt-","path":"gastown/mayor/rig","backend":"tracker"}`+"\n", false)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
	store := &fakeTrackerBoardStore{board: trackerclient.Board{
		Ready:    []*beads.Issue{{ID: "gt-a", Type: "task", Status: "open", Priority: 2}},
		Children: map[string][]*beads.Issue{"gt-a": {{ID: "gt-a.1", Status: "open"}}},
	}}
	ready, childrenRead := specTickReadersFor(town, func(string, string) (beads.Client, error) { return store, nil })
	var readyArgs, childrenDirs []string
	readyDep := func(rigPath string) ([]*beads.Issue, error) {
		readyArgs = append(readyArgs, rigPath)
		return ready(rigPath)
	}
	children := func(dir string, ids []string) (map[string][]*beads.Issue, error) {
		childrenDirs = append(childrenDirs, dir)
		return childrenRead(dir, ids)
	}
	reads := newSpecTickReads()
	board := specTickBoard(specTickBoardDeps{
		townRoot:    town,
		maxPriority: 2,
		reads:       reads,
		ready:       readyDep,
		rigStatus:   func(string, string) (bool, string) { return false, "" },
		heads: func() map[string]beadsql.RigHash {
			return map[string]beadsql.RigHash{"gastown": {Head: "g1", Working: "g2"}}
		},
		memory: memory,
		now:    func() time.Time { return now },
		detailStore: func(string) beads.Client {
			return blockedWiringStore{issues: map[string]*beads.Issue{"gt-a": {ID: "gt-a", Type: "task", Status: "open", Priority: 2}}}
		},
		rigs:    []string{"gastown"},
		blocked: func(string) ([]*beads.Issue, error) { return nil, nil },
	})
	read := board(nil, nil, nil)
	if len(read.Errors) != 0 {
		t.Fatalf("board Errors = %v, want none", read.Errors)
	}
	if len(read.Candidates) != 1 || read.Candidates[0].Spec.ID != "gt-a" {
		t.Fatalf("candidates = %+v, want the ready bead gt-a", read.Candidates)
	}
	rig := filepath.Join(town, "gastown")
	if want := []string{rig}; !reflect.DeepEqual(readyArgs, want) {
		t.Errorf("ready read args = %v, want the rig root %v", readyArgs, want)
	}
	beadsDir := filepath.Join(rig, "mayor", "rig")
	if got := resolveBeadDirFromTownRoot(town, "gt-a"); got != beadsDir {
		t.Fatalf("resolveBeadDirFromTownRoot(gt-a) = %q, want %q", got, beadsDir)
	}
	kids, err := specCandidateChildren(town, reads, read.Candidates, nil, children)("gt-a")
	if err != nil || len(kids) != 1 || kids[0].ID != "gt-a.1" {
		t.Errorf("children of gt-a = %v, %v; want gt-a.1 from the board", kids, err)
	}
	if want := []string{beadsDir}; !reflect.DeepEqual(childrenDirs, want) {
		t.Errorf("children read dirs = %v, want the candidate's beads directory %v", childrenDirs, want)
	}
	if store.calls != 1 || len(store.childrenOfCalls) != 0 {
		t.Errorf("DispatchBoard calls = %d, unkeyed ChildrenOf calls = %v; want 1 board call and none", store.calls, store.childrenOfCalls)
	}
}

// TestTickEffQuietWiringHashFailure: over a failing hashes read the tick holds no
// hashes, so the board closure's quiet answer skips no rig, even the one memory
// calls quiet, and the failed read is asked once per tick.
func TestTickEffQuietWiringHashFailure(t *testing.T) {
	t.Parallel()
	town := quietWiringTown(t)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
	memory.noteRigRead("gastown", beadsql.RigHash{Head: "g1", Working: "g2"}, now.Add(-time.Minute), 0)
	store := &sqlChildrenClient{sqlErr: errors.New("connection refused")}
	heads := specTickHeadsHold(town, []string{"beads", "gastown"}, slingStores{pinned: func(string) slingStore { return store }}, func(string, ...any) {})
	quiet := quietSkip(memory, heads(), now)
	for _, rig := range []string{"gastown", "beads"} {
		if quiet != nil && quiet(rig) {
			t.Errorf("the quiet answer skips %s after a failed hash read, want every rig read", rig)
		}
	}

	var mu sync.Mutex
	ready := map[string]int{}
	board := specTickBoard(specTickBoardDeps{
		townRoot:    town,
		maxPriority: 2,
		reads:       newSpecTickReads(),
		ready: func(rigPath string) ([]*beads.Issue, error) {
			mu.Lock()
			defer mu.Unlock()
			ready[filepath.Base(rigPath)]++
			return nil, nil
		},
		rigStatus:   func(string, string) (bool, string) { return false, "" },
		heads:       heads,
		memory:      memory,
		now:         func() time.Time { return now },
		detailStore: func(string) beads.Client { return nil },
	})
	for i := 0; i < 2; i++ {
		if got := board(nil, nil, nil); len(got.Errors) != 0 {
			t.Fatalf("board read %d: Errors = %v, want none", i+1, got.Errors)
		}
	}
	if store.sql != 1 {
		t.Errorf("the failed hash read was asked %d times across two board reads, want 1", store.sql)
	}
	mu.Lock()
	defer mu.Unlock()
	if ready["gastown"] != 2 || ready["beads"] != 2 {
		t.Errorf("ready reads over two board reads = %v, want 2 each: a failed hash read must skip no rig", ready)
	}
}

// TestTickEffQuietRecordsHeldHashes: the board closure records each rig's read
// with the hashes the tick held before any rig was read, not a fresh read after
// the rig's ready read. The hashes store answers differently on its second read,
// so a closure that fetched the hashes again after a rig was read would store the
// second answer; the memory must hold the first, and the change shows on the next
// tick.
func TestTickEffQuietRecordsHeldHashes(t *testing.T) {
	t.Parallel()
	town := quietWiringTown(t)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
	first := [][]string{{"be_head", "be_working", "gt_head", "gt_working"}, {"b1", "b2", "g1", "g2"}}
	second := [][]string{{"be_head", "be_working", "gt_head", "gt_working"}, {"b9", "b8", "g9", "g8"}}
	reads := 0
	store := sqlReaderFunc(func(beadsql.Query) ([][]string, error) {
		reads++
		if reads == 1 {
			return first, nil
		}
		return second, nil
	})
	board := specTickBoard(specTickBoardDeps{
		townRoot:    town,
		maxPriority: 2,
		reads:       newSpecTickReads(),
		ready:       func(string) ([]*beads.Issue, error) { return nil, nil },
		rigStatus:   func(string, string) (bool, string) { return false, "" },
		heads: func() map[string]beadsql.RigHash {
			return specTickHeads(town, []string{"beads", "gastown"}, store, func(string, ...any) {})
		},
		memory:      memory,
		now:         func() time.Time { return now },
		detailStore: func(string) beads.Client { return nil },
	})

	if got := board(nil, nil, nil); len(got.Errors) != 0 {
		t.Fatalf("board read: Errors = %v, want none", got.Errors)
	}

	// Both rigs are recorded with the hashes the tick held: the first answer.
	want := map[string]specRigRead{
		"gastown": {Head: "g1", Working: "g2", At: now},
		"beads":   {Head: "b1", Working: "b2", At: now},
	}
	memory.mu.Lock()
	defer memory.mu.Unlock()
	for rig, w := range want {
		got, ok := memory.rigs[rig]
		if !ok {
			t.Errorf("%s: no read recorded, want the held hashes", rig)
			continue
		}
		if got != w {
			t.Errorf("%s recorded %+v, want %+v: the hashes the tick held, not a fresh read", rig, got, w)
		}
	}
}

// TestTickEffQuietSecondTickEmptyRig: over the memory the first tick's own reads
// fill, a second tick built as the dispatcher builds its board — a fresh closure
// per tick — reads no rig whose ready board listed nothing. The first tick reads
// the rig once and records it; the second, over the same held hashes and a minute
// later, skips it, so its ready read still stands at one.
func TestTickEffQuietSecondTickEmptyRig(t *testing.T) {
	t.Parallel()
	town := quietWiringTown(t)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
	store := &sqlChildrenClient{records: [][]string{{"be_head", "be_working", "gt_head", "gt_working"}, {"b1", "b2", "g1", "g2"}}}
	var mu sync.Mutex
	ready := map[string]int{}
	runTick := func(at time.Time) {
		board := specTickBoard(specTickBoardDeps{
			townRoot:    town,
			maxPriority: 2,
			reads:       newSpecTickReads(),
			ready: func(rigPath string) ([]*beads.Issue, error) {
				mu.Lock()
				defer mu.Unlock()
				ready[filepath.Base(rigPath)]++
				return nil, nil
			},
			rigStatus: func(string, string) (bool, string) { return false, "" },
			heads: specTickHeadsHold(town, []string{"beads", "gastown"},
				slingStores{pinned: func(string) slingStore { return store }}, func(string, ...any) {}),
			memory:      memory,
			now:         func() time.Time { return at },
			detailStore: func(string) beads.Client { return nil },
		})
		if got := board(nil, nil, nil); len(got.Errors) != 0 {
			t.Fatalf("board read at %v: Errors = %v, want none", at, got.Errors)
		}
	}
	readsOf := func(rig string) int {
		mu.Lock()
		defer mu.Unlock()
		return ready[rig]
	}

	runTick(now)
	if got := readsOf("gastown"); got != 1 {
		t.Fatalf("the first tick read the empty rig gastown %d time(s), want 1", got)
	}

	runTick(now.Add(time.Minute))
	if got := readsOf("gastown"); got != 1 {
		mu.Lock()
		defer mu.Unlock()
		t.Errorf("the empty rig gastown got %d ready read(s) over two ticks, want 1: the second tick reads no rig its memory calls quiet under the held hashes (reads = %v)", got, ready)
	}
}

// TestTickEffQuietSecondTickLiveRig: over the memory the first tick's own reads
// fill, a second tick built as the dispatcher builds its board — a fresh closure
// per tick — reads a rig whose ready board listed a bead again. The first tick
// reads the rig once and records the bead it listed; a read that listed a bead is
// not a quiet read, so the second, over the same held hashes and a minute later,
// reads it once more. The rig whose board listed nothing is still
// read once: its empty answer keeps it quiet.
func TestTickEffQuietSecondTickLiveRig(t *testing.T) {
	t.Parallel()
	town := quietWiringTown(t)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
	store := &sqlChildrenClient{records: [][]string{{"be_head", "be_working", "gt_head", "gt_working"}, {"b1", "b2", "g1", "g2"}}}
	var mu sync.Mutex
	ready := map[string]int{}
	runTick := func(at time.Time) {
		board := specTickBoard(specTickBoardDeps{
			townRoot:    town,
			maxPriority: 2,
			reads:       newSpecTickReads(),
			ready: func(rigPath string) ([]*beads.Issue, error) {
				mu.Lock()
				defer mu.Unlock()
				rig := filepath.Base(rigPath)
				ready[rig]++
				if rig == "gastown" {
					// A ready bead above the pick ceiling: listed on the board,
					// no candidate of this tick.
					return []*beads.Issue{{ID: "gt-live", Title: "a bead waiting for a seat", Type: "task", Status: "open", Priority: 9}}, nil
				}
				return nil, nil
			},
			rigStatus: func(string, string) (bool, string) { return false, "" },
			heads: specTickHeadsHold(town, []string{"beads", "gastown"},
				slingStores{pinned: func(string) slingStore { return store }}, func(string, ...any) {}),
			memory:      memory,
			now:         func() time.Time { return at },
			detailStore: func(string) beads.Client { return nil },
		})
		if got := board(nil, nil, nil); len(got.Errors) != 0 {
			t.Fatalf("board read at %v: Errors = %v, want none", at, got.Errors)
		}
	}
	reads := func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]int, len(ready))
		for rig, n := range ready {
			out[rig] = n
		}
		return out
	}

	runTick(now)
	if got := reads()["gastown"]; got != 1 {
		t.Fatalf("the first tick read gastown %d time(s), want 1", got)
	}

	runTick(now.Add(time.Minute))
	got := reads()
	if got["gastown"] != 2 {
		t.Errorf("gastown, whose ready board listed a bead, got %d ready read(s) over two ticks, want 2: a read that listed a bead keeps the rig from reading quiet (reads = %v)", got["gastown"], got)
	}
	if got["beads"] != 1 {
		t.Errorf("the rig beads, whose ready board listed nothing, got %d ready read(s) over two ticks, want 1 (reads = %v)", got["beads"], got)
	}
}

// TestTickEffQuietRecordsNothingWithoutHashes: specTickBoard's recording leaves
// the quiet-rig memory as it was for a rig whose hashes are absent from the tick's
// held hashes — nil hashes, or a rig the hashes statement did not answer — because
// noteRigRead would store an empty hash for it, and an empty hash reads the board.
// The rigs are still read; only the recording is skipped, and a rig
// the tick does hold is recorded.
func TestTickEffQuietRecordsNothingWithoutHashes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

	runBoard := func(t *testing.T, heads map[string]beadsql.RigHash) (*specAnnotated, map[string]int) {
		t.Helper()
		town := quietWiringTown(t)
		memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
		var mu sync.Mutex
		reads := map[string]int{}
		board := specTickBoard(specTickBoardDeps{
			townRoot:    town,
			maxPriority: 2,
			reads:       newSpecTickReads(),
			ready: func(rigPath string) ([]*beads.Issue, error) {
				mu.Lock()
				defer mu.Unlock()
				reads[filepath.Base(rigPath)]++
				return nil, nil
			},
			rigStatus:   func(string, string) (bool, string) { return false, "" },
			heads:       func() map[string]beadsql.RigHash { return heads },
			memory:      memory,
			now:         func() time.Time { return now },
			detailStore: func(string) beads.Client { return nil },
		})
		if got := board(nil, nil, nil); len(got.Errors) != 0 {
			t.Fatalf("board read: Errors = %v, want none", got.Errors)
		}
		mu.Lock()
		defer mu.Unlock()
		return memory, reads
	}

	t.Run("nil hashes", func(t *testing.T) {
		t.Parallel()
		memory, reads := runBoard(t, nil)
		if reads["gastown"] != 1 || reads["beads"] != 1 {
			t.Errorf("ready reads = %v, want one for each rig: nil hashes skip no rig", reads)
		}
		memory.mu.Lock()
		defer memory.mu.Unlock()
		if len(memory.rigs) != 0 {
			t.Errorf("the tick held no hashes and recorded %v, want the memory unchanged", memory.rigs)
		}
	})

	t.Run("a rig absent from the held hashes", func(t *testing.T) {
		t.Parallel()
		memory, reads := runBoard(t, map[string]beadsql.RigHash{"beads": {Head: "b1", Working: "b2"}})
		if reads["gastown"] != 1 {
			t.Fatalf("gastown got %d ready read(s), want 1: a rig absent from the hashes is not quiet", reads["gastown"])
		}
		memory.mu.Lock()
		defer memory.mu.Unlock()
		if got, ok := memory.rigs["gastown"]; ok {
			t.Errorf("gastown, absent from the held hashes, was recorded %+v, want nothing", got)
		}
		want := specRigRead{Head: "b1", Working: "b2", At: now}
		if got := memory.rigs["beads"]; got != want {
			t.Errorf("beads, the rig the tick holds, recorded %+v, want %+v", got, want)
		}
	})
}

// TestTickEffQuietRecordsNothingAfterAFailedRead: specTickBoard records a rig's
// read only after a ready read that answered no error, so a rig whose
// ready read failed with an ordinary error leaves the quiet-rig memory as it was:
// its stored read stands rather than being overwritten with a read the tick never
// made. A partial board is not recorded either, and the rows it kept are still the
// tick's candidates. The rig whose read succeeded is recorded, so a
// failure skips one rig and no more.
func TestTickEffQuietRecordsNothingAfterAFailedRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	stored := specRigRead{Head: "old-head", Working: "old-working", At: now.Add(-2 * time.Minute)}
	heads := func() map[string]beadsql.RigHash {
		return map[string]beadsql.RigHash{
			"gastown": {Head: "g1", Working: "g2"},
			"beads":   {Head: "b1", Working: "b2"},
		}
	}

	for _, tc := range []struct {
		name       string
		ready      func(rigPath string) ([]*beads.Issue, error)
		failing    string
		wantErr    string
		wantCands  []string
		wantMemory map[string]specRigRead
	}{
		{
			name: "a ready read fails",
			ready: func(rigPath string) ([]*beads.Issue, error) {
				if filepath.Base(rigPath) == "gastown" {
					return nil, errors.New("bd ready: database locked")
				}
				return nil, nil
			},
			failing: "gastown",
			wantErr: "gastown: bd ready: database locked",
			wantMemory: map[string]specRigRead{
				"gastown": stored,
				"beads":   {Head: "b1", Working: "b2", At: now},
			},
		},
		{
			name: "a partial board keeps its rows",
			ready: func(rigPath string) ([]*beads.Issue, error) {
				if filepath.Base(rigPath) == "beads" {
					return []*beads.Issue{{ID: "be-task", Title: "a task", Type: "task", Status: "open", Priority: 1}},
						&specPartialBoardError{err: errors.New("bd list: database locked")}
				}
				return nil, nil
			},
			failing:   "beads",
			wantErr:   "beads: bd list: database locked",
			wantCands: []string{"be-task"},
			wantMemory: map[string]specRigRead{
				"beads":   stored,
				"gastown": {Head: "g1", Working: "g2", At: now},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := quietWiringTown(t)
			memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
			memory.noteRigRead(tc.failing, beadsql.RigHash{Head: stored.Head, Working: stored.Working}, stored.At, 0)
			detail := &skipRigStore{
				rig:   "beads",
				ready: []*beads.Issue{{ID: "be-task", Title: "a task", Type: "task", Status: "open", Priority: 1}},
				reads: &skipRigReads{split: map[string]int{}, detail: map[string]int{}},
			}
			board := specTickBoard(specTickBoardDeps{
				townRoot:    town,
				maxPriority: 2,
				reads:       newSpecTickReads(),
				ready:       tc.ready,
				rigStatus:   func(string, string) (bool, string) { return false, "" },
				heads:       heads,
				memory:      memory,
				now:         func() time.Time { return now },
				detailStore: func(string) beads.Client { return detail },
			})

			got := board(nil, nil, nil)

			if len(got.Errors) != 1 || !strings.Contains(got.Errors[0], tc.wantErr) {
				t.Errorf("Errors = %q, want the failed read named once with %q", got.Errors, tc.wantErr)
			}
			var ids []string
			for _, c := range got.Candidates {
				ids = append(ids, c.Spec.ID)
			}
			if strings.Join(ids, " ") != strings.Join(tc.wantCands, " ") {
				t.Errorf("candidates = %q, want %q: the rows a partial board kept are still the tick's", ids, tc.wantCands)
			}
			memory.mu.Lock()
			defer memory.mu.Unlock()
			if !reflect.DeepEqual(memory.rigs, tc.wantMemory) {
				t.Errorf("the memory holds %v, want %v: a failed read leaves the stored read as it was", memory.rigs, tc.wantMemory)
			}
		})
	}
}

// TestTickEffQuietSkippedRigKeepsItsRead: a rig the skip answers true for gets no
// ready read, so specTickBoard's recording does not run for it and its stored read
// time and candidate count stay as they were (part 13). The rig the tick reads is
// recorded with this tick's read, so the skip leaves one rig's read standing and
// records the other. The skipped rig's own ready answer would list a bead, so a
// recording that ran for it would store this tick's time and a count of one.
func TestTickEffQuietSkippedRigKeepsItsRead(t *testing.T) {
	t.Parallel()
	town := quietWiringTown(t)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	stored := specRigRead{Head: "g1", Working: "g2", At: now.Add(-2 * time.Minute)}
	memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
	memory.noteRigRead("gastown", beadsql.RigHash{Head: stored.Head, Working: stored.Working}, stored.At, stored.Candidates)
	skipped := []*beads.Issue{{ID: "gt-task", Title: "a task", Type: "task", Status: "open", Priority: 1}}

	var mu sync.Mutex
	reads := map[string]int{}
	board := specTickBoard(specTickBoardDeps{
		townRoot:    town,
		maxPriority: 2,
		reads:       newSpecTickReads(),
		ready: func(rigPath string) ([]*beads.Issue, error) {
			mu.Lock()
			defer mu.Unlock()
			rig := filepath.Base(rigPath)
			reads[rig]++
			if rig == "gastown" {
				return skipped, nil
			}
			return nil, nil
		},
		rigStatus: func(string, string) (bool, string) { return false, "" },
		heads: func() map[string]beadsql.RigHash {
			return map[string]beadsql.RigHash{
				"gastown": {Head: stored.Head, Working: stored.Working},
				"beads":   {Head: "b1", Working: "b2"},
			}
		},
		memory: memory,
		now:    func() time.Time { return now },
		detailStore: func(rig string) beads.Client {
			return &skipRigStore{rig: rig, ready: skipped, reads: &skipRigReads{split: map[string]int{}, detail: map[string]int{}}}
		},
	})

	if got := board(nil, nil, nil); len(got.Errors) != 0 {
		t.Fatalf("board read: Errors = %v, want none", got.Errors)
	}

	mu.Lock()
	if reads["gastown"] != 0 {
		t.Errorf("the quiet rig gastown got %d ready read(s), want 0: the skip leaves it unread", reads["gastown"])
	}
	if reads["beads"] != 1 {
		t.Errorf("the rig beads got %d ready read(s), want 1", reads["beads"])
	}
	mu.Unlock()

	memory.mu.Lock()
	defer memory.mu.Unlock()
	if got := memory.rigs["gastown"]; got != stored {
		t.Errorf("the skipped rig gastown stored %+v, want %+v: a rig the skip left unread keeps its stored time and count", got, stored)
	}
	want := specRigRead{Head: "b1", Working: "b2", At: now}
	if got := memory.rigs["beads"]; got != want {
		t.Errorf("the read rig beads stored %+v, want %+v", got, want)
	}
}

// TestTickEffQuietSkippedRigReadAfterFive: the skip answers for a rig only while
// its stored read is under five minutes old, so once the clock passes five minutes
// from that read the rig the skip left unread is read again and recorded with the
// new time (part 14). The rig whose stored read is four minutes old stays unread
// and keeps its stored time, so the re-read is the bound passing, not the skip
// failing. Both stored reads listed no candidate, so a rig skipped now would be
// quiet on its stored read alone.
func TestTickEffQuietSkippedRigReadAfterFive(t *testing.T) {
	t.Parallel()
	town := quietWiringTown(t)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
	stale := specRigRead{Head: "g1", Working: "g2", At: now.Add(-6 * time.Minute)}
	fresh := specRigRead{Head: "b1", Working: "b2", At: now.Add(-4 * time.Minute)}
	memory.noteRigRead("gastown", beadsql.RigHash{Head: stale.Head, Working: stale.Working}, stale.At, stale.Candidates)
	memory.noteRigRead("beads", beadsql.RigHash{Head: fresh.Head, Working: fresh.Working}, fresh.At, fresh.Candidates)

	var mu sync.Mutex
	reads := map[string]int{}
	board := specTickBoard(specTickBoardDeps{
		townRoot:    town,
		maxPriority: 2,
		reads:       newSpecTickReads(),
		ready: func(rigPath string) ([]*beads.Issue, error) {
			mu.Lock()
			defer mu.Unlock()
			reads[filepath.Base(rigPath)]++
			return nil, nil
		},
		rigStatus: func(string, string) (bool, string) { return false, "" },
		heads: func() map[string]beadsql.RigHash {
			return map[string]beadsql.RigHash{
				"gastown": {Head: stale.Head, Working: stale.Working},
				"beads":   {Head: fresh.Head, Working: fresh.Working},
			}
		},
		memory:      memory,
		now:         func() time.Time { return now },
		detailStore: func(string) beads.Client { return nil },
	})

	if got := board(nil, nil, nil); len(got.Errors) != 0 {
		t.Fatalf("board read: Errors = %v, want none", got.Errors)
	}

	mu.Lock()
	if reads["gastown"] != 1 {
		t.Errorf("the rig gastown got %d ready read(s), want 1: its stored read is six minutes old", reads["gastown"])
	}
	if reads["beads"] != 0 {
		t.Errorf("the rig beads got %d ready read(s), want 0: its stored read is four minutes old", reads["beads"])
	}
	mu.Unlock()

	memory.mu.Lock()
	defer memory.mu.Unlock()
	want := specRigRead{Head: stale.Head, Working: stale.Working, At: now}
	if got := memory.rigs["gastown"]; got != want {
		t.Errorf("the re-read rig gastown stored %+v, want %+v: read again and recorded with the new time", got, want)
	}
	if got := memory.rigs["beads"]; got != fresh {
		t.Errorf("the quiet rig beads stored %+v, want %+v: a rig under five minutes keeps its stored read", got, fresh)
	}
}

// TestTickEffRecordRigRead: recordRigRead writes a rig's read into the quiet-rig
// memory with the hashes the tick held for it, the time of the read and the number
// of candidates it listed.
func TestTickEffRecordRigRead(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
	heads := map[string]beadsql.RigHash{
		"gastown": {Head: "g1", Working: "g2"},
		"beads":   {Head: "b1", Working: "b2"},
	}

	recordRigRead(memory, heads, "gastown", 3, at)

	memory.mu.Lock()
	got, ok := memory.rigs["gastown"]
	memory.mu.Unlock()
	if !ok {
		t.Fatal("the rig's read was not recorded")
	}
	want := specRigRead{Head: "g1", Working: "g2", At: at, Candidates: 3}
	if got != want {
		t.Errorf("recorded %+v, want %+v", got, want)
	}
	memory.mu.Lock()
	_, other := memory.rigs["beads"]
	memory.mu.Unlock()
	if other {
		t.Error("a rig that was not recorded appears in the memory")
	}
}

// TestTickEffRecordRigReadNilGuards: recordRigRead writes nothing, and does not
// panic, for a nil memory and for nil hashes: noteRigRead would store an empty hash
// for a rig the tick holds none for, and a nil memory has nowhere to write.
func TestTickEffRecordRigReadNilGuards(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	heads := map[string]beadsql.RigHash{"gastown": {Head: "g1", Working: "g2"}}

	t.Run("nil memory", func(t *testing.T) {
		t.Parallel()
		recordRigRead(nil, heads, "gastown", 1, at)
	})
	t.Run("nil hashes", func(t *testing.T) {
		t.Parallel()
		memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
		recordRigRead(memory, nil, "gastown", 1, at)
		memory.mu.Lock()
		defer memory.mu.Unlock()
		if got, ok := memory.rigs["gastown"]; ok {
			t.Errorf("recorded %+v for a rig the tick held no hashes for, want nothing", got)
		}
	})
}

// TestTickEffRecordRigReadAbsentRig: a rig the tick holds no hashes for (absent from
// a non-nil heads) is recorded as nothing, not as an empty hash that would read
// the board as unknown, and a rig the tick does hold still records.
func TestTickEffRecordRigReadAbsentRig(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	heads := map[string]beadsql.RigHash{"gastown": {Head: "g1", Working: "g2"}}
	memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")

	recordRigRead(memory, heads, "om", 3, at)
	recordRigRead(memory, heads, "gastown", 2, at)

	memory.mu.Lock()
	defer memory.mu.Unlock()
	if got, ok := memory.rigs["om"]; ok {
		t.Errorf("recorded %+v for om, absent from heads, want nothing", got)
	}
	want := specRigRead{Head: "g1", Working: "g2", At: at, Candidates: 2}
	if got := memory.rigs["gastown"]; got != want {
		t.Errorf("gastown recorded %+v, want %+v", got, want)
	}
}

// TestTickEffRecordedRigQuiet: the read recordRigRead stores makes its rig quiet
// over the hashes the tick held only when it listed no candidate; a read that
// listed one leaves the rig to be read.
func TestTickEffRecordedRigQuiet(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	heads := map[string]beadsql.RigHash{"gastown": {Head: "g1", Working: "g2"}}

	cases := []struct {
		name       string
		candidates int
		want       bool
	}{
		{"a read that listed no candidate is quiet", 0, true},
		{"a read that listed one candidate is not quiet", 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			memory := loadSpecAnnotated(filepath.Join(t.TempDir(), "spec_annotated.json"), "daemon-1")
			recordRigRead(memory, heads, "gastown", tc.candidates, at)
			if got := memory.rigQuiet("gastown", heads, at.Add(time.Minute)); got != tc.want {
				t.Errorf("rigQuiet after a read of %d candidate(s) = %v, want %v", tc.candidates, got, tc.want)
			}
		})
	}
}

// TestInheritedBlockedReader: the reader maps each rig to the beads directory
// ResolveBeadsDir names under the town root and keeps each rig's read its own,
// and a failed read comes back with its error unchanged and no issues.
func TestInheritedBlockedReader(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	wantErr := errors.New("blocked read failed")
	dirOf := func(rig string) string { return beads.ResolveBeadsDir(filepath.Join(townRoot, rig)) }
	cases := []struct {
		name    string
		blocked func(beadsDir string) ([]*beads.Issue, error)
		rigs    []string
		// want maps each rig to the issue ids its read returns, each id being
		// the directory the blocked func was called with.
		want    map[string][]string
		wantErr error
	}{
		{
			name: "a rig reads its resolved beads directory",
			blocked: func(dir string) ([]*beads.Issue, error) {
				return []*beads.Issue{{ID: dir}}, nil
			},
			rigs: []string{"gastown"},
			want: map[string][]string{"gastown": {dirOf("gastown")}},
		},
		{
			name: "two rigs read their own two directories",
			blocked: func(dir string) ([]*beads.Issue, error) {
				return []*beads.Issue{{ID: dir}}, nil
			},
			rigs: []string{"gastown", "om"},
			want: map[string][]string{
				"gastown": {dirOf("gastown")},
				"om":      {dirOf("om")},
			},
		},
		{
			name: "a failed read comes back unchanged with no issues",
			blocked: func(string) ([]*beads.Issue, error) {
				return []*beads.Issue{{ID: "partial"}}, wantErr
			},
			rigs:    []string{"gastown"},
			wantErr: wantErr,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read := inheritedBlockedReader(townRoot, tc.blocked)
			for _, rig := range tc.rigs {
				issues, err := read(rig)
				if tc.wantErr != nil {
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("read(%q) error = %v, want %v", rig, err, tc.wantErr)
					}
					if issues != nil {
						t.Errorf("read(%q) issues = %+v on error, want nil", rig, issues)
					}
					continue
				}
				if err != nil {
					t.Fatalf("read(%q) error = %v, want nil", rig, err)
				}
				var gotIDs []string
				for _, issue := range issues {
					gotIDs = append(gotIDs, issue.ID)
				}
				if !slices.Equal(gotIDs, tc.want[rig]) {
					t.Errorf("read(%q) issue ids = %v, want %v", rig, gotIDs, tc.want[rig])
				}
			}
		})
	}
}
