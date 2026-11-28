package landworker

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// seedAheadReady seeds id as a ready submission at submitted with priority,
// and puts its branch on the fake remote (gt-9rhpfd).
func seedAheadReady(h *harness, submitted time.Time, id string, priority int) {
	is := gateAheadIssue(id, "opal", submitted)
	is.Priority = priority
	h.bd.Seed(*is)
	h.remote.tips["polecat/opal/"+id+"+x1"] = tipHead
}

// leaveReady takes id off the ready board, as a landing or a close does.
func leaveReady(t *testing.T, h *harness, id string) {
	t.Helper()
	if err := h.bd.Update(id, beads.UpdateOptions{RemoveLabels: []string{land.LabelReadyToLand}}); err != nil {
		t.Fatalf("taking %s off the ready board: %v", id, err)
	}
}

// landingOrder is the beads the pass handed the lander, in the order it ran.
func landingOrder(h *harness) string {
	var ids []string
	for _, call := range h.lander.calls {
		ids = append(ids, call.BeadID)
	}
	return strings.Join(ids, ",")
}

// TestGateAheadOrderAfterARefusedFront pins the preference's two edges. A front
// whose landing was refused leaves no preference though it gated gt-next, so
// the P0 that became ready while it ran lands next; the P0's landing then
// re-gates the recorded gt-next, keeping the preference so a newer P0 waits, or
// gates nothing, so the earlier record is unused and the newer P0 goes first
// (gt-9rhpfd).
func TestGateAheadOrderAfterARefusedFront(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		regates   bool
		wantOrder string
	}{
		{"the next landing gates again", true, "gt-front,gt-p0,gt-next,gt-zero"},
		{"the next landing gates nothing", false, "gt-front,gt-p0,gt-zero,gt-next"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			base := h.now
			seedAheadReady(h, base, "gt-front", 1)
			seedAheadReady(h, base.Add(time.Minute), "gt-next", 1)
			h.w.GateAheadMin = 2
			h.w.MainRed = mainGreen
			h.w.GateAhead = func(context.Context, land.Work, string) bool { return true }
			h.lander.fn = func(_ int, w land.Work) (land.Result, error) {
				switch w.BeadID {
				case "gt-front":
					// The refused front gates gt-next, leaves the board, and a P0
					// becomes ready while it lands.
					h.w.OnCandidateBuilt(w, frontMerged)
					leaveReady(t, h, "gt-front")
					seedAheadReady(h, base.Add(2*time.Minute), "gt-p0", 0)
					return land.Result{}, &land.Rejection{Kind: land.RejectGate, Reason: "gate failed on the merged tree", Rework: true}
				case "gt-p0":
					// The newer P0 becomes ready only after this gate, so the
					// preference names gt-next exactly when the landing gates
					// again.
					if tc.regates {
						h.w.OnCandidateBuilt(w, frontMerged)
					}
					seedAheadReady(h, base.Add(3*time.Minute), "gt-zero", 0)
				}
				return land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp"}, nil
			}
			rep := h.w.Pass(context.Background())
			if rep.Landed != 3 || rep.Rejected != 1 {
				t.Fatalf("report %v; want three landings and the front's refusal", rep)
			}
			if got := landingOrder(h); got != tc.wantOrder {
				t.Fatalf("landing order %s; want %s", got, tc.wantOrder)
			}
		})
	}
}

// TestGateAheadOrderWhenTheGatedBeadLeft pins that a preference naming a bead
// the fresh list no longer holds is spent with the choice, not stalled on (gt-9rhpfd).
func TestGateAheadOrderWhenTheGatedBeadLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	base := h.now
	seedAheadReady(h, base, "gt-front", 1)
	seedAheadReady(h, base.Add(time.Minute), "gt-next", 1)
	h.w.GateAheadMin = 2
	h.w.MainRed = mainGreen
	h.w.GateAhead = func(context.Context, land.Work, string) bool { return true }
	h.lander.fn = func(_ int, w land.Work) (land.Result, error) {
		if w.BeadID == "gt-front" {
			// The front gates gt-next, which leaves the board; another bead becomes ready.
			h.w.OnCandidateBuilt(w, frontMerged)
			leaveReady(t, h, "gt-next")
			seedAheadReady(h, base.Add(2*time.Minute), "gt-other", 1)
		}
		return land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp"}, nil
	}
	rep := h.w.Pass(context.Background())
	if rep.Landed != 2 {
		t.Fatalf("report %v; want the front and the next bead landed", rep)
	}
	if got := landingOrder(h); got != "gt-front,gt-other" {
		t.Fatalf("landing order %s; want gt-front,gt-other: the recorded gt-next left the board", got)
	}
}

// TestGateAheadOrderIsNotCarriedPastAnEarlyReturn pins that the preference dies
// with the pass that set it, so a drain before the next choice stops it (gt-9rhpfd).
func TestGateAheadOrderIsNotCarriedPastAnEarlyReturn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	base := h.now
	seedAheadReady(h, base, "gt-front", 1)
	seedAheadReady(h, base.Add(time.Minute), "gt-next", 1)
	h.w.GateAheadMin = 2
	h.w.MainRed = mainGreen
	h.w.GateAhead = func(context.Context, land.Work, string) bool { return true }
	drained := false
	h.w.Draining = func() bool { return drained || h.drainGuard() }
	h.lander.fn = func(_ int, w land.Work) (land.Result, error) {
		if w.BeadID == "gt-front" {
			// The front gates gt-next; the daemon drains before the pass spends it.
			h.w.OnCandidateBuilt(w, frontMerged)
			leaveReady(t, h, "gt-front")
			drained = true
		}
		return land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp"}, nil
	}
	if rep := h.w.Pass(context.Background()); rep.Landed != 1 {
		t.Fatalf("first pass %v; want the front landed", rep)
	}
	drained = false
	h.lander.fn = nil
	seedAheadReady(h, base.Add(2*time.Minute), "gt-p0", 0)
	if rep := h.w.Pass(context.Background()); rep.Landed != 2 {
		t.Fatalf("second pass %v; want both beads landed", rep)
	}
	if got := landingOrder(h); got != "gt-front,gt-p0,gt-next" {
		t.Fatalf("landing order %s; want gt-front,gt-p0,gt-next: the preference must not outlive its pass", got)
	}
}
