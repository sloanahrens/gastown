package tiersweep

import (
	"bytes"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// skipLines returns the lines a run wrote to stderr that name skipped tests.
func skipLines(stderr *bytes.Buffer) (lines []string) {
	for _, line := range strings.Split(stderr.String(), "\n") {
		if strings.Contains(line, "test(s) skipped:") {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestSkippedTestsAreNamed: a -json package's top-level skips are named on one
// stderr line, sorted and counted, the first five named past that; a package
// with no skip, or whose only skips are subtests, writes no such line.
func TestSkippedTestsAreNamed(t *testing.T) {
	t.Parallel()
	const pkg = "./internal/skips"
	ev := func(action, test string) testEvent {
		return testEvent{Action: action, Package: pkg, Test: test, Elapsed: 1}
	}
	cases := []struct {
		name   string
		events []testEvent
		want   []string
	}{
		{"two skips and a pass", []testEvent{ev("skip", "TestC"), ev("pass", "TestA"), ev("skip", "TestB")},
			[]string{"tier-sweep: integration ./internal/skips: 2 test(s) skipped: TestB, TestC"}},
		{"no skip", []testEvent{ev("pass", "TestA")}, nil},
		{"subtest skips only", []testEvent{ev("skip", "TestA/sub"), ev("pass", "TestA")}, nil},
		{"more than five", []testEvent{ev("skip", "TestG"), ev("skip", "TestC"), ev("skip", "TestA"), ev("skip", "TestF"), ev("skip", "TestB"), ev("skip", "TestE"), ev("skip", "TestD")},
			[]string{"tier-sweep: integration ./internal/skips: 7 test(s) skipped: TestA, TestB, TestC, TestD, TestE, and 2 more"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stderr := &bytes.Buffer{}
			fake := &fakeGo{output: map[string]string{pkg: jsonRun(t, tc.events...)}}
			r := &Runner{Exec: fake.exec, LogDir: t.TempDir(), Timeout: "7m", Stderr: stderr, JSON: true}
			r.Tier(TierIntegration, ".", nil, nil, []string{pkg})
			if got := skipLines(stderr); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("skip lines = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestShardedSkipIsNamed: a skip in one shard is named once on stderr, and the
// package still passes, so its counts, and the summary they make, are a run's
// with no skip.
func TestShardedSkipIsNamed(t *testing.T) {
	t.Parallel()
	f := &shardFake{listed: fixtureTests}
	stderr := &bytes.Buffer{}
	r := shardRunner(t, f, stderr)
	r.Exec = func(dir string, env []string, argv []string, out io.Writer) int {
		if !slices.Contains(argv, "test2json") {
			return f.exec(dir, env, argv, out)
		}
		for _, n := range fixtureTests {
			if !regexp.MustCompile(runFlag(argv)).MatchString(n) {
				continue
			}
			if n == "TestC" {
				writeShardEvent(out, testEvent{Action: "skip", Test: n})
			} else {
				writeShardEvent(out, testEvent{Action: "pass", Test: n, Elapsed: 0.01})
			}
		}
		return 0
	}
	counts := r.Tier(TierIntegration, ".", nil, taggedArgs, []string{fixturePkg})
	want := []string{"tier-sweep: integration ./fixture: 1 test(s) skipped: TestC"}
	if got := skipLines(stderr); !reflect.DeepEqual(got, want) {
		t.Errorf("skip lines = %q, want %q", got, want)
	}
	if !reflect.DeepEqual(counts, Counts{Passed: 1}) {
		t.Errorf("counts = %+v, want one package passed: a skip is not a failure", counts)
	}
}
