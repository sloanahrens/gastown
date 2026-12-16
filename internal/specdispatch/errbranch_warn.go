package specdispatch

import (
	"regexp"
)

// errbranchWarnText is the WARN line for Constraints that order an error return with no test row for it.
const errbranchWarnText = "Constraints order an error return and name no test row that drives it: add a row per ordered error return (an error row, error case or failing fake) to Constraints or Acceptance"

// errbranchReturnRe matches "returns an error", "returns the error" or "error return".
var errbranchReturnRe = regexp.MustCompile(`(?i)\breturns?\s+(?:an?\s+|the\s+)?error\b|\berror\s+returns?\b`)

// errbranchRowRe matches the words that name a test row for an error return.
var errbranchRowRe = regexp.MustCompile(`(?i)error (?:row|case|branch)|errbranch|failing fake|fails when`)

// errbranchWarnings returns the one WARN line when constraints order an error return and neither constraints nor acceptance names a row for it. Advice only.
func errbranchWarnings(constraints, acceptance string) []string {
	if !errbranchReturnRe.MatchString(constraints) || errbranchRowRe.MatchString(constraints) || errbranchRowRe.MatchString(acceptance) {
		return nil
	}
	return []string{errbranchWarnText}
}
