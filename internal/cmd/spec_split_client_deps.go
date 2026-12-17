package cmd

import "github.com/steveyegge/gastown/internal/beads"

// specSplitStore is a store that answers both the client reads and the declared
// SQL reads. beads.Client has no SQLCSV, so the SQL reader needs this wider type;
// *beads.Beads satisfies it.
type specSplitStore interface {
	beads.Client
	sqlStore
}

// specSplitRawDepsFor returns the dependency reader for rig: the client reader
// on a tracker rig, where bd sql is refused, else the SQL reader over db. A rig
// whose backend cannot be decided returns an error and no reader; it is never
// read as the SQL one.
func specSplitRawDepsFor(townRoot, rig string, db specSplitStore) (specSplitRawDeps, error) {
	onTracker, err := beads.RigOnTracker(townRoot, rig)
	if err != nil {
		return nil, err
	}
	if onTracker {
		return specSplitClientDeps{db}, nil
	}
	return specSplitSQLDeps{db}, nil
}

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
