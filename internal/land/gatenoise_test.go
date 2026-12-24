package land

import (
	"context"
	"strings"
	"testing"
)

// TestGateNoiseKeepsTheFailureOutOfRedbaseRows: redbase's passing rows must
// not pick the excerpt's source or fill it, block headers must not reach the
// tail, and a log with neither noise kind comes out unchanged (gt-ojcu5z).
func TestGateNoiseKeepsTheFailureOutOfRedbaseRows(t *testing.T) {
	t.Parallel()
	row := gateJobLogLine("internal/cmd/x_test.go:654: TestX passes without the change") + "\n"
	rows := strings.Repeat(row, candidateTailBytes/len(row)+1)
	head := gateJobLog("⭐ Run Main actions/checkout@v4", "=== RUN   TestQueue", "=== PAUSE TestQueue",
		"=== CONT  TestQueue", "=== NAME  TestQueue", "# github.com/x/cmd",
		"./cmd/x/y.go:9:2: undefined: bazzinga", "FAIL\tgithub.com/x/cmd [build failed]")
	tests := []struct {
		name, log, want string
		contains        bool
	}{
		{
			name:     "a build error above 16 KB of redbase rows",
			log:      head + rows + gateJobLog("gate: FAILED at build", "make: *** [Makefile:290: gate] Error 1"),
			want:     "undefined: bazzinga",
			contains: true,
		},
		{
			name: "no noise comes out as before",
			log: gateJobLog("⭐ Run Main actions/checkout@v4", "setting up", "one", "two", "--- FAIL: TestThing (0.01s)",
				"    x_test.go:9: boom", "FAIL", "FAIL\tgithub.com/x/y\t0.2s", "make: *** [Makefile:290: gate] Error 1"),
			want: "one\ntwo\n--- FAIL: TestThing (0.01s)\n    x_test.go:9: boom\nFAIL\nFAIL\tgithub.com/x/y\t0.2s\nmake: *** [Makefile:290: gate] Error 1\n",
		},
		{
			name: "redbase rows go when redbase passed",
			log: gateJobLog("⭐ Run Main actions/checkout@v4",
				"internal/cmd/x_test.go:654: TestX passes without the change",
				"a", "b", "c", "d", "gate: FAILED at build"),
			want: "⭐ Run Main actions/checkout@v4\na\nb\nc\nd\ngate: FAILED at build\n",
		},
		{
			name: "redbase rows stay when redbase failed",
			log: gateJobLog("⭐ Run Main actions/checkout@v4",
				"internal/cmd/x_test.go:654: TestX passes without the change",
				"a", "b", "c", "d", "gate: FAILED at redbase"),
			want: "⭐ Run Main actions/checkout@v4\ninternal/cmd/x_test.go:654: TestX passes without the change\na\nb\nc\nd\ngate: FAILED at redbase\n",
		},
		{
			name: "block header rows go",
			log: gateJobLog("⭐ Run Main actions/checkout@v4", "=== PAUSE TestThing", "=== CONT  TestThing",
				"--- FAIL: TestThing (0.01s)", "    x_test.go:9: boom", "=== NAME  TestThing",
				"FAIL\tgithub.com/x/y\t0.2s", "make: *** [Makefile:290: gate] Error 1"),
			want: "--- FAIL: TestThing (0.01s)\n    x_test.go:9: boom\nFAIL\tgithub.com/x/y\t0.2s\nmake: *** [Makefile:290: gate] Error 1\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			client, sha := redCandidate(t, f, tt.log)
			res := fastGate(client).Run(context.Background(), f.git.Open(f.repo), writeGateWorkflow(t, gateWorkflowYAML), f.work, sha)
			if res.State != CandidateFailed {
				t.Fatalf("state = %v (err %v), want failed", res.State, res.Err)
			}
			if tt.contains {
				if !strings.Contains(res.Tail, tt.want) || strings.Contains(res.Tail, "passes without the change") {
					t.Errorf("tail %q; want it to hold %q and no redbase row", res.Tail, tt.want)
				}
			} else if res.Tail != tt.want {
				t.Errorf("tail = %q; want %q", res.Tail, tt.want)
			}
			for _, line := range strings.Split(res.Tail, "\n") {
				if strings.HasPrefix(line, "=== RUN") || strings.HasPrefix(line, "=== PAUSE") ||
					strings.HasPrefix(line, "=== CONT") || strings.HasPrefix(line, "=== NAME") {
					t.Errorf("tail keeps block header %q", line)
				}
			}
		})
	}
}
