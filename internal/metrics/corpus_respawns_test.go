package metrics

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCorpusRespawnsTableSortsOneRowPerBeadWithItsCount(t *testing.T) {
	t.Parallel()
	// The counter lists the beads out of order; the table sorts them by bead.
	data := []byte(`{"beads":{"gt-c":{"count":1},"gt-a":{"count":3},"gt-b":{"count":2}}}`)
	header, rows, err := buildRespawnsTable(Env{Town: "/town", ReadFile: func(string) ([]byte, error) { return data, nil }})
	want := []Row{{"bead": "gt-a", "respawn_count": "3"}, {"bead": "gt-b", "respawn_count": "2"}, {"bead": "gt-c", "respawn_count": "1"}}
	sameRow := func(a, b Row) bool { return maps.Equal(a, b) }
	if err != nil || !slices.Equal(header, []string{"bead", "respawn_count"}) || !slices.EqualFunc(rows, want, sameRow) {
		t.Errorf("header, rows, err = %v, %v, %v; want [bead respawn_count], %v and no error", header, rows, err, want)
	}
}

func TestCorpusRespawnsTableKeysDropsABeadKeyThatIsNotAPlainID(t *testing.T) {
	t.Parallel()
	// The key with a space is not a plain id, so its row is left out; gt-ok stays.
	data := []byte(`{"beads":{"gt bad key":{"count":5},"gt-ok":{"count":2}}}`)
	_, rows, err := buildRespawnsTable(Env{Town: "/town", ReadFile: func(string) ([]byte, error) { return data, nil }})
	want := []Row{{"bead": "gt-ok", "respawn_count": "2"}}
	sameRow := func(a, b Row) bool { return maps.Equal(a, b) }
	if err != nil || !slices.EqualFunc(rows, want, sameRow) {
		t.Errorf("rows, err = %v, %v; want only the gt-ok row %v and no error", rows, err, want)
	}
}

func TestCorpusRespawnsTableRefusesJSONThatDoesNotParse(t *testing.T) {
	t.Parallel()
	header, rows, err := buildRespawnsTable(Env{Town: "/town", ReadFile: func(string) ([]byte, error) { return []byte(`{"beads":`), nil }})
	if err == nil || header != nil || rows != nil || !strings.Contains(err.Error(), respawnFile) {
		t.Errorf("buildRespawnsTable = %v, %v, %v; want nil, nil and an error naming %s", header, rows, err, respawnFile)
	}
}

// A town with a counter file publishes the built header and rows as respawns.csv.
func TestCorpusRespawnsPublishWritesTheBuiltTable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	data := []byte(`{"beads":{"gt-b":{"count":2},"gt-a":{"count":3}}}`)
	if err := publishCorpusRespawns(Env{Town: "/town", ReadFile: func(string) ([]byte, error) { return data, nil }}, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "respawns.csv"))
	if want := "bead,respawn_count\r\ngt-a,3\r\ngt-b,2\r\n"; err != nil || string(got) != want {
		t.Errorf("respawns.csv = %q, %v; want %q", got, err, want)
	}
}

// A counter file that does not parse fails the publish and removes the respawns.csv a previous run left.
func TestCorpusRespawnsPublishRemovesAStaleFileWhenTheCounterDoesNotParse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stale := filepath.Join(dir, "respawns.csv")
	if err := os.WriteFile(stale, []byte("bead,respawn_count\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publishCorpusRespawns(Env{Town: "/town", ReadFile: func(string) ([]byte, error) { return []byte(`{"beads":`), nil }}, dir); err == nil {
		t.Fatal("publishCorpusRespawns = nil, want the parse error")
	}
	if _, err := os.Lstat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("respawns.csv: %v; want the stale file removed", err)
	}
}

// corpusPublishers holds exactly one respawns.csv entry, so RunAnalysis publishes the table once.
func TestCorpusRespawnsPublishIsOneCorpusPublisherEntry(t *testing.T) {
	t.Parallel()
	n := 0
	for _, p := range corpusPublishers() {
		if p.Name == "respawns.csv" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("corpusPublishers() has %d respawns.csv entries, want 1", n)
	}
}
