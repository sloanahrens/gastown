package jobs

import (
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// TestJobsFamilyOfEveryStep: every step but the refinery has a family, an unknown name is Other, and List sets Family on every row.
func TestJobsFamilyOfEveryStep(t *testing.T) {
	t.Parallel()
	names := []string{"nightly_backups", "dolt_gc", "dolt_archive", "duty:archive", "duty:gc:hm", "node_disk:sandbox", "diskmaint:registry", "registry_images_prune", "update"}
	for _, s := range config.DaemonSteps() {
		if s.Name != retiredStepName {
			names = append(names, s.Name)
		}
	}
	for _, name := range names {
		if familyOf(name) == familyOther {
			t.Errorf("familyOf(%q) = %q, want one of the six families", name, familyOther)
		}
	}
	if got := familyOf("no_such_job"); got != familyOther {
		t.Errorf("familyOf(unknown) = %q, want %q", got, familyOther)
	}
	rows, err := List(t.TempDir(), Options{}, testNow)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, j := range rows {
		if j.Family == "" || j.Family != familyOf(j.Name) {
			t.Errorf("%s: Family = %q, want %q", j.Name, j.Family, familyOf(j.Name))
		}
	}
}
