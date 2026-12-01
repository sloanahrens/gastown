package landworker

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/presubmit"
)

// IntegrationFinding is one bead a red post-land integration run files.
type IntegrationFinding struct{ Title, Detail string }

// IntegrationFindings turns a landing's integration log into the beads to file
// (gt-jparwb). A read error, a parse error or no FAIL line gives one finding
// naming no test. Otherwise there is one per distinct FAIL, in log order.
func IntegrationFindings(rig, commit, log string, readErr error) []IntegrationFinding {
	if readErr != nil {
		return []IntegrationFinding{integrationNoTest(rig, commit, "log could not be read: "+readErr.Error())}
	}
	outcomes, err := presubmit.ParseLandedOutcomes(log)
	if err != nil {
		return []IntegrationFinding{integrationNoTest(rig, commit, "log could not be parsed: "+err.Error())}
	}
	var findings []IntegrationFinding
	seen := map[presubmit.LandedOutcome]bool{}
	for _, o := range outcomes {
		if o.Result != "FAIL" || seen[o] {
			continue
		}
		seen[o] = true
		findings = append(findings, IntegrationFinding{
			Title:  fmt.Sprintf("post-land integration red: %s %s %s", rig, o.Package, o.Test),
			Detail: fmt.Sprintf("commit %s: %s %s failed in the landed integration run", commit, o.Package, o.Test),
		})
	}
	if len(findings) == 0 {
		return []IntegrationFinding{integrationNoTest(rig, commit, "log has no FAIL line")}
	}
	return findings
}

// integrationNoTest is the one finding for a red run that names no test.
func integrationNoTest(rig, commit, reason string) IntegrationFinding {
	return IntegrationFinding{
		Title:  fmt.Sprintf("post-land integration red: %s (no test named)", rig),
		Detail: fmt.Sprintf("commit %s: %s", commit, reason),
	}
}
