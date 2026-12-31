package land

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// TestFailedTestsFromLog: a timestamped gate log names its failing tests with their packages;
// a log naming none reads none_named, a capped one keeps failedTestsKept and counts the rest.
func TestFailedTestsFromLog(t *testing.T) {
	t.Parallel()
	var many strings.Builder
	for i := range 22 {
		fmt.Fprintf(&many, "2026-11-19T10:01:00Z --- FAIL: TestN%d (0.00s)\n2026-11-19T10:01:00Z FAIL\tgithub.com/x/p%d\t0.1s\n", i, i)
	}
	wantKept := make([]FailedTest, 20)
	for i := range wantKept {
		wantKept[i] = FailedTest{Pkg: fmt.Sprintf("github.com/x/p%d", i), Test: fmt.Sprintf("TestN%d", i)}
	}
	long := strings.Repeat("A", gateRunTextMax)
	tests := []struct {
		name    string
		log     string
		want    []FailedTest
		dropped int
		read    string
	}{
		{
			"two tests in two packages",
			"2026-11-19T10:01:00Z --- FAIL: TestAlpha (0.01s)\n2026-11-19T10:01:00Z FAIL\tgithub.com/x/a\t0.2s\n2026-11-19T10:01:05Z --- FAIL: TestBeta (0.02s)\n2026-11-19T10:01:05Z FAIL\tgithub.com/x/b\t0.3s\n",
			[]FailedTest{{Pkg: "github.com/x/a", Test: "TestAlpha"}, {Pkg: "github.com/x/b", Test: "TestBeta"}},
			0, FailedTestsNamed,
		},
		{"twenty-two tests keep twenty and count two", many.String(), wantKept, 2, FailedTestsNamed},
		{
			"a build failure names no test",
			"2026-11-19T10:01:00Z # github.com/x/d\n2026-11-19T10:01:00Z FAIL\tgithub.com/x/d [build failed]\n",
			nil, 0, FailedTestsNoneNamed,
		},
		{
			"long names are cut to the row limit",
			"2026-11-19T10:01:00Z --- FAIL: Test" + long + " (0.00s)\n2026-11-19T10:01:00Z FAIL\tgithub.com/x/" + long + "\t0.1s\n",
			[]FailedTest{{Pkg: "github.com/x/" + strings.Repeat("A", gateRunTextMax-len("github.com/x/")), Test: "Test" + strings.Repeat("A", gateRunTextMax-len("Test"))}},
			0, FailedTestsNamed,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, dropped, read := failedTestsFromLog(tc.log)
			if !reflect.DeepEqual(got, tc.want) || dropped != tc.dropped || read != tc.read {
				t.Errorf("failedTestsFromLog() = %v, %d dropped, %q; want %v, %d dropped, %q", got, dropped, read, tc.want, tc.dropped, tc.read)
			}
		})
	}
}
