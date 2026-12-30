package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"go/format"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/guardlint"
	"github.com/steveyegge/gastown/internal/presubmit"
)

// testwaitsRuleFile is the presubmit rule source whose presence in the worktree
// says this checkout carries the testwaits check to run.
const testwaitsRuleFile = "internal/presubmit/testwaits.go"

// refuseUnboundedTestWaits refuses a submission whose added test lines wait
// with no bound, before the push: the gate fails such a branch at testwaits, and
// a seat runs no gate. It runs only where testwaitsRuleFile exists under the
// worktree; an absent file skips the check and any other stat error refuses.
func refuseUnboundedTestWaits(g doneSeatGit, base string) error {
	if _, err := os.Stat(filepath.Join(g.WorkDir(), testwaitsRuleFile)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("cannot submit: checking whether the testwaits check applies: %w", err)
	}
	diff, err := presubmit.ReadDiff(g.Output, base)
	if err != nil {
		return fmt.Errorf("cannot submit: reading the branch diff for the testwaits check: %w", err)
	}
	res, err := presubmit.JudgeTestWaits(bytes.NewReader(diff), func(p string) ([]byte, error) {
		return g.ShowFileBytesAtRev("HEAD", p)
	})
	if err != nil {
		return fmt.Errorf("cannot submit: judging the added test lines for waits with no bound: %w", err)
	}
	if len(res.Findings) == 0 {
		return nil
	}
	var lines []string
	for _, f := range res.Findings {
		lines = append(lines, fmt.Sprintf("%s:%d: added wait with no bound: %s", f.Path, f.Line, f.Text))
	}
	return fmt.Errorf("cannot submit: the branch adds %d test line(s) that wait with no bound, which the gate fails at testwaits:\n%s\nBound each wait with a select case on a timer or clock (a time.After arm needs //testpolicy:allow no-sleep, as in buildsrc_test.go), a loop condition, a Wait call inside a synctest.Test literal, synctest.Wait, or a non-select form; a select of only data channels and the test's own context counts as no bound", len(res.Findings), strings.Join(lines, "\n"))
}

// failOpenBaselineFile is the guardlint baseline whose presence in the worktree
// says this checkout carries the fail-open guard check to run.
const failOpenBaselineFile = "internal/guardlint/baseline.txt"

// refuseNewFailOpenGuards refuses a submission that adds a fail-open guard
// finding, before the push: the gate fails such a branch at
// TestNoNewFailOpenGuards. It judges the whole internal tree as that test does,
// calling guardlint directly; the binary's copy of the checker may be older
// than the branch's, so the gate stays the judge. It runs only where
// failOpenBaselineFile exists under the worktree; an absent file skips the
// check and any other stat, parse or read error refuses.
func refuseNewFailOpenGuards(g doneSeatGit) error {
	baselinePath := filepath.Join(g.WorkDir(), failOpenBaselineFile)
	if _, err := os.Stat(baselinePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("cannot submit: checking whether the fail-open guard check applies: %w", err)
	}
	baseline, err := guardlint.LoadBaseline(baselinePath)
	if err != nil {
		return fmt.Errorf("cannot submit: reading the fail-open guard baseline: %w", err)
	}
	findings, err := guardlint.Check(filepath.Join(g.WorkDir(), "internal"))
	if err != nil {
		return fmt.Errorf("cannot submit: scanning the worktree for fail-open guards: %w", err)
	}
	var unbaselined []guardlint.Finding
	for _, f := range findings {
		if !baseline[f.Key()] {
			unbaselined = append(unbaselined, f)
		}
	}
	if len(unbaselined) == 0 {
		return nil
	}
	var b strings.Builder
	for _, f := range unbaselined {
		b.WriteString(f.String() + "\n")
	}
	return fmt.Errorf("cannot submit: the worktree adds %d fail-open guard finding(s) not in %s, which the gate fails at TestNoNewFailOpenGuards:\n%sReturn guard.Result instead (see internal/guard), or add a comment and baseline key if the error is deliberately narrowed", len(unbaselined), failOpenBaselineFile, b.String())
}

// refuseUnparsedGoFiles refuses a submission whose changed Go files do not parse
// or are not gofmt-formatted, before the push: a sandbox seat has no Go toolchain.
// Every changed file is read and formatted first, and only then written; a file
// that does not parse or read is not written. An unformatted refusal names each
// file's first differing line and writes it formatted into the worktree.
func refuseUnparsedGoFiles(g doneSeatGit, base string) error {
	changed, err := g.DiffNamesKept(base, "HEAD")
	if err != nil {
		return fmt.Errorf("cannot submit: listing the files changed over %s: %w", base, err)
	}
	var unformatted []string
	var formatted []formattedGoFile
	for _, p := range changed {
		elems := strings.Split(p, "/")
		if path.Ext(p) != ".go" || slices.Contains(elems, "testdata") || slices.Contains(elems, "vendor") {
			continue
		}
		src, err := g.ShowFileBytesAtRev("HEAD", p)
		if err != nil {
			return fmt.Errorf("cannot submit: reading %s at HEAD: %w", p, err)
		}
		dst, err := format.Source(src)
		if err != nil {
			return fmt.Errorf("cannot submit: %s does not parse as Go: %w", p, err)
		}
		if !bytes.Equal(dst, src) {
			line, text := firstFormattedDiff(src, dst)
			unformatted = append(unformatted, fmt.Sprintf("%s line %d as gofmt formats it: %s", p, line, text))
			formatted = append(formatted, formattedGoFile{path: p, data: dst})
		}
	}
	if len(unformatted) > 0 {
		if err := writeFormatted(g.WorkDir(), formatted); err != nil {
			return fmt.Errorf("cannot submit: writing the gofmt-formatted files into the worktree: %w", err)
		}
		return fmt.Errorf("cannot submit: Go files are not gofmt-formatted, and gt done has formatted them in the worktree\nCommit them, then run gt done again\nFormatted: %s", strings.Join(unformatted, "\n"))
	}
	return nil
}

// formattedGoFile is a changed Go file's path and its gofmt-formatted bytes.
type formattedGoFile struct {
	path string
	data []byte
}

// writeFormatted writes each file through an os.Root, which refuses a name leaving
// workDir through a symlink at any component; each must be a regular file, mode kept.
func writeFormatted(workDir string, files []formattedGoFile) error {
	root, err := os.OpenRoot(workDir)
	if err != nil {
		return fmt.Errorf("opening the worktree for %s: %w", files[0].path, err)
	}
	defer func() { _ = root.Close() }()
	for _, f := range files {
		info, err := root.Lstat(f.path)
		if err == nil && info.Mode().IsRegular() {
			err = root.WriteFile(f.path, f.data, info.Mode().Perm())
		} else if err == nil {
			err = errors.New("not a regular file")
		}
		if err != nil {
			return fmt.Errorf("%s: %w", f.path, err)
		}
	}
	return nil
}

// firstFormattedDiff returns the 1-based line number of the first line where src
// and gofmt's dst differ, and that line as dst writes it, empty when dst has no
// such line.
func firstFormattedDiff(src, dst []byte) (int, string) {
	a, b := strings.Split(string(src), "\n"), strings.Split(string(dst), "\n")
	for i := 0; i < len(a) || i < len(b); i++ {
		if i < len(a) && i < len(b) && a[i] == b[i] {
			continue
		}
		if i < len(b) {
			return i + 1, b[i]
		}
		return i + 1, ""
	}
	return len(a), ""
}
