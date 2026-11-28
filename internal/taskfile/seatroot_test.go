package taskfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FindSeatRoot names the file-mode seat holding dir, passes over another
// mode's marker, and refuses rather than answering "" when it cannot tell.
func TestFindSeatRootFindsTheFilesSeat(t *testing.T) {
	t.Parallel()
	// outer and inner are MODE bodies at the temp dir and its gt directory; dir
	// is searched from and want is the root relative to it ("." for the temp
	// dir, "" for none).
	cases := []struct {
		name, outer, inner, dir, want, wantErr string
		// unreadable makes the temp dir's MODE a directory, which cannot be read.
		unreadable bool
	}{
		{"the sandbox town root itself", ModeFiles, "", "gt", ".", "", false},
		{"the nearest of two files seats", ModeFiles, ModeFiles, "gt/gt/work", "gt", "", false},
		{"a closer marker naming another mode", ModeFiles, "dolt", "gt/work", ".", "", false},
		// The walk reaches the filesystem root: this row assumes no seat marker above the temp dir.
		{"no seat in any ancestor", "", "", "plain/dir", "", "", false},
		{"a marker that cannot be read", "", "", "gt/gastown", "", "cannot be read", true},
		{"a files marker whose town does not hold dir", ModeFiles, "", "elsewhere", "", "sandbox town root", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for base, body := range map[string]string{"": tc.outer, SeatTownDir: tc.inner} {
				if body == "" {
					continue
				}
				writeSeatMode(t, filepath.Join(root, base), body)
			}
			if tc.unreadable {
				if err := os.MkdirAll(filepath.Join(root, SeatTaskDir, ModeFile), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			got, err := FindSeatRoot(filepath.Join(root, tc.dir))
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("FindSeatRoot(%q) = %q, nil; want an error", tc.name, got)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("FindSeatRoot(%q) error = %q, want it to carry %q", tc.name, err, tc.wantErr)
				}
				return
			}
			want := filepath.Join(root, tc.want)
			if tc.want == "" {
				want = ""
			}
			if err != nil || got != want {
				t.Errorf("FindSeatRoot(%q) = %q, %v; want %q, nil", tc.name, got, err, want)
			}
		})
	}
}

func writeSeatMode(t *testing.T, root, body string) {
	t.Helper()
	dir := filepath.Join(root, SeatTaskDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ModeFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
