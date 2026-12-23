package metrics

import (
	"reflect"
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
