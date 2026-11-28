package land

import (
	"os"
	"strings"
	"testing"
)

// The gate pairs a landing candidate with the commit it was built on (gt-f82j9k).
const gateGuard, gateAssignment = "ifneq ($(filter land/%,$(GITHUB_REF_NAME)),)", "gate gate-lint gate-test: PRESUBMIT_BASE := HEAD^1"

// TestCandidateGateBaseIsWired fails when a landing candidate is compared with origin/main, not its first parent (gt-f82j9k).
func TestCandidateGateBaseIsWired(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatalf("reading the Makefile: %v", err)
	}
	if !candidateGateBaseWired(string(data)) {
		t.Fatalf("the Makefile has no %q holding %q", gateGuard, gateAssignment)
	}
}

// candidateGateWiredBase is a minimal wired Makefile for the refusal rows.
const candidateGateWiredBase = "# gate (gt-f82j9k)\n" +
	gateGuard + "\n" +
	gateAssignment + "\n" +
	"endif\n\nPRESUBMIT_BASE ?= origin/main\n"

// TestCandidateGateBaseRefusesAnUnwiredMakefile mutates one part of a wired Makefile per row; a row whose text is not in the base once fails (gt-f82j9k).
func TestCandidateGateBaseRefusesAnUnwiredMakefile(t *testing.T) {
	t.Parallel()
	if !candidateGateBaseWired(candidateGateWiredBase) {
		t.Fatal("the wired base Makefile is refused")
	}
	for _, c := range []struct{ name, old, new string }{
		{"the block is absent", gateGuard + "\n" + gateAssignment + "\nendif\n", ""},
		{"the assignment is commented out", gateAssignment, "# " + gateAssignment},
		{"the base is origin/main", gateAssignment, "gate gate-lint gate-test: PRESUBMIT_BASE := origin/main"},
		{"the condition is removed", gateGuard + "\n" + gateAssignment + "\nendif", gateAssignment},
		{"the condition names another prefix", gateGuard, "ifneq ($(filter main/%,$(GITHUB_REF_NAME)),)"},
		{"gate-lint is missing from the target list", gateAssignment, "gate gate-test: PRESUBMIT_BASE := HEAD^1"},
		{"gate-test is missing from the target list", gateAssignment, "gate gate-lint: PRESUBMIT_BASE := HEAD^1"},
	} {
		if n := strings.Count(candidateGateWiredBase, c.old); n != 1 {
			t.Fatalf("%s: %q appears %d times in the wired text, want once", c.name, c.old, n)
		}
		if candidateGateBaseWired(strings.Replace(candidateGateWiredBase, c.old, c.new, 1)) {
			t.Errorf("%s: the check accepted the mutation", c.name)
		}
	}
}

// candidateGateBaseWired reports whether gateGuard opens a conditional holding gateAssignment before its endif (gt-f82j9k).
func candidateGateBaseWired(makefile string) bool {
	lines := strings.Split(makefile, "\n")
	for i, l := range lines {
		if strings.TrimRight(l, " ") != gateGuard {
			continue
		}
		for _, body := range lines[i+1:] {
			switch strings.TrimRight(body, " ") {
			case "endif":
				return false
			case gateAssignment:
				return true
			}
		}
	}
	return false
}
