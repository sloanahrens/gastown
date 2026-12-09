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
		{Kind: "use", ID: "toolu_1", Name: "Bash", Cmd: "ls", TS: "2026-12-09T10:00:00Z", Line: 1},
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
	want := []ToolSpan{{Name: "Bash", Cmd: "other", Start: at(0), End: at(2)}, {Name: "Bash", Cmd: "other", Start: at(1), End: at(3)}}
	got, bad, err := ReadToolSpans(strings.NewReader(in))
	if err != nil || bad != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadToolSpans = %+v, bad %d, err %v; want %+v, bad 0, no error", got, bad, err, want)
	}
}

func TestReadToolSpansPairsOrphans(t *testing.T) {
	t.Parallel()
	// A use with no result becomes an Open span ending at the last timestamp read; the other
	// orphans make no span, and the two unparseable lines count in bad.
	in := `{"type":"assistant","timestamp":"2026-12-09T10:00:01Z","message":{"content":[{"type":"tool_use","id":"toolu_orphan","name":"Read"},{"type":"tool_use","name":"Bash"}]}}
{"type":"user","timestamp":"2026-12-09T10:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_ghost"},{"type":"tool_result"}]}}
{"type":"assistant","timestamp":"not-a-time","message":{"content":[{"type":"tool_use","id":"toolu_badstart","name":"Bash"}]}}
{"type":"user","timestamp":"2026-12-09T10:00:06Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_badstart"}]}}
{"type":"assistant","timestamp":"2026-12-09T10:00:07Z","message":{"content":[{"type":"tool_use","id":"toolu_badend","name":"Bash"}]}}
{"type":"user","timestamp":"not-a-time","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_badend"}]}}
`
	at := func(sec int) time.Time { return time.Date(2026, 12, 9, 10, 0, sec, 0, time.UTC) }
	want := []ToolSpan{{Name: "Read", Start: at(1), End: at(7), Open: true}}
	got, bad, err := ReadToolSpans(strings.NewReader(in))
	if err != nil || bad != 2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadToolSpans = %+v, bad %d, err %v; want %+v, bad 2 (the two not-a-time lines), no error", got, bad, err, want)
	}
}

func TestReadToolSpansTimestampUnparseable(t *testing.T) {
	t.Parallel()
	at := func(sec int) time.Time { return time.Date(2026, 12, 9, 10, 0, sec, 0, time.UTC) }
	rows := []struct {
		name string
		in   string
		want []ToolSpan
		bad  int
	}{
		{"unparseable use timestamp drops the span and counts", `{"type":"assistant","timestamp":"not-a-time","message":{"content":[{"type":"tool_use","id":"u1","name":"Bash"}]}}` + "\n" + `{"type":"user","timestamp":"2026-12-09T10:00:00Z","message":{"content":[{"type":"tool_result","tool_use_id":"u1"}]}}` + "\n", nil, 1},
		{"unparseable result timestamp drops the span and counts", `{"type":"assistant","timestamp":"2026-12-09T10:00:00Z","message":{"content":[{"type":"tool_use","id":"u1","name":"Bash"}]}}` + "\n" + `{"type":"user","timestamp":"not-a-time","message":{"content":[{"type":"tool_result","tool_use_id":"u1"}]}}` + "\n", nil, 1},
		{"missing use timestamp drops the span and counts", `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"u1","name":"Bash"}]}}` + "\n" + `{"type":"user","timestamp":"2026-12-09T10:00:00Z","message":{"content":[{"type":"tool_result","tool_use_id":"u1"}]}}` + "\n", nil, 1},
		{"missing result timestamp drops the span and counts", `{"type":"assistant","timestamp":"2026-12-09T10:00:00Z","message":{"content":[{"type":"tool_use","id":"u1","name":"Bash"}]}}` + "\n" + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"u1"}]}}` + "\n", nil, 1},
		{"other spans unchanged", `{"type":"assistant","timestamp":"2026-12-09T10:00:00Z","message":{"content":[{"type":"tool_use","id":"u_ok","name":"Read"}]}}` + "\n" + `{"type":"user","timestamp":"2026-12-09T10:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"u_ok"}]}}` + "\n" + `{"type":"assistant","timestamp":"not-a-time","message":{"content":[{"type":"tool_use","id":"u_bad","name":"Bash"}]}}` + "\n" + `{"type":"user","timestamp":"2026-12-09T10:00:04Z","message":{"content":[{"type":"tool_result","tool_use_id":"u_bad"}]}}` + "\n", []ToolSpan{{Name: "Read", Start: at(0), End: at(2)}}, 1},
		{"two tool events on one bad line count once", `{"type":"assistant","timestamp":"not-a-time","message":{"content":[{"type":"tool_use","id":"u_a","name":"Read"},{"type":"tool_use","id":"u_b","name":"Bash"}]}}` + "\n" + `{"type":"user","timestamp":"2026-12-09T10:00:00Z","message":{"content":[{"type":"tool_result","tool_use_id":"u_a"},{"type":"tool_result","tool_use_id":"u_b"}]}}` + "\n", nil, 1},
		{"orphan result with unparseable timestamp counts", `{"type":"user","timestamp":"not-a-time","message":{"content":[{"type":"tool_result","tool_use_id":"u_ghost"}]}}` + "\n", nil, 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, bad, err := ReadToolSpans(strings.NewReader(row.in))
			if err != nil || !reflect.DeepEqual(got, row.want) || bad != row.bad {
				t.Fatalf("ReadToolSpans = %+v, bad %d, err %v; want %+v, bad %d, no error", got, bad, err, row.want, row.bad)
			}
		})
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

func TestReadToolSpansOpenCall(t *testing.T) {
	t.Parallel()
	// An unmatched use is Open, ending at the last timestamp read; a matched call is not Open.
	at := func(s int) time.Time { return time.Date(2026, 12, 9, 10, 0, s, 0, time.UTC) }
	rows := []struct {
		name, in string
		want     []ToolSpan
	}{
		{"unmatched use ends at the last timestamp read", `{"type":"assistant","timestamp":"2026-12-09T10:00:00Z","message":{"content":[{"type":"tool_use","id":"u_open","name":"Bash"}]}}` + "\n" + `{"type":"assistant","timestamp":"2026-12-09T10:00:00Z","message":{"content":[{"type":"tool_use","id":"u_done","name":"Read"}]}}` + "\n" + `{"type":"user","timestamp":"2026-12-09T10:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"u_done"}]}}` + "\n", []ToolSpan{{Name: "Bash", Cmd: "other", Start: at(0), End: at(2), Open: true}, {Name: "Read", Start: at(0), End: at(2)}}},
		{"closed call is not Open", `{"type":"assistant","timestamp":"2026-12-09T10:00:00Z","message":{"content":[{"type":"tool_use","id":"u_done","name":"Read"}]}}` + "\n" + `{"type":"user","timestamp":"2026-12-09T10:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"u_done"}]}}` + "\n", []ToolSpan{{Name: "Read", Start: at(0), End: at(2)}}},
	}
	for _, r := range rows {
		got, bad, err := ReadToolSpans(strings.NewReader(r.in))
		if err != nil || bad != 0 || !reflect.DeepEqual(got, r.want) {
			t.Fatalf("%s: ReadToolSpans = %+v, bad %d, err %v; want %+v", r.name, got, bad, err, r.want)
		}
	}
}

func TestReadToolSpansOpenCallAtTheEnd(t *testing.T) {
	t.Parallel()
	// Nothing was read after the unmatched call, so its span is its start to its start.
	at := func(s int) time.Time { return time.Date(2026, 12, 9, 10, 0, s, 0, time.UTC) }
	in := `{"type":"assistant","timestamp":"2026-12-09T10:00:03Z","message":{"content":[{"type":"tool_use","id":"u_open","name":"Bash"}]}}` + "\n"
	want := []ToolSpan{{Name: "Bash", Cmd: "other", Start: at(3), End: at(3), Open: true}}
	got, bad, err := ReadToolSpans(strings.NewReader(in))
	if err != nil || bad != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadToolSpans = %+v, bad %d, err %v; want %+v", got, bad, err, want)
	}
}

// spanCmd returns the Cmd of the one span a tool_use of tool with input makes.
func spanCmd(t *testing.T, tool, input string) string {
	t.Helper()
	in := `{"type":"assistant","timestamp":"2026-12-09T10:00:00Z","message":{"content":[{"type":"tool_use","id":"u1","name":"` + tool + `","input":` + input + `}]}}` + "\n" +
		`{"type":"user","timestamp":"2026-12-09T10:00:01Z","message":{"content":[{"type":"tool_result","tool_use_id":"u1"}]}}` + "\n"
	spans, _, err := ReadToolSpans(strings.NewReader(in))
	if err != nil || len(spans) != 1 {
		t.Fatalf("ReadToolSpans = %+v, err %v; want one span", spans, err)
	}
	return spans[0].Cmd
}

func TestCommandWordKeepsTheFirstWordOnly(t *testing.T) {
	t.Parallel()
	if got := spanCmd(t, "Bash", `{"command":"go test ./... -run X --token=abc"}`); got != "go" {
		t.Fatalf("Cmd = %q; want go", got)
	}
}

func TestCommandWordCleansTheWord(t *testing.T) {
	t.Parallel()
	rows := []struct{ name, tool, input, want string }{
		{"env assignment", "Bash", `{"command":"A=1 B=2 go build"}`, "go"},
		{"path", "Bash", `{"command":"/usr/local/bin/npm install"}`, "npm"},
		{"relative path", "Bash", `{"command":"./build.sh -x"}`, "build.sh"},
		{"word outside the set", "Bash", `{"command":"weird;cmd -x"}`, "other"},
		{"word over 32 bytes", "Bash", `{"command":"` + strings.Repeat("a", 33) + `"}`, "other"},
		{"empty command", "Bash", `{"command":""}`, "other"},
		{"non-string command", "Bash", `{"command":42}`, "other"},
		{"other tool", "Read", `{"file_path":"/x"}`, ""},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			if got := spanCmd(t, r.tool, r.input); got != r.want {
				t.Fatalf("Cmd = %q; want %q", got, r.want)
			}
		})
	}
}
