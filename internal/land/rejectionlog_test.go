package land

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRejectionsFileAppend(t *testing.T) {
	t.Parallel()
	f := &RejectionsFile{Path: filepath.Join(t.TempDir(), "landings", "rejections.jsonl")}
	if err := f.Append(RejectionRecord{BeadID: "gt-a", Rig: "gastown", Kind: "gate", Agent: "polecat", Branch: "b1", Head: "h1", At: time.Date(2026, 12, 24, 1, 2, 3, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	if err := f.Append(RejectionRecord{BeadID: "gt-b", Rig: "gastown", Kind: "review", Agent: "polecat", Branch: "b2", Head: "h2", At: time.Date(2026, 12, 24, 2, 2, 3, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	want := `{"bead":"gt-a","rig":"gastown","kind":"gate","agent":"polecat","branch":"b1","head":"h1","at":"2026-12-24T01:02:03Z"}` + "\n" +
		`{"bead":"gt-b","rig":"gastown","kind":"review","agent":"polecat","branch":"b2","head":"h2","at":"2026-12-24T02:02:03Z"}` + "\n"
	if raw, err := os.ReadFile(f.Path); err != nil || string(raw) != want {
		t.Fatalf("log = %q, err %v, want %q", raw, err, want)
	}
}

func TestRejectionsFileAppendRefusesUnencodableRecord(t *testing.T) {
	t.Parallel()
	f := &RejectionsFile{Path: filepath.Join(t.TempDir(), "landings", "rejections.jsonl")}
	if err := f.Append(RejectionRecord{At: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}); err == nil {
		t.Fatal("Append accepted a record that does not marshal")
	}
	if _, err := os.Stat(f.Path); !os.IsNotExist(err) {
		t.Errorf("failed Append wrote the log: stat err = %v", err)
	}
}

func TestTownRejectionsFilePath(t *testing.T) {
	t.Parallel()
	landingsDir := filepath.Join("/town", ".runtime", "landings")
	got := TownRejectionsFile("/town").Path
	if want := filepath.Join(landingsDir, "rejections", "rejections.jsonl"); got != want {
		t.Errorf("TownRejectionsFile path = %s, want %s", got, want)
	}
	if dir := filepath.Dir(got); filepath.Dir(dir) != landingsDir {
		t.Errorf("TownRejectionsFile parent = %s, want a subdirectory of %s", dir, landingsDir)
	}
}
