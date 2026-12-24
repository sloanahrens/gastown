package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestRigDirectiveNamesTheEngineInventory checks the committed gastown rig
// directive sends a change to a docker call site or its line text to
// docs/design/pod-engine.md, names the guard test, and asks for no Line cell or
// shifted lines.
func TestRigDirectiveNamesTheEngineInventory(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(filepath.Join("..", "..", ".gastown", "directives", "_common.md"))
	if err != nil {
		t.Fatalf("read the gastown rig directive: %v", err)
	}
	body := string(data)
	for _, want := range []string{"docs/design/pod-engine.md", "TestEveryEngineSiteHasARowPerFunction"} {
		if !strings.Contains(body, want) {
			t.Errorf("rig directive does not name %q: a seat cannot learn the inventory must be updated", want)
		}
	}
	for _, deny := range []string{"shifts lines", "Line cell", "Line and Source"} {
		if strings.Contains(body, deny) {
			t.Errorf("rig directive asks for %q, which the engine inventory guard does not read", deny)
		}
	}
	if regexp.MustCompile(`\d|gt-[a-z0-9]`).MatchString(body) {
		t.Errorf("rig directive carries a line number or bead id, which go stale:\n%s", body)
	}
}

// TestRigPolecatDirectiveIsCommitted checks the gastown rig's polecat directive
// is committed in the repo and keeps the two rules a seat relies on: it runs
// nothing itself, and the post-land check runs the integration tests its landing
// added or changed.
func TestRigPolecatDirectiveIsCommitted(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(filepath.Join("..", "..", ".gastown", "directives", "polecat.md"))
	if err != nil {
		t.Fatalf("read the gastown rig polecat directive: %v", err)
	}
	body := string(data)
	for _, want := range []string{
		"You never build, lint, vet, test or run anything",
		"runs the integration tests your landing added or changed",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("rig polecat directive does not name %q", want)
		}
	}
}
