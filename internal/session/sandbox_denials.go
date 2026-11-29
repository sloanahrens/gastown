package session

import "strings"

// sandboxDenialLines returns the denial lines of a sandbox log in the order
// they appear, each ending in a newline, and the empty string when none match.
//
// A line is a denial when it holds "[OCSF" and also holds "] DENIED " or
// "] BLOCKED ", as openshell logs print them:
//
//	[1775014132.690] [sandbox] [OCSF ] [ocsf] NET:OPEN [MED] DENIED /usr/bin/curl(64) -> httpbin.org:443 [policy:- engine:opa]
//
// A line that mentions DENIED without the OCSF shape is not a denial.
func sandboxDenialLines(log string) string {
	var b strings.Builder
	for _, line := range strings.Split(log, "\n") {
		if !strings.Contains(line, "[OCSF") {
			continue
		}
		if !strings.Contains(line, "] DENIED ") && !strings.Contains(line, "] BLOCKED ") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}
