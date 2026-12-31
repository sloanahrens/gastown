package land

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

func setAcceptance(t *testing.T, f *landFixture, text string) {
	t.Helper()
	if err := f.bd.Update(f.work.BeadID, beads.UpdateOptions{Acceptance: &text}); err != nil {
		t.Fatal(err)
	}
}
func commitTest(t *testing.T, f *landFixture, files map[string]string) {
	t.Helper()
	f.ready(f.git.Commit(t, f.origin, fixtureBranch, "feat: add a test", files))
}

// TestMissingNamedTestIsRefused: a box citing a test found in neither tree
// refuses before om or the gate, naming each missing test; waived heads too.
func TestMissingNamedTestIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, acceptance string
		setup            func(*testing.T, *landFixture)
		want             []string
	}{
		{"a non-test-file match and a missing test", "- [x] proves it (TestInMain and TestGhost, TestGhost again)", func(t *testing.T, f *landFixture) {
			commitTest(t, f, map[string]string{"main.go": "package p\n\nfunc TestInMain(t *testing.T) {}\n"})
		}, []string{"TestInMain", "TestGhost"}},
		{"a match at base outside a test file", "- [x] x (TestInBaseMain)", func(t *testing.T, f *landFixture) {
			f.baseWithFiles(map[string]string{"main.go": "package p\n\nfunc TestInBaseMain(t *testing.T) {}\n"})
			f.ready(f.git.CommitRemoving(t, f.origin, fixtureBranch, "feat: drop it", nil, "main.go"))
		}, []string{"TestInBaseMain"}},
		{"an overseer-waived head", "- [x] x (TestGhost)", func(_ *testing.T, f *landFixture) {
			f.crewWorkflowHead()
			f.reviewHead()
		}, []string{"TestGhost"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			if tc.setup != nil {
				tc.setup(t, f)
			}
			setAcceptance(t, f, tc.acceptance)
			reviewed := false
			f.review.fn = func(string) (Verdict, error) { reviewed = true; return Verdict{Verdict: VerdictApprove}, nil }
			_, err := f.lander().Land(context.Background(), f.work)
			rej := f.assertRejected(t, err, RejectPolicy, LabelRework)
			if !rej.Rework {
				t.Error("missing named test must be rework")
			}
			for _, name := range tc.want {
				if !strings.Contains(rej.Reason, name) {
					t.Errorf("reason %q does not name %s", rej.Reason, name)
				}
			}
			if reviewed || len(f.gate.dirs) != 0 {
				t.Errorf("reviewed=%v gateRuns=%d, want neither", reviewed, len(f.gate.dirs))
			}
		})
	}
}

type namedTestGrepFailsRepo struct {
	Repo
	fail func(rev string) bool
}

func (r namedTestGrepFailsRepo) GrepFilesAtRev(rev string, needles ...string) ([]string, error) {
	if r.fail(rev) {
		return nil, errors.New("git grep: simulated failure")
	}
	return r.Repo.GrepFilesAtRev(rev, needles...)
}

// TestNamedTestLookup: tests may live at merged or base; a grep error is never a pass.
func TestNamedTestLookup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, acceptance string
		setup            func(*testing.T, *landFixture)
		fail             func(*landFixture, string) bool
		wantInfra        bool
	}{
		{"a test at the merged commit passes", "- [x] x (TestAtHead)", func(t *testing.T, f *landFixture) {
			commitTest(t, f, map[string]string{"at_head_test.go": "package p\n\nfunc TestAtHead(t *testing.T) {}\n"})
		}, nil, false},
		{"a test present only at base passes", "- [x] x (TestOnBase)", func(t *testing.T, f *landFixture) {
			f.baseWithFiles(map[string]string{"base_test.go": "package p\n\nfunc TestOnBase(t *testing.T) {}\n"})
			f.ready(f.git.CommitRemoving(t, f.origin, fixtureBranch, "feat: drop it", nil, "base_test.go"))
		}, nil, false},
		{"a family name is skipped and prose is not a citation", "- [x] TestFamilyThing* and Testing work", nil, nil, false},
		{"a subtest checks its parent test", "- [x] x (TestParent/sub)", func(t *testing.T, f *landFixture) {
			commitTest(t, f, map[string]string{"parent_test.go": "package p\n\nfunc TestParent(t *testing.T) {}\n"})
		}, nil, false},
		{"a grep error at the merged commit is infrastructure", "- [x] x (TestAbsent)", nil, func(*landFixture, string) bool { return true }, true},
		{"a grep error at base is infrastructure", "- [x] x (TestAbsent)", nil, func(f *landFixture, rev string) bool { return rev == f.base }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			if tc.setup != nil {
				tc.setup(t, f)
			}
			setAcceptance(t, f, tc.acceptance)
			reviewed := false
			f.review.fn = func(string) (Verdict, error) { reviewed = true; return Verdict{Verdict: VerdictApprove}, nil }
			l := f.lander()
			if tc.fail != nil {
				l.openRepo = func(dir string) Repo {
					return namedTestGrepFailsRepo{f.git.Open(dir), func(rev string) bool { return tc.fail(f, rev) }}
				}
			}
			_, err := l.Land(context.Background(), f.work)
			if tc.wantInfra {
				var inf *InfraError
				if !errors.As(err, &inf) || inf.Stage != "named tests" {
					t.Fatalf("Land error = %T %v, want *InfraError at named tests", err, err)
				}
				if f.originMain() != f.base || reviewed || len(f.gate.dirs) != 0 {
					t.Errorf("grep error side effects: main=%v reviewed=%v gate=%d", f.originMain() != f.base, reviewed, len(f.gate.dirs))
				}
				return
			}
			if err != nil {
				t.Fatalf("Land: %v", err)
			}
			if f.originMain() == f.base || !reviewed {
				t.Errorf("landed=%v reviewed=%v, want both", f.originMain() != f.base, reviewed)
			}
		})
	}
}

// TestNamedTestExtraction: only the listed shapes are read as cited test names.
func TestNamedTestExtraction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, acceptance string
		want             []string
	}{
		{"a plain name", "- [x] proves TestFoo", []string{"TestFoo"}},
		{"an underscore after Test", "- [x] proves Test_foo", []string{"Test_foo"}},
		{"a subtest checks its parent", "- [x] proves TestParent/sub", []string{"TestParent"}},
		{"a name cited twice is listed once", "- [x] TestTwice then TestTwice", []string{"TestTwice"}},
		{"shapes that are not names", "- [x] Testing Tests Test2e MyTestHelper TestFamily* Test 2", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := namedTests(&beads.Issue{AcceptanceCriteria: tc.acceptance})
			if !slices.Equal(got, tc.want) {
				t.Errorf("namedTests(%q) = %q, want %q", tc.acceptance, got, tc.want)
			}
		})
	}
}
