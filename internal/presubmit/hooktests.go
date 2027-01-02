package presubmit

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
)

// hookTestRule is one branch change rule: a path prefix and the integration test its change requires.
type hookTestRule struct {
	prefix  string
	pkg     string
	pattern string
}

// hookTestRules are the change rules HookTestArgs selects from a branch's changed paths: a .githooks/ change runs the hook tests and a root Makefile change runs every test in the package.
var hookTestRules = []hookTestRule{
	{prefix: ".githooks/", pkg: "./internal/makegate", pattern: "^TestIntegrationPrePush"},
	{prefix: "Makefile", pkg: "./internal/makegate", pattern: "^Test"},
}

// HookTestArgs returns the go arguments running each rule's integration test once when base...HEAD touches an A, M or D path under its prefix; an empty base, failed diff, unreadable line or quoted path is an error.
func HookTestArgs(run Runner, base string) ([][]string, error) {
	if base == "" {
		return nil, fmt.Errorf("hook tests: empty base")
	}
	revs := base + "...HEAD"
	out, err := run([]string{"-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff", "--name-status", "--no-renames", "--end-of-options", revs})
	if err != nil {
		return nil, fmt.Errorf("git diff --name-status %s: %w", revs, err)
	}
	touched := make([]bool, len(hookTestRules))
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		status, p, ok := strings.Cut(line, "\t")
		if !ok || len(status) != 1 {
			return nil, fmt.Errorf("unreadable name-status line")
		}
		if strings.HasPrefix(p, `"`) {
			return nil, fmt.Errorf("git quoted a changed path; its hook change cannot be named")
		}
		if status != "A" && status != "M" && status != "D" {
			continue
		}
		for i, r := range hookTestRules {
			if strings.HasPrefix(p, r.prefix) {
				touched[i] = true
			}
		}
	}
	var args [][]string
	for i, r := range hookTestRules {
		if touched[i] {
			args = append(args, []string{"test", "-tags", "integration", "-count=1", "-run", r.pattern, r.pkg})
		}
	}
	return args, nil
}

// CheckHookTests returns an error naming the first hookTestRule whose pattern matches no top-level Test function in an integration-tagged test file directly in its package directory of repo. A failed directory read, file read, parse or pattern compile is returned with its cause.
func CheckHookTests(repo fs.FS) error {
	for _, r := range hookTestRules {
		dir := strings.TrimPrefix(r.pkg, "./")
		entries, err := fs.ReadDir(repo, dir)
		if err != nil {
			return fmt.Errorf("hook rule %s: reading %s: %w", r.prefix, dir, err)
		}
		files := map[string]string{}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			p := path.Join(dir, e.Name())
			src, err := fs.ReadFile(repo, p)
			if err != nil {
				return fmt.Errorf("hook rule %s: reading %s: %w", r.prefix, p, err)
			}
			files[p] = string(src)
		}
		if err := hookPatternError(files, r.pattern); err != nil {
			return fmt.Errorf("hook rule %s: %w", r.prefix, err)
		}
	}
	return nil
}

// hookPatternError returns why pattern matches no top-level Test function in an
// integration-tagged file among files. Every file is parsed in name order before
// any match is accepted, so a parse error is never masked by a match in another
// file, and a pattern compile error is returned rather than read as no match.
func hookPatternError(files map[string]string, pattern string) error {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	type parsedFile struct {
		decls  []ast.Decl
		tagged bool
	}
	parsed := make([]parsedFile, 0, len(names))
	for _, name := range names {
		src := []byte(files[name])
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		parsed = append(parsed, parsedFile{decls: f.Decls, tagged: IntegrationTagged(src)})
	}
	for _, p := range parsed {
		if !p.tagged {
			continue
		}
		for _, d := range p.decls {
			if fd, ok := d.(*ast.FuncDecl); ok && isTestFunc(fd) && re.MatchString(fd.Name.Name) {
				return nil
			}
		}
	}
	return fmt.Errorf("pattern %q matches no Test function in an integration-tagged test file", pattern)
}
