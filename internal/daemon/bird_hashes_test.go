package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

func TestCurrentDirectiveHashes(t *testing.T) {
	t.Parallel()
	renderedHash := func(t *testing.T, town, rig string) string {
		t.Helper()
		text, ok := config.RenderRoleDirective("polecat", town, rig)
		if !ok {
			t.Fatalf("RenderRoleDirective(polecat, %q) rendered nothing", rig)
		}
		sum := sha256.Sum256([]byte(text))
		return hex.EncodeToString(sum[:])[:12]
	}
	t.Run("town directive and one rig layer", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		writeTownFile(t, town, "directives/polecat.md", "# Polecat\nTown rule.\n")
		writeTownFile(t, town, "alpha/.gastown/directives/polecat.md", "# Polecat\nAlpha rule.\n")
		writeTownFile(t, town, "mayor/rigs.json", `{"version":1,"rigs":{"alpha":{}}}`)
		got, err := currentDirectiveHashes(town)
		if err != nil {
			t.Fatalf("currentDirectiveHashes: %v", err)
		}
		want := map[string]bool{renderedHash(t, town, ""): true, renderedHash(t, town, "alpha"): true}
		if !reflect.DeepEqual(got, want) || len(got) != 2 {
			t.Errorf("currentDirectiveHashes = %v, want %v", got, want)
		}
	})
	t.Run("broken rigs registry is an error", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		writeTownFile(t, town, "directives/polecat.md", "# Polecat\nTown rule.\n")
		writeTownFile(t, town, "mayor/rigs.json", "{not json")
		if got, err := currentDirectiveHashes(town); err == nil || got != nil {
			t.Errorf("currentDirectiveHashes = (%v, nil), want an error", got)
		}
	})
	t.Run("town with no polecat directive is an error", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		if got, err := currentDirectiveHashes(town); err == nil || got != nil {
			t.Errorf("currentDirectiveHashes = (%v, nil), want an error", got)
		}
	})
}
