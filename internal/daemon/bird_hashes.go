package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
)

// currentDirectiveHashes hashes the polecat directive rendered for the town and
// each rig layer; an unreadable registry or nothing rendered is an error, not an empty set.
func currentDirectiveHashes(townRoot string) (map[string]bool, error) {
	rigs, err := config.LoadRigsConfigOrEmpty(constants.MayorRigsPath(townRoot))
	if err != nil {
		return nil, fmt.Errorf("reading rigs registry: %w", err)
	}
	layers := []string{""}
	for rig := range rigs.Rigs {
		layers = append(layers, rig)
	}
	hashes := make(map[string]bool, len(layers))
	for _, rig := range layers {
		text, ok := config.RenderRoleDirective("polecat", townRoot, rig)
		if !ok {
			continue
		}
		sum := sha256.Sum256([]byte(text))
		hashes[hex.EncodeToString(sum[:])[:12]] = true
	}
	if len(hashes) == 0 {
		return nil, fmt.Errorf("no polecat directive renders in %s", townRoot)
	}
	return hashes, nil
}
