package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/taskfile"
)

// TestFileModeSeatCwd: the guard is true only under a files seat's root, false
// for no root or a failed lookup, so a host session keeps the dolt path (gt-wdv37g).
func TestFileModeSeatCwd(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		dir    string
		marker string
		// unreadable makes the marker a directory, which FindSeatRoot errors on.
		unreadable bool
		want       bool
	}{
		{"a directory under a files seat", filepath.Join("gt", "work"), taskfile.ModeFiles, false, true},
		{"a directory with no seat root", filepath.Join("plain", "dir"), "", false, false},
		{"a marker that cannot be read", filepath.Join("gt", "work"), "", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			taskDir := filepath.Join(root, taskfile.SeatTaskDir)
			if err := os.MkdirAll(taskDir, 0o755); err != nil {
				t.Fatal(err)
			}
			markerPath := filepath.Join(taskDir, taskfile.ModeFile)
			switch {
			case tc.unreadable:
				if err := os.Mkdir(markerPath, 0o755); err != nil {
					t.Fatal(err)
				}
			case tc.marker != "":
				writeDoneSeatFile(t, markerPath, tc.marker)
			}
			if got := fileModeSeatCwd(filepath.Join(root, tc.dir)); got != tc.want {
				t.Errorf("fileModeSeatCwd(%q) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}
