package daemon

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/update"
)

// updateMaintenanceNow is the daemon clock the collector judges record age against.
var updateMaintenanceNow = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

// writeUpdateMaintenanceRecord writes rec where the pre-roll step writes it.
func writeUpdateMaintenanceRecord(t *testing.T, root string, rec rollMaintenanceRecord) {
	t.Helper()
	if err := atomicfile.EnsureDirAndWriteJSONWithPerm(filepath.Join(update.Dir(root), rollMaintenanceFile), rec, 0o600); err != nil {
		t.Fatalf("write the maintenance record: %v", err)
	}
}

// updateMaintenanceCollector is the registered collector over a daemon at root,
// its clock at updateMaintenanceNow.
func updateMaintenanceCollector(t *testing.T, root string) attentionCollector {
	t.Helper()
	src := &attentionSources{d: &Daemon{config: &Config{TownRoot: root}, clock: clockwork.NewFakeClockAt(updateMaintenanceNow)}}
	return collectorFor(t, src, attention.KindUpdateMaintenance)
}

// TestCollectUpdateMaintenanceReadsTheRecord: each failed outcome younger than
// updateMaintenanceItemMaxAge raises its item (gt-3y4ete).
func TestCollectUpdateMaintenanceReadsTheRecord(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{update.MaintenanceDeferred, update.MaintenanceFailed, update.MaintenanceTimedOut} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeUpdateMaintenanceRecord(t, root, rollMaintenanceRecord{Outcome: outcome, Detail: "because", At: updateMaintenanceNow.Add(-time.Hour)})
			items, err := updateMaintenanceCollector(t, root).collect(context.Background())
			if err != nil {
				t.Fatalf("collect: %v", err)
			}
			wantKey := "update-maintenance:" + outcome
			if len(items) != 1 || items[0].Key != wantKey || items[0].Kind != attention.KindUpdateMaintenance || items[0].Severity != attention.SeverityLow || items[0].Summary == "" {
				t.Fatalf("items = %+v, want one %q item keyed %q", items, attention.KindUpdateMaintenance, wantKey)
			}
		})
	}
}

// TestCollectUpdateMaintenanceRaisesNothing: no daemon, no record, a done or
// empty outcome and a record older than the maximum age raise nothing (gt-3y4ete).
func TestCollectUpdateMaintenanceRaisesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		noDaemon bool
		rec      *rollMaintenanceRecord
	}{
		{name: "no daemon", noDaemon: true},
		{name: "no record"},
		{name: "a done record", rec: &rollMaintenanceRecord{Outcome: update.MaintenanceDone, At: updateMaintenanceNow}},
		{name: "an empty outcome", rec: &rollMaintenanceRecord{At: updateMaintenanceNow}},
		{name: "a record older than the maximum age", rec: &rollMaintenanceRecord{Outcome: update.MaintenanceDeferred, At: updateMaintenanceNow.Add(-updateMaintenanceItemMaxAge - time.Minute)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := &attentionSources{}
			if !tc.noDaemon {
				root := t.TempDir()
				if tc.rec != nil {
					writeUpdateMaintenanceRecord(t, root, *tc.rec)
				}
				src.d = &Daemon{config: &Config{TownRoot: root}, clock: clockwork.NewFakeClockAt(updateMaintenanceNow)}
			}
			if items, err := collectorFor(t, src, attention.KindUpdateMaintenance).collect(context.Background()); err != nil || len(items) != 0 {
				t.Fatalf("collect = %+v, %v; want no items and no error", items, err)
			}
		})
	}
}

// TestCollectUpdateMaintenanceUnparseableRecordIsAnError: a record that does not
// decode fails the collection, so the previous item stands (gt-3y4ete).
func TestCollectUpdateMaintenanceUnparseableRecordIsAnError(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := update.Dir(root)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rollMaintenanceFile), []byte("{not a record"), 0o600); err != nil {
		t.Fatal(err)
	}
	items, err := updateMaintenanceCollector(t, root).collect(context.Background())
	if err == nil || len(items) != 0 {
		t.Fatalf("collect on an unparseable record = %+v, %v; want no items and the read failure", items, err)
	}
}

// TestCollectUpdateMaintenanceReadFailureIsAnError: a record path that cannot
// be read fails the collection, so the previous item stands (gt-3y4ete).
func TestCollectUpdateMaintenanceReadFailureIsAnError(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(update.Dir(root)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(update.Dir(root), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	items, err := updateMaintenanceCollector(t, root).collect(context.Background())
	if err == nil || len(items) != 0 {
		t.Fatalf("collect with the update directory a file = %+v, %v; want no items and the read failure", items, err)
	}
}

// TestCollectUpdateMaintenanceSurvivesARestart: a record one daemon value
// writes is read by a second over the same town root (gt-3y4ete).
func TestCollectUpdateMaintenanceSurvivesARestart(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	first := &Daemon{config: &Config{TownRoot: root}, logger: log.New(io.Discard, "", 0), clock: clockwork.NewFakeClockAt(updateMaintenanceNow)}
	first.writeRollMaintenance(update.MaintenanceOutcome{Outcome: update.MaintenanceFailed, Detail: "boom"})
	items, err := updateMaintenanceCollector(t, root).collect(context.Background())
	if err != nil || len(items) != 1 || items[0].Key != "update-maintenance:"+update.MaintenanceFailed {
		t.Fatalf("items = %+v, %v; want the failed item from the first daemon's record", items, err)
	}
}

// TestCollectUpdateMaintenanceFutureStampIsAnError: a record stamped more than
// updateMaintenanceFutureSlack ahead of the daemon's clock raises no item and
// an error naming the file and the stamp (gt-6gsggy).
func TestCollectUpdateMaintenanceFutureStampIsAnError(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	at := updateMaintenanceNow.Add(2 * time.Minute)
	writeUpdateMaintenanceRecord(t, root, rollMaintenanceRecord{Outcome: update.MaintenanceFailed, Detail: "because", At: at})
	items, err := updateMaintenanceCollector(t, root).collect(context.Background())
	if err == nil || len(items) != 0 {
		t.Fatalf("collect on a record stamped two minutes ahead = %+v, %v; want no items and the future-stamp error", items, err)
	}
	if want := rollMaintenanceFile + " is stamped in the future: " + at.Format(time.RFC3339); err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

// TestCollectUpdateMaintenanceNearFutureStampCountsAsNow: a record stamped up
// to updateMaintenanceFutureSlack ahead is judged as stamped now and raises its
// outcome's item (gt-6gsggy).
func TestCollectUpdateMaintenanceNearFutureStampCountsAsNow(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeUpdateMaintenanceRecord(t, root, rollMaintenanceRecord{Outcome: update.MaintenanceDeferred, Detail: "because", At: updateMaintenanceNow.Add(time.Minute)})
	items, err := updateMaintenanceCollector(t, root).collect(context.Background())
	if err != nil || len(items) != 1 || items[0].Key != "update-maintenance:"+update.MaintenanceDeferred {
		t.Fatalf("items = %+v, %v; want the deferred item for a record stamped one minute ahead", items, err)
	}
}
