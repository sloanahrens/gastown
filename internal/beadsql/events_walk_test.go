package beadsql

import (
	"errors"
	"sort"
	"testing"
)

type walkEvent struct{ at, id string }

const (
	walkT0 = "2026-01-01 00:00:00"
	walkT1 = "2026-01-01 00:00:01"
	walkT2 = "2026-01-01 00:00:02"
	walkT3 = "2026-01-01 00:00:03"
)

// TestWalkEventsAfterTime: the walk returns the first limit rows after a
// timestamp in (created_at, id) order over a read that leaves ties unordered,
// and an error from either read or from key is returned with no rows.
func TestWalkEventsAfterTime(t *testing.T) {
	t.Parallel()

	// Ordered by created_at, each tie in reverse id order: an order
	// ORDER BY created_at may return, since it promises none inside a tie.
	all := []walkEvent{
		{walkT0, "z"},
		{walkT1, "c"},
		{walkT1, "a"},
		{walkT2, "d"},
		{walkT2, "b"},
		{walkT3, "e"},
	}
	after := func(createdAt string, limit int) ([]walkEvent, error) {
		var out []walkEvent
		for _, r := range all {
			if r.at > createdAt {
				out = append(out, r)
			}
		}
		return out[:min(len(out), limit)], nil
	}
	group := func(createdAt, afterID string, limit int) ([]walkEvent, error) {
		var out []walkEvent
		for _, r := range all {
			if r.at == createdAt && r.id > afterID {
				out = append(out, r)
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
		return out[:min(len(out), limit)], nil
	}
	key := func(r walkEvent) (string, string, error) { return r.at, r.id, nil }

	order := []struct {
		name  string
		limit int
		want  []walkEvent
	}{
		{"limit inside a group", 3, []walkEvent{{walkT1, "a"}, {walkT1, "c"}, {walkT2, "b"}}},
		{"limit at a group's end", 2, []walkEvent{{walkT1, "a"}, {walkT1, "c"}}},
		{"limit inside the first group", 1, []walkEvent{{walkT1, "a"}}},
		{"limit past the table's end", 10, []walkEvent{{walkT1, "a"}, {walkT1, "c"}, {walkT2, "b"}, {walkT2, "d"}, {walkT3, "e"}}},
	}
	for _, tc := range order {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := WalkEventsAfterTime(after, group, walkT0, tc.limit, key)
			if err != nil {
				t.Fatalf("WalkEventsAfterTime(limit %d): %v", tc.limit, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("WalkEventsAfterTime(limit %d) = %v, want %v", tc.limit, got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("row %d = %v, want %v", i, got[i], tc.want[i])
				}
			}
		})
	}

	boom := errors.New("read failed")
	errCases := []struct {
		name  string
		limit int
		after func(string, int) ([]walkEvent, error)
		group func(string, string, int) ([]walkEvent, error)
		key   func(walkEvent) (string, string, error)
		want  error
	}{
		{"after error", 3, func(string, int) ([]walkEvent, error) { return nil, boom }, group, key, boom},
		{"group error", 3, after, func(string, string, int) ([]walkEvent, error) { return nil, boom }, key, boom},
		{"key error", 3, after, group, func(walkEvent) (string, string, error) { return "", "", boom }, boom},
		{"non-positive limit", 0, after, group, key, nil},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := WalkEventsAfterTime(tc.after, tc.group, walkT0, tc.limit, tc.key)
			if err == nil {
				t.Fatal("WalkEventsAfterTime returned no error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
			if len(got) != 0 {
				t.Errorf("got %v rows, want none on error", got)
			}
		})
	}
}
