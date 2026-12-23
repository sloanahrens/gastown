package daemon

import (
	"context"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
)

// grantsCollector returns the attention collector wired for the grants kind,
// through the same collectors() list the queue reads.
func grantsCollector(t *testing.T, s *attentionSources) attentionCollector {
	t.Helper()
	for _, c := range s.collectors() {
		if c.kind == attention.KindDoltGrantsMissing {
			return c
		}
	}
	t.Fatalf("collectors() has no row for %s", attention.KindDoltGrantsMissing)
	return attentionCollector{}
}

// TestDoltGrantsStepCollectReturnsHeldItem: the attention queue's grants row
// lists the item the grants check holds, under the grants kind. Without the
// row or the sources' wiring, no item is listed.
func TestDoltGrantsStepCollectReturnsHeldItem(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, refusalsTick)
	f.d.doltGrants.set(&attention.Item{
		Key:      doltGrantsKey,
		Kind:     attention.KindDoltGrantsMissing,
		Severity: attention.SeverityLow,
		Summary:  "Dolt databases with no SELECT grant: bdgwsql@%: pe",
	})
	s := f.d.attentionSources(refusalsTick)
	items, err := grantsCollector(t, s).collect(context.Background())
	if err != nil {
		t.Fatalf("collect() error = %v, want nil", err)
	}
	if len(items) != 1 || items[0].Kind != attention.KindDoltGrantsMissing {
		t.Fatalf("collect() = %+v, want one item of kind %s", items, attention.KindDoltGrantsMissing)
	}
}

// TestDoltGrantsStepCollectEmptyRaisesNothing: with no item held, the grants
// row raises none.
func TestDoltGrantsStepCollectEmptyRaisesNothing(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, refusalsTick)
	s := f.d.attentionSources(refusalsTick)
	items, err := grantsCollector(t, s).collect(context.Background())
	if err != nil {
		t.Fatalf("collect() error = %v, want nil", err)
	}
	if len(items) != 0 {
		t.Fatalf("collect() = %+v, want none", items)
	}
}

// TestDoltGrantsStepRunsCheck: the heartbeat runs the grants step right after
// the image step, and the step runs the check through its read seam, so a read
// that finds bdgwsql without SELECT on pe leaves one item held.
func TestDoltGrantsStepRunsCheck(t *testing.T) {
	t.Parallel()
	at := -1
	for i, step := range heartbeatSteps {
		if step.name == "dolt-grants" {
			at = i
		}
	}
	if at < 1 || heartbeatSteps[at-1].name != "dolt-image" {
		t.Fatalf("dolt-grants is at heartbeat index %d, want directly after dolt-image", at)
	}
	f := newAttentionFixture(t, refusalsTick)
	fake := &doltGrantsFakeRead{read: doltGrantsMissingPE()}
	f.d.doltGrants.read = fake.Read
	f.d.checkDoltGrants()
	if fake.calls != 1 {
		t.Fatalf("the read ran %d times, want 1", fake.calls)
	}
	wantDoltGrantsItem(t, &f.d.doltGrants, "Dolt databases with no SELECT grant: bdgwsql@%: pe")
}
