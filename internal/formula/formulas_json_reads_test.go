package formula

import (
	"os"
	"strings"
	"testing"
)

// jsonReadsPending names the formulas whose bd read lines the next bead
// updates; their lines are skipped here until that bead removes the entry.
var jsonReadsPending = map[string]bool{
	"mol-dep-propagate":      true,
	"mol-orphan-scan":        true,
	"mol-pr-feedback-patrol": true,
	"mol-doc-audit":          true,
	"mol-deep-review":        true,
	"doc-audit-slice":        true,
	"deep-review-run":        true,
}

// TestAgentFormulasTeachJSONForBeadReads keeps the embedded formulas and the
// prime output teaching `bd show`, `bd list` and `bd ready` with `--json`,
// because a tracker rig's shim answers JSON only (gt-a6t3eb).
func TestAgentFormulasTeachJSONForBeadReads(t *testing.T) {
	t.Parallel()

	type source struct{ name, text string }
	var sources []source
	entries, err := formulasFS.ReadDir("formulas")
	if err != nil {
		t.Fatalf("read embedded formulas: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".formula.toml") {
			continue
		}
		if jsonReadsPending[strings.TrimSuffix(name, ".formula.toml")] {
			continue
		}
		data, err := formulasFS.ReadFile("formulas/" + name)
		if err != nil {
			t.Fatalf("read embedded formula %s: %v", name, err)
		}
		sources = append(sources, source{"formulas/" + name, string(data)})
	}
	primeOutput, err := os.ReadFile("../cmd/prime_output.go")
	if err != nil {
		t.Fatalf("read prime output source: %v", err)
	}
	sources = append(sources, source{"../cmd/prime_output.go", string(primeOutput)})

	for _, src := range sources {
		for i, line := range strings.Split(src.text, "\n") {
			if strings.Contains(line, "~~bd ready~~") {
				continue
			}
			for _, command := range []string{"bd show", "bd list", "bd ready"} {
				if strings.Contains(line, command) && !strings.Contains(line, "--json") {
					t.Errorf("%s:%d: line holds %q without --json: %s", src.name, i+1, command, line)
					break
				}
			}
		}
	}
}
