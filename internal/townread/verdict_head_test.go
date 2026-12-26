package townread

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/land"
)

const fullHead = "ab12cd34ef56ab12cd34ef56ab12cd34ef56ab12"

// TestReadVerdictHeadAndPath: a stored verdict reads by full head and 12-char prefix; other values name paths as given.
func TestReadVerdictHeadAndPath(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := land.TownVerdicts(town, "gastown").Write(land.VerdictRecord{Bead: "gt-abc", Head: fullHead}, nil); err != nil {
		t.Fatalf("Write: %v", err)
	}
	for _, h := range []string{fullHead, fullHead[:12]} {
		var out bytes.Buffer
		if err := Read(&out, town, "verdict", []string{"gastown", "gt-abc", h}, 200, nil); err != nil || !strings.Contains(out.String(), `"head":"`+fullHead+`"`) {
			t.Fatalf("Read(%q) = %q, %v; want the stored verdict", h, out.String(), err)
		}
	}
	for _, tt := range []struct {
		name, rel string
		args      []string
	}{
		{"verdict", ".runtime/landings/verdicts/gastown/gt-abc/" + strings.Repeat("A", 40) + ".json", []string{"gastown", "gt-abc", strings.Repeat("A", 40)}},
		{"verdict", ".runtime/landings/verdicts/gastown/gt-abc/" + strings.Repeat("a", 39) + ".json", []string{"gastown", "gt-abc", strings.Repeat("a", 39)}},
		{"gate-log", ".runtime/gate-logs/gastown/" + strings.Repeat("a", 40) + ".log", []string{"gastown", strings.Repeat("a", 40)}},
	} {
		t.Run(tt.rel, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, filepath.Join(root, filepath.FromSlash(tt.rel)))
			if got, err := Path(root, tt.name, tt.args); err != nil || got != filepath.Join(root, filepath.FromSlash(tt.rel)) {
				t.Fatalf("Path(%q, %v) = %q, %v, want %q", tt.name, tt.args, got, err, tt.rel)
			}
		})
	}
}
