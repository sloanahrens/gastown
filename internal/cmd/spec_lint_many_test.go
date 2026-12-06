package cmd

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/specdispatch"
)

// TestLintEachBead: the multi-bead lint runs every distinct id in order and answers the worst code (gt-olajf5).
func TestLintEachBead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		ids       []string
		codes     map[string]int
		want      int
		wantCalls []string
	}{
		{"all clean", []string{"gt-a", "gt-b"}, map[string]int{"gt-a": 0, "gt-b": 0}, 0, []string{"gt-a", "gt-b"}},
		{"a refusal in the middle still runs the rest", []string{"gt-a", "gt-b", "gt-c"}, map[string]int{"gt-a": 0, "gt-b": 1, "gt-c": 0}, 1, []string{"gt-a", "gt-b", "gt-c"}},
		{"needs planning beside a refusal answers 2", []string{"gt-a", "gt-b"}, map[string]int{"gt-a": 1, "gt-b": 2}, 2, []string{"gt-a", "gt-b"}},
		{"no ids answers 1", nil, nil, 1, nil},
		{"a blank id is refused without a lint", []string{"gt-a", "", "gt-b"}, map[string]int{"gt-a": 0, "gt-b": 0}, 1, []string{"gt-a", "gt-b"}},
		{"a repeated id runs once", []string{"gt-a", "gt-b", "gt-a"}, map[string]int{"gt-a": 0, "gt-b": 0}, 0, []string{"gt-a", "gt-b"}},
	} {
		var calls []string
		one := func(id string) int { calls = append(calls, id); return tc.codes[id] }
		if got := lintEachBead(tc.ids, one); got != tc.want {
			t.Fatalf("%s: lintEachBead(%q) = %d, want %d", tc.name, tc.ids, got, tc.want)
		}
		if !slices.Equal(calls, tc.wantCalls) {
			t.Fatalf("%s: one called with %q, want %q", tc.name, calls, tc.wantCalls)
		}
	}
}

// TestSpecLintSeveralBeads: gt spec lint with several ids prints each bead's
// verdict line in order and answers the worst exit code, and a refusal in the
// middle does not stop the later beads; --json and --graph describe one bead,
// so each refuses more than one id before any lint runs (gt-afq2ui).
func TestSpecLintSeveralBeads(t *testing.T) {
	t.Parallel()
	clean := func(id string) specdispatch.Spec { return cleanSpec(id, 2, "2026-01-01") }
	shapeless := clean("gt-b")
	shapeless.Description = specConstraints(nil)
	for _, tc := range []struct {
		name   string
		ids    []string
		specs  map[string]specdispatch.Spec
		asJSON bool
		graph  bool
		// wantLines are the verdict line prefixes, in order.
		wantLines []string
		// wantFlag is the flag a refusal must name; empty is a lint run.
		wantFlag string
		code     int
	}{
		{"two clean beads", []string{"gt-a", "gt-c"}, map[string]specdispatch.Spec{"gt-a": clean("gt-a"), "gt-c": clean("gt-c")}, false, false,
			[]string{"gt-a: spec lint ok", "gt-c: spec lint ok"}, "", 0},
		{"a refusal between two clean beads", []string{"gt-a", "gt-b", "gt-c"}, map[string]specdispatch.Spec{"gt-a": clean("gt-a"), "gt-b": shapeless, "gt-c": clean("gt-c")}, false, false,
			[]string{"gt-a: spec lint ok", "gt-b: spec lint refused", "gt-c: spec lint ok"}, "", 1},
		{"--json refuses several ids", []string{"gt-a", "gt-c"}, nil, true, false, nil, "--json", 0},
		{"--graph refuses several ids", []string{"gt-a", "gt-c"}, nil, false, true, nil, "--graph", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out, errOut bytes.Buffer
			var calls []string
			one := func(id string) int {
				calls = append(calls, id)
				err := runSpecLintAtWith(&out, &errOut, "", id, tc.specs[id], nil, "", nil, false, time.Now(), specLintOpts{})
				code, _ := IsSilentExit(err)
				return code
			}
			err := runSpecLintSeveral(tc.ids, tc.asJSON, tc.graph, one)
			if tc.wantFlag != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantFlag) {
					t.Fatalf("runSpecLintSeveral = %v, want a refusal naming %s", err, tc.wantFlag)
				}
				if len(calls) != 0 {
					t.Errorf("the lint ran on %q, want no lint", calls)
				}
				return
			}
			code, ok := IsSilentExit(err)
			if err != nil && !ok {
				t.Fatalf("runSpecLintSeveral = %v, want a SilentExit %d", err, tc.code)
			}
			if code != tc.code {
				t.Fatalf("exit code = %d, want %d (err %v)", code, tc.code, err)
			}
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if len(lines) != len(tc.wantLines) {
				t.Fatalf("verdict lines = %q, want %q", lines, tc.wantLines)
			}
			for i, want := range tc.wantLines {
				if !strings.HasPrefix(lines[i], want) {
					t.Errorf("verdict line %d = %q, want prefix %q", i, lines[i], want)
				}
			}
		})
	}
}

// TestSpecLintSeveralBeadsNamesAFailure: a failure that is not a verdict — a
// town whose change budget is below zero — is reported per bead and still
// answers the refused code, since the several-bead run has one return to carry
// it (gt-afq2ui).
func TestSpecLintSeveralBeadsNamesAFailure(t *testing.T) {
	t.Parallel()
	root := poolTestTown(t, specTickSettings, specNegativeBudgetDaemon)
	cmd := &cobra.Command{}
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	err := runSpecLintOnWith(cmd, []string{"gt-a", "gt-b"}, root, false, slingStores{}, false, false)
	if code, ok := IsSilentExit(err); !ok || code != specLintExitRefused {
		t.Fatalf("runSpecLintOnWith = %v, want a silent exit %d; stderr: %s", err, specLintExitRefused, errOut.String())
	}
	if got := strings.Count(errOut.String(), "lint_budget_max_lines"); got != 2 {
		t.Errorf("stderr names lint_budget_max_lines %d times, want one per bead (2); stderr: %s", got, errOut.String())
	}
}
