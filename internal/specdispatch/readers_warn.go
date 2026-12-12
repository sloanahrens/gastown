package specdispatch

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const (
	// readersWarnMax is the most readers one WARN line names.
	readersWarnMax = 5
	// readerWarnText is the WARN line for an edited non-Go file a test the
	// Constraints do not name reads.
	readerWarnText = "%s is read by %s: name each in Constraints and put its test in the Gate, or say it does not read the part being edited"
	// readerUnrunText is the WARN line for a file whose readers could not be read.
	readerUnrunText = "the test-reader check could not run for %s: %s"
)

// rootPathRe matches the shape of a root-level file name, which
// constraintFilePaths drops for lacking a directory; the two-letter minimum
// suffix keeps "e.g" out. Shape alone cannot tell a file from an identifier
// such as got.Empty, so rootFileOf also requires a real root-file suffix.
var rootPathRe = regexp.MustCompile(`^\.?[A-Za-z0-9_][A-Za-z0-9_.+-]*\.[A-Za-z][A-Za-z0-9]{1,6}$`)

// rootFileSuffixes are the suffixes a repository holds on a root-level file. A
// token with any other suffix is prose: got.Empty and time.Sleep name Go
// selectors, and warning on them buries the real hit (gt-g3axjd.5).
var rootFileSuffixes = []string{
	"json", "yaml", "yml", "toml", "md", "txt", "tsv", "mod", "sum",
	"sh", "ts", "js", "py", "cfg", "lock", "env",
}

// rootFileOf reports whether tok is a root-level file: the shape rootPathRe
// accepts and a suffix in rootFileSuffixes, compared lower-case on the whole
// suffix after the last dot so .om.json reads as json.
func rootFileOf(tok string) bool {
	if strings.Contains(tok, "/") || !rootPathRe.MatchString(tok) {
		return false
	}
	suffix := tok[strings.LastIndex(tok, ".")+1:]
	return slices.Contains(rootFileSuffixes, strings.ToLower(suffix))
}

// readerWarnings returns one WARN line per editable non-Go path that a test at
// the target ref reads without the Constraints naming it. A reader that only
// mentions the path is a false positive the filer clears by naming it.
func readerWarnings(constraints string, tree *TargetTree) []string {
	if tree == nil || tree.Err != "" || tree.ReadersOf == nil {
		return nil
	}
	paths := constraintFilePaths(constraints)
	for _, tok := range PathTokens(constraints) {
		if rootFileOf(tok) && !slices.Contains(paths, tok) {
			paths = append(paths, tok)
		}
	}
	var out []string
	for _, p := range paths {
		if strings.HasSuffix(p, ".go") || referenceOnly(constraints, p) {
			continue
		}
		readers, err := tree.ReadersOf(p)
		if err != nil {
			first, _, _ := strings.Cut(strings.TrimSpace(err.Error()), "\n")
			out = append(out, fmt.Sprintf(readerUnrunText, p, strings.TrimSpace(first)))
			continue
		}
		var tests []string
		for _, r := range readers {
			if readerIsTest(r) && !strings.Contains(constraints, r) {
				tests = append(tests, r)
			}
		}
		if len(tests) > readersWarnMax {
			tests = tests[:readersWarnMax]
		}
		if len(tests) > 0 {
			out = append(out, fmt.Sprintf(readerWarnText, p, strings.Join(tests, ", ")))
		}
	}
	return out
}

// readerIsTest reports whether path is a test file or sits under a tests/ directory.
func readerIsTest(path string) bool {
	for _, suffix := range []string{"_test.go", ".test.ts", ".test.js", "_test.py"} {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "tests" {
			return true
		}
	}
	return false
}
