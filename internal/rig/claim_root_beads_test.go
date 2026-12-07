package rig

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/doltserver"
)

// claimMust fails t when err is not nil.
func claimMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// claimWrite writes content to path, creating its parent directories.
func claimWrite(t *testing.T, path, content string) {
	t.Helper()
	claimMust(t, os.MkdirAll(filepath.Dir(path), 0755))
	claimMust(t, os.WriteFile(path, []byte(content), 0644))
}

// claimRig makes town/gastown with a legacy mayor/rig/.beads and the beads
// files (name to content) under <rig>/.beads.
func claimRig(t *testing.T, beads map[string]string) (townRoot, rigPath string) {
	t.Helper()
	townRoot = t.TempDir()
	rigPath = filepath.Join(townRoot, "gastown")
	claimWrite(t, filepath.Join(rigPath, "mayor", "rig", ".beads", "config.yaml"), "prefix: legacy\n")
	for name, content := range beads {
		claimWrite(t, filepath.Join(rigPath, ".beads", name), content)
	}
	return townRoot, rigPath
}

// claimTree lists every file under dir with its content.
func claimTree(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		b.WriteString(path + "=" + string(data) + "\n")
		return err
	})
	claimMust(t, err)
	return b.String()
}

// TestClaimRootBeadsRoutesRigBeads: afterwards <rig>/.beads answers RigBeadsPath
// and holds metadata.json (a present one kept byte for byte), no <rig>/.beads is
// made without one, and mayor/rig is unchanged.
func TestClaimRootBeadsRoutesRigBeads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		beads    map[string]string
		wantMeta string // text metadata.json must hold; "" when no <rig>/.beads is expected
	}{
		{"config.yaml only", map[string]string{"config.yaml": "prefix: gt\n"}, `"dolt_database": "gastown"`},
		{"existing metadata.json", map[string]string{"config.yaml": "prefix: gt\n", "metadata.json": `{"dolt_database":"other"}`}, `{"dolt_database":"other"}`},
		{"no <rig>/.beads", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot, rigPath := claimRig(t, tc.beads)
			before := claimTree(t, filepath.Join(rigPath, "mayor", "rig"))

			if err := claimRootBeads(doltserver.EnsureMetadataForBeadsDir, townRoot, rigPath, "gastown"); err != nil {
				t.Fatalf("claimRootBeads = %v, want nil", err)
			}
			if after := claimTree(t, filepath.Join(rigPath, "mayor", "rig")); after != before {
				t.Errorf("mayor/rig changed:\nbefore %s\nafter  %s", before, after)
			}
			if tc.wantMeta == "" {
				if _, err := os.Stat(filepath.Join(rigPath, ".beads")); !os.IsNotExist(err) {
					t.Errorf("Stat(<rig>/.beads) = %v, want not exist", err)
				}
				return
			}
			if got, want := constants.RigBeadsPath(rigPath), filepath.Join(rigPath, ".beads"); got != want {
				t.Errorf("RigBeadsPath = %q, want %q", got, want)
			}
			if got := claimTree(t, filepath.Join(rigPath, ".beads")); !strings.Contains(got, tc.wantMeta) {
				t.Errorf("<rig>/.beads = %s, want it to hold %s", got, tc.wantMeta)
			}
		})
	}
}

// TestClaimRootBeadsRefusesWithPath: each refusal is an error whose text starts
// with the verb and the exact path it could not use, and the writer runs only
// for the failed write.
func TestClaimRootBeadsRefusesWithPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, wantVerb, wantRel string
		setup                   func(t *testing.T, rigPath string)
		writeErr                error
		wantWrites              int
	}{
		{"metadata write fails", "writing", ".beads/metadata.json", func(t *testing.T, p string) { claimWrite(t, filepath.Join(p, ".beads", "config.yaml"), "prefix: gt\n") }, errors.New("disk full"), 1},
		{"beads path is a file", "checking", ".beads/metadata.json", func(t *testing.T, p string) { claimWrite(t, filepath.Join(p, ".beads"), "x\n") }, nil, 0},
		{"metadata.json is a symlink loop", "checking", ".beads/metadata.json", func(t *testing.T, p string) {
			claimWrite(t, filepath.Join(p, ".beads", "config.yaml"), "prefix: gt\n")
			claimMust(t, os.Symlink("metadata.json", filepath.Join(p, ".beads", "metadata.json")))
		}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot, rigPath := claimRig(t, nil)
			tc.setup(t, rigPath)
			var writes int
			write := func(string, string, string, ...string) error {
				writes++
				return tc.writeErr
			}

			err := claimRootBeads(write, townRoot, rigPath, "gastown")
			if want := tc.wantVerb + " " + filepath.Join(rigPath, tc.wantRel) + ":"; err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("claimRootBeads = %v, want an error starting %q", err, want)
			}
			if writes != tc.wantWrites {
				t.Errorf("writer called %d times, want %d", writes, tc.wantWrites)
			}
		})
	}
}

// TestClaimRootBeadsRefusesUnreadablePath: a path the OS cannot stat (a NUL byte)
// is an error naming the beads directory, and nothing is written.
func TestClaimRootBeadsRefusesUnreadablePath(t *testing.T) {
	t.Parallel()
	rigPath := filepath.Join(t.TempDir(), "gas\x00town")
	write := func(string, string, string, ...string) error { t.Error("writer called"); return nil }

	err := claimRootBeads(write, filepath.Dir(rigPath), rigPath, "gastown")
	if want := filepath.Join(rigPath, ".beads"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("claimRootBeads = %v, want an error naming %q", err, want)
	}
}

// TestClaimRootBeadsNamesRegistryDatabase: the writer is the production one and
// no database is passed, so a rig registered with dolt_database gets that name
// in metadata.json, not the rig name (gt-y3pgh.11).
func TestClaimRootBeadsNamesRegistryDatabase(t *testing.T) {
	t.Parallel()
	townRoot, rigPath := claimRig(t, map[string]string{"config.yaml": "prefix: gt\n"})
	claimWrite(t, filepath.Join(townRoot, "mayor", "town.json"), `{"type":"town","version":2,"name":"t"}`)
	claimWrite(t, filepath.Join(townRoot, "mayor", "rigs.json"), `{"rigs":{"gastown":{"dolt_database":"gt_registry"}}}`)

	claimMust(t, claimRootBeads(doltserver.EnsureMetadataForBeadsDir, townRoot, rigPath, "gastown"))

	if got := claimTree(t, filepath.Join(rigPath, ".beads")); !strings.Contains(got, `"dolt_database": "gt_registry"`) {
		t.Errorf("<rig>/.beads = %s, want metadata.json naming the registry database gt_registry", got)
	}
}
