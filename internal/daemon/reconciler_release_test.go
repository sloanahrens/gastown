package daemon

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// seedRelease writes the two-duty record at at and parks each duty in parked at
// its time, so every release row starts from the same record.
func seedRelease(t *testing.T, root string, at time.Time, parked map[string]time.Time) {
	t.Helper()
	obs := []reconcile.Observation{{Duty: "backup", Verdict: reconcile.VerdictOK}, {Duty: "gc:gt", Verdict: reconcile.VerdictOK}}
	if err := WriteDutyState(root, at, obs, nil); err != nil {
		t.Fatalf("seed the duty record: %v", err)
	}
	for duty, since := range parked {
		if err := ParkDuty(root, duty, since, duty+" failed"); err != nil {
			t.Fatalf("park %s: %v", duty, err)
		}
	}
}

// ackRelease acknowledges duty's duty-failed item at at, as gt attention does.
func ackRelease(t *testing.T, root, duty string, at time.Time) {
	t.Helper()
	if err := attention.Acknowledge(root, dutyFailedKey(duty), at); err != nil {
		t.Fatalf("ack %s: %v", duty, err)
	}
}

// assertParked fails unless duty's park is present or absent as wantParked says.
func assertParked(t *testing.T, root, duty string, wantParked bool) {
	t.Helper()
	got, err := DutyParked(root, duty)
	if err != nil {
		t.Fatalf("DutyParked(%s) = %v", duty, err)
	}
	if wantParked && got == nil {
		t.Errorf("%s was released, want it parked", duty)
	}
	if !wantParked && got != nil {
		t.Errorf("%s is parked, want it released", duty)
	}
}

// TestReconcilerParkReleaseByAck: an ack after the park releases that duty and
// leaves another parked duty alone.
func TestReconcilerParkReleaseByAck(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	parkAt := now.Add(-time.Hour)
	root := t.TempDir()
	seedRelease(t, root, now, map[string]time.Time{"backup": parkAt, "gc:gt": parkAt})
	ackRelease(t, root, "gc:gt", parkAt.Add(time.Minute))
	if err := (&Daemon{config: &Config{TownRoot: root}}).releaseAckedDuties(); err != nil {
		t.Fatalf("releaseAckedDuties = %v, want no error", err)
	}
	assertParked(t, root, "gc:gt", false)
	assertParked(t, root, "backup", true)
}

// TestReconcilerParkReleaseKeeps: a park stays parked with no ack, an ack older
// than the park, an ack of another duty, an ack exactly at the park's Since, and
// a park 48 hours old with no ack.
func TestReconcilerParkReleaseKeeps(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	parkAt := now.Add(-time.Hour)
	for _, tc := range []struct {
		name string
		at   time.Time
		acks map[string]time.Time // duty to ack, and when
	}{
		{"no ack", parkAt, nil},
		{"an ack older than the park", parkAt, map[string]time.Time{"gc:gt": parkAt.Add(-time.Minute)}},
		{"an ack of another duty", parkAt, map[string]time.Time{"backup": parkAt.Add(time.Minute)}},
		{"an ack exactly at the park's Since", parkAt, map[string]time.Time{"gc:gt": parkAt}},
		{"a park 48 hours old with no ack", now.Add(-48 * time.Hour), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			seedRelease(t, root, now, map[string]time.Time{"gc:gt": tc.at})
			for duty, at := range tc.acks {
				ackRelease(t, root, duty, at)
			}
			if err := (&Daemon{config: &Config{TownRoot: root}}).releaseAckedDuties(); err != nil {
				t.Fatalf("releaseAckedDuties = %v, want no error", err)
			}
			assertParked(t, root, "gc:gt", true)
		})
	}
}

// TestReconcilerParkReleaseFails: an unreadable record, an unreadable acks
// file, an empty town root and a failed release each return an error, release
// nothing, and a failed release leaves every duty parked.
func TestReconcilerParkReleaseFails(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	parkAt := now.Add(-time.Hour)

	t.Run("an unreadable record releases nothing and is returned", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		seedRelease(t, root, now, map[string]time.Time{"gc:gt": parkAt})
		ackRelease(t, root, "gc:gt", parkAt.Add(time.Minute))
		if err := os.WriteFile(dutyStatePath(root), []byte("{not a record"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := (&Daemon{config: &Config{TownRoot: root}}).releaseAckedDuties(); err == nil {
			t.Fatal("releaseAckedDuties on a corrupt record = nil, want the read failure")
		}
	})

	t.Run("an unreadable acks file releases nothing and is returned", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		seedRelease(t, root, now, map[string]time.Time{"gc:gt": parkAt})
		ackRelease(t, root, "gc:gt", parkAt.Add(time.Minute))
		if err := os.WriteFile(attention.AcksPath(root), []byte("{not acks"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := (&Daemon{config: &Config{TownRoot: root}}).releaseAckedDuties(); err == nil {
			t.Fatal("releaseAckedDuties on a corrupt acks file = nil, want the read failure")
		}
		assertParked(t, root, "gc:gt", true)
	})

	t.Run("an empty town root is refused before any read", func(t *testing.T) {
		t.Parallel()
		for _, d := range []*Daemon{{}, {config: &Config{}}} {
			if err := d.releaseAckedDuties(); err == nil {
				t.Error("releaseAckedDuties with no town root = nil, want an error")
			}
		}
	})

	t.Run("a failed release names each duty and leaves every park in place", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		seedRelease(t, root, now, map[string]time.Time{"backup": parkAt, "gc:gt": parkAt})
		ackRelease(t, root, "backup", parkAt.Add(time.Minute))
		ackRelease(t, root, "gc:gt", parkAt.Add(time.Minute))
		// A self-link fails the lock open with ELOOP for every uid, where a
		// directory there opens and locks on macOS (gt-t6jipa).
		lockPath := dutyStatePath(root) + ".lock"
		if err := os.Remove(lockPath); err != nil {
			t.Fatalf("removing the lock file: %v", err)
		}
		if err := os.Symlink(lockPath, lockPath); err != nil {
			t.Fatalf("linking the lock path to itself: %v", err)
		}
		err := (&Daemon{config: &Config{TownRoot: root}}).releaseAckedDuties()
		if err == nil {
			t.Fatal("releaseAckedDuties with the lock unopenable = nil, want both release failures")
		}
		for _, duty := range []string{"backup", "gc:gt"} {
			if !strings.Contains(err.Error(), duty) {
				t.Errorf("error = %q, want it to name %q", err, duty)
			}
			assertParked(t, root, duty, true)
		}
	})
}

// TestReconcilerParkReleaseParkedAt: the conditional release clears a park
// equal to since, leaves a newer one, and leaves a running duty running.
func TestReconcilerParkReleaseParkedAt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	parkAt := now.Add(-time.Hour)
	for _, tc := range []struct {
		name       string
		duty       string
		since      time.Time
		wantParked bool
	}{
		{"a park equal to since is released", "gc:gt", parkAt, false},
		{"a park newer than since stays", "gc:gt", parkAt.Add(-time.Minute), true},
		{"a running duty stays running", "backup", parkAt, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			seedRelease(t, root, now, map[string]time.Time{"gc:gt": parkAt})
			if err := releaseDutyParkedAt(root, tc.duty, tc.since); err != nil {
				t.Fatalf("releaseDutyParkedAt = %v, want no error", err)
			}
			assertParked(t, root, tc.duty, tc.wantParked)
		})
	}
}
