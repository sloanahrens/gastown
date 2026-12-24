package testpolicy

import (
	"fmt"
	"go/token"
	"strings"
	"testing"
)

func TestWriteFindings(t *testing.T) {
	t.Parallel() // unit tier: in-memory buffer, no I/O
	cases := []struct {
		name string
		vs   []Violation
		want string
	}{
		{"empty slice writes nothing", nil, ""},
		{
			"one violation is one unindented line",
			[]Violation{{Pos: token.Position{Filename: "a/a_test.go", Line: 12, Column: 3}, Rule: RuleParallel, Msg: "TestA does not call t.Parallel()"}},
			"a/a_test.go:12:3: [parallel] TestA does not call t.Parallel()\n",
		},
		{
			"violations keep slice order",
			[]Violation{
				{Pos: token.Position{Filename: "b/b_test.go", Line: 7, Column: 2}, Rule: RuleNoSleep, Msg: "calls time.Sleep"},
				{Pos: token.Position{Filename: "a/a_test.go", Line: 9, Column: 1}, Rule: RuleNoEnv, Msg: "calls os.Setenv"},
			},
			"b/b_test.go:7:2: [no-sleep] calls time.Sleep\na/a_test.go:9:1: [no-env] calls os.Setenv\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf strings.Builder
			writeFindings(&buf, tc.vs)
			if got := buf.String(); got != tc.want {
				t.Errorf("writeFindings = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReportViolations(t *testing.T) {
	t.Parallel() // unit tier: a recording fail and an in-memory store
	v := Violation{Pos: token.Position{Filename: "d/d_test.go", Line: 3, Column: 1}, Rule: RuleNoEnv, Msg: "calls os.Setenv"}
	cases := []struct {
		name      string
		vs        []Violation
		wantStore int
		wantFails []string
	}{
		{"no violations stores nothing and does not fail", nil, 0, nil},
		{"one violation is stored and fails once with its count", []Violation{v}, 1, []string{"1 violation(s), listed after the package's tests"}},
		{"two violations are stored and fail once with their count", []Violation{v, v}, 2, []string{"2 violation(s), listed after the package's tests"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var s findingStore
			var fails []string
			fail := func(format string, args ...any) {
				fails = append(fails, fmt.Sprintf(format, args...))
			}
			reportViolations(fail, &s, tc.vs)
			if len(s.vs) != tc.wantStore {
				t.Errorf("stored %d violations, want %d", len(s.vs), tc.wantStore)
			}
			if strings.Join(fails, "|") != strings.Join(tc.wantFails, "|") {
				t.Errorf("fails = %q, want %q", fails, tc.wantFails)
			}
		})
	}
}

func TestAfterRun(t *testing.T) {
	t.Parallel() // unit tier: a fake run and an in-memory buffer
	cases := []struct {
		name, runOut, want string
		stored             []Violation
		runCode            int
	}{
		{"nothing stored writes only the run's output", "run: ok\n", "run: ok\n", nil, 0},
		{"stored violations follow the run's output and the run's code is returned", "run: FAIL\n", "run: FAIL\nc/c_test.go:4:1: [no-sleep] calls time.Sleep\nc/c_test.go:9:1: [no-sleep] calls time.Sleep\n", []Violation{{Pos: token.Position{Filename: "c/c_test.go", Line: 4, Column: 1}, Rule: RuleNoSleep, Msg: "calls time.Sleep"}, {Pos: token.Position{Filename: "c/c_test.go", Line: 9, Column: 1}, Rule: RuleNoSleep, Msg: "calls time.Sleep"}}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf strings.Builder
			var s findingStore
			s.Add(tc.stored...)
			run := func() int {
				buf.WriteString(tc.runOut)
				return tc.runCode
			}
			code := afterRun(run, &s, &buf)
			if got := buf.String(); got != tc.want || code != tc.runCode {
				t.Errorf("afterRun wrote %q and returned %d, want %q and %d", got, code, tc.want, tc.runCode)
			}
		})
	}
}

func TestWriteFindingsPlainLines(t *testing.T) {
	t.Parallel() // unit tier: an in-memory buffer and store
	for _, tc := range []struct {
		name  string
		store func(*findingStore)
		want  string
	}{
		{"plain line without path and line number gets FAIL: prefix", func(s *findingStore) { s.ls = append(s.ls, "realgit.txt lists gone/x_test.go") }, "FAIL: realgit.txt lists gone/x_test.go\n"},
		{"plain line with path and line number is written unchanged", func(s *findingStore) { s.ls = append(s.ls, "helpers/b_test.go:9:2: [no-git] calls initRepo") }, "helpers/b_test.go:9:2: [no-git] calls initRepo\n"},
		{"violation keeps its String form", func(s *findingStore) {
			s.Add(Violation{Pos: token.Position{Filename: "d/d_test.go", Line: 3, Column: 1}, Rule: RuleNoEnv, Msg: "calls os.Setenv"})
		}, "d/d_test.go:3:1: [no-env] calls os.Setenv\n"},
	} {
		var buf strings.Builder
		var s findingStore
		tc.store(&s)
		afterRun(func() int { return 0 }, &s, &buf)
		if got := buf.String(); got != tc.want {
			t.Errorf("%s: afterRun wrote %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestReportFindings(t *testing.T) {
	t.Parallel() // unit tier: a recording fail and an in-memory store
	for _, tc := range []struct {
		name     string
		lines    []string
		wantFail string
	}{
		{"no findings stores nothing and does not fail", nil, ""},
		{"one finding is stored and fails once with its count", []string{"one finding"}, "1 finding(s), listed after the package's tests"},
		{"two findings are stored and fail once with their count", []string{"one", "two"}, "2 finding(s), listed after the package's tests"},
	} {
		var s findingStore
		var fails []string
		reportFindings(func(format string, args ...any) { fails = append(fails, fmt.Sprintf(format, args...)) }, &s, tc.lines)
		if len(s.ls) != len(tc.lines) || strings.Join(fails, "|") != tc.wantFail {
			t.Errorf("%s: stored %d findings, fails %q; want %d, %q", tc.name, len(s.ls), fails, len(tc.lines), tc.wantFail)
		}
	}
}
