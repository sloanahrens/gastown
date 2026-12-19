package metrics

import (
	"errors"
	"io/fs"
	"maps"
	"strings"
	"testing"
)

const respawnFile = "/town/.runtime/bead-respawn-counts.json"

func TestReadRespawns(t *testing.T) {
	t.Parallel()
	counts := `{"beads":{"gt-a":{"bead_id":"gt-a","count":2,"last_respawn":"t1","since":"t0"},"gt-b":{"bead_id":"gt-b","count":1,"last_respawn":"t2","since":"t0"}}}`
	tests := []struct {
		name  string
		files map[string]string
		want  map[string]int
	}{
		{"two beads", map[string]string{respawnFile: counts}, map[string]int{"gt-a": 2, "gt-b": 1}},
		{"missing file", nil, map[string]int{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := Env{Town: "/town", ReadFile: func(path string) ([]byte, error) {
				if data, ok := tc.files[path]; ok {
					return []byte(data), nil
				}
				return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
			}}
			got, err := ReadRespawns(env)
			if err != nil || !maps.Equal(got, tc.want) {
				t.Fatalf("ReadRespawns = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestReadRespawnsErrors(t *testing.T) {
	t.Parallel()
	boom := errors.New("permission denied")
	tests := []struct {
		name string
		read func(string) ([]byte, error)
		want error
	}{
		{"bad JSON", func(string) ([]byte, error) { return []byte(`{"beads":`), nil }, nil},
		{"read error", func(string) ([]byte, error) { return nil, boom }, boom},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ReadRespawns(Env{Town: "/town", ReadFile: tc.read})
			if err == nil || got != nil || !strings.Contains(err.Error(), respawnFile) || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("ReadRespawns = %v, %v; want nil and an error naming the file", got, err)
			}
		})
	}
}
