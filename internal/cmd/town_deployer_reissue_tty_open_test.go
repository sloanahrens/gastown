package cmd

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestTownDeployerReissueTTYOpen(t *testing.T) {
	t.Parallel()

	t.Run("existing file round-trips and closes", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "tty")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		tty, err := openTTYAt(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tty.Write([]byte("yes\n")); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 4)
		n, readErr := tty.(*os.File).ReadAt(buf, 0)
		closeErr := tty.Close()
		if readErr != nil || closeErr != nil || string(buf[:n]) != "yes\n" {
			t.Fatalf("read %q, %v, close %v; want yes, nil, nil", buf[:n], readErr, closeErr)
		}
	})

	t.Run("missing path returns the open error and nil", func(t *testing.T) {
		t.Parallel()
		tty, err := openTTYAt(filepath.Join(t.TempDir(), "absent"))
		if !errors.Is(err, fs.ErrNotExist) || tty != nil {
			t.Fatalf("openTTYAt = %v, %v; want nil, fs.ErrNotExist", tty, err)
		}
	})
}
