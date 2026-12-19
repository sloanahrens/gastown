package metrics

import (
	"slices"
	"testing"
)

func TestJoinRespawns(t *testing.T) {
	t.Parallel()
	in := []Row{{"bead": "gt-a"}, {"bead": "gt-none"}}
	header, rows := JoinRespawns([]string{"bead"}, in, map[string]int{"gt-a": 3})
	again, _ := JoinRespawns(header, rows, nil)
	wantHeader := []string{"bead", "respawn_count"}
	if !slices.Equal(header, wantHeader) || !slices.Equal(again, wantHeader) || len(in[0]) != 1 {
		t.Fatalf("header %v and second %v, input row %v; want %v twice and the row unchanged", header, again, in[0], wantHeader)
	}
	if rows[0]["respawn_count"] != "3" || rows[1]["respawn_count"] != "0" {
		t.Errorf("respawn_count = %q and %q, want 3 and 0", rows[0]["respawn_count"], rows[1]["respawn_count"])
	}
	if !slices.Contains(joinExplainOnlyColumns(), "respawn_count") {
		t.Errorf("joinExplainOnlyColumns() = %v, want respawn_count", joinExplainOnlyColumns())
	}
}
