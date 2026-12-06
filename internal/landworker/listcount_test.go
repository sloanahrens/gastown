package landworker

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/land"
)

// TestNoteListCount: the worker logs the ready list count on its first list and
// on each change (gt-ijgohw).
func TestNoteListCount(t *testing.T) {
	t.Parallel()

	line := func(n int) string {
		return fmt.Sprintf("landing_worker: gastown: listed %d %s bead(s)", n, land.LabelReadyToLand)
	}
	cases := []struct {
		name  string
		calls []int
		want  []string
	}{
		{"the first call logs even for 0", []int{0}, []string{line(0)}},
		{"the same count again logs nothing", []int{3, 3}, []string{line(3)}},
		{"a changed count logs the new one", []int{3, 5}, []string{line(3), line(5)}},
		{"0 after 3 logs listed 0", []int{3, 0}, []string{line(3), line(0)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := &Worker{Rig: "gastown"}
			lines := captureLogs(w)
			for _, n := range c.calls {
				w.noteListCount(n)
			}
			if !slices.Equal(*lines, c.want) {
				t.Fatalf("lines = %q; want %q", *lines, c.want)
			}
		})
	}

	t.Run("a pass logs its ready list once until the count changes", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.seedReady(t, "gt-abc")
		lines := h.captureLogs()
		h.w.Pass(context.Background())
		h.w.Pass(context.Background())
		if n := countLogs(*lines, line(1)); n != 1 {
			t.Fatalf("two passes logged %d lines saying the list held 1 (%q); want one", n, *lines)
		}
	})
}
