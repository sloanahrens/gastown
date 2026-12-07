package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofrs/flock"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

// TestNukedSeatSandboxIsRemoved: the removal runs once with the seat's session
// name, silently; a nil removal over a town with no sandbox record returns nil.
func TestNukedSeatSandboxIsRemoved(t *testing.T) {
	t.Parallel()
	const session = "gt-gastown-toast"
	var calls []string
	out := &bytes.Buffer{}
	err := removeNukedSeatSandbox(func(id string) error {
		calls = append(calls, id)
		return nil
	}, polecat.WithSandboxSeatLock, t.TempDir(), "gastown", "toast", session, false, false, out)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if len(calls) != 1 || calls[0] != session || out.Len() != 0 {
		t.Fatalf("calls = %q, output = %q; want exactly [%q] and no output", calls, out.String(), session)
	}
	if err := removeNukedSeatSandbox(nil, polecat.WithSandboxSeatLock, t.TempDir(), "gastown", "toast", session, false, false, out); err != nil {
		t.Fatalf("nil removal over a town with no sandbox record = %v, want nil", err)
	}
}

// TestNukedSeatSandboxRefusal: a refused removal stops the nuke unless --force
// and --acknowledge-unpreserved are both given; with both the nuke proceeds and
// names the session and cause it left behind.
func TestNukedSeatSandboxRefusal(t *testing.T) {
	t.Parallel()
	const session = "gt-gastown-toast"
	cause := errors.New("its push was refused")
	cases := []struct {
		name       string
		force, ack bool
		blocked    bool
	}{
		{"no override", false, false, true},
		{"--force alone", true, false, true},
		{"--acknowledge-unpreserved alone", false, true, true},
		{"--force with --acknowledge-unpreserved", true, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := &bytes.Buffer{}
			err := removeNukedSeatSandbox(func(string) error { return cause },
				polecat.WithSandboxSeatLock, t.TempDir(), "gastown", "toast", session, tc.force, tc.ack, out)
			if !tc.blocked {
				if err != nil {
					t.Fatalf("err = %v, want nil under the override", err)
				}
				for _, want := range []string{session, cause.Error()} {
					if !strings.Contains(out.String(), want) {
						t.Errorf("output %q must name %q", out.String(), want)
					}
				}
				return
			}
			if err == nil {
				t.Fatal("err = nil, want the removal refused")
			}
			for _, want := range []string{"gastown/toast", cause.Error()} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q must name %q", err, want)
				}
			}
		})
	}
}

// TestNukedSeatSandboxRemovalHoldsTheSeatLock: the removal runs under the seat's lock, which is free when the step returns.
func TestNukedSeatSandboxRemovalHoldsTheSeatLock(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	lockPath := filepath.Join(townRoot, "gastown", ".runtime", "locks", "polecat-toast.lock")
	ran := false
	err := removeNukedSeatSandbox(func(string) error {
		ran = true
		probe := flock.New(lockPath)
		free, perr := probe.TryLock()
		_ = probe.Unlock()
		if perr != nil || free {
			t.Errorf("removal ran with the seat's lock free (free = %v, err = %v)", free, perr)
		}
		return nil
	}, polecat.WithSandboxSeatLock, townRoot, "gastown", "toast", "gt-gastown-toast", false, false, &bytes.Buffer{})
	probe := flock.New(lockPath)
	free, perr := probe.TryLock()
	_ = probe.Unlock()
	if err != nil || !ran || perr != nil || !free {
		t.Fatalf("err = %v, ran = %v, lock free = %v (%v); want nil, the removal run and the lock free", err, ran, free, perr)
	}
}

// TestNukedSeatSandboxLockBusy: a busy lock runs no removal and stops the nuke; only --force with --acknowledge-unpreserved proceeds, naming the session.
func TestNukedSeatSandboxLockBusy(t *testing.T) {
	t.Parallel()
	busy := func(_, _ string, _ func() error) error { return polecat.ErrSandboxSeatLockBusy }
	for _, tc := range []struct {
		name     string
		override bool
	}{{"no override", false}, {"--force with --acknowledge-unpreserved", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			removals := 0
			err := removeNukedSeatSandbox(func(string) error { removals++; return nil }, busy,
				t.TempDir(), "gastown", "toast", "gt-gastown-toast", tc.override, tc.override, &bytes.Buffer{})
			if tc.override {
				if removals != 0 || err != nil {
					t.Fatalf("removals = %d, err = %v; want 0 and nil under the override", removals, err)
				}
				return
			}
			if removals != 0 || err == nil || !strings.Contains(err.Error(), "gt-gastown-toast") ||
				!strings.Contains(err.Error(), polecat.ErrSandboxSeatLockBusy.Error()) {
				t.Fatalf("removals = %d, err = %v; want 0 and the busy lock refused naming the session and cause", removals, err)
			}
		})
	}
}

// driveNukeWithSandboxStep runs the fixture's nuke with preserve as its
// self-preserve push and remove as its sandbox-removal step.
func driveNukeWithSandboxStep(f *nukeE2E, moleculeBeads beads.Client,
	preserve func(string) (preserveOutcome, error), remove func(string) error) error {
	releaser := &recordingReleaser{
		fakeWorkReleaser: &fakeWorkReleaser{beads: map[string][2]string{nukeE2EBead: {"hooked", nukeE2EAgent}}},
		sandboxGone:      func() bool { _, err := os.Stat(f.polecatAt); return err != nil },
	}
	r := &rig.Rig{Name: nukeE2ERig, Path: f.rigPath}
	mgr := polecat.NewManagerWithStore(r, nil, nil, townRegistry(), f.store)
	return nukePolecatFullWithOptions(nukeE2EPolecat, nukeE2ERig, mgr, r, nukePolecatOptions{
		Deps: &nukeDeps{
			Sessions: &noSession{}, Releaser: releaser, MoleculeBeads: moleculeBeads,
			SurvivingWork: func(string) (string, error) { return "", nil },
			SeatOrigin:    nukeE2EHostSeat, Preserve: preserve, RemoveSandbox: remove,
			Out: &f.out,
		},
	})
}

// TestNukeRemovesTheSeatsHeldSandbox: a seat whose session has ended still has
// its held sandbox and registry record removed — once, with the seat's session
// name, after the preserve step and before the molecule burn and the worktree
// removal.
func TestNukeRemovesTheSeatsHeldSandbox(t *testing.T) {
	t.Parallel()
	f := newNukeE2E(t)
	mol := f.attachMolecule()
	var order, removed []string
	preserve := func(string) (preserveOutcome, error) {
		order = append(order, "preserve")
		return preserveOutcome{RemoteRef: "origin/" + nukeE2EBranch, AlreadyThere: true}, nil
	}
	remove := func(sessionID string) error {
		order = append(order, "remove")
		removed = append(removed, sessionID)
		if len(mol.writes) != 0 {
			t.Errorf("removal ran after the molecule burn: writes = %v", mol.writes)
		}
		if _, err := os.Stat(f.polecatAt); err != nil {
			t.Errorf("removal ran after the worktree was gone: %v", err)
		}
		return nil
	}
	if err := driveNukeWithSandboxStep(f, mol, preserve, remove); err != nil {
		t.Fatalf("nuke returned %v, want nil", err)
	}
	if want := []string{"preserve", "remove"}; fmt.Sprint(order) != fmt.Sprint(want) {
		t.Errorf("steps = %v, want %v", order, want)
	}
	if want := []string{polecatSessionNameIn(nukeE2ERig, nukeE2EPolecat)}; fmt.Sprint(removed) != fmt.Sprint(want) {
		t.Errorf("removal sessions = %v, want %v", removed, want)
	}
	f.assertSandboxGone()
}

// TestNukeStopsWhenTheHeldSandboxCannotBeRemoved: a refused removal is the
// nuke's error and leaves the molecule and the worktree; a nuke the preserve
// gate refuses never calls the removal.
func TestNukeStopsWhenTheHeldSandboxCannotBeRemoved(t *testing.T) {
	t.Parallel()
	cause := errors.New("its push was refused")
	f := newNukeE2E(t)
	mol := f.attachMolecule()
	var removed []string
	preserve := func(string) (preserveOutcome, error) {
		return preserveOutcome{RemoteRef: "origin/" + nukeE2EBranch, AlreadyThere: true}, nil
	}
	err := driveNukeWithSandboxStep(f, mol, preserve, func(id string) error {
		removed = append(removed, id)
		return cause
	})
	if err == nil || !strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("nuke with a refused removal = %v, want it naming %q", err, cause)
	}
	if len(removed) != 1 {
		t.Errorf("removal calls = %v, want exactly one", removed)
	}
	if len(mol.writes) != 0 {
		t.Errorf("molecule writes = %v, want none: a refused removal must not burn it", mol.writes)
	}
	if _, statErr := os.Stat(f.polecatAt); statErr != nil {
		t.Errorf("polecat sandbox gone after a refused removal: %v", statErr)
	}

	// The preserve gate runs before the removal: its refusal never reaches it.
	g := newNukeE2E(t)
	removalCalls := 0
	err = driveNukeWithSandboxStep(g, g.store,
		func(string) (preserveOutcome, error) { return preserveOutcome{}, errors.New("origin unreachable") },
		func(string) error { removalCalls++; return nil })
	if err == nil || !strings.Contains(err.Error(), "refusing to nuke") {
		t.Fatalf("nuke with an unreachable origin = %v, want the preserve refusal", err)
	}
	if removalCalls != 0 {
		t.Errorf("removal calls after a refused preserve = %d, want 0", removalCalls)
	}
}
