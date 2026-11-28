package daemon

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/reconcile"
)

// TestDutyStateUpdateHoldsLock: edit runs under the record's lock; the call
// releases it after either outcome, and a refused edit writes nothing.
func TestDutyStateUpdateHoldsLock(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	rival := flock.New(dutyStatePath(town) + ".lock")
	held := func() {
		if ok, err := rival.TryLock(); err != nil || ok {
			t.Errorf("TryLock inside edit = %v, %v; want false with no error", ok, err)
		}
	}
	refused := errors.New("edit refused")
	if err := updateDutyState(town, func(DutyState, error) (DutyState, error) { held(); return DutyState{}, refused }); !errors.Is(err, refused) {
		t.Fatalf("updateDutyState with a refused edit = %v, want the edit error", err)
	}
	if _, err := ReadDutyState(town); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ReadDutyState after a refused edit = %v, want fs.ErrNotExist", err)
	}
	if ok, err := rival.TryLock(); err != nil || !ok {
		t.Errorf("TryLock after a refused edit = %v, %v; want true", ok, err)
	}
	_ = rival.Unlock()
	if err := updateDutyState(town, func(DutyState, error) (DutyState, error) { held(); return DutyState{}, nil }); err != nil {
		t.Fatalf("updateDutyState = %v, want no error", err)
	}
	if ok, err := rival.TryLock(); err != nil || !ok {
		t.Errorf("TryLock after a successful edit = %v, %v; want true", ok, err)
	}
	_ = rival.Unlock()
}

// TestDutyStateUpdateErrors: a read error reaches edit; a lock or write failure
// returns, names the record path, and runs no edit.
func TestDutyStateUpdateErrors(t *testing.T) {
	t.Parallel()
	t.Run("an absent record reaches edit as fs.ErrNotExist", func(t *testing.T) {
		t.Parallel()
		var readErr error
		err := updateDutyState(t.TempDir(), func(prior DutyState, err error) (DutyState, error) {
			readErr = err
			return prior, nil
		})
		if err != nil || !errors.Is(readErr, fs.ErrNotExist) {
			t.Errorf("updateDutyState = %v, edit's read error = %v; want no error wrapping fs.ErrNotExist", err, readErr)
		}
	})
	t.Run("a record path that is a directory returns the write error", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		path := dutyStatePath(town)
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		err := updateDutyState(town, func(DutyState, error) (DutyState, error) { return DutyState{}, nil })
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("updateDutyState onto a directory = %v, want an error naming %s", err, path)
		}
	})
	refuses := func(t *testing.T, town string) {
		t.Helper()
		called := false
		err := updateDutyState(town, func(DutyState, error) (DutyState, error) {
			called = true
			return DutyState{}, nil
		})
		if err == nil || called || !strings.Contains(err.Error(), dutyStatePath(town)) {
			t.Fatalf("updateDutyState = %v, edit called = %v; want an error naming the record and no edit", err, called)
		}
	}
	t.Run("a lock that cannot be taken refuses before edit", func(t *testing.T) {
		t.Parallel()
		refuses(t, "")
		town := t.TempDir()
		lockPath := dutyStatePath(town) + ".lock"
		if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
			t.Fatal(err)
		}
		// A self-link fails the open with ELOOP for every uid; a directory
		// there opens and locks on macOS (gt-t6jipa).
		if err := os.Symlink(lockPath, lockPath); err != nil {
			t.Fatal(err)
		}
		refuses(t, town)
	})
}

// TestDutyStateUpdateWritesEdit: edit sees the record as stored, and the record
// read after the call is the one edit returned.
func TestDutyStateUpdateWritesEdit(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	seededAt := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	seeded := DutyState{At: seededAt, Duties: []DutyRecord{
		{Name: "backup", Verdict: reconcile.VerdictOK, LastGood: seededAt.Add(-90 * time.Second), AgeSeconds: 90, LimitSeconds: 600},
	}}
	if err := atomicfile.EnsureDirAndWriteJSON(dutyStatePath(town), seeded); err != nil {
		t.Fatalf("seeding the record: %v", err)
	}
	next := DutyState{At: seededAt.Add(time.Hour), Duties: []DutyRecord{{Name: "gc", Verdict: reconcile.VerdictOverdue}}}
	err := updateDutyState(town, func(prior DutyState, readErr error) (DutyState, error) {
		if readErr != nil || !prior.At.Equal(seeded.At) || !reflect.DeepEqual(prior.Duties, seeded.Duties) {
			t.Errorf("edit got %+v, %v; want the seeded record with no read error", prior, readErr)
		}
		return next, nil
	})
	if err != nil {
		t.Fatalf("updateDutyState = %v, want no error", err)
	}
	got, err := ReadDutyState(town)
	if err != nil || !got.At.Equal(next.At) || !reflect.DeepEqual(got.Duties, next.Duties) {
		t.Errorf("record after update = %+v, %v; want edit's %+v", got, err, next)
	}
}
