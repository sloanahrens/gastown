package attention

import (
	"slices"
	"testing"
)

// TestOutboxUnfiledItems pins the threshold, the sort, the unchanged cause and
// the Rig field: one high item per seat at two or more failed polls, none at
// one (gt-xpcgzb).
func TestOutboxUnfiledItems(t *testing.T) {
	t.Parallel()

	const cause = "write failed: permission denied"
	fails := []OutboxUnfiled{
		{Seat: "opal", Rig: "gastown", Bead: "gt-b2", Cause: "second cause", Count: 3},
		{Seat: "nux", Rig: "gastown", Bead: "gt-b1", Cause: cause, Count: 2},
		{Seat: "amber", Rig: "devops", Bead: "gt-b3", Cause: "third cause", Count: 1},
	}
	want := []Item{
		{Key: RuleOutboxUnfiled + ":nux", Kind: KindOutboxUnfiled, Severity: SeverityHigh, Rig: "gastown",
			Summary: "seat nux: its escalation about gt-b1 has not been filed for 2 polls: " + cause},
		{Key: RuleOutboxUnfiled + ":opal", Kind: KindOutboxUnfiled, Severity: SeverityHigh, Rig: "gastown",
			Summary: "seat opal: its escalation about gt-b2 has not been filed for 3 polls: second cause"},
	}
	if got := OutboxUnfiledItems(fails); !slices.Equal(got, want) {
		t.Fatalf("OutboxUnfiledItems = %+v, want %+v", got, want)
	}
	if fails[0].Seat != "opal" {
		t.Errorf("input order changed to %q, want the caller's slice left alone", fails[0].Seat)
	}
}
