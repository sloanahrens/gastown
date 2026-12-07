package rig

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/doltserver"
)

// metadataWriter is doltserver.EnsureMetadataForBeadsDir; a parameter so tests fake it.
type metadataWriter func(townRoot, beadsDir, rigName string, doltDatabase ...string) error

// metadataWriterFor is the manager's metadata writer: the test seam, else the real one.
func (m *Manager) metadataWriterFor() metadataWriter {
	if m.writeMeta != nil {
		return m.writeMeta
	}
	return doltserver.EnsureMetadataForBeadsDir
}

// claimRootBeads writes <rig>/.beads/metadata.json, naming the rig, when a tracked
// source repo left <rig>/.beads without one (gt-tcxp3f). Otherwise RigBeadsPath
// answers mayor/rig/.beads and InitRig writes into the mayor clone.
func claimRootBeads(write metadataWriter, townRoot, rigPath, rigName string) error {
	beadsDir := constants.RigBeadsWritePath(rigPath)
	_, err := os.Stat(beadsDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking %s: %w", beadsDir, err)
	}
	metadataPath := filepath.Join(beadsDir, "metadata.json")
	_, err = os.Stat(metadataPath)
	if err == nil {
		return nil
	}
	if !os.IsNotExist(err) {
		return fmt.Errorf("checking %s: %w", metadataPath, err)
	}
	// No database is passed: the writer names the registry's dolt_database when
	// the rig has one, else rigName (gt-y3pgh.11).
	if err := write(townRoot, beadsDir, rigName); err != nil {
		return fmt.Errorf("writing %s: %w", metadataPath, err)
	}
	return nil
}
