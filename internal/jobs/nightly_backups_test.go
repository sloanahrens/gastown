package jobs

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// TestJobsNightlyBackupsFold covers the fold of the duty:backup and
// duty:town_state rows into one nightly_backups row (gt-i5952f).
func TestJobsNightlyBackupsFold(t *testing.T) {
	t.Parallel()
	recent, older := testNow.Add(-time.Hour), testNow.Add(-3*time.Hour)
	good := func(duty string, lastGood time.Time) reconcile.Observation {
		return reconcile.Observation{Duty: duty, Verdict: reconcile.VerdictOK, LastGood: lastGood}
	}
	cases := []struct {
		name    string
		obs     []reconcile.Observation // nil writes no record
		folded  bool
		state   State
		outcome Outcome
		lastRun *time.Time
		left    []string // the duty rows left when nothing folds
	}{
		{name: "both ok folds to ok at the older run", obs: []reconcile.Observation{good("backup", recent), good("town_state", older)},
			folded: true, state: StateOK, outcome: OutcomeOK, lastRun: &older},
		{name: "one overdue folds to overdue", obs: []reconcile.Observation{good("backup", recent),
			{Duty: "town_state", Verdict: reconcile.VerdictOverdue, LastGood: older}},
			folded: true, state: StateOverdue, lastRun: &older},
		{name: "one unknown folds to unknown and failed", obs: []reconcile.Observation{good("backup", recent),
			{Duty: "town_state", Verdict: reconcile.VerdictUnknown}},
			folded: true, state: StateUnknown, outcome: OutcomeFailed},
		{name: "a backup with no last run folds to no last run", obs: []reconcile.Observation{good("backup", time.Time{}), good("town_state", recent)},
			folded: true, state: StateOK, outcome: OutcomeOK},
		{name: "only backup leaves its row", obs: []reconcile.Observation{good("backup", recent)}, left: []string{"duty:backup"}},
		{name: "only town_state folds with the synthetic backup row", obs: []reconcile.Observation{good("town_state", recent)},
			folded: true, state: StateUnknown, outcome: OutcomeFailed},
		{name: "no record adds no row"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			limits := map[string]time.Duration{}
			for _, o := range c.obs {
				limits[o.Duty] = 24 * time.Hour
			}
			if c.obs != nil {
				if err := daemon.WriteDutyState(root, testNow, c.obs, limits); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := list(root, Options{}, nil, testNow)
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			got, folded := findJob(rows, nightlyBackupsName)
			if folded != c.folded {
				t.Fatalf("nightly_backups row present = %v, want %v", folded, c.folded)
			}
			if !folded {
				var names []string
				for _, j := range rows {
					if strings.HasPrefix(j.Name, dutyPrefix) {
						names = append(names, j.Name)
					}
				}
				if !slices.Equal(names, c.left) {
					t.Errorf("duty rows = %v, want %v", names, c.left)
				}
				return
			}
			if got.State != c.state || got.Outcome != c.outcome || got.Cadence != nightlyCadence || got.Kind != config.DaemonStepPatrol {
				t.Errorf("nightly_backups = state %q outcome %q cadence %v kind %q, want %q %q %v %q",
					got.State, got.Outcome, got.Cadence, got.Kind, c.state, c.outcome, nightlyCadence, config.DaemonStepPatrol)
			}
			if (got.LastRun == nil) != (c.lastRun == nil) || (c.lastRun != nil && !got.LastRun.Equal(*c.lastRun)) {
				t.Errorf("nightly_backups last run = %v, want %v", got.LastRun, c.lastRun)
			}
			for _, name := range []string{"duty:backup", "duty:town_state"} {
				if _, ok := findJob(rows, name); ok {
					t.Errorf("the list still has a %q row after the fold", name)
				}
			}
		})
	}
}
