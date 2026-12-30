package bdgateway

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
)

// TestCallRefusalLine: a line carries refusal only for a record that names a
// refusal, and Stats counts that reason once.
func TestCallRefusalLine(t *testing.T) {
	t.Parallel()
	opts := testOptions(t)
	l, err := NewCallLog(opts)
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	l.Log(CallRecord{Class: "read", Caller: "c", Argv: []string{"show", "--json", "gt-abc"}, ExitCode: ExitRefused, Refusal: "forbidden"})
	l.Log(CallRecord{Class: "read", Caller: "c", Argv: []string{"show", "gt-abc"}})
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	lines := readLines(t, filepath.Join(opts.Dir, DefaultCallLogName))
	if len(lines) != 2 {
		t.Fatalf("wrote %d lines, want 2", len(lines))
	}
	if got := decodeLine(t, lines[0])["refusal"]; got != "forbidden" {
		t.Errorf("refused line refusal = %v, want forbidden", got)
	}
	if _, ok := decodeLine(t, lines[1])["refusal"]; ok {
		t.Errorf("unrefused line carries a refusal key")
	}
	if got := l.Stats().Refusals; !reflect.DeepEqual(got, map[string]uint64{"forbidden": 1}) {
		t.Errorf("Refusals = %v, want map[forbidden:1]", got)
	}
}

// TestCallRefusalStatsCap: the reason past maxRefusalKeys is counted under
// otherRefusal. The log writes only the gateway's codes, so the cap is driven
// through countRefusal, the function Log counts a refusal with.
func TestCallRefusalStatsCap(t *testing.T) {
	t.Parallel()
	const reasons = maxRefusalKeys + 1
	counts := map[string]uint64{}
	for i := 0; i < reasons; i++ {
		countRefusal(counts, fmt.Sprintf("reason%02d", i))
	}

	if len(counts) != maxRefusalKeys+1 {
		t.Errorf("kept %d refusal keys, want %d", len(counts), maxRefusalKeys+1)
	}
	if n := counts[otherRefusal]; n != 1 {
		t.Errorf("refusals[%s] = %d, want 1", otherRefusal, n)
	}
	if _, ok := counts[fmt.Sprintf("reason%02d", maxRefusalKeys)]; ok {
		t.Errorf("reason%02d kept its own key past the cap", maxRefusalKeys)
	}
}

// TestCallRefusalRecent: Stats returns the newest 128 refused calls with time,
// actor and verb, oldest first; a successful call adds none, the 129th drops the
// oldest, and a changed snapshot leaves Stats.
func TestCallRefusalRecent(t *testing.T) {
	t.Parallel()
	l, err := NewCallLog(testOptions(t))
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	for i := range maxRecentRefusals + 1 {
		l.Log(CallRecord{Argv: []string{"show", "gt-abc"}, ExitCode: ExitRefused, Refusal: "forbidden", Actor: fmt.Sprintf("actor-%03d", i)})
	}
	l.Log(CallRecord{Argv: []string{"list"}, Actor: "town/crew/y"})
	got := l.Stats().RecentRefusals
	if len(got) != maxRecentRefusals {
		t.Fatalf("RecentRefusals has %d entries, want %d", len(got), maxRecentRefusals)
	}
	if got[0].Actor != "actor-001" || got[len(got)-1].Actor != "actor-128" {
		t.Errorf("RecentRefusals spans %q..%q, want actor-001..actor-128", got[0].Actor, got[len(got)-1].Actor)
	}
	if want := (RecentRefusal{At: fixedNow(), Actor: "actor-001", Verb: "show"}); !reflect.DeepEqual(got[0], want) {
		t.Errorf("RecentRefusals[0] = %+v, want %+v", got[0], want)
	}
	got[0].Actor = "changed"
	if next := l.Stats().RecentRefusals; next[0].Actor != "actor-001" {
		t.Errorf("Stats slice changed: first actor = %q, want actor-001", next[0].Actor)
	}
}
