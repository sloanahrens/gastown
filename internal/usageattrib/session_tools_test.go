package usageattrib

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestReadSessionToolsIncludesSubagents(t *testing.T) {
	t.Parallel()
	main := filepath.Join(t.TempDir(), "proj", "sess-1.jsonl")
	writeLines(t, main,
		`{"type":"assistant","timestamp":"`+at(0)+`","message":{"content":[{"type":"tool_use","id":"m","name":"Bash"}]}}`+"\n",
		`{"type":"user","timestamp":"`+at(2*time.Second)+`","message":{"content":[{"type":"tool_result","tool_use_id":"m"}]}}`+"\n")
	writeLines(t, filepath.Join(filepath.Dir(main), "sess-1", "subagents", "agent-x.jsonl"),
		`{"type":"assistant","timestamp":"`+at(3*time.Second)+`","message":{"content":[{"type":"tool_use","id":"s","name":"Read"}]}}`+"\n",
		`{"type":"user","timestamp":"`+at(5*time.Second)+`","message":{"content":[{"type":"tool_result","tool_use_id":"s"}]}}`+"\n")
	s, _, err := ReadSession(main)
	want := []ToolSpan{
		{Name: "Bash", Cmd: "other", Start: t0, End: t0.Add(2 * time.Second)}, {Name: "Read", Start: t0.Add(3 * time.Second), End: t0.Add(5 * time.Second)},
	}
	if err != nil || !s.Complete || !reflect.DeepEqual(s.Tools, want) {
		t.Errorf("err=%v complete=%t tools=%+v, want no error, complete, %+v", err, s.Complete, s.Tools, want)
	}
}
func TestReadSessionToolsBadLineIsIncomplete(t *testing.T) {
	t.Parallel()
	main := filepath.Join(t.TempDir(), "sess-2.jsonl")
	writeLines(t, main,
		`{"type":"assistant","timestamp":"`+at(0)+`","message":{"content":[{"type":"tool_use","id":"m","name":"Bash"}]}}`+"\n",
		`{"type":"user","timestamp":"`+at(2*time.Second)+`","message":{"content":[{"type":"tool_result","tool_use_id":"m"}]}}`+"\n",
		"{not json\n")
	s, _, err := ReadSession(main)
	want := []ToolSpan{{Name: "Bash", Cmd: "other", Start: t0, End: t0.Add(2 * time.Second)}}
	if err == nil || s.Complete || !reflect.DeepEqual(s.Tools, want) {
		t.Errorf("err=%v complete=%t tools=%+v, want an incomplete session with the error and %+v", err, s.Complete, s.Tools, want)
	}
}
