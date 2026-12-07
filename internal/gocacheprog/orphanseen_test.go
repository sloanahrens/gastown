package gocacheprog

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func firstSeenAt(n int) time.Time {
	return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Add(time.Duration(n) * time.Second)
}

func TestFirstSeenRoundTripKeepsTimes(t *testing.T) {
	t.Parallel()
	// Nanoseconds in a non-UTC zone must come back as the same instant.
	precise := time.Date(2026, 1, 2, 12, 0, 0, 123456789, time.FixedZone("east", 9*3600))
	want := map[string]time.Time{"aa": precise, "bb": firstSeenAt(1), "0f": firstSeenAt(2)}
	path := filepath.Join(t.TempDir(), "seen.jsonl")
	must(t, WriteFirstSeen(path, want))
	got, err := ReadFirstSeen(path)
	must(t, err)
	if !maps.EqualFunc(got, want, time.Time.Equal) {
		t.Errorf("read = %v, want %v", got, want)
	}
}

func TestFirstSeenMissingFileIsEmpty(t *testing.T) {
	t.Parallel()
	got, err := ReadFirstSeen(filepath.Join(t.TempDir(), "seen.jsonl"))
	must(t, err)
	if got == nil || len(got) != 0 {
		t.Errorf("map = %v, want empty", got)
	}
}

func TestFirstSeenDropsBadLinesAndKeepsGoodOnes(t *testing.T) {
	t.Parallel()
	const good = `{"id":"aa","seen":"2026-01-02T03:04:05Z"}` + "\n"
	const other = `{"id":"bb","seen":"2026-01-02T03:04:06Z"}` + "\n"
	want := map[string]time.Time{"aa": firstSeenAt(0), "bb": firstSeenAt(1)}
	for name, bad := range map[string]string{
		"not JSON":       "not json\n",
		"a blank line":   "\n",
		"a cut-off line": `{"id":"cc","seen":"2026-01-02T03:04:05Z"` + "\n",
		"a non-hex id":   `{"id":"zz","seen":"2026-01-02T03:04:05Z"}` + "\n",
		"an empty id":    `{"id":"","seen":"2026-01-02T03:04:05Z"}` + "\n",
		"no time":        `{"id":"cc"}` + "\n",
		"a bad time":     `{"id":"cc","seen":"yesterday"}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "seen.jsonl")
			must(t, os.WriteFile(path, []byte(good+bad+other), 0o644))
			got, err := ReadFirstSeen(path)
			must(t, err)
			if !maps.EqualFunc(got, want, time.Time.Equal) {
				t.Errorf("map = %v, want %v", got, want)
			}
		})
	}
}

func TestFirstSeenReadReturnsItsError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	asFile := filepath.Join(dir, "a-file")
	must(t, os.WriteFile(asFile, nil, 0o644))
	for _, path := range []string{dir, filepath.Join(asFile, "seen.jsonl")} {
		if _, err := ReadFirstSeen(path); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("error = %v, want an error naming %s", err, path)
		}
	}
}

func TestFirstSeenWriteReturnsItsError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cases := []struct {
		name string
		path string
		seen map[string]time.Time
	}{
		{"a missing directory", filepath.Join(dir, "missing", "seen.jsonl"), map[string]time.Time{"aa": firstSeenAt(0)}},
		// Year 10000 has no JSON encoding.
		{"an unencodable time", filepath.Join(dir, "a.jsonl"), map[string]time.Time{"aa": time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}},
		{"a non-hex id", filepath.Join(dir, "b.jsonl"), map[string]time.Time{"zz": firstSeenAt(0)}},
		{"a zero time", filepath.Join(dir, "c.jsonl"), map[string]time.Time{"aa": {}}},
	}
	for _, c := range cases {
		if err := WriteFirstSeen(c.path, c.seen); err == nil || !strings.Contains(err.Error(), c.path) {
			t.Errorf("%s: error = %v, want an error naming %s", c.name, err, c.path)
		}
	}
}
