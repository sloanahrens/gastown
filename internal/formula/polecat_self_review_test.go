package formula

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// numberedItem returns the text of item n in the self-review step, from its
// "n. " line up to the next numbered item or the end of the step. It fails
// when the step has no such item.
func numberedItem(t *testing.T, step string, n int) string {
	t.Helper()
	lines := strings.Split(step, "\n")
	startRe := regexp.MustCompile(fmt.Sprintf(`^%d\. `, n))
	nextRe := regexp.MustCompile(fmt.Sprintf(`^%d\. `, n+1))
	start := -1
	for i, line := range lines {
		if start < 0 {
			if startRe.MatchString(line) {
				start = i
			}
			continue
		}
		if nextRe.MatchString(line) {
			return strings.Join(lines[start:i], "\n")
		}
	}
	if start < 0 {
		t.Fatalf("the self-review step has no item %d", n)
	}
	return strings.Join(lines[start:], "\n")
}

// collapse folds the line wrapping the formula uses into single spaces, so a
// check for a phrase does not depend on where the source wraps.
func collapse(s string) string {
	return regexp.MustCompile(`\s+`).ReplaceAllString(s, " ")
}

// TestPolecatSelfReviewIsThePreSubmitChecklist pins gt-df9f7v: the self-review
// step is the seat's single pre-submit checklist. It parses, sits between the
// commit and build-check steps, and has ten numbered items whose first walks
// the bead's requirements, whose fifth bounds the seats' waits, whose ninth
// reports the integration tier in the commit body where om reads it, and whose
// tenth is the contradiction rule (gt-emsjtj).
func TestPolecatSelfReviewIsThePreSubmitChecklist(t *testing.T) {
	t.Parallel()
	f := decodePolecatWork(t)

	// The checklist runs on committed changes: self-review's neighbours are
	// the commit step and the build check.
	ids := make([]string, len(f.Steps))
	for i, s := range f.Steps {
		ids[i] = s.ID
	}
	prev, next := "", ""
	for i, id := range ids {
		if id != "self-review" {
			continue
		}
		if i > 0 {
			prev = ids[i-1]
		}
		if i+1 < len(ids) {
			next = ids[i+1]
		}
	}
	if prev != "commit-changes" || next != "build-check" {
		t.Errorf("self-review sits between %q and %q, want commit-changes and build-check", prev, next)
	}

	step := f.step(t, "self-review")

	// Exactly ten items: the checklist plus the contradiction rule.
	if got := len(regexp.MustCompile(`(?m)^\d+\. `).FindAllString(step, -1)); got != 10 {
		t.Fatalf("the self-review step has %d numbered items, want 10", got)
	}

	// Item 1 extends the plan written in "Before you write code" with the diff
	// line that meets each requirement; it points at that plan rather than
	// restating how to write it (R2).
	item1 := collapse(numberedItem(t, step, 1))
	for _, want := range []string{"Before you write code", "Acceptance"} {
		if !strings.Contains(item1, want) {
			t.Errorf("item 1 does not walk the requirements: lacks %q:\n%s", want, item1)
		}
	}
	if strings.Contains(item1, "Write a short plan") {
		t.Errorf("item 1 restates the plan procedure instead of pointing at it:\n%s", item1)
	}

	// Item 5 is the waits check: it names the unbounded-wait tokens and the
	// bound every hit needs.
	item5 := collapse(numberedItem(t, step, 5))
	for _, want := range []string{"time[.]Sleep", "deadline"} {
		if !strings.Contains(item5, want) {
			t.Errorf("item 5 is not the waits check: lacks %q:\n%s", want, item5)
		}
	}

	// Item 9 names the integration files in the commit body, where om reads
	// it, not in bead notes.
	item9 := collapse(numberedItem(t, step, 9))
	for _, want := range []string{
		"//go:build integration",
		"near the top of the commit body",
		"not bead notes",
	} {
		if !strings.Contains(item9, want) {
			t.Errorf("item 9 lacks %q:\n%s", want, item9)
		}
	}
}

// TestPolecatSelfReviewItem9CarriesTheScopeAndTierChecks pins gt-kz8cei: item
// 9 of the self-review step holds the two checks the directive's "Before gt
// done" list has and the step lacked, so that list can become a pointer
// without losing them. It fails on a formula whose item 9 lacks either check.
func TestPolecatSelfReviewItem9CarriesTheScopeAndTierChecks(t *testing.T) {
	t.Parallel()
	step := decodePolecatWork(t).step(t, "self-review")

	item9 := collapse(numberedItem(t, step, 9))
	for _, want := range []string{
		// A go.mod change states its reason in the commit body.
		"go.mod changes carry a Rationale line",
		// The search is repo-wide, so it reaches integration-tagged files in
		// packages the diff does not touch.
		"grep -rl 'go:build integration' --include='*.go' .",
		"every package, not only the one you changed",
	} {
		if !strings.Contains(item9, want) {
			t.Errorf("item 9 lacks %q:\n%s", want, item9)
		}
	}
}

// TestSelfReviewItem4ListsAddedErrorReturns pins gt-nl64jf: item 4 lists added error returns and asks for the test row driving each.
func TestSelfReviewItem4ListsAddedErrorReturns(t *testing.T) {
	t.Parallel()
	item4 := collapse(numberedItem(t, decodePolecatWork(t).step(t, "self-review"), 4))
	for _, want := range []string{
		`D -- '*.go' ':!*_test.go' | grep -nE`,
		"Each hit is an error branch",
		"name the test row that drives it, or remove the branch",
	} {
		if !strings.Contains(item4, want) {
			t.Errorf("item 4 lacks %q:\n%s", want, item4)
		}
	}

	_, after, ok := strings.Cut(item4, "grep -nE '")
	if !ok {
		t.Fatalf("item 4 has no grep -nE pattern:\n%s", item4)
	}
	pattern, _, ok := strings.Cut(after, "'")
	if !ok {
		t.Fatalf("item 4's grep -nE pattern is not closed:\n%s", item4)
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("item 4's pattern %q does not compile: %v", pattern, err)
	}

	cases := []struct {
		name, line string
		want       bool
	}{
		{"bare error", "+\treturn err", true},
		{"error beside other values", "+\treturn 0, err", true},
		{"named error variable", "+\treturn readErr", true},
		{"fmt.Errorf wrap", `+\treturn fmt.Errorf("open: %w", err)`, true},
		{"errors.New refusal", `+\treturn errors.New("missing name")`, true},
		{"added nil return", "+\treturn nil", false},
		{"removed error return", "-\treturn err", false},
		{"added error check", "+\tif err != nil {", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := re.MatchString(tc.line); got != tc.want {
				t.Errorf("pattern %q on %q = %v, want %v", pattern, tc.line, got, tc.want)
			}
		})
	}
}

// TestSelfReviewContradictionItem pins gt-emsjtj: when an acceptance box and a
// Constraint cannot both hold, the seat stops and escalates naming both, rather
// than inventing an exemption, allowlist row or special case that lets each
// side pass (gt-s7suwn, gt-4kf6kk).
func TestSelfReviewContradictionItem(t *testing.T) {
	t.Parallel()
	step := decodePolecatWork(t).step(t, "self-review")

	// The step's exit criteria follow the last item; keep the assertion on the
	// item's own text.
	item10 := collapse(numberedItem(t, step, 10))
	if before, _, ok := strings.Cut(item10, "**Exit criteria:**"); ok {
		item10 = before
	}
	for _, want := range []string{
		"Contradictions",
		"gt escalate",
		"acceptance box",
		"Constraint",
		"naming both",
		"never add an exemption, allowlist row or special case",
	} {
		if !strings.Contains(item10, want) {
			t.Errorf("item 10 lacks %q:\n%s", want, item10)
		}
	}

	// Items one to nine keep their text and order (gt-emsjtj), so the
	// contradiction rule is last.
	if regexp.MustCompile(`(?m)^11\. `).MatchString(step) {
		t.Errorf("the self-review step has an item after the contradiction rule")
	}
}
