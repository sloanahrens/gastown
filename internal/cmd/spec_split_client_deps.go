package cmd

import "github.com/steveyegge/gastown/internal/beads"

// specSplitClientDeps is specSplitRawDeps over a beads.Client, for a tracker rig
// where bd sql is refused. Dependents come from DepListUp, which carries each
// relation. Targets come from DepList, which lists external targets id-only.
type specSplitClientDeps struct{ db beads.Client }

// Dependents returns every dependent of id and its relation.
func (s specSplitClientDeps) Dependents(id string) ([]beads.IssueDep, error) {
	return s.db.DepListUp(id, "")
}

// Targets returns every stored target of issue, an external form included.
func (s specSplitClientDeps) Targets(issue string) ([]string, error) {
	deps, err := s.db.DepList(issue, "")
	if err != nil {
		return nil, err
	}
	var targets []string
	for _, d := range deps {
		targets = append(targets, d.ID)
	}
	return targets, nil
}
