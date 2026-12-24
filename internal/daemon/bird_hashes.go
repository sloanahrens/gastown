package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"

	"github.com/steveyegge/gastown/internal/config"
)

// birdDirectiveRig is the rig whose polecat directive a bird must prove it read:
// every bird's handoff bead is a gastown bead, and a rig layer's rendered text
// holds the town text too.
const birdDirectiveRig = "gastown"

// currentDirectiveHashes returns the proof hash of the polecat directive rendered
// for rig gastown. A town with no gastown layer renders the town text. An input
// that cannot be read is an error, never an empty set, and so is a town where
// nothing renders.
func currentDirectiveHashes(townRoot string) (map[string]bool, error) {
	// RenderRoleDirective drops an unreadable file, so the read comes first and
	// its error is returned; only a file that does not exist is absent.
	if _, _, err := config.ReadRoleDirectiveFrom("polecat", townRoot, birdDirectiveRig, os.ReadFile); err != nil {
		return nil, fmt.Errorf("reading polecat directive for rig %q: %w", birdDirectiveRig, err)
	}
	text, ok := config.RenderRoleDirective("polecat", townRoot, birdDirectiveRig)
	if !ok {
		return nil, fmt.Errorf("no polecat directive renders in %s", townRoot)
	}
	return map[string]bool{directiveProofHash(text): true}, nil
}

// directiveProofHash is the proof a directive line carries: the first 12 hex
// digits of the sha256 of the rendered directive text.
func directiveProofHash(rendered string) string {
	sum := sha256.Sum256([]byte(rendered))
	return hex.EncodeToString(sum[:])[:12]
}
