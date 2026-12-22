package done

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/land"
)

// ownBranchKept is another seat's branch a seat wakes on in its worktree.
const ownBranchKept = "polecat/dementus/gt-x+abc"

// TestOwnBranchRunMovesOffAnotherSeatsBranch: the move takeOwnBranch makes for
// a worktree on another seat's branch, then the submit of the moved branch.
// The push and the READY TO LAND note name the seat's own branch, the kept
// branch's origin ref is left alone, and the one line prints. This drives
// takeOwnBranch and submitForLanding, not Run: Run's worktree resolution and
// git reads are not injectable in-process (gt-tnnle6 escalation).
func TestOwnBranchRunMovesOffAnotherSeatsBranch(t *testing.T) {
	t.Parallel()
	h := newSubmitHarness(t)
	h.r.branch = ownBranchKept
	h.repo.origin[ownBranchKept] = "kept-tip"
	out := new(bytes.Buffer)
	h.r.out = out
	g := &fakeOwnBranchGit{}

	if err := h.r.takeOwnBranch(g, "bd-source"); err != nil {
		t.Fatalf("takeOwnBranch: %v", err)
	}
	own := h.r.branch
	if !strings.HasPrefix(own, "polecat/refuge/gt-x+") {
		t.Fatalf("branch = %q, want a branch of the seat's own name for gt-x", own)
	}
	if len(g.checkouts) != 1 || g.checkouts[0] != (ownBranchCheckout{name: own, startPoint: "HEAD"}) {
		t.Fatalf("CheckoutNewBranch calls = %+v, want one call creating %q at HEAD", g.checkouts, own)
	}
	want := "  Branch " + ownBranchKept + " belongs to another seat; continuing on " + own + "\n"
	if out.String() != want {
		t.Errorf("stdout = %q, want %q", out.String(), want)
	}

	if err := h.submit(); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if len(h.repo.pushes) != 1 || !strings.HasPrefix(h.repo.pushes[0], own+" ") {
		t.Errorf("pushes = %v, want one push of %s", h.repo.pushes, own)
	}
	if got := h.repo.origin[own]; got != h.repo.head {
		t.Errorf("origin/%s = %q, want the pushed head %q", own, got, h.repo.head)
	}
	if got := h.repo.origin[ownBranchKept]; got != "kept-tip" {
		t.Errorf("origin/%s = %q, want the kept ref left at kept-tip", ownBranchKept, got)
	}
	w, ok := land.ParseReadyNote(h.source(t).Notes)
	if !ok || w.Branch != own {
		t.Errorf("READY TO LAND note = %+v (parsed %v), want branch %q", w, ok, own)
	}
}

// TestOwnBranchRunKeepsASeatsOwnBranch: a worktree already on the seat's own
// branch runs the submit as before: no checkout, no line, one push of that
// branch over its origin tip, and the READY TO LAND note names it.
func TestOwnBranchRunKeepsASeatsOwnBranch(t *testing.T) {
	t.Parallel()
	h := newSubmitHarness(t)
	const own = "polecat/refuge/gt-x+abc"
	h.r.branch = own
	h.repo.origin[own] = "old-tip"
	out := new(bytes.Buffer)
	h.r.out = out
	g := &fakeOwnBranchGit{}

	if err := h.r.takeOwnBranch(g, "bd-source"); err != nil {
		t.Fatalf("takeOwnBranch: %v", err)
	}
	if h.r.branch != own {
		t.Errorf("branch = %q, want the seat's own %q unchanged", h.r.branch, own)
	}
	if len(g.checkouts) != 0 {
		t.Errorf("CheckoutNewBranch calls = %+v, want none", g.checkouts)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want no line for the seat's own branch", out.String())
	}

	if err := h.submit(); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if len(h.repo.pushes) != 1 || !strings.HasPrefix(h.repo.pushes[0], own+" ") {
		t.Errorf("pushes = %v, want one push of %s", h.repo.pushes, own)
	}
	if got := h.repo.origin[own]; got != h.repo.head {
		t.Errorf("origin/%s = %q, want the pushed head %q", own, got, h.repo.head)
	}
	w, ok := land.ParseReadyNote(h.source(t).Notes)
	if !ok || w.Branch != own {
		t.Errorf("READY TO LAND note = %+v (parsed %v), want branch %q", w, ok, own)
	}
}

// TestOwnBranchRunStopsOnAFailedCheckout: when the move onto the seat's own
// branch fails, takeOwnBranch returns the helper's error, and Run returns that
// error through failRun before its submit. Nothing reaches origin: no branch of
// the seat's name is published and the kept ref keeps its tip. Run itself is
// not driven here (gt-tnnle6 escalation), so the no-push claim rests on the
// call site returning before submit.
func TestOwnBranchRunStopsOnAFailedCheckout(t *testing.T) {
	t.Parallel()
	h := newSubmitHarness(t)
	h.r.branch = ownBranchKept
	h.repo.origin[ownBranchKept] = "kept-tip"
	out := new(bytes.Buffer)
	h.r.out = out
	cause := errors.New("fatal: a branch named already exists")
	g := &fakeOwnBranchGit{checkoutErr: cause}

	err := h.r.takeOwnBranch(g, "bd-source")
	const wantPrefix = "moving the work off " + ownBranchKept + " onto its own branch polecat/refuge/gt-x+"
	if err == nil || !strings.HasPrefix(err.Error(), wantPrefix) {
		t.Fatalf("takeOwnBranch error = %v, want the helper's error starting %q", err, wantPrefix)
	}
	if !errors.Is(err, cause) {
		t.Errorf("error %q does not wrap the checkout cause", err)
	}
	if len(g.checkouts) != 1 {
		t.Errorf("CheckoutNewBranch calls = %+v, want exactly one attempt", g.checkouts)
	}
	if h.r.branch != ownBranchKept {
		t.Errorf("branch = %q, want %q kept on a failed move", h.r.branch, ownBranchKept)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want no line on a failed move", out.String())
	}
	if got := h.repo.origin[ownBranchKept]; got != "kept-tip" {
		t.Errorf("origin/%s = %q, want the kept ref left at kept-tip", ownBranchKept, got)
	}
	for name := range h.repo.origin {
		if strings.HasPrefix(name, "polecat/refuge/gt-x+") {
			t.Errorf("origin gained %q on a failed move", name)
		}
	}
}
