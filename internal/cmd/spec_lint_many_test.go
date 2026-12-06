package cmd

import (
	"slices"
	"testing"
)

// TestLintEachBead: the multi-bead lint runs every distinct id in order and answers the worst code (gt-olajf5).
func TestLintEachBead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		ids       []string
		codes     map[string]int
		want      int
		wantCalls []string
	}{
		{"all clean", []string{"gt-a", "gt-b"}, map[string]int{"gt-a": 0, "gt-b": 0}, 0, []string{"gt-a", "gt-b"}},
		{"a refusal in the middle still runs the rest", []string{"gt-a", "gt-b", "gt-c"}, map[string]int{"gt-a": 0, "gt-b": 1, "gt-c": 0}, 1, []string{"gt-a", "gt-b", "gt-c"}},
		{"needs planning beside a refusal answers 2", []string{"gt-a", "gt-b"}, map[string]int{"gt-a": 1, "gt-b": 2}, 2, []string{"gt-a", "gt-b"}},
		{"no ids answers 1", nil, nil, 1, nil},
		{"a blank id is refused without a lint", []string{"gt-a", "", "gt-b"}, map[string]int{"gt-a": 0, "gt-b": 0}, 1, []string{"gt-a", "gt-b"}},
		{"a repeated id runs once", []string{"gt-a", "gt-b", "gt-a"}, map[string]int{"gt-a": 0, "gt-b": 0}, 0, []string{"gt-a", "gt-b"}},
	} {
		var calls []string
		one := func(id string) int { calls = append(calls, id); return tc.codes[id] }
		if got := lintEachBead(tc.ids, one); got != tc.want {
			t.Fatalf("%s: lintEachBead(%q) = %d, want %d", tc.name, tc.ids, got, tc.want)
		}
		if !slices.Equal(calls, tc.wantCalls) {
			t.Fatalf("%s: one called with %q, want %q", tc.name, calls, tc.wantCalls)
		}
	}
}
