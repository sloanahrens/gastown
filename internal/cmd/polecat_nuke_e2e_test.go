package cmd

import (
	"errors"
	"fmt"
	"go/ast"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/testutil/gosrc"
	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// The nuke's hooked-work ordering — decide before the sandbox is removed, then
// re-check after — is driven here through nukePolecatFullWithOptions itself,
// not through a helper that restates it: a real polecat Manager, its removal,
// and the verdict it hands on.
//
// What is injected, and why:
//   - the bead store, because a unit tier starts no bd (docs/testing.md,
//     "The rules": the refusing stand-ins in internal/testutil/unittier);
//   - the session stopper, for the same reason, one step earlier;
//   - the survival answer, because the unit tier runs no real git from a test
//     file at all (internal/testpolicy's TestRealGit; realgit.txt is empty
//     tree-wide), and the production predicate opens git itself. The predicate
//     is tested where it lives (internal/polecat), and what this file pins is
//     the ordering and the handoff: the verdict reached before removal is the
//     one removal replays, and the comment is written only after it.
//
// The sibling unit test (polecat_work_release_test.go) calls
// startNukeHookedWork and finish by hand, so it pins the steps but not their
// place in the nuke; this one pins both.

const (
	nukeE2ERig     = "gastown"
	nukeE2EPolecat = "basalt"
	nukeE2EAgent   = "gastown/polecats/basalt"
	nukeE2EBead    = "gt-bxrji"
	nukeE2EBranch  = "polecat/basalt/gt-bxrji+m1abcd"
)

// nukeE2EHostSeat answers the nuke's seat question for the fixture's seat: a
// host seat, the kind whose local branch ref is its work. The fixture is a
// plain directory with no git and no agent bead, so the production read has no
// seat to classify; the sandbox answers are pinned by the unit tier
// (polecat_preserve_test.go).
func nukeE2EHostSeat(string) (string, bool, error) { return "", false, nil }

// nukeNoSandboxRemoval is the sandbox-removal stand-in for a nuke test that does
// not exercise the step: it reads no registry, so the test never reaches the
// production default. The step itself is pinned in polecat_nuke_sandbox_test.go.
func nukeNoSandboxRemoval(string) error { return nil }

// releaserCall is one entry in the stub's log: what the nuke asked for, and
// whether the polecat sandbox was already gone when it asked. The second half
// is what makes the order observable: the release lands before removal, the
// survival re-check and its comment after it.
type releaserCall struct {
	op string
	// removed reports that the sandbox no longer existed at call time.
	removed bool
}

// recordingReleaser is the bd stub. It answers the polecatWorkReleaser surface
// in memory and writes every call to an ordered log, so an assertion reads the
// order production actually used instead of restating it.
type recordingReleaser struct {
	*fakeWorkReleaser
	// sandboxGone reports whether the polecat's sandbox is gone yet.
	sandboxGone func() bool
	calls       []releaserCall
}

func (r *recordingReleaser) record(op string) {
	r.calls = append(r.calls, releaserCall{op: op, removed: r.sandboxGone()})
}

func (r *recordingReleaser) HookState(beadID string) (string, string, error) {
	r.record("keep-check")
	return r.fakeWorkReleaser.HookState(beadID)
}

func (r *recordingReleaser) ReleaseBead(beadID, expectedAssignee string) (bool, error) {
	r.record("release")
	return r.fakeWorkReleaser.ReleaseBead(beadID, expectedAssignee)
}

func (r *recordingReleaser) Annotate(beadID, text string) error {
	r.record("annotate")
	return r.fakeWorkReleaser.Annotate(beadID, text)
}

// stubStore is the Manager's bead database in memory: beadsfake answers the
// Client surface, and the two polecat-lifecycle helpers bd's store adds are
// recorded. It is what keeps a real Manager from shelling out to bd.
type stubStore struct {
	*beadsfake.Fake
	reassignments []string
	// updates records each Update's id, naming the beads the nuke wrote.
	updates []string
}

func (s *stubStore) Update(id string, opts beads.UpdateOptions) error {
	s.updates = append(s.updates, id)
	return s.Fake.Update(id, opts)
}

func (s *stubStore) RecordReassignment(id, from, to, requester string, branches []string) error {
	s.reassignments = append(s.reassignments, fmt.Sprintf("%s %s->%s", id, from, to))
	return nil
}

func (s *stubStore) FindMRForBranchAny(string) (*beads.Issue, error) { return nil, nil }

// noSession is the session stopper for a seat that has no session: nuke's
// first step treats ErrSessionNotFound as "nothing to kill" and prints nothing.
type noSession struct{ stops int }

func (n *noSession) Stop(string, bool) error {
	n.stops++
	return polecat.ErrSessionNotFound
}

// nukeE2E is one temp town: a rig with a polecat seat holding one hooked bead.
// The seat is a plain directory — the nuke only has to remove it, and the test
// file may not create a real git repository to put there.
type nukeE2E struct {
	t         *testing.T
	rigPath   string
	polecatAt string
	store     *stubStore
	// forgetKept is the nuke's kept-record removal; nil leaves the production one.
	forgetKept func(rig, name string) error
	out        strings.Builder
}

func newNukeE2E(t *testing.T) *nukeE2E {
	t.Helper()
	rigPath := filepath.Join(t.TempDir(), nukeE2ERig)
	f := &nukeE2E{
		t:         t,
		rigPath:   rigPath,
		polecatAt: filepath.Join(rigPath, "polecats", nukeE2EPolecat, nukeE2ERig),
	}
	if err := os.MkdirAll(f.polecatAt, 0o755); err != nil {
		t.Fatalf("creating the polecat seat: %v", err)
	}
	if err := os.WriteFile(filepath.Join(f.polecatAt, "work.txt"), []byte("work\n"), 0o644); err != nil {
		t.Fatalf("writing into the polecat seat: %v", err)
	}

	// The work bead the polecat holds, as the Manager's store sees it: hooked
	// to this polecat, which is what makes the nuke judge it at all.
	f.store = &stubStore{Fake: beadsfake.New()}
	issue, err := f.store.Create(beads.CreateOptions{ID: nukeE2EBead, Title: "hooked work", Assignee: nukeE2EAgent})
	if err != nil {
		t.Fatalf("creating the work bead: %v", err)
	}
	status := string(beads.StatusHooked)
	if err := f.store.Update(issue.ID, beads.UpdateOptions{Status: &status}); err != nil {
		t.Fatalf("hooking the work bead: %v", err)
	}
	return f
}

// nuke drives the production nuke over this fixture with the survival question
// answered by the caller, and returns the stub whose log holds the order the
// nuke asked for things in.
func (f *nukeE2E) nuke(survives func(beadID string) (string, error), opts nukePolecatOptions) (*recordingReleaser, *noSession) {
	f.t.Helper()

	releaser := &recordingReleaser{
		fakeWorkReleaser: &fakeWorkReleaser{
			beads: map[string][2]string{nukeE2EBead: {"hooked", nukeE2EAgent}},
		},
		sandboxGone: func() bool {
			_, err := os.Stat(f.polecatAt)
			return err != nil
		},
	}
	sessions := &noSession{}
	opts.Deps = &nukeDeps{Sessions: sessions, Releaser: releaser, SurvivingWork: survives, MoleculeBeads: f.store, SeatOrigin: nukeE2EHostSeat, RemoveSandbox: nukeNoSandboxRemoval, ForgetKept: f.forgetKept, Out: &f.out}

	r := &rig.Rig{Name: nukeE2ERig, Path: f.rigPath}
	mgr := polecat.NewManagerWithStore(r, nil, nil, townRegistry(), f.store)
	if err := nukePolecatFullWithOptions(nukeE2EPolecat, nukeE2ERig, mgr, r, opts); err != nil {
		f.t.Fatalf("nuke returned %v, want nil", err)
	}
	if sessions.stops != 1 {
		f.t.Errorf("session stops = %d, want exactly 1 (the kill is the first step)", sessions.stops)
	}
	return releaser, sessions
}

func (f *nukeE2E) assertSandboxGone() {
	f.t.Helper()
	if _, err := os.Stat(f.polecatAt); err == nil {
		f.t.Errorf("polecat sandbox %s still exists after the nuke", f.polecatAt)
	}
}

// TestNukeKeepsHookedWorkWhenThePolecatBranchSurvives drives the nuke with
// unmerged work on a polecat branch: the bead stays hooked and gets the resume
// comment, so a re-sling cannot start a fresh polecat from main over it.
func TestNukeKeepsHookedWorkWhenThePolecatBranchSurvives(t *testing.T) {
	t.Parallel()
	f := newNukeE2E(t)
	releaser, _ := f.nuke(func(string) (string, error) { return nukeE2EBranch, nil }, nukePolecatOptions{})

	// The order is read off the stub's log, not restated from the source: the
	// keep-check, then the re-check and the comment, with the second check
	// landing only once the sandbox is gone.
	want := []releaserCall{
		{op: "keep-check", removed: false},
		{op: "keep-check", removed: true},
		{op: "annotate", removed: true},
	}
	if got := fmt.Sprint(releaser.calls); got != fmt.Sprint(want) {
		t.Errorf("bd calls =\n  %v\nwant\n  %v", releaser.calls, want)
	}
	if len(releaser.released) != 0 {
		t.Errorf("released %v, want no release: the work survives", releaser.released)
	}
	if got := releaser.beads[nukeE2EBead]; got != [2]string{"hooked", nukeE2EAgent} {
		t.Errorf("bead after the nuke = %v, want it still hooked to %s", got, nukeE2EAgent)
	}
	note := releaser.annotated[nukeE2EBead]
	if !strings.Contains(note, "--branch "+nukeE2EBranch) || !strings.Contains(note, "gt sling "+nukeE2EBead) {
		t.Errorf("resume comment = %q, want it naming the branch and the resume command", note)
	}

	f.assertSandboxGone()
}

// TestNukeReleasesHookedWorkWhenTheWorkIsMerged is the other definite answer:
// nothing survives to protect, so the bead goes back to open before the
// sandbox is removed.
func TestNukeReleasesHookedWorkWhenTheWorkIsMerged(t *testing.T) {
	t.Parallel()
	f := newNukeE2E(t)
	releaser, _ := f.nuke(func(string) (string, error) { return "", nil }, nukePolecatOptions{})

	want := []releaserCall{
		{op: "keep-check", removed: false},
		{op: "keep-check", removed: false},
		{op: "release", removed: false},
	}
	if got := fmt.Sprint(releaser.calls); got != fmt.Sprint(want) {
		t.Errorf("bd calls =\n  %v\nwant\n  %v", releaser.calls, want)
	}
	if len(releaser.released) != 1 || releaser.released[0] != nukeE2EBead {
		t.Errorf("released = %v, want the merged bead released once", releaser.released)
	}
	if len(releaser.annotated) != 0 {
		t.Errorf("annotated %v, want no comment on a released bead", releaser.annotated)
	}
	if got := releaser.beads[nukeE2EBead]; got != [2]string{"open", ""} {
		t.Errorf("bead after the nuke = %v, want it back to open and unassigned", got)
	}
	// Removal records the assignment it is about to clear, so the bead keeps
	// the name of the polecat whose branch it came from (gt-zd7c).
	wantReassignment := nukeE2EBead + " " + nukeE2EAgent + "->"
	if got := fmt.Sprint(f.store.reassignments); got != fmt.Sprint([]string{wantReassignment}) {
		t.Errorf("recorded reassignments = %v, want [%q]", f.store.reassignments, wantReassignment)
	}

	f.assertSandboxGone()
}

// TestNukeKeepsHookedWorkWhenSurvivalIsUnknown pins the fail-closed answer:
// when the survival question cannot be answered, the bead stays hooked with a
// comment saying so, because releasing it would hand possibly-preserved work
// to a fresh polecat.
func TestNukeKeepsHookedWorkWhenSurvivalIsUnknown(t *testing.T) {
	t.Parallel()
	f := newNukeE2E(t)
	releaser, _ := f.nuke(func(string) (string, error) {
		return "", errors.New("could not read origin")
	}, nukePolecatOptions{})

	want := []releaserCall{
		{op: "keep-check", removed: false},
		{op: "keep-check", removed: true},
		{op: "annotate", removed: true},
	}
	if got := fmt.Sprint(releaser.calls); got != fmt.Sprint(want) {
		t.Errorf("bd calls =\n  %v\nwant\n  %v", releaser.calls, want)
	}
	if len(releaser.released) != 0 {
		t.Errorf("released %v, want no release: an unknown answer must not release", releaser.released)
	}
	if got := releaser.beads[nukeE2EBead]; got != [2]string{"hooked", nukeE2EAgent} {
		t.Errorf("bead after the nuke = %v, want it still hooked to %s", got, nukeE2EAgent)
	}
	note := releaser.annotated[nukeE2EBead]
	if !strings.Contains(note, "could not verify surviving work") {
		t.Errorf("comment = %q, want it saying survival could not be verified", note)
	}

	f.assertSandboxGone()
}

// TestNukeHandsThePreRemovalVerdictToRemoval is the reason the three tests
// above can rely on the answer at all: removal re-asks the survival question
// unless it is handed the verdict the nuke already reached, and the fixture's
// rig has no repo to answer it from. Here the injected predicate must be asked
// exactly twice (decide, then re-check) — a third ask would mean removal went
// looking on its own.
func TestNukeHandsThePreRemovalVerdictToRemoval(t *testing.T) {
	t.Parallel()
	f := newNukeE2E(t)
	asked := 0
	releaser, _ := f.nuke(func(string) (string, error) {
		asked++
		return nukeE2EBranch, nil
	}, nukePolecatOptions{})

	if asked != 2 {
		t.Errorf("survival questions = %d, want 2 (the nuke's own decide, then its re-check): removal must replay the verdict it was handed", asked)
	}
	if len(releaser.calls) == 0 || releaser.calls[len(releaser.calls)-1].op != "annotate" {
		t.Errorf("calls = %v, want the comment last", releaser.calls)
	}
}

// A nuke run from a shell inside the polecat's worktree is refused before it
// changes anything: no session is stopped, no bead is read or released, and the
// sandbox stays. Removal's own shell check came after the release, so the bead
// went back to open while the worktree was still on disk (gt-m31te).
func TestNukeFromInsideTheWorktreeRefusesBeforeTouchingAnything(t *testing.T) {
	t.Parallel()
	f := newNukeE2E(t)

	releaser := &recordingReleaser{
		fakeWorkReleaser: &fakeWorkReleaser{
			beads: map[string][2]string{nukeE2EBead: {"hooked", nukeE2EAgent}},
		},
		sandboxGone: func() bool { return false },
	}
	sessions := &noSession{}
	r := &rig.Rig{Name: nukeE2ERig, Path: f.rigPath}
	mgr := polecat.NewManagerWithStore(r, nil, nil, townRegistry(), f.store)
	err := nukePolecatFullWithOptions(nukeE2EPolecat, nukeE2ERig, mgr, r, nukePolecatOptions{
		Deps: &nukeDeps{
			Sessions:      sessions,
			Releaser:      releaser,
			SurvivingWork: func(string) (string, error) { return "", nil },
			MoleculeBeads: f.store,
			RemoveSandbox: nukeNoSandboxRemoval,
			// The refusal the Manager's check gives for a shell in the
			// worktree, without moving the test process there.
			ShellCheck: func(string) error { return polecat.ErrShellInWorktree },
		},
	})

	if !errors.Is(err, polecat.ErrShellInWorktree) {
		t.Fatalf("nuke from inside the worktree = %v, want ErrShellInWorktree", err)
	}
	if sessions.stops != 0 {
		t.Errorf("session stops = %d, want 0: a refused nuke must not end the session", sessions.stops)
	}
	if len(releaser.calls) != 0 {
		t.Errorf("bd calls = %v, want none: a refused nuke must not read or release the hooked bead", releaser.calls)
	}
	if got := releaser.beads[nukeE2EBead]; got != [2]string{"hooked", nukeE2EAgent} {
		t.Errorf("hooked bead = %v, want it untouched", got)
	}
	if _, statErr := os.Stat(f.polecatAt); statErr != nil {
		t.Errorf("polecat sandbox gone after a refused nuke: %v", statErr)
	}
}

const nukeE2EMolecule = "gt-wisp-mol"

// moleculeRecorder is the molecule burn's bead database with a log of every
// write it is asked for. The burn closes steps and the root, rewrites the work
// bead's description and removes bonds; each of those is a write here.
type moleculeRecorder struct {
	*stubStore
	writes []string
	// stepID is the molecule's step, which the store minted.
	stepID string
}

func (m *moleculeRecorder) Update(id string, opts beads.UpdateOptions) error {
	m.writes = append(m.writes, "update "+id)
	return m.stubStore.Update(id, opts)
}

func (m *moleculeRecorder) ForceCloseWithReason(reason string, ids ...string) error {
	m.writes = append(m.writes, "force-close "+strings.Join(ids, ","))
	return m.stubStore.ForceCloseWithReason(reason, ids...)
}

func (m *moleculeRecorder) RemoveDependency(issue, dependsOn string) error {
	m.writes = append(m.writes, "remove-dep "+issue+" "+dependsOn)
	return m.stubStore.RemoveDependency(issue, dependsOn)
}

// attachMolecule gives the fixture's work bead a molecule with one open step
// and returns the recorder over the same store, with nothing logged yet.
func (f *nukeE2E) attachMolecule() *moleculeRecorder {
	f.t.Helper()
	if _, err := f.store.Create(beads.CreateOptions{ID: nukeE2EMolecule, Title: "mol-polecat-work"}); err != nil {
		f.t.Fatalf("creating the molecule: %v", err)
	}
	step, err := f.store.Create(beads.CreateOptions{Title: "step", Parent: nukeE2EMolecule})
	if err != nil {
		f.t.Fatalf("creating the molecule step: %v", err)
	}
	desc := "attached_molecule: " + nukeE2EMolecule
	if err := f.store.Update(nukeE2EBead, beads.UpdateOptions{Description: &desc}); err != nil {
		f.t.Fatalf("attaching the molecule: %v", err)
	}
	return &moleculeRecorder{stubStore: f.store, stepID: step.ID}
}

// status is the bead's status, or "gone" when the store no longer has it.
func (f *nukeE2E) status(id string) string {
	f.t.Helper()
	issue, err := f.store.Show(id)
	if err != nil {
		return "gone"
	}
	return issue.Status
}

// A nuke the preserve gate refuses changes nothing about the polecat's
// workflow: the molecule, its steps and its attachment on the work bead are
// still there for a resume. The burn used to run before the gate, so an
// unreachable origin refused the nuke with the molecule already gone.
func TestNukeRefusedByPreserveGateKeepsTheMolecule(t *testing.T) {
	t.Parallel()
	f := newNukeE2E(t)
	mol := f.attachMolecule()

	releaser := &recordingReleaser{
		fakeWorkReleaser: &fakeWorkReleaser{
			beads: map[string][2]string{nukeE2EBead: {"hooked", nukeE2EAgent}},
		},
		sandboxGone: func() bool { return false },
	}
	sessions := &noSession{}
	r := &rig.Rig{Name: nukeE2ERig, Path: f.rigPath}
	mgr := polecat.NewManagerWithStore(r, nil, nil, townRegistry(), f.store)
	err := nukePolecatFullWithOptions(nukeE2EPolecat, nukeE2ERig, mgr, r, nukePolecatOptions{
		Deps: &nukeDeps{
			Sessions:      sessions,
			Releaser:      releaser,
			SurvivingWork: func(string) (string, error) { return "", nil },
			MoleculeBeads: mol,
			SeatOrigin:    nukeE2EHostSeat,
			RemoveSandbox: nukeNoSandboxRemoval,
			Preserve: func(string) (preserveOutcome, error) {
				return preserveOutcome{}, errors.New("fetch origin before nuke: origin unreachable")
			},
		},
	})

	if err == nil || !strings.Contains(err.Error(), "refusing to nuke") {
		t.Fatalf("nuke with an unreachable origin = %v, want the preserve refusal", err)
	}
	if len(mol.writes) != 0 {
		t.Errorf("molecule writes = %v, want none: a refused nuke must not burn the molecule", mol.writes)
	}
	for _, id := range []string{nukeE2EMolecule, mol.stepID} {
		if got := f.status(id); got != string(beads.StatusOpen) {
			t.Errorf("%s status = %q, want it still open", id, got)
		}
	}
	work, showErr := f.store.Show(nukeE2EBead)
	if showErr != nil {
		t.Fatalf("reading the work bead: %v", showErr)
	}
	if attached := beads.ParseAttachmentFields(work); attached == nil || attached.AttachedMolecule != nukeE2EMolecule {
		t.Errorf("work bead attachment = %+v, want it still attached to %s", attached, nukeE2EMolecule)
	}
	if len(releaser.calls) != 0 {
		t.Errorf("bd calls = %v, want none: a refused nuke keeps its hooked work", releaser.calls)
	}
	if _, statErr := os.Stat(f.polecatAt); statErr != nil {
		t.Errorf("polecat sandbox gone after a refused nuke: %v", statErr)
	}
}

// The other side of the same ordering: a nuke the gate lets through still
// burns the molecule, so a re-sling is not blocked by a stale attachment.
func TestNukeThatProceedsBurnsTheMolecule(t *testing.T) {
	t.Parallel()
	f := newNukeE2E(t)
	mol := f.attachMolecule()

	releaser := &recordingReleaser{
		fakeWorkReleaser: &fakeWorkReleaser{
			beads: map[string][2]string{nukeE2EBead: {"hooked", nukeE2EAgent}},
		},
		sandboxGone: func() bool { return false },
	}
	r := &rig.Rig{Name: nukeE2ERig, Path: f.rigPath}
	mgr := polecat.NewManagerWithStore(r, nil, nil, townRegistry(), f.store)
	err := nukePolecatFullWithOptions(nukeE2EPolecat, nukeE2ERig, mgr, r, nukePolecatOptions{
		Deps: &nukeDeps{
			Sessions:      &noSession{},
			Releaser:      releaser,
			SurvivingWork: func(string) (string, error) { return "", nil },
			MoleculeBeads: mol,
			SeatOrigin:    nukeE2EHostSeat,
			RemoveSandbox: nukeNoSandboxRemoval,
			Preserve: func(string) (preserveOutcome, error) {
				return preserveOutcome{RemoteRef: "origin/" + nukeE2EBranch, AlreadyThere: true}, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("nuke returned %v, want nil", err)
	}

	for _, id := range []string{nukeE2EMolecule, mol.stepID} {
		if got := f.status(id); got != string(beads.StatusClosed) && got != "gone" {
			t.Errorf("%s status = %q, want it closed by the burn", id, got)
		}
	}
	work, showErr := f.store.Show(nukeE2EBead)
	if showErr != nil {
		t.Fatalf("reading the work bead: %v", showErr)
	}
	if attached := beads.ParseAttachmentFields(work); attached != nil && attached.AttachedMolecule != "" {
		t.Errorf("work bead still attached to %s after the burn", attached.AttachedMolecule)
	}
}

// TestPolecatNukeForgetsTheKeptSeatRecord drives the nuke with a kept record
// for the nuked seat and one for another seat: the nuke removes the first and
// leaves the second (gt-0qrsul).
func TestPolecatNukeForgetsTheKeptSeatRecord(t *testing.T) {
	t.Parallel()
	f := newNukeE2E(t)
	town := t.TempDir()
	dir := filepath.Join(town, ".runtime", "sandbox-seat-kept", nukeE2ERig)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{nukeE2EPolecat, "onyx"} {
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(`{"bead":"gt-x"}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.forgetKept = func(rig, name string) error { return daemon.ForgetKeptSandboxSeat(town, rig, name) }
	f.nuke(func(string) (string, error) { return "", nil }, nukePolecatOptions{})
	if _, err := os.Stat(filepath.Join(dir, nukeE2EPolecat+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the nuked seat's kept record is still there (stat error %v)", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "onyx.json")); err != nil {
		t.Errorf("another seat's kept record is gone: %v", err)
	}
}

// TestPolecatNukeWarnsWhenTheKeptRecordCannotBeRemoved pins that a failing
// removal is a warning on the nuke's output and the nuke still succeeds: the
// seat is already reset (gt-0qrsul).
func TestPolecatNukeWarnsWhenTheKeptRecordCannotBeRemoved(t *testing.T) {
	t.Parallel()
	f := newNukeE2E(t)
	f.forgetKept = func(string, string) error { return errors.New("permission denied") }
	f.nuke(func(string) (string, error) { return "", nil }, nukePolecatOptions{})
	if got := f.out.String(); !strings.Contains(got, "kept sandbox-seat record") || !strings.Contains(got, "permission denied") {
		t.Errorf("the nuke's output = %q, want a warning naming the kept record and the error", got)
	}
}

// newNukeE2EMissingSeat is newNukeE2E for a seat reaped before its nuke: the
// polecat directory is gone, so removal answers ErrPolecatNotFound.
func newNukeE2EMissingSeat(t *testing.T) *nukeE2E {
	t.Helper()
	f := newNukeE2E(t)
	if err := os.RemoveAll(filepath.Join(f.rigPath, "polecats", nukeE2EPolecat)); err != nil {
		t.Fatalf("removing the polecat seat: %v", err)
	}
	return f
}

// seatStop is a session stopper answering with err.
type seatStop struct{ err error }

func (s seatStop) Stop(string, bool) error { return s.err }

// seedSeatRecord seeds the seat's intent record, the record a nuke clears and
// so the one that says the seat existed.
func seedSeatRecord(t *testing.T, f *nukeE2E) {
	t.Helper()
	seat := polecatIntentSeat(nukeE2ERig, nukeE2EPolecat)
	if err := intent.RecordClaim(filepath.Dir(f.rigPath), seat, nukeE2EAgent, nukeE2EBead, "test", time.Unix(0, 0)); err != nil {
		t.Fatalf("seeding the seat's intent record: %v", err)
	}
}

// seedUnreadableSeatRecord puts a directory where the seat's record belongs, so
// reading it fails with something other than not-found.
func seedUnreadableSeatRecord(t *testing.T, f *nukeE2E) {
	t.Helper()
	if err := os.MkdirAll(polecatIntentSeat(nukeE2ERig, nukeE2EPolecat).Path(filepath.Dir(f.rigPath)), 0o755); err != nil {
		t.Fatalf("seeding an unreadable intent record: %v", err)
	}
}

// TestNukeOfAMissingPolecatFails pins that a nuke with no session, no worktree
// and no intent record reports what is missing instead of "Nuked 1
// polecat(s)". Any one of the three still present keeps today's success, and so
// does a record that cannot be read, whose read error the output names.
func TestNukeOfAMissingPolecatFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stop    error
		seed    func(*testing.T, *nukeE2E)
		wantErr bool
		wantOut string
	}{
		{"no session, no worktree, no seat record", polecat.ErrSessionNotFound, nil, true, ""},
		{"seat record present", polecat.ErrSessionNotFound, seedSeatRecord, false, ""},
		{"session killed", nil, nil, false, ""},
		{"unreadable seat record", polecat.ErrSessionNotFound, seedUnreadableSeatRecord, false, "seat record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newNukeE2EMissingSeat(t)
			if tc.seed != nil {
				tc.seed(t, f)
			}
			forgot := false
			f.forgetKept = func(string, string) error { forgot = true; return nil }
			r := &rig.Rig{Name: nukeE2ERig, Path: f.rigPath}
			mgr := polecat.NewManagerWithStore(r, nil, nil, townRegistry(), f.store)
			err := nukePolecatFullWithOptions(nukeE2EPolecat, nukeE2ERig, mgr, r, nukePolecatOptions{Deps: &nukeDeps{
				Sessions:      seatStop{err: tc.stop},
				SeatOrigin:    nukeE2EHostSeat,
				RemoveSandbox: nukeNoSandboxRemoval,
				ReadHook:      func() string { return "" },
				ForgetKept:    f.forgetKept,
				Out:           &f.out,
			}})
			if !forgot {
				t.Errorf("the kept sandbox-seat record was not forgotten: cleanup runs before the verdict")
			}
			if tc.wantOut != "" && !strings.Contains(f.out.String(), tc.wantOut) {
				t.Errorf("nuke output = %q, want it naming %q", f.out.String(), tc.wantOut)
			}
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("nuke = %v, want success", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("nuke succeeded, want the all-absent error")
			}
			for _, want := range []string{nukeE2ERig + "/" + nukeE2EPolecat, "no session", "no worktree", "no seat record"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("nuke error = %q, want it naming %q", err, want)
				}
			}
		})
	}
}

// TestAgentBeadRetireNukeNoReset drives a nuke over the one seat shape the old
// reset ran in — no session, no worktree — against a fake bead client: the
// remaining steps still run and the fake sees no agent-bead write. The seat has
// no intent record, so the nuke names it as gone after those steps (gt-vawgg4).
func TestAgentBeadRetireNukeNoReset(t *testing.T) {
	t.Parallel()
	f := newNukeE2EMissingSeat(t)
	sessions := &noSession{}
	var sawWorktreeGone bool
	f.forgetKept = func(string, string) error {
		sawWorktreeGone = strings.Contains(f.out.String(), "worktree already gone")
		return nil
	}
	r := &rig.Rig{Name: nukeE2ERig, Path: f.rigPath}
	mgr := polecat.NewManagerWithStore(r, nil, nil, townRegistry(), f.store)
	err := nukePolecatFullWithOptions(nukeE2EPolecat, nukeE2ERig, mgr, r, nukePolecatOptions{Deps: &nukeDeps{
		Sessions:      sessions,
		SeatOrigin:    nukeE2EHostSeat,
		RemoveSandbox: nukeNoSandboxRemoval,
		ReadHook:      func() string { return "" },
		ForgetKept:    f.forgetKept,
		Out:           &f.out,
	}})

	if err == nil || !strings.Contains(err.Error(), "no polecat "+nukeE2ERig+"/"+nukeE2EPolecat) {
		t.Fatalf("nuke = %v, want the all-absent verdict", err)
	}
	if sessions.stops != 1 {
		t.Errorf("session stops = %d, want 1 (the kill is the first step)", sessions.stops)
	}
	if !sawWorktreeGone {
		t.Error("the kept-record step ran before the worktree step reported it already gone")
	}
	agentBead := polecatBeadIDForRig(r, nukeE2ERig, nukeE2EPolecat)
	for _, id := range f.store.updates {
		if id == agentBead {
			t.Errorf("nuke wrote agent bead %s on the fake client, want no agent-bead call", id)
		}
	}
}

// TestAgentBeadRetireNukeCallsNoAgentBead scans polecat.go for the retired
// reset. TestAgentBeadRetireNukeNoReset sees only the client the nuke holds,
// and the old reset reached bd through beads.New, so a re-added reset would
// pass it. This guard fails on the names a re-add must use (gt-vawgg4).
func TestAgentBeadRetireNukeCallsNoAgentBead(t *testing.T) {
	t.Parallel()
	root := modroot.Root(t)
	file, err := gosrc.For(root).Parse(filepath.Join(root, "internal", "cmd", "polecat.go"), 0)
	if err != nil {
		t.Fatalf("parse polecat.go: %v", err)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		switch id.Name {
		case "resetAgentBead", "resetSeatAgentBead", "resetPolecatAgentBeadForReuse",
			"ResetAgentBead", "ResetAgentBeadForReuse", "ResetAgentBeadWhileHooked", "CreateOrReopenAgentBead":
			t.Errorf("polecat.go names %s; the nuke resets no agent bead", id.Name)
		}
		return true
	})
}

// nukeTestClaimEnv is a seat environment with no live claim and a fixed clock,
// so a reserve test's refuse function reads neither the real record nor the
// real clock (gt-hbcl4d).
func nukeTestClaimEnv() sandboxSeatEnv {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	return sandboxSeatEnv{
		intentRead: func(string, intent.Seat) (intent.Record, error) { return intent.Record{}, nil },
		now:        func() time.Time { return now },
	}
}

// driveNukeWithReserve drives the fixture's nuke with reserve as its seat
// reservation, claimEnv for its refuse function, and remove as its sandbox step.
func driveNukeWithReserve(f *nukeE2E, force bool, sessions *noSession, claimEnv sandboxSeatEnv,
	reserve func(string, func() string) (func() error, error), remove func(string) error) error {
	r := &rig.Rig{Name: nukeE2ERig, Path: f.rigPath}
	mgr := polecat.NewManagerWithStore(r, nil, nil, townRegistry(), f.store)
	return nukePolecatFullWithOptions(nukeE2EPolecat, nukeE2ERig, mgr, r, nukePolecatOptions{
		Force: force,
		Deps: &nukeDeps{Sessions: sessions, ClaimEnv: claimEnv,
			Releaser:      &fakeWorkReleaser{beads: map[string][2]string{nukeE2EBead: {"hooked", nukeE2EAgent}}},
			SurvivingWork: func(string) (string, error) { return "", nil },
			MoleculeBeads: f.store, SeatOrigin: nukeE2EHostSeat, RemoveSandbox: remove,
			ForgetKept: func(string, string) error { return nil }, Out: &f.out, Reserve: reserve},
	})
}

// TestNukeReserveRefusedStopsBeforeTheKill: a refused reservation is the nuke's
// error with the session still alive and the worktree still there (gt-hbcl4d).
func TestNukeReserveRefusedStopsBeforeTheKill(t *testing.T) {
	t.Parallel()
	f := newNukeE2E(t)
	sessions := &noSession{}
	refusal := errors.New("claimed by a sling")
	var refuse func() string
	err := driveNukeWithReserve(f, false, sessions, nukeTestClaimEnv(),
		func(_ string, r func() string) (func() error, error) { refuse = r; return nil, refusal },
		nukeNoSandboxRemoval)
	refuseReason := "nil (the nuke passed no refuse function)"
	if refuse != nil {
		refuseReason = refuse()
	}
	if err == nil || !strings.Contains(err.Error(), refusal.Error()) || sessions.stops != 0 || refuse == nil {
		t.Fatalf("nuke = %v, stops = %d, refuse reason = %q; want the refusal, no kill and a refuse function",
			err, sessions.stops, refuseReason)
	}
	if _, statErr := os.Stat(f.polecatAt); statErr != nil {
		t.Errorf("worktree gone after a refused reservation: %v", statErr)
	}
}

// TestNukeReserveForceAndLateFailure: --force reserves with no refuse function,
// and a later step's failure still lifts the park (gt-hbcl4d).
func TestNukeReserveForceAndLateFailure(t *testing.T) {
	t.Parallel()
	f := newNukeE2E(t)
	cause := errors.New("its sandbox was refused")
	noRefuse, released := false, 0
	err := driveNukeWithReserve(f, true, &noSession{}, nukeTestClaimEnv(),
		func(_ string, refuse func() string) (func() error, error) {
			noRefuse = refuse == nil
			return func() error { released++; return errors.New("resume refused") }, nil
		}, func(string) error { return cause })
	if err == nil || !strings.Contains(err.Error(), cause.Error()) || !noRefuse || released != 1 ||
		!strings.Contains(f.out.String(), "gt agent resume") {
		t.Fatalf("nuke = %v, noRefuse = %v, releases = %d, out = %q; want the later failure, true, one release and the resume warning",
			err, noRefuse, released, f.out.String())
	}
}

// TestNukeReserveLiveClaimThroughClaimEnv drives the reservation's refuse
// function through the nuke with a claim planted in nukeDeps.ClaimEnv: a claim
// inside the sling window stops the nuke with the bead named and no session
// stop, while one past the window lets the nuke reach the kill (gt-hbcl4d).
func TestNukeReserveLiveClaimThroughClaimEnv(t *testing.T) {
	t.Parallel()
	slungAt := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	rows := []struct {
		name      string
		now       time.Time
		refused   bool
		wantStops int
	}{
		{"live_claim", slungAt.Add(time.Minute), true, 0},
		{"claim_past_window", slungAt.Add(10 * time.Minute), false, 1},
	}
	for _, tt := range rows {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newNukeE2E(t)
			sessions := &noSession{}
			env := sandboxSeatEnv{
				intentRead: func(string, intent.Seat) (intent.Record, error) {
					return intent.Record{SlungBead: nukeE2EBead, SlungAt: slungAt}, nil
				},
				now: func() time.Time { return tt.now },
			}
			// The reservation behaves like the production one: it asks refuse,
			// and a non-empty reason is its refusal.
			reserve := func(_ string, refuse func() string) (func() error, error) {
				if reason := refuse(); reason != "" {
					return nil, errors.New(reason)
				}
				return func() error { return nil }, nil
			}
			err := driveNukeWithReserve(f, false, sessions, env, reserve, nukeNoSandboxRemoval)
			if tt.refused {
				if err == nil || !strings.Contains(err.Error(), nukeE2EBead) || sessions.stops != tt.wantStops {
					t.Fatalf("nuke = %v, stops = %d; want the claim refused naming %s and no session stop",
						err, sessions.stops, nukeE2EBead)
				}
				return
			}
			if err != nil || sessions.stops != tt.wantStops {
				t.Fatalf("nuke = %v, stops = %d; want a stale claim to go on to the kill and succeed",
					err, sessions.stops)
			}
		})
	}
}

// TestNukeReserveUnreadableClaimStopsBeforeTheKill: a claim the nuke cannot
// read refuses with the read error instead of reading as a clean seat
// (gt-hbcl4d).
func TestNukeReserveUnreadableClaimStopsBeforeTheKill(t *testing.T) {
	t.Parallel()
	f := newNukeE2E(t)
	sessions := &noSession{}
	readErr := errors.New("the seat store is unavailable")
	env := sandboxSeatEnv{
		intentRead: func(string, intent.Seat) (intent.Record, error) { return intent.Record{}, readErr },
		now:        func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) },
	}
	reserve := func(_ string, refuse func() string) (func() error, error) {
		if refuse == nil {
			return nil, errors.New("the nuke passed no refuse function")
		}
		if reason := refuse(); reason != "" {
			return nil, errors.New(reason)
		}
		return func() error { return nil }, nil
	}
	err := driveNukeWithReserve(f, false, sessions, env, reserve, nukeNoSandboxRemoval)
	if err == nil || !strings.Contains(err.Error(), "cannot read the seat record") || !strings.Contains(err.Error(), readErr.Error()) {
		t.Fatalf("nuke = %v; want a refusal naming the seat-record read error", err)
	}
	if sessions.stops != 0 {
		t.Fatalf("session stops = %d; want none after a refused reservation", sessions.stops)
	}
}
