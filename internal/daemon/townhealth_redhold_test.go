package daemon

import (
	"os"
	"testing"

	"github.com/steveyegge/gastown/internal/dispatch"
)

// TestHealthSourceRedHold pins Dispatch's red hold fields (gt-5vku77): the
// published labels in file order, "" with no file, "unreadable" for a file
// that cannot be read, and the town/rig split by scope (gt-k2jghp).
func TestHealthSourceRedHold(t *testing.T) {
	t.Parallel()
	redHold := func(t *testing.T, town string) (string, string) {
		t.Helper()
		got, err := (&healthSources{d: &Daemon{config: &Config{TownRoot: town}}}).Dispatch()
		if err != nil {
			t.Fatalf("Dispatch: %v", err)
		}
		return got.RedHold, got.RigRedHold
	}
	if got, rig := redHold(t, t.TempDir()); got != "" || rig != "" {
		t.Errorf("no file: RedHold = %q, RigRedHold = %q, want both empty", got, rig)
	}
	held := t.TempDir()
	rec := dispatch.RedHoldRecord{Reasons: []dispatch.RedHoldReason{
		{Kind: dispatch.RedHoldSweepRed}, {Kind: dispatch.RedHoldMainRed},
	}}
	if err := dispatch.WriteRedHold(held, rec); err != nil {
		t.Fatalf("WriteRedHold: %v", err)
	}
	if got, rig := redHold(t, held); got != "sweep-red, main-red" || rig != "" {
		t.Errorf("two reasons: RedHold = %q, RigRedHold = %q, want the town labels only", got, rig)
	}
	mixed := t.TempDir()
	if err := dispatch.WriteRedHold(mixed, dispatch.RedHoldRecord{Reasons: []dispatch.RedHoldReason{
		{Kind: dispatch.RedHoldSweepRed}, {Kind: dispatch.RedHoldImagesFailed, Rig: "other"},
	}}); err != nil {
		t.Fatalf("WriteRedHold: %v", err)
	}
	if town, rig := redHold(t, mixed); town != "sweep-red, images-failed (other)" || rig != "" {
		t.Errorf("mixed: RedHold = %q, RigRedHold = %q, want every label in RedHold", town, rig)
	}
	rigOnly := t.TempDir()
	if err := dispatch.WriteRedHold(rigOnly, dispatch.RedHoldRecord{Reasons: []dispatch.RedHoldReason{
		{Kind: dispatch.RedHoldSweepRed, Rig: "gastown"}, {Kind: dispatch.RedHoldBehindMain, Rig: "devops"},
	}}); err != nil {
		t.Fatalf("WriteRedHold: %v", err)
	}
	if town, rig := redHold(t, rigOnly); town != "" || rig != "sweep-red (gastown), behind-main (devops)" {
		t.Errorf("rig only: RedHold = %q, RigRedHold = %q, want the labels in RigRedHold", town, rig)
	}
	broken := t.TempDir()
	if err := os.MkdirAll(dispatch.RedHoldPath(broken), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if got, rig := redHold(t, broken); got != "unreadable" || rig != "" {
		t.Errorf("unreadable file: RedHold = %q, RigRedHold = %q, want %q and empty", got, rig, "unreadable")
	}
}
