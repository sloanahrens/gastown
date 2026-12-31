package land

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// gateRecipeReadFailsRepo fails the read of the gate recipe list and passes
// every other read through.
type gateRecipeReadFailsRepo struct {
	Repo
	err error
}

func (r gateRecipeReadFailsRepo) ShowFileAtRev(ref, path string) (string, error) {
	if path == gateRecipeFile {
		return "", r.err
	}
	return r.Repo.ShowFileAtRev(ref, path)
}

// TestGateRecipeChangeIsHeld: a head that changes the gate's own recipe, or
// whose recipe diff or base list cannot be read, is refused as a policy hold
// with Rework and NoEscalate false before om or the gate runs, and the head is
// not merged. Mutant: deleting the gateRecipeRejection call in reviewCar lets
// each row reach om and land instead of refusing.
func TestGateRecipeChangeIsHeld(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		path     string
		diffFail bool
		listFail bool
		want     []string
		gitErr   string // error text logged, not put in the reason
		logLine  string // the gate recipe log line that carries it
	}{
		{name: "the Makefile", path: "Makefile", want: []string{"Makefile"}},
		{name: "a file under scripts/ci", path: "scripts/ci/gate.sh", want: []string{"scripts/ci/gate.sh"}},
		{name: "a diff that cannot be read", diffFail: true, want: []string{"could not be read"},
			gitErr: "fatal: bad revision", logLine: "for the .gate-recipe check: git diff: fatal: bad revision"},
		{name: "a list that cannot be read", listFail: true, want: []string{gateRecipeFile},
			gitErr: "fatal: bad object", logLine: "reading .gate-recipe at base: git show: fatal: bad object"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			reviewed := false
			f.review.fn = func(string) (Verdict, error) {
				reviewed = true
				return Verdict{Verdict: VerdictApprove, Score: 0.9}, nil
			}
			if !tc.diffFail && !tc.listFail {
				f.branchEditing(tc.path, "edited\n")
			} else {
				// A crew/ head with no review passes the .forgejo/ hold and
				// reaches the gate recipe check.
				f.onCrewBranch()
			}
			l := f.lander()
			var out strings.Builder
			l.Out = &out
			if tc.diffFail {
				l.openRepo = func(dir string) Repo { return diffFailsRepo{Repo: f.git.Open(dir)} }
			}
			if tc.listFail {
				l.openRepo = func(dir string) Repo {
					return gateRecipeReadFailsRepo{Repo: f.git.Open(dir), err: errors.New("git show: fatal: bad object")}
				}
			}
			_, err := l.Land(context.Background(), f.work)
			rej := f.assertRejected(t, err, RejectPolicy, LabelNeedsOverseer)
			if rej.Rework || rej.NoEscalate {
				t.Errorf("Rework=%v NoEscalate=%v, want both false", rej.Rework, rej.NoEscalate)
			}
			if !strings.HasPrefix(rej.Reason, "gate recipe hold:") {
				t.Errorf("reason %q, want it to start with gate recipe hold:", rej.Reason)
			}
			if !strings.Contains(rej.Reason, NoteField(f.work.Head)) {
				t.Errorf("reason %q does not name the head", rej.Reason)
			}
			for _, want := range tc.want {
				if !strings.Contains(rej.Reason, want) {
					t.Errorf("reason %q does not name %s", rej.Reason, want)
				}
			}
			if tc.gitErr != "" && (strings.Contains(rej.Reason, tc.gitErr) || !strings.Contains(out.String(), tc.logLine)) {
				t.Errorf("reason %q / log %q: want %q logged and kept out of the reason", rej.Reason, out.String(), tc.logLine)
			}
			if reviewed {
				t.Error("om ran on a held gate recipe change")
			}
			if n := len(f.gate.dirs); n != 0 {
				t.Errorf("candidate reached its gate %d time(s) on a held gate recipe change", n)
			}
		})
	}
}

// TestGateRecipeListIsReadFromBase: a glob listed in the base .gate-recipe is
// held when the head changes it, even when the head also drops its line from
// the list. Mutant: reading .gate-recipe from the branch, or skipping the base
// globs, lets the second row's changed glob go unnamed and unheld.
func TestGateRecipeListIsReadFromBase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{name: "a listed glob is changed", files: map[string]string{"listed/gate.txt": "new\n"}},
		{name: "the head drops the line naming the glob", files: map[string]string{gateRecipeFile: "# gate recipe\n", "listed/gate.txt": "new\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			f.base = f.git.Commit(f.t, f.origin, "main", "main: add the gate recipe", map[string]string{
				gateRecipeFile:    "# gate recipe\nlisted/gate.txt\n",
				"listed/gate.txt": "old\n",
			})
			f.git.SetRef(f.t, f.origin, "refs/heads/"+fixtureBranch, f.base)
			f.ready(f.git.Commit(f.t, f.origin, fixtureBranch, "feat: edit a listed glob", tc.files))
			f.review.fn = func(string) (Verdict, error) {
				t.Error("om ran on a head that changes a glob listed at base")
				return Verdict{}, errors.New("unreachable")
			}

			_, err := f.lander().Land(context.Background(), f.work)
			rej := f.assertRejected(t, err, RejectPolicy, LabelNeedsOverseer)
			if !strings.HasPrefix(rej.Reason, "gate recipe hold:") || !strings.Contains(rej.Reason, "listed/gate.txt") {
				t.Errorf("reason %q, want gate recipe hold: naming listed/gate.txt", rej.Reason)
			}
		})
	}
}

// TestGateRecipeReleasedByOverseerReview: a head that changes the gate recipe
// on a crew/ branch and carries the overseer's review passes the hold, and om
// still reviews it. Mutant: keeping the hold without checking released refuses
// the reviewed head before om runs.
func TestGateRecipeReleasedByOverseerReview(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.branchEditing("Makefile", "all:\n\techo hi\n")
	f.onCrewBranch()
	f.reviewHead()

	res, err := f.lander().Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land: %v; a reviewed crew/ head is released from the gate recipe hold", err)
	}
	if len(f.review.calls) != 1 || res.Verdict.Verdict != VerdictApprove {
		t.Errorf("om calls=%d verdict=%q, want 1 call and %q", len(f.review.calls), res.Verdict.Verdict, VerdictApprove)
	}
	if f.originMain() != res.LandedCommit {
		t.Errorf("origin/main = %s, want the landing %s", f.originMain(), res.LandedCommit)
	}
}
