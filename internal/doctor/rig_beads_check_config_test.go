package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/rig"
)

// TestRigBeadsCheckFix_UnparseableRigConfigReports pins gt-8xk9k for the
// doctor fix path: a rig config.json that no longer decodes is reported once,
// and the git URL it feeds the identity bead stays empty — the fallback this
// call site always had. The structured finding remains RigConfigSyncCheck's;
// this is the generic once-per-rig warning.
func TestRigBeadsCheckFix_UnparseableRigConfigReports(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0o755); err != nil {
		t.Fatalf("mkdir .beads: %v", err)
	}
	if err := os.WriteFile(filepath.Join(beadsDir, "routes.jsonl"), []byte(`{"prefix":"tr-","path":"testrig/mayor/rig"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write routes.jsonl: %v", err)
	}

	rigPath := filepath.Join(townRoot, "testrig")
	if err := os.MkdirAll(rigPath, 0o755); err != nil {
		t.Fatalf("mkdir rig: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rigPath, "config.json"), []byte(`{"type":"rig","version":1,"name":"testrig","git_urll":"https://example.invalid/x.git"}`), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}

	town := newDoctorTown()
	if err := NewRigBeadsCheck().Fix(town.ctx(townRoot, "")); err != nil {
		t.Fatalf("RigBeadsCheck.Fix: %v", err)
	}
	if !rig.RigConfigWarned(rigPath) {
		t.Errorf("RigBeadsCheck.Fix did not report the unparseable config.json")
	}

	// The identity bead was still created, with no repo line: the empty git
	// URL fallback is unchanged.
	beadsPath := filepath.Join(townRoot, "testrig", "mayor", "rig")
	issue, err := town.db(beadsPath).Show("tr-rig-testrig")
	if err != nil {
		t.Fatalf("show created rig bead: %v", err)
	}
	if strings.Contains(issue.Description, "repo:") {
		t.Errorf("rig bead repo = %q; want the empty fallback", issue.Description)
	}
}

// rigBeadsRegistryTown is a town whose routes name gastown and claude-beads
// while the registry lists only gastown: claude-beads is no rig.
func rigBeadsRegistryTown(t *testing.T, gastownBead bool) (string, *doctorTown) {
	t.Helper()
	townRoot := t.TempDir()
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0o755); err != nil {
		t.Fatalf("mkdir .beads: %v", err)
	}
	routes := `{"prefix":"gt-","path":"gastown/mayor/rig"}` + "\n" +
		`{"prefix":"claude-","path":"claude-beads"}` + "\n"
	if err := os.WriteFile(filepath.Join(beadsDir, "routes.jsonl"), []byte(routes), 0o644); err != nil {
		t.Fatalf("write routes.jsonl: %v", err)
	}
	setupRigsJSON(t, townRoot, []string{"gastown"})
	town := newDoctorTown()
	if gastownBead {
		town.db(filepath.Join(townRoot, "gastown", "mayor", "rig")).Seed(beads.Issue{ID: "gt-rig-gastown", Status: "open"})
	}
	return townRoot, town
}

// TestRigBeadsRegistryIgnoresNonRigRoute: the unregistered claude- route is not checked.
func TestRigBeadsRegistryIgnoresNonRigRoute(t *testing.T) {
	t.Parallel()
	townRoot, town := rigBeadsRegistryTown(t, true)
	res := NewRigBeadsCheck().Run(town.ctx(townRoot, ""))
	if res.Status != StatusOK {
		t.Fatalf("Run status = %v (%s), want OK", res.Status, res.Message)
	}
	if len(res.Details) != 0 {
		t.Errorf("Run details = %v, want none", res.Details)
	}
}

// TestRigBeadsRegistryReportsRegisteredRig: only the registered rig's bead is reported.
func TestRigBeadsRegistryReportsRegisteredRig(t *testing.T) {
	t.Parallel()
	townRoot, town := rigBeadsRegistryTown(t, false)
	res := NewRigBeadsCheck().Run(town.ctx(townRoot, ""))
	if res.Status != StatusError {
		t.Fatalf("Run status = %v (%s), want Error", res.Status, res.Message)
	}
	if len(res.Details) != 1 || res.Details[0] != "gt-rig-gastown" {
		t.Errorf("Run details = %v, want [gt-rig-gastown]", res.Details)
	}
}

// TestRigBeadsRegistryFixSkipsNonRigRoute: Fix creates no bead in claude-beads.
func TestRigBeadsRegistryFixSkipsNonRigRoute(t *testing.T) {
	t.Parallel()
	townRoot, town := rigBeadsRegistryTown(t, true)
	if err := NewRigBeadsCheck().Fix(town.ctx(townRoot, "")); err != nil {
		t.Fatalf("RigBeadsCheck.Fix: %v", err)
	}
	if _, err := town.db(filepath.Join(townRoot, "claude-beads")).Show("claude-rig-claude-beads"); err == nil {
		t.Errorf("Fix created claude-rig-claude-beads in claude-beads; want no bead there")
	}
}
