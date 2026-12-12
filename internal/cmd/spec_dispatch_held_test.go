package cmd

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/specdispatch"
)

// TestSpecDispatchHeldBeadIsADeferral: a hook write another actor's hold
// refuses is a deferral, not a defect of the bead. The holder owns the work, so
// the dispatcher adds neither the failed label nor a note and the next tick
// slings it again once the holder lets go (gt-0ndhcw). The bond-lock and
// store-unavailable deferrals beside it stay pinned by
// TestSpecDispatchOrdinaryFailureStillLabels and
// TestSpecDispatchStoreUnavailableIsADeferral.
func TestSpecDispatchHeldBeadIsADeferral(t *testing.T) {
	t.Parallel()
	f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
	f.slingErrs["gt-a"] = []error{fmt.Errorf("failed to hook bead: %w", fmt.Errorf("hooking bead refused: %w: %w", ErrBeadHeld,
		errors.New(`cannot reassign gt-a: held by "town/crew/overseer" (in_progress); coordinate with the holder`)))}
	r := runSpecDispatchCycle(f.env())
	if len(r.Failed) != 0 || len(r.Deferred) != 1 || len(f.slung) != 0 {
		t.Fatalf("failed %+v deferred %+v slung %v; want one deferred, nothing failed or slung", r.Failed, r.Deferred, f.slung)
	}
	if slices.Contains(f.labels["gt-a"], specdispatch.DispatchFailedLabel) {
		t.Errorf("labels = %v, want no %s", f.labels["gt-a"], specdispatch.DispatchFailedLabel)
	}
	if n := len(f.notes["gt-a"]); n != 0 {
		t.Errorf("annotated %d times, want none", n)
	}
	const wantPrefix = "gt-a: sling deferred, the bead is held by another actor: "
	if line := r.Deferred[0].Line; !strings.HasPrefix(line, wantPrefix) {
		t.Errorf("deferral line = %q, want prefix %q", line, wantPrefix)
	}
}
