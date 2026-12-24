package land

import (
	"fmt"
	"strings"
	"testing"
)

// TestFirstFailureTail: the gate tail opens with the raw log's first failure
// block ahead of today's excerpt; a log with neither block keeps today's
// excerpt and no "..." line; every tail stays within gateTailLines (gt-c1hgs1).
func TestFirstFailureTail(t *testing.T) {
	t.Parallel()
	filler := strings.Repeat(gateJobLog("ok  \tgithub.com/x/filler\t0.1s"), candidateTailBytes/40+1)
	late := gateJobLog("--- FAIL: TestLate (0.02s)", "    late_test.go:4: boom", "FAIL\tgithub.com/x/late\t0.1s",
		"make: *** [Makefile:290: gate] Error 1")
	const lateExcerpt = "ok  \tgithub.com/x/filler\t0.1s\nok  \tgithub.com/x/filler\t0.1s\n--- FAIL: TestLate (0.02s)\n    late_test.go:4: boom\nFAIL\tgithub.com/x/late\t0.1s\nmake: *** [Makefile:290: gate] Error 1\n"
	long := []string{"=== RUN   TestLong"}
	for i := 1; i <= 25; i++ {
		long = append(long, fmt.Sprintf("    long_test.go:%d: message %d", i, i))
	}
	long = append(long, "--- FAIL: TestLong (0.01s)")
	var later []string
	for i := range 8 {
		later = append(later,
			fmt.Sprintf("--- FAIL: TestLater%d (0.01s)", i),
			fmt.Sprintf("    later_test.go:%d: boom %d", i, i),
			fmt.Sprintf("FAIL\tgithub.com/x/later%d\t0.1s", i))
	}
	later = append(later, "make: *** [Makefile:290: gate] Error 1")
	tests := []struct {
		name, log, prefix, exact string
		want, notWant            []string
		capReached               bool
	}{
		{
			name: "build error above the tail",
			log: gateJobLog("⭐ Run Main actions/checkout@v4", "# github.com/x/cmd",
				"./cmd/x/y.go:9:2: undefined: z", "FAIL\tgithub.com/x/cmd [build failed]") + filler + late,
			prefix: "# github.com/x/cmd\n",
			exact:  "# github.com/x/cmd\n./cmd/x/y.go:9:2: undefined: z\n...\n" + lateExcerpt,
		},
		{
			name: "--- FAIL with its message before it",
			log: gateJobLog("⭐ Run Main actions/checkout@v4", "=== RUN   TestQueue",
				"    queue_test.go:41: want 3", "    queue_test.go:42: second",
				"--- FAIL: TestQueue (0.03s)", "FAIL\tgithub.com/x/queue\t0.2s") + filler + late,
			prefix: "    queue_test.go:41: want 3\n",
			exact:  "    queue_test.go:41: want 3\n    queue_test.go:42: second\n--- FAIL: TestQueue (0.03s)\n...\n" + lateExcerpt,
		},
		{
			name:   "no \"=== \" lines",
			log:    gateJobLog("⭐ Run Main actions/checkout@v4", "setting up", "--- FAIL: TestEarly (0.01s)", "FAIL\tgithub.com/x/early\t0.1s") + filler + late,
			prefix: "--- FAIL: TestEarly (0.01s)\n",
			exact:  "--- FAIL: TestEarly (0.01s)\n...\n" + lateExcerpt,
		},
		{
			name:  "\"# \" header with no file:line is no block",
			log:   gateJobLog("⭐ Run Main actions/checkout@v4", "# just a heading", "plain words") + filler + late,
			exact: lateExcerpt,
		},
		{
			name: "neither keeps today's excerpt",
			log: gateJobLog("⭐ Run Main actions/checkout@v4", "ok  \tgithub.com/x/aaa\t0.1s", "one", "two",
				"gate: FAILED at unit tier (unit): exit status 1", "make: *** [Makefile:290: gate] Error 1"),
			exact:   "⭐ Run Main actions/checkout@v4\nok  \tgithub.com/x/aaa\t0.1s\none\ntwo\ngate: FAILED at unit tier (unit): exit status 1\nmake: *** [Makefile:290: gate] Error 1\n",
			notWant: []string{"..."},
		},
		{
			name:       "the 40-line cap",
			log:        gateJobLog(long...) + filler + gateJobLog(later...),
			prefix:     "    long_test.go:7: message 7\n",
			want:       []string{"--- FAIL: TestLong (0.01s)\n...\n--- FAIL: TestLater2 (0.01s)\n", "make: *** [Makefile:290: gate] Error 1\n"},
			notWant:    []string{"long_test.go:6:", "TestLater1"},
			capReached: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := firstFailureTail(tt.log, gateTailLines)
			if tt.exact != "" && got != tt.exact {
				t.Errorf("tail = %q; want %q", got, tt.exact)
			}
			if tt.prefix != "" && !strings.HasPrefix(got, tt.prefix) {
				t.Errorf("tail = %q; want it to open with %q", got, tt.prefix)
			}
			at := 0
			for _, want := range tt.want {
				i := strings.Index(got[at:], want)
				if i < 0 {
					t.Fatalf("tail = %q; want %q in order from offset %d", got, want, at)
				}
				at += i + len(want)
			}
			for _, line := range tt.notWant {
				if strings.Contains(got, line) {
					t.Errorf("tail = %q; want none of %q", got, line)
				}
			}
			n := strings.Count(got, "\n")
			if n > gateTailLines {
				t.Errorf("tail is %d lines, over the %d-line budget: %q", n, gateTailLines, got)
			}
			if tt.capReached && n != gateTailLines {
				t.Errorf("tail is %d lines, want the %d-line cap reached: %q", n, gateTailLines, got)
			}
			if got := firstFailureTail(tt.log, 0); got != "" {
				t.Errorf("budget 0 tail = %q, want empty", got)
			}
			if tt.prefix != "" {
				first := strings.SplitN(tt.prefix, "\n", 2)[0]
				if got := firstFailureTail(tt.log, 1); got != first+"\n" {
					t.Errorf("budget 1 tail = %q, want %q", got, first+"\n")
				}
			}
		})
	}
}
