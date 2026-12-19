package metrics

import (
	"slices"
	"testing"
)

func TestJoinHelpsCountsNamedBeadAndZeroesUnnamed(t *testing.T) {
	t.Parallel()
	in := []Row{{"bead": "gt-a"}, {"bead": "gt-none"}}
	_, rows := JoinHelps([]string{"bead"}, in, map[string]int{"gt-a": 2})
	if rows[0]["help_count"] != "2" || rows[1]["help_count"] != "0" {
		t.Errorf("help_count = %q and %q, want 2 and 0 (named bead and unnamed bead)", rows[0]["help_count"], rows[1]["help_count"])
	}
}

func TestJoinHelpsAppendsExplainOnlyColumnOnce(t *testing.T) {
	t.Parallel()
	header, _ := JoinHelps([]string{"bead"}, nil, nil)
	again, _ := JoinHelps(header, nil, nil)
	want := append([]string{"bead"}, helpExplainOnly...)
	if !slices.Equal(header, want) || !slices.Equal(again, want) {
		t.Fatalf("header %v and second %v; want %v twice", header, again, want)
	}
}

func TestJoinHelpsLeavesInputRowsUnchanged(t *testing.T) {
	t.Parallel()
	in := []Row{{"bead": "gt-a"}}
	JoinHelps([]string{"bead"}, in, map[string]int{"gt-a": 3})
	if len(in[0]) != 1 || in[0]["help_count"] != "" {
		t.Errorf("input row = %v, want it unchanged with only the bead key", in[0])
	}
}
