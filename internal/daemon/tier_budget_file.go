package daemon

import (
	"slices"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// tierBudgetLabel marks a bead filed for a package confirmed over budget; not
// tierSweepRedLabel, which drives the red hold and the early re-run.
const tierBudgetLabel = "tier-budget"

// tierBudgetOverseerLabel holds a filed bead until the overseer names the cost;
// the spec dispatcher skips a bead that carries it. It is the plain spelling
// polecat already names, not the gt:-prefixed one.
const tierBudgetOverseerLabel = polecat.NeedsOverseerLabel

// FileTierBudgetBeads files one bead per package with a Confirmed non-wall
// overrun in rec order (worst first), unless a non-closed tier-budget bead
// already has its title or a second kind names the same package. Refusals are
// logged: a refused list files nothing, a refused create leaves the rest filed.
func (d *Daemon) FileTierBudgetBeads(store tierSweepBeadStore, rec tiersweep.BudgetRecord) {
	issues, err := store.List(beads.ListOptions{Status: "all", Label: tierBudgetLabel, Limit: 0})
	if err != nil {
		d.logger.Printf("tier_budget: listing %s beads: %v", tierBudgetLabel, err)
		return
	}
	open := map[string]bool{}
	for _, is := range issues {
		if is != nil && beads.IssueStatus(is.Status) != beads.StatusClosed && slices.Contains(is.Labels, tierBudgetLabel) {
			open[is.Title] = true
		}
	}
	tmpl := d.tierSweepTemplate()
	for _, o := range rec.Over {
		title, desc, acc := TierBudgetBead(o, rec.SHA, tmpl)
		if o.Kind == "wall" || !o.Confirmed || open[title] {
			continue
		}
		open[title] = true
		if _, err := store.Create(beads.CreateOptions{Title: title, Labels: []string{tierBudgetLabel, tierBudgetOverseerLabel}, Priority: 2, Description: desc, Acceptance: acc}); err != nil {
			d.logger.Printf("tier_budget: filing a bead for %s: create refused: %v", o.Package, err)
		}
	}
}
