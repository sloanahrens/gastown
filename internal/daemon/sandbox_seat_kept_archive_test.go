package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
)

func TestArchiveKeptSandboxSeatMovesRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	since := time.Date(2026, 12, 20, 10, 30, 15, 0, time.FixedZone("UTC+1", 3600))
	src := filepath.Join(keptSandboxSeatsDir(town), "gastown", "slit.json")
	put(t, src, "kept bytes")

	got, err := archiveKeptSandboxSeat(town, "gastown", "slit", since)
	if err != nil {
		t.Fatalf("archiveKeptSandboxSeat: %v", err)
	}
	want := filepath.Join(constants.TownRuntimePath(town), "sandbox-seat-kept-archive", "gastown", "slit.20261220T093015Z.json")
	if got != want {
		t.Errorf("archive path = %s, want %s", got, want)
	}
	if data, err := os.ReadFile(got); string(data) != "kept bytes" {
		t.Errorf("archived bytes = %q (%v), want %q", data, err, "kept bytes")
	}
	if _, err := os.Lstat(src); err == nil {
		t.Errorf("the original record is still at %s", src)
	}
	if info, err := os.Stat(filepath.Dir(got)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("archive directory = %v (%v), want mode 0700", info, err)
	}
}

func TestArchiveKeptSandboxSeatRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		seat     string
		record   string // the kept record's bytes, when there is one
		archived string // an archive file of the same name, when there is one
		prep     func(t *testing.T, town string)
	}{
		{name: "archive already there", seat: "slit", record: "kept", archived: "older"},
		{name: "record not there", seat: "slit"},
		{name: "refused seat name", seat: "../slit"},
		{name: "archive directory cannot be made", seat: "slit", record: "kept", prep: func(t *testing.T, town string) {
			put(t, filepath.Join(constants.TownRuntimePath(town), "sandbox-seat-kept-archive"), "not a directory")
		}},
		{name: "record is a directory", seat: "slit", prep: func(t *testing.T, town string) {
			if err := os.MkdirAll(filepath.Join(keptSandboxSeatsDir(town), "gastown", "slit.json"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "record cannot be removed", seat: "slit", record: "kept", prep: func(t *testing.T, town string) {
			if os.Geteuid() == 0 {
				t.Skip("root removes a file from a read-only directory, so the removal is not refused")
			}
			dir := filepath.Join(keptSandboxSeatsDir(town), "gastown")
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Chmod(dir, 0o700); err != nil {
					t.Error(err)
				}
			})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			since := time.Date(2026, 12, 20, 10, 30, 15, 0, time.FixedZone("UTC+1", 3600))
			src := filepath.Join(keptSandboxSeatsDir(town), "gastown", "slit.json")
			dst := filepath.Join(constants.TownRuntimePath(town), "sandbox-seat-kept-archive", "gastown", "slit.20261220T093015Z.json")
			if tt.record != "" {
				put(t, src, tt.record)
			}
			if tt.archived != "" {
				put(t, dst, tt.archived)
			}
			if tt.prep != nil {
				tt.prep(t, town)
			}

			if _, err := archiveKeptSandboxSeat(town, "gastown", tt.seat, since); err == nil {
				t.Fatal("archiveKeptSandboxSeat returned no error")
			}
			if data, err := os.ReadFile(src); tt.record != "" && (err != nil || string(data) != tt.record) {
				t.Errorf("the kept record moved or changed: %q (%v), want %q", data, err, tt.record)
			}
			if data, err := os.ReadFile(dst); tt.archived != "" && (err != nil || string(data) != tt.archived) {
				t.Errorf("the archive was replaced: %q (%v), want %q", data, err, tt.archived)
			}
		})
	}
}

func put(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}
