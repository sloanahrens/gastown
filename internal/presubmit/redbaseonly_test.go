package presubmit

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// onlyGit answers the git commands RedBaseOnlyTestsAndDocs runs: it strips the -c core.quotePath=false pair so fakeGit answers the name-only diff, and answers the --diff-filter=M diff from modified. A second diff without that filter is an error, so a row proves the modified paths are asked for once.
type onlyGit struct {
	fakeGit
	modified    string
	modifiedErr error
	diffs       int
}

func (g *onlyGit) run(args []string) ([]byte, error) {
	if len(args) > 1 && args[0] == "-c" {
		args = args[2:]
	}
	if len(args) > 0 && args[0] == "diff" {
		if g.diffs++; slices.Contains(args, "--diff-filter=M") {
			if g.modifiedErr != nil {
				return nil, g.modifiedErr
			}
			return []byte(g.modified), nil
		}
		if g.diffs > 1 {
			return nil, fmt.Errorf("a second diff without --diff-filter=M")
		}
	}
	return g.fakeGit.run(args)
}

const (
	onlyBase    = "package p\n\n// old\nfunc F() {\n\t_ = 1\n}\n"
	onlyComment = "package p\n\n// new words, over two lines\n\nfunc F() {\n\t_ = 1\n}\n"
	onlyCode    = "package p\n\nfunc F() {\n\t_ = 2\n}\n"
	onlyBad     = "package p\n\nimport (\n"
)

func TestRedBaseOnly(t *testing.T) {
	t.Parallel()
	boom := fmt.Errorf("boom")
	// onlyImpl is a modified pkg/impl.go, the second diff's answer and the merge base needed to read it. planReader(tt.head, nil) errors on any path tt.head lacks, so a row expecting no read fails if one happens.
	onlyImpl := func() onlyGit {
		return onlyGit{fakeGit: fakeGit{diff: "pkg/a_test.go\x00pkg/impl.go\x00docs/x.md\x00", mergeBase: "abc", atBase: map[string]string{"pkg/impl.go": onlyBase}}, modified: "pkg/impl.go\x00"}
	}
	tests := []struct {
		name    string
		git     onlyGit
		head    map[string]string
		base    string
		want    bool
		wantErr string
	}{
		{"test files with a markdown document give true", onlyGit{fakeGit: fakeGit{diff: "pkg/a_test.go\x00other/b_test.go\x00docs/x.md\x00"}}, nil, "main", true, ""},
		{"a comment-only Go edit beside a new test and a markdown file gives true", onlyImpl(), map[string]string{"pkg/impl.go": onlyComment}, "main", true, ""},
		{"a Go source file among them gives false when it is not modified", onlyGit{fakeGit: fakeGit{diff: "pkg/a_test.go\x00pkg/impl.go\x00"}}, nil, "main", false, ""},
		{"a code edit gives false", onlyImpl(), map[string]string{"pkg/impl.go": onlyCode}, "main", false, ""},
		{"an added Go file gives false", onlyGit{fakeGit: fakeGit{diff: "pkg/new.go\x00"}}, nil, "main", false, ""},
		{"a deleted source file among them gives false", onlyGit{fakeGit: fakeGit{diff: "pkg/a_test.go\x00pkg/gone.go\x00"}}, nil, "main", false, ""},
		{"a comment edit under testdata gives false", onlyGit{fakeGit: fakeGit{diff: "pkg/testdata/impl.go\x00", mergeBase: "abc", atBase: map[string]string{"pkg/testdata/impl.go": onlyBase}}, modified: "pkg/testdata/impl.go\x00"}, map[string]string{"pkg/testdata/impl.go": onlyComment}, "main", false, ""},
		{"a Go file named with a leading underscore gives false", onlyGit{fakeGit: fakeGit{diff: "pkg/_impl.go\x00", mergeBase: "abc", atBase: map[string]string{"pkg/_impl.go": onlyBase}}, modified: "pkg/_impl.go\x00"}, map[string]string{"pkg/_impl.go": onlyComment}, "main", false, ""},
		{"a Go file under a dot directory gives false", onlyGit{fakeGit: fakeGit{diff: ".hidden/impl.go\x00", mergeBase: "abc", atBase: map[string]string{".hidden/impl.go": onlyBase}}, modified: ".hidden/impl.go\x00"}, map[string]string{".hidden/impl.go": onlyComment}, "main", false, ""},
		{"a test file under testdata gives false", onlyGit{fakeGit: fakeGit{diff: "pkg/testdata/x_test.go\x00"}}, nil, "main", false, ""},
		{"a markdown document named with a leading dot gives false", onlyGit{fakeGit: fakeGit{diff: "docs/.hidden.md\x00"}}, nil, "main", false, ""},
		{"a non-Go file after a comment-only Go file gives false with no merge base and no read", onlyGit{fakeGit: fakeGit{diff: "pkg/impl.go\x00Makefile\x00"}, modified: "pkg/impl.go\x00"}, nil, "main", false, ""},
		{"a Makefile among them gives false", onlyGit{fakeGit: fakeGit{diff: "docs/x.md\x00Makefile\x00"}}, nil, "main", false, ""},
		{"a testdata file among them gives false", onlyGit{fakeGit: fakeGit{diff: "pkg/a_test.go\x00pkg/testdata/case.json\x00"}}, nil, "main", false, ""},
		{"no changed file gives false", onlyGit{}, nil, "main", false, ""},
		{"an empty base is returned", onlyGit{}, nil, "", false, "empty base"},
		{"a failed diff is returned", onlyGit{fakeGit: fakeGit{diffErr: boom}}, nil, "main", false, "git diff"},
		{"a failed modified-paths diff is returned", onlyGit{fakeGit: fakeGit{diff: "pkg/impl.go\x00"}, modifiedErr: boom}, nil, "main", false, "git diff --diff-filter=M"},
		{"a failed merge base is returned", onlyGit{fakeGit: fakeGit{diff: "pkg/impl.go\x00", mergeErr: boom}, modified: "pkg/impl.go\x00"}, nil, "main", false, "merge-base"},
		{"a failed file read is returned", onlyGit{fakeGit: fakeGit{diff: "pkg/impl.go\x00", mergeBase: "abc"}, modified: "pkg/impl.go\x00"}, nil, "main", false, "reading pkg/impl.go"},
		{"a failed show at the merge base is returned", onlyGit{fakeGit: fakeGit{diff: "pkg/impl.go\x00", mergeBase: "abc"}, modified: "pkg/impl.go\x00"}, map[string]string{"pkg/impl.go": onlyComment}, "main", false, "at the merge base"},
		{"a HEAD file that does not parse is returned", onlyGit{fakeGit: fakeGit{diff: "pkg/impl.go\x00", mergeBase: "abc", atBase: map[string]string{"pkg/impl.go": onlyBase}}, modified: "pkg/impl.go\x00"}, map[string]string{"pkg/impl.go": onlyBad}, "main", false, "pkg/impl.go: head"},
		{"a base file that does not parse is returned", onlyGit{fakeGit: fakeGit{diff: "pkg/impl.go\x00", mergeBase: "abc", atBase: map[string]string{"pkg/impl.go": onlyBad}}, modified: "pkg/impl.go\x00"}, map[string]string{"pkg/impl.go": onlyComment}, "main", false, "pkg/impl.go: base"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := tt.git
			got, err := RedBaseOnlyTestsAndDocs(g.run, planReader(tt.head, nil), tt.base)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("RedBaseOnlyTestsAndDocs(%q) error = %v, want one mentioning %q", tt.base, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("RedBaseOnlyTestsAndDocs() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("RedBaseOnlyTestsAndDocs() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRedBaseOnlyArgs(t *testing.T) {
	t.Parallel()
	g := onlyGit{fakeGit: fakeGit{diff: "pkg/a_test.go\x00"}}
	if _, err := RedBaseOnlyTestsAndDocs(g.run, planReader(nil, nil), "main"); err != nil {
		t.Fatalf("RedBaseOnlyTestsAndDocs() error = %v", err)
	}
	args := g.diffArgs
	if len(args) == 0 || args[len(args)-1] != "main...HEAD" || slices.Contains(args, "--") || !slices.Contains(args, "-z") || !slices.Contains(args, "--no-renames") || !slices.Contains(args, "--end-of-options") {
		t.Errorf("diff args = %v, want every path, NUL separated, renames off, no pathspec, the revision last", args)
	}
}
