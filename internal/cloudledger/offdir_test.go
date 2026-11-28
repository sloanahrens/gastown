package cloudledger_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/cloudledger"
)

// offDir returns a fresh off directory already holding a stale marker.
func offDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "stale.off"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// entryNames returns dir's entry names, which os.ReadDir sorts.
func entryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

func TestWriteOffDir(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		apps, want []string
	}{
		{"named apps replace a stale marker", []string{"alpha", "beta"}, []string{"alpha.off", "beta.off"}},
		{"an empty list empties the directory", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := offDir(t)
			if err := cloudledger.WriteOffDir(dir, tc.apps); err != nil {
				t.Fatalf("WriteOffDir(%v): %v", tc.apps, err)
			}
			if got := entryNames(t, dir); !slices.Equal(got, tc.want) {
				t.Errorf("markers = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWriteOffDirFailures(t *testing.T) {
	t.Parallel()
	for _, app := range []string{"", ".hidden", "..", "a/b", `a\b`} {
		t.Run("bad name "+app, func(t *testing.T) {
			t.Parallel()
			dir := offDir(t)
			if err := cloudledger.WriteOffDir(dir, []string{"good", app}); err == nil {
				t.Fatalf("WriteOffDir with app name %q returned no error", app)
			}
			if got := entryNames(t, dir); !slices.Equal(got, []string{"stale.off"}) {
				t.Errorf("refused call left markers %v, want the old marker", got)
			}
		})
	}
	t.Run("dir below a regular file", func(t *testing.T) {
		t.Parallel()
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := cloudledger.WriteOffDir(filepath.Join(file, "off"), []string{"app"}); err == nil {
			t.Fatal("WriteOffDir below a regular file returned no error")
		}
	})
	t.Run("over-long marker name", func(t *testing.T) {
		t.Parallel()
		if err := cloudledger.WriteOffDir(t.TempDir(), []string{strings.Repeat("a", 300)}); err == nil {
			t.Fatal("WriteOffDir with an over-long name returned no error")
		}
	})
}
