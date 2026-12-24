package done

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

func reworkStandDownNote(kind, branch, head string) string {
	return land.FormatRejectionNote(land.RejectionNote{
		Attempt: 1, Kind: kind, Reason: "the gate refused it",
		Branch: branch, Target: "main", MR: "gt-3e1z4", Head: head,
	})
}

func reworkBead(labels []string, notes string) *beads.Issue {
	return &beads.Issue{
		ID: "gt-3e1z4", Title: "the work", Type: "task", Status: string(beads.StatusOpen),
		Labels: labels, Notes: notes,
	}
}

const standDownHead = "1111111111111111111111111111111111111111"

// TestReworkUnchangedHeadMessageOnlyForAnUnchangedReworkHead pins the four
// legs of the stand-down: a rework label, a live rejection naming the head the
// worktree is on, and a rejection class the diff can answer.
func TestReworkUnchangedHeadMessageOnlyForAnUnchangedReworkHead(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		issue *beads.Issue
		head  string
		want  bool
	}{
		"a rework bead on the rejected head": {
			reworkBead([]string{land.LabelRework}, reworkStandDownNote("gate", "polecat/a/gt-x", standDownHead)),
			standDownHead, true,
		},
		"an abbreviated head": {
			reworkBead([]string{land.LabelRework}, reworkStandDownNote("review", "polecat/a/gt-x", standDownHead)),
			standDownHead[:8], true,
		},
		"a rejection the diff did not cause": {
			reworkBead([]string{land.LabelRework}, reworkStandDownNote("conflict", "polecat/a/gt-x", standDownHead)),
			standDownHead, false,
		},
		"the head moved past the rejection": {
			reworkBead([]string{land.LabelRework}, reworkStandDownNote("gate", "polecat/a/gt-x", "2222222222222222222222222222222222222222")),
			standDownHead, false,
		},
		"no rework label": {
			reworkBead(nil, reworkStandDownNote("gate", "polecat/a/gt-x", standDownHead)),
			standDownHead, false,
		},
		"no rejection note": {
			reworkBead([]string{land.LabelRework}, "Findings: look at the helper.\n"),
			standDownHead, false,
		},
		"an empty head": {
			reworkBead([]string{land.LabelRework}, reworkStandDownNote("gate", "polecat/a/gt-x", standDownHead)),
			"", false,
		},
		"no bead": {nil, standDownHead, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			message, ok := ReworkUnchangedHeadMessage(tc.issue, tc.head)
			if ok != tc.want {
				t.Fatalf("ok = %v, want %v (message %q)", ok, tc.want, message)
			}
			if !ok {
				if message != "" {
					t.Errorf("a false verdict carried a message: %q", message)
				}
				return
			}
			for _, want := range []string{"head unchanged since the rejection", "gt land requeue gt-3e1z4", "a new commit is needed"} {
				if !strings.Contains(message, want) {
					t.Errorf("message %q does not name %q", message, want)
				}
			}
		})
	}
}

// TestSubmitStandsDownOnReworkWithTheRejectedHead: gt done on a rework bead
// still sitting on the head its rejection names does not resubmit. It rebases,
// gates and pushes nothing, and leaves the ready label off — the run falls
// through to the close path, which records why (gt-3e1z4).
func TestSubmitStandsDownOnReworkWithTheRejectedHead(t *testing.T) {
	t.Parallel()
	h := newSubmitHarness(t)
	h.bd.Seed(beads.Issue{
		ID: "bd-source", Title: "the work", Type: "task", Status: string(beads.StatusOpen),
		Labels: []string{land.LabelRework},
		Notes:  reworkStandDownNote("gate", doneTestBranch, h.repo.head),
	})
	if err := h.submit(); err != nil {
		t.Fatalf("submit: %v", err)
	}
	wantNothingSubmitted(t, h)
	issue := h.source(t)
	if !beads.HasLabel(issue, land.LabelRework) {
		t.Errorf("the stand-down dropped %s: labels %v", land.LabelRework, issue.Labels)
	}
}

// TestSubmitResubmitsWhenTheHeadMoved is the control: a rework bead whose
// branch is past the rejected head is an ordinary resubmission.
func TestSubmitResubmitsWhenTheHeadMoved(t *testing.T) {
	t.Parallel()
	h := newSubmitHarness(t)
	h.bd.Seed(beads.Issue{
		ID: "bd-source", Title: "the work", Type: "task", Status: string(beads.StatusOpen),
		Labels: []string{land.LabelRework},
		Notes:  reworkStandDownNote("gate", doneTestBranch, "2222222222222222222222222222222222222222"),
	})
	if err := h.submit(); err != nil {
		t.Fatalf("submit: %v", err)
	}
	issue := h.source(t)
	if !beads.HasLabel(issue, land.LabelReadyToLand) {
		t.Errorf("a moved head did not submit: labels %v", issue.Labels)
	}
	if beads.HasLabel(issue, land.LabelRework) {
		t.Errorf("a moved head kept %s: labels %v", land.LabelRework, issue.Labels)
	}
}

// TestSubmitResubmitsWhenTheRejectionWasNotDiffCaused: a conflict rejection
// waits on a rebase, not a code change. Standing down would strand it, so the
// ordinary submit runs.
func TestSubmitResubmitsWhenTheRejectionWasNotDiffCaused(t *testing.T) {
	t.Parallel()
	h := newSubmitHarness(t)
	h.bd.Seed(beads.Issue{
		ID: "bd-source", Title: "the work", Type: "task", Status: string(beads.StatusOpen),
		Labels: []string{land.LabelRework},
		Notes:  reworkStandDownNote("conflict", doneTestBranch, h.repo.head),
	})
	if err := h.submit(); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if issue := h.source(t); !beads.HasLabel(issue, land.LabelReadyToLand) {
		t.Errorf("a conflict rework did not resubmit: labels %v", issue.Labels)
	}
}

func TestRejectedBranchSeat(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, branch, want string }{
		{name: "polecat branch", branch: "polecat/rictus/gt-x+ab12", want: "rictus"},
		{name: "crew branch", branch: "crew/egret/gt-x", want: ""},
		{name: "polecat branch with no rest", branch: "polecat/rictus", want: ""},
		{name: "empty branch", branch: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := rejectedBranchSeat(tt.branch); got != tt.want {
				t.Errorf("rejectedBranchSeat(%q) = %q, want %q", tt.branch, got, tt.want)
			}
		})
	}
}

func TestReworkPushForRejectedSeat(t *testing.T) {
	t.Parallel()
	t.Run("the seat of the rejected branch is read from the note", func(t *testing.T) {
		t.Parallel()
		issue := reworkBead([]string{land.LabelRework}, reworkStandDownNote("gate", "polecat/rictus/gt-x+ab12", standDownHead))
		got := reworkPushFor(issue, reworkTestSeat, reworkTestEmail, "", "")
		if len(got.rejectedSeats) != 1 || got.rejectedSeats[0] != "rictus" {
			t.Errorf("rejected seats = %v, want [rictus]", got.rejectedSeats)
		}
	})
}

// TestSubmitReworkAdmitsEveryRejectedSeatsCommit: two rejections naming
// capstan and halyard admit capstan's origin commit and refuse an unnamed seat.
func TestSubmitReworkAdmitsEveryRejectedSeatsCommit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, author, email string
		wantErr             bool
	}{
		{name: "first attempt's seat admitted", author: "capstan", email: "capstan@gastown.local"},
		{name: "seat no rejection names refused", author: "quill", email: "quill@gastown.local", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := reworkWiringHarness(t, tc.author, tc.email)
			h.r.polecatName = "rudder"
			h.bd.Seed(beads.Issue{
				ID: "bd-source", Title: "the work", Type: "task", Status: string(beads.StatusHooked),
				Labels: []string{land.LabelRework},
				Notes: reworkStandDownNote("gate", "polecat/capstan/gt-x+ab12", standDownHead) + "\n" +
					reworkStandDownNote("gate", "polecat/halyard/gt-x+cd34", reworkWiringRejected),
			})
			if err := h.submit(); (err != nil) != tc.wantErr {
				t.Fatalf("submit error = %v, wantErr %v", err, tc.wantErr)
			}
			want := reworkWiringLocal
			if tc.wantErr {
				want = reworkWiringRejected
			}
			if got := h.repo.origin[doneTestBranch]; got != want {
				t.Errorf("origin %s = %s, want %s", doneTestBranch, got, want)
			}
		})
	}
}
