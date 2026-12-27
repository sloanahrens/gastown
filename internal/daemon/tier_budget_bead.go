package daemon

import (
	"fmt"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/specdispatch"
	"github.com/steveyegge/gastown/internal/testpolicy"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

const (
	// tierBudgetCPUDefault mirrors the budget runner's -budget default.
	tierBudgetCPUDefault = "10s user CPU"
	tierBudgetBeadSize   = "One worker, one MR.\nChange: at most 150 added lines in 5 files."
)

// tierBudgetLimit names the limit o crossed; an unknown kind names itself.
func tierBudgetLimit(kind string) string {
	switch kind {
	case "cpu":
		return tierBudgetCPUDefault
	case "wall":
		return testpolicy.FastTierMaxWall.String() + " wall time per package"
	case "unmeasured":
		return "none: the run recorded no CPU time, so the budget cannot judge it"
	}
	return "unknown overrun kind " + kind
}

// tierBudgetDetail gives package, kind, seconds, limit and commit.
func tierBudgetDetail(o tiersweep.BudgetOver, sha string) string {
	return fmt.Sprintf("Package %s is over its time budget: kind %s, %gs, limit %s, commit %s.", o.Package, o.Kind, o.Seconds, tierBudgetLimit(o.Kind), shortSHA(sha))
}

// TierBudgetBead returns the shaped bead for a package over its time budget
// (hq-jk295); sections follow tmpl and the acceptance field carries the description's box.
func TierBudgetBead(o tiersweep.BudgetOver, sha string, tmpl specdispatch.Template) (title, description, acceptance string) {
	title = fmt.Sprintf("tier budget: %s over its time budget", o.Package)
	acceptance = fmt.Sprintf("- [ ] The diff removes cost from %s's tests and does none of those: it does not raise a budget, add a line to internal/testpolicy/overbudget.txt or internal/testpolicy/unconverted.txt, or skip a test.", o.Package)
	facts := tierBudgetDetail(o, sha)
	bodies := map[string]string{
		"goal":         facts + " Make the package's tests cheaper so it fits its time budget.",
		"constraints":  "- The overseer profiles the package, names the tests or the shared cost to change here, then removes the label needs-overseer.\n- Make the package's tests cheaper.\n- Do not raise a budget, add a line to internal/testpolicy/overbudget.txt or internal/testpolicy/unconverted.txt, or skip a test.",
		"out of scope": "Raising a budget, exempting the package, and skipping a test.",
		"gate":         "gt done; the landing runs the gate. The next budget run is the proof of the fix.",
		"size":         tierBudgetBeadSize,
		"acceptance":   acceptance,
	}
	names := append([]string(nil), tmpl.Sections...)
	if !slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, "acceptance") }) {
		names = append(names, "Acceptance")
	}
	parts := make([]string, 0, len(names))
	for _, name := range names {
		body, ok := bodies[strings.ToLower(name)]
		if !ok {
			body = facts
		}
		parts = append(parts, "## "+name+"\n\n"+body)
	}
	description = facts + "\n\n" + strings.Join(parts, "\n\n") + "\n"
	return title, description, acceptance
}
