package specdispatch

import (
	"regexp"
	"slices"
	"strings"
)

// hygieneWarnText is the WARN line for Constraints that name a home path and no hygiene allow row.
const hygieneWarnText = "Constraints name a home directory path and no tests/hygiene/allow.tsv row: name the allow row in Constraints if the rig has tests/hygiene/allow.tsv"

// hygieneHomeRe matches a home path literal: "/Users/" or "/home/" followed by a name.
var hygieneHomeRe = regexp.MustCompile(`/(?:Users|home)/[A-Za-z0-9_.-]+`)

// hygieneWarnings returns the one WARN line when a backticked span holds a home path and constraints names no allow row. Advice only.
func hygieneWarnings(constraints string) []string {
	spans := codeRe.FindAllString(constraints, -1)
	if strings.Contains(constraints, "tests/hygiene/allow.tsv") || !slices.ContainsFunc(spans, hygieneHomeRe.MatchString) {
		return nil
	}
	return []string{hygieneWarnText}
}
