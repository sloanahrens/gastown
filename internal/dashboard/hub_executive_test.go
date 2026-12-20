package dashboard

import (
	"context"
	"testing"
	"time"
)

var executiveNow = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

func TestPollExecutiveStoresTheViewAndPassesADeadline(t *testing.T) {
	t.Parallel()

	var deadline time.Time
	h := NewHub(Config{Now: func() time.Time { return executiveNow }, Executive: func(ctx context.Context) *Executive {
		deadline, _ = ctx.Deadline()
		return &Executive{Month: "2026-12", Percent: 42}
	}})
	h.pollExecutive()
	if got := h.State().Executive; deadline.IsZero() || got == nil || got.Percent != 42 {
		t.Fatalf("deadline %v, State().Executive = %+v, want a deadline and the reader's view", deadline, got)
	}
}

func TestPollExecutiveNilKeepsTheEarlierView(t *testing.T) {
	t.Parallel()

	view := &Executive{Month: "2026-12", Percent: 42}
	next := func(context.Context) *Executive { e := view; view = nil; return e }
	h := NewHub(Config{Now: func() time.Time { return executiveNow }, Executive: next})
	h.pollExecutive()
	h.pollExecutive()
	if got := h.State().Executive; got == nil || got.Percent != 42 {
		t.Fatalf("State().Executive = %+v after a nil read, want the earlier view", got)
	}
}
