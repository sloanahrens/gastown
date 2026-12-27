package update

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

// TestSweepHold holds that a sweep hold round-trips, ends at Until, overwrites
// an expired hold, and every refused write leaves the file as it was.
func TestSweepHold(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Add(-time.Minute)
	hold := SweepHold{Reason: "upgrade", Owner: "operator", Since: now, Until: now.Add(time.Hour)}
	town := t.TempDir()
	if _, ok, err := ReadSweepHold(town, now); err != nil || ok {
		t.Fatalf("ReadSweepHold(absent) = (_, %v, %v), want absent", ok, err)
	}
	if ok, err := RemoveSweepHold(town); err != nil || ok {
		t.Fatalf("RemoveSweepHold(none) = (%v, %v), want (false, nil)", ok, err)
	}
	path := filepath.Join(Dir(town), sweepHoldFileName)
	if err := os.MkdirAll(Dir(town), dirMode); err != nil {
		t.Fatal(err)
	}
	old, _ := json.Marshal(SweepHold{Reason: "old", Owner: "old", Since: now.Add(-2 * time.Hour), Until: now.Add(-time.Hour)})
	if err := os.WriteFile(path, old, fileMode); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ReadSweepHold(town, now); err != nil || ok {
		t.Fatalf("ReadSweepHold(expired) = (_, %v, %v), want absent", ok, err)
	}
	if err := WriteSweepHold(town, hold); err != nil {
		t.Fatalf("WriteSweepHold over expired: %v", err)
	}
	got, ok, err := ReadSweepHold(town, hold.Until.Add(-time.Nanosecond))
	if err != nil || !ok || got != hold {
		t.Fatalf("ReadSweepHold before Until = (%+v, %v, %v), want %+v", got, ok, err, hold)
	}
	if _, ok, err := ReadSweepHold(town, hold.Until); err != nil || ok {
		t.Fatalf("ReadSweepHold(at Until) = (_, %v, %v), want absent", ok, err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct {
		name string
		h    SweepHold
	}{
		{"empty owner", SweepHold{Reason: "r", Owner: " ", Since: now, Until: now.Add(time.Hour)}},
		{"empty reason", SweepHold{Reason: "", Owner: "operator", Since: now, Until: now.Add(time.Hour)}},
		{"Until at Since", SweepHold{Reason: "r", Owner: "operator", Since: now, Until: now}},
		{"Until before Since", SweepHold{Reason: "r", Owner: "operator", Since: now, Until: now.Add(-time.Hour)}},
		{"already past", SweepHold{Reason: "r", Owner: "operator", Since: now.Add(-3 * time.Hour), Until: now.Add(-time.Hour)}},
		{"over 4h", SweepHold{Reason: "r", Owner: "operator", Since: now, Until: now.Add(SweepHoldMax + time.Nanosecond)}},
		{"second hold", SweepHold{Reason: "r", Owner: "other", Since: now, Until: now.Add(time.Hour)}},
		{"same owner", SweepHold{Reason: "r", Owner: "operator", Since: now, Until: now.Add(time.Hour)}},
		{"unencodable", SweepHold{Reason: "r", Owner: "operator", Since: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), Until: time.Date(10000, 1, 1, 1, 0, 0, 0, time.UTC)}},
	} {
		if err := WriteSweepHold(town, bad.h); err == nil {
			t.Errorf("WriteSweepHold(%s) = nil, want refusal", bad.name)
		}
		if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
			t.Errorf("refused write (%s) changed the file: %q, %v", bad.name, after, err)
		}
	}
	if ok, err := RemoveSweepHold(town); err != nil || !ok {
		t.Fatalf("RemoveSweepHold = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := RemoveSweepHold(town); err != nil || ok {
		t.Fatalf("RemoveSweepHold again = (%v, %v), want (false, nil)", ok, err)
	}
	if _, ok, err := ReadSweepHold(town, now); err != nil || ok {
		t.Fatalf("ReadSweepHold(after remove) = (_, %v, %v), want absent", ok, err)
	}
	// A broken file refuses writes and keeps its bytes.
	broken := t.TempDir()
	if err := os.MkdirAll(Dir(broken), dirMode); err != nil {
		t.Fatal(err)
	}
	bp := filepath.Join(Dir(broken), sweepHoldFileName)
	if err := os.WriteFile(bp, []byte("{not json"), fileMode); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadSweepHold(broken, now); err == nil {
		t.Error("ReadSweepHold(broken) = nil, want an error")
	}
	if err := WriteSweepHold(broken, hold); err == nil {
		t.Error("WriteSweepHold(broken) = nil, want a refusal")
	}
	if got, _ := os.ReadFile(bp); string(got) != "{not json" {
		t.Errorf("refused write changed the broken file to %q", got)
	}
	// An unreadable hold file errors on read, write and remove.
	unreadable := t.TempDir()
	if err := os.MkdirAll(filepath.Join(Dir(unreadable), sweepHoldFileName, "child"), dirMode); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadSweepHold(unreadable, now); err == nil {
		t.Error("ReadSweepHold(unreadable) = nil, want an error")
	}
	if err := WriteSweepHold(unreadable, hold); err == nil {
		t.Error("WriteSweepHold(unreadable) = nil, want a refusal")
	}
	if _, err := RemoveSweepHold(unreadable); err == nil {
		t.Error("RemoveSweepHold(non-empty dir) = nil, want an error")
	}
	// A regular file where the state directory belongs refuses write and remove.
	blocked := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(Dir(blocked)), dirMode); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Dir(blocked), []byte("x"), fileMode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(Dir(blocked)) })
	if err := WriteSweepHold(blocked, hold); err == nil {
		t.Error("WriteSweepHold with a file at the state directory = nil, want an error")
	}
	if ok, err := RemoveSweepHold(blocked); err == nil || ok {
		t.Errorf("RemoveSweepHold with a file at the state directory = (%v, %v), want an error", ok, err)
	}
}

// TestSweepHoldBound holds that ReadSweepHold caps Until at Since plus
// SweepHoldMax, and bounds an unparseable file by its modification time.
func TestSweepHoldBound(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	end := since.Add(SweepHoldMax)
	newTown := func(content string) string {
		dir := t.TempDir()
		if err := os.MkdirAll(Dir(dir), dirMode); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(Dir(dir), sweepHoldFileName), []byte(content), fileMode); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	data, err := json.Marshal(SweepHold{Reason: "r", Owner: "operator", Since: since, Until: since.Add(72 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	town := newTown(string(data))
	got, ok, err := ReadSweepHold(town, since.Add(time.Minute))
	if err != nil || !ok || !got.Until.Equal(end) {
		t.Fatalf("ReadSweepHold(overlong) = (%+v, %v, %v), want held until %s", got, ok, err, end)
	}
	if _, ok, err := ReadSweepHold(town, end); err != nil || ok {
		t.Fatalf("ReadSweepHold(overlong, at capped end) = (_, %v, %v), want absent", ok, err)
	}
	broken := newTown("{not json")
	mod := time.Now().UTC().Add(-SweepHoldMax - time.Minute)
	if err := os.Chtimes(filepath.Join(Dir(broken), sweepHoldFileName), mod, mod); err != nil {
		t.Fatal(err)
	}
	bend := mod.Add(SweepHoldMax)
	got, ok, err = ReadSweepHold(broken, bend.Add(-time.Second))
	if err == nil || !ok || !got.Since.Equal(mod) || !got.Until.Equal(bend) {
		t.Fatalf("ReadSweepHold(broken, before bound) = (%+v, %v, %v), want error and held from %s until %s", got, ok, err, mod, bend)
	}
	if _, ok, err := ReadSweepHold(broken, bend); err == nil || ok {
		t.Fatalf("ReadSweepHold(broken, at bound) = (_, %v, %v), want error and absent", ok, err)
	}
	now := time.Now().UTC()
	hold := SweepHold{Reason: "upgrade", Owner: "operator", Since: now, Until: now.Add(time.Hour)}
	if err := WriteSweepHold(broken, hold); err != nil {
		t.Fatalf("WriteSweepHold(broken, past bound) = %v, want overwrite", err)
	}
	if got, ok, err := ReadSweepHold(broken, time.Now().UTC()); err != nil || !ok || got.Reason != hold.Reason {
		t.Fatalf("ReadSweepHold(after overwrite) = (%+v, %v, %v), want the new hold", got, ok, err)
	}
	// A path whose modification time cannot be read is an error and absent,
	// and a write is refused without touching it.
	loop := newTown("")
	loopPath := filepath.Join(Dir(loop), sweepHoldFileName)
	if err := os.Remove(loopPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sweepHoldFileName, loopPath); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ReadSweepHold(loop, now); err == nil || ok {
		t.Fatalf("ReadSweepHold(stat fails) = (_, %v, %v), want error and absent", ok, err)
	}
	if err := WriteSweepHold(loop, hold); err == nil {
		t.Fatal("WriteSweepHold(stat fails) = nil, want an error")
	}
	if target, err := os.Readlink(loopPath); err != nil || target != sweepHoldFileName {
		t.Errorf("WriteSweepHold(stat fails) left target %q, %v, want the symlink unchanged", target, err)
	}
}

// TestSweepHoldWriteFailure holds that a failed file write returns the error,
// leaves an expired hold unchanged, and releases the lock for the next write.
func TestSweepHoldWriteFailure(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Add(-time.Minute)
	hold := SweepHold{Reason: "upgrade", Owner: "operator", Since: now, Until: now.Add(time.Hour)}
	town := t.TempDir()
	if err := os.MkdirAll(Dir(town), dirMode); err != nil {
		t.Fatal(err)
	}
	old, err := json.Marshal(SweepHold{Reason: "old", Owner: "old", Since: now.Add(-2 * time.Hour), Until: now.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(Dir(town), sweepHoldFileName)
	if err := os.WriteFile(path, old, fileMode); err != nil {
		t.Fatal(err)
	}
	writeErr := errors.New("write failed")
	err = writeSweepHold(town, hold, func(string, []byte, os.FileMode) error { return writeErr }, lockSweepHold)
	if !errors.Is(err, writeErr) {
		t.Fatalf("writeSweepHold with a failing write = %v, want error wrapping %v", err, writeErr)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(old) {
		t.Errorf("a failed write changed the expired hold: %q, %v", got, err)
	}
	if err := WriteSweepHold(town, hold); err != nil {
		t.Fatalf("WriteSweepHold after a failed write = %v, want the lock released", err)
	}
}

// TestSweepHoldLocked holds that a write and a remove are refused while
// sweep-hold.lock is held, leaving an expired hold file unchanged.
func TestSweepHoldLocked(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Add(-time.Minute)
	hold := SweepHold{Reason: "upgrade", Owner: "operator", Since: now, Until: now.Add(time.Hour)}
	town := t.TempDir()
	if err := os.MkdirAll(Dir(town), dirMode); err != nil {
		t.Fatal(err)
	}
	old, err := json.Marshal(SweepHold{Reason: "old", Owner: "old", Since: now.Add(-2 * time.Hour), Until: now.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(Dir(town), sweepHoldFileName)
	if err := os.WriteFile(path, old, fileMode); err != nil {
		t.Fatal(err)
	}
	fl := flock.New(filepath.Join(Dir(town), sweepHoldLockName))
	ok, err := fl.TryLock()
	if err != nil || !ok {
		t.Fatalf("TryLock on %s = (%v, %v), want the lock", sweepHoldLockName, ok, err)
	}
	t.Cleanup(func() { _ = fl.Unlock() })
	if err := WriteSweepHold(town, hold); !errors.Is(err, ErrSweepHoldLocked) {
		t.Errorf("WriteSweepHold while locked = %v, want ErrSweepHoldLocked", err)
	}
	if ok, err := RemoveSweepHold(town); !errors.Is(err, ErrSweepHoldLocked) || ok {
		t.Errorf("RemoveSweepHold while locked = (%v, %v), want (false, ErrSweepHoldLocked)", ok, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(old) {
		t.Errorf("a refused write or remove changed the expired hold: %q, %v", got, err)
	}
	if err := fl.Unlock(); err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	if err := WriteSweepHold(town, hold); err != nil {
		t.Fatalf("WriteSweepHold after unlock = %v, want it to succeed", err)
	}
}

// TestSweepHoldLockError holds that a write and a remove given a lock that
// fails return that error and leave the hold file unchanged, and that the
// failed lock never reaches the file write.
func TestSweepHoldLockError(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Add(-time.Minute)
	hold := SweepHold{Reason: "upgrade", Owner: "operator", Since: now, Until: now.Add(time.Hour)}
	town := t.TempDir()
	if err := os.MkdirAll(Dir(town), dirMode); err != nil {
		t.Fatal(err)
	}
	old, err := json.Marshal(SweepHold{Reason: "old", Owner: "old", Since: now.Add(-2 * time.Hour), Until: now.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(Dir(town), sweepHoldFileName)
	if err := os.WriteFile(path, old, fileMode); err != nil {
		t.Fatal(err)
	}
	lockErr := errors.New("lock failed")
	failLock := func(string) (func(), error) { return nil, lockErr }
	writes := 0
	countWrite := func(string, []byte, os.FileMode) error {
		writes++
		return nil
	}
	if err := writeSweepHold(town, hold, countWrite, failLock); !errors.Is(err, lockErr) {
		t.Fatalf("writeSweepHold with a failing lock = %v, want error wrapping %v", err, lockErr)
	}
	if ok, err := removeSweepHold(town, failLock); !errors.Is(err, lockErr) || ok {
		t.Fatalf("removeSweepHold with a failing lock = (%v, %v), want (false, %v)", ok, err, lockErr)
	}
	if writes != 0 {
		t.Errorf("a failing lock reached the file write %d times, want 0", writes)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(old) {
		t.Errorf("a failing lock changed the hold file: %q, %v", got, err)
	}
}
