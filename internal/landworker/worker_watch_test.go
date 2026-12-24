package landworker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/land"
)

const watchBoom = "watch boom"

// unreadableTipRemote fails every read of the main tip, so the watch cannot
// see a direct push before a landing.
type unreadableTipRemote struct{ *fakeRemote }

func (r unreadableTipRemote) BranchTip(branch string) (string, error) {
	if branch == "main" {
		return "", errors.New("tip read boom")
	}
	return r.fakeRemote.BranchTip(branch)
}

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

// Red without the afterLanding check: the tip read failed, so the landing built
// on a direct push moved lastSeen past it and nothing tested the push.
func TestLandingOnAPushTheFailedWatchMissedIsFlagged(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	trig := &recordTrigger{}
	h.w.PostLand, h.w.WatchTarget = trig, "main"
	var logs []string
	h.w.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	h.remote.tips["main"] = "m1"
	h.w.Pass(context.Background())
	h.remote.tips["main"] = "m2"
	h.w.Remote = unreadableTipRemote{h.remote}
	h.seedReady(t, "gt-abc")
	h.lander.fn = func(int, land.Work) (land.Result, error) {
		return land.Result{LandedCommit: "landed1", Base: "m2"}, nil
	}
	h.w.Pass(context.Background())
	want := []PostLand{
		{Commit: "m2", Target: "main", Direct: true, From: "m1"},
		{BeadID: "gt-abc", Commit: "landed1", Target: "main"},
	}
	if len(trig.got) != len(want) || trig.got[0] != want[0] || trig.got[1] != want[1] {
		t.Fatalf("triggers %+v; want %+v", trig.got, want)
	}
	if line := "the direct-push watch did not run: tip \"\": tip read boom"; !strings.Contains(strings.Join(logs, "\n"), line) {
		t.Fatalf("logs %q; want a line with %q", logs, line)
	}
}

// A landing's base is not flagged when it is lastSeen, a recorded landing, or
// missing, or when there is no lastSeen. Each row is red without its guard.
func TestLandingBaseIsFlaggedOnlyWhenUnrecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		lastSeen string
		base     string
		recs     []land.LandingRecord
	}{
		{name: "base equal to lastSeen", lastSeen: "m1", base: "m1"},
		{name: "base a recorded landing", lastSeen: "m1", base: "m2",
			recs: []land.LandingRecord{{BeadID: "gt-old", Target: "main", LandedCommit: "m2"}}},
		{name: "no lastSeen yet", lastSeen: "", base: "m2"},
		{name: "empty base", lastSeen: "m1", base: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			trig := &recordTrigger{}
			h.w.PostLand, h.w.WatchTarget = trig, "main"
			h.w.Remote = unreadableTipRemote{h.remote}
			h.files.recs = tc.recs
			h.w.lastSeen = tc.lastSeen
			h.seedReady(t, "gt-abc")
			h.lander.fn = func(int, land.Work) (land.Result, error) {
				return land.Result{LandedCommit: "landed1", Base: tc.base}, nil
			}
			h.w.Pass(context.Background())
			want := PostLand{BeadID: "gt-abc", Commit: "landed1", Target: "main"}
			if len(trig.got) != 1 || trig.got[0] != want {
				t.Fatalf("triggers %+v; want only the landing %+v", trig.got, want)
			}
		})
	}
}
