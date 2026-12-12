package rehearsal_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/cmd"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rehearsal"
)

// TestRehearsalStrandedReadsListItemJSON encodes cmd.PolecatListItem, the type
// `gt polecat list --json` writes, so a renamed or retagged field fails here.
// It lives in the external test package so internal/cmd can import
// internal/seatcheck, which imports this package, without a test import cycle.
func TestRehearsalStrandedReadsListItemJSON(t *testing.T) {
	t.Parallel()
	listing, err := json.Marshal([]cmd.PolecatListItem{
		{Rig: "load", Name: "alpha", State: polecat.StateWorking, Issue: "gt-1", SessionRunning: true},
		{Rig: "load", Name: "beta", State: polecat.StateWorking},
		{Rig: "load", Name: "gamma", State: polecat.StateIdle},
		{Rig: "load", Name: "delta", State: polecat.StateWorking, SessionRunning: true},
	})
	if err != nil {
		t.Fatalf("encoding list items: %v", err)
	}
	got, err := rehearsal.Stranded(listing, "load")
	if err != nil {
		t.Fatalf("Stranded(%s): %v", listing, err)
	}
	if want := []string{"alpha", "beta"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Stranded(%s) = %v, want %v", listing, got, want)
	}
}
