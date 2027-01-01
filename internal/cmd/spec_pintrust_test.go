package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/specdispatch"
)

// pinTrustConfig lists gastown for the pin copy with two trust paths.
const pinTrustConfig = `{"type":"daemon-patrol-config","version":1,"patrols":{"landing_worker":{"pin_copy":{"rigs":["gastown"],"trust_paths":["cmd/gt-host","cmd/gt-host/build.go"]}}}}`

// pinTrustTown is a temp town with gastown and devops rigs and routes for both.
func pinTrustTown(t *testing.T, config string) (string, treeOpener) {
	t.Helper()
	townRoot := t.TempDir()
	for _, dir := range []string{".beads", "mayor", "gastown/.repo.git", "devops/.repo.git"} {
		if err := os.MkdirAll(filepath.Join(townRoot, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	routes := `{"prefix":"gt-","path":"gastown/mayor/rig"}` + "\n" + `{"prefix":"dv-","path":"devops/mayor/rig"}` + "\n"
	if err := os.WriteFile(filepath.Join(townRoot, ".beads", "routes.jsonl"), []byte(routes), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "daemon.json"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	return townRoot, func(string) treeReader { return fakeTree{"origin/main": {"cmd/gt-host/build.go"}} }
}

// TestSpecPinTrustTreeCarriesListedRigPaths checks the tree gt spec lint builds:
// a listed rig carries its trust paths, and an unlisted rig none.
func TestSpecPinTrustTreeCarriesListedRigPaths(t *testing.T) {
	t.Parallel()
	townRoot, open := pinTrustTown(t, pinTrustConfig)
	target := specLintTarget(townRoot, "gt-bead", open)
	if want := []string{"cmd/gt-host", "cmd/gt-host/build.go"}; target.Err != "" || target.PinTrustErr != "" || !slices.Equal(target.PinTrustPaths, want) {
		t.Errorf("listed rig tree = %+v, want trust paths %q and no error", target, want)
	}
	if unlisted := specLintTarget(townRoot, "dv-bead", open); unlisted.Err != "" || unlisted.PinTrustErr != "" || len(unlisted.PinTrustPaths) != 0 {
		t.Errorf("unlisted rig tree = %+v, want no trust paths and no error", unlisted)
	}
	if err := os.Remove(filepath.Join(townRoot, "mayor", "daemon.json")); err != nil {
		t.Fatal(err)
	}
	if absent := specLintTarget(townRoot, "gt-bead", open); absent.PinTrustErr != "" || len(absent.PinTrustPaths) != 0 {
		t.Errorf("absent config tree = %+v, want no trust paths and no error", absent)
	}
}

// TestSpecPinTrustUnreadableConfigWarns checks that a config the check cannot
// read warns the check did not run, and never refuses.
func TestSpecPinTrustUnreadableConfigWarns(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, config string }{
		{"broken JSON", "{"},
		{"unclean trust path", `{"type":"daemon-patrol-config","version":1,"patrols":{"landing_worker":{"pin_copy":{"rigs":["gastown"],"trust_paths":["cmd/gt-host/*"]}}}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot, open := pinTrustTown(t, tc.config)
			s := cleanSpec("gt-bead", 2, "2026-09-29T12:00:00Z")
			s.Description = strings.Replace(specTestDescription, "Go.", "Change cmd/gt-host/build.go.", 1)
			s.Target = specLintTarget(townRoot, "gt-bead", open)
			if s.Target.PinTrustErr == "" {
				t.Fatal("PinTrustErr = empty, want the unreadable config named")
			}
			v := specdispatch.Lint(s, specdispatch.LoadTemplate(""))
			if v.Route == specdispatch.RouteRefuse {
				t.Fatalf("lint refused: %q", v.Refusals)
			}
			if got := strings.Join(v.Warnings, "\n"); !strings.Contains(got, "the pin-trust check did not run") {
				t.Errorf("Warnings = %q, want the check named as did not run", v.Warnings)
			}
		})
	}
}
