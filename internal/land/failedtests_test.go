package land

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/forgejo"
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

// TestCandidateGateRecordsFailedTests: a red run's row carries the failed test its log names,
// an unreadable log says log_unreadable, and a passed row carries none of the three fields.
func TestCandidateGateRecordsFailedTests(t *testing.T) {
	t.Parallel()
	const redLog = "2026-11-19T10:00:00Z " + runnerTaskLine + "\n2026-11-19T10:00:09Z gate: unit tier (every package)\n" +
		"2026-11-19T10:01:00Z --- FAIL: TestThing (0.01s)\n2026-11-19T10:01:00Z FAIL\tgithub.com/x/a\t0.2s\n" +
		"2026-11-19T10:02:28Z gate: FAILED at unit tier (Go suite, exit 1) after 139s wall\n"
	tests := []struct {
		name      string
		logErr    error
		wantTests []FailedTest
		wantRead  string
	}{
		{"red run names its test", nil, []FailedTest{{Pkg: "github.com/x/a", Test: "TestThing"}}, FailedTestsNamed},
		{"unreadable log says log_unreadable", errors.New("log unreadable"), nil, FailedTestsLogUnreadable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			sha := f.git.Commit(t, f.repo, "main", "candidate", map[string]string{"c.txt": "x\n"})
			client := &fakeForgejo{
				statuses: []forgejo.CommitStatus{status(forgejo.StateFailure, "ci / gate (push)")},
				runs:     []forgejo.ActionRun{recordRun(sha, "failure")},
				jobs:     []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate", Status: "failure"}},
				log:      redLog, logErr: tc.logErr,
			}
			var recs []GateRun
			gate := fastGate(client)
			gate.Recorder = func(r GateRun) { recs = append(recs, r) }
			res := gate.Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
			if res.Err != nil || res.State != CandidateFailed {
				t.Fatalf("Run = state %v err %v; want failed with no error", res.State, res.Err)
			}
			if len(recs) != 1 || !reflect.DeepEqual(recs[0].FailedTests, tc.wantTests) || recs[0].FailedTestsRead != tc.wantRead || recs[0].FailedTestsDropped != 0 {
				t.Fatalf("recorded %+v; want one row with tests %v, read %q", recs, tc.wantTests, tc.wantRead)
			}
		})
	}
	t.Run("passed row carries none", func(t *testing.T) {
		t.Parallel()
		client := &fakeForgejo{runs: []forgejo.ActionRun{{ID: 7, CommitSHA: "c0ffee"}}, jobs: []forgejo.ActionRunJob{{ID: 9, RunID: 7, Name: "gate"}}, log: recordLogPass}
		var recs []GateRun
		gate := fastGate(client)
		gate.Recorder = func(r GateRun) { recs = append(recs, r) }
		gate.record(context.Background(), GateWorkflow{Job: "gate"}, Work{BeadID: "b"}, CandidateResult{
			SHA: "c0ffee", State: CandidatePassed,
			FailedTests: []FailedTest{{Pkg: "p", Test: "TestThing"}}, FailedTestsDropped: 2, FailedTestsRead: FailedTestsNamed,
		})
		if len(recs) != 1 || recs[0].FailedTests != nil || recs[0].FailedTestsDropped != 0 || recs[0].FailedTestsRead != "" {
			t.Fatalf("recorded %+v; want one passed row with none of the three failed-test fields", recs)
		}
	})
}
