package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeDevopsPlugin writes a plugin the sync reads: a directory holding
// plugin.md with the given content.
func writeDevopsPlugin(t *testing.T, pluginsRoot, name, content string) {
	t.Helper()
	dir := filepath.Join(pluginsRoot, name)
	writeEntrypointFile(t, filepath.Join(dir, "plugin.md"),
		[]byte("+++\nname = \""+name+"\"\n+++\n"+content+"\n"), 0o644)
}

// The image's copy replaces the town's stale hand-made copy, which Force
// overrides, and a plugin only the town carries is left because the sync runs
// without Clean.
func TestInstallDevopsPluginsReplacesStaleAndKeepsTownOnly(t *testing.T) {
	t.Parallel()
	sourceDir := t.TempDir()
	townRoot := t.TempDir()
	writeDevopsPlugin(t, sourceDir, "stale", "from the image")
	writeDevopsPlugin(t, filepath.Join(townRoot, "devops", "plugins"), "stale", "old hand-made copy")
	writeDevopsPlugin(t, filepath.Join(townRoot, "devops", "plugins"), "town-only", "the town's own")

	result, err := installDevopsPlugins(sourceDir, townRoot)
	if err != nil {
		t.Fatalf("installDevopsPlugins: %v", err)
	}

	stale, err := os.ReadFile(filepath.Join(townRoot, "devops", "plugins", "stale", "plugin.md"))
	if err != nil {
		t.Fatalf("read the town's stale plugin: %v", err)
	}
	wantStale := "+++\nname = \"stale\"\n+++\nfrom the image\n"
	if string(stale) != wantStale {
		t.Errorf("town stale plugin = %q, want the image's copy %q", stale, wantStale)
	}
	townOnly, err := os.ReadFile(filepath.Join(townRoot, "devops", "plugins", "town-only", "plugin.md"))
	if err != nil {
		t.Fatalf("read the town-only plugin: %v", err)
	}
	if !strings.Contains(string(townOnly), "the town's own") {
		t.Errorf("town-only plugin = %q, want it left untouched", townOnly)
	}
	if result == nil {
		t.Fatal("result = nil, want what the sync copied")
	}
	if len(result.Copied) != 1 || result.Copied[0] != "stale" {
		t.Errorf("Copied = %v, want [stale]", result.Copied)
	}
	if len(result.Removed) != 0 {
		t.Errorf("Removed = %v, want none: the town-only plugin is left", result.Removed)
	}
}

func TestInstallDevopsPluginsSourceAbsentOrError(t *testing.T) {
	t.Parallel()
	t.Run("absent source does nothing", func(t *testing.T) {
		t.Parallel()
		townRoot := t.TempDir()
		sourceDir := filepath.Join(t.TempDir(), "absent")

		result, err := installDevopsPlugins(sourceDir, townRoot)
		if err != nil {
			t.Fatalf("installDevopsPlugins with an absent source: %v, want nil", err)
		}
		if result == nil || len(result.Copied) != 0 {
			t.Errorf("result = %+v, want an empty sync result", result)
		}
		if _, err := os.Stat(filepath.Join(townRoot, "devops", "plugins")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("town devops plugin directory stat error = %v, want not created", err)
		}
	})
	t.Run("sync error is returned", func(t *testing.T) {
		t.Parallel()
		notADir := filepath.Join(t.TempDir(), "source")
		if err := os.WriteFile(notADir, []byte("a file, not a directory"), 0o644); err != nil {
			t.Fatalf("write source file: %v", err)
		}

		result, err := installDevopsPlugins(notADir, t.TempDir())
		if err == nil {
			t.Fatal("installDevopsPlugins with a file as the source: err = nil, want the sync error")
		}
		if !strings.Contains(err.Error(), notADir) {
			t.Errorf("error = %q, want it to name the source %s", err, notADir)
		}
		if result != nil {
			t.Errorf("result = %+v, want nil on a sync error", result)
		}
	})
	t.Run("stat error is returned", func(t *testing.T) {
		t.Parallel()
		notADir := filepath.Join(t.TempDir(), "source")
		if err := os.WriteFile(notADir, []byte("a file, not a directory"), 0o644); err != nil {
			t.Fatalf("write source file: %v", err)
		}
		sourceDir := filepath.Join(notADir, "plugins")

		result, err := installDevopsPlugins(sourceDir, t.TempDir())
		if err == nil {
			t.Fatal("installDevopsPlugins through a regular file: err = nil, want the stat error")
		}
		if !strings.Contains(err.Error(), sourceDir) {
			t.Errorf("error = %q, want it to name the source %s", err, sourceDir)
		}
		if result != nil {
			t.Errorf("result = %+v, want nil on a stat error", result)
		}
	})
}
