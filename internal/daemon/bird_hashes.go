package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
)

// currentDirectiveHashes returns the proof hash of the polecat directive for the
// town layer ("") and for every rig in the registry. A bird's line does not say
// which layer it read, so each one counts. An input that cannot be read is an
// error, never a shorter set, and so is a town where nothing renders.
func currentDirectiveHashes(townRoot string) (map[string]bool, error) {
	rigs, err := config.LoadRigsConfig(constants.MayorRigsPath(townRoot))
	if err != nil {
		return nil, fmt.Errorf("reading rigs registry: %w", err)
	}
	layers := []string{""}
	for rig := range rigs.Rigs {
		layers = append(layers, rig)
	}
	hashes := make(map[string]bool, len(layers))
	for _, rig := range layers {
		// RenderRoleDirective drops an unreadable file, so the read comes first and
		// its error is returned; only a file that does not exist is absent.
		if _, _, err := config.ReadRoleDirectiveFrom("polecat", townRoot, rig, os.ReadFile); err != nil {
			return nil, fmt.Errorf("reading polecat directive for layer %q: %w", rig, err)
		}
		text, ok := config.RenderRoleDirective("polecat", townRoot, rig)
		if !ok {
			continue
		}
		hashes[directiveProofHash(text)] = true
	}
	if len(hashes) == 0 {
		return nil, fmt.Errorf("no polecat directive renders in %s", townRoot)
	}
	return hashes, nil
}

// directiveProofHash is the proof a directive line carries: the first 12 hex
// digits of the sha256 of the rendered directive text.
func directiveProofHash(rendered string) string {
	sum := sha256.Sum256([]byte(rendered))
	return hex.EncodeToString(sum[:])[:12]
}
