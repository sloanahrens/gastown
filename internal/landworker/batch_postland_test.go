package landworker

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/land"
)

// batchPostLandPass lands one batch of gt-a, gt-b and gt-c with the watch
// armed: main last seen at m1, and the batch's push moving its tip to the
// newest landed commit the batch reports.
func batchPostLandPass(t *testing.T, fn func([]land.Work) ([]land.BatchOutcome, error)) (*harness, *recordTrigger, Report) {
	t.Helper()
	h, bl, _ := newBatchDrainHarness(t, "gt-a", "gt-b", "gt-c")
	trig := &recordTrigger{}
	h.w.PostLand, h.w.WatchTarget, h.w.lastSeen = trig, "main", "m1"
	h.remote.tips["main"] = "m1"
	bl.fn = func(ws []land.Work) ([]land.BatchOutcome, error) {
		out, err := fn(ws)
		for _, o := range out {
			if o.Result.LandedCommit != "" {
				h.remote.tips["main"] = o.Result.LandedCommit
			}
		}
		return out, err
	}
	return h, trig, h.w.Pass(context.Background())
}

func stacked(ws []land.Work, bases [3]string) []land.BatchOutcome {
	ids := []string{ws[0].BeadID, ws[1].BeadID, ws[2].BeadID}
	return []land.BatchOutcome{
		{Work: ws[0], Result: land.Result{LandedCommit: "aaa", Base: bases[0], BatchBeads: ids}},
		{Work: ws[1], Result: land.Result{LandedCommit: "bbb", Base: bases[1], BatchBeads: ids}},
		{Work: ws[2], Result: land.Result{LandedCommit: "ccc", Base: bases[2], BatchBeads: ids}},
	}
}

// TestBatchTriggersPostLandOnce: a three-member batch triggers post-land once,
// at the top member's commit, not once per member.
func TestBatchTriggersPostLandOnce(t *testing.T) {
	t.Parallel()
	_, trig, rep := batchPostLandPass(t, func(ws []land.Work) ([]land.BatchOutcome, error) {
		return stacked(ws, [3]string{"m1", "aaa", "bbb"}), nil
	})
	want := PostLand{BeadID: "gt-c", Commit: "ccc", Target: "main"}
	if rep.Landed != 3 || len(trig.got) != 1 || trig.got[0] != want {
		t.Fatalf("report %v triggers %+v; want three landed and one trigger %+v", rep, trig.got, want)
	}
}

// A landed batch runs one direct-push check, for its first landed member's
// base, and none when that base is known or no member landed.
func TestBatchDirectPushCheckIsForTheBatchBase(t *testing.T) {
	t.Parallel()
	reject := func() *land.Rejection {
		return &land.Rejection{Kind: land.RejectGate, Reason: "red", Rework: true}
	}
	top := PostLand{BeadID: "gt-c", Commit: "ccc", Target: "main"}
	direct := PostLand{Commit: "m2", Target: "main", Direct: true, From: "m1"}
	for _, tc := range []struct {
		name string
		fn   func([]land.Work) ([]land.BatchOutcome, error)
		want []PostLand
	}{
		{
			name: "an unseen base runs one direct-push check for the batch's base",
			fn: func(ws []land.Work) ([]land.BatchOutcome, error) {
				return stacked(ws, [3]string{"m2", "aaa", "bbb"}), nil
			},
			want: []PostLand{direct, top},
		},
		{
			name: "a rejected member first still takes the first landed member's base",
			fn: func(ws []land.Work) ([]land.BatchOutcome, error) {
				out := stacked(ws, [3]string{"", "m2", "bbb"})
				out[0].Result, out[0].Err = land.Result{}, reject()
				return out, nil
			},
			want: []PostLand{direct, top},
		},
		{
			name: "an earlier landing finished beside a landed batch gets no follow-up of its own",
			fn: func(ws []land.Work) ([]land.BatchOutcome, error) {
				out := stacked(ws, [3]string{"", "m1", "bbb"})
				out[0].Result = land.Result{LandedCommit: "old", Base: "x"}
				return out, nil
			},
			want: []PostLand{top},
		},
		{
			name: "a record-incomplete top member is still the top",
			fn: func(ws []land.Work) ([]land.BatchOutcome, error) {
				out := stacked(ws, [3]string{"m1", "aaa", "bbb"})
				out[2].Err = &land.RecordError{Result: out[2].Result, Err: errors.New("record failed")}
				return out, nil
			},
			want: []PostLand{top},
		},
		{
			name: "a batch that landed no member runs no follow-up",
			fn: func(ws []land.Work) ([]land.BatchOutcome, error) {
				out := stacked(ws, [3]string{"m2", "aaa", "bbb"})
				for i := range out {
					out[i].Result, out[i].Err = land.Result{}, reject()
				}
				return out, nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, trig, _ := batchPostLandPass(t, tc.fn)
			if !slices.Equal(trig.got, tc.want) {
				t.Fatalf("post-land triggers %+v; want %+v", trig.got, tc.want)
			}
			if tc.want == nil && h.w.lastSeen != "m1" {
				t.Errorf("lastSeen = %q; want the pre-batch tip m1", h.w.lastSeen)
			}
		})
	}
}

// A batched member still tells the red-main owner once per landing, and a
// deferred landing's revert waits for its bookkeeping job.
func TestBatchTellsTheRedMainOwnerPerMember(t *testing.T) {
	t.Parallel()
	h, bl, _ := newBatchDrainHarness(t, "gt-a", "gt-b", "gt-c")
	hooks := &fakeRevertHooks{}
	h.w.Reverts = hooks
	bl.fn = func(ws []land.Work) ([]land.BatchOutcome, error) {
		out := stacked(ws, [3]string{"m1", "aaa", "bbb"})
		out[1].Result.Deferred = &land.LandingRecord{}
		return out, nil
	}
	h.w.Pass(context.Background())
	if got := strings.Join(hooks.landed, ","); got != "gt-a@aaa,gt-c@ccc" {
		t.Fatalf("RevertLanded calls %q; want the non-deferred members once each", got)
	}
}
