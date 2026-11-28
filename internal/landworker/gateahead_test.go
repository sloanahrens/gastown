package landworker

import (
	"context"
	"testing"

	"github.com/steveyegge/gastown/internal/land"
)

// frontMerged is the merge commit the test lander reports for the front.
const frontMerged = "3333333333333333333333333333333333333333"

// mainGreen and mainRed are the MainRed readers the gate-ahead rows use.
func mainGreen() bool { return false }
func mainRed() bool   { return true }

// landFront seeds ids as landable submissions, puts each branch on origin, and
// has the lander report frontMerged to the hook while gt-front lands.
func landFront(h *harness, ids ...string) {
	seedGateAhead(h, h.now, ids...)
	for _, id := range ids {
		h.remote.tips["polecat/opal/"+id+"+x1"] = tipHead
	}
	h.lander.fn = func(_ int, w land.Work) (land.Result, error) {
		if w.BeadID == "gt-front" {
			h.w.OnCandidateBuilt(w, frontMerged)
		}
		return land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp"}, nil
	}
}

// TestWorkerGateAheadHandsTheNextBeadThePassContext: while the front lands,
// GateAhead gets the bead after it, the front's merge commit and the pass's
// own context, and the bead is recorded only on a true return (gt-i1xebx).
func TestWorkerGateAheadHandsTheNextBeadThePassContext(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer bool
		gated  string
	}{
		{"the hook says yes", true, "gt-next"},
		{"the hook says no", false, ""},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			landFront(h, "gt-front", "gt-next")
			h.w.GateAheadMin = 2
			h.w.MainRed = mainGreen
			var calls int
			var got land.Work
			var gotMerged string
			var gotCtx context.Context
			h.w.GateAhead = func(ctx context.Context, w land.Work, merged string) bool {
				calls++
				got, gotMerged, gotCtx = w, merged, ctx
				return tc.answer
			}
			passCtx := context.Background()
			h.w.Pass(passCtx)
			if calls != 1 || got.BeadID != "gt-next" || gotMerged != frontMerged || gotCtx != passCtx {
				t.Fatalf("GateAhead ran %d time(s) with bead %q, merged %q, pass context match %v; want once with gt-next, %q and the pass's context",
					calls, got.BeadID, gotMerged, gotCtx == passCtx, frontMerged)
			}
			if h.w.gatedAhead != tc.gated {
				t.Fatalf("gatedAhead = %q; want %q", h.w.gatedAhead, tc.gated)
			}
		})
	}
}

// TestWorkerGateAheadStartsNothing: with GateAhead nil, with no bead after the
// front, while the worker drains, or while MainRed is nil or red, nothing is
// gated ahead and nothing is recorded (gt-i1xebx, gt-dys3rs).
func TestWorkerGateAheadStartsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		hook     bool
		seeds    []string
		draining bool
		mainRed  func() bool
	}{
		{"GateAhead is nil", false, []string{"gt-front", "gt-next"}, false, mainGreen},
		{"no bead is after the front", true, []string{"gt-front"}, false, mainGreen},
		{"the worker is draining", true, []string{"gt-front", "gt-next"}, true, mainGreen},
		{"MainRed is nil", true, []string{"gt-front", "gt-next"}, false, nil},
		{"main is red", true, []string{"gt-front", "gt-next"}, false, mainRed},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			landFront(h, tc.seeds...)
			h.w.GateAheadMin = 1
			h.w.MainRed = tc.mainRed
			// The daemon starts draining while the front lands, so the hook
			// reads the flag mid-landing, as it would in production.
			var draining bool
			h.w.Draining = func() bool { return draining || h.drainGuard() }
			landed := h.lander.fn
			h.lander.fn = func(n int, w land.Work) (land.Result, error) {
				draining = tc.draining
				return landed(n, w)
			}
			var calls int
			if tc.hook {
				h.w.GateAhead = func(context.Context, land.Work, string) bool { calls++; return true }
			}
			h.w.Pass(context.Background())
			if calls != 0 || h.w.gatedAhead != "" {
				t.Fatalf("GateAhead ran %d time(s) and gatedAhead = %q; want neither", calls, h.w.gatedAhead)
			}
		})
	}
}

// TestWorkerGateAheadRefusesOutsideAPass: the hook reached with no pass running
// has no context to gate on, so it gates nothing and logs one line (gt-i1xebx).
func TestWorkerGateAheadRefusesOutsideAPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seedGateAhead(h, h.now, "gt-front", "gt-next")
	h.w.GateAheadMin = 2
	h.w.MainRed = mainGreen
	var lines int
	h.w.Logf = func(string, ...any) { lines++ }
	var calls int
	h.w.GateAhead = func(context.Context, land.Work, string) bool { calls++; return true }
	h.w.OnCandidateBuilt(land.Work{BeadID: "gt-front"}, frontMerged)
	if calls != 0 || h.w.gatedAhead != "" || lines != 1 {
		t.Fatalf("GateAhead ran %d time(s), gatedAhead = %q, %d log line(s); want none and one line",
			calls, h.w.gatedAhead, lines)
	}
}
