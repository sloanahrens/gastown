package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTierSweepResetRunDir pins the reset a stale run's output directory gets
// before a fresh run replaces its finished result (gt-r0d880). Row 1 removes a
// directory that holds files and recreates it empty at 0700. Row 2 fails the
// removal: the error names the removal step and the path, and no recreation is
// attempted. Row 3 fails the recreation: the error names that step and the path.
func TestTierSweepResetRunDir(t *testing.T) {
	t.Parallel()
	errBoom := errors.New("boom")
	t.Run("a directory holding files is removed and recreated empty at 0700", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "run")
		if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "result.json"), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := tierSweepResetRunDir(dir, os.RemoveAll, os.MkdirAll); err != nil {
			t.Fatalf("tierSweepResetRunDir(%s) = %v, want nil", dir, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("%s holds %d entries after the reset, want 0", dir, len(entries))
		}
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o700 {
			t.Errorf("%s mode = %v, want 0700", dir, got)
		}
	})
	t.Run("a failed removal names the removal step and the path and never recreates", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "run")
		mkdirs := 0
		err := tierSweepResetRunDir(dir,
			func(string) error { return errBoom },
			func(string, os.FileMode) error { mkdirs++; return nil })
		if !errors.Is(err, errBoom) {
			t.Errorf("error = %v, want it to wrap %v", err, errBoom)
		}
		if err == nil || !strings.Contains(err.Error(), "removing the stale run directory") || !strings.Contains(err.Error(), dir) {
			t.Errorf("error = %v, want the removal step and %s", err, dir)
		}
		if mkdirs != 0 {
			t.Errorf("mkdir ran %d times after a failed removal, want 0", mkdirs)
		}
	})
	t.Run("a failed recreation names the recreation step and the path", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "run")
		err := tierSweepResetRunDir(dir,
			func(string) error { return nil },
			func(string, os.FileMode) error { return errBoom })
		if !errors.Is(err, errBoom) {
			t.Errorf("error = %v, want it to wrap %v", err, errBoom)
		}
		if err == nil || !strings.Contains(err.Error(), "recreating the run directory") || !strings.Contains(err.Error(), dir) {
			t.Errorf("error = %v, want the recreation step and %s", err, dir)
		}
	})
}
