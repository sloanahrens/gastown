package daemon

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
)

// outboxUnfiledItems runs the registered collector for the kind, so a dropped
// row fails here.
func outboxUnfiledItems(t *testing.T, s *attentionSources) []attention.Item {
	t.Helper()
	items, err := collectorFor(t, s, attention.KindOutboxUnfiled).collect(t.Context())
	if err != nil {
		t.Fatalf("collector: %v", err)
	}
	return items
}

// TestOutboxUnfiledCollectRaisesThresholdSeatAndClears: a source holding a seat
// at two failed polls and another at one raises one item, for the first seat;
// the item clears on the tick after the source drops it (gt-zulw5c).
func TestOutboxUnfiledCollectRaisesThresholdSeatAndClears(t *testing.T) {
	t.Parallel()
	fails := []attention.OutboxUnfiled{
		{Seat: "sbx-able", Rig: "gastown", Bead: "gt-able", Cause: "boom", Count: 2},
		{Seat: "sbx-baker", Rig: "gastown", Bead: "gt-baker", Cause: "boom", Count: 1},
	}
	s := &attentionSources{outboxUnfiled: func() []attention.OutboxUnfiled { return fails }}

	items := outboxUnfiledItems(t, s)
	if len(items) != 1 {
		t.Fatalf("the tick raised %d items, want the one seat at two polls: %+v", len(items), items)
	}
	if want := attention.RuleOutboxUnfiled + ":sbx-able"; items[0].Key != want {
		t.Errorf("the item key is %q, want %q", items[0].Key, want)
	}

	fails = nil
	if items := outboxUnfiledItems(t, s); len(items) != 0 {
		t.Errorf("the tick after the source dropped its seat raised %d items, want none: %+v", len(items), items)
	}
}

// TestOutboxUnfiledCollectNilSourceRaisesNothing: a sources value without the
// outbox source raises nothing and returns no error, so the other collectors'
// tests see no change (gt-zulw5c).
func TestOutboxUnfiledCollectNilSourceRaisesNothing(t *testing.T) {
	t.Parallel()
	s := &attentionSources{}
	items, err := collectorFor(t, s, attention.KindOutboxUnfiled).collect(t.Context())
	if err != nil {
		t.Fatalf("collector: %v", err)
	}
	if len(items) != 0 {
		t.Errorf("a nil source raised %d items, want none: %+v", len(items), items)
	}
}

// TestOutboxUnfiledProductionSourceMapsRig: the production source maps each
// failed seat to the rig its sandbox record names. A seat with no record and a
// seat whose record cannot be parsed keep an empty rig, and their items still
// raise (gt-zulw5c).
func TestOutboxUnfiledProductionSourceMapsRig(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	outboxPollRawRecord(t, town, "sbx-bad", "{not json")
	d := &Daemon{config: &Config{TownRoot: town}}
	rec := d.outboxPollFiledRecord(town)
	for _, seat := range []string{"sbx-able", "sbx-bad", "sbx-gone"} {
		for range 2 {
			rec.recordFailure(seat, "gt-"+seat, errors.New("boom"))
		}
	}

	got := d.productionOutboxUnfiled()()
	want := []attention.OutboxUnfiled{
		{Seat: "sbx-able", Rig: "gastown", Bead: "gt-sbx-able", Cause: "boom", Count: 2},
		{Seat: "sbx-bad", Rig: "", Bead: "gt-sbx-bad", Cause: "boom", Count: 2},
		{Seat: "sbx-gone", Rig: "", Bead: "gt-sbx-gone", Cause: "boom", Count: 2},
	}
	if len(got) != len(want) {
		t.Fatalf("the source holds %d seats, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("seat %d is %+v, want %+v", i, got[i], want[i])
		}
	}

	items := outboxUnfiledItems(t, &attentionSources{outboxUnfiled: d.productionOutboxUnfiled()})
	if len(items) != 3 {
		t.Fatalf("the tick raised %d items, want one per seat at two polls: %+v", len(items), items)
	}
	if items[0].Rig != "gastown" || items[1].Rig != "" || items[2].Rig != "" {
		t.Errorf("the item rigs are %q, %q, %q, want gastown, empty, empty", items[0].Rig, items[1].Rig, items[2].Rig)
	}
}
