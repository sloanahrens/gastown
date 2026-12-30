package testpolicy

import (
	"strings"
	"testing"
)

func gateUnitTierRecipe(t *testing.T) string {
	t.Helper()
	m := gateRecipe.FindStringSubmatch(string(readMakefile(t)))
	if m == nil {
		t.Fatal("the Makefile has no gate-test recipe")
	}
	return strings.Join(strings.Fields(gateContinued.ReplaceAllString(gateComment.ReplaceAllString(m[1], ""), " ")), " ")
}

// commandFrom returns the simple command in sh starting at start, up to ';' or '&'.
func commandFrom(sh, start string) string {
	i := strings.Index(sh, start)
	if i < 0 {
		return ""
	}
	if j := strings.IndexAny(sh[i:], ";&"); j >= 0 {
		return sh[i : i+j]
	}
	return sh[i:]
}

// TestGateUnitTierPassesTheActionGraph checks the one go test call writes the graph and the tierwall call reading the stream reads it (gt-p11qnl).
func TestGateUnitTierPassesTheActionGraph(t *testing.T) {
	t.Parallel()
	sh := gateUnitTierRecipe(t)
	if n := strings.Count(sh, "go test"); n != 1 {
		t.Fatalf("gate-test runs go test %d times, want the unit tier's one call", n)
	}
	unit := commandFrom(sh, "go test")
	if i, pkg := strings.Index(unit, `$${graph:+-debug-actiongraph="$$graph"}`), strings.Index(unit, "./..."); i < 0 || i <= pkg {
		t.Errorf("the unit tier's go test lacks the graph flag after ./...: %s", unit)
	}
	tw := commandFrom(sh, "cmd/tierwall -slow-tests")
	if !strings.Contains(tw, `$${graph:+-actiongraph="$$graph"}`) || !strings.Contains(tw, `<"$$stream"`) {
		t.Errorf("the tierwall call reading the stream lacks the graph flag: %s", tw)
	}
	const remove = `[ -n "$$graph" ] && rm -f "$$graph"`
	twAt := strings.Index(sh, `tw_rc=$$?;`)
	if strings.Count(sh, remove) != 2 || twAt < 0 || !strings.Contains(sh[twAt:], `rm -f "$$stream"; `+remove) || !strings.Contains(sh, `[ -n "$$stream" ] && rm -f "$$stream"; `+remove) {
		t.Errorf("the graph file is not removed with the stream and in the interrupt trap")
	}
}

// TestGateUnitTierGraphMktempFailureContinues checks a failed mktemp leaves the graph variable empty, turning both flags off, and the gate goes on (gt-p11qnl).
func TestGateUnitTierGraphMktempFailureContinues(t *testing.T) {
	t.Parallel()
	sh := gateUnitTierRecipe(t)
	if cmd := commandFrom(sh, "graph=$$(mktemp)"); cmd != "graph=$$(mktemp) || graph=" {
		t.Fatalf("the graph mktemp branch is %q, want an empty assignment and no exit", cmd)
	}
	if !strings.Contains(sh, `$${graph:+-debug-actiongraph="$$graph"}`) || !strings.Contains(sh, `$${graph:+-actiongraph="$$graph"}`) {
		t.Errorf("gate-test does not gate both graph flags on a non-empty graph")
	}
}
