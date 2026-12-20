package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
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
		t.Errorf("archive rig directory = %v (%v), want mode 0700", info, err)
	}
}

// The path helper names the file the archive writes (gt-7ibeyl).
func TestArchiveKeptSandboxSeatPath(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	since := time.Date(2026, 12, 20, 10, 30, 15, 0, time.FixedZone("UTC+1", 3600))
	put(t, filepath.Join(keptSandboxSeatsDir(town), "gastown", "slit.json"), "kept bytes")

	got, err := archiveKeptSandboxSeat(town, "gastown", "slit", since)
	if err != nil {
		t.Fatalf("archiveKeptSandboxSeat: %v", err)
	}
	if want := keptSandboxSeatArchivePath(town, "gastown", "slit", since); got != want {
		t.Errorf("archive path = %s, want keptSandboxSeatArchivePath %s", got, want)
	}
}

func TestArchiveKeptSandboxSeatRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		seat      string
		record    string
		archived  string
		remove    func(string) error
		prep      func(t *testing.T, town string)
		wantErr   string
		wantDst   string
		wantExist bool
	}{
		{
			name: "archive already there", seat: "slit", record: "kept", archived: "older",
			wantErr: "archiving the kept record", wantDst: "older", wantExist: true,
		},
		{name: "record not there", seat: "slit", wantErr: "archiving the kept record"},
		{name: "refused seat name", seat: "../slit", wantErr: "naming the kept record"},
		{
			name: "archive rig directory is a regular file", seat: "slit", record: "kept",
			prep: func(t *testing.T, town string) {
				put(t, filepath.Join(constants.TownRuntimePath(town), "sandbox-seat-kept-archive", "gastown"), "not a directory")
			},
			wantErr: "creating the archive directory",
		},
		{
			name: "removal fails after the link", seat: "slit", record: "kept",
			remove:  func(string) error { return errors.New("removal refused") },
			wantErr: "removing the kept record", wantDst: "kept",
		},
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

			var err error
			if tt.remove != nil {
				_, err = archiveKeptSandboxSeatWith(tt.remove, town, "gastown", tt.seat, since)
			} else {
				_, err = archiveKeptSandboxSeat(town, "gastown", tt.seat, since)
			}
			if err == nil {
				t.Fatal("archive returned no error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to name %q", err, tt.wantErr)
			}
			if tt.wantExist && !errors.Is(err, os.ErrExist) {
				t.Errorf("error = %v, want os.ErrExist", err)
			}
			if data, err := os.ReadFile(src); tt.record != "" && (err != nil || string(data) != tt.record) {
				t.Errorf("the kept record moved or changed: %q (%v), want %q", data, err, tt.record)
			}
			if data, err := os.ReadFile(dst); tt.wantDst == "" {
				if err == nil {
					t.Errorf("the archive exists with %q, want none", data)
				}
			} else if err != nil || string(data) != tt.wantDst {
				t.Errorf("the archive = %q (%v), want %q", data, err, tt.wantDst)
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
