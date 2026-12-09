package usageattrib

import (
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/usagerecord"
)

// mergeRun writes one run and returns the activity the bead's record holds after the merge.
func mergeRun(t *testing.T, dir, id string, tools ...ToolSpan) dashboard.UsageActivity {
	t.Helper()
	st, err := Merge(dir, Build(factsIn("ws-a"), []SessionUsage{{ID: id, Complete: true, Tools: tools}}), []string{id})
	if err != nil {
		t.Fatalf("merging %s: %v", id, err)
	}
	return st.Record.Activity
}

// TestMergeToolsSums: a second run adds its tool time and open calls to the bead's record.
// Its span overlaps the first's, so a union of both runs would be 25, not the sum of 30.
func TestMergeToolsSums(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mergeRun(t, dir, "s-a", ToolSpan{Name: "Bash", Start: t0, End: t0.Add(10 * time.Second), Open: true})
	got := mergeRun(t, dir, "s-b", ToolSpan{Name: "Read", Start: t0.Add(5 * time.Second), End: t0.Add(25 * time.Second), Open: true})
	if got.ToolS != 30 || got.OpenToolCalls != 2 {
		t.Errorf("merged tool_s %d, open_tool_calls %d, want 30 and 2", got.ToolS, got.OpenToolCalls)
	}
}

// TestMergeToolsLongest: the merged record keeps the three longest spans of both runs,
// longest first; a tie on seconds keeps the first run's span ahead.
func TestMergeToolsLongest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mergeRun(t, dir, "s-a", ToolSpan{Name: "Bash", Start: t0, End: t0.Add(40 * time.Second)}, ToolSpan{Name: "Read", Start: t0.Add(time.Minute), End: t0.Add(time.Minute + 30*time.Second)})
	got := mergeRun(t, dir, "s-b", ToolSpan{Name: "Edit", Start: t0.Add(2 * time.Minute), End: t0.Add(2*time.Minute + 40*time.Second)}, ToolSpan{Name: "Grep", Start: t0.Add(3 * time.Minute), End: t0.Add(3*time.Minute + 30*time.Second)})
	want := []usagerecord.ToolSpanRecord{{Tool: "Bash", S: 40}, {Tool: "Edit", S: 40}, {Tool: "Read", S: 30}}
	if !reflect.DeepEqual(got.LongestTools, want) {
		t.Errorf("merged longest_tools = %+v, want %+v", got.LongestTools, want)
	}
}
