package formula

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// jsonReadsPending names formulas whose bd read lines the next bead updates.
var jsonReadsPending = map[string]bool{
	"mol-dep-propagate": true, "mol-orphan-scan": true, "mol-pr-feedback-patrol": true,
	"mol-doc-audit": true, "mol-deep-review": true, "doc-audit-slice": true, "deep-review-run": true,
}

// plainBdReadLines reports each line holding bd show, bd list or bd ready
// without --json, naming the source and line; ~~bd ready~~ is exempt (gt-a6t3eb).
func plainBdReadLines(name, text string) []string {
	var out []string
	for i, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "~~bd ready~~") {
			continue
		}
		for _, cmd := range []string{"bd show", "bd list", "bd ready"} {
			if strings.Contains(line, cmd) && !strings.Contains(line, "--json") {
				out = append(out, fmt.Sprintf("%s:%d: line holds %q without --json: %s", name, i+1, cmd, line))
				break
			}
		}
	}
	return out
}

// TestPlainBdReadLines drives plainBdReadLines' refusal and its exceptions.
func TestPlainBdReadLines(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, text, want string }{
		{"plain bd show", "header\nbd show X\n", "src.go:2:"},
		{"bd show with --json", "bd show X --json\n", ""},
		{"struck-through bd ready", "~~bd ready~~ (excludes molecule steps)\n", ""},
		{"plain bd list on line 3", "one\ntwo\nbd list\n", ":3:"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := plainBdReadLines("src.go", tc.text)
			if tc.want == "" && len(got) != 0 {
				t.Fatalf("plainBdReadLines(%q) = %v, want nothing", tc.text, got)
			}
			if tc.want != "" && (len(got) != 1 || !strings.Contains(got[0], tc.want)) {
				t.Errorf("plainBdReadLines(%q) = %v, want one message holding %q", tc.text, got, tc.want)
			}
		})
	}
}

// TestAgentFormulasTeachJSONForBeadReads keeps embedded formulas and prime
// output teaching bd reads with --json (gt-a6t3eb).
func TestAgentFormulasTeachJSONForBeadReads(t *testing.T) {
	t.Parallel()
	var scanned []string
	entries, err := formulasFS.ReadDir("formulas")
	if err != nil {
		t.Fatalf("read embedded formulas: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".formula.toml") || jsonReadsPending[strings.TrimSuffix(name, ".formula.toml")] {
			continue
		}
		data, err := formulasFS.ReadFile("formulas/" + name)
		if err != nil {
			t.Fatalf("read embedded formula %s: %v", name, err)
		}
		src := "formulas/" + name
		scanned = append(scanned, src)
		for _, msg := range plainBdReadLines(src, string(data)) {
			t.Error(msg)
		}
	}
	primeOutput, err := os.ReadFile("../cmd/prime_output.go")
	if err != nil {
		t.Fatalf("read prime output source: %v", err)
	}
	scanned = append(scanned, "../cmd/prime_output.go")
	for _, msg := range plainBdReadLines("../cmd/prime_output.go", string(primeOutput)) {
		t.Error(msg)
	}
	for _, required := range []string{
		"formulas/mol-polecat-work.formula.toml", "formulas/mol-polecat-work-monorepo.formula.toml",
		"formulas/mol-polecat-code-review.formula.toml", "formulas/mol-polecat-review-pr.formula.toml",
		"../cmd/prime_output.go",
	} {
		if !slices.Contains(scanned, required) {
			t.Errorf("scan did not read required source %s", required)
		}
	}
}
