package cmd

import (
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
)

// TestPolecatInventoryWriterless is gt-t9yiiw: neither the inventory item nor
// the capacity count may read the agent bead's active_mr, push_failed or
// mr_failed. Each row sets one on the same done, clean seat and requires the
// item and the capacity snapshot to equal the seat without it.
func TestPolecatInventoryWriterless(t *testing.T) {
	t.Parallel()
	const mrID = "gt-mr-writerless"
	index := buildPolecatMRIndex("gastown", []*beads.Issue{mrBead(mrID, "topaz", "gastown", "open", "")})
	env := polecatInventoryEnv{MRs: index, IssueSource: polecatActiveMRReader{index: index}}
	town := t.TempDir()
	fields := func(mutate func(*beads.AgentFields)) *beads.AgentFields {
		f := &beads.AgentFields{AgentState: string(beads.AgentStateDone), CleanupStatus: string(polecat.CleanupClean)}
		if mutate != nil {
			mutate(f)
		}
		return f
	}

	want := buildPolecatInventoryItem("gastown", "topaz", fields(nil), nil, polecatSessionSet{}, env)
	wantCap := polecatCapacitySnapshot{}
	applyAgentFieldsToCapacitySnapshot(&wantCap, town, "gastown", "topaz", fields(nil), nil, polecatSessionSet{})
	for _, tt := range []struct {
		name   string
		mutate func(*beads.AgentFields)
	}{
		{"active_mr", func(f *beads.AgentFields) { f.ActiveMR = mrID }},
		{"push_failed", func(f *beads.AgentFields) { f.PushFailed = true }},
		{"mr_failed", func(f *beads.AgentFields) { f.MRFailed = true }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := buildPolecatInventoryItem("gastown", "topaz", fields(tt.mutate), nil, polecatSessionSet{}, env)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("item with %s = %+v, want the item without it %+v", tt.name, got, want)
			}
			gotCap := polecatCapacitySnapshot{}
			applyAgentFieldsToCapacitySnapshot(&gotCap, town, "gastown", "topaz", fields(tt.mutate), nil, polecatSessionSet{})
			if !reflect.DeepEqual(gotCap, wantCap) {
				t.Fatalf("capacity with %s = %+v, want the capacity without it %+v", tt.name, gotCap, wantCap)
			}
		})
	}
}
