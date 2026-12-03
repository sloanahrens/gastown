package cmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

type rigReadDB struct {
	issue  *beads.Issue
	fields *beads.AgentFields
	err    error
}

func (d *rigReadDB) GetAgentBeadInStoreOnly(string) (*beads.Issue, *beads.AgentFields, error) {
	return d.issue, d.fields, d.err
}

func TestAgentBeadRetireRigReadReturnsTheRow(t *testing.T) {
	t.Parallel()
	db := &rigReadDB{issue: &beads.Issue{Status: string(beads.StatusClosed)}, fields: &beads.AgentFields{AgentState: string(beads.AgentStateDone)}}
	status, fields, err := readRigRow(setupReconcileTown(t, nil).townRoot, garnetID, rigRowStores{pinned: func(string) rigRowStore { return db }})
	if err != nil || status != string(beads.StatusClosed) || fields == nil || fields.AgentState != string(beads.AgentStateDone) {
		t.Fatalf("readRigRow: %v; got status %q fields %+v, want closed/done", err, status, fields)
	}
}

func TestAgentBeadRetireRigReadRefusesBadRows(t *testing.T) {
	t.Parallel()
	tests := []struct {
		id      string
		err     error
		wantErr string
	}{
		{"hq-deacon", nil, "routes to the town database"},
		{garnetID, errors.New("issue " + garnetID + " is not an agent bead (type=task)"), "not an agent bead"},
		{garnetID, nil, "not present in its rig database"},
		{garnetID, errors.New("dolt connection refused"), "reading rig row"},
	}
	for _, tt := range tests {
		t.Run(tt.wantErr, func(t *testing.T) {
			t.Parallel()
			_, _, err := readRigRow(setupReconcileTown(t, nil).townRoot, tt.id, rigRowStores{pinned: func(string) rigRowStore { return &rigReadDB{err: tt.err} }})
			if err == nil || !strings.Contains(err.Error(), tt.id) || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one naming %q and containing %q", err, tt.id, tt.wantErr)
			}
		})
	}
}
