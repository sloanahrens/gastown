package presubmit

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// RedBaseOnlyTestsAndDocs reports whether base...HEAD changes at least one file and every changed file is one no test can judge: a Go test file, a Markdown document, or a Go source file changed only in comments and layout (gt-nghgls, gt-i3wgja). A path that is neither, or a Go file the go tool skips (under testdata, a `_` or `.` directory, or named so), gives false at once, and every failed diff, merge base, read, show or GoCommentOnly is an error.
func RedBaseOnlyTestsAndDocs(run Runner, read FileReader, base string) (bool, error) {
	if base == "" {
		return false, fmt.Errorf("red-base only tests and docs: empty base")
	}
	revs := base + "...HEAD"
	out, err := run(redBaseOnlyDiffArgs(revs))
	if err != nil {
		return false, fmt.Errorf("git diff --name-only %s: %w", revs, err)
	}
	var sources []string
	changed := 0
	for _, p := range strings.Split(string(out), "\x00") {
		if p == "" {
			continue
		}
		changed++
		source, ok := redBaseOnlyKind(p)
		if !ok {
			return false, nil
		}
		if source {
			sources = append(sources, p)
		}
	}
	if len(sources) == 0 {
		return changed > 0, nil
	}
	out, err = run(redBaseOnlyDiffArgs(revs, "--diff-filter=M"))
	if err != nil {
		return false, fmt.Errorf("git diff --diff-filter=M %s: %w", revs, err)
	}
	modified := strings.Split(string(out), "\x00")
	for _, p := range sources {
		if !slices.Contains(modified, p) {
			return false, nil
		}
	}
	mb, err := mergeBase(run, base)
	if err != nil {
		return false, err
	}
	for _, p := range sources {
		head, err := read(p)
		if err != nil {
			return false, fmt.Errorf("reading %s: %w", p, err)
		}
		before, err := run([]string{"show", mb + ":" + p})
		if err != nil {
			return false, fmt.Errorf("reading %s at the merge base: %w", p, err)
		}
		only, err := GoCommentOnly(p, before, head)
		if err != nil {
			return false, err
		}
		if !only {
			return false, nil
		}
	}
	return true, nil
}

// redBaseOnlyDiffArgs is the name-only diff both calls run: every changed path, NUL separated, renames off, with filter (if any) before the revision, which is last.
func redBaseOnlyDiffArgs(revs string, filter ...string) []string {
	args := []string{"-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff", "--name-only", "--no-renames", "-z"}
	args = append(args, filter...)
	return append(args, "--end-of-options", revs)
}

// redBaseOnlyKind says what changing p means: source true is a Go source file to read, source false with ok true is a doc, and ok false is a path that makes the change judged.
func redBaseOnlyKind(p string) (source, ok bool) {
	switch {
	case isGoSource(p):
		return true, true
	case strings.HasSuffix(p, "_test.go") && isTestFile(p), strings.HasSuffix(p, ".md") && !strings.HasPrefix(path.Base(p), "_") && !strings.HasPrefix(path.Base(p), "."):
		return false, true
	}
	return false, false
}
