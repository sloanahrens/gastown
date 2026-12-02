package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAppendDindCgroupDeltas(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	if err := appendDindCgroup(dir, at, dindCgroup{UsageUS: 100, ThrottledUS: 10, NrThrottled: 1}); err != nil {
		t.Fatalf("first append: %v", err)
	}
	peak := int64(4096)
	if err := appendDindCgroup(dir, at.Add(time.Minute), dindCgroup{UsageUS: 250, ThrottledUS: 15, NrThrottled: 4, MemoryPeak: &peak}); err != nil {
		t.Fatalf("second append: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "dind-cgroup.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"time":"2026-12-02T09:00:00Z","usage_usec":100,"throttled_usec":10,"nr_throttled":1,"delta_usage_usec":0,"delta_throttled_usec":0,"delta_nr_throttled":0}
{"time":"2026-12-02T09:01:00Z","usage_usec":250,"throttled_usec":15,"nr_throttled":4,"memory_peak":4096,"delta_usage_usec":150,"delta_throttled_usec":5,"delta_nr_throttled":3}
`
	if string(got) != want {
		t.Errorf("file:\n%s\nwant:\n%s", got, want)
	}
}

func TestDindCgroupMemoryFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	current, maxEvents, oomKill := int64(5), int64(6), int64(7)
	if err := appendDindCgroup(dir, at, dindCgroup{UsageUS: 100, ThrottledUS: 10, NrThrottled: 1, MemoryCurrent: &current, MemoryMaxEvents: &maxEvents, OOMKill: &oomKill}); err != nil {
		t.Fatalf("first append: %v", err)
	}
	if err := appendDindCgroup(dir, at.Add(time.Minute), dindCgroup{UsageUS: 250, ThrottledUS: 15, NrThrottled: 4}); err != nil {
		t.Fatalf("second append: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "dind-cgroup.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"time":"2026-12-02T09:00:00Z","usage_usec":100,"throttled_usec":10,"nr_throttled":1,"memory_current":5,"memory_events_max":6,"oom_kill":7,"delta_usage_usec":0,"delta_throttled_usec":0,"delta_nr_throttled":0}
{"time":"2026-12-02T09:01:00Z","usage_usec":250,"throttled_usec":15,"nr_throttled":4,"delta_usage_usec":150,"delta_throttled_usec":5,"delta_nr_throttled":3}
`
	if string(got) != want {
		t.Errorf("file:\n%s\nwant:\n%s", got, want)
	}
}

func TestAppendDindCgroupNoBaseline(t *testing.T) {
	t.Parallel()
	const line = `{"time":"2026-12-02T09:00:00Z","usage_usec":100,"throttled_usec":10,"nr_throttled":1,"delta_usage_usec":0,"delta_throttled_usec":0,"delta_nr_throttled":0}` + "\n"
	tests := []struct {
		name  string
		seed  string
		write bool
		keep  string
	}{
		{name: "missing", write: false},
		{name: "zero-byte", seed: "", write: true},
		{name: "whitespace-only", seed: "  \n\t\n", write: true, keep: "  \n\t\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, "dind-cgroup.jsonl")
			if tc.write {
				if err := os.WriteFile(path, []byte(tc.seed), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
			if err := appendDindCgroup(dir, at, dindCgroup{UsageUS: 100, ThrottledUS: 10, NrThrottled: 1}); err != nil {
				t.Fatalf("append: %v", err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if want := tc.keep + line; string(got) != want {
				t.Errorf("file = %q, want %q", got, want)
			}
		})
	}
}

func TestAppendDindCgroupBadFirstLine(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		line string
	}{
		{name: "not-json", line: `{bad`},
		{name: "null", line: `null`},
		{name: "number", line: `123`},
		{name: "empty-object", line: `{}`},
		{name: "missing-throttled", line: `{"usage_usec":5,"nr_throttled":0}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, "dind-cgroup.jsonl")
			bad := tc.line + "\n"
			if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := appendDindCgroup(dir, time.Unix(0, 0), dindCgroup{UsageUS: 1}); err == nil {
				t.Fatal("append over a bad first line returned nil error")
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != bad {
				t.Fatalf("file after refusal = %q, %v; want %q", got, err, bad)
			}
		})
	}
}

func TestAppendDindCgroupRefusals(t *testing.T) {
	t.Parallel()
	if err := appendDindCgroup(filepath.Join(t.TempDir(), "missing"), time.Unix(0, 0), dindCgroup{}); err == nil {
		t.Error("append into a missing dir returned nil error")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "dind-cgroup.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := appendDindCgroup(dir, time.Unix(0, 0), dindCgroup{}); err == nil {
		t.Error("append over an unreadable first line returned nil error")
	}
}
