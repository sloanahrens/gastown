package daemon

import (
	"context"
	"testing"
)

// TestLibraryVersionsSeam pins the library version lister seam: a stub set on the
// seams is the one diskMaintenanceSeams returns and calls, and a nil one is filled
// with the production lister.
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
		if calls != 1 {
			t.Fatalf("the stub was called %d times, want 1", calls)
		}
		if len(got) != 1 || got[0] != "v1.0.0" {
			t.Fatalf("libraryVersions returned %v, want [v1.0.0]", got)
		}
	})

	t.Run("nil gets the production lister", func(t *testing.T) {
		t.Parallel()
		d := &Daemon{}
		if d.diskMaintenanceSeams().libraryVersions == nil {
			t.Fatal("diskMaintenanceSeams left libraryVersions nil, want the production lister")
		}
	})
}
