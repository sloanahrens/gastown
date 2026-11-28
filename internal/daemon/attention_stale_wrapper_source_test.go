package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/manifestdata"
)

// TestStaleWrapperSource pins where the pod's stale-wrapper collector reads
// from: the revision file under the town root, the gastown bare repository and
// this build's commit. A host daemon builds none (gt-xz1bwr).
func TestStaleWrapperSource(t *testing.T) {
	t.Parallel()
	const own = "fedcba9876543210fedcba9876543210fedcba98"
	const rev = "0123456789abcdef0123456789abcdef01234567"

	t.Run("a pod builds the collector from the town's records", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		path := filepath.Join(town, manifestdata.WrapperRevisionFile)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("creating the revision file's directory: %v", err)
		}
		if err := os.WriteFile(path, []byte(rev+"\n"), 0o600); err != nil {
			t.Fatalf("writing the revision file: %v", err)
		}
		d := &Daemon{
			config:        &Config{TownRoot: town},
			containerMode: true,
			buildCommitFn: func() string { return own },
		}
		c := d.staleWrapperSource()
		if c == nil {
			t.Fatal("a pod daemon built no stale-wrapper collector")
		}
		text, err := c.read(context.Background())
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if string(text) != rev+"\n" {
			t.Errorf("read = %q, want the revision file's text %q", text, rev+"\n")
		}
		g, ok := c.history.(*git.Git)
		if !ok {
			t.Fatalf("history = %T, want a *git.Git on the gastown bare repository", c.history)
		}
		wantRepo := constants.RigBareRepoPath(filepath.Join(town, "gastown"))
		if got := g.WorkDir(); got != wantRepo {
			t.Errorf("history directory = %q, want the gastown bare repository %q", got, wantRepo)
		}
		if c.own != own {
			t.Errorf("own = %q, want the daemon build commit %q", c.own, own)
		}
	})

	t.Run("a host daemon builds none", func(t *testing.T) {
		t.Parallel()
		d := &Daemon{config: &Config{TownRoot: t.TempDir()}}
		if c := d.staleWrapperSource(); c != nil {
			t.Fatalf("a host daemon built %+v, want no collector", c)
		}
	})
}
