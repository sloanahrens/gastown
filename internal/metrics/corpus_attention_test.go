package metrics

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCorpusAttentionRowCellsAreTextAndAbsentKeysAreEmpty(t *testing.T) {
	t.Parallel()
	line := `{"ts":"2026-12-20T11:00:00Z","class":"stall","severity":"low","state":"closed","rule":"R2","wake":true}`
	want := Row{"ts": "2026-12-20T11:00:00Z", "class": "stall", "severity": "low", "state": "closed", "rule": "R2", "handled": "", "wake": "true"}
	if row, ok := attentionRow(line); !ok || !reflect.DeepEqual(row, want) {
		t.Fatalf("attentionRow(%s) = %v, %v; want %v", line, row, ok, want)
	}
}

func TestCorpusAttentionRowCellsDropASentenceAndANonTime(t *testing.T) {
	t.Parallel()
	line := `{"ts":"not a time","class":"stall","severity":"low","state":"closed","rule":"the operator paged on-call","wake":true}`
	want := Row{"ts": "", "class": "stall", "severity": "low", "state": "closed", "rule": "", "handled": "", "wake": "true"}
	if row, ok := attentionRow(line); !ok || !reflect.DeepEqual(row, want) {
		t.Fatalf("attentionRow(%s) = %v, %v; want %v", line, row, ok, want)
	}
}

func TestCorpusAttentionRowCellsBoolColumnsDropASentenceInHandled(t *testing.T) {
	t.Parallel()
	line := `{"ts":"2026-12-20T11:00:00Z","class":"stall","severity":"low","state":"closed","rule":"R2","handled":"the operator paged on-call","wake":true}`
	want := Row{"ts": "2026-12-20T11:00:00Z", "class": "stall", "severity": "low", "state": "closed", "rule": "R2", "handled": "", "wake": "true"}
	if row, ok := attentionRow(line); !ok || !reflect.DeepEqual(row, want) {
		t.Fatalf("attentionRow(%s) = %v, %v; want handled %q (a string with spaces is not a cell) and wake %q", line, row, ok, "", "true")
	}
}

func TestCorpusAttentionRowKeepsTextAndKeyOutOfEveryCell(t *testing.T) {
	t.Parallel()
	line := `{"ts":"2026-12-20T10:00:00Z","class":"gate","severity":"high","state":"open","rule":"R7","handled":true,"wake":true,"text":"operator paged the on-call, see gt-zz9","key":"gt-zz9"}`
	want := Row{"ts": "2026-12-20T10:00:00Z", "class": "gate", "severity": "high", "state": "open", "rule": "R7", "handled": "true", "wake": "true"}
	if row, ok := attentionRow(line); !ok || !reflect.DeepEqual(row, want) {
		t.Fatalf("attentionRow(%s) = %v, %v; want %v, with no cell holding the text or key", line, row, ok, want)
	}
}

func TestCorpusAttentionRowRefusesALineThatIsNoEvent(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		`attention: gate high open`,
		`["2026-12-20T10:00:00Z"]`,
		`null`,
		`{"class":null}`,
		`{"rule":{"id":"R7"}}`,
		`{"class":"gate"} {"class":"stall"}`,
	} {
		if row, ok := attentionRow(line); ok {
			t.Fatalf("attentionRow(%s) = %v, true; want the line refused", line, row)
		}
	}
}

func attentionEnv(events []string) Env {
	path := filepath.Join("/town", ".runtime", "attention", "events.jsonl")
	return Env{Town: "/town", ReadFile: func(name string) ([]byte, error) {
		if name != path || events == nil {
			return nil, os.ErrNotExist
		}
		return []byte(strings.Join(events, "\n") + "\n"), nil
	}}
}

func TestCorpusAttentionPublishWritesTheHeaderAndTheEventRows(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env := attentionEnv([]string{
		`{"ts":"2026-12-20T10:00:00Z","class":"gate","severity":"high","state":"open","rule":"R7","handled":true,"wake":true}`,
		`attention: gate high open`,
		`{"ts":"2026-12-20T11:00:00Z","class":"stall","severity":"low","state":"closed","rule":"R2","wake":true}`,
	})
	if err := publishCorpusAttention(env, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "attention-events.csv"))
	want := "ts,class,severity,state,rule,handled,wake\r\n2026-12-20T10:00:00Z,gate,high,open,R7,true,true\r\n2026-12-20T11:00:00Z,stall,low,closed,R2,,true\r\n"
	if err != nil || string(got) != want {
		t.Errorf("attention-events.csv = %q, %v; want %q", got, err, want)
	}
}

func TestCorpusAttentionPublishRemovesAStaleFileWhenTheEventsFileIsMissing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "attention-events.csv"), []byte("ts\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publishCorpusAttention(attentionEnv(nil), dir); err == nil || !strings.Contains(err.Error(), filepath.Join("/town", ".runtime", "attention", "events.jsonl")) {
		t.Fatalf("publishCorpusAttention = %v, want an error naming the events file", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "attention-events.csv")); !os.IsNotExist(err) {
		t.Errorf("attention-events.csv: %v; want the stale file removed", err)
	}
}

func TestCorpusAttentionPublishIsOneCorpusPublisherEntry(t *testing.T) {
	t.Parallel()
	n := 0
	for _, p := range corpusPublishers() {
		if p.Name == "attention-events.csv" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("corpusPublishers() has %d attention-events.csv entries, want 1", n)
	}
}
