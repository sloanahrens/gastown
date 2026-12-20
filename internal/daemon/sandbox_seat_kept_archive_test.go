package daemon

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
)

// archivedKeptRecord is where the record of gastown/slit lands when the keep began
// at 10:30:15 at UTC+1, which is 09:30:15 UTC.
func archivedKeptRecord(town string) string {
	return filepath.Join(constants.TownRuntimePath(town), "sandbox-seat-kept-archive", "gastown", "slit.20261220T093015Z.json")
}

func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return data
}

func writeTestFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("making %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
}

func TestArchiveKeptSandboxSeatMovesRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	since := time.Date(2026, 12, 20, 10, 30, 15, 0, time.FixedZone("UTC+1", 3600))
	if err := writeKeptSandboxSeat(town, "gastown", "slit", keptSandboxSeatRecord{Bead: "gt-5fxvdu", Reason: "keep", Since: since}); err != nil {
		t.Fatalf("writing the kept record: %v", err)
	}
	src := filepath.Join(keptSandboxSeatsDir(town), "gastown", "slit.json")
	before := readTestFile(t, src)

	got, err := archiveKeptSandboxSeat(town, "gastown", "slit", since)
	if err != nil {
		t.Fatalf("archiveKeptSandboxSeat: %v", err)
	}
	if want := archivedKeptRecord(town); got != want {
		t.Errorf("archive path = %s, want %s", got, want)
	}
	if _, err := os.Lstat(src); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the original record is still at %s: %v", src, err)
	}
	if after := readTestFile(t, got); !bytes.Equal(after, before) {
		t.Errorf("archived bytes = %q, want the record's bytes %q", after, before)
	}
}

func TestArchiveKeptSandboxSeatRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		rig      string
		seat     string
		record   bool                            // a kept record is there before the call
		archived string                          // an archive file of the same name is there, with this content
		prep     func(t *testing.T, town string) // whatever else the row needs before the call
	}{
		{name: "archive already there", rig: "gastown", seat: "slit", record: true, archived: "older archive"},
		{name: "record not there", rig: "gastown", seat: "slit"},
		{name: "refused seat name", rig: "gastown", seat: "../slit"},
		{name: "archive directory cannot be made", rig: "gastown", seat: "slit", record: true,
			prep: func(t *testing.T, town string) {
				writeTestFile(t, filepath.Join(constants.TownRuntimePath(town), "sandbox-seat-kept-archive"), "not a directory")
			}},
		{name: "rename refused", rig: "gastown", seat: "slit", record: true,
			prep: func(t *testing.T, town string) {
				if os.Geteuid() == 0 {
					t.Skip("root writes into a read-only directory, so the rename is not refused")
				}
				dir := filepath.Dir(archivedKeptRecord(town))
				if err := os.MkdirAll(dir, 0o500); err != nil {
					t.Fatalf("making %s: %v", dir, err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			since := time.Date(2026, 12, 20, 10, 30, 15, 0, time.FixedZone("UTC+1", 3600))
			src := filepath.Join(keptSandboxSeatsDir(town), tt.rig, tt.seat+".json")
			var before []byte
			if tt.record {
				if err := writeKeptSandboxSeat(town, tt.rig, tt.seat, keptSandboxSeatRecord{Bead: "gt-5fxvdu", Reason: "keep", Since: since}); err != nil {
					t.Fatalf("writing the kept record: %v", err)
				}
				before = readTestFile(t, src)
			}
			if tt.archived != "" {
				writeTestFile(t, archivedKeptRecord(town), tt.archived)
			}
			if tt.prep != nil {
				tt.prep(t, town)
			}

			if _, err := archiveKeptSandboxSeat(town, tt.rig, tt.seat, since); err == nil {
				t.Fatal("archiveKeptSandboxSeat returned no error")
			}
			if tt.record {
				if after := readTestFile(t, src); !bytes.Equal(after, before) {
					t.Errorf("the kept record moved or changed: %q, want %q", after, before)
				}
			}
			if tt.archived != "" {
				if after := readTestFile(t, archivedKeptRecord(town)); string(after) != tt.archived {
					t.Errorf("the archive was replaced: %q, want %q", after, tt.archived)
				}
			}
		})
	}
}
