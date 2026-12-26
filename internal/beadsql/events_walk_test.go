package beadsql

import (
	"errors"
	"slices"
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

// TestWalkEventsAfter: paging carries a cursor inside a tie group to the next
// page, and a read error leaves no rows.
func TestWalkEventsAfter(t *testing.T) {
	t.Parallel()

	all := []walkEvent{{walkT1, "c"}, {walkT1, "a"}, {walkT2, "d"}, {walkT2, "b"}, {walkT3, "e"}}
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

	pages := []struct {
		name  string
		from  walkEvent
		limit int
		want  [][]walkEvent
	}{
		{"group at the cut is larger than a whole page", walkEvent{walkT0, ""}, 1, [][]walkEvent{{{walkT1, "a"}}, {{walkT1, "c"}}, {{walkT2, "b"}}, {{walkT2, "d"}}, {{walkT3, "e"}}}},
		{"cut falls exactly on a group's end", walkEvent{walkT0, ""}, 2, [][]walkEvent{{{walkT1, "a"}, {walkT1, "c"}}, {{walkT2, "b"}, {walkT2, "d"}}, {{walkT3, "e"}}}},
		{"last page is short", walkEvent{walkT0, ""}, 3, [][]walkEvent{{{walkT1, "a"}, {walkT1, "c"}, {walkT2, "b"}}, {{walkT2, "d"}, {walkT3, "e"}}}},
		{"cursor inside a group returns the rest first", walkEvent{walkT1, "a"}, 3, [][]walkEvent{{{walkT1, "c"}, {walkT2, "b"}, {walkT2, "d"}}, {{walkT3, "e"}}}},
	}
	for _, tc := range pages {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			at, id := tc.from.at, tc.from.id
			for _, want := range tc.want {
				page, err := WalkEventsAfter(after, group, at, id, tc.limit, key)
				if err != nil || !slices.Equal(page, want) {
					t.Fatalf("page from %s/%s (limit %d) = %v, %v; want %v", at, id, tc.limit, page, err, want)
				}
				at, id = page[len(page)-1].at, page[len(page)-1].id
			}
			page, err := WalkEventsAfter(after, group, at, id, tc.limit, key)
			if err != nil || len(page) != 0 {
				t.Fatalf("page after end = %v, %v; want empty", page, err)
			}
		})
	}

	checkErr := func(name string, limit int, a func(string, int) ([]walkEvent, error), g func(string, string, int) ([]walkEvent, error), want error) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := WalkEventsAfter(a, g, walkT1, "a", limit, key)
			if err == nil || (want != nil && !errors.Is(err, want)) || len(got) != 0 {
				t.Fatalf("WalkEventsAfter(%s) = %v, %v; want no rows and %v", name, got, err, want)
			}
		})
	}
	boom := errors.New("read failed")
	checkErr("first group read error", 1, after, func(string, string, int) ([]walkEvent, error) { return nil, boom }, boom)
	checkErr("read after the group errors", 3, func(string, int) ([]walkEvent, error) { return nil, boom }, group, boom)
	checkErr("non-positive limit", 0, after, group, nil)
}
