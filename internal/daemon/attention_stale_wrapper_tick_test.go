package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

// staleWrapperItems returns the stale-wrapper items in st.
func staleWrapperItems(st attention.State) []attention.Item {
	var out []attention.Item
	for _, it := range st.Items {
		if it.Kind == attention.KindStaleWrapper {
			out = append(out, it)
		}
	}
	return out
}

// TestStaleWrapperTick: the attention tick runs the stale-wrapper collector
// through its registry entry. Two ticks with one behind wrapper hold one
// stale-wrapper item, since the key never holds the count; with no collector
// wired the tick raises none; a collector error on the second tick leaves the
// first tick's item, so an unreadable read never clears a real alarm
// (gt-autq32).
func TestStaleWrapperTick(t *testing.T) {
	t.Parallel()
	const rev = "0123456789abcdef0123456789abcdef01234567"
	const own = "fedcba9876543210fedcba9876543210fedcba98"
	const behindKey = "stale-wrapper:0123456789ab"
	behind := func(context.Context) ([]byte, error) { return []byte(rev + "\n"), nil }

	t.Run("two ticks with one behind wrapper hold one item", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, refusalsTick)
		f.src.staleWrapper = &staleWrapperCollector{
			read:    behind,
			history: &wrapperHistoryFake{held: true, behind: 2},
			own:     own,
		}
		f.tick(t, refusalsTick)
		st := f.tick(t, refusalsTick.Add(time.Minute))
		got := staleWrapperItems(st)
		if len(got) != 1 {
			t.Fatalf("two ticks hold %d stale-wrapper items, want 1: %+v", len(got), st.Items)
		}
		if got[0].Key != behindKey || got[0].Kind != attention.KindStaleWrapper {
			t.Errorf("item = %+v, want key %q kind %s", got[0], behindKey, attention.KindStaleWrapper)
		}
	})

	t.Run("with no collector the tick raises none", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, refusalsTick)
		var found bool
		for _, c := range f.src.collectors() {
			if c.kind == attention.KindStaleWrapper {
				found = true
			}
		}
		if !found {
			t.Fatal("collectors() has no stale-wrapper entry, so the nil collector is never read")
		}
		f.src.staleWrapper = nil
		st := f.tick(t, refusalsTick)
		if got := staleWrapperItems(st); len(got) != 0 {
			t.Fatalf("tick with no collector holds %d stale-wrapper items, want none: %+v", len(got), got)
		}
	})

	t.Run("a collector error leaves the previous item", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, refusalsTick)
		f.src.staleWrapper = &staleWrapperCollector{
			read:    behind,
			history: &wrapperHistoryFake{held: true, behind: 2},
			own:     own,
		}
		first := f.tick(t, refusalsTick)
		if got := staleWrapperItems(first); len(got) != 1 {
			t.Fatalf("the first tick holds %d stale-wrapper items, want 1: %+v", len(got), first.Items)
		}
		f.src.staleWrapper = &staleWrapperCollector{
			read: func(context.Context) ([]byte, error) {
				return nil, errors.New("reading the wrapper revision: permission denied")
			},
			history: &wrapperHistoryFake{held: true, behind: 2},
			own:     own,
		}
		st := f.tick(t, refusalsTick.Add(time.Minute))
		got := staleWrapperItems(st)
		if len(got) != 1 || got[0].Key != behindKey {
			t.Fatalf("after a collector error the tick holds %+v, want the previous %q item", got, behindKey)
		}
	})
}
