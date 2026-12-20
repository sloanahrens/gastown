package formula

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// jsonReadsPending names formulas whose bd read lines the next bead updates.
var jsonReadsPending = map[string]bool{
	"mol-dep-propagate": true, "mol-orphan-scan": true, "mol-pr-feedback-patrol": true,
	"mol-doc-audit": true, "mol-deep-review": true, "doc-audit-slice": true, "deep-review-run": true,
}

// bdRead matches the bd reads a seat is taught. The word bounds keep it off
// text such as "mybd show".
var bdRead = regexp.MustCompile(`\bbd (show|list|ready)\b`)

// requiredScanSources are the sources TestAgentFormulasTeachJSONForBeadReads
// must read, by the names its scan records: the four polecat formulas and the
// prime output.
var requiredScanSources = []string{
	"formulas/mol-polecat-work.formula.toml",
	"formulas/mol-polecat-work-monorepo.formula.toml",
	"formulas/mol-polecat-code-review.formula.toml",
	"formulas/mol-polecat-review-pr.formula.toml",
	"../cmd/prime_output.go",
}

// plainBdReadLines reports each line whose code holds bd show, bd list or bd
// ready with no --json after it, naming the source and line (gt-a6t3eb). The
// code is the line before its first " #", so a trailing comment does not
// count, and the struck-through ~~bd ready~~ is not a read.
func plainBdReadLines(name, text string) []string {
	var out []string
	for i, line := range strings.Split(text, "\n") {
		code, _, _ := strings.Cut(line, " #")
		code = strings.ReplaceAll(code, "~~bd ready~~", "")
		for _, m := range bdRead.FindAllStringIndex(code, -1) {
			if !strings.Contains(code[m[0]:], "--json") {
				out = append(out, fmt.Sprintf("%s:%d: %s without --json: %s", name, i+1, code[m[0]:m[1]], line))
				break
			}
		}
	}
	return out
}

// missingScanSources returns the required sources scanned does not name, in
// the order requiredScanSources lists them, so an empty or shrunken scan
// cannot pass.
func missingScanSources(scanned []string) []string {
	var missing []string
	for _, src := range requiredScanSources {
		if !slices.Contains(scanned, src) {
			missing = append(missing, src)
		}
	}
	return missing
}

// TestPlainBdReadLines drives plainBdReadLines' refusal and its exceptions.
func TestPlainBdReadLines(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, text, want string }{
		{"plain bd show", "header\nbd show X\n", "src.go:2:"},
		{"bd show with --json", "bd show X --json\n", ""},
		{"struck-through bd ready", "~~bd ready~~ (excludes molecule steps)\n", ""},
		{"plain bd list on line 3", "one\ntwo\nbd list\n", ":3:"},
		{"--json only in a comment", "bd show X   # use --json\n", "src.go:1:"},
		{"comment after --json", "bd show X --json   # note\n", ""},
		{"plain read beside struck-through bd ready", "~~bd ready~~ then bd show X\n", "src.go:1:"},
		{"bd inside another word", "mybd show X\n", ""},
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

// TestMissingScanSources drives missingScanSources' refusal: a scan that
// missed a required source is named, in the fixed order.
func TestMissingScanSources(t *testing.T) {
	t.Parallel()
	const (
		work       = "formulas/mol-polecat-work.formula.toml"
		monorepo   = "formulas/mol-polecat-work-monorepo.formula.toml"
		codeReview = "formulas/mol-polecat-code-review.formula.toml"
		reviewPR   = "formulas/mol-polecat-review-pr.formula.toml"
		primeOut   = "../cmd/prime_output.go"
	)
	tests := []struct {
		name    string
		scanned []string
		want    []string
	}{
		{"all five sources", []string{work, monorepo, codeReview, reviewPR, primeOut}, nil},
		{"review-pr formula missing", []string{work, monorepo, codeReview, primeOut}, []string{reviewPR}},
		{"prime output missing", []string{work, monorepo, codeReview, reviewPR}, []string{primeOut}},
		{"empty set", nil, []string{work, monorepo, codeReview, reviewPR, primeOut}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := missingScanSources(tc.scanned); !slices.Equal(got, tc.want) {
				t.Errorf("missingScanSources(%v) = %v, want %v", tc.scanned, got, tc.want)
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
	for _, src := range missingScanSources(scanned) {
		t.Errorf("scan did not read required source %s", src)
	}
}
