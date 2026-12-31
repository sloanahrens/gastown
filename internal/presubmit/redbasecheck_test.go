package presubmit

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

// redBaseSteps answers RedBaseCheck's plan, tree and judge steps from canned results and records which ran, so the unit tier runs no process and builds no tree.
type redBaseSteps struct {
	plan                                  RedBasePlanResult
	planErr, treeErr, removeErr, judgeErr error
	findings                              []RedBaseFinding
	red                                   int
	noResult                              []RedBaseFinding

	treeCalls, removeCalls int
	files                  []string
}

func (s *redBaseSteps) check(out io.Writer) (bool, error) {
	return RedBaseCheck(
		func() (RedBasePlanResult, error) { return s.plan, s.planErr },
		func(files []string) (string, func() error, error) {
			s.treeCalls++
			s.files = files
			if s.treeErr != nil {
				return "", nil, s.treeErr
			}
			return "tree", func() error { s.removeCalls++; return s.removeErr }, nil
		},
		func(RedBasePlanResult, string) ([]RedBaseFinding, int, []RedBaseFinding, error) {
			return s.findings, s.red, s.noResult, s.judgeErr
		},
		out,
	)
}

// TestRedBaseCheck: no finding is ok whatever red is, a finding is not ok unless red is above zero and then the passes line says so, an empty plan makes no tree, and every failure is returned with the tree removed exactly when it existed.
func TestRedBaseCheck(t *testing.T) {
	t.Parallel()
	plan := RedBasePlanResult{Packages: []RedBasePackage{{Dir: "a", Files: []string{"a/a_test.go"}, Tests: []RedBaseTest{{Name: "TestA", File: "a/a_test.go", Line: 1}}}}}
	finding := RedBaseFinding{Dir: "a", Test: RedBaseTest{Name: "TestA", File: "a/a_test.go", Line: 1}}
	boom := errors.New("boom")
	lineFail := errors.New("passes line write failed")
	for _, tt := range []struct {
		name       string
		steps      redBaseSteps
		writeErr   error
		failNth    int
		wantOK     bool
		wantErr    string
		wantReport string
		wantTree   int
		wantRemove int
	}{
		{"no finding is ok whatever red is", redBaseSteps{plan: plan, red: 3}, nil, 0, true, "",
			"redbase: 1 new or changed test(s) in 1 package(s), 0 passing without the change\n", 1, 1},
		{"a finding is not ok", redBaseSteps{plan: plan, findings: []RedBaseFinding{finding}}, nil, 0, false, "",
			"a/a_test.go:1: TestA passes without the change\nredbase: 1 new or changed test(s) in 1 package(s), 1 passing without the change\n", 1, 1},
		{"findings with a red test are ok and write the passes line", redBaseSteps{plan: plan, findings: []RedBaseFinding{finding}, red: 2}, nil, 0, true, "",
			"a/a_test.go:1: TestA passes without the change\nredbase: 1 new or changed test(s) in 1 package(s), 1 passing without the change\nredbase: passes: 2 new or changed test(s) red without the change\n", 1, 1},
		{"a failed passes line is not ok", redBaseSteps{plan: plan, findings: []RedBaseFinding{finding}, red: 1}, lineFail, 3, false, "passes line write failed", "", 1, 1},
		{"an empty plan makes no tree and reports zero", redBaseSteps{}, nil, 0, true, "",
			"redbase: 0 new or changed test(s) in 0 package(s), 0 passing without the change\n", 0, 0},
		{"a plan with no tests and a not-judged file prints its line and makes no tree", redBaseSteps{plan: RedBasePlanResult{Packages: []RedBasePackage{{Dir: "a", Files: []string{"a/a_test.go"}}}, NotJudged: []string{"plugins/x_test.go"}}}, nil, 0, true, "",
			"redbase: not judged: plugins/x_test.go\nredbase: 0 new or changed test(s) in 0 package(s), 0 passing without the change\n", 0, 0},
		{"a failed plan is returned and no tree is made", redBaseSteps{planErr: boom}, nil, 0, false, "boom", "", 0, 0},
		{"a failed tree is returned and nothing is judged", redBaseSteps{plan: plan, treeErr: boom}, nil, 0, false, "boom", "", 1, 0},
		{"a failed judge is returned with the tree removed", redBaseSteps{plan: plan, judgeErr: boom}, nil, 0, false, "boom", "", 1, 1},
		{"a failed judge is not ok even with a red test", redBaseSteps{plan: plan, findings: []RedBaseFinding{finding}, red: 2, judgeErr: boom}, nil, 0, false, "boom", "", 1, 1},
		{"a failed report is returned with the tree removed", redBaseSteps{plan: plan}, errors.New("device full"), 0, false, "device full", "", 1, 1},
		{"a failed removal is returned, not ok", redBaseSteps{plan: plan, removeErr: boom}, nil, 0, false, "boom", "", 1, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			var out io.Writer = &buf
			switch {
			case tt.failNth > 0:
				out = &failNth{n: tt.failNth, err: tt.writeErr}
			case tt.writeErr != nil:
				out = &failOnce{err: tt.writeErr}
			}
			ok, err := tt.steps.check(out)
			if ok != tt.wantOK {
				t.Errorf("ok = %v, want %v", ok, tt.wantOK)
			}
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("error = %v, want nil", err)
				}
				if buf.String() != tt.wantReport {
					t.Errorf("report = %q, want %q", buf.String(), tt.wantReport)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want one naming %q", err, tt.wantErr)
			}
			if tt.steps.treeCalls != tt.wantTree || tt.steps.removeCalls != tt.wantRemove {
				t.Errorf("tree calls = %d, remove calls = %d; want %d, %d", tt.steps.treeCalls, tt.steps.removeCalls, tt.wantTree, tt.wantRemove)
			}
			if tt.steps.treeCalls > 0 && !slices.Equal(tt.steps.files, []string{"a/a_test.go"}) {
				t.Errorf("tree files = %v, want the plan's files", tt.steps.files)
			}
		})
	}
}

// TestRedBaseCheckNamesTestsWithNoResult: tests the judge reports with no result on base are named in one line after the report, capped at ten with "and K more", on a passing and a failing report verdict alike, no line is written when there are none, and a failed write of the line is returned with a not-ok result.
func TestRedBaseCheckNamesTestsWithNoResult(t *testing.T) {
	t.Parallel()
	plan := RedBasePlanResult{Packages: []RedBasePackage{{Dir: "a", Files: []string{"a/a_test.go"}, Tests: []RedBaseTest{{Name: "TestA", File: "a/a_test.go", Line: 1}}}}}
	finding := RedBaseFinding{Dir: "a", Test: RedBaseTest{Name: "TestA", File: "a/a_test.go", Line: 1}}
	summary := "redbase: 1 new or changed test(s) in 1 package(s), 0 passing without the change\n"
	twelve := make([]RedBaseFinding, 12)
	for i := range twelve {
		twelve[i] = RedBaseFinding{Dir: "a", Test: RedBaseTest{Name: fmt.Sprintf("Test%02d", i+1), File: "a/a_test.go", Line: i + 1}}
	}
	lineFail := errors.New("no-result line write failed")
	for _, tt := range []struct {
		name       string
		steps      redBaseSteps
		failNth    int
		writeErr   error
		wantOK     bool
		wantErr    string
		wantReport string
	}{
		{"names the test with no result for a passing verdict", redBaseSteps{plan: plan, red: 2, noResult: []RedBaseFinding{finding}}, 0, nil, true, "",
			summary + "redbase: 1 of 2 red test(s) had no result on base: a/a_test.go:1 TestA\n"},
		{"writes no line when no test had no result", redBaseSteps{plan: plan, red: 2}, 0, nil, true, "", summary},
		{"twelve tests name ten and count the rest", redBaseSteps{plan: plan, red: 12, noResult: twelve}, 0, nil, true, "",
			summary + "redbase: 12 of 12 red test(s) had no result on base: a/a_test.go:1 Test01, a/a_test.go:2 Test02, a/a_test.go:3 Test03, a/a_test.go:4 Test04, a/a_test.go:5 Test05, a/a_test.go:6 Test06, a/a_test.go:7 Test07, a/a_test.go:8 Test08, a/a_test.go:9 Test09, a/a_test.go:10 Test10 and 2 more\n"},
		{"names the test when the report found a finding", redBaseSteps{plan: plan, findings: []RedBaseFinding{finding}, red: 2, noResult: []RedBaseFinding{finding}}, 0, nil, true, "",
			"a/a_test.go:1: TestA passes without the change\nredbase: 1 new or changed test(s) in 1 package(s), 1 passing without the change\nredbase: passes: 2 new or changed test(s) red without the change\nredbase: 1 of 2 red test(s) had no result on base: a/a_test.go:1 TestA\n"},
		{"a failed line write is returned and not ok", redBaseSteps{plan: plan, red: 2, noResult: []RedBaseFinding{finding}}, 2, lineFail, false, "no-result line write failed", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			var out io.Writer = &buf
			if tt.failNth > 0 {
				out = &failNth{n: tt.failNth, err: tt.writeErr}
			}
			ok, err := tt.steps.check(out)
			if ok != tt.wantOK {
				t.Errorf("ok = %v, want %v", ok, tt.wantOK)
			}
			if tt.wantErr == "" {
				if err != nil || buf.String() != tt.wantReport {
					t.Errorf("error = %v, report = %q; want nil and %q", err, buf.String(), tt.wantReport)
				}
				return
			}
			if err == nil || !errors.Is(err, tt.writeErr) || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want one naming %q", err, tt.wantErr)
			}
		})
	}
}

// failNth fails its nth write and accepts the rest, so a row can fail the passes line after the report's own lines.
type failNth struct {
	n   int
	err error
}

func (f *failNth) Write(p []byte) (int, error) {
	f.n--
	if f.n == 0 {
		return 0, f.err
	}
	return len(p), nil
}
