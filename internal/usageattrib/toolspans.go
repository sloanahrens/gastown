package usageattrib

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"time"
)

// toolEvent is a tool_use ("use", with Name) or tool_result ("result", ID is its tool_use_id) block.
// TS is the line's timestamp, unparsed; Line is 1-based. Inputs and result content are never kept.
type toolEvent struct {
	Kind, ID, Name, TS string
	Line               int
}

// readToolEvents returns the tool events in r, in line order. A line that is not a JSON object counts
// in bad and drops no event. A read error returns no events.
func readToolEvents(r io.Reader) ([]toolEvent, int, error) {
	var evs []toolEvent
	bad := 0
	br := bufio.NewReader(r)
	for n := 1; ; n++ {
		line, readErr := readLine(br)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, 0, readErr
		}
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			if o, ok := decodeObject(trimmed); ok {
				evs = append(evs, lineToolEvents(o, n)...)
			} else {
				bad++
			}
		}
		if readErr != nil {
			return evs, bad, nil
		}
	}
}

// lineToolEvents returns the tool_use blocks of an assistant line or the tool_result blocks of a
// user line, in content order. Other lines, and content that is not an array, give none.
func lineToolEvents(o map[string]json.RawMessage, line int) []toolEvent {
	kinds := map[string][2]string{"assistant": {"use", "tool_use"}, "user": {"result", "tool_result"}}
	typ, _ := stringValue(o, "type")
	kind, ok := kinds[typ]
	m, mOK := objectField(o, "message")
	if !ok || !mOK {
		return nil
	}
	var blocks []json.RawMessage
	if json.Unmarshal(m["content"], &blocks) != nil {
		return nil
	}
	ts, _ := stringValue(o, "timestamp")
	var evs []toolEvent
	for _, raw := range blocks {
		b, ok := decodeObject(raw)
		if t, _ := stringValue(b, "type"); !ok || t != kind[1] {
			continue
		}
		ev := toolEvent{Kind: kind[0], TS: ts, Line: line}
		if ev.Kind == "use" {
			ev.ID, _ = stringValue(b, "id")
			ev.Name, _ = stringValue(b, "name")
		} else {
			ev.ID, _ = stringValue(b, "tool_use_id")
		}
		evs = append(evs, ev)
	}
	return evs
}

// ToolSpan is one tool call: the tool's name and the instants its tool_use line and its
// tool_result line were logged.
type ToolSpan struct {
	Name       string
	Start, End time.Time
}

// ReadToolSpans returns one span per tool_use whose non-empty id has a tool_result, in tool_use
// order. A result with no use is ignored and a use with no result gives no span; an event whose id
// is empty is never paired. A span whose two timestamps do not both parse is not made, and a
// tool_use or tool_result line whose timestamp does not parse (or is missing) counts once in bad.
// bad also counts the lines readToolEvents could not read.
func ReadToolSpans(r io.Reader) ([]ToolSpan, int, error) {
	evs, bad, err := readToolEvents(r)
	if err != nil {
		return nil, bad, err
	}
	checked := map[int]bool{}
	for _, ev := range evs {
		if checked[ev.Line] {
			continue
		}
		checked[ev.Line] = true
		if _, perr := ParseTS(ev.TS); perr != nil {
			bad++
		}
	}
	resultTS := map[string]string{}
	for _, ev := range evs {
		if _, seen := resultTS[ev.ID]; ev.Kind == "result" && ev.ID != "" && !seen {
			resultTS[ev.ID] = ev.TS
		}
	}
	var spans []ToolSpan
	for _, ev := range evs {
		endTS, paired := resultTS[ev.ID]
		if ev.Kind != "use" || ev.ID == "" || !paired {
			continue
		}
		start, serr := ParseTS(ev.TS)
		end, eerr := ParseTS(endTS)
		if serr == nil && eerr == nil {
			spans = append(spans, ToolSpan{Name: ev.Name, Start: start, End: end})
		}
	}
	return spans, bad, nil
}
