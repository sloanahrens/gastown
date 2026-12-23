package specdispatch

import (
	"regexp"
	"strings"
)

// errbranchWarnText is the WARN line for Constraints that order an error return with no test row for it.
const errbranchWarnText = "Constraints order an error return and name no test row that drives it: add a row per ordered error return (an error row, error case or failing fake) to Constraints or Acceptance"

// errbranchReturnRe matches "returns an error", "returns the error" or "error return".
var errbranchReturnRe = regexp.MustCompile(`(?i)\breturns?\s+(?:an?\s+|the\s+)?error\b|\berror\s+returns?\b`)

// errbranchRowRe matches the words that name a test row for an error return.
var errbranchRowRe = regexp.MustCompile(`(?i)error (?:row|case|branch)|errbranch|failing fake|fails when`)

// errbranchNegationRe matches the words that negate an error return in the clause before it.
var errbranchNegationRe = regexp.MustCompile(`(?i)\b(?:no|not|never|without|nor|neither)\b|n't\b`)

// errbranchWarnings returns the one WARN line when constraints order an error return and neither constraints nor acceptance names a row for it. Advice only.
func errbranchWarnings(constraints, acceptance string) []string {
	orders := false
	for _, m := range errbranchReturnRe.FindAllStringIndex(constraints, -1) {
		// Go has no look-behind, so the clause before each match is checked for a negating word.
		from := max(m[0]-40, 0)
		if i := strings.LastIndexAny(constraints[from:m[0]], ".;\n"); i >= 0 {
			from += i + 1
		}
		if !errbranchNegationRe.MatchString(constraints[from:m[0]]) {
			orders = true
		}
	}
	if !orders || errbranchRowRe.MatchString(constraints) || errbranchRowRe.MatchString(acceptance) {
		return nil
	}
	return []string{errbranchWarnText}
}
