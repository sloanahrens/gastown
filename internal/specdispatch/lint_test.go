package specdispatch

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

const goodDescription = `## Goal
A thing exists.

## Constraints
Go only.

## Out of scope
Nothing else.

## Gate
make gate

## Size
one worker, one MR`

const goodAcceptance = `- [ ] one
- [ ] two
- [ ] three`

// goodSpec is a plain work bead: no spec label, type task. The shape is the
// whole gate (gt-mmsr2), so it must lint clean as it stands.
func goodSpec() Spec {
	return Spec{
		ID:          "gt-good",
		Title:       "Add a thing",
		Type:        "task",
		Status:      "open",
		Description: goodDescription,
		Acceptance:  goodAcceptance,
	}
}

func defaultTemplate() Template { return Template{Sections: DefaultSections, Source: "built-in"} }

func TestLintCleanSpec(t *testing.T) {
	t.Parallel()
	v := Lint(goodSpec(), defaultTemplate())
	if !v.Clean() {
		t.Fatalf("clean spec refused: %s", v.Line("gt-good"))
	}
	if got := v.Line("gt-good"); got != "gt-good: spec lint ok" {
		t.Errorf("Line = %q", got)
	}
}

// sizedSpec is goodSpec with its Size body replaced, so one test drives the
// Size rule without disturbing the rest of the shape.
func sizedSpec(size string, labels ...string) Spec {
	s := goodSpec()
	s.Description = strings.Replace(s.Description, "one worker, one MR", size, 1)
	s.Labels = labels
	return s
}

// A bead for the overseer is not polecat work, so its Size may say one
// overseer session instead of one worker (gt-hgt9j.13).
func TestOwnerSessionAcceptsOverseerOnlyBead(t *testing.T) {
	t.Parallel()
	s := sizedSpec("One overseer session of about an hour.", "overseer-only")
	if v := Lint(s, defaultTemplate()); !v.Clean() {
		t.Fatalf("overseer-only bead refused: %s", v.Line(s.ID))
	}
}

// The operator wording is accepted the same way (gt-hgt9j.13).
func TestOwnerSessionAcceptsOperatorOnlyBead(t *testing.T) {
	t.Parallel()
	s := sizedSpec("one operator session", "operator-only")
	if v := Lint(s, defaultTemplate()); !v.Clean() {
		t.Fatalf("operator-only bead refused: %s", v.Line(s.ID))
	}
}

// The wording alone buys nothing: an ordinary bead keeps the one-worker rule
// and is refused on size (gt-hgt9j.13).
func TestOwnerSessionRefusesOrdinaryBead(t *testing.T) {
	t.Parallel()
	s := sizedSpec("One overseer session of about an hour.")
	v := Lint(s, defaultTemplate())
	if v.Route != RouteRefuse || v.Field != "size" {
		t.Fatalf("Lint = %+v, want route %s field %q", v, RouteRefuse, "size")
	}
}

// Spec.HasLabel trims and folds, so a label written with padding and capitals
// counts (gt-hgt9j.13).
func TestOwnerSessionLabelMatchIgnoresCaseAndSpace(t *testing.T) {
	t.Parallel()
	s := sizedSpec("One overseer session of about an hour.", " Overseer-Only ")
	if v := Lint(s, defaultTemplate()); !v.Clean() {
		t.Fatalf("padded label refused: %s", v.Line(s.ID))
	}
}

// The owner wording relaxes the Size rule alone: an overseer-only bead missing
// its Gate section is still refused (gt-hgt9j.13).
func TestOwnerSessionStillChecksSections(t *testing.T) {
	t.Parallel()
	s := sizedSpec("One overseer session of about an hour.", "overseer-only")
	var kept []string
	skip := false
	for _, line := range strings.Split(s.Description, "\n") {
		if strings.HasPrefix(line, "## ") {
			skip = strings.EqualFold(strings.TrimPrefix(line, "## "), "Gate")
		}
		if !skip {
			kept = append(kept, line)
		}
	}
	s.Description = strings.Join(kept, "\n")
	v := Lint(s, defaultTemplate())
	if v.Route != RouteRefuse || v.Field != "## Gate" {
		t.Fatalf("Lint = %+v, want route %s field %q", v, RouteRefuse, "## Gate")
	}
}

// Every required field, removed one at a time, must refuse and name that field.
func TestLintNamesEveryMissingField(t *testing.T) {
	t.Parallel()
	removeSection := func(name string) func(*Spec) {
		return func(s *Spec) {
			var kept []string
			skip := false
			for _, line := range strings.Split(s.Description, "\n") {
				if strings.HasPrefix(line, "## ") {
					skip = strings.EqualFold(strings.TrimPrefix(line, "## "), name)
				}
				if !skip {
					kept = append(kept, line)
				}
			}
			s.Description = strings.Join(kept, "\n")
		}
	}
	emptySection := func(name, body string) func(*Spec) {
		return func(s *Spec) {
			s.Description = strings.Replace(s.Description, "## "+name+"\n"+body, "## "+name+"\n", 1)
		}
	}
	cases := []struct {
		name  string
		edit  func(*Spec)
		field string
		route Route
	}{
		{"no goal", removeSection("Goal"), "## Goal", RouteRefuse},
		{"no constraints", removeSection("Constraints"), "## Constraints", RouteRefuse},
		{"no out of scope", removeSection("Out of scope"), "## Out of scope", RouteRefuse},
		{"no gate", removeSection("Gate"), "## Gate", RouteRefuse},
		{"no size", removeSection("Size"), "## Size", RouteRefuse},
		{"empty goal", emptySection("Goal", "A thing exists."), "## Goal", RouteRefuse},
		{"empty gate", emptySection("Gate", "make gate"), "## Gate", RouteRefuse},
		{"no acceptance", func(s *Spec) { s.Acceptance = "" }, "acceptance", RouteRefuse},
		{"size not one worker", func(s *Spec) {
			s.Description = strings.Replace(s.Description, "one worker, one MR", "two weeks", 1)
		}, "size", RouteRefuse},
		{"size needs planning", func(s *Spec) {
			s.Description = strings.Replace(s.Description, "one worker, one MR", "needs planning: three packages", 1)
		}, "size", RoutePlanning},
		{"needs-planning label", func(s *Spec) { s.Labels = append(s.Labels, "needs-planning") }, "size", RoutePlanning},
		{"too many acceptance items", func(s *Spec) {
			s.Acceptance = strings.Repeat("- [ ] item\n", MaxAcceptance+1)
		}, "size", RoutePlanning},
		{"epic", func(s *Spec) { s.Type = "epic" }, "not a work bead", RouteRefuse},
		{"agent bead by type", func(s *Spec) { s.Type = "agent" }, "not a work bead", RouteRefuse},
		{"agent bead by label", func(s *Spec) { s.Labels = []string{"gt:agent"} }, "not a work bead", RouteRefuse},
		{"wisp by type", func(s *Spec) { s.Type = "wisp" }, "not a work bead", RouteRefuse},
		{"wisp by label", func(s *Spec) { s.Labels = []string{"gt:wisp"} }, "not a work bead", RouteRefuse},
		// A molecule wisp reads as a plain bead: only ephemeral says what it
		// is (bd show on a live wisp, 2026-10-02).
		{"wisp by ephemeral", func(s *Spec) { s.Type = "molecule"; s.Ephemeral = true }, "not a work bead", RouteRefuse},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := goodSpec()
			tc.edit(&s)
			v := Lint(s, defaultTemplate())
			if v.Route != tc.route || v.Field != tc.field {
				t.Fatalf("Lint = %+v, want route %s field %q", v, tc.route, tc.field)
			}
			line := v.Line(s.ID)
			if strings.Contains(line, "\n") || !strings.HasPrefix(line, s.ID+": ") {
				t.Errorf("report is not one line naming the bead: %q", line)
			}
			if tc.route == RouteRefuse && !strings.Contains(line, tc.field) {
				t.Errorf("refusal %q does not name field %q", line, tc.field)
			}
		})
	}
}

// Shape is property of the bead, not its type: every work-bead type lints the
// same, and neither the type nor a missing spec label is a refusal (gt-mmsr2).
func TestLintChecksEveryWorkBeadType(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{"task", "bug", "feature", "", "TASK"} {
		t.Run("type "+typ, func(t *testing.T) {
			s := goodSpec()
			s.Type = typ
			if v := Lint(s, defaultTemplate()); !v.Clean() {
				t.Fatalf("type %q refused a good shape: %s", typ, v.Line(s.ID))
			}
		})
	}
	s := goodSpec()
	s.Labels = []string{"spec"} // the retired label is accepted and ignored
	if v := Lint(s, defaultTemplate()); !v.Clean() {
		t.Fatalf("retired spec label changed the verdict: %s", v.Line(s.ID))
	}
}

// A bead that is not work is refused before its shape is read, and the reason
// names what it is.
func TestLintRefusesNonWorkBeadsWithoutReadingShape(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		edit func(*Spec)
		why  string
	}{
		{"epic", func(s *Spec) { s.Type = "epic" }, "type epic"},
		{"agent type", func(s *Spec) { s.Type = "agent" }, "type agent"},
		{"agent label", func(s *Spec) { s.Labels = []string{"gt:agent"} }, "label gt:agent"},
		{"wisp type", func(s *Spec) { s.Type = "wisp" }, "type wisp"},
		{"wisp label", func(s *Spec) { s.Labels = []string{"gt:wisp"} }, "label gt:wisp"},
		{"wisp ephemeral", func(s *Spec) { s.Type = "molecule"; s.Ephemeral = true }, "wisp"},
		{"message", func(s *Spec) { s.Type = "message" }, "type message"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := goodSpec()
			tc.edit(&s)
			// A shape that would otherwise be clean must not save it: the
			// sections are never read.
			v := Lint(s, defaultTemplate())
			if v.Route != RouteRefuse || v.Field != "not a work bead" || !strings.Contains(v.Reason, tc.why) {
				t.Fatalf("Lint = %+v, want refuse not a work bead ~%q", v, tc.why)
			}
			if len(v.Refusals) != 1 {
				t.Fatalf("refusals = %+v, want exactly the one", v.Refusals)
			}
			line := v.Line(s.ID)
			if strings.Contains(line, "\n") || !strings.Contains(line, "not a work bead") {
				t.Errorf("line = %q, want one line saying not a work bead", line)
			}
		})
	}
}

func TestNotWorkBead(t *testing.T) {
	t.Parallel()
	if why := NotWorkBead(goodSpec()); why != "" {
		t.Errorf("task is a work bead: %q", why)
	}
	types := NonWorkBeadTypes()
	for _, want := range []string{"epic", "wisp", "agent"} {
		if !slices.Contains(types, want) {
			t.Errorf("NonWorkBeadTypes = %v, missing %q", types, want)
		}
	}
	// The list is freshly built, not a shared slice a caller could mutate.
	types[0] = "task"
	if got := NotWorkBead(Spec{Type: "epic"}); got != "type epic" {
		t.Errorf("NonWorkBeadTypes aliases the shared list: %q", got)
	}
}

// TestNotWorkBeadTitleFamilies pins the title-prefix verdict on its own: a
// typeless Compaction Report is a runtime record the dispatcher must refuse,
// and a title that only mentions one is work.
func TestNotWorkBeadTitleFamilies(t *testing.T) {
	t.Parallel()
	if got := NotWorkBead(Spec{Title: "Compaction Report 2026-09-08", Type: "task"}); got != "title Compaction Report" {
		t.Errorf("typeless Compaction Report: NotWorkBead = %q, want %q", got, "title Compaction Report")
	}
	if got := NotWorkBead(Spec{Title: "Handle the Compaction Report pipeline", Type: "task"}); got != "" {
		t.Errorf("work that mentions a Compaction Report: NotWorkBead = %q, want work", got)
	}
}

// TestNotWorkBeadAgreesWithBoard holds the spec dispatcher and the ready board
// to one answer. Each case states the reason the dispatcher must give, written
// out here so the test cannot pass by reading the shared predicate back. The
// board's side is beads.IsNonDispatchableBead, the call gt ready and the
// dispatch-check make, and it must agree with the dispatcher on work versus not.
func TestNotWorkBeadAgreesWithBoard(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		issue beads.Issue
		want  string
	}{
		{"plain task", beads.Issue{Title: "fix the flaky test", Type: "task"}, ""},
		{"epic", beads.Issue{Title: "de-flake the suite", Type: "epic"}, "type epic"},
		{"unlabelled task titled HANDOFF", beads.Issue{Title: "HANDOFF: x", Type: "task"}, ""},
		{"compaction report without a type", beads.Issue{Title: "Compaction Report gt-9", Type: "task"}, "title Compaction Report"},
		{"ephemeral wisp", beads.Issue{Title: "mol-polecat-work step", Type: "task", Ephemeral: true}, "wisp"},
		{"agent label", beads.Issue{Title: "polecat goose", Type: "task", Labels: []string{"gt:agent"}}, "label gt:agent"},
		{"bug filed against the harness", beads.Issue{Title: "main_branch_test: gastown killed", Type: "bug"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := Spec{
				Title:     tc.issue.Title,
				Type:      tc.issue.Type,
				Labels:    tc.issue.Labels,
				Ephemeral: tc.issue.Ephemeral,
			}
			if got := NotWorkBead(spec); got != tc.want {
				t.Errorf("NotWorkBead = %q, want %q", got, tc.want)
			}
			issue := tc.issue
			if got := beads.IsNonDispatchableBead(&issue); got != (tc.want != "") {
				t.Errorf("board IsNonDispatchableBead = %v, but the dispatcher's reason is %q: the dispatcher and the board disagree", got, tc.want)
			}
		})
	}
}

// Every failure is reported, in check order, with the first as Field/Reason:
// the one-line report is unchanged and --json can act on the rest.
func TestLintListsEveryRefusalInOrder(t *testing.T) {
	t.Parallel()
	s := goodSpec()
	s.Description = "## Goal\nA thing."
	s.Acceptance = ""
	v := Lint(s, defaultTemplate())
	if v.Route != RouteRefuse || v.Field != "## Constraints" {
		t.Fatalf("first refusal = %+v, want ## Constraints", v)
	}
	var fields []string
	for _, r := range v.Refusals {
		fields = append(fields, r.Field)
	}
	if got := strings.Join(fields, "|"); got != "## Constraints|## Out of scope|## Gate|## Size|acceptance" {
		t.Fatalf("refusals = %s", got)
	}
	if v.Line(s.ID) != "gt-good: spec lint refused: ## Constraints: section missing" {
		t.Errorf("line = %q", v.Line(s.ID))
	}
}

// ShapeNote is the comment a warn-mode shape gate leaves on a bead: every
// refusal, or the planning route, in seat-refill's own text (gt-cq5gb).
func TestVerdictShapeNote(t *testing.T) {
	t.Parallel()
	if got := (LintVerdict{Route: RouteDispatch}).ShapeNote(); got != "" {
		t.Errorf("clean verdict note = %q, want empty", got)
	}
	planning := LintVerdict{Route: RoutePlanning, Field: "size", Reason: "size says: needs planning"}
	if got := planning.ShapeNote(); got != "SHAPE: needs planning" {
		t.Errorf("planning note = %q", got)
	}

	s := goodSpec()
	s.Description = "## Goal\nA thing."
	s.Acceptance = ""
	if got := Lint(s, defaultTemplate()).ShapeNote(); got != "SHAPE: ## Constraints: section missing; ## Out of scope: section missing; ## Gate: section missing; ## Size: section missing; acceptance: no acceptance criteria" {
		t.Errorf("refusal note = %q", got)
	}
	// A refused verdict with no refusals still renders a note.
	if got := (LintVerdict{Route: RouteRefuse}).ShapeNote(); got != "SHAPE: refused" {
		t.Errorf("empty refusal note = %q", got)
	}
}

// UnshapedReason is the dispatcher's hold reason for a refused bead: every
// failed field, in check order, after the "unshaped:" prefix. A clean or
// planning verdict has none — the planner's route is not an unshaped hold
// (gt-f8ppx).
func TestVerdictUnshapedReason(t *testing.T) {
	t.Parallel()
	if got := (LintVerdict{Route: RouteDispatch}).UnshapedReason(); got != "" {
		t.Errorf("clean verdict reason = %q, want empty", got)
	}
	if got := (LintVerdict{Route: RoutePlanning, Field: "size", Reason: "size says: needs planning"}).UnshapedReason(); got != "" {
		t.Errorf("planning verdict reason = %q, want empty", got)
	}

	s := goodSpec()
	s.Description = "## Goal\nA thing."
	s.Acceptance = ""
	if got := Lint(s, defaultTemplate()).UnshapedReason(); got != "unshaped: ## Constraints, ## Out of scope, ## Gate, ## Size, acceptance" {
		t.Errorf("refusal reason = %q", got)
	}

	oneField := goodSpec()
	oneField.Description = strings.Replace(oneField.Description, "## Gate\nmake gate", "", 1)
	if got := Lint(oneField, defaultTemplate()).UnshapedReason(); got != "unshaped: ## Gate" {
		t.Errorf("one-field reason = %q", got)
	}
}

func TestLintAcceptanceFallsBackToDescriptionSection(t *testing.T) {
	t.Parallel()
	s := goodSpec()
	s.Acceptance = ""
	s.Description += "\n\n## Acceptance criteria\n- [ ] a\n- [ ] b\n"
	if v := Lint(s, defaultTemplate()); !v.Clean() {
		t.Fatalf("acceptance section not read: %s", v.Line(s.ID))
	}
}

// A bead carrying both an acceptance field and a description acceptance
// section lints clean when the two list the same criteria (gt-hgt9j.2).
func TestAcceptanceAgreeIdenticalPasses(t *testing.T) {
	t.Parallel()
	s := goodSpec()
	s.Description += "\n\n## Acceptance\n- [ ] one\n- [ ] two\n- [ ] three"
	if v := Lint(s, defaultTemplate()); !v.Clean() {
		t.Fatalf("agreeing section and field refused: %s", v.Line(s.ID))
	}
}

// The box state is not part of a criterion: a section whose item is checked
// agrees with a field whose same item is not (gt-hgt9j.2).
func TestAcceptanceAgreeIgnoresBoxState(t *testing.T) {
	t.Parallel()
	s := goodSpec()
	s.Description += "\n\n## Acceptance\n- [x] one\n- [X] two\n- [x] three"
	if v := Lint(s, defaultTemplate()); !v.Clean() {
		t.Fatalf("box state alone refused: %s", v.Line(s.ID))
	}
}

// One reworded criterion is a refusal that names acceptance and the item, so
// the filer can fix the side the polecat is not held to (gt-hgt9j.2).
func TestAcceptanceAgreeRefusesDifferentText(t *testing.T) {
	t.Parallel()
	s := goodSpec()
	s.Description += "\n\n## Acceptance\n- [ ] one\n- [ ] two reworded\n- [ ] three"
	v := Lint(s, defaultTemplate())
	if v.Route != RouteRefuse || v.Field != "acceptance" {
		t.Fatalf("Lint = %+v, want a refusal on acceptance", v)
	}
	if !strings.Contains(v.Reason, "two reworded") {
		t.Errorf("reason %q does not name the differing item", v.Reason)
	}
}

// A field with one item more than the section is a refusal naming the extra
// item, not a silent count mismatch (gt-hgt9j.2).
func TestAcceptanceAgreeRefusesDifferentCount(t *testing.T) {
	t.Parallel()
	s := goodSpec()
	s.Acceptance = "- [ ] one\n- [ ] two\n- [ ] three\n- [ ] four"
	s.Description += "\n\n## Acceptance\n- [ ] one\n- [ ] two\n- [ ] three"
	v := Lint(s, defaultTemplate())
	if v.Route != RouteRefuse || v.Field != "acceptance" {
		t.Fatalf("Lint = %+v, want a refusal on acceptance", v)
	}
	if !strings.Contains(v.Reason, "four") {
		t.Errorf("reason %q does not name the extra item", v.Reason)
	}
}

// One side alone is the bead's whole acceptance list, not a second copy: the
// check needs both to have anything to compare (gt-hgt9j.2).
func TestAcceptanceAgreeNeedsBoth(t *testing.T) {
	t.Parallel()
	fieldOnly := goodSpec()
	if v := Lint(fieldOnly, defaultTemplate()); !v.Clean() {
		t.Errorf("field-only bead refused: %s", v.Line(fieldOnly.ID))
	}
	sectionOnly := goodSpec()
	sectionOnly.Acceptance = ""
	sectionOnly.Description += "\n\n## Acceptance\n- [ ] one\n- [ ] two\n- [ ] three"
	if v := Lint(sectionOnly, defaultTemplate()); !v.Clean() {
		t.Errorf("section-only bead refused: %s", v.Line(sectionOnly.ID))
	}
}

// The list marker is not part of a criterion: the same text written with a
// bullet, an asterisk, a number or a checkbox agrees with any other spelling
// (gt-hgt9j.2).
func TestAcceptanceAgreeIgnoresBulletStyle(t *testing.T) {
	t.Parallel()
	spellings := []struct {
		name string
		text string
	}{
		{"checkbox", "- [ ] one\n- [ ] two\n- [ ] three"},
		{"bullet", "- one\n- two\n- three"},
		{"asterisk", "* one\n* two\n* three"},
		{"number", "1. one\n2. two\n3. three"},
		{"mixed", "- one\n* two\n1. three"},
	}
	// Both sides vary: a marker stripped from the section alone would pass
	// while the same spelling in the field still disagreed.
	for _, section := range spellings {
		for _, field := range spellings {
			s := goodSpec()
			s.Acceptance = field.text
			s.Description += "\n\n## Acceptance\n" + section.text
			if v := Lint(s, defaultTemplate()); !v.Clean() {
				t.Errorf("%s section against %s field refused: %s", section.name, field.name, v.Line(s.ID))
			}
		}
	}
}

func TestCountAcceptance(t *testing.T) {
	t.Parallel()
	cases := map[string]int{
		"":                            0,
		"   ":                         0,
		"a single sentence":           1,
		"- [ ] a\n- [x] b\n* c\n1. d": 4,
		"- a\n  continuation\n- b":    2,
	}
	for in, want := range cases {
		if got := CountAcceptance(in); got != want {
			t.Errorf("CountAcceptance(%q) = %d, want %d", in, got, want)
		}
	}
}

// A "## " line inside a fenced code block is an example, not a heading: the
// section it would open is not a section, and the fence stays in the body of
// the section that holds it (gt-2czgm).
func TestSectionsIgnoresHeadingsInsideACodeFence(t *testing.T) {
	t.Parallel()
	markdown := "## Goal\nthe real goal\n\n```markdown\n## Not A Section\n```\n\n## Size\none worker\n"
	sections := Sections(markdown)
	if _, ok := sections["not a section"]; ok {
		t.Fatalf("a fenced heading opened a section: %v", sections)
	}
	if got := sections["goal"]; !strings.Contains(got, "the real goal") || !strings.Contains(got, "## Not A Section") {
		t.Errorf("goal section = %q; want the prose and the fenced example", got)
	}
	if got := sections["size"]; got != "one worker" {
		t.Errorf("size section = %q, want %q", got, "one worker")
	}
}

// A "## " line indented four spaces or by a tab is an indented code example,
// not a heading: it stays in the enclosing section, so the section's text is
// not cut short (gt-xmkll3).
func TestSectionsIndentedHeadingLine(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		heading string
		opens   bool
	}{
		{"no indent opens a section", "## Example", true},
		{"three spaces open a section", "   ## Example", true},
		{"four spaces are body text", "    ## Example", false},
		{"a tab is body text", "\t## Example", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			markdown := "## Constraints\nkeep this\n" + tc.heading + "\ntext after\n## Size\none worker\n"
			sections := Sections(markdown)
			_, opened := sections["example"]
			if opened != tc.opens {
				t.Fatalf("%q opened a section = %v, want %v: %v", tc.heading, opened, tc.opens, sections)
			}
			if tc.opens {
				if got := sections["example"]; got != "text after" {
					t.Errorf("example section = %q, want %q", got, "text after")
				}
				return
			}
			want := "keep this\n" + tc.heading + "\ntext after"
			if got := sections["constraints"]; got != want {
				t.Errorf("constraints section = %q, want %q", got, want)
			}
		})
	}
}

// Fenced example bullets and nested bullets are not acceptance criteria: only
// top-level list items count, or a fenced example inflates the item count
// toward the planner route (gt-2czgm).
func TestCountAcceptanceIgnoresFencedAndNestedItems(t *testing.T) {
	t.Parallel()
	cases := map[string]int{
		"- [ ] real\n```\n- [ ] example\n- [ ] example\n```\n": 1,
		"- [ ] top\n  - [ ] nested\n\t- [ ] nested too\n":      1,
		"~~~\n- [ ] tilde fenced\n~~~\n1. real":                1,
		"```go\n- [ ] a\n":                                     1, // fenced to end of text
	}
	for in, want := range cases {
		if got := CountAcceptance(in); got != want {
			t.Errorf("CountAcceptance(%q) = %d, want %d", in, got, want)
		}
	}
}

// When both "## Acceptance" and "## Acceptance notes" exist, the exact heading
// wins — the choice must not depend on map iteration order (gt-2czgm).
func TestAcceptanceTextPrefersTheExactSection(t *testing.T) {
	t.Parallel()
	sections := map[string]string{
		"acceptance":       "- [ ] the criterion",
		"acceptance notes": "- [ ] not the criterion",
	}
	for i := 0; i < 20; i++ {
		if got := acceptanceText(Spec{}, sections); got != "- [ ] the criterion" {
			t.Fatalf("acceptanceText chose %q; the exact section must win regardless of iteration order", got)
		}
	}
	// A prefix match with no exact heading is still read.
	if got := acceptanceText(Spec{}, map[string]string{"acceptance criteria": "- [ ] a"}); got != "- [ ] a" {
		t.Errorf("acceptanceText with only a prefix match = %q", got)
	}
}

// hasAcceptanceSection reads an acceptance heading the way beads.AcceptanceSectionKey
// does, so the skeleton does not add a second one. "accepted" is not an
// acceptance heading: the prefix is the whole word (gt-a4ay1).
func TestTemplateAcceptanceSectionFollowsTheSharedRule(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		sections []string
		want     bool
	}{
		{"exact heading", []string{"Goal", "Acceptance"}, true},
		{"prefix heading", []string{"Goal", "Acceptance criteria"}, true},
		{"mixed case and padding", []string{"  ACCEPTANCE notes "}, true},
		{"whole word only", []string{"Goal", "Accepted"}, false},
		{"no acceptance heading", []string{"Goal", "Constraints"}, false},
		{"empty template", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := (Template{Sections: c.sections}).hasAcceptanceSection(); got != c.want {
				t.Errorf("hasAcceptanceSection(%q) = %v, want %v", c.sections, got, c.want)
			}
		})
	}
}

// The real template's headings must parse to the built-in list, so a town with
// the template file lints the same shape as one without it.
func TestParseTemplateSectionsMatchesTemplateShape(t *testing.T) {
	t.Parallel()
	template := "# Spec template\n\n```bash\nbd create --description=\"## Goal\n<x>\n\n## Constraints\n<y>\n\n## Out of scope\n<z>\n\n## Gate\n<g>\n\n## Size\none worker, one MR\"\n```\n"
	got := ParseTemplateSections(template)
	if strings.Join(got, "|") != strings.Join(DefaultSections, "|") {
		t.Fatalf("sections = %v, want %v", got, DefaultSections)
	}
	// A heading that opens the quoted description string still counts.
	quoted := "bd create --description=\"## Goal\nx\n## Extra\ny\""
	if got := ParseTemplateSections(quoted); strings.Join(got, "|") != "Goal|Extra" {
		t.Fatalf("quoted heading sections = %v", got)
	}
}

func TestLoadTemplateFileWinsAndFallsBack(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "spec-template.md")
	if err := os.WriteFile(path, []byte("## Goal\n## Rollback\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tmpl := LoadTemplate(path)
	if tmpl.Source != path || strings.Join(tmpl.Sections, "|") != "Goal|Rollback" {
		t.Fatalf("LoadTemplate(file) = %+v", tmpl)
	}
	s := goodSpec()
	if v := Lint(s, tmpl); v.Field != "## Rollback" {
		t.Fatalf("template section not enforced: %+v", v)
	}
	fallback := LoadTemplate(filepath.Join(dir, "missing.md"))
	if fallback.Source != "built-in" || strings.Join(fallback.Sections, "|") != strings.Join(DefaultSections, "|") {
		t.Fatalf("fallback = %+v", fallback)
	}
}

// The refusal skeleton lists the sections the lint will require, each with a
// hint, and ends with the re-lint command: the file's sections when a template
// file is present, the built-in list when it is absent (gt-ngtev).
func TestTemplateSkeleton(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "spec-template.md")
	if err := os.WriteFile(path, []byte("## Goal\n## Rollback\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fix := "Fix the description (bd update gt-x --description=...) and run gt spec lint gt-x again.\n"

	t.Run("built-in sections", func(t *testing.T) {
		t.Parallel()
		got := LoadTemplate(filepath.Join(dir, "missing.md")).Skeleton("gt-x")
		for _, name := range DefaultSections {
			if !strings.Contains(got, "## "+name+"\n") {
				t.Errorf("skeleton is missing section %q:\n%s", name, got)
			}
		}
		if !strings.Contains(got, "## Acceptance\n"+acceptanceHint+"\n") {
			t.Errorf("skeleton is missing the acceptance line:\n%s", got)
		}
		if !strings.HasSuffix(got, fix) {
			t.Errorf("skeleton does not end with the re-lint command:\n%s", got)
		}
		if !strings.Contains(got, "one worker, one landing") {
			t.Errorf("skeleton size hint does not state the rule:\n%s", got)
		}
	})

	t.Run("gate hint names what the landing gate runs", func(t *testing.T) {
		t.Parallel()
		got := LoadTemplate(filepath.Join(dir, "missing.md")).Skeleton("gt-x")
		want := "## Gate\nwhat the landing gate runs for this bead, plus any extra test only this diff needs\n"
		if !strings.Contains(got, want) {
			t.Errorf("skeleton gate hint is not the landing-gate wording:\n%s", got)
		}
		if strings.Contains(got, "the command that must pass") {
			t.Errorf("skeleton still carries the old gate hint:\n%s", got)
		}
	})

	t.Run("template file's own sections", func(t *testing.T) {
		t.Parallel()
		got := LoadTemplate(path).Skeleton("gt-x")
		if !strings.Contains(got, "## Rollback\n") {
			t.Errorf("skeleton is missing the template's own section:\n%s", got)
		}
		if strings.Contains(got, "## Constraints\n") {
			t.Errorf("skeleton lists a section the template dropped:\n%s", got)
		}
	})

	t.Run("no duplicated acceptance", func(t *testing.T) {
		t.Parallel()
		got := Template{Sections: []string{"Goal", "Acceptance criteria"}, Source: "built-in"}.Skeleton("gt-x")
		if n := strings.Count(got, "## Acceptance"); n != 1 {
			t.Errorf("skeleton acceptance headings = %d, want 1:\n%s", n, got)
		}
		if !strings.Contains(got, "## Acceptance criteria\n"+acceptanceHint+"\n") {
			t.Errorf("the template's acceptance section lacks the count hint:\n%s", got)
		}
	})

	t.Run("unknown template section", func(t *testing.T) {
		t.Parallel()
		got := Template{Sections: []string{"Rollback"}, Source: "built-in"}.Skeleton("gt-x")
		if !strings.Contains(got, "## Rollback\n"+genericSectionHint+"\n") {
			t.Errorf("unknown section lacks the generic hint:\n%s", got)
		}
	})
}

// otherRigSpec is goodSpec as a bead of the gastown rig in a town whose rigs
// are rigs, with its Constraints body replaced by constraints (gt-qotsst).
func otherRigSpec(constraints string, rigs ...string) Spec {
	s := goodSpec()
	s.Rig = "gastown"
	s.TownRigs = rigs
	s.Description = strings.Replace(s.Description, "Go only.", constraints, 1)
	return s
}

// refusalNaming returns the refusal whose reason holds every one of wants.
func refusalNaming(v LintVerdict, wants ...string) (Refusal, bool) {
	for _, r := range v.Refusals {
		if containsAll(r.Reason, wants) {
			return r, true
		}
	}
	return Refusal{}, false
}

func containsAll(s string, wants []string) bool {
	for _, w := range wants {
		if !strings.Contains(s, w) {
			return false
		}
	}
	return true
}

// TestOtherRigRefusesPathInAnotherRig pins the refusal: a Constraints path
// into another rig's directory, in any of the four forms, refuses the bead
// and the refusal names the rig and the path.
func TestOtherRigRefusesPathInAnotherRig(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, path string }{
		{"town checkout", "~/gt/om/internal/cli/cli.go"},
		{"sandbox checkout", "/sandbox/gt/om/"},
		{"macOS checkout", "/Users/user/gt/om/internal/cli/cli.go"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := otherRigSpec("Change "+tc.path+" to read the flag.", "gastown", "om", "beads")
			v := Lint(s, defaultTemplate())
			if v.Route != RouteRefuse {
				t.Fatalf("Route = %s, want refuse: %s", v.Route, v.Line("gt-good"))
			}
			if _, ok := refusalNaming(v, "om", tc.path, "split the work into one bead per rig", "repo, commit, file and line"); !ok {
				t.Errorf("no refusal names rig om and path %s: %+v", tc.path, v.Refusals)
			}
		})
	}
}

// TestOtherRigPassesOwnRig pins that a path into the bead's own rig is not a
// refusal, in the same forms the other-rig refusal reads.
func TestOtherRigPassesOwnRig(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"~/gt/gastown/internal/cli/cli.go", "/sandbox/gt/gastown/", "/Users/user/gt/gastown/internal/cli/cli.go"} {
		s := otherRigSpec("Change "+path+" to read the flag.", "gastown", "om", "beads")
		if v := Lint(s, defaultTemplate()); !v.Clean() {
			t.Errorf("own-rig path %s refused: %s", path, v.Line("gt-good"))
		}
	}
}

// TestOtherRigRefusesInGateAndAcceptance pins that the Gate and the acceptance
// list are read as well as the Goal and Constraints.
func TestOtherRigRefusesInGateAndAcceptance(t *testing.T) {
	t.Parallel()
	s := otherRigSpec("Go only.", "gastown", "om")
	s.Description = strings.Replace(s.Description, "make gate", "run ~/gt/om/scripts/gate.sh", 1)
	s.Acceptance = "- [ ] the fix passes ~/gt/om/internal/x_test.go"
	v := Lint(s, defaultTemplate())
	for _, field := range []string{"## Gate", "acceptance"} {
		if !refusalIn(v, field, "in the om rig") {
			t.Errorf("%s path not refused: %+v", field, v.Refusals)
		}
	}
}

// refusalIn reports whether v refuses field with a reason holding want.
func refusalIn(v LintVerdict, field, want string) bool {
	for _, r := range v.Refusals {
		if r.Field == field && strings.Contains(r.Reason, want) {
			return true
		}
	}
	return false
}

// TestOtherRigIgnoresOutOfScope pins that Out of scope may name another rig's
// path: a bead says what it leaves to another rig there.
func TestOtherRigIgnoresOutOfScope(t *testing.T) {
	t.Parallel()
	s := otherRigSpec("Go only.", "gastown", "om")
	s.Description = strings.Replace(s.Description, "Nothing else.", "The om fix in ~/gt/om/internal/cli/cli.go is left to a bead for om.", 1)
	if v := LintShape(s, defaultTemplate()); !v.Clean() {
		t.Fatalf("out-of-scope path refused: %s", v.Line("gt-good"))
	}
}

// TestOtherRigMatchesWholeRigName pins that a rig name inside a longer word,
// or the word "command", names no rig: "omega" and "xom" are not "om".
func TestOtherRigMatchesWholeRigName(t *testing.T) {
	t.Parallel()
	s := otherRigSpec("Read the command output in /sandbox/gt/omega/ and ~/gt/omnibus/notes.md, not /sandbox/gt/xom/.", "gastown", "om")
	if v := LintShape(s, defaultTemplate()); !v.Clean() {
		t.Fatalf("longer names refused as om: %s", v.Line("gt-good"))
	}
}

// TestOtherRigEmptyListStillRefusesPath pins that a rig-name list the caller did
// not read (an absent registry) still refuses a path into another rig: the
// refusal compares the path's rig segment with the bead's own rig, not with the
// list. A path into the bead's own rig still passes.
func TestOtherRigEmptyListStillRefusesPath(t *testing.T) {
	t.Parallel()
	for name, rigs := range map[string][]string{"nil": nil, "empty": {}, "blank": {" ", ""}} {
		s := otherRigSpec("Change ~/gt/om/internal/cli/cli.go to read the flag.", rigs...)
		v := Lint(s, defaultTemplate())
		if v.Route != RouteRefuse {
			t.Errorf("%s rig list passed a path into om: %s", name, v.Line("gt-good"))
		}
		if _, ok := refusalNaming(v, "om", "~/gt/om/internal/cli/cli.go"); !ok {
			t.Errorf("%s rig list: no refusal names om and the path: %+v", name, v.Refusals)
		}
		own := otherRigSpec("Change ~/gt/gastown/internal/cli/cli.go to read the flag.", rigs...)
		if v := Lint(own, defaultTemplate()); !v.Clean() {
			t.Errorf("%s rig list refused a path into the bead's own rig: %s", name, v.Line("gt-good"))
		}
	}
}

// TestOtherRigNotCheckedWithoutTheBeadsRig pins that a Spec which names no rig
// of its own earns no other-rig refusal, with or without the town's list: the
// LintShape callers outside the dispatcher (the findings filer, the tier sweep,
// the dashboard badge) build such a Spec, and a path into any rig, the bead's
// own included, must not turn their beads unshaped.
func TestOtherRigNotCheckedWithoutTheBeadsRig(t *testing.T) {
	t.Parallel()
	for name, rigs := range map[string][]string{"no list": nil, "with the list": {"gastown", "om"}} {
		for _, path := range []string{"~/gt/gastown/internal/cli/cli.go", "~/gt/om/internal/cli/cli.go"} {
			s := otherRigSpec("Change "+path+" to read the flag.", rigs...)
			s.Rig = ""
			if v := LintShape(s, defaultTemplate()); !v.Clean() {
				t.Errorf("%s, no rig of its own, path %s: refused: %s", name, path, v.Line("gt-good"))
			}
		}
	}
}

// TestOtherRigListNarrowsTheSegments pins that with the town's list a segment
// that is not a rig passes, so a path under the town root's own directories is
// not named a rig; with no list every other segment is refused.
func TestOtherRigListNarrowsTheSegments(t *testing.T) {
	t.Parallel()
	const path = "/sandbox/gt/docs/AGENT-ERGONOMICS.md"
	if v := LintShape(otherRigSpec("Read "+path+" first.", "gastown", "om"), defaultTemplate()); !v.Clean() {
		t.Errorf("a town directory that is no rig refused with the list: %s", v.Line("gt-good"))
	}
	if v := LintShape(otherRigSpec("Read "+path+" first."), defaultTemplate()); v.Route != RouteRefuse {
		t.Errorf("a town directory passed with no list: %s", v.Line("gt-good"))
	}
}

// gateCoversSpec is goodSpec whose Constraints and Gate bodies name the files
// and commands a gate-coverage test drives. Target holds every path the
// Constraints names, so the bead lints through the dispatcher's Lint rather
// than LintShape.
func gateCoversSpec(constraints, gate string, files ...string) Spec {
	s := goodSpec()
	s.Description = strings.Replace(s.Description, "Go only.", constraints, 1)
	s.Description = strings.Replace(s.Description, "make gate", gate, 1)
	target := &TargetTree{Branch: "main", Files: map[string]struct{}{}}
	for _, f := range files {
		target.Files[f] = struct{}{}
	}
	s.Target = target
	return s
}

// TestSpecLintGateCovers pins the gate-coverage warning: a Gate that runs no
// test for a package the Constraints edit earns one advisory line naming the
// package, and the bead still dispatches. A Gate that runs the package, one
// with no go test line, and a bead whose Constraints name no editable Go path
// get no warning (gt-ll05i5).
func TestSpecLintGateCovers(t *testing.T) {
	t.Parallel()
	const twoPackages = "Edit internal/daemon/a.go and internal/bdgateway/b.go."
	twoFiles := []string{"internal/daemon/a.go", "internal/bdgateway/b.go"}
	tests := []struct {
		name        string
		constraints string
		gate        string
		files       []string
		wantDirs    []string // package directories the one warning must name
	}{
		{
			name:        "uncovered package warns",
			constraints: twoPackages,
			gate:        "go test ./internal/daemon -run 'TestDaemon' -count=1",
			files:       twoFiles,
			wantDirs:    []string{"internal/bdgateway"},
		},
		{
			name:        "both packages run",
			constraints: twoPackages,
			gate:        "go test ./internal/daemon ./internal/bdgateway -run 'TestDaemon'",
			files:       twoFiles,
		},
		{
			name:        "no go test gate line",
			constraints: twoPackages,
			gate:        "make gate",
			files:       twoFiles,
		},
		{
			name:        "parent directory covers its subpackages",
			constraints: twoPackages,
			gate:        "go test ./internal/...",
			files:       twoFiles,
		},
		{
			name:        "all packages cover everything",
			constraints: twoPackages,
			gate:        "go test ./...",
			files:       twoFiles,
		},
		{
			name:        "non-Go and reference-only paths are not edited",
			constraints: "Edit docs/guide.md; see internal/daemon/a.go.",
			gate:        "go test ./internal/bdgateway -run 'TestGateway'",
			files:       []string{"docs/guide.md", "internal/daemon/a.go"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := gateCoversSpec(tc.constraints, tc.gate, tc.files...)
			v := Lint(s, defaultTemplate())
			if !v.Clean() {
				t.Fatalf("verdict %q, want a clean dispatch: the warning must never refuse", v.Line(s.ID))
			}
			if len(tc.wantDirs) == 0 {
				for _, w := range v.Warnings {
					if strings.Contains(w, "the Gate runs no go test") {
						t.Fatalf("warnings = %q, want no gate-coverage warning", v.Warnings)
					}
				}
				return
			}
			if len(v.Warnings) != 1 {
				t.Fatalf("warnings = %q, want one gate-coverage warning", v.Warnings)
			}
			for _, dir := range tc.wantDirs {
				if !strings.Contains(v.Warnings[0], dir) {
					t.Errorf("warning %q does not name %s", v.Warnings[0], dir)
				}
			}
			if !strings.Contains(v.Warnings[0], "-run") {
				t.Errorf("warning %q does not say to add a -run line", v.Warnings[0])
			}
		})
	}
}
