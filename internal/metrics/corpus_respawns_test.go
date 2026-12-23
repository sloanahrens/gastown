package metrics

import (
	"maps"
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
