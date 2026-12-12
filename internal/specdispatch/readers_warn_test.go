package specdispatch

import (
	"errors"
	"strings"
	"testing"
)

// readerTree holds readers' paths in Files; a non-nil err fails every ReadersOf.
func readerTree(readers map[string][]string, err error) *TargetTree {
	tree := &TargetTree{Branch: "main", Files: map[string]struct{}{}}
	for f := range readers {
		tree.Files[f] = struct{}{}
	}
	if readers != nil {
		tree.ReadersOf = func(p string) ([]string, error) { return readers[p], err }
	}
	return tree
}

// readerVerdict lints goodSpec with its Constraints body replaced.
func readerVerdict(constraints string, tree *TargetTree) LintVerdict {
	s := goodSpec()
	s.Description = strings.Replace(s.Description, "Go only.", constraints, 1)
	s.Target = tree
	return Lint(s, defaultTemplate())
}

// readerLines returns the reader-check WARN lines Lint raises for a bead.
func readerLines(constraints string, tree *TargetTree) (out []string) {
	for _, w := range readerVerdict(constraints, tree).Warnings {
		if strings.Contains(w, "is read by") || strings.Contains(w, "the test-reader check could not run") {
			out = append(out, w)
		}
	}
	return out
}

// The rows run Lint, the call site: dropping its readerWarnings call reddens them.
func TestReaderWarnNamesTheTestThatReadsAnEditedFile(t *testing.T) {
	t.Parallel()
	const om, rubric = ".om.json", "tests/om-rubric.test.ts"
	tests := []struct {
		name        string
		constraints string
		tree        *TargetTree
		want        string
	}{
		{"an unnamed test warns", "Edit `" + om + "`.", readerTree(map[string][]string{om: {"README.md", rubric}}, nil), om + " is read by " + rubric},
		{"a named test is silent", "Edit `" + om + "`, read by " + rubric + ".", readerTree(map[string][]string{om: {rubric}}, nil), ""},
		{"a Go path is silent", "Edit `internal/x.go`, read by internal/x_test.go.", readerTree(map[string][]string{"internal/x.go": {"internal/x_test.go"}}, nil), ""},
		{"a reference-only path is silent", "See `" + om + "`.", readerTree(map[string][]string{om: {rubric}}, nil), ""},
		{"a path no test reads is silent", "Edit `" + om + "`.", readerTree(map[string][]string{om: nil}, nil), ""},
		{"a reader that is not a test is not listed", "Edit `" + om + "`.", readerTree(map[string][]string{om: {"README.md"}}, nil), ""},
		{"a nil tree is silent", "Edit `" + om + "`.", nil, ""},
		{"no ReadersOf is silent", "Edit `" + om + "`.", readerTree(nil, nil), ""},
		{"an error tree is silent", "Edit `" + om + "`.", &TargetTree{Err: "no repo"}, ""},
		{"a Go selector is not a root-level file", "Use `got.Empty` and `time.Sleep` in the check.", readerTree(map[string][]string{"got.Empty": {"internal/daemon/tier_sweep_test.go"}, "time.Sleep": {"internal/daemon/tier_sweep_test.go"}}, nil), ""},
		{"a root-level config file warns", "Edit `config.yaml`.", readerTree(map[string][]string{"config.yaml": {"internal/daemon/config_test.go"}}, nil), "config.yaml is read by internal/daemon/config_test.go"},
		{"a path with a directory warns as before", "Edit `internal/sweeprunner/config.yaml`.", readerTree(map[string][]string{"internal/sweeprunner/config.yaml": {"internal/sweeprunner/config_test.go"}}, nil), "internal/sweeprunner/config.yaml is read by internal/sweeprunner/config_test.go"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := readerLines(tc.constraints, tc.tree)
			switch {
			case tc.want == "" && len(got) != 0:
				t.Fatalf("warnings = %q, want none", got)
			case tc.want != "" && (len(got) != 1 || !strings.Contains(got[0], tc.want)):
				t.Fatalf("warnings = %q, want one containing %q", got, tc.want)
			}
		})
	}
}

// A failed check is one WARN line with the error's first line; a clean bead gets none.
func TestReaderWarnNamesTheFirstLineOfAFailedCheck(t *testing.T) {
	t.Parallel()
	const want = "the test-reader check could not run for .om.json: git grep -l -z -F .om.json: exit status 128"
	failed := errors.New("git grep -l -z -F .om.json: exit status 128\nfatal: detail")
	if got := readerLines("Edit `.om.json`.", readerTree(map[string][]string{".om.json": nil}, failed)); len(got) != 1 || got[0] != want {
		t.Fatalf("warnings = %q, want exactly %q", got, want)
	}
	clean := readerTree(map[string][]string{".om.json": {"tests/om-rubric.test.ts"}}, nil)
	if got := readerLines("Edit `.om.json`, read by tests/om-rubric.test.ts.", clean); len(got) != 0 {
		t.Fatalf("clean bead warnings = %q, want none", got)
	}
}

// The warning is advice: it leaves the route and exit code as they were.
func TestReaderWarnKeepsTheRouteAndExit(t *testing.T) {
	t.Parallel()
	for _, tree := range []*TargetTree{
		readerTree(map[string][]string{".om.json": {"tests/om-rubric.test.ts"}}, nil),
		readerTree(map[string][]string{".om.json": nil}, errors.New("git grep failed")),
	} {
		v := readerVerdict("Edit `.om.json`.", tree)
		if v.Route != RouteDispatch || len(v.Warnings) != 1 {
			t.Fatalf("route = %s, warnings = %q; want dispatch with the one reader warning", v.Route, v.Warnings)
		}
	}
}
