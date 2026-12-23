package jobs

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// TestJobsAboutOfEveryStep: every audit step, extra name and prefix rule has a clean sentence, an
// unknown name has none, and every row of a List over a town fixture carries its own sentence.
func TestJobsAboutOfEveryStep(t *testing.T) {
	t.Parallel()
	names := []string{"nightly_backups", "dolt_gc", "dolt_archive", "duty:archive", "registry_images_prune",
		"duty:record", "patrol_config", "node_disk", "duty:gc:hm", "node_disk:control", "diskmaint:registry"}
	for _, s := range config.DaemonSteps() {
		if s.Name != retiredStepName {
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
