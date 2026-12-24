package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/git/gitfake"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

const landedSeatBranch = "polecat/nitro/gt-seat+x1"

// landedSeat is a seat's worktree left at an earlier point of a branch the
// landing carried on to a later head and then reaped from origin (gt-jol0i):
// a modeled repository the landed probe reads through workLandedOpener.
type landedSeat struct {
	fake     *gitfake.Fake
	worktree string
	later    string
}

func newLandedSeat(t *testing.T, keepLandedRef bool) landedSeat {
	t.Helper()
	root := t.TempDir()
	fake := gitfake.New()
	origin, worktree := filepath.Join(root, "origin.git"), filepath.Join(root, "seat")
	fake.InitBare(t, origin)
	base := fake.Commit(t, origin, "main", "main: seed", map[string]string{"a.txt": "one\n"})
	fake.SetRef(t, origin, "refs/heads/"+landedSeatBranch, base)
	earlier := fake.Commit(t, origin, landedSeatBranch, "feat: earlier attempt", map[string]string{"b.txt": "work\n"})
	later := fake.Commit(t, origin, landedSeatBranch, "feat: carried on", map[string]string{"c.txt": "more\n"})
	fake.Clone(t, origin, worktree)
	if err := fake.OpenBranchRepo(worktree).CheckoutNewBranch("seat", earlier); err != nil {
		t.Fatalf("check out the seat's earlier point: %v", err)
	}
	if keepLandedRef {
		fake.SetRef(t, worktree, land.LandedRef("gt-seat"), later)
	}
	return landedSeat{fake: fake, worktree: worktree, later: later}
}

func (s landedSeat) open() workLandedOpener {
	return func(string) land.WorkLandedRepo { return s.fake.OpenBranchRepo(s.worktree) }
}

func seatBeads(t *testing.T) *beadsfake.Fake {
	t.Helper()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-seat", Title: "the work", Status: "open"})
	return db
}

// The bead is the seat's hook while it has one, and the bead its branch name
// encodes once the hook is cleared; either reaches the refs/landed ancestry
// check (gt-jol0i).
func TestApplyWorkLandedToWorkstateFactsPicksTheSeatBead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		hook   string
		branch string
	}{
		{name: "hook bead", hook: "gt-seat", branch: "polecat/nitro/gt-elsewhere+x1"},
		{name: "branch names the bead when the hook is cleared", branch: landedSeatBranch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			seat := newLandedSeat(t, true)

			facts := polecat.WorkstateFacts{UnpushedCommits: 1}
			applyWorkLandedToWorkstateFacts(&facts, seat.open(), seat.worktree, "", seatBeads(t), tt.hook, tt.branch)
			if !facts.WorkLanded || facts.WorkLandedReason != land.WorkLandedByRef {
				t.Fatalf("facts = landed %v reason %q; want landed %s", facts.WorkLanded, facts.WorkLandedReason, land.WorkLandedByRef)
			}
		})
	}
}

// A seat with no worktree to read, and a seat with no leftover commits, leave
// the facts alone even though a landed head exists.
func TestApplyWorkLandedToWorkstateFactsLeavesNoEvidenceAlone(t *testing.T) {
	t.Parallel()
	seat := newLandedSeat(t, true)

	noWorktree := polecat.WorkstateFacts{UnpushedCommits: 1}
	applyWorkLandedToWorkstateFacts(&noWorktree, seat.open(), "", "", seatBeads(t), "gt-seat", landedSeatBranch)
	noCommits := polecat.WorkstateFacts{}
	applyWorkLandedToWorkstateFacts(&noCommits, seat.open(), seat.worktree, "", seatBeads(t), "gt-seat", landedSeatBranch)
	if noWorktree.WorkLanded || noCommits.WorkLanded || noWorktree.WorkLandedReason != "" || noCommits.WorkLandedReason != "" {
		t.Fatalf("facts = %+v / %+v; want no landing evidence", noWorktree, noCommits)
	}
}

// rigLandedSeat is a seat whose landing the rig carried onto its configured
// default branch (develop) while origin's HEAD still points at main: the
// disagreeing resolvers of gt-cmutl, as the list path sees them.
type rigLandedSeat struct {
	fake     *gitfake.Fake
	rigPath  string
	worktree string
}

func newRigLandedSeat(t *testing.T) rigLandedSeat {
	t.Helper()
	root := t.TempDir()
	fake := gitfake.New()
	rigPath := filepath.Join(root, "gastown")
	origin := filepath.Join(root, "origin.git")
	worktree := filepath.Join(rigPath, "polecats", "nitro", "gastown")

	fake.InitBare(t, origin)
	base := fake.Commit(t, origin, "main", "main: seed", map[string]string{"a.txt": "one\n"})
	fake.SetRef(t, origin, "refs/heads/"+landedSeatBranch, base)
	head := fake.Commit(t, origin, landedSeatBranch, "feat: the work", map[string]string{"b.txt": "work\n"})
	// The landing squashed the work onto the rig's default branch; main, the
	// remote's HEAD, never took it.
	fake.SetRef(t, origin, "refs/heads/develop", base)
	landed := fake.Commit(t, origin, "develop", "feat: the work (squashed)", map[string]string{"b.txt": "work\n"})
	fake.Clone(t, origin, worktree)
	fake.SetRef(t, worktree, "refs/remotes/origin/develop", landed)
	if err := fake.OpenBranchRepo(worktree).CheckoutNewBranch("seat", head); err != nil {
		t.Fatalf("check out the seat's branch: %v", err)
	}
	// The config a `gt rig add --default-branch develop` writes.
	cfg := `{"type": "rig", "name": "gastown", "default_branch": "develop"}`
	if err := os.WriteFile(filepath.Join(rigPath, "config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatalf("write rig config: %v", err)
	}
	return rigLandedSeat{fake: fake, rigPath: rigPath, worktree: worktree}
}

// TestBuildPolecatInventoryItemResolvesTheRigDefaultBranch is gt-cmutl's
// production half: the env `gt polecat list` builds carries the rig root into
// the landed probe, so a seat whose landing went to the rig's configured
// default branch clears as landed even though origin's HEAD says main. Without
// that root the probe asks origin/HEAD and the seat stays git-unpushed.
func TestBuildPolecatInventoryItemResolvesTheRigDefaultBranch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		clearRig   bool // drop the rig root, as a caller with no rig to ask
		wantSafe   bool
		wantReason string
	}{
		{name: "the list env carries the rig root", wantSafe: true, wantReason: "landed"},
		{name: "without the rig root the remote HEAD answers", clearRig: true, wantReason: "git-unpushed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			seat := newRigLandedSeat(t)
			live := polecat.LiveGitState{Branch: landedSeatBranch, Source: polecat.GitStateSourceLive, UnpushedCommits: 1}
			env := polecatListInventoryEnv(seat.rigPath, "gastown", "nitro", nil, polecatSpawnFacts{})
			if env.WorktreePath != seat.worktree {
				t.Fatalf("env.WorktreePath = %q, want the seat's worktree %q", env.WorktreePath, seat.worktree)
			}
			env.IssueSource = seatBeads(t)
			env.openWorkLanded = func(path string) land.WorkLandedRepo { return seat.fake.OpenBranchRepo(path) }
			env.probe = func(string, bool) polecat.LiveGitState { return live }
			if tt.clearRig {
				env.RigPath = ""
			}

			item := buildPolecatInventoryItem(
				"gastown", "nitro",
				&beads.AgentFields{AgentState: string(beads.AgentStateIdle), CleanupStatus: string(polecat.CleanupClean), Branch: landedSeatBranch},
				nil, polecatSessionSet{}, env,
			)
			if d := item.Disposition; d.SafeToNuke != tt.wantSafe || d.Reason != tt.wantReason {
				t.Fatalf("disposition = %+v; want safe_to_nuke=%v reason=%q", d, tt.wantSafe, tt.wantReason)
			}
		})
	}
}

// gt polecat list judges a finished seat through the same predicate as
// check-recovery: a seat whose commits the landing took is safe to nuke as
// landed, and without the landed head it stays NEEDS_RECOVERY git-unpushed.
func TestBuildPolecatInventoryItemClearsALandedSeat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		landedRef  bool
		wantSafe   bool
		wantReason string
	}{
		{name: "landed head holds the seat's commit", landedRef: true, wantSafe: true, wantReason: "landed"},
		{name: "no landed head", wantReason: "git-unpushed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			seat := newLandedSeat(t, tt.landedRef)
			env := polecatInventoryEnv{
				WorktreePath:   seat.worktree,
				IssueSource:    seatBeads(t),
				openWorkLanded: seat.open(),
				probe: func(string, bool) polecat.LiveGitState {
					return polecat.LiveGitState{Branch: landedSeatBranch, Source: polecat.GitStateSourceLive, UnpushedCommits: 1}
				},
			}
			item := buildPolecatInventoryItem(
				"gastown", "nitro",
				&beads.AgentFields{AgentState: string(beads.AgentStateIdle), CleanupStatus: string(polecat.CleanupClean), Branch: landedSeatBranch},
				nil, polecatSessionSet{}, env,
			)
			d := item.Disposition
			if d.SafeToNuke != tt.wantSafe || d.Reason != tt.wantReason {
				t.Fatalf("disposition = %+v; want safe_to_nuke=%v reason=%q", d, tt.wantSafe, tt.wantReason)
			}
		})
	}
}

// supersededSafety runs the no-record nuke safety check on a seat whose
// worktree holds a superseded head of a landed bead (gt-9va816).
func supersededSafety(t *testing.T, status string, unreadable bool, gitState *GitState) *SafetyCheckResult {
	t.Helper()
	fake := gitfake.New()
	worktree := filepath.Join(t.TempDir(), "seat")
	fake.InitBare(t, worktree)
	base := fake.Commit(t, worktree, "main", "main: seed", map[string]string{"a.txt": "one\n"})
	fake.SetRef(t, worktree, "refs/remotes/origin/main", base)
	fake.SetRef(t, worktree, "refs/heads/seat", base)
	earlier := fake.Commit(t, worktree, "seat", "feat: earlier attempt", map[string]string{"b.txt": "work\n"})
	fake.SetRef(t, worktree, "refs/heads/"+landedSeatBranch, base)
	other := fake.Commit(t, worktree, landedSeatBranch, "feat: rework", map[string]string{"b.txt": "different\n"})
	fake.SetHead(t, worktree, "seat")
	notes := land.FormatReadyNote(land.Work{Branch: landedSeatBranch, Head: earlier, Target: "main", Worker: "ember"}) + "\n" +
		land.LandingRecord{BeadID: "gt-seat", Head: other, LandedCommit: other, Target: "main"}.NoteBlock()
	bd := mrlessBeads{beadsfake.New()}
	bd.Seed(beads.Issue{ID: "gt-seat", Title: "the work", Status: status, Notes: notes})
	if unreadable {
		bd.FailWith("show", errors.New("bd unavailable"))
	}
	env := sandboxSeatEnv{
		gitState: func(string) (*GitState, error) { return gitState, nil },
		gits:     polecat.SandboxSeatGitOpener{Open: func(string) polecat.SandboxSeatGitRepo { return fake.OpenBranchRepo(worktree) }},
	}
	get := func(string) (*polecat.Polecat, error) {
		return &polecat.Polecat{Name: "ember", Branch: landedSeatBranch, ClonePath: worktree}, nil
	}
	return checkPolecatSafetyWith("gastown", "ember", &rig.Rig{Name: "gastown", Path: filepath.Join(t.TempDir(), "gastown")}, get, bd, env)
}

func TestPolecatSafetyNoRecordClearsALandedSupersededHead(t *testing.T) {
	t.Parallel()
	result := supersededSafety(t, string(beads.StatusClosed), false, &GitState{Clean: false, UnpushedCommits: 1})
	if result.Blocked || len(result.Reasons) != 0 {
		t.Fatalf("blocked = %v reasons = %q, want the landed evidence to clear the unpushed seat", result.Blocked, result.Reasons)
	}
}

func TestPolecatSafetyNoRecordRefusesWithoutLandedEvidence(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		status     string
		unreadable bool
		gitState   *GitState
		wantReason string
	}{
		{"open bead", string(beads.StatusOpen), false, &GitState{Clean: false, UnpushedCommits: 1}, "has 1 unpushed commit(s)"},
		{"unreadable bead", string(beads.StatusClosed), true, &GitState{Clean: false, UnpushedCommits: 1}, "has 1 unpushed commit(s)"},
		{"uncommitted files", string(beads.StatusClosed), false, &GitState{Clean: false, UnpushedCommits: 1, UncommittedFiles: []string{"dirty.txt"}}, "has 1 uncommitted file(s)"},
		{"stashes", string(beads.StatusClosed), false, &GitState{Clean: false, UnpushedCommits: 1, StashCount: 1}, "has 1 stash(es)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := supersededSafety(t, tt.status, tt.unreadable, tt.gitState)
			if !result.Blocked || len(result.Reasons) != 1 || result.Reasons[0] != tt.wantReason {
				t.Fatalf("blocked = %v reasons = %q, want exactly [%s]", result.Blocked, result.Reasons, tt.wantReason)
			}
		})
	}
}
