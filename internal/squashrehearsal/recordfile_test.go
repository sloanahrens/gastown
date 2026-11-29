package squashrehearsal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSquashRehearseRecordFile holds OpenRecord to creating the record and its
// appending writer, and to refusing a path that exists or cannot be created.
func TestSquashRehearseRecordFile(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 29, 16, 32, 19, 123456789, time.UTC)
	dir := t.TempDir()
	path := filepath.Join(dir, "run.jsonl")
	write, closeRecord, err := OpenRecord(path, func() time.Time { return at })
	if err != nil {
		t.Fatalf("OpenRecord: %v", err)
	}
	for _, step := range []struct {
		kind string
		data any
	}{{"start", map[string]int{"rows": 3}}, {"end", nil}} {
		if err := write(step.kind, step.data); err != nil {
			t.Fatalf("write %s: %v", step.kind, err)
		}
	}
	if err := closeRecord(); err != nil {
		t.Fatalf("close: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	want := `{"at":"2026-11-29T16:32:19.123456789Z","kind":"start","data":{"rows":3}}` + "\n" +
		`{"at":"2026-11-29T16:32:19.123456789Z","kind":"end","data":null}` + "\n"
	if string(got) != want {
		t.Fatalf("record = %q, want %q", got, want)
	}
	if err := write("late", nil); err == nil || !strings.Contains(err.Error(), "write run record") {
		t.Fatalf("write after close = %v, want an error containing %q", err, "write run record")
	}
	existing := filepath.Join(dir, "taken.jsonl")
	if err := os.WriteFile(existing, []byte("keep\n"), 0o600); err != nil {
		t.Fatalf("seed existing file: %v", err)
	}
	for _, p := range []string{existing, filepath.Join(dir, "missing", "run.jsonl")} {
		if _, _, err := OpenRecord(p, func() time.Time { return at }); err == nil || !strings.Contains(err.Error(), "create run record") {
			t.Fatalf("OpenRecord(%s) = %v, want an error containing %q", p, err, "create run record")
		}
	}
	if got, err := os.ReadFile(existing); err != nil || string(got) != "keep\n" {
		t.Fatalf("existing file = %q, %v, want it unchanged at %q", got, err, "keep\n")
	}
}
