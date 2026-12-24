package daemon

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// writeDirectoryAt makes path a directory: it exists, and it cannot be read as a
// directive file.
func writeDirectoryAt(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", path, err)
	}
}

func TestCurrentDirectiveHashes(t *testing.T) {
	t.Parallel()
	t.Run("town directive and one rig layer", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		townFile := writeTownFile(t, town, "directives/polecat.md", "# Polecat\nTown rule.\n")
		rigFile := writeTownFile(t, town, "alpha/.gastown/directives/polecat.md", "# Polecat\nAlpha rule.\n")
		writeTownFile(t, town, "mayor/rigs.json", `{"version":1,"rigs":{"alpha":{}}}`)
		got, err := currentDirectiveHashes(town)
		if err != nil {
			t.Fatalf("currentDirectiveHashes: %v", err)
		}
		// The town layer renders its own file; the alpha layer lists both files.
		townText := "# Directive: polecat\n# Source: " + townFile + "\n\n# Polecat\nTown rule.\n"
		alphaText := "# Directive: polecat\n# Source: " + townFile + "\n# Source: " + rigFile +
			"\n\n# Polecat\nTown rule.\n# Polecat\nAlpha rule.\n"
		want := map[string]bool{directiveProofHash(townText): true, directiveProofHash(alphaText): true}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("currentDirectiveHashes = %v, want %v", got, want)
		}
	})
	t.Run("unreadable town directive is an error", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		// The rig layer is readable, so only the town layer's error can fail this row.
		writeDirectoryAt(t, filepath.Join(town, "directives", "polecat.md"))
		writeTownFile(t, town, "alpha/.gastown/directives/polecat.md", "# Polecat\nAlpha rule.\n")
		writeTownFile(t, town, "mayor/rigs.json", `{"version":1,"rigs":{"alpha":{}}}`)
		if got, err := currentDirectiveHashes(town); err == nil || got != nil {
			t.Errorf("currentDirectiveHashes = (%v, %v), want an error and no set", got, err)
		}
	})
	t.Run("unreadable rig directive is an error", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		// The town layer is readable, so only the rig layer's error can fail this row.
		writeTownFile(t, town, "directives/polecat.md", "# Polecat\nTown rule.\n")
		writeDirectoryAt(t, filepath.Join(town, "alpha", ".gastown", "directives", "polecat.md"))
		writeTownFile(t, town, "mayor/rigs.json", `{"version":1,"rigs":{"alpha":{}}}`)
		if got, err := currentDirectiveHashes(town); err == nil || got != nil {
			t.Errorf("currentDirectiveHashes = (%v, %v), want an error and no set", got, err)
		}
	})
	t.Run("missing rigs registry is an error", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		writeTownFile(t, town, "directives/polecat.md", "# Polecat\nTown rule.\n")
		if got, err := currentDirectiveHashes(town); err == nil || got != nil {
			t.Errorf("currentDirectiveHashes = (%v, %v), want an error and no set", got, err)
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
		// The registry is present, so only the missing directive can fail this row.
		writeTownFile(t, town, "mayor/rigs.json", `{"version":1,"rigs":{"alpha":{}}}`)
		if got, err := currentDirectiveHashes(town); err == nil || got != nil {
			t.Errorf("currentDirectiveHashes = (%v, nil), want an error", got)
		}
	})
}

func TestDirectiveProofHash(t *testing.T) {
	t.Parallel()
	if got := directiveProofHash("hello\n"); got != "5891b5b522d5" {
		t.Errorf("directiveProofHash(%q) = %q, want %q", "hello\n", got, "5891b5b522d5")
	}
}
