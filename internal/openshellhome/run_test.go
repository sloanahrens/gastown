package openshellhome

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// fakeRun records what Run hands each seam and returns the configured errors.
type fakeRun struct {
	prepareErr, execErr error
	xdg                 string
	environ             []string
	src, dest           string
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
			f.src, f.dest = src, dest
			return f.prepareErr
		},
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
				t.Errorf("env = %q, want %q", f.envv, wantEnv)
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
		{"prepare fails", errors.New("prepare boom"), nil, 0, "prepare boom"},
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

func TestOpenShellRunPrepareHome(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		blocked bool
		wantErr string
	}{
		{"creates the mirror home", false, ""},
		{"home folder blocked by a file", true, "not a directory"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			src := t.TempDir()
			writeFile(t, filepath.Join(src, "key.pem"), "KEY")
			dest := filepath.Join(t.TempDir(), "home", "openshell")
			if tt.blocked {
				writeFile(t, filepath.Dir(dest), "x")
			}
			err := prepareMirror(src, dest)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("prepareMirror = %v, want an error containing %q", err, tt.wantErr)
				}
				return
			}
			if got, err := os.ReadFile(filepath.Join(dest, "key.pem")); err != nil || string(got) != "KEY" {
				t.Errorf("key.pem through dest = %q, %v; want KEY", got, err)
			}
		})
	}
}
