package config

import (
	"path/filepath"
	"testing"
)

// TestRenderRoleDirectiveTownAndRig checks the rendered bytes against a town and
// a rig directive file: the header line, one source line per file in resolution
// order, the blank line, the joined directive text and the final newline.
func TestRenderRoleDirectiveTownAndRig(t *testing.T) {
	t.Parallel()
	town, rig := t.TempDir(), "myrig"
	townFile := filepath.Join(town, "directives", "_common.md")
	rigFile := filepath.Join(town, rig, ".gastown", "directives", "polecat.md")
	writeFixtureFile(t, townFile, "Town shared rule.\n")
	writeFixtureFile(t, rigFile, "Rig polecat rule.\n")

	got, ok := RenderRoleDirective("polecat", town, rig)
	if !ok {
		t.Fatal("RenderRoleDirective: ok = false, want true")
	}
	want := "# Directive: polecat\n" +
		"# Source: " + townFile + "\n" +
		"# Source: " + rigFile + "\n" +
		"\n" +
		"Town shared rule.\nRig polecat rule.\n"
	if got != want {
		t.Errorf("RenderRoleDirective = %q, want %q", got, want)
	}
}

// TestRenderRoleDirectiveNoDirective checks that a role with no directive file
// reports not found and returns an empty string.
func TestRenderRoleDirectiveNoDirective(t *testing.T) {
	t.Parallel()
	got, ok := RenderRoleDirective("polecat", t.TempDir(), "myrig")
	if ok {
		t.Errorf("RenderRoleDirective: ok = true, want false (got %q)", got)
	}
	if got != "" {
		t.Errorf("RenderRoleDirective = %q, want an empty string", got)
	}
}
