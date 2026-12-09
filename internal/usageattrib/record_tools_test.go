package usageattrib

import (
	"encoding/json"
	"testing"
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
