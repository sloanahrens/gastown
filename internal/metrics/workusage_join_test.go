package metrics

import (
	"slices"
	"testing"
)

func TestJoinWorkUsageCells(t *testing.T) {
	t.Parallel()
	in := []Row{{"bead": "gt-a"}, {"bead": "gt-none"}}
	_, rows := JoinWorkUsage([]string{"bead"}, in, map[string]WorkUsage{"gt-a": {CostUSD: "1.20", WallS: 2, ToolCalls: 3, Edits: 4, TestRuns: 5, FailedTestRuns: 6, Sessions: 7}})
	want := []string{"1.20", "2", "3", "4", "5", "6", "7"}
	for j, name := range workUsageExplainOnly {
		if rows[0][name] != want[j] || rows[1][name] != "" || len(rows[1]) != len(rows[0]) || len(in[0]) != 1 || len(in[1]) != 1 {
			t.Errorf("%s = %q and %q, want %q and empty; input %v unchanged", name, rows[0][name], rows[1][name], want[j], in)
		}
	}
}

func TestJoinWorkUsageHeaderColumnsOnce(t *testing.T) {
	t.Parallel()
	header, rows := JoinWorkUsage([]string{"bead"}, nil, nil)
	again, _ := JoinWorkUsage(header, rows, nil)
	if !slices.Equal(header[1:], workUsageExplainOnly) || !slices.Equal(again, header) {
		t.Errorf("header %v and second %v, want %v twice", header, again, header)
	}
}
