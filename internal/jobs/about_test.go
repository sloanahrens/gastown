package jobs

import (
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// TestJobsAboutOfEveryStep: every audit step, extra name and prefix rule has a clean sentence, an
// unknown name has none, and every row of a List over a town fixture carries its own sentence.
func TestJobsAboutOfEveryStep(t *testing.T) {
	t.Parallel()
	names := []string{"nightly_backups", "dolt_gc", "dolt_archive", "duty:archive", "registry_images_prune",
		"duty:record", "patrol_config", "node_disk", "duty:gc:hm", "node_disk:control", "diskmaint:registry", "duty:backup", "duty:town_state"}
	for _, s := range config.DaemonSteps() {
		if s.Name != retiredStepName && s.Name != retiredMainBranchStepName && s.Name != retiredRebuildHMStepName && s.Name != retiredRebuildOMStepName {
			names = append(names, s.Name)
		}
	}
	for _, name := range names {
		about := aboutOf(name)
		if about == "" || len(about) > 100 || strings.ContainsAny(about, "/`") || strings.Contains(about, "gt-") {
			t.Errorf("aboutOf(%q) = %q, want a sentence of at most 100 characters with no path, bead id or backtick", name, about)
		}
	}
	if got := aboutOf("no_such_job"); got != "" {
		t.Errorf("aboutOf(no_such_job) = %q, want empty", got)
	}
	root, opts := familyFixture(t)
	rows, err := List(root, opts, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, j := range rows {
		if j.About == "" || j.About != aboutOf(j.Name) {
			t.Errorf("row %q About = %q, want %q", j.Name, j.About, aboutOf(j.Name))
		}
	}
}

// TestJobsAboutOfUnfoldedBackupDuties: a record holding only one backup duty lists that row with
// its own sentence; a record holding only town_state folds into nightly_backups, which carries its.
func TestJobsAboutOfUnfoldedBackupDuties(t *testing.T) {
	t.Parallel()
	cases := []struct{ duty, row, about string }{
		{"backup", "duty:backup", "Takes the nightly Dolt database backup and reports whether it is on time."},
		{"town_state", "nightly_backups", "Takes the nightly Dolt and town-state backups and keeps the last 14."},
	}
	for _, c := range cases {
		root := t.TempDir()
		obs := []reconcile.Observation{{Duty: c.duty, Verdict: reconcile.VerdictOK, LastGood: testNow.Add(-time.Hour)}}
		if err := daemon.WriteDutyState(root, testNow, obs, map[string]time.Duration{c.duty: 24 * time.Hour}); err != nil {
			t.Fatal(err)
		}
		rows, err := List(root, Options{}, testNow)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if j, ok := findJob(rows, c.row); !ok || j.About != c.about {
			t.Errorf("record of %q: row %q About = %q (present %v), want %q", c.duty, c.row, j.About, ok, c.about)
		}
	}
}
