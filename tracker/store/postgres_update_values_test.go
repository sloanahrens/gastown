package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/steveyegge/gastown/tracker/api"
)

// The want column is the JSON of the [old, new] pair, so null is nil.
func TestDeferUntilValues(t *testing.T) {
	t.Parallel() // unit tier: pure
	first := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
	later := time.Date(2026, 2, 3, 4, 5, 6, 0, time.FixedZone("east", 5*3600))
	zero := time.Time{}
	for _, tc := range []struct {
		name      string
		old, next *time.Time
		want      string
	}{
		{"never set", nil, &first, `[null,"2026-01-02T03:04:05.123456789Z"]`},
		{"changed", &first, &later, `["2026-01-02T03:04:05.123456789Z","2026-02-02T23:05:06Z"]`},
		{"cleared to nil", &first, nil, `["2026-01-02T03:04:05.123456789Z",null]`},
		{"cleared by zero", &first, &zero, `["2026-01-02T03:04:05.123456789Z",null]`},
	} {
		old, new := deferUntilValues(tc.old, tc.next)
		got, err := json.Marshal([]*string{old, new})
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("%s: deferUntilValues = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestMetadataEventValues(t *testing.T) {
	t.Parallel() // unit tier: pure
	raw := func(s string) map[string]json.RawMessage { return map[string]json.RawMessage{"k": json.RawMessage(s)} }
	for _, tc := range []struct {
		name  string
		cur   map[string]json.RawMessage
		patch api.UpdatePatch
		want  string
	}{
		{"absent key set", nil, api.UpdatePatch{SetMetadata: map[string]string{"k": "v"}}, `[null,"v"]`},
		{"string replaced", raw(`"one"`), api.UpdatePatch{SetMetadata: map[string]string{"k": "two"}}, `["one","two"]`},
		{"object replaced", raw(`{"a":1}`), api.UpdatePatch{SetMetadata: map[string]string{"k": "x"}}, `["{\"a\":1}","x"]`},
		{"null is JSON text", raw(`null`), api.UpdatePatch{SetMetadata: map[string]string{"k": "x"}}, `["null","x"]`},
		{"unset stored string", raw(`"one"`), api.UpdatePatch{UnsetMetadata: []string{"k"}}, `["one",null]`},
	} {
		old, new := metadataEventValues(tc.cur, tc.patch, "k")
		got, err := json.Marshal([]*string{old, new})
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("%s: metadataEventValues = %s, want %s", tc.name, got, tc.want)
		}
	}
}
