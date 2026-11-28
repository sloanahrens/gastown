package daemon

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/reconcile"
)

// seedDutyRecord writes the two-duty record the park tests edit, observed at at.
func seedDutyRecord(t *testing.T, root string, at time.Time) {
	t.Helper()
	obs := []reconcile.Observation{
		{Duty: "backup", Verdict: reconcile.VerdictOK},
		{Duty: "gc:gt", Verdict: reconcile.VerdictOverdue},
	}
	if err := WriteDutyState(root, at, obs, nil); err != nil {
		t.Fatalf("seed the duty record: %v", err)
	}
}

// TestReconcilerParkRecordRoundTrip: a park reads back with its time and
// reason, a release clears it, and a later pass write carries it forward.
func TestReconcilerParkRecordRoundTrip(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	failedAt := now.Add(-time.Minute)

	t.Run("a parked duty reads back parked with its time and reason", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		seedDutyRecord(t, root, now)
		if err := ParkDuty(root, "gc:gt", failedAt, "gc failed"); err != nil {
			t.Fatalf("ParkDuty = %v, want no error", err)
		}
		got, err := DutyParked(root, "gc:gt")
		if err != nil || got == nil {
			t.Fatalf("DutyParked = %v, %v; want the park with no error", got, err)
		}
		if !got.Since.Equal(failedAt) || got.Reason != "gc failed" {
			t.Errorf("parked = %+v, want since %v for %q", got, failedAt, "gc failed")
		}
	})

	t.Run("a released duty reads back not parked", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		seedDutyRecord(t, root, now)
		if err := ParkDuty(root, "gc:gt", failedAt, "gc failed"); err != nil {
			t.Fatal(err)
		}
		if err := ReleaseDuty(root, "gc:gt"); err != nil {
			t.Fatalf("ReleaseDuty = %v, want no error", err)
		}
		if got, err := DutyParked(root, "gc:gt"); err != nil || got != nil {
			t.Errorf("DutyParked after release = %v, %v; want not parked", got, err)
		}
	})

	t.Run("a later pass write keeps the park", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		seedDutyRecord(t, root, now)
		if err := ParkDuty(root, "gc:gt", failedAt, "gc failed"); err != nil {
			t.Fatal(err)
		}
		later := now.Add(time.Hour)
		seedDutyRecord(t, root, later)
		if state, err := ReadDutyState(root); err != nil || !state.At.Equal(later) {
			t.Fatalf("record after the later pass = %v, %v; want at %v", state.At, err, later)
		}
		if got, err := DutyParked(root, "gc:gt"); err != nil || got == nil || !got.Since.Equal(failedAt) || got.Reason != "gc failed" {
			t.Errorf("DutyParked after a later pass = %+v, %v; want still parked since %v for %q", got, err, failedAt, "gc failed")
		}
	})
}

// TestReconcilerParkRecordUnreadable: every park path returns an error that is
// not absence for a record that cannot be read (gt-64y56r).
func TestReconcilerParkRecordUnreadable(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	path := dutyStatePath(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got, err := DutyParked(root, "gc:gt"); err == nil || got != nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("DutyParked = %v, %v; want an error that is not absence", got, err)
	}
	if err := ParkDuty(root, "gc:gt", at, "gc failed"); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ParkDuty = %v, want an error that is not absence", err)
	}
	if err := ReleaseDuty(root, "gc:gt"); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ReleaseDuty = %v, want an error that is not absence", err)
	}
	if err := WriteDutyState(root, at, nil, nil); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("WriteDutyState over it = %v, want an error that is not absence", err)
	}
}

// TestReconcilerParkRecordRefusals covers the park paths that refuse before the
// record changes, and a write the record's directory refuses (gt-64y56r).
func TestReconcilerParkRecordRefusals(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		call func(string) error
	}{
		{"park without a reason", func(root string) error { return ParkDuty(root, "gc:gt", at, "") }},
		{"park without a failure time", func(root string) error { return ParkDuty(root, "gc:gt", time.Time{}, "why") }},
		{"park an unrecorded duty", func(root string) error { return ParkDuty(root, "no-such", at, "why") }},
		{"release an unrecorded duty", func(root string) error { return ReleaseDuty(root, "no-such") }},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			seedDutyRecord(t, root, at)
			if err := tc.call(root); err == nil {
				t.Error("call = nil, want an error")
			}
		})
	}

	t.Run("an unrecorded duty is no answer to parked", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		seedDutyRecord(t, root, at)
		if got, err := DutyParked(root, "no-such"); err == nil || got != nil {
			t.Errorf("DutyParked = %v, %v; want an error", got, err)
		}
	})

	t.Run("a write with the record file replaced by a directory is returned", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		seedDutyRecord(t, root, at)
		path := dutyStatePath(root)
		// Replace the record inside edit, after the read, so the write cannot land.
		err := updateDuty(root, "gc:gt", "park", func(*DutyRecord) {
			if rmErr := os.Remove(path); rmErr != nil {
				t.Fatalf("removing the record: %v", rmErr)
			}
			if mkErr := os.Mkdir(path, 0o755); mkErr != nil {
				t.Fatalf("making the blocker directory: %v", mkErr)
			}
		})
		if err == nil {
			t.Error("updateDuty with the record path a directory = nil, want an error")
		}
	})
}

// TestReconcilerParkRecordLocked: a park and a release that cannot take the
// record's lock each return the error and leave the record unchanged.
func TestReconcilerParkRecordLocked(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	seedDutyRecord(t, root, at)
	if err := ParkDuty(root, "gc:gt", at, "gc failed"); err != nil {
		t.Fatalf("seeding the park: %v", err)
	}
	lockPath := dutyStatePath(root) + ".lock"
	// The seed's write left a lock file; a self-link fails the open with ELOOP
	// for every uid, where a directory there opens and locks on macOS
	// (gt-t6jipa).
	if err := os.Remove(lockPath); err != nil {
		t.Fatalf("removing the lock file: %v", err)
	}
	if err := os.Symlink(lockPath, lockPath); err != nil {
		t.Fatalf("linking the lock path to itself: %v", err)
	}

	if err := ParkDuty(root, "backup", at, "backup failed"); err == nil {
		t.Error("ParkDuty with the lock unopenable = nil, want an error")
	}
	if err := ReleaseDuty(root, "gc:gt"); err == nil {
		t.Error("ReleaseDuty with the lock unopenable = nil, want an error")
	}

	if got, err := DutyParked(root, "gc:gt"); err != nil || got == nil || got.Reason != "gc failed" {
		t.Errorf("gc:gt after the refused calls = %+v, %v; want still parked for %q", got, err, "gc failed")
	}
	if got, err := DutyParked(root, "backup"); err != nil || got != nil {
		t.Errorf("backup after a refused park = %v, %v; want not parked", got, err)
	}
}
