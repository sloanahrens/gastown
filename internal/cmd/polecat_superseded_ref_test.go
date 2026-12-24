package cmd

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/git/gitfake"
	"github.com/steveyegge/gastown/internal/land"
)

const (
	supersededSeatBranch = "polecat/basalt/gt-bxrji+x1"
	supersededSHA        = "0123456789abcdef0123456789abcdef01234567"
	supersededRef        = "refs/superseded/gt-bxrji/0123456789ab"
)

// A superseded head is written at the judged HEAD. A failed judgment or write
// logs one line, and no other verdict or unsafe bead id writes a ref.
func TestKeepSupersededHead(t *testing.T) {
	t.Parallel()
	judgeErr := errors.New("git state unreadable")
	writeErr := errors.New("update-ref: lock held")
	tests := []struct {
		name, worktree, branch, reason string
		judgeErr, writeErr             error
		wantRef                        bool
		wantOut                        string
	}{
		{name: "written", worktree: "/seat", branch: supersededSeatBranch, reason: land.WorkLandedSuperseded,
			wantRef: true, wantOut: "superseded head kept at " + supersededRef},
		{name: "write fails", worktree: "/seat", branch: supersededSeatBranch, reason: land.WorkLandedSuperseded,
			writeErr: writeErr, wantRef: true, wantOut: "could not keep superseded head at " + supersededRef + ": " + writeErr.Error()},
		{name: "judge fails", worktree: "/seat", branch: supersededSeatBranch, judgeErr: judgeErr,
			wantOut: "could not judge the head of " + supersededSeatBranch + ": " + judgeErr.Error()},
		{name: "landed by ref", worktree: "/seat", branch: supersededSeatBranch, reason: land.WorkLandedByRef},
		{name: "landed by target", worktree: "/seat", branch: supersededSeatBranch, reason: land.WorkLandedByTarget},
		{name: "landed by record", worktree: "/seat", branch: supersededSeatBranch, reason: land.WorkLandedByRecord},
		{name: "landed from another head", worktree: "/seat", branch: supersededSeatBranch, reason: land.WorkLandedDiffers},
		{name: "unpushed", worktree: "/seat", branch: supersededSeatBranch, reason: land.WorkUnpushed},
		{name: "probe failed", worktree: "/seat", branch: supersededSeatBranch, reason: land.WorkProbeFailed},
		{name: "branch names no bead", worktree: "/seat", branch: "polecat/basalt", reason: land.WorkLandedSuperseded},
		{name: "bead id has dot-dot", worktree: "/seat", branch: "polecat/basalt/gt..x+y", reason: land.WorkLandedSuperseded},
		{name: "no worktree", branch: supersededSeatBranch, reason: land.WorkLandedSuperseded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var wrote string
			out := &bytes.Buffer{}
			deps := &nukeDeps{
				SupersededHead: func(string, string) (string, land.WorkLandedVerdict, error) {
					if tt.judgeErr != nil {
						return "", land.WorkLandedVerdict{}, tt.judgeErr
					}
					return supersededSHA, land.WorkLandedVerdict{Reason: tt.reason}, nil
				},
				WriteRef: func(ref, commit string) error {
					wrote = ref + " at " + commit
					return tt.writeErr
				},
			}

			keepSupersededHead(out, deps, "", tt.worktree, tt.branch)

			wantWrote := ""
			if tt.wantRef {
				wantWrote = supersededRef + " at " + supersededSHA
			}
			if wrote != wantWrote {
				t.Fatalf("wrote %q, want %q", wrote, wantWrote)
			}
			if tt.wantOut == "" {
				if out.Len() != 0 {
					t.Fatalf("output %q, want none", out.String())
				}
				return
			}
			if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, tt.wantOut) {
				t.Fatalf("output %q, want one line containing %q", got, tt.wantOut)
			}
		})
	}
}

// revFailing is a seat repository whose HEAD cannot be read.
type revFailing struct {
	land.WorkLandedRepo
	err error
}

func (r revFailing) Rev(string) (string, error) { return "", r.err }

// supersededSeat is a seat whose HEAD is a submitted head of a bead that
// landed on a later head: the superseded fixture of gt-9va816.
type supersededSeat struct {
	fake     *gitfake.Fake
	worktree string
	head     string
	store    *beadsfake.Fake
}

func newSupersededSeat(t *testing.T) supersededSeat {
	t.Helper()
	fake := gitfake.New()
	worktree := filepath.Join(t.TempDir(), "seat")
	fake.InitBare(t, worktree)
	base := fake.Commit(t, worktree, "main", "main: seed", map[string]string{"a.txt": "one\n"})
	fake.SetRef(t, worktree, "refs/remotes/origin/main", base)
	fake.SetRef(t, worktree, "refs/heads/seat", base)
	earlier := fake.Commit(t, worktree, "seat", "feat: earlier attempt", map[string]string{"b.txt": "work\n"})
	fake.SetRef(t, worktree, "refs/heads/"+supersededSeatBranch, base)
	other := fake.Commit(t, worktree, supersededSeatBranch, "feat: rework", map[string]string{"b.txt": "different\n"})
	fake.SetHead(t, worktree, "seat")
	notes := land.FormatReadyNote(land.Work{Branch: supersededSeatBranch, Head: earlier, Target: "main", Worker: "basalt"}) + "\n" +
		land.LandingRecord{BeadID: "gt-bxrji", Head: other, LandedCommit: other, Target: "main"}.NoteBlock()
	store := beadsfake.New()
	store.Seed(beads.Issue{ID: "gt-bxrji", Title: "the work", Status: string(beads.StatusClosed), Notes: notes})
	return supersededSeat{fake: fake, worktree: worktree, head: earlier, store: store}
}

// judgeSupersededHead returns the HEAD and verdict of a superseded seat, and
// returns each read it cannot make as an error, never as a verdict.
func TestJudgeSupersededHead(t *testing.T) {
	t.Parallel()
	stateErr := errors.New("status unreadable")
	revErr := errors.New("rev unreadable")
	tests := []struct {
		name       string
		stateErr   error
		revErr     error
		beadFails  bool
		wantErr    error
		superseded bool
		wantReason string
	}{
		{name: "state read fails", stateErr: stateErr, wantErr: stateErr},
		{name: "HEAD read fails", revErr: revErr, wantErr: revErr},
		{name: "unreadable bead", beadFails: true, wantReason: land.WorkProbeFailed},
		{name: "superseded head", superseded: true, wantReason: land.WorkLandedSuperseded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			seat := newSupersededSeat(t)
			if tt.beadFails {
				seat.store.FailWith("show", errors.New("bd unavailable"))
			}
			state := func() (*GitState, error) {
				if tt.stateErr != nil {
					return nil, tt.stateErr
				}
				return &GitState{UnpushedCommits: 1}, nil
			}
			var repo land.WorkLandedRepo = seat.fake.OpenBranchRepo(seat.worktree)
			if tt.revErr != nil {
				repo = revFailing{WorkLandedRepo: repo, err: tt.revErr}
			}

			head, verdict, err := judgeSupersededHead(state, repo, seat.store, filepath.Join(t.TempDir(), "gastown"), supersededSeatBranch)

			switch {
			case tt.wantErr != nil:
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want it to wrap %v", err, tt.wantErr)
				}
			case tt.wantReason == land.WorkProbeFailed:
				if err == nil {
					t.Fatalf("err = nil, want the unreadable bead returned as an error")
				}
			case err != nil:
				t.Fatalf("err = %v, want none", err)
			}
			wantHead := ""
			if tt.superseded {
				wantHead = seat.head
			}
			if head != wantHead || verdict.Reason != tt.wantReason {
				t.Fatalf("head = %q reason = %q, want head %q reason %q", head, verdict.Reason, wantHead, tt.wantReason)
			}
		})
	}
}
