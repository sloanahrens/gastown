package attention

import (
	"slices"
	"testing"
)

// TestOutboxApplyFailedItems pins one high item per failed seat carrying the
// apply error and the bead, sorted by seat, and none for an empty list (gt-hiu6h7).
func TestOutboxApplyFailedItems(t *testing.T) {
	t.Parallel()
	const cause = "shim: unknown flag --add-label"
	fails := []OutboxApplyFailed{
		{Seat: "opal", Rig: "gastown", Bead: "gt-b2", Cause: "second cause", Count: 3},
		{Seat: "nux", Rig: "gastown", Bead: "gt-b1", Cause: cause, Count: 1},
	}
	want := []Item{
		{Key: RuleOutboxApplyFailed + ":nux", Kind: KindOutboxApplyFailed, Severity: SeverityHigh, Rig: "gastown",
			Summary: "seat nux: the outbox result for gt-b1 was not applied (1 failed passes): " + cause},
		{Key: RuleOutboxApplyFailed + ":opal", Kind: KindOutboxApplyFailed, Severity: SeverityHigh, Rig: "gastown",
			Summary: "seat opal: the outbox result for gt-b2 was not applied (3 failed passes): second cause"},
	}
	if got := OutboxApplyFailedItems(fails); !slices.Equal(got, want) {
		t.Fatalf("OutboxApplyFailedItems = %+v, want %+v", got, want)
	}
	if got := OutboxApplyFailedItems(nil); len(got) != 0 {
		t.Errorf("OutboxApplyFailedItems(nil) = %+v, want no item", got)
	}
}
