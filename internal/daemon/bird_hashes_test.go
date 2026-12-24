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
	t.Run("gastown layer digest alone", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		townFile := writeTownFile(t, town, "directives/polecat.md", "# Polecat\nTown rule.\n")
		rigFile := writeTownFile(t, town, "gastown/.gastown/directives/polecat.md", "# Polecat\nGastown rule.\n")
		got, err := currentDirectiveHashes(town)
		if err != nil {
			t.Fatalf("currentDirectiveHashes: %v", err)
		}
		// The gastown layer renders both files; the town digest alone must not count.
		townText := "# Directive: polecat\n# Source: " + townFile + "\n\n# Polecat\nTown rule.\n"
		rigText := "# Directive: polecat\n# Source: " + townFile + "\n# Source: " + rigFile +
			"\n\n# Polecat\nTown rule.\n# Polecat\nGastown rule.\n"
		want := map[string]bool{directiveProofHash(rigText): true}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("currentDirectiveHashes = %v, want %v", got, want)
		}
		if got[directiveProofHash(townText)] {
			t.Errorf("currentDirectiveHashes holds the town digest %q, want the gastown layer digest alone",
				directiveProofHash(townText))
		}
	})
	t.Run("town directive without a gastown layer", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		townFile := writeTownFile(t, town, "directives/polecat.md", "# Polecat\nTown rule.\n")
		got, err := currentDirectiveHashes(town)
		if err != nil {
			t.Fatalf("currentDirectiveHashes: %v", err)
		}
		townText := "# Directive: polecat\n# Source: " + townFile + "\n\n# Polecat\nTown rule.\n"
		want := map[string]bool{directiveProofHash(townText): true}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("currentDirectiveHashes = %v, want %v", got, want)
		}
	})
	t.Run("unreadable town directive is an error", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		// The gastown layer is readable, so only the town layer's error can fail this row.
		writeDirectoryAt(t, filepath.Join(town, "directives", "polecat.md"))
		writeTownFile(t, town, "gastown/.gastown/directives/polecat.md", "# Polecat\nGastown rule.\n")
		if got, err := currentDirectiveHashes(town); err == nil || got != nil {
			t.Errorf("currentDirectiveHashes = (%v, %v), want an error and no set", got, err)
		}
	})
	t.Run("unreadable gastown directive is an error", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		// The town layer is readable, so only the gastown layer's error can fail this row.
		writeTownFile(t, town, "directives/polecat.md", "# Polecat\nTown rule.\n")
		writeDirectoryAt(t, filepath.Join(town, "gastown", ".gastown", "directives", "polecat.md"))
		if got, err := currentDirectiveHashes(town); err == nil || got != nil {
			t.Errorf("currentDirectiveHashes = (%v, %v), want an error and no set", got, err)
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

func TestDirectiveProofHash(t *testing.T) {
	t.Parallel()
	if got := directiveProofHash("hello\n"); got != "5891b5b522d5" {
		t.Errorf("directiveProofHash(%q) = %q, want %q", "hello\n", got, "5891b5b522d5")
	}
}
