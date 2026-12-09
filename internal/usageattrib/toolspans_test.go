package usageattrib

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestReadToolEventsUseAndResult(t *testing.T) {
	t.Parallel()
	in := `{"type":"assistant","timestamp":"2026-12-09T10:00:00Z","message":{"content":[{"type":"text","text":"hi"},{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"ls"}}]}}
{"type":"user","timestamp":"2026-12-09T10:00:01Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"a.txt"}]}}
{"type":"user","timestamp":"2026-12-09T10:00:02Z","message":{"content":"a plain prompt"}}
`
	got, bad, err := readToolEvents(strings.NewReader(in))
	want := []toolEvent{
		{Kind: "use", ID: "toolu_1", Name: "Bash", TS: "2026-12-09T10:00:00Z", Line: 1},
		{Kind: "result", ID: "toolu_1", TS: "2026-12-09T10:00:01Z", Line: 2},
	}
	if err != nil || bad != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("readToolEvents = %+v, bad %d, err %v; want %+v, bad 0, no error", got, bad, err, want)
	}
}

func TestReadToolEventsBadLines(t *testing.T) {
	t.Parallel()
	in := "not json\n[1,2]\n\"str\"\nnull\n" +
		`{"type":"assistant","timestamp":"T","message":{"content":[{"type":"tool_use","id":"u1","name":"Read"}]}}` + "\n\n" +
		`{"type":"user","timestamp":"T","message":{"content":[{"type":"tool_result","tool_use_id":"u1"}]}}` + "\n"
	got, bad, err := readToolEvents(strings.NewReader(in))
	want := []toolEvent{
		{Kind: "use", ID: "u1", Name: "Read", TS: "T", Line: 5},
		{Kind: "result", ID: "u1", TS: "T", Line: 7},
	}
	if err != nil || bad != 4 || !reflect.DeepEqual(got, want) {
		t.Fatalf("readToolEvents = %+v, bad %d, err %v; want %+v, bad 4 (blank line not counted)", got, bad, err, want)
	}
}

func TestReadToolEventsReadErrorReturnsNoEvents(t *testing.T) {
	t.Parallel()
	boom := errors.New("disk gone")
	r := &failingReader{first: []byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"u1"}]}}` + "\n"), err: boom}
	got, bad, err := readToolEvents(r)
	if !errors.Is(err, boom) || got != nil || bad != 0 {
		t.Fatalf("readToolEvents = %+v, bad %d, err %v; want no events, bad 0, err %v", got, bad, err, boom)
	}
}

func TestReadToolSpansPairsByID(t *testing.T) {
	t.Parallel()
	// Two Bash calls logged one second apart and answered in reverse order: their spans [00,02]
	// and [01,03] overlap.
	in := `{"type":"assistant","timestamp":"2026-12-09T10:00:00Z","message":{"content":[{"type":"tool_use","id":"toolu_a","name":"Bash"}]}}
{"type":"assistant","timestamp":"2026-12-09T10:00:01Z","message":{"content":[{"type":"tool_use","id":"toolu_b","name":"Bash"}]}}
{"type":"user","timestamp":"2026-12-09T10:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_a"}]}}
{"type":"user","timestamp":"2026-12-09T10:00:03Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_b"}]}}
`
	at := func(sec int) time.Time { return time.Date(2026, 12, 9, 10, 0, sec, 0, time.UTC) }
	want := []ToolSpan{{Name: "Bash", Start: at(0), End: at(2)}, {Name: "Bash", Start: at(1), End: at(3)}}
	got, bad, err := ReadToolSpans(strings.NewReader(in))
	if err != nil || bad != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadToolSpans = %+v, bad %d, err %v; want %+v, bad 0, no error", got, bad, err, want)
	}
}

func TestReadToolSpansPairsOrphans(t *testing.T) {
	t.Parallel()
	// A use with no result, a result with no use, a use and a result with no id, and a pair whose
	// use or result timestamp does not parse each make no span.
	in := `{"type":"assistant","timestamp":"2026-12-09T10:00:01Z","message":{"content":[{"type":"tool_use","id":"toolu_orphan","name":"Read"},{"type":"tool_use","name":"Bash"}]}}
{"type":"user","timestamp":"2026-12-09T10:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_ghost"},{"type":"tool_result"}]}}
{"type":"assistant","timestamp":"not-a-time","message":{"content":[{"type":"tool_use","id":"toolu_badstart","name":"Bash"}]}}
{"type":"user","timestamp":"2026-12-09T10:00:06Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_badstart"}]}}
{"type":"assistant","timestamp":"2026-12-09T10:00:07Z","message":{"content":[{"type":"tool_use","id":"toolu_badend","name":"Bash"}]}}
{"type":"user","timestamp":"not-a-time","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_badend"}]}}
`
	got, bad, err := ReadToolSpans(strings.NewReader(in))
	if err != nil || bad != 0 || len(got) != 0 {
		t.Fatalf("ReadToolSpans = %+v, bad %d, err %v; want no spans, bad 0, no error", got, bad, err)
	}
}

func TestReadToolSpansPairsReadError(t *testing.T) {
	t.Parallel()
	boom := errors.New("disk gone")
	r := &failingReader{first: []byte(`{"type":"user","timestamp":"2026-12-09T10:00:01Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_a"}]}}` + "\n"), err: boom}
	got, bad, err := ReadToolSpans(r)
	if !errors.Is(err, boom) || got != nil || bad != 0 {
		t.Fatalf("ReadToolSpans = %+v, bad %d, err %v; want no spans, bad 0, err %v", got, bad, err, boom)
	}
}
