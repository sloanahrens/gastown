package usageattrib

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/usagerecord"
)

func TestBuildToolsCounts(t *testing.T) {
	t.Parallel()
	a := SessionUsage{ID: "s-a", Complete: true, Tools: []ToolSpan{
		{Name: "Read"}, {Name: "Edit"}, {Name: "Bash", Cmd: "go", Open: true},
	}}
	b := SessionUsage{ID: "s-b", Complete: true, Tools: []ToolSpan{
		{Name: "Write"}, {Name: "MultiEdit"}, {Name: "NotebookEdit"}, {Name: "Grep", Open: true},
	}}
	// s-a is passed twice and its three spans count once.
	got := Build(factsIn("ws-a"), []SessionUsage{a, b, a}).Activity
	if got.ToolCalls != 7 || got.Edits != 4 || got.OpenToolCalls != 2 || got.TestRuns != 0 || got.FailedTestRuns != 0 {
		t.Errorf("activity = %+v, want 7 tool calls, 4 edits, 2 open, no test runs", got)
	}
}

func TestBuildToolsNoneIsOmitted(t *testing.T) {
	t.Parallel()
	rec := Build(factsIn("ws-a"), []SessionUsage{{ID: "s-none", Complete: true}})
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshalling the record: %v", err)
	}
	var top, activity map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatalf("decoding the record: %v", err)
	}
	if err := json.Unmarshal(top["activity"], &activity); err != nil {
		t.Fatalf("decoding the activity: %v", err)
	}
	for _, key := range []string{"tool_s", "open_tool_calls", "longest_tools"} {
		if _, ok := activity[key]; ok {
			t.Errorf("activity of a session with no spans has %q: %s", key, data)
		}
	}
}

// TestBuildToolsUnionOfOverlap: overlapping spans count as their union, not their sum.
func TestBuildToolsUnionOfOverlap(t *testing.T) {
	t.Parallel()
	tools := []ToolSpan{{Start: t0, End: t0.Add(10 * time.Second)}, {Start: t0.Add(5 * time.Second), End: t0.Add(15 * time.Second)}}
	if got := Build(factsIn("ws-a"), []SessionUsage{{ID: "s-a", Complete: true, Tools: tools}}).Activity.ToolS; got != 15 {
		t.Errorf("tool_s = %d, want 15: the spans overlap, so their union counts once", got)
	}
}

// TestBuildToolsLongestThree: longest_tools is the three longest spans, the earlier Start first on a tie, each with its tool, command word and open flag.
func TestBuildToolsLongestThree(t *testing.T) {
	t.Parallel()
	tools := []ToolSpan{
		{Name: "Bash", Cmd: "go", Start: t0, End: t0.Add(40 * time.Second), Open: true},
		{Name: "Edit", Start: t0.Add(time.Minute), End: t0.Add(time.Minute + 30*time.Second)},
		{Name: "Read", Start: t0.Add(2 * time.Minute), End: t0.Add(2*time.Minute + 30*time.Second)},
		{Name: "Grep", Start: t0.Add(3 * time.Minute), End: t0.Add(3*time.Minute + 10*time.Second)},
	}
	want := []usagerecord.ToolSpanRecord{{Tool: "Bash", Cmd: "go", S: 40, Open: true}, {Tool: "Edit", S: 30}, {Tool: "Read", S: 30}}
	got := Build(factsIn("ws-a"), []SessionUsage{{ID: "s-a", Complete: true, Tools: tools}}).Activity.LongestTools
	if !reflect.DeepEqual(got, want) {
		t.Errorf("longest_tools = %+v, want %+v", got, want)
	}
}

// TestMergeKeepsOpenToolCalls: a second session's write merges into the bead's
// file, and the open count of the first run survives the merge.
func TestMergeKeepsOpenToolCalls(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first := Build(factsIn("ws-a"), []SessionUsage{{ID: "s-a", Complete: true, Tools: []ToolSpan{
		{Name: "Bash", Open: true},
	}}})
	if err := Write(dir, first, []string{"s-a"}); err != nil {
		t.Fatalf("first write: %v", err)
	}
	second := Build(factsIn("ws-a"), []SessionUsage{{ID: "s-b", Complete: true, Tools: []ToolSpan{
		{Name: "Bash", Open: true}, {Name: "Bash", Open: true},
	}}})
	if err := Write(dir, second, []string{"s-b"}); err != nil {
		t.Fatalf("second write: %v", err)
	}
	got, err := ReadRecordFile(recordPath(dir, "gt-abc12", dashboard.UsageKindWork))
	if err != nil {
		t.Fatalf("reading the merged record: %v", err)
	}
	if n := got.Record.Activity.OpenToolCalls; n != 3 {
		t.Errorf("merged open tool calls = %d, want 3", n)
	}
}

// TestReadOlderRecordDecodesToolFieldsAtZero: a file written before the tool
// fields gains them reads with the new fields at zero and its own counts intact.
func TestReadOlderRecordDecodesToolFieldsAtZero(t *testing.T) {
	t.Parallel()
	path := recordPath(t.TempDir(), "gt-abc12", dashboard.UsageKindWork)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating the beads directory: %v", err)
	}
	older := `{"bead":"gt-abc12","kind":"work","class":"polecat","rig":"gastown","workspace":"ws-a",` +
		`"complete":true,"sessions":["s-a"],` +
		`"activity":{"tool_calls":3,"edits":1,"test_runs":0,"failed_test_runs":0}}`
	if err := os.WriteFile(path, []byte(older+"\n"), 0o644); err != nil {
		t.Fatalf("writing the older record: %v", err)
	}
	got, err := ReadRecordFile(path)
	if err != nil {
		t.Fatalf("reading the older record: %v", err)
	}
	a := got.Record.Activity
	if a.ToolCalls != 3 || a.Edits != 1 {
		t.Errorf("activity = %+v, want the older file's 3 tool calls and 1 edit", a)
	}
	if a.ToolS != 0 || a.OpenToolCalls != 0 || a.LongestTools != nil {
		t.Errorf("new activity fields = tool_s %d, open_tool_calls %d, longest_tools %v, want zero",
			a.ToolS, a.OpenToolCalls, a.LongestTools)
	}
}
