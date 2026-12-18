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

// TestSpecDispatchSlingHeldIsADeferral: losing the per-bead sling lock to another
// sling of the bead defers the bead unlabeled; the next tick slings it again once
// the holder's sling ends (gt-n8osqa). The real-lock row pins the lock's refusal.
func TestSpecDispatchSlingHeldIsADeferral(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  func(t *testing.T) error
	}{
		{"engine_wrap", func(*testing.T) error {
			return fmt.Errorf("failed to hook bead: %w", ErrBeadSlingHeld)
		}},
		{"real_lock_text", func(t *testing.T) error {
			townRoot := t.TempDir()
			release, err := tryAcquireSlingBeadLock(townRoot, "gt-a")
			if err != nil {
				t.Fatalf("taking the sling lock: %v", err)
			}
			_, lockErr := tryAcquireSlingBeadLock(townRoot, "gt-a")
			release()
			return lockErr
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
			f.slingErrs["gt-a"] = []error{tc.err(t)}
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
			const wantPrefix = "gt-a: sling deferred, another sling of the bead holds its lock: "
			if line := r.Deferred[0].Line; !strings.HasPrefix(line, wantPrefix) {
				t.Errorf("deferral line = %q, want prefix %q", line, wantPrefix)
			}
			// The fake's sling now succeeds, so a second tick slings the bead only
			// if the deferral left it a candidate.
			runSpecDispatchCycle(f.env())
			if !slices.Equal(f.slung, []string{"gt-a"}) {
				t.Errorf("next tick slung %v, want the bead slung again", f.slung)
			}
		})
	}
}

// TestSpecDispatchSlingHeldOtherFailureStillLabels: any other sling lock failure,
// even one reading like the held text, still labels the bead (gt-n8osqa).
func TestSpecDispatchSlingHeldOtherFailureStillLabels(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
	}{
		{"other_lock_failure", fmt.Errorf("acquiring sling lock for bead gt-a: %w", errors.New("permission denied"))},
		{"held_text_without_sentinel", errors.New("bead gt-a is already being slung; retry after the current assignment completes")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeSpecTown(cleanSpec("gt-a", 1, "2026-09-29T10:00:00Z"))
			f.slingErrs["gt-a"] = []error{tc.err}
			r := runSpecDispatchCycle(f.env())
			if len(r.Failed) != 1 || len(r.Deferred) != 0 || len(f.slung) != 0 {
				t.Fatalf("failed %+v deferred %+v slung %v; want one failed, nothing deferred or slung", r.Failed, r.Deferred, f.slung)
			}
			if !slices.Contains(f.labels["gt-a"], specdispatch.DispatchFailedLabel) {
				t.Errorf("labels = %v, want %s", f.labels["gt-a"], specdispatch.DispatchFailedLabel)
			}
		})
	}
}
