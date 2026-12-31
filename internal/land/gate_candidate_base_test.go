package land

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// defaultBaseAssignment is the only PRESUBMIT_BASE assignment the Makefile may
// hold, so the base-relative gate checks compare from origin/main's merge base.
const defaultBaseAssignment = "PRESUBMIT_BASE ?= origin/main"

// baseAssignRe matches a line assigning PRESUBMIT_BASE, target-specific or not.
var baseAssignRe = regexp.MustCompile(`(^|[^A-Za-z0-9_])PRESUBMIT_BASE\s*(::=|:=|\?=|\+=|!=|=)`)

// TestCandidateGateBaseIsNotNarrowed refuses any PRESUBMIT_BASE assignment in
// the Makefile other than the origin/main default, and each mutation row: a
// target-specific assignment, a plain :=, and the other ways to narrow it.
func TestCandidateGateBaseIsNotNarrowed(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatalf("reading the Makefile: %v", err)
	}
	if bad := narrowBaseAssignment(string(data)); bad != "" {
		t.Fatalf("the Makefile narrows PRESUBMIT_BASE: %s", bad)
	}
	landOverride := defaultBaseAssignment + "\nifneq ($(filter land/%,$(GITHUB_REF_NAME)),)\ngate gate-lint gate-test: PRESUBMIT_BASE := HEAD^1\nendif\n"
	for _, c := range []struct{ name, makefile string }{
		{"no assignment", ""},
		{"the default commented out", "# " + defaultBaseAssignment + "\n"},
		{"a land/** target-specific override", landOverride},
		{"a target-specific gate override", defaultBaseAssignment + "\ngate: PRESUBMIT_BASE := HEAD^1\n"},
		{"a plain := assignment", "PRESUBMIT_BASE := origin/main\n"},
		{"a plain = assignment", "PRESUBMIT_BASE = origin/main\n"},
		{"an appended assignment", defaultBaseAssignment + "\nPRESUBMIT_BASE += HEAD^1\n"},
		{"an override assignment", "override PRESUBMIT_BASE := HEAD^1\n"},
		{"two default assignments", defaultBaseAssignment + "\n" + defaultBaseAssignment + "\n"},
	} {
		if narrowBaseAssignment(c.makefile) == "" {
			t.Errorf("%s: the check accepted the mutation", c.name)
		}
	}
}

// narrowBaseAssignment returns the first line assigning PRESUBMIT_BASE other
// than defaultBaseAssignment, or "" when the default is the only assignment.
func narrowBaseAssignment(makefile string) string {
	defaults := 0
	for _, line := range strings.Split(makefile, "\n") {
		code, _, _ := strings.Cut(line, "#")
		code = strings.TrimSpace(code)
		if !baseAssignRe.MatchString(code) {
			continue
		}
		if code != defaultBaseAssignment {
			return code
		}
		defaults++
	}
	if defaults != 1 {
		return "want one " + defaultBaseAssignment + " line, found " + strconv.Itoa(defaults)
	}
	return ""
}
