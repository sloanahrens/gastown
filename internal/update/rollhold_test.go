package update

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRollHoldRecord holds that the roll hold round-trips through
// roll-hold.json, is exclusive, refuses bad records, fails closed on a damaged
// file, and answers absent without an error.
func TestRollHoldRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	want := RollHold{
		Reason: "deployer sitting",
		Owner:  "operator",
		Since:  time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC),
	}

	if got, ok, err := ReadRollHold(town); err != nil || ok {
		t.Fatalf("ReadRollHold absent = (%+v, %v, %v), want (RollHold{}, false, nil)", got, ok, err)
	}
	if ok, err := RemoveRollHold(town); err != nil || ok {
		t.Fatalf("RemoveRollHold of none = (%v, %v), want (false, nil)", ok, err)
	}

	if err := WriteRollHold(town, want); err != nil {
		t.Fatalf("WriteRollHold: %v", err)
	}
	if _, err := os.Stat(filepath.Join(Dir(town), "roll-hold.json")); err != nil {
		t.Errorf("roll-hold.json is not in the update state directory: %v", err)
	}
	got, ok, err := ReadRollHold(town)
	if err != nil || !ok {
		t.Fatalf("ReadRollHold = (%+v, %v, %v), want the record present", got, ok, err)
	}
	if got.Reason != want.Reason || got.Owner != want.Owner || !got.Since.Equal(want.Since) {
		t.Errorf("ReadRollHold = %+v, want %+v", got, want)
	}

	if err := WriteRollHold(town, RollHold{Reason: "second", Owner: "other", Since: want.Since}); err == nil {
		t.Error("a second WriteRollHold returned nil, want a refusal")
	}
	if got, _, err := ReadRollHold(town); err != nil || got.Reason != want.Reason {
		t.Errorf("a refused write changed the hold: (%+v, %v)", got, err)
	}

	for _, bad := range []RollHold{
		{Reason: "", Owner: "operator", Since: want.Since},
		{Reason: "deployer sitting", Owner: "", Since: want.Since},
		{Reason: "unencodable", Owner: "operator", Since: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		if err := WriteRollHold(t.TempDir(), bad); err == nil {
			t.Errorf("WriteRollHold(%+v) returned nil, want a refusal", bad)
		}
	}

	garbled := t.TempDir()
	if err := os.MkdirAll(Dir(garbled), dirMode); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(Dir(garbled), "roll-hold.json"), []byte("{not json"), fileMode); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadRollHold(garbled); err == nil {
		t.Error("ReadRollHold of a garbled file returned nil error, want a read error")
	}

	unreadable := t.TempDir()
	if err := os.MkdirAll(filepath.Join(Dir(unreadable), "roll-hold.json", "child"), dirMode); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadRollHold(unreadable); err == nil {
		t.Error("ReadRollHold of an unreadable file returned nil error, want a read error")
	}

	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), fileMode); err != nil {
		t.Fatal(err)
	}
	if err := WriteRollHold(blocker, want); err == nil {
		t.Error("WriteRollHold under a file returned nil error, want a directory error")
	}

	if _, err := RemoveRollHold(unreadable); err == nil {
		t.Error("RemoveRollHold of a non-empty directory returned nil error, want a removal error")
	}
	if ok, err := RemoveRollHold(town); err != nil || !ok {
		t.Fatalf("RemoveRollHold = (%v, %v), want (true, nil)", ok, err)
	}
	if _, ok, err := ReadRollHold(town); err != nil || ok {
		t.Errorf("ReadRollHold after Remove = (_, %v, %v), want (false, nil)", ok, err)
	}
}
