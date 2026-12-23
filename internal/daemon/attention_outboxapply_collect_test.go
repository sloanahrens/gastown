package daemon

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
)

// outboxApplyItems runs the registered collector for the kind (gt-eduqxx).
func outboxApplyItems(t *testing.T, s *attentionSources) []attention.Item {
	t.Helper()
	items, err := collectorFor(t, s, attention.KindOutboxApplyFailed).collect(t.Context())
	if err != nil {
		t.Fatalf("collector: %v", err)
	}
	return items
}

// TestAttentionOutboxApplyNotedFailureRaisesHighItem: a noted seat raises one
// high item keyed by the seat, carrying the apply error text (gt-eduqxx).
func TestAttentionOutboxApplyNotedFailureRaisesHighItem(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "apply boom")
	items := outboxApplyItems(t, &attentionSources{outboxApplyFailed: d.outboxApplyFailures})
	if len(items) != 1 || items[0].Key != attention.RuleOutboxApplyFailed+":sbx-able" ||
		items[0].Severity != attention.SeverityHigh || !strings.Contains(items[0].Summary, "apply boom") {
		t.Fatalf("the tick raised %+v, want one high item for sbx-able carrying the apply error", items)
	}
}

// TestAttentionOutboxApplyRepeatNoteKeepsOneItemWithNewestCause: a second note for
// the seat keeps one item at the higher count, with the newest cause (gt-eduqxx).
func TestAttentionOutboxApplyRepeatNoteKeepsOneItemWithNewestCause(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "first boom")
	d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "second boom")
	items := outboxApplyItems(t, &attentionSources{outboxApplyFailed: d.outboxApplyFailures})
	if len(items) != 1 || !strings.Contains(items[0].Summary, "(2 failed passes): second boom") {
		t.Fatalf("the tick raised %+v, want one item at two failed passes with the newest cause", items)
	}
}

// TestAttentionOutboxApplyClearedSeatRemovesItem: clearing the seat removes its
// item on the next tick (gt-eduqxx).
func TestAttentionOutboxApplyClearedSeatRemovesItem(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	d.noteOutboxApplyFailed("gastown", "sbx-able", "gt-able", "boom")
	s := &attentionSources{outboxApplyFailed: d.outboxApplyFailures}
	if n := len(outboxApplyItems(t, s)); n != 1 {
		t.Fatalf("the tick raised %d items before the clear, want one", n)
	}
	d.clearOutboxApplyFailed("sbx-able")
	if items := outboxApplyItems(t, s); len(items) != 0 {
		t.Errorf("the tick after the clear raised %+v, want none", items)
	}
}

// TestAttentionOutboxApplyNilSourceRaisesNothing: a nil source raises nothing
// and returns no error (gt-eduqxx).
func TestAttentionOutboxApplyNilSourceRaisesNothing(t *testing.T) {
	t.Parallel()
	if items := outboxApplyItems(t, &attentionSources{}); len(items) != 0 {
		t.Errorf("a nil source raised %+v, want none", items)
	}
}
