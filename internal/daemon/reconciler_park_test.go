package daemon

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var parkDutiesAt = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

// assertParkedDuties fails unless each duty reads back parked for the reason.
func assertParkedDuties(t *testing.T, root string, duties ...string) {
	t.Helper()
	for _, duty := range duties {
		got, err := DutyParked(root, duty)
		if err != nil || got == nil || !got.Since.Equal(parkDutiesAt) || got.Reason != "cycle failed" {
			t.Errorf("%s parked = %+v, %v; want since %v for %q", duty, got, err, parkDutiesAt, "cycle failed")
		}
	}
}

// TestReconcilerParkDutiesParks: every listed duty is parked with its time and reason.
func TestReconcilerParkDutiesParks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	seedDutyRecord(t, root, parkDutiesAt)
	if err := (&Daemon{config: &Config{TownRoot: root}}).parkDuties([]string{"backup", "gc:gt"}, parkDutiesAt, "cycle failed"); err != nil {
		t.Fatalf("parkDuties = %v, want no error", err)
	}
	assertParkedDuties(t, root, "backup", "gc:gt")
}

// TestReconcilerParkDutiesOneFails: an unrecorded duty is an error naming it, and the others still park.
func TestReconcilerParkDutiesOneFails(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	seedDutyRecord(t, root, parkDutiesAt)
	err := (&Daemon{config: &Config{TownRoot: root}}).parkDuties([]string{"no-such", "backup", "gc:gt"}, parkDutiesAt, "cycle failed")
	if err == nil || !strings.Contains(err.Error(), "no-such") {
		t.Fatalf("parkDuties = %v, want an error naming no-such", err)
	}
	assertParkedDuties(t, root, "backup", "gc:gt")
}

// TestReconcilerParkDutiesUnreadable: an unreadable duty record is an error.
func TestReconcilerParkDutiesUnreadable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := dutyStatePath(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := (&Daemon{config: &Config{TownRoot: root}}).parkDuties([]string{"backup"}, parkDutiesAt, "cycle failed")
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("parkDuties = %v, want an error that is not absence", err)
	}
}
