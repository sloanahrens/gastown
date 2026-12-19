package metrics

import (
	"maps"
	"slices"
	"testing"
)

func TestJoinCIFailures(t *testing.T) {
	t.Parallel()
	inRows := []Row{{"bead": "gt-a"}, {"bead": "gt-none"}}
	f := map[string]CIFailures{"gt-a": {Lines: 4, Tests: 2, Packages: 1, Unparsed: 3}}
	header, rows := JoinCIFailures([]string{"bead"}, inRows, f)
	wantHeader := []string{"bead", "ci_fail_lines", "ci_fail_tests", "ci_fail_packages", "ci_fail_unparsed"}
	want := []Row{
		{"bead": "gt-a", "ci_fail_lines": "4", "ci_fail_tests": "2", "ci_fail_packages": "1", "ci_fail_unparsed": "3"},
		{"bead": "gt-none", "ci_fail_lines": "0", "ci_fail_tests": "0", "ci_fail_packages": "0", "ci_fail_unparsed": "0"},
	}
	_, has := inRows[0]["ci_fail_lines"]
	if has || len(inRows[0]) != 1 || !slices.Equal(header, wantHeader) || !slices.EqualFunc(rows, want, maps.Equal) {
		t.Fatalf("join changed its input row or got header %v rows %v, want %v and %v", header, rows, wantHeader, want)
	}
	if again, againRows := JoinCIFailures(header, rows, f); !slices.Equal(again, wantHeader) || !slices.EqualFunc(againRows, want, maps.Equal) {
		t.Errorf("second call = header %v rows %v, want %v and %v", again, againRows, wantHeader, want)
	}
	for _, name := range ciFailExplainOnly {
		if !slices.Contains(joinExplainOnlyColumns(), name) {
			t.Errorf("joinExplainOnlyColumns() = %v, want %s", joinExplainOnlyColumns(), name)
		}
	}
}
