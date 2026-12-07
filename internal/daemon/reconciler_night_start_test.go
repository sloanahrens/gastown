package daemon

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// TestReconcilerNightStart: a duty tonight's backup night already settles starts
// no cycle, lists nothing and is logged as left; a duty it does not settle still
// cycles; no night on disk, and an unreadable backup root, each leave the duties
// unchanged so the cycle starts and its own backup step decides (gt-cvmsmd).
func TestReconcilerNightStart(t *testing.T) {
	t.Parallel()
	backup := reconcile.Observation{Duty: config.ReconcilerDutyBackup, Verdict: reconcile.VerdictOverdue}
	archive := reconcile.Observation{Duty: config.ReconcilerDutyArchive, Verdict: reconcile.VerdictOverdue}
	started := []string{"list:true", "dispatch:true"}
	left := "reconciler: not starting for backup: tonight's backup night is already on disk and is written once"
	startedBackup := "reconciler: started the maintenance cycle: backup"
	rootErrText := "no home"
	rootErrLog := "reconciler: cannot read the backup root to check tonight's night: " + rootErrText
	tests := []struct {
		name     string
		night    bool
		rootErr  bool
		obs      []reconcile.Observation
		want     bool
		wantSeen []string
		wantLog  []string
		notLog   []string
	}{
		{"tonight's night on disk leaves an overdue backup with no cycle", true, false, []reconcile.Observation{backup}, false, nil, []string{left}, []string{"started the maintenance cycle"}},
		{"tonight's night on disk cycles only for the archive", true, false, []reconcile.Observation{backup, archive}, true, started, []string{left, "reconciler: started the maintenance cycle: archive"}, []string{startedBackup}},
		{"no night on disk starts a cycle for the overdue backup", false, false, []reconcile.Observation{backup}, true, started, []string{startedBackup}, nil},
		{"a backup root that cannot be read starts a cycle", false, true, []reconcile.Observation{backup}, true, started, []string{startedBackup, rootErrLog}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, f, logs, seen := reconcilerStartDaemon(t, nil)
			// The duty record must hold every duty reconcilerStartable asks
			// DutyParked about, so it takes the row's own observations rather
			// than seedDutyRecord's backup-and-gc:gt set.
			if err := WriteDutyState(d.config.TownRoot, gcTestNow, tt.obs, nil); err != nil {
				t.Fatalf("write the duty record: %v", err)
			}
			f.sizes = map[string]gcMeasure{"hq": {mib, mib}}
			if tt.night {
				writeWindowNightBackup(t, f.backupRoot, gcTestNow, "hq")
			}
			if tt.rootErr {
				d.maint.backupRoot = func() (string, error) { return "", errors.New(rootErrText) }
			}

			if got := d.reconcilerStartCycle(gcTestNow, tt.obs); got != tt.want {
				t.Errorf("reconcilerStartCycle() = %v, want %v", got, tt.want)
			}
			if !slices.Equal(*seen, tt.wantSeen) {
				t.Errorf("list and dispatch calls = %q, want %q", *seen, tt.wantSeen)
			}
			for _, want := range tt.wantLog {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("log = %q, want it to contain %q", logs.String(), want)
				}
			}
			for _, not := range tt.notLog {
				if strings.Contains(logs.String(), not) {
					t.Errorf("log = %q, want it not to contain %q", logs.String(), not)
				}
			}
		})
	}
}
