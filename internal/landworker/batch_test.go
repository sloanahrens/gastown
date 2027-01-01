package landworker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// batchLander is a Lander that also implements batcher.
type batchLander struct {
	*fakeLander
}

func (l *batchLander) LandBatchUpTo(context.Context, []land.Work, int) ([]land.BatchOutcome, error) {
	return nil, nil
}

// recordLander is a batchLander that records each LandBatchUpTo call and
// answers through fn, defaulting to landing the first maxStack works with
// BatchBeads set and leaving the rest.
type recordLander struct {
	*fakeLander
	batches [][]land.Work
	stacks  []int
	left    []time.Duration
	fn      func(works []land.Work) ([]land.BatchOutcome, error)
}

func (l *recordLander) LandBatchUpTo(ctx context.Context, works []land.Work, maxStack int) ([]land.BatchOutcome, error) {
	l.batches = append(l.batches, slices.Clone(works))
	l.stacks = append(l.stacks, maxStack)
	if dl, ok := ctx.Deadline(); ok {
		l.left = append(l.left, time.Until(dl))
	}
	if l.fn != nil {
		return l.fn(works)
	}
	out := make([]land.BatchOutcome, len(works))
	n := min(maxStack, len(works))
	batch := make([]string, n)
	for i := 0; i < n; i++ {
		batch[i] = works[i].BeadID
	}
	for i, w := range works {
		if i < n {
			out[i] = land.BatchOutcome{Work: w, Result: land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp", BatchBeads: batch}}
		} else {
			out[i] = land.BatchOutcome{Work: w, Left: true}
		}
	}
	return out, nil
}

func TestBatchSize(t *testing.T) {
	t.Parallel()
	batcherLander := func() Lander { return &batchLander{fakeLander: &fakeLander{}} }
	tests := []struct {
		name string
		w    Worker
		want int
	}{
		{"nil BatchMax", Worker{Lander: batcherLander()}, 1},
		{"BatchMax under 2", Worker{Lander: batcherLander(), BatchMax: func() int { return 1 }}, 1},
		{"lander is no batcher", Worker{Lander: &fakeLander{}, BatchMax: func() int { return 3 }}, 1},
		{"draining worker", Worker{Lander: batcherLander(), BatchMax: func() int { return 3 }, Draining: func() bool { return true }}, 1},
		{"working 3", Worker{Lander: batcherLander(), BatchMax: func() int { return 3 }}, 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.w.batchSize(); got != tc.want {
				t.Errorf("batchSize() = %d, want %d", got, tc.want)
			}
		})
	}
}

func batchIDs(batches [][]land.Work) string {
	parts := make([]string, len(batches))
	for i, b := range batches {
		ids := make([]string, len(b))
		for j, w := range b {
			ids[j] = w.BeadID
		}
		parts[i] = strings.Join(ids, "+")
	}
	return strings.Join(parts, "|")
}

// runBatchPass runs one pass with BatchMax max (negative for nil) over ids,
// oldest first, returning the harness, batch lander, report and log lines.
func runBatchPass(t *testing.T, max int, ids []string, fn func([]land.Work) ([]land.BatchOutcome, error)) (*harness, *recordLander, Report, []string) {
	t.Helper()
	h := newHarness(t)
	bl := &recordLander{fakeLander: h.lander, fn: fn}
	h.w.Lander = bl
	if max < 0 {
		h.w.BatchMax = nil
	} else {
		h.w.BatchMax = func() int { return max }
	}
	for i, id := range ids {
		h.seedReadyAt(t, id, 2, fmt.Sprintf("2026-09-30T10:%02d:00Z", i))
	}
	var logs []string
	h.w.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	return h, bl, h.w.Pass(context.Background()), logs
}

// batchBranch is the branch a batch test's bead id is seeded on, so a test can
// name one bead's BranchTip read rather than count reads.
func batchBranch(id string) string { return "polecat/opal/" + id + "+x1" }

// newBatchDrainHarness returns a harness over ids seeded on their own branches
// oldest first, with BatchMax 3, a record lander, and setDrain to turn the
// drain flag on or off.
func newBatchDrainHarness(t *testing.T, ids ...string) (*harness, *recordLander, func(bool)) {
	t.Helper()
	h := newHarness(t)
	bl := &recordLander{fakeLander: h.lander}
	h.w.Lander, h.w.BatchMax = bl, func() int { return 3 }
	draining := false
	h.w.Draining = func() bool { return draining || h.drainGuard() }
	for i, id := range ids {
		br := batchBranch(id)
		w := land.Work{Branch: br, Head: noteHead, Target: "main", Worker: "opal", Submitted: time.Date(2026, 9, 30, 10, i, 0, 0, time.UTC)}
		h.bd.Seed(beads.Issue{ID: id, Title: "work", Status: "hooked", Type: "task", Assignee: "gastown/polecats/opal",
			Priority: 2, Labels: []string{land.LabelReadyToLand}, Notes: land.FormatReadyNote(w), UpdatedAt: seededRowAt})
		h.remote.tips[br] = tipHead
	}
	return h, bl, func(on bool) { draining = on }
}

// droppedWorksWait checks each id kept its ready label and got no comment.
func droppedWorksWait(t *testing.T, h *harness, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if !h.readyToLand(t, id) {
			t.Errorf("%s lost its ready label; a dropped work keeps waiting", id)
		}
		if cs := h.comments(t, id); len(cs) != 0 {
			t.Errorf("%s comments %q; a dropped work gets no comment", id, cs)
		}
	}
}

// triggerOnBranch runs fn once, the first time BranchTip reads branch's tip,
// so a test keys its trigger on a named bead's branch, not on a call count.
type triggerOnBranch struct {
	*fakeRemote
	branch string
	fired  bool
	fn     func()
}

func (r *triggerOnBranch) BranchTip(branch string) (string, error) {
	if !r.fired && branch == r.branch {
		r.fired = true
		r.fn()
	}
	return r.fakeRemote.BranchTip(branch)
}

func TestBatchPass(t *testing.T) {
	t.Parallel()
	t.Run("nil or one BatchMax calls Land only", func(t *testing.T) {
		t.Parallel()
		for _, max := range []int{-1, 1} {
			h, bl, rep, _ := runBatchPass(t, max, []string{"gt-a", "gt-b"}, nil)
			if got := landedOrder(h.lander.calls); len(bl.batches) != 0 || got != "gt-a,gt-b" || rep.Landed != 2 {
				t.Fatalf("max=%d batches=%s Land=%s report=%v; want Land only", max, batchIDs(bl.batches), got, rep)
			}
		}
	})
	t.Run("five ready land in batches of three and two oldest first", func(t *testing.T) {
		t.Parallel()
		h, bl, rep, _ := runBatchPass(t, 3, []string{"gt-a", "gt-b", "gt-c", "gt-d", "gt-e"}, nil)
		if got := batchIDs(bl.batches); got != "gt-a+gt-b+gt-c+gt-d+gt-e|gt-d+gt-e" || len(h.lander.calls) != 0 || rep.Landed != 5 {
			t.Fatalf("batches=%s Land=%d report=%v; want five offered, then the two past the cap", got, len(h.lander.calls), rep)
		}
	})
	t.Run("four eligible works land in two offers of two with no work alone", func(t *testing.T) {
		t.Parallel()
		h, bl, rep, _ := runBatchPass(t, 2, []string{"gt-a", "gt-b", "gt-c", "gt-d"}, nil)
		if got := batchIDs(bl.batches); got != "gt-a+gt-b+gt-c+gt-d|gt-c+gt-d" || len(h.lander.calls) != 0 || rep.Landed != 4 || !slices.Equal(bl.stacks, []int{2, 2}) {
			t.Fatalf("batches=%s stacks=%v Land=%d report=%v; want two offers of two and none alone", got, bl.stacks, len(h.lander.calls), rep)
		}
	})
	t.Run("nine works flush at eight and the ninth lands alone", func(t *testing.T) {
		t.Parallel()
		h, bl, rep, _ := runBatchPass(t, 3, []string{"gt-a", "gt-b", "gt-c", "gt-d", "gt-e", "gt-f", "gt-g", "gt-h", "gt-i"}, nil)
		want := "gt-a+gt-b+gt-c+gt-d+gt-e+gt-f+gt-g+gt-h|gt-d+gt-e+gt-f+gt-g+gt-h|gt-g+gt-h"
		if got := batchIDs(bl.batches); got != want || landedOrder(h.lander.calls) != "gt-i" || rep.Landed != 9 {
			t.Fatalf("batches=%s Land=%s report=%v; want eight offered first and the ninth through Land", got, landedOrder(h.lander.calls), rep)
		}
	})
	t.Run("a work left before an eligible one lands alone after the batch", func(t *testing.T) {
		t.Parallel()
		h, bl, _ := newBatchDrainHarness(t, "gt-a", "gt-b", "gt-c")
		h.w.BatchMax = func() int { return 2 }
		var events []string
		h.lander.fn = func(_ int, w land.Work) (land.Result, error) {
			events = append(events, "land "+w.BeadID)
			return land.Result{LandedCommit: "dddddddddd", PatchID: "pppppppppp"}, nil
		}
		bl.fn = func(ws []land.Work) ([]land.BatchOutcome, error) {
			events = append(events, "batch "+batchIDs([][]land.Work{ws}))
			out := make([]land.BatchOutcome, len(ws))
			out[0] = land.BatchOutcome{Work: ws[0], Left: true}
			batch := []string{ws[1].BeadID, ws[2].BeadID}
			for i := 1; i < len(ws); i++ {
				out[i] = land.BatchOutcome{Work: ws[i], Result: land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp", BatchBeads: batch}}
			}
			return out, nil
		}
		rep := h.w.Pass(context.Background())
		if got := strings.Join(events, "|"); got != "batch gt-a+gt-b+gt-c|land gt-a" || !slices.Equal(bl.stacks, []int{2}) || rep.Landed != 3 {
			t.Fatalf("events=%s stacks=%v report=%v; want one call with all three and gt-a alone after", got, bl.stacks, rep)
		}
	})
	t.Run("a revert listed last lands alone before the batch offer", func(t *testing.T) {
		t.Parallel()
		h, bl, _ := newBatchDrainHarness(t, "gt-a", "gt-b")
		h.w.BatchMax = func() int { return 2 }
		br := batchBranch("gt-r")
		w := land.Work{Branch: br, Head: noteHead, Target: "main", Worker: "opal", Submitted: time.Date(2026, 9, 30, 10, 2, 0, 0, time.UTC)}
		h.bd.Seed(beads.Issue{ID: "gt-r", Title: "work", Status: "hooked", Type: "task", Assignee: "gastown/polecats/opal",
			Priority: 2, Labels: []string{land.LabelReadyToLand, LabelRevert}, Notes: land.FormatReadyNote(w), UpdatedAt: seededRowAt})
		h.remote.tips[br] = tipHead
		var events []string
		h.lander.fn = func(_ int, w land.Work) (land.Result, error) {
			events = append(events, "land "+w.BeadID)
			return land.Result{LandedCommit: "dddddddddd", PatchID: "pppppppppp"}, nil
		}
		bl.fn = func(ws []land.Work) ([]land.BatchOutcome, error) {
			events = append(events, "batch "+batchIDs([][]land.Work{ws}))
			batch := []string{ws[0].BeadID, ws[1].BeadID}
			out := make([]land.BatchOutcome, len(ws))
			for i, w := range ws {
				out[i] = land.BatchOutcome{Work: w, Result: land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp", BatchBeads: batch}}
			}
			return out, nil
		}
		rep := h.w.Pass(context.Background())
		if got := strings.Join(events, "|"); got != "land gt-r|batch gt-a+gt-b" || rep.Landed != 3 {
			t.Fatalf("events=%s report=%v; want the revert alone before the batch offer", got, rep)
		}
	})
	t.Run("a batch that leaves every member lands each through Land in order", func(t *testing.T) {
		t.Parallel()
		h, bl, rep, _ := runBatchPass(t, 3, []string{"gt-a", "gt-b", "gt-c"}, func(ws []land.Work) ([]land.BatchOutcome, error) {
			out := make([]land.BatchOutcome, len(ws))
			for i, w := range ws {
				out[i] = land.BatchOutcome{Work: w, Left: true}
			}
			return out, nil
		})
		if got := landedOrder(h.lander.calls); got != "gt-a,gt-b,gt-c" || len(bl.batches) != 1 || rep.Landed != 3 {
			t.Fatalf("batches=%s Land=%s report=%v; want one Left batch then each through Land in order", batchIDs(bl.batches), got, rep)
		}
	})
	t.Run("a batch error is logged only and non-Left works never reach Land", func(t *testing.T) {
		t.Parallel()
		h, _, rep, logs := runBatchPass(t, 3, []string{"gt-a", "gt-b", "gt-c"}, func(ws []land.Work) ([]land.BatchOutcome, error) {
			return []land.BatchOutcome{
				{Work: ws[0], Result: land.Result{LandedCommit: "aaaaaaaaaa"}},
				{Work: ws[1], Left: true},
			}, errors.New("merge boom")
		})
		if got := landedOrder(h.lander.calls); got != "gt-b,gt-c" || rep.Landed != 3 {
			t.Fatalf("Land=%s report=%v; want Left and missing-outcome works only, in order", got, rep)
		}
		all := strings.Join(logs, "\n")
		if strings.Count(all, "batch gt-a,gt-b,gt-c:") != 1 || !strings.Contains(all, "aaaaaaaa") || !strings.Contains(all, "merge boom") {
			t.Fatalf("logs %q; want one batch line with members, top and error", logs)
		}
	})
	t.Run("a landed batch runs follow-through bottom first", func(t *testing.T) {
		t.Parallel()
		h, _, _, _ := runBatchPass(t, 3, []string{"gt-a", "gt-b", "gt-c"}, nil)
		want := "gt-a@opal,gt-b@opal,gt-c@opal"
		if got := strings.Join(h.cleared, ","); got != want || strings.Join(h.afterLand, ",") != want {
			t.Fatalf("cleared=%v afterLanded=%v; want %s for every member, bottom first", h.cleared, h.afterLand, want)
		}
	})
	t.Run("a batch read-back backs off and announces", func(t *testing.T) {
		t.Parallel()
		rb := &land.InfraError{Stage: "read-back", Err: fmt.Errorf("%w: tip is x", land.ErrReadBack)}
		h, bl, rep, _ := runBatchPass(t, 3, []string{"gt-a", "gt-b"}, func(ws []land.Work) ([]land.BatchOutcome, error) {
			out := make([]land.BatchOutcome, len(ws))
			for i, w := range ws {
				out[i] = land.BatchOutcome{Work: w, Err: rb}
			}
			return out, rb
		})
		if rep.Failed != 2 || len(h.w.pendingRepair) != 0 {
			t.Fatalf("report=%v pendingRepair=%v; want two read-back failures and no repair", rep, h.w.pendingRepair)
		}
		for _, id := range []string{"gt-a", "gt-b"} {
			if cs := h.comments(t, id); len(cs) != 1 || !strings.Contains(cs[0], "read-back") {
				t.Errorf("%s comments %q; want one read-back notice", id, cs)
			}
		}
		h.w.Pass(context.Background())
		if len(bl.batches) != 1 || len(h.lander.calls) != 0 {
			t.Fatalf("second pass batches=%d Land=%d; want the read-back backoff held", len(bl.batches), len(h.lander.calls))
		}
	})
	t.Run("a member's RecordError goes to pendingRepair and the next pass finishes it alone", func(t *testing.T) {
		t.Parallel()
		h, bl, rep, _ := runBatchPass(t, 3, []string{"gt-a", "gt-b"}, func(ws []land.Work) ([]land.BatchOutcome, error) {
			return []land.BatchOutcome{
				{Work: ws[0], Result: land.Result{LandedCommit: "aaaaaaaaaa"}, Err: &land.RecordError{Result: land.Result{LandedCommit: "aaaaaaaaaa"}, Err: errors.New("record failed")}},
				{Work: ws[1], Result: land.Result{LandedCommit: "bbbbbbbbbb"}},
			}, nil
		})
		if _, ok := h.w.pendingRepair["gt-a"]; !ok || len(h.w.pendingRepair) != 1 || rep.Landed != 2 {
			t.Fatalf("report=%v pendingRepair=%v; want gt-a alone queued and both landed", rep, h.w.pendingRepair)
		}
		h.w.Draining = func() bool { return true }
		rep = h.w.Pass(context.Background())
		if got := landedOrder(h.lander.calls); got != "gt-a" || len(bl.batches) != 1 || rep.Repaired != 1 {
			t.Fatalf("repair pass Land=%s batches=%d report=%v; want gt-a finished alone", got, len(bl.batches), rep)
		}
	})
	t.Run("a canceled pass lands no collected batch", func(t *testing.T) {
		t.Parallel()
		h, bl, _ := newBatchDrainHarness(t, "gt-a", "gt-b", "gt-c")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h.w.Remote = &triggerOnBranch{fakeRemote: h.remote, branch: batchBranch("gt-b"), fn: cancel}
		h.w.Pass(ctx)
		if len(bl.batches) != 0 || len(h.lander.calls) != 0 {
			t.Fatalf("batches=%d Land=%d; want nothing landed after the pass was canceled", len(bl.batches), len(h.lander.calls))
		}
		droppedWorksWait(t, h, "gt-a", "gt-b", "gt-c")
	})
	t.Run("a drain that begins while works are collected lands none and they land next pass", func(t *testing.T) {
		t.Parallel()
		h, bl, setDrain := newBatchDrainHarness(t, "gt-a", "gt-b")
		h.w.Remote = &triggerOnBranch{fakeRemote: h.remote, branch: batchBranch("gt-b"), fn: func() { setDrain(true) }}
		rep := h.w.Pass(context.Background())
		if len(bl.batches) != 0 || len(h.lander.calls) != 0 || rep.Landed != 0 {
			t.Fatalf("batches=%s Land=%d landed=%d; want nothing landed once the drain began", batchIDs(bl.batches), len(h.lander.calls), rep.Landed)
		}
		droppedWorksWait(t, h, "gt-a", "gt-b")
		setDrain(false)
		rep = h.w.Pass(context.Background())
		if got := batchIDs(bl.batches); got != "gt-a+gt-b" || len(h.lander.calls) != 0 || rep.Landed != 2 {
			t.Fatalf("next pass batches=%s Land=%d landed=%d; want each dropped work landed once", got, len(h.lander.calls), rep.Landed)
		}
	})
	t.Run("a drain inside a batch that leaves every member starts no Land", func(t *testing.T) {
		t.Parallel()
		h, bl, setDrain := newBatchDrainHarness(t, "gt-a", "gt-b")
		bl.fn = func(ws []land.Work) ([]land.BatchOutcome, error) {
			setDrain(true)
			out := make([]land.BatchOutcome, len(ws))
			for i, w := range ws {
				out[i] = land.BatchOutcome{Work: w, Left: true}
			}
			return out, nil
		}
		rep := h.w.Pass(context.Background())
		if batchIDs(bl.batches) != "gt-a+gt-b" || len(h.lander.calls) != 0 || rep.Landed != 0 {
			t.Fatalf("batches=%s Land=%d landed=%d; want one Left batch and no Land after the drain", batchIDs(bl.batches), len(h.lander.calls), rep.Landed)
		}
		droppedWorksWait(t, h, "gt-a", "gt-b")
		setDrain(false)
		bl.fn = nil
		rep = h.w.Pass(context.Background())
		if got := batchIDs(bl.batches); got != "gt-a+gt-b|gt-a+gt-b" || len(h.lander.calls) != 0 || rep.Landed != 2 {
			t.Fatalf("next pass batches=%s Land=%d landed=%d; want each dropped work landed once", got, len(h.lander.calls), rep.Landed)
		}
	})
	t.Run("a draining worker starts no batch", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		bl := &recordLander{fakeLander: h.lander}
		h.w.Lander, h.w.BatchMax, h.w.Draining = bl, func() int { return 3 }, func() bool { return true }
		h.seedReady(t, "gt-a")
		h.seedReady(t, "gt-b")
		h.w.Pass(context.Background())
		if len(bl.batches) != 0 || len(h.lander.calls) != 0 {
			t.Fatalf("batches=%d Land=%d; want none while draining", len(bl.batches), len(h.lander.calls))
		}
	})
	t.Run("a stored-only sweep lands through Land not LandBatch", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		bl := &recordLander{fakeLander: h.lander}
		h.w.Lander, h.w.BatchMax = bl, func() int { return 3 }
		h.w.Stored = &sweepHints{rejecting: map[string]bool{"gt-a": true}}
		h.lander.fn = func(int, land.Work) (land.Result, error) {
			return land.Result{}, &land.Rejection{Kind: land.RejectReview, Reason: "changes", Rework: true}
		}
		h.seedReady(t, "gt-a")
		h.w.Pass(context.Background())
		if len(bl.batches) != 0 || len(h.lander.calls) != 1 || !h.lander.calls[0].StoredOnly {
			t.Fatalf("batches=%d Land=%+v; want one stored-only Land and no batch", len(bl.batches), h.lander.calls)
		}
	})
	t.Run("a panic settling the middle member fails it alone", func(t *testing.T) {
		t.Parallel()
		h, _, _ := newBatchDrainHarness(t, "gt-a", "gt-b", "gt-c")
		panics, after := 0, h.w.AfterLanded
		h.w.OnPanic = func(any) { panics++ }
		h.w.AfterLanded = func(w land.Work) {
			if w.BeadID == "gt-b" {
				panic("boom")
			}
			after(w)
		}
		h.w.Pass(context.Background())
		if got := strings.Join(h.afterLand, ","); got != "gt-a@opal,gt-c@opal" || panics != 1 {
			t.Fatalf("afterLanded=%s panics=%d; want a and c settled and one panic", got, panics)
		}
	})
	t.Run("a panic in LandBatch fails every member and lands none", func(t *testing.T) {
		t.Parallel()
		h, _, rep, _ := runBatchPass(t, 3, []string{"gt-a", "gt-b"}, func([]land.Work) ([]land.BatchOutcome, error) {
			panic("boom")
		})
		if rep.Failed != 2 || len(h.lander.calls) != 0 {
			t.Fatalf("report=%v Land=%d; want both failed and none landed", rep, len(h.lander.calls))
		}
	})
}

func TestBatchDeadlineScalesWithMembers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bl := &recordLander{fakeLander: h.lander}
	h.w.Lander, h.w.BatchMax, h.w.LandTimeout = bl, func() int { return 3 }, time.Hour
	for i, id := range []string{"gt-a", "gt-b", "gt-c", "gt-d", "gt-e"} {
		h.seedReadyAt(t, id, 2, fmt.Sprintf("2026-09-30T10:%02d:00Z", i))
	}
	h.w.Pass(context.Background())
	if len(bl.left) != 2 || bl.left[0] <= 2*time.Hour || bl.left[1] <= time.Hour || bl.left[1] > 2*time.Hour {
		t.Fatalf("deadline left = %v, want three hours for the three-member offer and two for the two-member one", bl.left)
	}
}

func TestBatchActiveHeldThroughSettle(t *testing.T) {
	t.Parallel()
	h, bl, _ := newBatchDrainHarness(t, "gt-a", "gt-b", "gt-c")
	active := ""
	h.w.Active = func(id string) { active = id }
	var duringBatch, duringLastSettle string
	bl.fn = func(ws []land.Work) ([]land.BatchOutcome, error) {
		duringBatch = active
		out := make([]land.BatchOutcome, len(ws))
		for i, w := range ws {
			out[i] = land.BatchOutcome{Work: w, Result: land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp"}}
		}
		return out, nil
	}
	after := h.w.AfterLanded
	h.w.AfterLanded = func(w land.Work) {
		if w.BeadID == "gt-c" {
			duringLastSettle = active
		}
		after(w)
	}
	h.w.Pass(context.Background())
	if duringBatch != "gt-a" {
		t.Errorf("Active during LandBatch = %q, want gt-a", duringBatch)
	}
	if duringLastSettle != "gt-a" {
		t.Errorf("Active settling the last member = %q, want gt-a", duringLastSettle)
	}
	if active != "" {
		t.Errorf("Active after the pass = %q, want empty", active)
	}
	t.Run("a Left member lands with its own bead active", func(t *testing.T) {
		t.Parallel()
		h, bl, _ := newBatchDrainHarness(t, "gt-a", "gt-b")
		bl.fn = func(ws []land.Work) ([]land.BatchOutcome, error) {
			out := make([]land.BatchOutcome, len(ws))
			for i, w := range ws {
				out[i] = land.BatchOutcome{Work: w, Left: true}
			}
			return out, nil
		}
		active := ""
		h.w.Active = func(id string) { active = id }
		var seen []string
		h.lander.fn = func(int, land.Work) (land.Result, error) {
			seen = append(seen, active)
			return land.Result{LandedCommit: "cccccccccc"}, nil
		}
		h.w.Pass(context.Background())
		if got := strings.Join(seen, ","); got != "gt-a,gt-b" {
			t.Errorf("Active during Left landings = %q, want gt-a,gt-b", got)
		}
		if active != "" {
			t.Errorf("Active after the pass = %q, want empty", active)
		}
	})
}

func TestBatchActiveNestedMark(t *testing.T) {
	t.Parallel()
	h, _, _ := newBatchDrainHarness(t, "gt-a")
	var reports []string
	h.w.Active = func(id string) { reports = append(reports, id) }
	work := land.Work{BeadID: "gt-a", Branch: batchBranch("gt-a"), Head: noteHead, Target: "main", Worker: "opal", Submitted: time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC)}
	end := h.w.markActive("gt-a")
	h.w.landOneActive(context.Background(), work, &Report{})
	if got := strings.Join(reports, ","); got != "gt-a" {
		t.Fatalf("Active reports under the outer mark = %q; want gt-a with no clear while the outer mark holds", got)
	}
	// A work with no bead id, and a mark for another bead, never clear the
	// outer window: the first reports nothing, the second hands Active back.
	work.BeadID = ""
	h.w.landOneActive(context.Background(), work, &Report{})
	h.w.markActive("gt-b")()
	if got := strings.Join(reports, ","); got != "gt-a,gt-b,gt-a" {
		t.Fatalf("Active reports after an unnamed work and a nested gt-b = %q; want gt-a,gt-b,gt-a", got)
	}
	end()
	if got := strings.Join(reports, ","); got != "gt-a,gt-b,gt-a," {
		t.Fatalf("Active reports after the outer mark ends = %q; want the window cleared once, last", got)
	}
}
