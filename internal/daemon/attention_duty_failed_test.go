package daemon

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// dutyFailedCollect runs the kind's collectors() entry, so a dropped row fails here.
func dutyFailedCollect(t *testing.T, townRoot string) ([]attention.Item, error) {
	t.Helper()
	s := &attentionSources{d: &Daemon{config: &Config{TownRoot: townRoot}}}
	for _, c := range s.collectors() {
		if c.kind == attention.KindDutyFailed && c.collect != nil {
			return c.collect(t.Context())
		}
	}
	t.Fatal("no duty-failed collector in collectors()")
	return nil, nil
}

// TestReconcilerParkItemPerDuty: two parked duties and a running one give one
// high item each, keyed duty-failed:<duty>, naming the duty, park time and
// reason; the running duty gives none.
func TestReconcilerParkItemPerDuty(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	parkedAt := now.Add(-5 * time.Minute)
	root := t.TempDir()
	obs := []reconcile.Observation{{Duty: "backup", Verdict: reconcile.VerdictOK}, {Duty: "gc:gt", Verdict: reconcile.VerdictOverdue}, {Duty: "dolt", Verdict: reconcile.VerdictOK}}
	if err := WriteDutyState(root, now, obs, nil); err != nil {
		t.Fatal(err)
	}
	want := []struct{ duty, reason string }{{"backup", "backup failed"}, {"gc:gt", "gc failed"}}
	for _, p := range want {
		if err := ParkDuty(root, p.duty, parkedAt, p.reason); err != nil {
			t.Fatal(err)
		}
	}
	items, err := dutyFailedCollect(t, root)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	byKey := make(map[string]attention.Item, len(items))
	for _, it := range items {
		byKey[it.Key] = it
	}
	if len(byKey) != len(want) {
		t.Fatalf("items = %+v, want one per parked duty and none for the running one", items)
	}
	for _, p := range want {
		it, ok := byKey[dutyFailedKeyPrefix+p.duty]
		if !ok || it.Kind != attention.KindDutyFailed || it.Severity != attention.SeverityHigh {
			t.Errorf("no high %q item keyed %q in %+v", attention.KindDutyFailed, dutyFailedKeyPrefix+p.duty, items)
			continue
		}
		for _, part := range []string{p.duty, parkedAt.Format(time.RFC3339), p.reason} {
			if !strings.Contains(it.Summary, part) {
				t.Errorf("summary = %q, want %q", it.Summary, part)
			}
		}
	}
}

// TestReconcilerParkItemNoRecord: no record means nothing parked, so no items and no error.
func TestReconcilerParkItemNoRecord(t *testing.T) {
	t.Parallel()
	if items, err := dutyFailedCollect(t, t.TempDir()); err != nil || len(items) != 0 {
		t.Fatalf("collect with no record = %+v, %v; want no items and no error", items, err)
	}
}

// TestReconcilerParkItemUnreadable: a record that does not decode fails the
// collection, so the previous items stand.
func TestReconcilerParkItemUnreadable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := WriteDutyState(root, time.Time{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dutyStatePath(root), []byte("{not a record"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := dutyFailedCollect(t, root); err == nil {
		t.Fatal("collect on a corrupt record = nil error, want the read failure")
	}
}
