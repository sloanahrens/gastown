package cmd

import (
	"os"
	"path/filepath"
	"testing"
)

// agentTrackingTown lays out a town whose refinery rig worktree redirects
// its .beads to the rig's mayor clone, and returns the town root, the town
// beads, the rig worktree and the rig beads it redirects to.
func agentTrackingTown(t *testing.T) (townRoot, townBeads, rigWorkDir, rigBeads string) {
	t.Helper()
	townRoot = filepath.Join(t.TempDir(), "gt")
	townBeads = filepath.Join(townRoot, ".beads")
	rigWorkDir = filepath.Join(townRoot, "gastown", "refinery", "rig")
	rigRedirect := filepath.Join(rigWorkDir, ".beads")
	rigBeads = filepath.Join(townRoot, "gastown", "mayor", "rig", ".beads")
	for _, dir := range []string{townBeads, rigRedirect, rigBeads} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(filepath.Join(rigRedirect, "redirect"), []byte("../../mayor/rig/.beads"), 0o644); err != nil {
		t.Fatalf("write rig redirect: %v", err)
	}
	return townRoot, townBeads, rigWorkDir, rigBeads
}

func TestResolveAgentTrackingBeadsDirPrefersCwdRigRedirectOverBeadsDir(t *testing.T) {
	t.Parallel()
	townRoot, townBeads, rigWorkDir, rigBeads := agentTrackingTown(t)

	gotWorkDir, err := findBeadsWorkDirFrom(rigWorkDir)
	if err != nil || gotWorkDir != rigWorkDir {
		t.Fatalf("findBeadsWorkDirFrom() = %q, %v; want %q", gotWorkDir, err, rigWorkDir)
	}

	gotBeadsDir, err := resolveAgentTrackingBeadsDirFrom(rigWorkDir, townBeads)
	if err != nil || gotBeadsDir != rigBeads {
		t.Fatalf("resolveAgentTrackingBeadsDirFrom() = %q, %v; want %q", gotBeadsDir, err, rigBeads)
	}

	// The project-work resolver keeps the inherited BEADS_DIR first.
	gotLocalWorkDir, err := localBeadsWorkDir(rigWorkDir, townBeads)
	if err != nil || gotLocalWorkDir != townRoot {
		t.Fatalf("localBeadsWorkDir() = %q, %v; want env parent %q", gotLocalWorkDir, err, townRoot)
	}
}

// TestResolveAgentTrackingBeadsDirFallsBackToBeadsDir: with no .beads above
// the cwd, the inherited BEADS_DIR is the database.
func TestResolveAgentTrackingBeadsDirFallsBackToBeadsDir(t *testing.T) {
	t.Parallel()
	_, townBeads, _, _ := agentTrackingTown(t)
	got, err := resolveAgentTrackingBeadsDirFrom(t.TempDir(), townBeads)
	if err != nil || got != townBeads {
		t.Fatalf("resolveAgentTrackingBeadsDirFrom() = %q, %v; want %q", got, err, townBeads)
	}
}
