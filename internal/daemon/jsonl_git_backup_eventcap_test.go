package daemon

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestCapEventRowValues_TruncatesLongValuesOnly(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("n", 20000)
	row := json.RawMessage(`{"id":"e1","event_type":"updated","old_value":"` + long + `","new_value":"short","comment":"` + long + `"}`)

	got, err := capEventRowValues(row, 8192)
	if err != nil {
		t.Fatalf("capEventRowValues: %v", err)
	}
	var fields map[string]string
	if err := json.Unmarshal(got, &fields); err != nil {
		t.Fatalf("result is not valid JSON: %v", err)
	}
	if !strings.HasPrefix(fields["old_value"], strings.Repeat("n", 8192)+"...[truncated 11808 bytes") {
		t.Errorf("old_value not capped with marker: %.60q...", fields["old_value"][8180:])
	}
	if fields["new_value"] != "short" {
		t.Errorf("new_value changed: %q", fields["new_value"])
	}
	if fields["comment"] != long {
		t.Errorf("comment must pass through untouched")
	}
	if fields["id"] != "e1" || fields["event_type"] != "updated" {
		t.Errorf("other fields changed: %v", fields)
	}
}

func TestCapEventRowValues_SmallRowUnchanged(t *testing.T) {
	t.Parallel()
	row := json.RawMessage(`{"id":"e2","old_value":"a","new_value":null}`)
	got, err := capEventRowValues(row, 8192)
	if err != nil {
		t.Fatalf("capEventRowValues: %v", err)
	}
	if string(got) != string(row) {
		t.Errorf("small row rewritten: %s", got)
	}
}

func TestCapEventRowValues_CutsOnRuneBoundary(t *testing.T) {
	t.Parallel()
	// "é" is two bytes; a limit landing mid-rune must back up to the rune start.
	value := strings.Repeat("é", 100)
	row, _ := json.Marshal(map[string]string{"old_value": value})
	got, err := capEventRowValues(row, 51)
	if err != nil {
		t.Fatalf("capEventRowValues: %v", err)
	}
	var fields map[string]string
	if err := json.Unmarshal(got, &fields); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	prefix := strings.SplitN(fields["old_value"], "...[truncated", 2)[0]
	if prefix != strings.Repeat("é", 25) {
		t.Errorf("prefix = %q, want 25 whole runes", prefix)
	}
}

// A value the query cut to its first 8193 characters, with its stored length as
// a helper, must cap to the same row as the whole value.
func TestCapEventRowValuesMatchesWholeValue(t *testing.T) {
	t.Parallel()
	for _, unit := range []string{"n", "é"} {
		whole := strings.Repeat(unit, 10000)
		prefix := string([]rune(whole)[:8193])
		want := capRow(t, map[string]any{"old_value": whole})
		for _, helper := range []any{len(whole), strconv.Itoa(len(whole))} {
			if got := capRow(t, map[string]any{"old_value": prefix, "old_value_bytes": helper}); got != want {
				t.Errorf("unit %q, helper %v: prefix row differs from whole-value row", unit, helper)
			}
		}
	}
}

func TestCapEventRowValuesRefusesBadHelper(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("n", 9000)
	for _, fields := range []map[string]any{
		{"old_value": long, "old_value_bytes": 9000.5},
		{"old_value": long, "old_value_bytes": "-1"},
		{"old_value": long, "old_value_bytes": "abc"},
		{"old_value": long, "old_value_bytes": ""},
		{"old_value": long, "old_value_bytes": nil},
		{"old_value": long, "old_value_bytes": "100"},
		{"old_value_bytes": 9000},
		{"old_value": "short", "old_value_bytes": 9000},
		{"old_value": 12345, "old_value_bytes": 5},
		{"old_value": long, "old_value_bytes": strings.Repeat("9", 40)},
	} {
		row, err := json.Marshal(fields)
		if err != nil {
			t.Fatalf("marshal row: %v", err)
		}
		if _, err := capEventRowValues(row, 8192); err == nil {
			t.Errorf("old_value_bytes %v: want an error, got none", fields["old_value_bytes"])
		}
	}
}

// A value under the limit with a matching helper keeps its bytes; only the
// helper key is dropped.
func TestCapEventRowValuesWithinLimitHelper(t *testing.T) {
	t.Parallel()
	for _, helper := range []any{5, "5"} {
		got := capRow(t, map[string]any{"old_value": "short", "old_value_bytes": helper})
		if got != `{"old_value":"short"}` {
			t.Errorf("helper %v: got %s, want the value unchanged and the helper key gone", helper, got)
		}
	}
}

// A helper whose value key is absent is refused, naming the absent key.
func TestCapEventRowValuesHelperWithoutValue(t *testing.T) {
	t.Parallel()
	_, err := capEventRowValues(json.RawMessage(`{"id":"e4","old_value_bytes":9000}`), 8192)
	if err == nil || !strings.Contains(err.Error(), "old_value is absent") {
		t.Fatalf("error = %v, want one naming the absent old_value key", err)
	}
}

// capRow caps fields as an events row at the backup limit and returns the result.
func capRow(t *testing.T, fields map[string]any) string {
	t.Helper()
	row, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("marshal row: %v", err)
	}
	got, err := capEventRowValues(row, 8192)
	if err != nil {
		t.Fatalf("capEventRowValues: %v", err)
	}
	return string(got)
}
