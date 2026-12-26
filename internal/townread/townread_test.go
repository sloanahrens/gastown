package townread

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNames(t *testing.T) {
	t.Parallel()
	want := []string{
		"daemon-log", "gate-log", "verdict", "landings", "reviews",
		"plugin-log", "gate-runs", "snapshots", "resources", "routes",
	}
	if got := Names(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
}

func TestPathListed(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	tests := []struct {
		name string
		args []string
		rel  string
	}{
		{"daemon-log", nil, "daemon/daemon.log"},
		{"gate-log", []string{"gastown", "gt-abc"}, ".runtime/gate-logs/gastown/gt-abc.log"},
		{"verdict", []string{"gastown", "gt-abc", "0123abcd"}, ".runtime/landings/verdicts/gastown/gt-abc/0123abcd.json"},
		{"landings", []string{"gastown"}, ".runtime/landings/gastown.jsonl"},
		{"reviews", nil, ".runtime/landings/reviews.jsonl"},
		{"plugin-log", []string{"reaper"}, "daemon/plugin-runs/reaper.log"},
		{"gate-runs", nil, ".runtime/metrics/gate-runs.jsonl"},
		{"snapshots", nil, ".runtime/metrics/snapshots.jsonl"},
		{"resources", []string{"2026-12-26"}, ".runtime/metrics/resources/2026-12-26.jsonl"},
		{"routes", nil, ".beads/routes.jsonl"},
	}
	if len(tests) != len(Names()) {
		t.Fatalf("table has %d rows, Names() has %d", len(tests), len(Names()))
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			want := filepath.Join(town, filepath.FromSlash(tt.rel))
			writeFile(t, want)
			got, err := Path(town, tt.name, tt.args)
			if err != nil {
				t.Fatalf("Path(%q) error: %v", tt.name, err)
			}
			if got != want {
				t.Fatalf("Path(%q) = %q, want %q", tt.name, got, want)
			}
		})
	}
}

func TestPathRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		label   string
		name    string
		args    []string
		setup   func(t *testing.T, town string)
		wantErr string
	}{
		{"unknown name", "unknown", nil, nil, `unknown name "unknown"; known names: daemon-log, gate-log, verdict, landings, reviews, plugin-log, gate-runs, snapshots, resources, routes`},
		{"too few args", "gate-log", []string{"gastown"}, nil, "takes 2 args, got 1"},
		{"too many args", "daemon-log", []string{"extra"}, nil, "takes 0 args, got 1"},
		{"empty arg", "gate-log", []string{"", "gt-abc"}, nil, "arg is empty"},
		{"leading dot", "gate-log", []string{".hidden", "gt-abc"}, nil, "starts with '.'"},
		{"slash in arg", "gate-log", []string{"ri/g", "gt-abc"}, nil, "byte outside A-Za-z0-9._-"},
		{"final symlink", "daemon-log", nil, func(t *testing.T, town string) {
			target := filepath.Join(t.TempDir(), "elsewhere.log")
			writeFile(t, target)
			symlinkAt(t, filepath.Join(town, "daemon", "daemon.log"), target)
		}, "is a symlink"},
		{"symlinked directory", "landings", []string{"gastown"}, func(t *testing.T, town string) {
			real := t.TempDir()
			writeFile(t, filepath.Join(real, "gastown.jsonl"))
			symlinkAt(t, filepath.Join(town, ".runtime", "landings"), real)
		}, "is a symlinked directory"},
		{"directory target", "routes", nil, func(t *testing.T, town string) {
			if err := os.MkdirAll(filepath.Join(town, ".beads", "routes.jsonl"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "is not a regular file"},
		{"missing file", "daemon-log", nil, nil, "missing file"},
		{"non-directory parent", "daemon-log", nil, func(t *testing.T, town string) {
			writeFile(t, filepath.Join(town, "daemon"))
		}, "is not a directory"},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if tt.setup != nil {
				tt.setup(t, town)
			}
			got, err := Path(town, tt.name, tt.args)
			if got != "" {
				t.Fatalf("Path(%q) = %q, want empty path", tt.name, got)
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Path(%q) error = %v, want it to name %q", tt.name, err, tt.wantErr)
			}
		})
	}
}

func TestPathRefusesEmptyTown(t *testing.T) {
	t.Parallel()
	got, err := Path("", "daemon-log", nil)
	if got != "" || err == nil || !strings.Contains(err.Error(), "empty town root") {
		t.Fatalf("Path(\"\") = %q, %v, want empty path and error naming empty town root", got, err)
	}
}

func TestPathRefusesFileTown(t *testing.T) {
	t.Parallel()
	town := filepath.Join(t.TempDir(), "town")
	writeFile(t, town)
	got, err := Path(town, "daemon-log", nil)
	if got != "" || err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("Path(file town) = %q, %v, want empty path and error naming not a directory", got, err)
	}
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func symlinkAt(t *testing.T, link, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(link), err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}
