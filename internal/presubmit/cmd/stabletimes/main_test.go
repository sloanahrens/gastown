package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) {
	os.Exit(unittier.Main(m))
}

func TestSetTimesSetsTheModificationTime(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	want := time.Unix(946684801, 0)
	if err := setTimes(path, want); err != nil {
		t.Fatalf("setTimes: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat file: %v", err)
	}
	if got := info.ModTime(); !got.Equal(want) {
		t.Fatalf("ModTime = %v, want %v", got, want)
	}
}
