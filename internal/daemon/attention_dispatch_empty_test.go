package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

// dispatchEmptyCollect runs the dispatch-empty collector registered in
// collectors(), so a dropped entry fails here.
func dispatchEmptyCollect(t *testing.T, r *idleRig) []attention.Item {
	t.Helper()
	r.f.src.now = r.now
	for _, c := range r.f.src.collectors() {
		if c.kind == attention.KindDispatchEmpty && c.collect != nil {
			return r.f.collect(t, c.collect)
		}
	}
	t.Fatal("no dispatch-empty collector in collectors()")
	return nil
}

func TestDispatchEmptyRaisesAfterThirtyMinutes(t *testing.T) {
	t.Parallel()
	r := newIdleRig(t)
	// Ticks one minute apart: 30 empty ticks span 29 minutes, one tick short.
	r.observe(idleTick(), int(attentionDispatchEmptyAfter/time.Minute))
	if got := dispatchEmptyCollect(t, r); len(got) != 0 {
		t.Fatalf("raised one tick short of %s: %+v", attentionDispatchEmptyAfter, got)
	}
	r.observe(idleTick(), 1)
	items := dispatchEmptyCollect(t, r)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one", items)
	}
	it := items[0]
	if it.Key != dispatchEmptyKey || it.Kind != attention.KindDispatchEmpty || it.Severity != attention.SeverityMedium {
		t.Errorf("item = %+v", it)
	}
	if rule := attention.RuleFor(it); rule != attention.RuleDispatchEmpty {
		t.Errorf("rule = %q", rule)
	}
	if !strings.Contains(it.Summary, "30m") {
		t.Errorf("summary %q does not name how long the run has lasted", it.Summary)
	}
}

func TestDispatchEmptyDoesNotRaise(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		set  func(r *idleRig)
	}{
		{"under an operator dispatch hold", func(r *idleRig) { r.hold = "operator dispatch hold present" }},
		{"with a nil tracker reader", func(r *idleRig) { r.f.src.dispatchIdle = nil }},
		{"when the newest tick is stale", func(r *idleRig) { r.now = r.now.Add(attentionDispatchIdleFresh + time.Minute) }},
		{"when the newest tick is not empty", func(r *idleRig) { r.observe(idleTick(overlapLine), 1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newIdleRig(t)
			r.observe(idleTick(), int(attentionDispatchEmptyAfter/time.Minute)+1)
			tc.set(r)
			if got := dispatchEmptyCollect(t, r); len(got) != 0 {
				t.Fatalf("raised: %+v", got)
			}
		})
	}
}
