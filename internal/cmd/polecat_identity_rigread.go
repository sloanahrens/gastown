package cmd

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/beads"
)

type rigRowStore interface {
	GetAgentBeadInStoreOnly(id string) (*beads.Issue, *beads.AgentFields, error)
}

type rigRowStores struct{ pinned func(dir string) rigRowStore }

func (s rigRowStores) pinnedAt(dir string) rigRowStore {
	if s.pinned == nil {
		return beads.NewPinned(dir)
	}
	return s.pinned(dir)
}

// readRigRow reads one gt:agent row from the rig database its ID routes to, writing nothing.
func readRigRow(townRoot, id string, stores rigRowStores) (status string, fields *beads.AgentFields, err error) {
	townDir := beads.GetTownBeadsPath(townRoot)
	rigDir := beads.ResolveBeadsDirForID(townDir, id)
	if beads.ResolveBeadsDir(rigDir) == beads.ResolveBeadsDir(townDir) {
		return "", nil, fmt.Errorf("%s routes to the town database; nothing to delete", id)
	}
	issue, fields, err := stores.pinnedAt(rigDir).GetAgentBeadInStoreOnly(id)
	if err != nil {
		return "", nil, fmt.Errorf("reading rig row %s: %w", id, err)
	}
	if issue == nil {
		return "", nil, fmt.Errorf("refusing %s: not present in its rig database", id)
	}
	return issue.Status, fields, nil
}
