package openshellhome

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// writeFile creates path with content, making its parent directories.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// symlink makes path a link to target.
func symlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatalf("link %s: %v", path, err)
	}
}

// secretVolume lays out src as a Kubernetes Secret volume: the keys sit in a
// timestamped directory, ..data points at it, and each top-level name links into ..data.
func secretVolume(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	data := "..2026_12_16_10_00_00.1"
	writeFile(t, filepath.Join(src, data, "active_gateway"), "prod\n")
	writeFile(t, filepath.Join(src, data, "gateways", "prod", "cert.pem"), "CERT")
	writeFile(t, filepath.Join(src, data, "gateways", "prod", "key.pem"), "KEY")
	symlink(t, data, filepath.Join(src, "..data"))
	symlink(t, "..data/active_gateway", filepath.Join(src, "active_gateway"))
	symlink(t, "..data/gateways", filepath.Join(src, "gateways"))
	return src
}

func TestMirrorSecretLayout(t *testing.T) {
	t.Parallel()
	src := secretVolume(t)
	dest := t.TempDir()
	if err := Prepare(src, dest); err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	keys := map[string]string{
		"active_gateway": "prod\n",
		filepath.Join("gateways", "prod", "cert.pem"): "CERT",
		filepath.Join("gateways", "prod", "key.pem"):  "KEY",
	}
	for rel, want := range keys {
		path := filepath.Join(dest, rel)
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%s through dest = %q, %v; want %q", rel, got, err, want)
		}
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			t.Fatalf("%s: want a symlink, got %v, %v", rel, info, err)
		}
		if target, err := os.Readlink(path); err != nil || target != filepath.Join(src, rel) {
			t.Errorf("%s links to %s, %v; want src path %s", rel, target, err, filepath.Join(src, rel))
		}
	}

	for _, rel := range []string{"gateways", filepath.Join("gateways", "prod")} {
		info, err := os.Lstat(filepath.Join(dest, rel))
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Errorf("%s: want a real 0700 directory, got %v, %v", rel, info, err)
		}
	}

	err := filepath.WalkDir(dest, func(path string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), "..") {
			t.Errorf("dest holds %s", path)
		}
		return err
	})
	if err != nil {
		t.Fatalf("walk dest: %v", err)
	}
}

func TestMirrorLastSandbox(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "gateways", "prod", "key.pem"), "KEY")
	writeFile(t, filepath.Join(src, "gateways", "prod", lastSandbox), "old")
	dest := t.TempDir()
	if err := Prepare(src, dest); err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	path := filepath.Join(dest, "gateways", "prod", lastSandbox)
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Lstat %s = %v, want not exist (no link)", path, err)
	}
	if err := os.WriteFile(path, []byte("new"), 0600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	got, err := os.ReadFile(filepath.Join(src, "gateways", "prod", lastSandbox))
	if err != nil || string(got) != "old" {
		t.Errorf("src after write through dest = %q, %v; want %q", got, err, "old")
	}
}

func TestMirrorRotatedSecret(t *testing.T) {
	t.Parallel()
	src := secretVolume(t)
	dest := t.TempDir()
	if err := Prepare(src, dest); err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	// Kubernetes rotates a Secret by writing a new timestamped folder and repointing ..data.
	next := "..2026_12_16_11_00_00.1"
	writeFile(t, filepath.Join(src, next, "active_gateway"), "stage\n")
	if err := os.Remove(filepath.Join(src, "..data")); err != nil {
		t.Fatalf("remove ..data: %v", err)
	}
	symlink(t, next, filepath.Join(src, "..data"))

	got, err := os.ReadFile(filepath.Join(dest, "active_gateway"))
	if err != nil || string(got) != "stage\n" {
		t.Errorf("active_gateway through dest after rotation = %q, %v; want %q", got, err, "stage\n")
	}
}

func TestMirrorDanglingLastSandbox(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	symlink(t, "nowhere", filepath.Join(src, lastSandbox))
	dest := t.TempDir()
	if err := Prepare(src, dest); err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	path := filepath.Join(dest, lastSandbox)
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Lstat %s = %v, want not exist (no link)", path, err)
	}
}

func TestMirrorErrors(t *testing.T) {
	t.Parallel()
	// setup returns src, dest and the path the error must name.
	tests := []struct {
		name  string
		setup func(t *testing.T) (string, string, string)
	}{
		{"relative source", func(t *testing.T) (string, string, string) {
			return "relative/src", t.TempDir(), "relative/src"
		}},
		{"dest has no parent", func(t *testing.T) (string, string, string) {
			dest := filepath.Join(t.TempDir(), "missing", "dest")
			return t.TempDir(), dest, dest
		}},
		{"dest is a dangling link", func(t *testing.T) (string, string, string) {
			dest := filepath.Join(t.TempDir(), "dest")
			symlink(t, "nowhere", dest)
			return t.TempDir(), dest, dest
		}},
		{"source folder missing", func(t *testing.T) (string, string, string) {
			src := filepath.Join(t.TempDir(), "missing")
			return src, t.TempDir(), src
		}},
		{"source is a file", func(t *testing.T) (string, string, string) {
			src := filepath.Join(t.TempDir(), "file")
			writeFile(t, src, "x")
			return src, t.TempDir(), src
		}},
		{"dangling source link", func(t *testing.T) (string, string, string) {
			src := t.TempDir()
			symlink(t, "nowhere", filepath.Join(src, "key.pem"))
			return src, t.TempDir(), filepath.Join(src, "key.pem")
		}},
		{"dest is a file", func(t *testing.T) (string, string, string) {
			src := t.TempDir()
			writeFile(t, filepath.Join(src, "key.pem"), "KEY")
			dest := filepath.Join(t.TempDir(), "dest")
			writeFile(t, dest, "x")
			return src, dest, dest
		}},
		{"dest directory is a file", func(t *testing.T) (string, string, string) {
			src := t.TempDir()
			writeFile(t, filepath.Join(src, "gateways", "prod", "key.pem"), "KEY")
			dest := t.TempDir()
			writeFile(t, filepath.Join(dest, "gateways"), "x")
			return src, dest, filepath.Join(dest, "gateways")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			src, dest, wantPath := tt.setup(t)
			err := Prepare(src, dest)
			if err == nil {
				t.Fatalf("Prepare(%s, %s) = nil, want an error", src, dest)
			}
			if !strings.Contains(err.Error(), wantPath) {
				t.Errorf("error %q does not name %s", err, wantPath)
			}
		})
	}
}

func TestMirrorCycle(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		links map[string]string // link under src -> target under src
		rel   string            // the link the error names; "" means no error
	}{
		{"link to source", map[string]string{"loop": "."}, "loop"},
		{"link to ancestor", map[string]string{"shared/b/up": "shared"}, "shared/b/up"},
		{"two links to a sibling", map[string]string{"x": "shared", "y": "shared"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			src := t.TempDir()
			writeFile(t, filepath.Join(src, "shared", "b", "key.pem"), "KEY")
			for link, target := range tt.links {
				symlink(t, filepath.Join(src, target), filepath.Join(src, link))
			}
			err := Prepare(src, t.TempDir())
			// Without the check, a cycle fails later with a stat error that lacks this message.
			want := "source " + filepath.Join(src, tt.rel) + " links back"
			if tt.rel == "" && err != nil {
				t.Errorf("Prepare = %v, want no error", err)
			}
			if tt.rel != "" && (err == nil || !strings.Contains(err.Error(), want)) {
				t.Errorf("Prepare = %v, want an error containing %q", err, want)
			}
		})
	}
}

func TestMirrorRepeat(t *testing.T) {
	t.Parallel()
	src := secretVolume(t)
	dest := t.TempDir()
	if err := Prepare(src, dest); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	writeFile(t, filepath.Join(dest, lastSandbox), "new")
	if err := Prepare(src, dest); err != nil {
		t.Fatalf("second run: %v", err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- Prepare(src, dest)
		}()
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("concurrent runs did not finish: %v", ctx.Err())
	}
	for i := 0; i < 8; i++ {
		select {
		case err := <-results:
			if err != nil {
				t.Errorf("concurrent run: %v", err)
			}
		default:
			t.Fatalf("concurrent run %d sent no result", i)
		}
	}
	if got, err := os.ReadFile(filepath.Join(dest, lastSandbox)); err != nil || string(got) != "new" {
		t.Errorf("last_sandbox = %q, %v; want new", got, err)
	}
}

func TestMirrorRepeatRepairs(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "linked.pem"), "KEY")
	writeFile(t, filepath.Join(src, "plain.pem"), "KEY")
	dest := t.TempDir()
	symlink(t, "nowhere", filepath.Join(dest, "linked.pem"))
	writeFile(t, filepath.Join(dest, "plain.pem"), "x")
	if err := Prepare(src, dest); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	for _, name := range []string{"linked.pem", "plain.pem"} {
		path := filepath.Join(dest, name)
		if target, err := os.Readlink(path); err != nil || target != filepath.Join(src, name) {
			t.Errorf("%s links to %s, %v; want %s", path, target, err, filepath.Join(src, name))
		}
	}
}

func TestMirrorRepeatErrors(t *testing.T) {
	t.Parallel()
	refused := func(string, string) error { return errors.New("link refused") }
	tests := []struct {
		name    string
		dir     bool
		symlink func(oldname, newname string) error
	}{
		{"dest entry is a non-empty directory", true, os.Symlink},
		{"link call fails", false, refused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			src := t.TempDir()
			writeFile(t, filepath.Join(src, "key.pem"), "KEY")
			dest := t.TempDir()
			if tt.dir {
				writeFile(t, filepath.Join(dest, "key.pem", "x"), "x")
			}
			path := filepath.Join(dest, "key.pem")
			if err := (mirror{symlink: tt.symlink}).prepare(src, dest, nil); err == nil || !strings.Contains(err.Error(), path) {
				t.Errorf("prepare = %v, want an error naming %s", err, path)
			}
			if left, err := filepath.Glob(filepath.Join(dest, "*.tmp-*")); err != nil || len(left) != 0 {
				t.Errorf("failed run left %v in dest, %v", left, err)
			}
		})
	}
}
