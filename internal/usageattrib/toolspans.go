package usageattrib

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path"
	"regexp"
	"strings"
	"time"
)

// toolEvent is a tool_use ("use", with Name and, for Bash, a cleaned Cmd) or tool_result ("result",
// ID is its tool_use_id) block. TS is the line's timestamp, unparsed; Line is 1-based.
type toolEvent struct {
	Kind, ID, Name, TS, Cmd string
	Line                    int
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
			if ev.Name == "Bash" {
				in, _ := objectField(b, "input")
				cmd, _ := stringValue(in, "command")
				ev.Cmd = commandWord(cmd)
			}
		} else {
			ev.ID, _ = stringValue(b, "tool_use_id")
		}
		evs = append(evs, ev)
	}
	return evs
}

// ToolSpan is one tool call: the tool's name and the instants its tool_use line and its
// tool_result line were logged. Open is true when no result came: End is then the last timestamp
// read from a tool event, a lower bound on the call's length.
type ToolSpan struct {
	Name       string
	Cmd        string // first word of a Bash call's command, cleaned; empty for another tool
	Start, End time.Time
	Open       bool
}

// ReadToolSpans returns one span per tool_use with a non-empty id, in tool_use order: closed when
// a tool_result names its id, Open when none does. An open span ends at the last tool event's
// timestamp, or at its start when no event was read after it. A result with no use, and an event
// whose id is empty, make no span; a closed span whose two timestamps do not both parse is not
// made, and a tool_use or tool_result line whose timestamp does not parse counts once in bad, as
// do lines readToolEvents cannot decode. A Bash span's Cmd is its command's first word, cleaned by
// commandWord; an empty or non-string command reads "other", and any other tool's is empty.
func ReadToolSpans(r io.Reader) ([]ToolSpan, int, error) {
	evs, bad, err := readToolEvents(r)
	if err != nil {
		return nil, bad, err
	}
	checked := map[int]bool{}
	var last time.Time
	for _, ev := range evs {
		if checked[ev.Line] {
			continue
		}
		checked[ev.Line] = true
		if t, perr := ParseTS(ev.TS); perr != nil {
			bad++
		} else {
			last = t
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
		if ev.Kind != "use" || ev.ID == "" {
			continue
		}
		start, serr := ParseTS(ev.TS)
		if serr != nil {
			continue
		}
		endTS, paired := resultTS[ev.ID]
		if !paired {
			end := start
			if last.After(start) {
				end = last
			}
			spans = append(spans, ToolSpan{Name: ev.Name, Cmd: ev.Cmd, Start: start, End: end, Open: true})
			continue
		}
		if end, eerr := ParseTS(endTS); eerr == nil {
			spans = append(spans, ToolSpan{Name: ev.Name, Cmd: ev.Cmd, Start: start, End: end})
		}
	}
	return spans, bad, nil
}

var (
	wordRE   = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,32}$`)
	assignRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

// commandWord returns the first word of a shell command, cleaned: leading NAME=value words are
// skipped and a path is cut to its base name; a word outside [A-Za-z0-9._+-]{1,32}, an empty
// command, and a command with no word read "other". No argument is kept.
func commandWord(command string) string {
	for _, w := range strings.Fields(command) {
		if assignRE.MatchString(w) {
			continue
		}
		if b := path.Base(w); wordRE.MatchString(b) {
			return b
		}
		return "other"
	}
	return "other"
}
