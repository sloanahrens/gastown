package openshellhome

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// fakeRun records what Run hands each seam and returns the configured errors.
type fakeRun struct {
	prepareErr, execErr error
	statErr             error // nil: the source folder exists
	xdg                 string
	environ             []string
	src, dest           string
	prepares            int
	execCalls           int
	argv0               string
	argv, envv          []string
	stderr              bytes.Buffer
}

func (f *fakeRun) runner() runner {
	return runner{
		exec: func(argv0 string, argv, envv []string) error {
			f.execCalls++
			f.argv0, f.argv, f.envv = argv0, argv, envv
			return f.execErr
		},
		prepare: func(src, dest string) error {
			f.prepares++
			f.src, f.dest = src, dest
			return f.prepareErr
		},
		stat:    func(string) (fs.FileInfo, error) { return nil, f.statErr },
		getenv:  func(string) string { return f.xdg },
		environ: func() []string { return f.environ },
		stderr:  &f.stderr,
	}
}

func TestOpenShellRunMirrors(t *testing.T) {
	t.Parallel()
	environ := []string{"PATH=/usr/bin", "XDG_CONFIG_HOME=/home/u/.config", "HOME=/home/u", "XDG_CONFIG_HOME_BACKUP=/keep"}
	wantEnv := []string{"PATH=/usr/bin", "HOME=/home/u", "XDG_CONFIG_HOME_BACKUP=/keep", "XDG_CONFIG_HOME=" + mirrorHome}
	tests := []struct {
		name string
		args []string
		argv []string
	}{
		{"no arguments", nil, []string{realCLI}},
		{"arguments pass unchanged", []string{"gateway", "--name", "prod east", ""}, []string{realCLI, "gateway", "--name", "prod east", ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// The fake exec returns, as a real exec never does on success; the return is checked in TestOpenShellRunErrors.
			f := &fakeRun{xdg: "/home/u/.config", environ: environ, execErr: errors.New("stub")}
			f.runner().run(tt.args)
			if f.src != "/home/u/.config/openshell" || f.dest != mirrorTree {
				t.Errorf("prepare(%q, %q), want the config folder and %s", f.src, f.dest, mirrorTree)
			}
			if f.execCalls != 1 || f.argv0 != realCLI || !reflect.DeepEqual(f.argv, tt.argv) {
				t.Errorf("exec(%q, %q) called %d times, want %q once", f.argv0, f.argv, f.execCalls, tt.argv)
			}
			if !reflect.DeepEqual(f.envv, wantEnv) {
				t.Errorf("exec env has %d entries, want %d: XDG_CONFIG_HOME is the mirror and every other entry is unchanged", len(f.envv), len(wantEnv))
			}
		})
	}
}

func TestOpenShellRunErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		prepareErr error
		execErr    error
		wantExec   int
		wantErr    string
	}{
		{"prepare fails", errors.New("prepare boom"), errors.New("exec boom"), 1, "prepare boom"},
		{"exec fails", nil, errors.New("exec boom"), 1, "exec boom"},
		{"exec returns without replacing", nil, nil, 1, "without replacing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeRun{xdg: "/home/u/.config", prepareErr: tt.prepareErr, execErr: tt.execErr}
			if rc := f.runner().run(nil); rc == 0 {
				t.Errorf("run = 0, want non-zero")
			}
			if f.execCalls != tt.wantExec {
				t.Errorf("exec called %d times, want %d", f.execCalls, tt.wantExec)
			}
			if !strings.Contains(f.stderr.String(), tt.wantErr) {
				t.Errorf("stderr %q does not contain %q", f.stderr.String(), tt.wantErr)
			}
		})
	}
}

func TestOpenShellRunPassThrough(t *testing.T) {
	t.Parallel()
	environ := []string{"PATH=/usr/bin", "XDG_CONFIG_HOME=/home/u/.config"}
	tests := []struct {
		name    string
		xdg     string
		statErr error
	}{
		{"empty XDG_CONFIG_HOME", "", nil},
		{"missing source folder", "/home/u/.config", &fs.PathError{Op: "stat", Path: "openshell", Err: fs.ErrNotExist}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeRun{xdg: tt.xdg, environ: environ, statErr: tt.statErr, execErr: errors.New("stub")}
			f.runner().run(nil)
			if f.prepares != 0 {
				t.Errorf("prepare called %d times, want 0", f.prepares)
			}
			if f.execCalls != 1 || !reflect.DeepEqual(f.envv, environ) {
				t.Errorf("exec called %d times with %d env entries, want once with the %d entries unchanged", f.execCalls, len(f.envv), len(environ))
			}
			if want := "openshellhome: exec " + realCLI + ": stub\n"; f.stderr.String() != want {
				t.Errorf("stderr = %q, want %q", f.stderr.String(), want)
			}
		})
	}
}

func TestOpenShellRunFallback(t *testing.T) {
	t.Parallel()
	environ := []string{"PATH=/usr/bin", "XDG_CONFIG_HOME=/home/u/.config"}
	tests := []struct {
		name    string
		statErr error
	}{
		{"prepare fails", nil},
		{"stat error other than missing still prepares", fs.ErrPermission},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeRun{xdg: "/home/u/.config", environ: environ, statErr: tt.statErr,
				prepareErr: errors.New("prepare boom"), execErr: errors.New("stub")}
			f.runner().run([]string{"gateway"})
			// Prepare must run in both rows: without it the stderr below has no prepare line.
			first, rest, _ := strings.Cut(f.stderr.String(), "\n")
			if !strings.Contains(first, "prepare boom") || rest != "openshellhome: exec "+realCLI+": stub\n" {
				t.Errorf("stderr = %q, want the prepare error on one line, then the exec error", f.stderr.String())
			}
			if f.execCalls != 1 || !reflect.DeepEqual(f.envv, environ) {
				t.Errorf("exec called %d times with %d env entries, want once with the %d entries unchanged", f.execCalls, len(f.envv), len(environ))
			}
		})
	}
}

func TestOpenShellRunRealStat(t *testing.T) {
	t.Parallel()
	environ := []string{"PATH=/usr/bin", "XDG_CONFIG_HOME=/home/u/.config"}
	tests := []struct {
		name         string
		mkSource     bool // make the source folder on disk
		wantPrepares int
	}{
		{"missing source folder passes through", false, 0},
		{"present source folder is prepared", true, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			xdg := t.TempDir()
			if tt.mkSource {
				if err := os.Mkdir(filepath.Join(xdg, "openshell"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			f := &fakeRun{xdg: xdg, environ: environ, execErr: errors.New("stub")}
			r := f.runner()
			r.stat = os.Stat // the production stat, not the fake that answers "exists"
			r.run(nil)
			if f.prepares != tt.wantPrepares {
				t.Errorf("prepare called %d times, want %d", f.prepares, tt.wantPrepares)
			}
			if f.execCalls != 1 {
				t.Errorf("exec called %d times, want 1", f.execCalls)
			}
		})
	}
}

// makeHome returns a setup that makes home with mode 0700, then sets it to mode.
func makeHome(mode os.FileMode) func(t *testing.T, home string) {
	return func(t *testing.T, home string) {
		t.Helper()
		if err := os.Mkdir(home, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(home, mode); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenShellRunHome(t *testing.T) {
	t.Parallel()
	me := os.Getuid()
	tests := []struct {
		name    string
		home    string // relative to a fresh temp dir
		setup   func(t *testing.T, home string)
		uid     int
		refused bool // the error names the home path and nothing is prepared
	}{
		{name: "new home is made 0700", home: "home", uid: me},
		{name: "own 0700 home is accepted", home: "home", setup: makeHome(0700), uid: me},
		{name: "symlink is refused", home: "home", uid: me, refused: true,
			setup: func(t *testing.T, home string) {
				if err := os.Symlink(t.TempDir(), home); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "file is refused", home: "home", uid: me, refused: true,
			setup: func(t *testing.T, home string) { writeFile(t, home, "x") }},
		{name: "group-writable directory is refused", home: "home", uid: me, refused: true,
			setup: makeHome(0770)},
		{name: "another uid is refused", home: "home", setup: makeHome(0700), uid: me + 1, refused: true},
		{name: "missing parent is refused", home: "missing/home", uid: me, refused: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			home := filepath.Join(t.TempDir(), tt.home)
			if tt.setup != nil {
				tt.setup(t, home)
			}
			src := t.TempDir()
			writeFile(t, filepath.Join(src, "key.pem"), "KEY")
			dest := filepath.Join(home, "openshell")
			err := prepareMirror(home, tt.uid, src, dest)
			if tt.refused {
				if err == nil || !strings.Contains(err.Error(), home) {
					t.Fatalf("prepareMirror = %v, want an error naming %s", err, home)
				}
				if _, statErr := os.Lstat(dest); statErr == nil {
					t.Errorf("%s was prepared after the refusal", dest)
				}
				return
			}
			if err != nil {
				t.Fatalf("prepareMirror = %v, want nil", err)
			}
			info, err := os.Stat(home)
			if err != nil {
				t.Fatalf("stat %s: %v", home, err)
			}
			if info.Mode().Perm() != 0700 {
				t.Errorf("home mode = %v, want 0700", info.Mode().Perm())
			}
			if got, err := os.ReadFile(filepath.Join(dest, "key.pem")); err != nil || string(got) != "KEY" {
				t.Errorf("key.pem through dest = %q, %v; want KEY", got, err)
			}
		})
	}
}
