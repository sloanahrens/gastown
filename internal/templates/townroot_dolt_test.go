package templates

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/cli"
)

// The Dolt section of the town-root CLAUDE.md describes the server the town
// runs. In container mode the server sits in the gt-dolt container: it has no
// host pid file, and its data lives under the town root. An agent in a Dolt
// incident follows these lines, so a host-server instruction sends it wrong.
func TestTownRootDoltSectionMatchesContainerMode(t *testing.T) {
	t.Parallel()
	doc := TownRootCLAUDEmd()
	flat := strings.Join(strings.Fields(doc), " ")

	if strings.Contains(doc, "~/.dolt-data") {
		t.Error("town-root CLAUDE.md names ~/.dolt-data; the data directory is .dolt-data/ under the town root")
	}
	if !strings.Contains(flat, "`.dolt-data/` under the town root") {
		t.Error("town-root CLAUDE.md does not name .dolt-data/ under the town root")
	}
	if strings.Contains(doc, "1.86.5") {
		t.Error("town-root CLAUDE.md still names Dolt 1.86.5 in the SIGQUIT rule")
	}
	if !strings.Contains(flat, "Never send SIGQUIT to the server: it exits.") {
		t.Error("town-root CLAUDE.md lacks the rule never to send SIGQUIT to the server")
	}

	cleanupLines := 0
	for _, line := range strings.Split(doc, "\n") {
		if !strings.Contains(line, "dolt cleanup") {
			continue
		}
		cleanupLines++
		if !strings.Contains(line, "operator sessions only") {
			t.Errorf("dolt cleanup line does not say operator sessions only: %q", line)
		}
		if strings.Contains(line, "safe") {
			t.Errorf("dolt cleanup line still says safe: %q", line)
		}
	}
	if cleanupLines != 2 {
		t.Errorf("found %d dolt cleanup lines, want 2", cleanupLines)
	}

	want := "In container mode the server has no host pid file, and its log is read with `" + cli.Name() + " dolt dump`."
	if !strings.Contains(flat, want) {
		t.Errorf("town-root CLAUDE.md lacks the container-mode log sentence %q", want)
	}
}
