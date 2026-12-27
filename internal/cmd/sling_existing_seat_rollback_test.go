package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// lostReplyStore is a hook store whose connection dies mid-write: Update
// either applies the write and then reports the dead connection (commit), or
// reports it without touching the bead. Reads keep answering, as they do once
// the caller reconnects.
type lostReplyStore struct {
	slingFake
	h      *slingHarness
	commit bool
}

func (s *lostReplyStore) Show(id string) (*beads.Issue, error) {
	b := s.h.bead(id)
	if b == nil {
		return nil, fmt.Errorf("bead '%s' not found", id)
	}
	return &beads.Issue{ID: id, Title: b.Title, Status: b.Status, Assignee: b.Assignee, Description: b.Description}, nil
}

func (s *lostReplyStore) Update(id string, opts beads.UpdateOptions) error {
	if s.commit {
		s.h.mu.Lock()
		if b := s.h.beads[id]; b != nil {
			if opts.Status != nil {
				b.Status = *opts.Status
			}
			if opts.Assignee != nil {
				b.Assignee = *opts.Assignee
			}
			if opts.Description != nil {
				b.Description = *opts.Description
			}
		}
		s.h.mu.Unlock()
	}
	return fmt.Errorf("bd update %s: connection refused", id)
}

// A hook write whose reply was lost is read as not landed unless the bead is
// re-read: bd commits the update, the connection dies before the reply, and
// the next attempt fails fast on the dead connection. For a seat that already
// existed the hand-back was then skipped, leaving the bead hooked to a crew
// seat that never ran it (gt-lanz0).
func TestSlingOntoExistingSeatRollsBackALostHookReply(t *testing.T) {
	t.Parallel()
	const beadID = "gt-abc"
	const seat = "gastown/crew/operator"

	for _, tc := range []struct {
		name string
		// commit is whether bd applied the write before the reply was lost.
		commit bool
		// wantHandBack is whether the rollback must hand the bead back.
		wantHandBack bool
	}{
		{name: "a write that committed and lost its reply is handed back", commit: true, wantHandBack: true},
		{name: "a write that never landed leaves the bead alone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSlingHarness(t)
			h.addBead(beadID, beadInfo{Status: "open"})
			store := &lostReplyStore{slingFake: slingFake{beadsfake.New()}, h: h, commit: tc.commit}
			stores := slingStores{pinned: func(string) slingStore { return store }}
			// The hook runs the real hookWithRetry, so the re-read that tells a
			// landed write from an unlanded one is the code under test.
			h.run.hook = func(id, agent, hookDir, _ string, fields *beadFieldUpdates, _ *string) error {
				return stores.hookWithRetry(nil, id, agent, hookDir, fields)
			}

			if err := h.sling(beadID, seat); err == nil {
				t.Fatal("the sling must report the lost hook reply")
			}
			if got := h.bead(beadID); got.Status != "open" || got.Assignee != "" {
				t.Fatalf("bead = %s/%s, want it left open and unassigned", got.Status, got.Assignee)
			}
			if tc.wantHandBack {
				h.wantCalls("restore bead", "restore bead "+beadID+" open ")
			} else {
				h.wantNo("restore bead")
			}
			h.wantCalls("restore raw fields", "restore raw fields "+beadID)
			h.wantCalls("rollback")
		})
	}
}

// A sling that hooks a bead onto a seat that already existed (no polecat
// spawned) and then fails leaves the bead as it was before the sling. The hook
// is a claim this sling wrote, and with no spawn to roll back nothing else
// gives it back: without the hand-back the bead stays hooked or in_progress to
// a seat that never runs it, and the dispatcher never re-slings an in_progress
// bead (gt-moxlb).
func TestSlingOntoExistingSeatHandsBackHookAfterFailure(t *testing.T) {
	t.Parallel()
	const beadID = "gt-abc"
	const seat = "gastown/crew/operator"

	for _, tc := range []struct {
		name string
		// original is the bead's status and assignee before the sling.
		original [2]string
		force    bool
		// thief is what another actor does to the bead after this sling's hook
		// write landed and before the rollback runs; nil means nobody does.
		thief func(b *beadInfo)
		want  [2]string
	}{
		{name: "fresh bead goes back to open and unassigned", original: [2]string{"open", ""},
			want: [2]string{"open", ""}},
		{name: "force-stolen bead goes back to its holder", original: [2]string{"hooked", "gastown/polecats/pearl"},
			force: true, want: [2]string{"hooked", "gastown/polecats/pearl"}},
		{name: "a bead another actor claims is left with that actor",
			original: [2]string{"open", ""}, thief: func(b *beadInfo) { b.Status, b.Assignee = "hooked", "gastown/polecats/granite" },
			want: [2]string{"hooked", "gastown/polecats/granite"}},
		// Another sling's force unhook leaves open/unassigned, the state the
		// unhook restore is guarded on; restoring the old holder here would
		// take the bead back from the sling that unhooked it (gt-moxlb).
		{name: "a bead another sling unhooks is left alone",
			original: [2]string{"hooked", "gastown/polecats/pearl"}, force: true,
			thief: func(b *beadInfo) { b.Status, b.Assignee = "open", "" },
			want:  [2]string{"open", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSlingHarness(t)
			h.addBead(beadID, beadInfo{Status: tc.original[0], Assignee: tc.original[1]})
			// The hook write lands, then the step that confirms it fails — the
			// write a failed sling used to leave on the bead. The typed error is
			// what hookWithRetry reports once a write reached bd.
			h.run.hook = func(id, agent, _, _ string, _ *beadFieldUpdates, _ *string) error {
				h.mu.Lock()
				if b := h.beads[id]; b != nil {
					b.Status, b.Assignee = "hooked", agent
					if tc.thief != nil {
						tc.thief(b)
					}
				}
				h.mu.Unlock()
				return &hookWriteLandedError{errInjected}
			}

			// The harness parses no flags: opts is the parsed command line.
			h.run.opts.force = tc.force
			err := h.sling(beadID, seat)
			if err == nil {
				t.Fatal("the sling must report the injected hook failure")
			}
			got := h.bead(beadID)
			if got.Status != tc.want[0] || got.Assignee != tc.want[1] {
				t.Fatalf("bead = %s/%s, want %s/%s (handed back to its pre-sling state)",
					got.Status, got.Assignee, tc.want[0], tc.want[1])
			}
			// The real hand-back prints and writes through the harness
			// releaser; a declined one records nothing. The raw-field restore
			// writes without a guard, so a declined hand-back skips it: the
			// bead's attachment fields are the actor's who holds it now.
			if tc.thief != nil {
				h.wantCalls("restore bead")
				h.wantNo("restore raw fields")
			} else {
				h.wantCalls("restore bead", "restore bead "+beadID+" "+tc.want[0]+" "+tc.want[1])
				h.wantCalls("restore raw fields", "restore raw fields "+beadID)
			}
			// No spawn, so the hand-back is the only rollback of the hook: no
			// spawn rollback runs and no molecule is burned.
			h.wantCalls("rollback")
			h.wantNo("burn wisp")
		})
	}
}

// A bead submitted for landing belongs to the landing worker, so the hand-back
// leaves it alone even though the seat still holds it in the status the read
// found (gt-moxlb).
func TestHandBackHeldLeavesABeadSubmittedForLanding(t *testing.T) {
	t.Parallel()
	const beadID = "gt-abc"
	const seat = "gastown/crew/operator"

	for _, tc := range []struct {
		name      string
		submitted bool
		err       error
		want      bool
	}{
		{name: "a bead not yet submitted is handed back", want: true},
		{name: "a bead submitted for landing is left alone", submitted: true},
		{name: "a bead whose submission cannot be read is left alone", err: errInjected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSlingHarness(t)
			h.addBead(beadID, beadInfo{Status: "hooked", Assignee: seat})
			rel := submissionReleaser{harnessReleaser: harnessReleaser{h}, submitted: tc.submitted, err: tc.err}

			if got := handBackHeld(rel, beadID, seat, beadHold{Status: "open"}); got != tc.want {
				t.Fatalf("handBackHeld = %v, want %v", got, tc.want)
			}
			want := [2]string{"hooked", seat}
			if tc.want {
				want = [2]string{"open", ""}
				h.wantCalls("restore bead", "restore bead "+beadID+" open ")
			} else {
				h.wantNo("restore bead")
			}
			if b := h.bead(beadID); b.Status != want[0] || b.Assignee != want[1] {
				t.Fatalf("bead = %s/%s, want %s/%s", b.Status, b.Assignee, want[0], want[1])
			}
		})
	}
}

// submissionReleaser is the harness releaser with the optional landing read
// the real releaser has, so the hand-back's submitted guard runs.
type submissionReleaser struct {
	harnessReleaser
	submitted bool
	err       error
}

func (r submissionReleaser) SubmittedForLanding(string) (bool, error) { return r.submitted, r.err }

// The hand-back needs a town root to reach bd. Without one it cannot run, and
// it says so instead of leaving the bead hooked to the seat in silence
// (gt-moxlb).
//
//testpolicy:allow parallel — swaps os.Stdout to read the one line handBackHook prints
func TestHandBackHookWarnsWithoutATownRoot(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	stdout := os.Stdout
	//testpolicy:allow no-global-swap — the warning goes to the process stdout; the pipe reads it
	os.Stdout = w
	t.Cleanup(func() {
		//testpolicy:allow no-global-swap — restores the os.Stdout swapped above
		os.Stdout = stdout
		r.Close()
	})

	handedBack := handBackHook(slingStores{}, "", "gt-abc", "", "gastown/crew/operator", beadHold{Status: "open"})
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("reading stdout: %v", err)
	}
	if handedBack {
		t.Error("handBackHook reported a hand-back with no town root")
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "gt-abc") || !strings.Contains(lines[0], "no town root") {
		t.Errorf("handBackHook printed %q, want one warning line naming gt-abc and the missing town root", out)
	}
}

// A force re-sling that fails before its hook still gives the stolen bead back
// through the unhook restore (gt-ct2ob). The hand-back only covers a hook this
// sling wrote; until that write lands the bead is open and unassigned, which is
// the unhook restore's state.
func TestSlingOntoExistingSeatHandBackLeavesTheUnhookRestoreAlone(t *testing.T) {
	t.Parallel()
	const beadID = "gt-abc"
	const pearl = "gastown/polecats/pearl"

	h := newSlingHarness(t)
	h.addBead(beadID, beadInfo{Status: "hooked", Assignee: pearl})
	h.run.opts.force = true
	h.run.unhook = func(_, id, _, _ string) error {
		h.mu.Lock()
		if b := h.beads[id]; b != nil {
			b.Status, b.Assignee = "open", ""
		}
		h.mu.Unlock()
		return nil
	}
	// A polecat target carries the auto-applied formula, so the sling fails
	// between the unhook and the hook write.
	h.run.instantiateFormula = func(_ context.Context, _, _, _, _, _ string, _ []string) (*FormulaOnBeadResult, error) {
		return nil, errInjected
	}

	if err := h.sling(beadID, "gastown/polecats/Toast"); err == nil {
		t.Fatal("the sling must report the injected formula failure")
	}
	if got := h.bead(beadID); got.Status != "hooked" || got.Assignee != pearl {
		t.Fatalf("bead = %s/%s, want it back with its holder %s/hooked", got.Status, got.Assignee, pearl)
	}
	// The sling never reaches its hook write, so the unhook restore owns the
	// state and the hand-back is not tried.
	h.wantCalls("restore bead")
	h.wantCalls("restore hold", "restore hold "+beadID+" hooked "+pearl)
}

// The spawn path keeps its own rollback: a sling that spawns a polecat and
// fails after the hook still rolls the spawn back, which is what releases the
// bead (gt-7evi4). The hand-back is for the seat that already existed.
func TestSlingOntoExistingSeatHandBackLeavesSpawnRollbackAlone(t *testing.T) {
	t.Parallel()
	const beadID = "gt-abc"

	// A rig target dispatches on the engine; a named polecat resolves and
	// spawns in this package. Both own their spawn's rollback.
	for _, tc := range []struct {
		name   string
		target string
		spawn  bool
	}{
		{name: "engine dispatch", target: "gastown"},
		{name: "inline spawn", target: "gastown/polecats/Toast", spawn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSlingHarness(t)
			h.addBead(beadID, beadInfo{Status: "open"})
			h.run.hook = func(id, agent, _, _ string, _ *beadFieldUpdates, _ *string) error { return errInjected }
			if tc.spawn {
				h.run.resolveTarget = func(string, ResolveTargetOptions) (*ResolvedTarget, error) {
					spawn := h.newSpawn("gastown")
					return &ResolvedTarget{Agent: spawn.AgentID(), WorkDir: spawn.ClonePath, NewPolecatInfo: spawn}, nil
				}
			}

			if err := h.sling(beadID, tc.target); err == nil {
				t.Fatal("the sling must report the injected hook failure")
			}
			h.wantCalls("rollback", "rollback Toast bead="+beadID)
			h.wantCalls("restore bead")
		})
	}
}

// closedSeatStore answers reads from the harness bead and counts writes without applying them.
type closedSeatStore struct {
	*lostReplyStore
	updates int
}

func (s *closedSeatStore) Update(string, beads.UpdateOptions) error { s.updates++; return nil }

// A bead closed after its sling began is refused by the hook step: the sling
// returns errSlingBeadMoved, rolls back the spawned seat, tries no hand-back,
// writes nothing, and leaves the bead closed (gt-4ssplj).
func TestSlingRollsBackASeatWhoseBeadClosedMidSling(t *testing.T) {
	t.Parallel()
	const beadID = "gt-abc"
	h := newSlingHarness(t)
	h.addBead(beadID, beadInfo{Status: "open"})
	store := &closedSeatStore{lostReplyStore: &lostReplyStore{slingFake: slingFake{beadsfake.New()}, h: h}}
	stores := slingStores{pinned: func(string) slingStore { return store }}
	h.run.hook = func(id, agent, hookDir, _ string, fields *beadFieldUpdates, _ *string) error {
		h.mu.Lock()
		if b := h.beads[id]; b != nil {
			b.Status = "closed"
		}
		h.mu.Unlock()
		return stores.hookWithRetry(nil, id, agent, hookDir, fields)
	}
	h.run.resolveTarget = func(string, ResolveTargetOptions) (*ResolvedTarget, error) {
		spawn := h.newSpawn("gastown")
		return &ResolvedTarget{Agent: spawn.AgentID(), WorkDir: spawn.ClonePath, NewPolecatInfo: spawn}, nil
	}

	if err := h.sling(beadID, "gastown/polecats/Toast"); !errors.Is(err, errSlingBeadMoved) {
		t.Fatalf("sling error = %v, want one wrapping errSlingBeadMoved", err)
	}
	h.wantCalls("rollback", "rollback Toast bead="+beadID)
	h.wantNo("restore bead")
	if store.updates != 0 {
		t.Fatalf("hook store Update called %d times, want none", store.updates)
	}
	if got := h.bead(beadID).Status; got != "closed" {
		t.Fatalf("bead status = %s, want it still closed", got)
	}
}

// A --force sling of a pinned bead onto an existing seat restores the pin only
// through the guarded hand-back. When that declines — another actor claimed the
// bead or closed it after this sling's hook landed — the unguarded pin restore
// must not run over their state (gt-idly3).
func TestSlingForcedPinnedOntoExistingSeatDeclinedHandBackKeepsThePinRestoreOff(t *testing.T) {
	t.Parallel()
	const beadID = "gt-abc"
	const seat = "gastown/crew/operator"

	for _, tc := range []struct {
		name  string
		thief func(b *beadInfo)
		want  [2]string
	}{
		{name: "a bead another actor claims", thief: func(b *beadInfo) { b.Status, b.Assignee = "hooked", "gastown/polecats/granite" },
			want: [2]string{"hooked", "gastown/polecats/granite"}},
		{name: "a bead closed since the hook", thief: func(b *beadInfo) { b.Status = "closed" },
			want: [2]string{"closed", seat}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSlingHarness(t)
			h.addBead(beadID, beadInfo{Status: "pinned", Assignee: "gastown/crew/other"})
			h.run.opts.force = true
			h.run.hook = func(id, agent, _, _ string, _ *beadFieldUpdates, _ *string) error {
				h.mu.Lock()
				if b := h.beads[id]; b != nil {
					b.Status, b.Assignee = "hooked", agent
					tc.thief(b)
				}
				h.mu.Unlock()
				return &hookWriteLandedError{errInjected}
			}

			if err := h.sling(beadID, seat); err == nil {
				t.Fatal("the sling must report the injected hook failure")
			}
			got := h.bead(beadID)
			if got.Status != tc.want[0] || got.Assignee != tc.want[1] {
				t.Fatalf("bead = %s/%s, want %s/%s left as the other actor has it", got.Status, got.Assignee, tc.want[0], tc.want[1])
			}
			h.wantNo("restore pinned")
		})
	}
}

// The pin restore writes only over the open, unassigned bead the rollback's
// release leaves; a bead another actor claimed or closed since is theirs
// (gt-idly3).
func TestRestorePinnedOnLeavesABeadAnotherActorHolds(t *testing.T) {
	t.Parallel()
	const owner = "gastown/crew/operator"

	for _, tc := range []struct {
		name    string
		current beads.Issue
		want    [2]string
	}{
		{name: "the released bead gets its pin back", current: beads.Issue{Status: "open"},
			want: [2]string{"pinned", owner}},
		{name: "a bead another actor claimed is left alone",
			current: beads.Issue{Status: "hooked", Assignee: "gastown/polecats/granite"},
			want:    [2]string{"hooked", "gastown/polecats/granite"}},
		{name: "a closed bead is not reopened as pinned", current: beads.Issue{Status: "closed"},
			want: [2]string{"closed", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := beadsfake.New()
			tc.current.ID = "gt-abc"
			db.Seed(tc.current)

			restorePinnedOn(db, "gt-abc", owner)

			got, err := db.Show("gt-abc")
			if err != nil {
				t.Fatalf("show: %v", err)
			}
			if got.Status != tc.want[0] || got.Assignee != tc.want[1] {
				t.Fatalf("bead = %s/%s, want %s/%s", got.Status, got.Assignee, tc.want[0], tc.want[1])
			}
		})
	}
}
