package landworker

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// TestPruneStored: the worker prunes the review-ahead store once, on its first
// successful ready list and before any review is offered, and never again. A
// failed list leaves the call for a later pass, a failed prune is one log line
// not repeated, a removal logs how many, and a nil field does nothing
// (gt-vlecqo).
func TestPruneStored(t *testing.T) {
	t.Parallel()

	t.Run("the first successful list prunes once with its beads", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		h.seedReady(t, "gt-def")
		var calls []map[string]bool
		var lines []string
		h.w.Logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
		h.w.PruneStored = func(keep map[string]bool) (int, error) {
			calls = append(calls, keep)
			return 2, nil
		}
		h.w.Pass(context.Background())
		h.w.Pass(context.Background())
		if len(calls) != 1 {
			t.Fatalf("two passes called PruneStored %d times; want once", len(calls))
		}
		if k := calls[0]; len(k) != 2 || !k["gt-abc"] || !k["gt-def"] {
			t.Fatalf("keep = %v; want exactly the listed gt-abc and gt-def", k)
		}
		if countLogs(lines, "pruned 2 review-ahead record(s)") != 1 {
			t.Fatalf("a prune of 2 logged %v; want one line saying 2", lines)
		}
	})

	t.Run("a failed list leaves the one prune for a later pass", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		var calls []map[string]bool
		h.w.PruneStored = func(keep map[string]bool) (int, error) {
			calls = append(calls, keep)
			return 0, nil
		}
		h.w.Beads = failingListStore{Fake: h.bd, err: errors.New("the store dropped the list")}
		if rep := h.w.Pass(context.Background()); rep.Failed == 0 || len(calls) != 0 {
			t.Fatalf("failed list: report %+v and %d prune calls; want a failure and none", rep, len(calls))
		}
		h.w.Beads = h.guard
		h.w.Pass(context.Background())
		if len(calls) != 1 || len(calls[0]) != 1 || !calls[0]["gt-abc"] {
			t.Fatalf("calls after the good pass = %v; want one keeping exactly gt-abc", calls)
		}
	})

	t.Run("an empty list leaves the one prune for a later pass", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		var calls []map[string]bool
		h.w.PruneStored = func(keep map[string]bool) (int, error) {
			calls = append(calls, keep)
			return 0, nil
		}
		h.w.Pass(context.Background())
		if len(calls) != 0 {
			t.Fatalf("an empty board called PruneStored %d times; want none", len(calls))
		}
		h.seedReady(t, "gt-abc")
		h.w.Pass(context.Background())
		if len(calls) != 1 || len(calls[0]) != 1 || !calls[0]["gt-abc"] {
			t.Fatalf("calls after the good pass = %v; want one keeping exactly gt-abc", calls)
		}
	})

	t.Run("a failed prune is one log line and is not repeated", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		var lines []string
		h.w.Logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
		calls := 0
		h.w.PruneStored = func(map[string]bool) (int, error) {
			calls++
			return 0, errors.New("store unreadable")
		}
		h.w.Pass(context.Background())
		h.w.Pass(context.Background())
		if calls != 1 {
			t.Fatalf("PruneStored called %d times; want the one failed call", calls)
		}
		if n := countLogs(lines, "pruning the review-ahead store: store unreadable"); n != 1 {
			t.Fatalf("a failed prune logged %d lines (%v); want one", n, lines)
		}
	})

	t.Run("a nil field prunes nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		var lines []string
		h.w.Logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
		h.w.Pass(context.Background())
		if n := countLogs(lines, "review-ahead store"); n != 0 {
			t.Fatalf("a nil PruneStored logged %v; want nothing about the store", lines)
		}
	})
}
