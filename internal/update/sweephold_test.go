package update

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type sweepFail struct{ writeErr, closeErr error }

func (f sweepFail) Write([]byte) (int, error) { return 0, f.writeErr }
func (f sweepFail) Close() error              { return f.closeErr }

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
	// A read-only town root cannot create the state directory.
	blocked := t.TempDir()
	if err := os.Chmod(blocked, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := WriteSweepHold(blocked, hold); err == nil {
		t.Error("WriteSweepHold in read-only town root = nil, want an error")
	}
	if err := os.Chmod(blocked, dirMode); err != nil {
		t.Fatal(err)
	}
	// An expired file in a read-only state directory cannot be removed.
	if err := os.WriteFile(path, old, fileMode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(Dir(town), 0o500); err != nil {
		t.Fatal(err)
	}
	if err := WriteSweepHold(town, hold); err == nil {
		t.Error("WriteSweepHold over expired in read-only dir = nil, want an error")
	}
	if err := os.Chmod(Dir(town), dirMode); err != nil {
		t.Fatal(err)
	}
	// A failing create, write or close returns its error and leaves no file.
	if err := writeSweepHoldFile(filepath.Join(t.TempDir(), "h"), []byte("{}"), func(string) (io.WriteCloser, error) {
		return nil, errors.New("no create")
	}); err == nil {
		t.Error("writeSweepHoldFile with failing create = nil, want an error")
	}
	for _, tc := range []sweepFail{{writeErr: errors.New("write failed")}, {closeErr: errors.New("close failed")}} {
		p := filepath.Join(t.TempDir(), sweepHoldFileName)
		err := writeSweepHoldFile(p, []byte("{}"), func(string) (io.WriteCloser, error) { return tc, nil })
		want := tc.writeErr
		if want == nil {
			want = tc.closeErr
		}
		if err == nil || !errors.Is(err, want) {
			t.Errorf("writeSweepHoldFile(%+v) = %v, want %v", tc, err, want)
		}
		if _, serr := os.Stat(p); !errors.Is(serr, os.ErrNotExist) {
			t.Errorf("failing write left %s: %v", p, serr)
		}
	}
}
