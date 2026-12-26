package done

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// TestOverSizeMarkOnSubmit: a polecat and crew submission of 301 lines still submit with the oversize comment, label, and ready mark; no counter warns and submits.
func TestOverSizeMarkOnSubmit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		crew  bool
		count func(string, string) (int, error)
	}{
		{"polecat 301", false, func(string, string) (int, error) { return 301, nil }},
		{"crew 301", true, func(string, string) (int, error) { return 301, nil }},
		{"no counter", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSubmitHarness(t)
			if tc.crew {
				h = newCrewSubmitHarness(t)
			}
			h.r.deps.addedLines = tc.count
			var warnings []string
			h.r.warn = func(f string, _ ...any) { warnings = append(warnings, f) }
			submit := h.submit
			if tc.crew {
				submit = func() error { return submitCrewForLanding(h.r) }
			}
			if err := submit(); err != nil {
				t.Fatalf("submit: %v", err)
			}
			issue := h.source(t)
			comments, cerr := h.bd.Comments("bd-source")
			if !beads.HasLabel(issue, land.LabelReadyToLand) || cerr != nil {
				t.Fatalf("labels %v, comments %v (%v); want ready to land", issue.Labels, comments, cerr)
			}
			if tc.count == nil {
				if len(warnings) != 1 || !strings.Contains(warnings[0], "was not counted") || beads.HasLabel(issue, overSizeLabel) {
					t.Errorf("warnings = %v, labels %v; want one not-counted warning and no %s", warnings, issue.Labels, overSizeLabel)
				}
				return
			}
			if len(comments) == 0 || !beads.HasLabel(issue, overSizeLabel) || comments[len(comments)-1].Author != h.r.sender || !strings.Contains(comments[len(comments)-1].Text, "301") {
				t.Errorf("labels %v, comments %+v; want %s and an oversize comment naming 301 by %s", issue.Labels, comments, overSizeLabel, h.r.sender)
			}
		})
	}
}

// TestOverSizeKeepsTheRefusal: a polecat past twice its declared 70-line limit is still refused and gets no over-300-lines label.
func TestOverSizeKeepsTheRefusal(t *testing.T) {
	t.Parallel()
	h := pastLimitHarness(t, backendOpenShell, true, false)
	h.bd.Seed(beads.Issue{ID: "bd-source", Title: "the work", Type: "task", Status: string(beads.StatusHooked), Description: "Change: at most 70 added lines in 2 files."})
	h.r.deps.checkBranch = func(baseRef string, sub doneSubmission) error { return checkBranchForSubmit(h.r, sub, baseRef) }
	h.r.deps.addedLines = func(string, string) (int, error) { return 301, nil }
	err := h.submit()
	if err == nil || !strings.Contains(err.Error(), "Change exceeds the 70-added-line constraint") || !strings.Contains(err.Error(), "141 added lines") {
		t.Fatalf("submit error = %v, want the 70-line limit refusal for 141 added lines", err)
	}
	if issue := h.source(t); beads.HasLabel(issue, overSizeLabel) || beads.HasLabel(issue, land.LabelReadyToLand) {
		t.Errorf("labels %v after the refusal, want no %s and no %s", issue.Labels, overSizeLabel, land.LabelReadyToLand)
	}
}

// TestCrewSubmitDepsCounterRefusesAnUncountableRepo: a repo without AddedLinesBetween errors instead of counting zero.
func TestCrewSubmitDepsCounterRefusesAnUncountableRepo(t *testing.T) {
	t.Parallel()
	deps := crewSubmitDeps(&doneRun{}, Options{}, newFakeDoneRepo())
	if _, err := deps.addedLines("origin/main", "head"); err == nil || !strings.Contains(err.Error(), "does not count added lines") {
		t.Fatalf("addedLines error = %v, want an uncountable-repo refusal", err)
	}
}
