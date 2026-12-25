package cmd

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoneSeatGitAtTop(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cwd := filepath.Join(root, "internal", "cmd")
	seen := ""
	g := seatGitAtTop(cwd, func(got string) (string, error) { seen = got; return root, nil }, &strings.Builder{})
	if g.WorkDir() != root || seen != cwd {
		t.Fatalf("WorkDir() = %q after topLevel(%q), want %q for %q", g.WorkDir(), seen, root, cwd)
	}
	for _, tt := range []struct {
		name    string
		top     func(string) (string, error)
		wantErr string
	}{
		{"error", func(string) (string, error) { return "", errors.New("not a git repository") }, "not a git repository"},
		{"empty", func(string) (string, error) { return "", nil }, "empty"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var warn strings.Builder
			g := seatGitAtTop(cwd, tt.top, &warn)
			line := warn.String()
			if g.WorkDir() != cwd || !strings.Contains(line, tt.wantErr) || !strings.Contains(line, "keeping the git handle at "+cwd) || strings.Count(line, "\n") != 1 {
				t.Fatalf("WorkDir() = %q, warning = %q; want cwd %q and one line naming %q and the handle staying there", g.WorkDir(), line, cwd, tt.wantErr)
			}
		})
	}
}
