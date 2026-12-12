package specdispatch

import (
	"strings"
	"testing"
)

// readerTree holds readers' paths in Files and answers ReadersOf from them.
func readerTree(readers map[string][]string) *TargetTree {
	tree := &TargetTree{Branch: "main", Files: map[string]struct{}{}}
	for f := range readers {
		tree.Files[f] = struct{}{}
	}
	if readers != nil {
		tree.ReadersOf = func(p string) []string { return readers[p] }
	}
	return tree
}

// readerSpec is goodSpec with its Constraints body and Target replaced.
func readerSpec(constraints string, tree *TargetTree) Spec {
	s := goodSpec()
	s.Description = strings.Replace(s.Description, "Go only.", constraints, 1)
	s.Target = tree
	return s
}

// The rows run Lint, the call site: dropping its readerWarnings call reddens them.
func TestReaderWarnNamesTheTestThatReadsAnEditedFile(t *testing.T) {
	t.Parallel()
	const om = ".om.json"
	const rubric = "tests/om-rubric.test.ts"
	tests := []struct {
		name        string
		constraints string
		tree        *TargetTree
		want        string
	}{
		{"an unnamed test warns", "Edit `" + om + "`.", readerTree(map[string][]string{om: {"README.md", rubric}}), rubric},
		{"a named test is silent", "Edit `" + om + "`, read by " + rubric + ".", readerTree(map[string][]string{om: {rubric}}), ""},
		{"a Go path is silent", "Edit `internal/x.go`, read by internal/x_test.go.", readerTree(map[string][]string{"internal/x.go": {"internal/x_test.go"}}), ""},
		{"a reference-only path is silent", "See `" + om + "`.", readerTree(map[string][]string{om: {rubric}}), ""},
		{"a reader that is not a test is not listed", "Edit `" + om + "`.", readerTree(map[string][]string{om: {"README.md"}}), ""},
		{"a nil tree is silent", "Edit `" + om + "`.", nil, ""},
		{"no ReadersOf is silent", "Edit `" + om + "`.", readerTree(nil), ""},
		{"an error tree is silent", "Edit `" + om + "`.", &TargetTree{Err: "no repo"}, ""},
		{"a failed grep is silent", "Edit `" + om + "`.", &TargetTree{Branch: "main", ReadersOf: func(string) []string { return nil }}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, w := range Lint(readerSpec(tc.constraints, tc.tree), defaultTemplate()).Warnings {
				if strings.Contains(w, "is read by") {
					got = append(got, w)
				}
			}
			if tc.want == "" && len(got) != 0 {
				t.Fatalf("warnings = %q, want none", got)
			}
			if tc.want != "" && (len(got) != 1 || !strings.Contains(got[0], om) || !strings.Contains(got[0], tc.want)) {
				t.Fatalf("warnings = %q, want one naming %s and %s", got, om, tc.want)
			}
		})
	}
}

// The warning is advice: it leaves the route and exit code as they were.
func TestReaderWarnKeepsTheRouteAndExit(t *testing.T) {
	t.Parallel()
	tree := readerTree(map[string][]string{".om.json": {"tests/om-rubric.test.ts"}})
	v := Lint(readerSpec("Edit `.om.json`.", tree), defaultTemplate())
	if v.Route != RouteDispatch || len(v.Warnings) != 1 {
		t.Fatalf("route = %s, warnings = %q; want dispatch with the one reader warning", v.Route, v.Warnings)
	}
}
