package presubmit

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
)

// sweepOnlyIntegrationDirs names the package directories whose integration
// tests post-land cannot run, mapped to the reason, so the check leaves them
// to the tier sweep.
var sweepOnlyIntegrationDirs = map[string]string{
	"internal/beads/trackerclient": "its integration tests need PostgreSQL 17, which the ci-base image does not carry and the tier sweep's polecat image does (gt-jxiaot)",
	"internal/tmux":                "its integration tests need tmux, which the ci-base image does not carry and the tier sweep's polecat image does",
}

// Reasons a changed file is named in notRun.
const (
	notRunNestedModule = "in a nested module, outside the root build"
	notRunUntagged     = "its build line does not require the integration tag"
	notRunNoTest       = "no Test function added or changed"
)

// ChangedIntegrationTests names, per package directory, the top-level Test
// functions base...HEAD adds or whose body it changes in integration-tagged
// test files, with each declaration's line at HEAD, so post-land can run the
// tests a landing changed. An added file counts every test, and so
// does a modified tagged file when a top-level declaration other than a Test
// function or an import changed, was added or was removed, since a changed
// helper or constant can affect any test in the file; a comment,
// spacing or import edit alone counts no test. notRun names, sorted, each changed file
// the check cannot run as "<path>: <reason>": a nested module's tagged file,
// read through read, is "in a nested module, outside the root build"; a file
// the integration build excludes, such as one named for another GOOS, is
// "excluded by its build constraints on <GOOS>"; a file in a
// sweepOnlyIntegrationDirs directory gives the reason that map holds. A
// changed file named "_integration_test.go" that gives no test is also listed:
// "its build line does not require the integration tag", also in a nested
// module, or, when tagged, "no Test function added or changed", also for a
// file with no Test function when a helper changed. Neither adds a package;
// an added file counts every test, and a file with no changed test
// adds none unless it is named "_integration_test.go". Packages sort by
// directory, tests by name. A failed file list, merge-base read, merge-base
// file read, head read, build check or parse is an error naming the file or
// step.
func ChangedIntegrationTests(run Runner, read FileReader, base string) (packages []RedBasePackage, notRun []string, err error) {
	files, notJudged, err := RedBaseFiles(run, base)
	if err != nil {
		return nil, nil, err
	}
	var mb string
	if len(files) > 0 {
		if mb, err = mergeBase(run, base); err != nil {
			return nil, nil, err
		}
	}
	// A nested module's tests are outside the root build, so a tagged one is
	// named as not run rather than dropped. A file named "_integration_test.go"
	// that lacks the tag is named with the tag reason instead of dropped.
	for _, p := range notJudged {
		head, err := read(p)
		if err != nil {
			return nil, nil, fmt.Errorf("reading %s: %w", p, err)
		}
		switch {
		case IntegrationTagged(head):
			notRun = append(notRun, p+": "+notRunNestedModule)
		case strings.HasSuffix(p, "_integration_test.go"):
			notRun = append(notRun, p+": "+notRunUntagged)
		}
	}
	// The tier builds with the integration tag; without it every tagged file
	// would look excluded and nothing would run.
	ctx := build.Default
	ctx.BuildTags = append(slices.Clone(ctx.BuildTags), "integration")
	byDir := map[string]*RedBasePackage{}
	for _, f := range files {
		head, err := read(f.Path)
		if err != nil {
			return nil, nil, fmt.Errorf("reading %s: %w", f.Path, err)
		}
		tagged := IntegrationTagged(head)
		if tagged {
			builds, err := RedBaseBuilds(&ctx, f.Path, head)
			if err != nil {
				return nil, nil, err
			}
			if !builds {
				notRun = append(notRun, f.Path+": excluded by its build constraints on "+ctx.GOOS)
				continue
			}
			if reason, ok := sweepOnlyIntegrationDirs[path.Dir(f.Path)]; ok {
				notRun = append(notRun, f.Path+": "+reason)
				continue
			}
		}
		var before []byte // an added file is absent at the merge base
		if !f.Added {
			if before, err = run([]string{"show", mb + ":" + f.Path}); err != nil {
				return nil, nil, fmt.Errorf("reading %s at the merge base: %w", f.Path, err)
			}
		}
		// All three calls parse head or before, so a parse error in one can
		// hide another's; one joined error reports every path.
		declChanged := false
		var declErr error
		if tagged && !f.Added {
			declChanged, declErr = nonTestDeclChanged(f.Path, before, head, func(w io.Writer, d ast.Decl) error {
				// A fresh FileSet is on purpose: positions do not reach the text, so a spacing change alone is no change.
				return printer.Fprint(w, token.NewFileSet(), d)
			})
		}
		if declChanged {
			before = nil // every test in head counts, as for an added file
		}
		names, nameErr := ChangedTaggedTests(f.Path, before, head)
		tests, testErr := RedBaseTests(f.Path, head, names)
		if nameErr != nil || testErr != nil || declErr != nil {
			return nil, nil, fmt.Errorf("%s: %w", f.Path, errors.Join(nameErr, testErr, declErr))
		}
		if len(names) == 0 {
			if strings.HasSuffix(f.Path, "_integration_test.go") {
				reason := notRunNoTest
				if !tagged {
					reason = notRunUntagged
				}
				notRun = append(notRun, f.Path+": "+reason)
			}
			continue // untagged, or no test changed
		}
		dir := path.Dir(f.Path)
		pkg := byDir[dir]
		if pkg == nil {
			pkg = &RedBasePackage{Dir: dir}
			byDir[dir] = pkg
		}
		pkg.Files = append(pkg.Files, f.Path)
		pkg.Tests = append(pkg.Tests, tests...)
	}
	slices.Sort(notRun)
	for _, dir := range slices.Sorted(maps.Keys(byDir)) {
		pkg := byDir[dir]
		slices.SortFunc(pkg.Tests, func(a, b RedBaseTest) int { return strings.Compare(a.Name, b.Name) })
		packages = append(packages, *pkg)
	}
	return packages, notRun, nil
}

// nonTestDeclChanged reports whether before and head differ in any top-level
// declaration other than an import or a Test function. print prints each
// declaration from a parse without comments, so a comment, spacing or import
// edit alone is no change; it is injected so a test can drive its failure. An
// error names path when a side does not parse or a declaration cannot print.
func nonTestDeclChanged(path string, before, head []byte, print func(io.Writer, ast.Decl) error) (bool, error) {
	decls := func(src []byte) ([]string, error) {
		file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", path, err)
		}
		var out []string
		for _, d := range file.Decls {
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.IMPORT {
				continue
			}
			if fd, ok := d.(*ast.FuncDecl); ok && isTestFunc(fd) {
				continue
			}
			var buf strings.Builder
			if err := print(&buf, d); err != nil {
				return nil, fmt.Errorf("%s: printing declaration: %w", path, err)
			}
			out = append(out, buf.String())
		}
		return out, nil
	}
	old, err := decls(before)
	if err != nil {
		return false, err
	}
	cur, err := decls(head)
	if err != nil {
		return false, err
	}
	return !slices.Equal(old, cur), nil
}

// mergeBase returns the commit the branch forked from: the file a removed line
// is judged against, since the diff is taken from it to HEAD.
func mergeBase(run Runner, base string) (string, error) {
	out, err := run([]string{"merge-base", "--end-of-options", base, "HEAD"})
	if err != nil {
		return "", fmt.Errorf("git merge-base %s HEAD: %w", base, err)
	}
	sha := strings.TrimSpace(string(out))
	if sha == "" {
		return "", fmt.Errorf("git merge-base %s HEAD: no common ancestor", base)
	}
	return sha, nil
}
