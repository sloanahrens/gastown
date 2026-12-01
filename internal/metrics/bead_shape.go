package metrics

import (
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// beadTextShape is the countable shape of one bead's filed text.
type beadTextShape struct {
	AcceptanceCheckboxes int
	ConstraintBullets    int
	Characters           int
	FilePaths            int
	PackagePaths         int
	TestMentions         int
}

// textShape counts the shape of a bead's filed text.
//
// The two bullet counts read only their own level-2 section, named Acceptance
// or Constraints in any case: the section ends at the next "## " heading, and a
// level-3 heading does not end it. A checkbox is a "- [ ]" or "- [x]" line; a
// constraint bullet is any "- " line. Characters is the length in runes.
// FilePaths counts the distinct tokens holding a slash and ending in a dot
// extension; PackagePaths the distinct directories among the tokens under
// internal/, cmd/ or pkg/, where a file path counts as the directory holding it.
// TestMentions counts the words that begin with "test".
func textShape(description string) beadTextShape {
	shape := beadTextShape{Characters: utf8.RuneCountInString(description)}
	section := ""
	for _, line := range strings.Split(description, "\n") {
		if name, ok := beadShapeHeading(line); ok {
			section = strings.ToLower(name)
			continue
		}
		switch section {
		case "acceptance":
			if strings.HasPrefix(line, "- [ ]") || strings.HasPrefix(line, "- [x]") {
				shape.AcceptanceCheckboxes++
			}
		case "constraints":
			if strings.HasPrefix(line, "- ") {
				shape.ConstraintBullets++
			}
		}
	}
	shape.FilePaths, shape.PackagePaths = beadShapePaths(description)
	shape.TestMentions = beadTestMentions(description)
	return shape
}

// beadShapeHeading returns line's name when line is a level-2 heading: a "### "
// line's third byte is another hash, not the space "## " needs.
func beadShapeHeading(line string) (string, bool) {
	name, ok := strings.CutPrefix(strings.TrimSpace(line), "## ")
	if !ok {
		return "", false
	}
	return strings.TrimSpace(name), true
}

// beadShapePaths counts text's distinct file paths and package paths. Tokens
// are runs of path characters, so a backtick or comma around a path does not
// hide it, and a trailing full stop is cut so a path ending a sentence counts.
func beadShapePaths(text string) (files, packages int) {
	fileSet, packageSet := make(map[string]bool), make(map[string]bool)
	for _, token := range strings.FieldsFunc(text, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '-' || r == '_' ||
			unicode.IsLetter(r) || unicode.IsDigit(r))
	}) {
		token = strings.TrimRight(token, ".")
		if beadFileRE.MatchString(token) {
			fileSet[token] = true
		}
		if strings.HasPrefix(token, "internal/") || strings.HasPrefix(token, "cmd/") || strings.HasPrefix(token, "pkg/") {
			if beadFileRE.MatchString(token) {
				token = path.Dir(token)
			}
			packageSet[token] = true
		}
	}
	return len(fileSet), len(packageSet)
}

// beadFileRE matches a token holding a slash and ending in a dot extension.
var beadFileRE = regexp.MustCompile(`^[\w.-]*/[\w./-]*\.[A-Za-z0-9]+$`)

// beadTestMentions counts the words that begin with "test", so "tests" and
// "TestFoo" each count and "latest" does not.
func beadTestMentions(text string) int {
	n := 0
	for _, word := range strings.FieldsFunc(text, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r))
	}) {
		if strings.HasPrefix(strings.ToLower(word), "test") {
			n++
		}
	}
	return n
}
