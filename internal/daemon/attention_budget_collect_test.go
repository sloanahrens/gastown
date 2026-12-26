package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

func TestCollectTierBudget(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	collect := func(t *testing.T, f *attentionFixture) ([]attention.Item, error) {
		t.Helper()
		for _, c := range f.src.collectors() {
			if c.kind == attention.KindTierBudgetOver {
				return c.collect(t.Context())
			}
		}
		t.Fatal("no tier-budget-over collector in collectors()")
		return nil, nil
	}
	t.Run("a confirmed overrun gives one item", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		rec := tiersweep.BudgetRecord{At: now, Over: []tiersweep.BudgetOver{{Package: "internal/a", Kind: "cpu", Firm: true, Confirmed: true, Seconds: 11}}}
		if err := tiersweep.WriteBudgetRecord(filepath.Join(filepath.Dir(tierSweepStatePath(f.d.config.TownRoot, "gastown")), "gastown-budget.json"), rec); err != nil {
			t.Fatal(err)
		}
		items, err := collect(t, f)
		if want, ok := attention.TierBudgetItem(rec); err != nil || !ok || len(items) != 1 || items[0] != want {
			t.Fatalf("items = %+v, %v; want [%+v] from TierBudgetItem", items, err, want)
		}
	})
	t.Run("a missing record gives none", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		if items, err := collect(t, f); err != nil || len(items) != 0 {
			t.Fatalf("items = %+v, %v; want none and no error", items, err)
		}
	})
	t.Run("a record that is not JSON gives the collector's error", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		p := filepath.Join(filepath.Dir(tierSweepStatePath(f.d.config.TownRoot, "gastown")), "gastown-budget.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := collect(t, f); err == nil || !strings.Contains(err.Error(), "read budget record") {
			t.Fatalf("err = %v, want the read budget record error", err)
		}
	})
}
