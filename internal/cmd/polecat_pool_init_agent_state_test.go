package cmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/polecat"
)

// TestAgentBeadRetireSetStatePoolInit: pool-init creates each polecat and
// prints its created line with the clone path; it writes no agent-bead state
// (the seat's record carries that) and prints no idle-state warning. A failed
// add prints FAILED and is not counted.
func TestAgentBeadRetireSetStatePoolInit(t *testing.T) {
	t.Parallel()
	const clone = "/town/gastown/polecats/flint"
	var out strings.Builder
	created := createPoolPolecats(&out, []string{"flint"}, func(name string) (*polecat.Polecat, error) {
		return &polecat.Polecat{Name: name, ClonePath: clone}, nil
	})
	if created != 1 || !strings.Contains(out.String(), clone) {
		t.Fatalf("created %d, output %q; want 1 and the clone path %q", created, out.String(), clone)
	}
	if strings.Contains(out.String(), "idle state") {
		t.Fatalf("output %q prints the retired idle-state warning", out.String())
	}

	out.Reset()
	created = createPoolPolecats(&out, []string{"flint"}, func(string) (*polecat.Polecat, error) {
		return nil, errors.New("add failed")
	})
	if created != 0 || !strings.Contains(out.String(), "FAILED") {
		t.Fatalf("a failed add created %d, output %q; want 0 and FAILED", created, out.String())
	}
}
