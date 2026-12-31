package landworker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// TestBatchRecoveryAfterReadBack: a two-member batch whose outcomes each report
// a failed read-back settles both as failed read-backs without calling Land and
// announces each; once the clock passes readBackBackoff the next pass lands each
// work once more.
func TestBatchRecoveryAfterReadBack(t *testing.T) {
	t.Parallel()
	rb := &land.InfraError{Stage: "read-back", Err: fmt.Errorf("%w: tip is x", land.ErrReadBack)}
	calls := 0
	h, bl, rep, _ := runBatchPass(t, 3, []string{"gt-a", "gt-b"}, func(ws []land.Work) ([]land.BatchOutcome, error) {
		calls++
		out := make([]land.BatchOutcome, len(ws))
		for i, w := range ws {
			if calls == 1 {
				out[i] = land.BatchOutcome{Work: w, Err: rb}
				continue
			}
			out[i] = land.BatchOutcome{Work: w, Result: land.Result{LandedCommit: "cccccccccc", PatchID: "pppppppppp"}}
		}
		return out, nil
	})
	if rep.Failed != 2 || len(h.lander.calls) != 0 || batchIDs(bl.batches) != "gt-a+gt-b" {
		t.Fatalf("first pass report=%v Land=%d batches=%s; want two read-back failures, no Land call and one batch", rep, len(h.lander.calls), batchIDs(bl.batches))
	}
	for _, id := range []string{"gt-a", "gt-b"} {
		if cs := h.comments(t, id); len(cs) != 1 || !strings.Contains(cs[0], "read-back") {
			t.Fatalf("%s comments %q; want one read-back announcement", id, cs)
		}
	}
	h.now = h.now.Add(readBackBackoff + time.Minute)
	rep = h.w.Pass(context.Background())
	if rep.Landed != 2 || len(h.lander.calls) != 0 || batchIDs(bl.batches) != "gt-a+gt-b|gt-a+gt-b" {
		t.Fatalf("next pass report=%v Land=%d batches=%s; want each work landed once in one batch", rep, len(h.lander.calls), batchIDs(bl.batches))
	}
	if got := strings.Join(h.afterLand, ","); got != "gt-a@opal,gt-b@opal" {
		t.Fatalf("after-landing hooks %q; want each work landed once", got)
	}
}

// TestBatchRecoveryAfterRecordFailure: a batch whose one member reports a
// *land.RecordError leaves that member queued for repair and the other counted
// as landed; the next pass calls Land for the failed member only.
func TestBatchRecoveryAfterRecordFailure(t *testing.T) {
	t.Parallel()
	resA := land.Result{LandedCommit: "aaaaaaaaaa"}
	h, bl, rep, _ := runBatchPass(t, 3, []string{"gt-a", "gt-b"}, func(ws []land.Work) ([]land.BatchOutcome, error) {
		return []land.BatchOutcome{
			{Work: ws[0], Result: resA, Err: &land.RecordError{Result: resA, Err: errors.New("record failed")}},
			{Work: ws[1], Result: land.Result{LandedCommit: "bbbbbbbbbb", PatchID: "pppppppppp"}},
		}, nil
	})
	if rep.Landed != 2 || len(h.lander.calls) != 0 || strings.Join(h.afterLand, ",") != "gt-b@opal" || batchIDs(bl.batches) != "gt-a+gt-b" {
		t.Fatalf("first pass report=%v Land=%d afterLanded=%v batches=%s; want gt-b landed and gt-a's record left open", rep, len(h.lander.calls), h.afterLand, batchIDs(bl.batches))
	}
	// The landing cleanup removes the ready labels, so the next pass reaches
	// the failed member's record through the repair path rather than the ready list.
	for _, id := range []string{"gt-a", "gt-b"} {
		if err := h.bd.Update(id, beads.UpdateOptions{RemoveLabels: []string{land.LabelReadyToLand}}); err != nil {
			t.Fatal(err)
		}
	}
	rep = h.w.Pass(context.Background())
	if got := landedOrder(h.lander.calls); got != "gt-a" || rep.Repaired != 1 || len(bl.batches) != 1 {
		t.Fatalf("next pass Land=%s report=%v batches=%s; want Land for gt-a only", got, rep, batchIDs(bl.batches))
	}
	if got := strings.Join(h.afterLand, ","); got != "gt-b@opal,gt-a@opal" {
		t.Fatalf("after-landing hooks %q; want gt-b once and gt-a once after its repair", got)
	}
}
