package specdispatch

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// sampleTestNameRE matches a Go test name as the landing gate reads one out of
// acceptance text.
var sampleTestNameRE = regexp.MustCompile(`\bTest[A-Z_][A-Za-z0-9_]*`)

// sampleTestWarnings returns the one WARN line for Test-shaped names in
// acceptance sample output: a backtick span holding a space and not starting
// with "go test". The landing gate reads each such word as a test that must
// exist; a name followed by '*' is a family pattern and is skipped.
func sampleTestWarnings(acceptance string) []string {
	seen := map[string]bool{}
	for _, span := range codeRe.FindAllString(acceptance, -1) {
		body := span[1 : len(span)-1]
		if !strings.Contains(body, " ") || strings.HasPrefix(strings.TrimSpace(body), "go test") {
			continue
		}
		for _, loc := range sampleTestNameRE.FindAllStringIndex(body, -1) {
			if loc[1] < len(body) && body[loc[1]] == '*' {
				continue
			}
			seen[body[loc[0]:loc[1]]] = true
		}
	}
	if len(seen) == 0 {
		return nil
	}
	names := slices.Sorted(maps.Keys(seen))
	return []string{"acceptance quotes " + strings.Join(names, ", ") + " in sample text: the landing gate reads each as a test that must exist; spell the sample without the Test prefix"}
}
