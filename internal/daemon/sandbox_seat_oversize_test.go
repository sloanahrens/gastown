package daemon

import (
	"errors"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/land"
)

// seatOversizeEndGit is one handle openGitFn returns for a directory: it
// answers the push stub's remote reads and, when counted, records on the
// shared read the directory of the handle AddedLinesBetween ran on.
type seatOversizeEndGit struct {
	*pushStubGit
	dir   string
	added int
	err   error
	read  *seatOversizeEndRead
}

// seatOversizeEndRead is the state the handle that counted recorded.
type seatOversizeEndRead struct {
	base, head, dir string
}

func (g *seatOversizeEndGit) AddedLinesBetween(base, head string) (int, error) {
	g.read.base, g.read.head, g.read.dir = base, head, g.dir
	return g.added, g.err
}

// pushStubGit and originReadCount reach the ready write in seat end tests,
// where the oversize mark counts the submission: they answer under the 300
// mark so the mark stays quiet.
func (g *pushStubGit) AddedLinesBetween(base, head string) (int, error) { return 1, nil }

func (g originReadCount) AddedLinesBetween(base, head string) (int, error) { return 1, nil }

func TestSandboxSeatOverSizeMarked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, tip string
		wantMark  bool
	}{
		{"301 added lines", endSubmittedHead, true},
		{"refused submission", "fedcba9876543210fedcba9876543210fedcba98", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			seedSeatBead(t, f, "")
			writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
			f.origin.originRefs = []git.RemoteRef{{Name: "refs/heads/" + endBranch, Hash: tc.tip}}
			read := &seatOversizeEndRead{}
			f.host.d.openGitFn = func(d string) daemonGit {
				return &seatOversizeEndGit{pushStubGit: f.origin, dir: d, added: 301, read: read}
			}
			if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
				t.Fatalf("reason = %q, want none", reason)
			}
			issue, err := f.agentDB.Show(endBead)
			must(t, err)
			comments, err := f.agentDB.Comments(endBead)
			must(t, err)
			ready, labeled := beads.HasLabel(issue, land.LabelReadyToLand), beads.HasLabel(issue, "over-300-lines")
			if ready != tc.wantMark || labeled != tc.wantMark || (len(comments) > 0) != tc.wantMark || (tc.wantMark && len(comments) != 1) {
				t.Errorf("ready = %v, over-300-lines = %v, comments = %+v; want marked = %v", ready, labeled, comments, tc.wantMark)
			}
			if !tc.wantMark {
				if read.dir != "" {
					t.Errorf("refused submission counted in %q between %q and %q", read.dir, read.base, read.head)
				}
				return
			}
			seat := f.host.seat(endRig, endPolecat)
			if comments[0].Author != seat.Address() || !strings.Contains(comments[0].Text, "301") || comments[0].CreatedAt >= issue.UpdatedAt {
				t.Errorf("comment = %+v before label update %q, want 301 by the seat's address", comments[0], issue.UpdatedAt)
			}
			if want := constants.RigBareRepoPath(filepath.Join(f.town, endRig)); read.base != "refs/remotes/origin/main" || read.head != endSubmittedHead || read.dir != want {
				t.Errorf("count between %q and %q in %q, want origin/main and %q in %q", read.base, read.head, read.dir, endSubmittedHead, want)
			}
		})
	}
}

func TestSandboxSeatOverSizeNeverRefuses(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	seedSeatBead(t, f, "")
	writeSeatOutbox(t, f.town, seatOutboxSubmission(), "")
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	countErr := errors.New("added-lines read failed")
	f.host.d.openGitFn = func(d string) daemonGit {
		return &seatOversizeEndGit{pushStubGit: f.origin, dir: d, err: countErr, read: &seatOversizeEndRead{}}
	}
	if reason := f.host.applySeatOutbox(endRig, endPolecat, endBead); reason != "" {
		t.Fatalf("reason = %q, want none", reason)
	}
	issue, err := f.agentDB.Show(endBead)
	must(t, err)
	comments, err := f.agentDB.Comments(endBead)
	must(t, err)
	if !beads.HasLabel(issue, land.LabelReadyToLand) || beads.HasLabel(issue, "over-300-lines") || len(comments) != 0 || !strings.Contains(logs.String(), "warning: oversize mark") || !strings.Contains(logs.String(), countErr.Error()) {
		t.Errorf("labels %v, comments %+v, log %q; want ready, unmarked, count warning naming %q", issue.Labels, comments, logs.String(), countErr.Error())
	}
}
