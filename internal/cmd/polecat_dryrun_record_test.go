package cmd

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

// TestPolecatDryRunRecordStatus: a seat recorded only in its intent record prints its cleanup status (gt-opzonu).
func TestPolecatDryRunRecordStatus(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if _, err := intent.Update(town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "ember"}, func(r *intent.Record) error {
		r.TurnState, r.CleanupStatus = "done", "clean"
		return nil
	}); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	if text := dryRunRecordListing(t, town, nil, nil); !strings.Contains(text, "Cleanup status: clean") {
		t.Errorf("dry-run safety listing lacks the record's cleanup status:\n%s", text)
	}
}

// TestPolecatDryRunRecordUnreadable: an unreadable record prints the cannot-read line and no bead cleanup status (gt-opzonu).
func TestPolecatDryRunRecordUnreadable(t *testing.T) {
	t.Parallel()
	text := dryRunRecordListing(t, t.TempDir(), &beads.AgentFields{CleanupStatus: "clean"},
		func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
			return nil, errors.New("the record cannot be parsed")
		})
	if !strings.Contains(text, "Seat record:") || !strings.Contains(text, "cannot read") {
		t.Errorf("dry-run safety listing lacks the cannot-read Seat record line:\n%s", text)
	}
	if strings.Contains(text, "Cleanup status") {
		t.Errorf("dry-run safety listing prints a bead cleanup status for an unreadable record:\n%s", text)
	}
}

// TestPolecatDryRunRecordNoActiveMR: a bead carrying active_mr draws no Active MR line (gt-opzonu).
func TestPolecatDryRunRecordNoActiveMR(t *testing.T) {
	t.Parallel()
	text := dryRunRecordListing(t, t.TempDir(), &beads.AgentFields{CleanupStatus: "clean", ActiveMR: "mr-1"}, nil)
	if strings.Contains(text, "Active MR") {
		t.Errorf("dry-run safety listing prints an Active MR line:\n%s", text)
	}
}

// dryRunRecordListing prints the listing for seat ember in a town rooted at town, with production seat reads unless seatFields replaces them.
func dryRunRecordListing(t *testing.T, town string, fields *beads.AgentFields, seatFields func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error)) string {
	target := polecatTarget{rigName: "gastown", polecatName: "ember", r: &rig.Rig{Name: "gastown", Path: filepath.Join(town, "gastown")}}
	bd := beadsfake.New()
	if fields != nil {
		fields.RoleType, fields.Rig = "polecat", target.rigName
		id := polecatBeadIDForRig(target.r, target.rigName, target.polecatName)
		if _, err := bd.Create(beads.CreateOptions{ID: id, Title: id, Labels: []string{"gt:agent"}, Priority: -1, Description: beads.FormatAgentDescription(id, fields)}); err != nil {
			t.Fatalf("create agent bead: %v", err)
		}
	}
	var out bytes.Buffer
	displayDryRunSafetyCheckTo(&out, target, &SafetyCheckResult{}, dryRunSafetyReads{
		get: func(string) (*polecat.Polecat, error) { return nil, nil }, bd: bd, seatFields: seatFields})
	return out.String()
}
