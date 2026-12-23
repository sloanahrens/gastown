package metrics

import (
	"maps"
	"strings"
	"testing"
)

func TestCorpusDispatchRowZeroStopIsEmptyAndElapsedIsSeconds(t *testing.T) {
	t.Parallel()
	data := []byte(`{"rig":"gastown","polecat":"nux","nudged_at":"2026-12-23T10:00:00Z","gate_sling_at":"2026-12-23T09:50:00Z","stop_began_at":"2026-12-23T10:12:00Z","stopped_at":"0001-01-01T00:00:00Z","elapsed":90000000000,"checkpointed_at":"2026-12-23T10:13:00Z","pushed_at":"2026-12-23T10:14:00Z"}`)
	row, ok := dispatchRow("gt-x", data)
	want := Row{"bead": "gt-x", "rig": "gastown", "polecat": "nux", "nudged_at": "2026-12-23T10:00:00Z", "gate_sling_at": "2026-12-23T09:50:00Z", "stop_began_at": "2026-12-23T10:12:00Z", "stopped_at": "", "elapsed_s": "90", "checkpointed_at": "2026-12-23T10:13:00Z", "pushed_at": "2026-12-23T10:14:00Z"}
	if !ok || !maps.Equal(row, want) {
		t.Errorf("dispatchRow = %v, %v; want %v, true", row, ok, want)
	}
	for _, col := range dispatchHeader() {
		if _, has := row[col]; !has {
			t.Errorf("row lacks the %s column", col)
		}
	}
}

func TestCorpusDispatchRowNeverCarriesTheBranch(t *testing.T) {
	t.Parallel()
	const branch = "polecat/nux/gt-branch-marker"
	row, ok := dispatchRow("gt-x", []byte(`{"rig":"gastown","polecat":"nux","branch":"`+branch+`","stopped_at":"2026-12-23T10:14:00Z"}`))
	if !ok {
		t.Fatalf("dispatchRow refused a state file with a branch; want a row")
	}
	if _, has := row["branch"]; has {
		t.Errorf("row has a branch key: %v", row)
	}
	for name, cell := range row {
		if strings.Contains(cell, branch) {
			t.Errorf("cell %s = %q holds the branch %q", name, cell, branch)
		}
	}
}

func TestCorpusDispatchRowRefusesDataThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, data string }{
		{"not json", "not json"},
		{"null", "null"},
		{"elapsed as a string", `{"elapsed":"90s"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if row, ok := dispatchRow("gt-x", []byte(tc.data)); ok {
				t.Errorf("dispatchRow(%q) = %v, true; want false", tc.data, row)
			}
		})
	}
}
