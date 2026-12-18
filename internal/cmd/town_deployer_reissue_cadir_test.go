package cmd

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// gone fails when path is still on disk; Lstat, so a dangling symlink counts.
func gone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s left behind: %v", path, err)
	}
}

// perm returns the permission bits of p, failing the test when p cannot be stat'd.
func perm(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// neverOpen is a recording open fake that fails the test when called.
func neverOpen(t *testing.T) func(name string, flag int, perm os.FileMode) (*os.File, error) {
	t.Helper()
	return func(string, int, os.FileMode) (*os.File, error) {
		t.Error("open called; want none")
		return nil, errors.New("open must not be called")
	}
}

// TestTownDeployerReissueCADir: each row asserts the CA bytes or the fixed error text, and what is left on disk.
func TestTownDeployerReissueCADir(t *testing.T) {
	t.Parallel()
	ca := []byte("-----BEGIN CERTIFICATE-----\nCA\n-----END CERTIFICATE-----\n")

	t.Run("happy path writes 0644 bytes in a 0755 directory and cleanup removes both", func(t *testing.T) {
		t.Parallel()
		path, cleanup, err := placeClusterCA(os.OpenFile, os.Chmod, t.TempDir(), "ca", ca)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, ca) {
			t.Errorf("read %q, %v; want the CA bytes", got, err)
		}
		if p := perm(t, path); p != 0o644 {
			t.Errorf("CA file mode %v; want 0644", p)
		}
		if p := perm(t, filepath.Dir(path)); p != 0o755 {
			t.Errorf("CA directory mode %v; want 0755", p)
		}
		cleanup()
		gone(t, path)
		gone(t, filepath.Dir(path))
	})

	t.Run("cleanup called twice is safe", func(t *testing.T) {
		t.Parallel()
		path, cleanup, err := placeClusterCA(os.OpenFile, os.Chmod, t.TempDir(), "ca", ca)
		if err != nil {
			t.Fatal(err)
		}
		cleanup()
		cleanup()
		gone(t, path)
		gone(t, filepath.Dir(path))
	})

	t.Run("existing directory of that name is refused and left untouched", func(t *testing.T) {
		t.Parallel()
		parent := t.TempDir()
		dir := filepath.Join(parent, "ca")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		_, _, err := placeClusterCA(neverOpen(t), os.Chmod, parent, "ca", ca)
		if err == nil || !strings.HasPrefix(err.Error(), "make the CA directory: ") {
			t.Errorf("error %v; want the make-directory text", err)
		}
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			t.Errorf("existing directory changed: %v, %v", fi, err)
		}
		if p := perm(t, dir); p != 0o700 {
			t.Errorf("existing directory mode %v; want 0700", p)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Errorf("existing directory entries %v, %v; want none", entries, err)
		}
	})

	t.Run("existing symlink of that name is refused and left untouched", func(t *testing.T) {
		t.Parallel()
		parent, target := t.TempDir(), t.TempDir()
		dir := filepath.Join(parent, "ca")
		if err := os.Symlink(target, dir); err != nil {
			t.Fatal(err)
		}
		_, _, err := placeClusterCA(neverOpen(t), os.Chmod, parent, "ca", ca)
		if err == nil || !strings.HasPrefix(err.Error(), "make the CA directory: ") {
			t.Errorf("error %v; want the make-directory text", err)
		}
		if fi, err := os.Lstat(dir); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			t.Errorf("symlink changed: %v, %v", fi, err)
		}
		if got, err := os.Readlink(dir); err != nil || got != target {
			t.Errorf("symlink target %q, %v; want %q", got, err, target)
		}
		if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
			t.Errorf("symlink target entries %v, %v; want none", entries, err)
		}
	})

	t.Run("chmod failure names the mode step, removes the directory and never opens the file", func(t *testing.T) {
		t.Parallel()
		parent := t.TempDir()
		failChmod := func(string, os.FileMode) error { return fs.ErrPermission }
		_, _, err := placeClusterCA(neverOpen(t), failChmod, parent, "ca", ca)
		if err == nil || !strings.HasPrefix(err.Error(), "set the CA directory mode: ") || !errors.Is(err, fs.ErrPermission) {
			t.Errorf("error %v; want the set-mode text wrapping the chmod error", err)
		}
		gone(t, filepath.Join(parent, "ca"))
	})

	t.Run("missing parent fails the make-directory step and leaves nothing", func(t *testing.T) {
		t.Parallel()
		parent := filepath.Join(t.TempDir(), "absent")
		_, _, err := placeClusterCA(neverOpen(t), os.Chmod, parent, "ca", ca)
		if err == nil || !strings.HasPrefix(err.Error(), "make the CA directory: ") {
			t.Errorf("error %v; want the make-directory text", err)
		}
		gone(t, filepath.Join(parent, "ca"))
	})

	t.Run("open failure names the create step, opens with O_EXCL, and leaves no directory", func(t *testing.T) {
		t.Parallel()
		parent := t.TempDir()
		var gotName string
		var gotFlag int
		fail := func(name string, flag int, _ os.FileMode) (*os.File, error) {
			gotName, gotFlag = name, flag
			return nil, fs.ErrPermission
		}
		_, _, err := placeClusterCA(fail, os.Chmod, parent, "ca", ca)
		if err == nil || !strings.HasPrefix(err.Error(), "create the CA file: ") || !errors.Is(err, fs.ErrPermission) {
			t.Errorf("error %v; want the create text wrapping the open error", err)
		}
		if want := os.O_WRONLY | os.O_CREATE | os.O_EXCL; gotFlag != want || gotName != filepath.Join(parent, "ca", "ca.crt") {
			t.Errorf("open(%q, %d); want ca.crt with flags %d", gotName, gotFlag, want)
		}
		gone(t, filepath.Join(parent, "ca", "ca.crt"))
		gone(t, filepath.Join(parent, "ca"))
	})

	t.Run("closed file makes the write step fail and leaves no file or directory", func(t *testing.T) {
		t.Parallel()
		parent := t.TempDir()
		closed := func(name string, flag int, mode os.FileMode) (*os.File, error) {
			f, err := os.OpenFile(name, flag, mode)
			if err != nil {
				return nil, err
			}
			_ = f.Close()
			return f, nil
		}
		_, _, err := placeClusterCA(closed, os.Chmod, parent, "ca", ca)
		if err == nil || !strings.HasPrefix(err.Error(), "write the CA file: ") {
			t.Errorf("error %v; want the write text", err)
		}
		gone(t, filepath.Join(parent, "ca", "ca.crt"))
		gone(t, filepath.Join(parent, "ca"))
	})
}
