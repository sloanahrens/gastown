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

func TestTierBudgetStaleCollect(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	write := func(t *testing.T, f *attentionFixture, rec tiersweep.BudgetRecord) {
		t.Helper()
		if err := tiersweep.WriteBudgetRecord(filepath.Join(filepath.Dir(tierSweepStatePath(f.d.config.TownRoot, "gastown")), "gastown-budget.json"), rec); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("an old record gives the stale item and both when both apply", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.d.patrolConfig.Patrols.TierSweep = &TierSweepConfig{Enabled: true}
		old := tiersweep.BudgetRecord{At: now.Add(-73 * time.Hour)}
		write(t, f, old)
		wantStale, _ := attention.TierBudgetStaleItem(old, now)
		items, err := f.src.collectTierBudget(t.Context())
		if err != nil || len(items) != 1 || items[0] != wantStale {
			t.Fatalf("items = %+v, %v; want [%+v]", items, err, wantStale)
		}
		both := old
		both.Over = []tiersweep.BudgetOver{{Package: "internal/a", Kind: "cpu", Firm: true, Confirmed: true, Seconds: 11}}
		write(t, f, both)
		wantOver, _ := attention.TierBudgetItem(both)
		items, err = f.src.collectTierBudget(t.Context())
		if err != nil || len(items) != 2 || items[0] != wantOver || items[1] != wantStale {
			t.Fatalf("items = %+v, %v; want [%+v %+v]", items, err, wantOver, wantStale)
		}
	})
	t.Run("the patrol off gives no stale item", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		write(t, f, tiersweep.BudgetRecord{At: now.Add(-73 * time.Hour)})
		if items, err := f.src.collectTierBudget(t.Context()); err != nil || len(items) != 0 {
			t.Fatalf("items = %+v, %v; want none and no error", items, err)
		}
	})
	t.Run("an unreadable file gives the read error alone", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.d.patrolConfig.Patrols.TierSweep = &TierSweepConfig{Enabled: true}
		write(t, f, tiersweep.BudgetRecord{At: now.Add(-73 * time.Hour)})
		p := filepath.Join(filepath.Dir(tierSweepStatePath(f.d.config.TownRoot, "gastown")), "gastown-budget.json")
		if err := os.WriteFile(p, []byte("not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		items, err := f.src.collectTierBudget(t.Context())
		if err == nil || !strings.Contains(err.Error(), "read budget record") || len(items) != 0 {
			t.Fatalf("items = %+v, err = %v; want no items and the read budget record error", items, err)
		}
	})
}
