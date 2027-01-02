package done

import (
	"strings"
	"testing"
)

// TestThrowawayRefusalMessage pins the refusal's wording without git.
func TestThrowawayRefusalMessage(t *testing.T) {
	t.Parallel()
	const path = "scratch/notes copy.md"
	msg := throwawayRefusalError("origin/main", []string{path}).Error()
	for _, want := range []string{
		"git add -A", "git add .", "commit made by the seat", "older commit on a resumed branch",
		"checkpoint_dog", path, "'" + path + "'", "git rm --cached",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal does not name %q: %s", want, msg)
		}
	}
	if strings.Index(msg, "git rm --cached") > strings.Index(msg, "git diff --name-only") {
		t.Errorf("refusal puts git diff --name-only before git rm --cached: %s", msg)
	}
	for _, unwanted := range []string{"usual way in", "WIP: checkpoint (auto)", "allow-throwaway-paths"} {
		if strings.Contains(msg, unwanted) {
			t.Errorf("refusal still names %q: %s", unwanted, msg)
		}
	}
}
