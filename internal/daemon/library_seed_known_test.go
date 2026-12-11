package daemon

import (
	"context"
	"testing"
)

// TestLibraryVersionsSeam pins the library version lister seam: a stub set on
// the seams is the one diskMaintenanceSeams returns and calls, and a nil one is
// filled with the production lister.
func TestLibraryVersionsSeam(t *testing.T) {
	t.Parallel()

	t.Run("stub is kept and called", func(t *testing.T) {
		t.Parallel()
		calls := 0
		stub := func(context.Context, string, string) ([]string, error) {
			calls++
			return []string{"v1.0.0"}, nil
		}
		d := &Daemon{diskMaint: diskMaintSeams{libraryVersions: stub}}
		got, err := d.diskMaintenanceSeams().libraryVersions(t.Context(), "https://proxy.example", "gt.local/devops")
		if err != nil {
			t.Fatalf("libraryVersions returned error %v, want none", err)
		}
		if calls != 1 || len(got) != 1 || got[0] != "v1.0.0" {
			t.Fatalf("libraryVersions returned %v after %d calls, want [v1.0.0] after 1", got, calls)
		}
	})

	t.Run("nil gets the production lister", func(t *testing.T) {
		t.Parallel()
		if (&Daemon{}).diskMaintenanceSeams().libraryVersions == nil {
			t.Fatal("diskMaintenanceSeams left libraryVersions nil, want the production lister")
		}
	})
}

// TestLibraryKnownKey pins that an unset key reads apart from a set empty one:
// the bool reports whether it was set, not its content.
func TestLibraryKnownKey(t *testing.T) {
	t.Parallel()

	d := &Daemon{}
	if key, ok := d.libraryKnownKey(); ok || key != "" {
		t.Fatalf("new daemon libraryKnownKey() = (%q, %v), want (\"\", false)", key, ok)
	}
	for _, key := range []string{"", "k"} {
		d.setLibraryKnownKey(key)
		if got, ok := d.libraryKnownKey(); !ok || got != key {
			t.Fatalf("after setLibraryKnownKey(%q) libraryKnownKey() = (%q, %v), want (%q, true)", key, got, ok, key)
		}
	}
}
