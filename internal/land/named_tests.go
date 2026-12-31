package land

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
)

// namedTestPattern matches a cited Go test name; the character after "Test" is
// an uppercase letter or underscore so "Testing" and "Test2e" are not names.
var namedTestPattern = regexp.MustCompile(`\bTest[A-Z_][A-Za-z0-9_]*`)

// namedTests returns the cited test names in order without duplicates,
// skipping a family name ending in '*'.
func namedTests(issue *beads.Issue) []string {
	text := beads.AcceptanceText(issue)
	var names []string
	seen := map[string]bool{}
	for _, loc := range namedTestPattern.FindAllStringIndex(text, -1) {
		name := text[loc[0]:loc[1]]
		if loc[1] < len(text) && text[loc[1]] == '*' || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	return names
}

// namedTestRejection refuses acceptance that cites a Go test found in neither
// the merged tree nor the base. A test defined in a _test.go file at base
// counts too, so a box naming a removed test still passes.
func namedTestRejection(g Repo, issue *beads.Issue, base, merged string) (*Rejection, error) {
	var missing []string
	for _, name := range namedTests(issue) {
		ok := false
		for _, rev := range []string{merged, base} {
			paths, err := g.GrepFilesAtRev(rev, "func "+name+"(")
			if err != nil {
				return nil, &InfraError{Stage: "named tests", Err: err}
			}
			for _, p := range paths {
				ok = ok || strings.HasSuffix(p, "_test.go")
			}
			if ok {
				break
			}
		}
		if !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil, nil
	}
	return &Rejection{Kind: RejectPolicy, Rework: true, Reason: fmt.Sprintf(
		"acceptance names Go test(s) that exist in neither the merged tree nor the base: %s",
		strings.Join(missing, ", "))}, nil
}
