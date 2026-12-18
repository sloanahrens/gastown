package bdgateway

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestCallLogMaxRSSKB: a record's MaxRSSKB is written as max_rss_kb and read back equal; nil writes no key.
func TestCallLogMaxRSSKB(t *testing.T) {
	t.Parallel()
	peak := int64(20480)
	for _, tc := range []struct {
		name string
		rec  CallRecord
		want *int64
	}{
		{"peak", CallRecord{Argv: []string{"show", "gt-abc"}, MaxRSSKB: &peak}, &peak},
		{"no reading", CallRecord{Argv: []string{"list"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := newTestCallLog(t)
			log.Log(tc.rec)
			lines := closedCallLines(t, log, log.Dir())
			if len(lines) != 1 {
				t.Fatalf("call log lines = %d, want 1", len(lines))
			}
			if has := strings.Contains(lines[0], `"max_rss_kb"`); has != (tc.want != nil) {
				t.Fatalf("line carries max_rss_kb = %v, want %v: %s", has, tc.want != nil, lines[0])
			}
			if got := decodeEntry(t, lines[0]).MaxRSSKB; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("written max_rss_kb = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestReadCallsMaxRSSKB: ReadCalls returns a line's max_rss_kb; a line written before the key reads nil.
func TestReadCallsMaxRSSKB(t *testing.T) {
	t.Parallel()
	// Literal lines, as TestTickEffCallEntryCPU has them: a fixture marshaled through the tag would hide a dropped tag.
	older := `{"ts":"2026-11-18T10:00:00Z","class":"read","caller":"older","verb":"show","flags":[],"beads":[],"exit_code":0,"duration_ms":5}`
	newer := `{"ts":"2026-11-18T10:00:01Z","class":"read","caller":"newer","verb":"show","flags":[],"beads":[],"exit_code":0,"duration_ms":5,"max_rss_kb":20480}`
	dir := t.TempDir()
	writeCallLog(t, dir, older, newer)
	got, err := ReadCalls(dir, callLogBase.Add(-time.Second), 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("ReadCalls = %d entries, %v; want 2", len(got), err)
	}
	if got[0].MaxRSSKB != nil {
		t.Errorf("older line max_rss_kb = %d, want none", *got[0].MaxRSSKB)
	}
	if p := got[1].MaxRSSKB; p == nil || *p != 20480 {
		t.Errorf("newer line max_rss_kb = %v, want 20480", p)
	}
}

// TestServeCallMaxRSSKB: a served call's line carries the executor's peak; a call refused before exec carries none.
func TestServeCallMaxRSSKB(t *testing.T) {
	t.Parallel()
	proc := newExitedFake(0, "", "")
	proc.maxRSS, proc.maxRSSKnown = 20480, true
	log := newTestCallLog(t)
	runner := &fakeRunner{queue: []Process{proc}}
	g := newTestGateway(t, mustStore(t), log, newTestExecutor(t, testWorkspace(t), runner))
	if status := postExec(t, g, testReadToken, Request{Argv: []string{"show", "gt-abc"}, Rig: "gastown"}); status != http.StatusOK {
		t.Fatalf("served call status = %d, want 200", status)
	}
	if status := postExec(t, g, testReadToken, Request{Argv: []string{"sql"}}); status != http.StatusForbidden {
		t.Fatalf("refused call status = %d, want 403", status)
	}
	lines := closedCallLines(t, log, log.Dir())
	if len(lines) != 2 {
		t.Fatalf("call log lines = %d, want 2", len(lines))
	}
	if p := decodeEntry(t, lines[0]).MaxRSSKB; p == nil || *p != 20480 {
		t.Errorf("served call max_rss_kb = %v, want 20480", p)
	}
	if p := decodeEntry(t, lines[1]).MaxRSSKB; p != nil {
		t.Errorf("refused call max_rss_kb = %d, want none", *p)
	}
}
