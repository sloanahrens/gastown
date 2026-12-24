package landworker

import (
	"context"
	"fmt"
	"testing"

	"github.com/steveyegge/gastown/internal/land"
)

const watchBoom = "watch boom"

// panicTipRemote panics on the first read of the watch target's tip.
type panicTipRemote struct {
	*fakeRemote
	panicked bool
}

func (r *panicTipRemote) BranchTip(branch string) (string, error) {
	if branch == "main" && !r.panicked {
		r.panicked = true
		panic(watchBoom)
	}
	return r.fakeRemote.BranchTip(branch)
}

// Red without the call in landOne: a direct push is watched before the bead lands.
func TestLandOneWatchesTheTargetBeforeALanding(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	trig := &recordTrigger{}
	h.w.PostLand, h.w.WatchTarget = trig, "main"
	h.remote.tips["main"] = "m1"
	h.w.Pass(context.Background())
	h.remote.tips["main"] = "m2"
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		if want := (PostLand{Commit: "m2", Target: "main", Direct: true, From: "m1"}); len(trig.got) != 1 || trig.got[0] != want {
			t.Errorf("triggers before the landing %+v; want %+v", trig.got, want)
		}
		h.remote.tips["main"] = "landed1"
		return land.Result{LandedCommit: "landed1"}, nil
	}
	h.w.Pass(context.Background())
}

// A draining worker reads no tip before a landing, and the landing still runs.
func TestLandOneDrainingReadsNoTargetTip(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.w.PostLand, h.w.WatchTarget = &recordTrigger{}, "main"
	h.w.Draining = func() bool { return true }
	h.seedReady(t, "gt-abc")
	var rep Report
	work := h.w.landingWork(land.Work{BeadID: "gt-abc", Branch: branch, Head: noteHead, Target: "main", Worker: "opal"}, "gt-abc", false)
	h.w.landOne(context.Background(), work, &rep)
	if len(h.lander.calls) != 1 || rep.Landed != 1 || h.remote.tipCalls != 0 {
		t.Fatalf("landings %d, landed %d, tip reads %d; want the landing and no tip read", len(h.lander.calls), rep.Landed, h.remote.tipCalls)
	}
}

// A panic in the watch parks no bead: the landing goes on and OnPanic runs once.
func TestLandOneWatchPanicLeavesTheLanding(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.w.PostLand, h.w.WatchTarget = &recordTrigger{}, "main"
	h.w.Remote = &panicTipRemote{fakeRemote: h.remote}
	h.seedReady(t, "gt-abc")
	var panics []string
	h.w.OnPanic = func(r any) { panics = append(panics, fmt.Sprint(r)) }
	rep := h.w.Pass(context.Background())
	if rep.Landed != 1 || h.w.bead("gt-abc").parked {
		t.Fatalf("report %v; want gt-abc landed and not parked", rep)
	}
	if len(panics) != 1 || panics[0] != watchBoom {
		t.Fatalf("OnPanic %q; want the watch's panic once", panics)
	}
}
