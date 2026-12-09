package daemon

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/session"
)

// seatToolLines is one tool call: its tool_use at start and its tool_result at end.
func seatToolLines(id, name, start, end string) string {
	return `{"type":"assistant","timestamp":"` + start + `","message":{"content":[{"type":"tool_use","id":"` + id + `","name":"` + name + `"}]}}` + "\n" +
		`{"type":"user","timestamp":"` + end + `","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `"}]}}` + "\n"
}

// captureSeatRecord keeps the record the seat's usage writer is given.
func captureSeatRecord(f *seatEndFake) *dashboard.UsageRecord {
	rec := new(dashboard.UsageRecord)
	f.host.seatUsage.write = func(_ string, r dashboard.UsageRecord, _ []string) error { *rec = r; return nil }
	return rec
}

// TestSeatSessionToolsFeedTheRecord: a seat session's spans come from its transcript
// copy and its subagent files, and the written record counts them and sums their time.
func TestSeatSessionToolsFeedTheRecord(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	f := newSeatEndFake(t)
	folder := filepath.Join(session.SandboxTranscriptCopyDir(f.town, endRig, endPolecat), session.SandboxTranscriptFolder(endRig, endPolecat))
	writeUsageTranscript(t, filepath.Join(folder, "main.jsonl"), start.Add(time.Hour),
		seatCallLine("main", 100, 0, 20)+seatToolLines("m", "Bash", "2026-11-10T11:00:00Z", "2026-11-10T11:00:02Z"))
	writeUsageTranscript(t, filepath.Join(folder, "main", "subagents", "agent-a.jsonl"), start.Add(time.Hour),
		seatToolLines("s", "Read", "2026-11-10T11:00:03Z", "2026-11-10T11:00:05Z"))
	// A host lister with nothing to offer: the copy is the seat's only source.
	f.host.seatUsage.list = func(_, _ string) ([]string, error) { return nil, nil }
	rec := captureSeatRecord(f)
	if _, _, err := f.host.writeSeatUsage(endRig, endPolecat, sandboxSeatLanding{BeadID: endBead}, start, nil); err != nil {
		t.Fatalf("writing the seat's usage: %v", err)
	}
	if act := rec.Activity; act.ToolCalls != 2 || act.ToolS != 4 {
		t.Errorf("record activity = tool_calls %d, tool_s %d; want 2 and 4: one main call and one subagent's", act.ToolCalls, act.ToolS)
	}
}

// TestSeatSessionToolsBadLineIsIncomplete: a tool line whose timestamp does not
// parse leaves the session incomplete, so the record says so, and the call that
// did parse still counts.
func TestSeatSessionToolsBadLineIsIncomplete(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	f := newSeatEndFake(t)
	seat := filepath.Join(f.town, "transcripts", "main.jsonl")
	writeUsageTranscript(t, seat, start.Add(time.Hour),
		seatToolLines("m", "Bash", "2026-11-10T11:00:00Z", "2026-11-10T11:00:02Z")+
			`{"type":"assistant","timestamp":"not-a-time","message":{"content":[{"type":"tool_use","id":"bad","name":"Read"}]}}`+"\n")
	f.host.seatUsage.list = func(_, _ string) ([]string, error) { return []string{seat}, nil }
	rec := captureSeatRecord(f)
	if _, _, err := f.host.writeSeatUsage(endRig, endPolecat, sandboxSeatLanding{BeadID: endBead}, start, nil); err != nil {
		t.Fatalf("writing the seat's usage: %v", err)
	}
	if rec.Complete {
		t.Error("record is complete, want incomplete: a tool line's timestamp did not parse")
	}
	if got := rec.Activity.ToolCalls; got != 1 {
		t.Errorf("record tool_calls = %d, want 1: the call whose timestamps parse", got)
	}
}
