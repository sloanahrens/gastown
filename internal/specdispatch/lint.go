// Package specdispatch is the decision core of the spec dispatcher:
// the dispatch-time spec lint, the seat budget, candidate ordering, and the Dolt-contention retry. It holds no I/O — the
// `gt spec` commands (internal/cmd/spec.go) read beads, sessions and settings
// and hand them here, so every decision is testable with plain values.
//
// A work bead is a bead carrying the D10 shape: an acceptance list plus the
// sections Template names — Goal, Constraints, Out of scope, Gate and Size by
// default. That list is the template file's when the file exists and has
// "## " headings, and DefaultSections otherwise; Template.Source names which
// one was read.
//
// Shape is a property of every work bead: the lint checks the
// required sections, the acceptance list and the Size on a task, bug or feature alike.
// It does not read the bead's type or labels to decide whether to check —
// epics, agent beads and the town's runtime families are refused as "not a
// work bead", and nothing else is.
//
// A lint returns one of three routes: dispatch, planning (well-formed, but for
// the planner to decompose before a worker takes it), or refuse (a missing
// section is never guessed at). The dispatcher holds a refused bead and, under
// every gate that holds one, a planning bead too — a planning bead is labeled
// needs-planning and commented as the planner's, never slung.
package specdispatch

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/revertwaiver"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// Labels and types the lint and the dispatcher key on.
const (
	// SpecLabel is retired: the shape lint checks every work bead,
	// so no bead needs it, and a filer who adds it by habit gets the same
	// verdict.
	SpecLabel = "spec"
	// SpecType is retired with SpecLabel: a work bead of any type
	// is linted. Kept so callers that name it still compile.
	SpecType = "feature"
	// NeedsPlanningLabel routes a spec to the planner instead of a polecat.
	NeedsPlanningLabel = "needs-planning"
	// DispatchFailedLabel marks a spec whose sling failed for a reason other
	// than capacity. The dispatcher skips it until the label is removed. The
	// name is constants.LabelSpecDispatchFailed's: internal/townhealth counts
	// the beads wearing it and must not import this package to spell it.
	DispatchFailedLabel = constants.LabelSpecDispatchFailed
	// ShapeWaivedLabel waives a bead's shape lint: the dispatcher slings a
	// bead wearing it even when the lint refuses it, so an operator can take
	// one bead off the unshaped hold by hand instead of reshaping it.
	ShapeWaivedLabel = "spec-shape-waived"

	// MinAcceptance and MaxAcceptance bound the acceptance list. Fewer than
	// one is a refusal; more than MaxAcceptance is a spec one worker cannot
	// take in one MR, so it goes to the planner. The template prefers 3-6.
	MinAcceptance       = 1
	PreferredAcceptance = 3
	MaxAcceptance       = 6
)

// NonWorkBeadTypes are the bead kinds the lint never reads a shape from: an
// epic is a container of work rather than a unit of it, and the town's runtime
// families (wisp, message, agent, convoy, ...) record state, not work. The
// runtime half is constants.NonDispatchableBeadTypes, the same list every
// other consumer that asks "can a polecat take this?" filters on.
func NonWorkBeadTypes() []string {
	return append([]string{constants.EpicBeadType}, constants.NonDispatchableBeadTypes...)
}

// NotWorkBead names why a bead is not a work bead the lint may check. The
// verdict is beads.NonDispatchableReason's, so the spec dispatcher and the
// ready board share one answer. Empty means the bead is a work bead.
func NotWorkBead(s Spec) string {
	return beads.NonDispatchableReason(&beads.Issue{
		Type:      s.Type,
		Title:     s.Title,
		Labels:    s.Labels,
		Ephemeral: s.Ephemeral,
	})
}

// DefaultSections are the template's required sections, used when the
// template file cannot be read. They match the file as of 2026-09-29; the file
// wins whenever it is present.
var DefaultSections = []string{"Goal", "Constraints", "Out of scope", "Gate", "Size"}

// Template is the shape a spec is linted against.
type Template struct {
	// Sections are the required "## " headings, in template order.
	Sections []string
	// Source names where Sections came from: the file path, or "built-in".
	Source string
}

// DefaultTemplatePath is the operator's template,
// ~/.claude/docs/agents/spec-template.md. The "daemon" section of
// settings/config.json (patrols.spec_dispatch.template) overrides it.
func DefaultTemplatePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "docs", "agents", "spec-template.md")
}

// ResolveTemplatePath is the one resolver for the spec template path: the
// configured path when the operator set one, else DefaultTemplatePath. The
// dispatcher and the tier sweep both load their template through it, so they
// lint against one shape.
func ResolveTemplatePath(configured string) string {
	if configured != "" {
		return configured
	}
	return DefaultTemplatePath()
}

// LoadTemplate reads the required sections from the template file. A missing
// or unreadable file, or one with no "## " headings, falls back to
// DefaultSections; Source says which one was used so a report can name it.
func LoadTemplate(path string) Template {
	if path != "" {
		if data, err := os.ReadFile(path); err == nil { //nolint:gosec // G304: operator-configured template path
			if sections := ParseTemplateSections(string(data)); len(sections) > 0 {
				return Template{Sections: sections, Source: path}
			}
		}
	}
	return Template{Sections: append([]string(nil), DefaultSections...), Source: "built-in"}
}

// ParseTemplateSections returns the distinct "## " headings in the template
// text, in order. The template shows the description inside a fenced example,
// so headings are read wherever they appear, fence or not.
func ParseTemplateSections(text string) []string {
	var out []string
	seen := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		// The description is quoted inside a shell string in the template, so
		// the first heading follows the opening quote: --description="## Goal.
		if i := strings.Index(line, `"## `); i >= 0 {
			line = line[i+1:]
		}
		line = strings.TrimLeft(line, `"'`)
		if !strings.HasPrefix(line, "## ") {
			continue
		}
		name := strings.TrimSpace(strings.TrimPrefix(line, "## "))
		key := strings.ToLower(name)
		if name == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, name)
	}
	return out
}

// acceptanceHint is the skeleton's acceptance line: the item count the lint
// enforces, so the printed bound cannot drift from MinAcceptance/MaxAcceptance.
var acceptanceHint = fmt.Sprintf(`%d-%d "- [ ] ..." items`, MinAcceptance, MaxAcceptance)

// sectionHints are the one-phrase hints the skeleton prints under a required
// section. A section a template adds on its own gets the generic hint.
var sectionHints = map[string]string{
	"goal":         "what the bead must achieve",
	"constraints":  "files, limits and rules the work must respect",
	"out of scope": "what this bead does not do",
	"gate":         "what the landing gate runs for this bead, plus any extra test only this diff needs",
	"size":         "one worker, one landing",
}

// genericSectionHint is the hint for a template section the skeleton has no
// phrase for.
const genericSectionHint = "one or two sentences"

// Skeleton renders the description shape a refused bead is missing: every
// required section with a one-phrase hint, the acceptance line and the re-lint
// command that takes the bead back to the lint.
func (t Template) Skeleton(beadID string) string {
	var b strings.Builder
	for _, name := range t.Sections {
		fmt.Fprintf(&b, "## %s\n%s\n", name, sectionHint(name))
	}
	if !t.hasAcceptanceSection() {
		fmt.Fprintf(&b, "## Acceptance\n%s\n", acceptanceHint)
	}
	fmt.Fprintf(&b, "Fix the description (bd update %s --description=...) and run gt spec lint %s again.\n", beadID, beadID)
	return b.String()
}

// hasAcceptanceSection reports whether the template already requires an
// acceptance section, under any name AcceptanceSectionKey reads.
func (t Template) hasAcceptanceSection() bool {
	return beads.AcceptanceSectionKey(t.Sections) != ""
}

func sectionHint(name string) string {
	key := strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(key, "acceptance") {
		return acceptanceHint
	}
	if hint, ok := sectionHints[key]; ok {
		return hint
	}
	return genericSectionHint
}

// Spec is the slice of a bead the lint reads.
type Spec struct {
	ID          string
	Title       string
	Type        string
	Status      string
	Assignee    string
	Priority    int
	CreatedAt   string
	CreatedBy   string
	Labels      []string
	Description string
	Design      string
	Notes       string
	Acceptance  string
	// CloseReason is the reason the bead was closed, as bd returned it. A
	// caller filling creator cites reads it to tell a retired creator (one
	// split, superseded or folded into another bead) from one whose work
	// landed. Empty is a read that carried no reason.
	CloseReason string
	// Metadata is the bead's metadata JSON as bd returned it, filled by the
	// caller from a full read (a show). The dispatcher reads the consecutive
	// assignee-lock-timeout count from it (LockTimeoutAttempts); a
	// read that does not carry metadata leaves it empty.
	Metadata []byte
	// CommentCount is the comment_count of the row the spec was read from: the
	// ready board carries it, so a tick can tell a bead's comments have not
	// changed without reading them.
	CommentCount int
	// SubmittedForLanding marks a bead whose notes carry a live landing
	// request: a READY TO LAND block that no LANDING RECORD and no MERGE
	// REJECTION follows. gt done writes that block with the gt:ready-to-land
	// label, and a label is the half of an answer known to go missing,
	// so a bead mid-submission reaches the dispatcher marked here
	// while it wears no label. The caller fills it from the notes;
	// nothing in this package parses the block.
	SubmittedForLanding bool
	// KeptBranchAdded is how many lines the rework's kept branch adds over its
	// base, as the newest MERGE REJECTION block records; 0 is unknown (no
	// block, no branch named, or no count). Nothing in this package parses it.
	KeptBranchAdded int
	// Ephemeral marks a wisp: an ephemeral bead (a molecule, a merge
	// request) that bd keeps out of the issues table. No wisp is work.
	Ephemeral bool
	// Children are the bead's direct children, filled by the caller from bd's
	// parent-child edges. The container rule reads them through OpenChildHold;
	// nothing in this package queries.
	Children []Child
	// Target is the target branch's file inventory, filled by the caller like
	// Children: the lint checks the repo files the Constraints names against
	// it. Nil is an inventory the caller did not read, and a bead
	// naming a file is refused for it: a check that could not run must not
	// pass as one that did.
	Target *TargetTree
	// BlockerCreates are the repo paths the bead's open transitive blockers
	// declare they will create, filled by the caller like Children from those
	// beads' Files "create:" paths. A Files "modify:" or "read:"
	// path absent from the target branch passes when it is in this set: a chain
	// of beads where the second edits what the first adds is normal. Nil is a
	// set the caller did not fill, and no path passes on it. Only a bead with a
	// Files section reads the set; the cue grammar is unchanged.
	BlockerCreates []string
	// RiskPaths are the paths the bead's text names that match the risk list
	// (internal/land/riskpaths.txt) at the target branch, filled by the caller
	// with internal/land's matcher like Target: the loader and the matcher live
	// in land, which imports this package. The lint warns when three or more
	// are named and never refuses on them (docs/design/rework-program.md,
	// lever 2). Nil is a bead whose text named no risk path.
	RiskPaths []string
	// RiskPathsErr is why the risk list could not be read, filled by the
	// caller. The lint warns that the check did not run rather than reading an
	// unread list as one the bead named nothing from.
	RiskPathsErr string
	// Rig is the bead's own rig, filled by the caller from its ID prefix. The
	// other-rig check reads every rig in TownRigs except this one. Empty is a
	// bead with no rig, so every known rig counts as another.
	Rig string
	// TownRigs is the town's rig names, filled by the caller from the rig
	// registry. Nil or empty is a list the caller did not read: a path into a
	// rig-shaped directory other than the bead's own is still refused, and
	// Advice says the prose check did not run when the bead names another rig's
	// read.
	TownRigs []string
	// CreatorCites are the creator beads the Goal and Constraints cite, each
	// with the state the caller read for it. Nil is a spec whose
	// states the caller did not record, judged as before.
	CreatorCites []CreatorCite
}

// LintOptions are the dispatcher settings a lint reads besides the bead and the
// template. The zero value has every setting at its off value, so Lint answers
// exactly what it answered before a setting existed.
type LintOptions struct {
	// LintOverMinutes refuses a work bead whose own sp-minutes label is at or
	// over this many minutes
	// (patrols.spec_dispatch.story_points.lint_over_minutes). Zero or below is
	// off, the default: the lint then reads no story-point label at all.
	LintOverMinutes float64
	// BudgetMaxLines refuses a work bead whose Size section declares a change
	// budget over this many added lines. Zero or below is off, the default: no
	// declared budget is then over it, though BudgetRequired still asks for one.
	BudgetMaxLines int
	// BudgetRequired refuses a work bead whose Size section states no change
	// budget line at all. Off (false) is the default: a bead that declares no
	// budget is not judged on one.
	BudgetRequired bool
	// RequireEstimate refuses a work bead that carries no sp-minutes label, or
	// one whose sp-minutes labels do not read, so a bead filed before any
	// estimate ran its gate is refused rather than passing in silence.
	// Off (false) is the default: a library caller that
	// is not the filer's lint reads no estimate requirement. A bead whose
	// sp-rung is none carries the estimate's own answer that no estimate could
	// be made, so it passes.
	RequireEstimate bool
	// FollowupMaxAddedLines and FollowupMaxFiles are the added-line and file
	// budget the done gate holds a bead labeled om-followup to. The caller
	// fills them from the bead's rig merge-queue settings the way gt done reads
	// them; zero or below takes land's defaults, 80 added lines and 3 files.
	// A bead without the label is not judged on them.
	FollowupMaxAddedLines int
	FollowupMaxFiles      int
}

// HasLabel reports whether the spec carries label, ignoring case and space.
func (s Spec) HasLabel(label string) bool {
	for _, l := range s.Labels {
		if strings.EqualFold(strings.TrimSpace(l), label) {
			return true
		}
	}
	return false
}

// Route is what the lint says to do with a spec.
type Route string

const (
	// RouteDispatch: the spec is clean and one worker can take it.
	RouteDispatch Route = "dispatch"
	// RoutePlanning: the spec is well-formed but needs decomposition first.
	RoutePlanning Route = "planning"
	// RouteRefuse: the spec is missing something; never guess, never dispatch.
	RouteRefuse Route = "refuse"
)

// Refusal is one shape failure: the field that failed ("## Gate",
// "acceptance", "size", "estimate", "not a work bead") and the phrase the
// one-line report uses. gt spec lint --json prints the whole list so a shell
// caller can act on every failure at once.
type Refusal struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// LintVerdict is the lint's answer.
type LintVerdict struct {
	Route Route
	// Field names the first refusal's field ("## Gate", "acceptance", "size",
	// "estimate", "not a work bead"), or "size" when the route is planning.
	// Empty when clean.
	Field string
	// Reason is a short human phrase for Field.
	Reason string
	// Refusals is every shape failure found, in check order. Empty unless
	// Route is RouteRefuse; Field and Reason are its first entry.
	Refusals []Refusal
	// Warnings are advisory lines that change neither the route nor the exit
	// code: the risk-path warning, the note that its read did not run, the
	// story-point size gate's unread label, the change-budget warning for
	// a budget under twenty lines per acceptance box, the acceptance-count
	// warning for a bead with five or more items, and the gate-coverage warning
	// for a package the Gate runs no test for, and the spelling warning for a
	// British word the gate's misspell lint refuses. A work bead's warnings
	// are populated on every route, so a refused bead still learns its text
	// names too many risk paths.
	Warnings []string
}

// refusal builds a refused verdict from one or more failures. Field and Reason
// mirror the first failure so the one-line report and the dispatcher's note
// keep naming one field.
func refusal(failures ...Refusal) LintVerdict {
	v := LintVerdict{Route: RouteRefuse, Refusals: failures}
	if len(failures) > 0 {
		v.Field, v.Reason = failures[0].Field, failures[0].Reason
	}
	return v
}

// Clean reports whether the spec may be dispatched to a polecat.
func (v LintVerdict) Clean() bool { return v.Route == RouteDispatch }

// ShapeNote renders the verdict as the note a shape gate leaves on a bead the
// lint did not clear: "SHAPE: <field>: <reason>; ..." for a refusal, "SHAPE:
// needs planning" for a spec that must be decomposed first. It is the
// seat-refill plugin's own comment text, kept so the bead's history
// reads the same across the move to the Go dispatcher. A refused bead wears it
// under every gate that holds one; a planning verdict wears it only when the
// bead is waived and dispatched, because the dispatcher otherwise holds a
// planning bead and comments it with its own planning note. Empty
// when the verdict is clean.
func (v LintVerdict) ShapeNote() string {
	switch v.Route {
	case RouteDispatch:
		return ""
	case RoutePlanning:
		return "SHAPE: needs planning"
	}
	parts := make([]string, 0, len(v.Refusals))
	for _, r := range v.Refusals {
		parts = append(parts, r.Field+": "+r.Reason)
	}
	if len(parts) == 0 {
		// A refused verdict the lint rendered without refusals is the lint's
		// problem, not a reason to leave the note half-written.
		return "SHAPE: refused"
	}
	return "SHAPE: " + strings.Join(parts, "; ")
}

// UnshapedReason is the dispatcher's hold reason for a bead whose shape the
// lint refused: "unshaped: <fields>", naming every failed field in check order
// ("unshaped: ## Goal, acceptance"). Empty when the verdict is not a refusal:
// a planning verdict is the planner's hold, not an unshaped one — the
// dispatcher holds it under warn as well as refuse and names it by its
// planning state instead.
func (v LintVerdict) UnshapedReason() string {
	if v.Route != RouteRefuse {
		return ""
	}
	fields := make([]string, 0, len(v.Refusals))
	for _, r := range v.Refusals {
		fields = append(fields, r.Field)
	}
	if len(fields) == 0 {
		if v.Field == "" {
			return SkipUnshaped
		}
		fields = append(fields, v.Field)
	}
	return SkipUnshaped + ": " + strings.Join(fields, ", ")
}

// Line renders the one-line report for a bead: "<id>: spec lint ok",
// "<id>: spec lint refused: <field>: <reason>", or
// "<id>: spec needs planning: <reason>".
func (v LintVerdict) Line(id string) string {
	switch v.Route {
	case RouteDispatch:
		return fmt.Sprintf("%s: spec lint ok", id)
	case RoutePlanning:
		return fmt.Sprintf("%s: spec needs planning: %s", id, v.Reason)
	}
	return fmt.Sprintf("%s: spec lint refused: %s: %s", id, v.Field, v.Reason)
}

var (
	headingRe   = regexp.MustCompile(`^#{2}\s+(.+?)\s*#*\s*$`)
	oneWorkerRe = regexp.MustCompile(`(?i)\bone\s+worker\b`)
	planningRe  = regexp.MustCompile(`(?i)needs?[\s-]+planning|decompos|multiple\s+workers`)
	// ownerSessionRe is the Size a bead for the overseer or the operator may
	// say instead of one worker. It is read only for a bead
	// wearing an owner label: ownerSessionSize gates it.
	ownerSessionRe = regexp.MustCompile(`(?i)\bone\s+(overseer|operator)\s+session\b`)
)

// Sections splits markdown into "## " sections keyed by lower-case heading.
// Deeper headings (###) stay inside their section's body. A fenced code block
// is body text, not structure: a "## " line inside one is an example, not a
// section. So is a "## " line indented four or more spaces, or by a tab: that
// is indented code, and it stays in the enclosing section as written.
func Sections(markdown string) map[string]string {
	sections, _ := sectionsInOrder(markdown)
	return sections
}

// SectionNames returns markdown's "## " section headings as written, in order,
// once each, reading through Sections' scanner (a fenced "## " line is body).
func SectionNames(markdown string) []string {
	_, names := sectionsInOrder(markdown)
	return names
}

func sectionsInOrder(markdown string) (map[string]string, []string) {
	out := map[string]string{}
	var order []string
	var current, currentName string
	var body strings.Builder
	flush := func() {
		if current != "" {
			if _, dup := out[current]; !dup {
				out[current] = strings.TrimSpace(body.String())
				order = append(order, currentName)
			}
		}
		body.Reset()
	}
	fence := ""
	for _, line := range strings.Split(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		if fence != "" {
			if marker := beads.FenceMarker(trimmed); marker != "" && strings.HasPrefix(marker, fence) {
				fence = ""
			}
		} else if fence = beads.FenceMarker(trimmed); fence != "" {
			// A fence line opens the block; nothing after it is structure.
		} else if len(indent) <= 3 && !strings.Contains(indent, "\t") && strings.HasPrefix(trimmed, "## ") {
			// Four or more spaces, or a tab, before "##" is indented code: body text.
			if m := headingRe.FindStringSubmatch(trimmed); m != nil {
				flush()
				currentName = strings.TrimSpace(m[1])
				current = strings.ToLower(currentName)
				continue
			}
		}
		if current != "" {
			body.WriteString(line)
			body.WriteString("\n")
		}
	}
	flush()
	return out, order
}

// CountAcceptance counts top-level list items in an acceptance text: "- [ ] x",
// "- x", "* x", "1. x". A fenced code block is example text and an indented
// item is a nested bullet, so neither counts. Free prose with no
// list items counts as one item when it is non-empty, so a single-sentence
// criterion is not read as none. The items are beads.AcceptanceItems, the same
// matcher the close gates count unchecked boxes with.
func CountAcceptance(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	n := 0
	for _, item := range beads.AcceptanceItems(text) {
		if !item.Nested {
			n++
		}
	}
	if n == 0 {
		return 1
	}
	return n
}

// acceptanceSection is the description's acceptance section body and whether
// the description has one. beads.AcceptanceSectionKey chooses the heading the
// same way for the submission refusal and the landing policy, so a heading the
// lint reads is a heading gt done counts.
func acceptanceSection(sections map[string]string) (string, bool) {
	keys := make([]string, 0, len(sections))
	for key := range sections {
		keys = append(keys, key)
	}
	key := beads.AcceptanceSectionKey(keys)
	if key == "" {
		return "", false
	}
	return sections[key], true
}

// acceptanceText is the bead's acceptance field, else the description's
// acceptance section.
func acceptanceText(s Spec, sections map[string]string) string {
	if strings.TrimSpace(s.Acceptance) != "" {
		return s.Acceptance
	}
	body, ok := acceptanceSection(sections)
	if !ok {
		return ""
	}
	return body
}

// acceptanceItemText returns an item's criterion with its list marker and any
// checkbox removed, so "- one", "* one", "1. one" and "- [ ] one" all read
// "one". The matcher admits exactly one marker followed by whitespace, so the
// text follows the first run of space; a bullet or number left in would make
// two spellings of one criterion a disagreement.
func acceptanceItemText(item beads.AcceptanceItem) string {
	line := item.Line
	if i := strings.IndexAny(line, " \t"); i >= 0 {
		line = line[i+1:]
	}
	line = strings.TrimSpace(line)
	if item.Boxed {
		if end := strings.IndexByte(line, ']'); end >= 0 {
			line = line[end+1:]
		}
	}
	return strings.TrimSpace(line)
}

// acceptanceItemTexts returns the text of an acceptance text's top-level
// items, in order. It reads items through beads.AcceptanceItems, the matcher
// CountAcceptance counts, so the two cannot disagree on what a criterion is.
// Text with no list item is one item, as CountAcceptance reads it.
func acceptanceItemTexts(text string) []string {
	var out []string
	for _, item := range beads.AcceptanceItems(text) {
		if item.Nested {
			continue
		}
		out = append(out, acceptanceItemText(item))
	}
	if len(out) == 0 {
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// acceptanceDisagreement names the first criterion the acceptance section and
// the acceptance field do not share: a different text at the same position, or
// the first item with no counterpart when the counts differ. Empty means the
// two agree. Box state is not compared: "[x]" and "[ ]" are one criterion at
// different times.
func acceptanceDisagreement(field, section string) string {
	sectionItems := acceptanceItemTexts(section)
	fieldItems := acceptanceItemTexts(field)
	for i := 0; i < len(sectionItems) && i < len(fieldItems); i++ {
		if sectionItems[i] != fieldItems[i] {
			return fmt.Sprintf("section item %q, field item %q", firstLine(sectionItems[i]), firstLine(fieldItems[i]))
		}
	}
	if len(sectionItems) == len(fieldItems) {
		return ""
	}
	longer, side, short := sectionItems, "section", len(fieldItems)
	if len(fieldItems) > len(sectionItems) {
		longer, side, short = fieldItems, "field", len(sectionItems)
	}
	return fmt.Sprintf("%d items in the section, %d in the field; first extra in the %s: %q",
		len(sectionItems), len(fieldItems), side, firstLine(longer[short]))
}

// knownRigs is the town's rig names the caller passed, cleaned: blanks and
// repeats dropped, sorted. Empty is a list the caller did not read.
func knownRigs(s Spec) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range s.TownRigs {
		r = strings.TrimSpace(r)
		if r == "" || seen[r] {
			continue
		}
		seen[r] = true
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// otherRigs is knownRigs without the bead's own rig: the rigs a path may not
// name, since a polecat's sandbox holds only its own rig.
func otherRigs(s Spec) []string {
	var out []string
	for _, r := range knownRigs(s) {
		if r != s.Rig {
			out = append(out, r)
		}
	}
	return out
}

// rigAlternation is the regexp alternation that matches any of rigs, each
// quoted. A rig name with a metacharacter in it matches itself and nothing else.
func rigAlternation(rigs []string) string {
	quoted := make([]string, len(rigs))
	for i, r := range rigs {
		quoted[i] = regexp.QuoteMeta(r)
	}
	return "(?:" + strings.Join(quoted, "|") + ")"
}

// genericRigName matches any rig-shaped name. The other-rig check falls back to
// it when the town's rig list is unread, so a path into any rig is still refused
// rather than passed for want of the list. A dotted name (".beads") is not a rig.
const genericRigName = `[A-Za-z][A-Za-z0-9_-]*`

// otherRigPathPatterns is the form a path into a rig's directory takes in
// prose: a checkout under the town (~/gt/<rig>/, /Users/<user>/gt/<rig>/,
// /sandbox/gt/<rig>/). Group 1 is the path and group 2 the rig. The rig's
// retired per-rig clone is not a form of its own: a path to it under the town
// root already matches, and the retirement guard allows no new name for it.
func otherRigPathPatterns(rigAlt string) []*regexp.Regexp {
	return []*regexp.Regexp{
		regexp.MustCompile("((?:~/gt|/Users/[^/\\s]+/gt|/sandbox/gt)/(" + rigAlt + ")/[^\\s`'\"<>()\\[\\],;]*)"),
	}
}

// otherRigPath is one path a text names inside another rig's directory.
type otherRigPath struct {
	Rig  string
	Path string
}

// otherRigPaths returns the paths in text that lie in a rig's directory, other
// than own, in first-seen order and without duplicates. rigAlt names the rigs
// to look for.
func otherRigPaths(text, rigAlt, own string) []otherRigPath {
	var out []otherRigPath
	seen := map[string]bool{}
	for _, re := range otherRigPathPatterns(rigAlt) {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			path, rig := strings.TrimRight(m[1], ".:"), m[2]
			if rig == own || seen[path] {
				continue
			}
			seen[path] = true
			out = append(out, otherRigPath{Rig: rig, Path: path})
		}
	}
	return out
}

// otherRigRefusals is the shape failure a bead earns for naming a path inside
// another rig's directory. A polecat's sandbox holds only its own rig, so the
// bead cannot read that path; the refusal says to split the work or to write the
// fact into the bead. The Goal, Constraints, Gate and acceptance text is read,
// one refusal per section that names such a path. Out of scope is not read: a
// bead may say what it leaves to another rig.
//
// With the town's rig list the rig segment must be one of the other rigs. With
// no list (an absent registry reads as an empty one) every rig-shaped segment
// other than the bead's own is refused, so a town that cannot name its rigs
// still holds a bead that sends a polecat into another rig. A Spec
// that names no rig of its own is not checked.
func otherRigRefusals(s Spec, sections map[string]string) []Refusal {
	// A caller that does not say which rig the bead belongs to (the findings
	// filer, the tier sweep and the dashboard badge call LintShape without it)
	// gives nothing to compare a path with, so the check does not run for it:
	// refusing every rig-shaped path would refuse the bead's own rig too. The
	// dispatch tick and gt spec lint always name the rig.
	if strings.TrimSpace(s.Rig) == "" {
		return nil
	}
	alt := genericRigName
	if len(knownRigs(s)) > 0 {
		others := otherRigs(s)
		if len(others) == 0 {
			return nil
		}
		alt = rigAlternation(others)
	}
	fields := []struct{ field, text string }{
		{"## Goal", sections["goal"]},
		{"## Constraints", sections["constraints"]},
		{"## Gate", sections["gate"]},
		{"acceptance", acceptanceText(s, sections)},
	}
	var out []Refusal
	for _, f := range fields {
		paths := otherRigPaths(f.text, alt, s.Rig)
		if len(paths) == 0 {
			continue
		}
		named := make([]string, 0, len(paths))
		for _, p := range paths {
			named = append(named, fmt.Sprintf("%s in the %s rig", p.Path, p.Rig))
		}
		out = append(out, Refusal{
			Field:  f.field,
			Reason: "names " + strings.Join(named, ", ") + ": split the work into one bead per rig, or write the fact into this bead with repo, commit, file and line",
		})
	}
	return out
}

// Lint validates the shape of a work bead against the template. Every failure
// is collected, in a fixed check order, so the one-line report always names
// the same first field for the same bead and --json can list the rest:
//
//  1. not a work bead: an epic, an agent bead, a wisp and the other runtime
//     families are refused before any shape is read
//  2. every template section present and non-empty
//  3. no Gate line runs a container-suite package without a -run filter: the
//     suite spins containers, and a polecat running it wedges its session
//  4. at least one acceptance item, and no item naming a step only the
//     overseer can run: the whole gate, a container suite, a cluster or the
//     live town
//  5. an acceptance item claiming a zero result on a fixture path with no
//     usable Evidence section is refused: nothing at landing can check the
//     claim
//  6. a bead carrying both an acceptance field and a description acceptance
//     section lists the same criteria in both: gt done reads the field while
//     filers edit the description, so the two drift and hold a polecat to
//     criteria nobody can see
//  7. every repo file the Constraints names as a file it changes exists on the
//     target branch; a path the spec introduces, reads only, or that is not a
//     literal repo file, is passed. A bead with a Files section is checked from
//     that section alone: every modify or read path must exist, a create path
//     need not, and a section that does not parse is refused
//  8. no Goal, Constraints, Gate or acceptance text names a path inside another
//     rig's directory: a polecat's sandbox holds only its own rig. The rig list
//     narrows the segments read as rigs; without it every other rig-shaped
//     segment is refused
//  9. a bead whose own sp-minutes label is at or over LintOptions'
//     LintOverMinutes is refused, with the label, the setting and the split
//     rule named; a label that does not read, or two that disagree, leaves the
//     gate unrun and says so in Warnings, and a rework bead labeled size-ok or
//     whose rung is none passes
//  10. a bead carrying no sp-minutes label at all is refused when
//     LintOptions.RequireEstimate asks for one, naming the two commands that
//     write it; a bead whose label does not read, or whose labels disagree, is
//     refused too, naming the estimate run that rewrites it; a bead whose rung
//     is none with no sp-minutes label passes
//  11. size: needs-planning label, a Size that says planning, or more than
//     MaxAcceptance items route to the planner; a Size that does not say one
//     worker is refused. A bead labeled overseer-only or operator-only may
//     say one session of its owner instead
//
// The bead's type and labels are not a gate: a task or bug with the five
// sections is as lintable as a feature.
//
// The shape decides the route and nothing else: the risk-path warning is
// computed beside it and changes neither the route nor the exit code
// (docs/design/rework-program.md, lever 2), and so are the change-budget
// warning for a budget under twenty lines per acceptance box, the
// acceptance-count warning for five or more items, the gate-coverage
// warning for a package the Gate runs no test for, the spelling warning for a
// British word and the sample-test warning for a Test-shaped name in acceptance
// sample text.
func Lint(s Spec, t Template) LintVerdict {
	return LintWith(s, t, LintOptions{})
}

// LintWith is Lint with the dispatcher's settings given. Lint is LintWith with
// every setting at its off value, so a caller that reads no settings keeps the
// shape check it always made.
func LintWith(s Spec, t Template, opts LintOptions) LintVerdict {
	return lint(s, t, true, opts)
}

// LintShape is Lint without the target branch's files, for a caller that
// displays a bead's shape rather than deciding a dispatch — the dashboard's
// queue badge, the tier sweep's reshape — and has no inventory to check the
// Constraints paths against. Every dispatch decision reads Lint:
// this one answers a bead it cannot see the base of as shape-clean, which is
// why it is not the dispatcher's question. It is Lint with LintOptions{}: the
// story-point size gate and the change-budget gate decide a dispatch, so they
// are asked where a dispatch is decided.
func LintShape(s Spec, t Template) LintVerdict {
	return lint(s, t, false, LintOptions{})
}

func lint(s Spec, t Template, paths bool, opts LintOptions) LintVerdict {
	v := lintShape(s, t, paths, opts)
	// An epic, a wisp and the other runtime beads are not work one worker
	// takes, and a container's text names many paths by design: the risk-path
	// warning is for work beads only.
	if NotWorkBead(s) == "" {
		v.Warnings = riskPathWarnings(s)
		if w := StoryPointsSizeGateWarning(s, opts.LintOverMinutes); w != "" {
			v.Warnings = append(v.Warnings, w)
		}
		sections := Sections(s.Description)
		if w := changeBudgetWarning(sections["size"], CountAcceptance(acceptanceText(s, sections))); w != "" {
			v.Warnings = append(v.Warnings, w)
		}
		v.Warnings = append(v.Warnings, acceptanceWarnings(s, sections)...)
		v.Warnings = append(v.Warnings, gateCoverageWarnings(sections["constraints"], sections["gate"])...)
		v.Warnings = append(v.Warnings, readerWarnings(sections["constraints"], s.Target)...)
		v.Warnings = append(v.Warnings, pinnedDocWarnings(sections["constraints"], s.Target)...)
		v.Warnings = append(v.Warnings, testPolicyWarnings(sections["constraints"], s.Target)...)
		v.Warnings = append(v.Warnings, pinTrustWarnings(s.Description, sections["constraints"], s.Target)...)
		v.Warnings = append(v.Warnings, taskmapWarnings(sections["goal"], sections["constraints"])...)
		v.Warnings = append(v.Warnings, hygieneWarnings(sections["constraints"])...)
		v.Warnings = append(v.Warnings, errbranchWarnings(sections["constraints"], acceptanceText(s, sections))...)
		v.Warnings = append(v.Warnings, sampleTestWarnings(acceptanceText(s, sections))...)
		v.Warnings = append(v.Warnings, spellingWarnings(s.Description)...)
		v.Warnings = append(v.Warnings, removalWarnings(s)...)
	}
	return v
}

// lintShape is lint's shape checks: the route, its refusals and its size. The
// caller adds the warnings that ride beside the route.
func lintShape(s Spec, t Template, paths bool, opts LintOptions) LintVerdict {
	if why := NotWorkBead(s); why != "" {
		return refusal(Refusal{Field: "not a work bead", Reason: why})
	}
	sections := Sections(s.Description)
	var failures []Refusal
	for _, name := range t.Sections {
		body, ok := sections[strings.ToLower(name)]
		switch {
		case !ok:
			failures = append(failures, Refusal{Field: "## " + name, Reason: "section missing"})
		case body == "":
			failures = append(failures, Refusal{Field: "## " + name, Reason: "section empty"})
		}
	}
	// A Gate line running a whole container-suite package wedges the polecat
	// at the gate itself, so it is refused when the bead is shaped rather than
	// at run time. A description without a Gate section has
	// nothing to read here.
	if r, blocked := containerSuiteGateRefusal(sections["gate"]); blocked {
		failures = append(failures, r)
	}
	items := CountAcceptance(acceptanceText(s, sections))
	if items < MinAcceptance {
		failures = append(failures, Refusal{Field: "acceptance", Reason: "no acceptance criteria"})
	}
	// A criterion a polecat cannot tick alone — a whole gate, a container
	// suite, a cluster, the live town — is refused here rather than at the
	// landing gate, where the polecat is already blocked.
	if r, blocked := acceptanceBoxRefusal(acceptanceText(s, sections)); blocked {
		failures = append(failures, r)
	}
	// A nested item is a sub-step under a criterion the polecat runs, so the same
	// refusal holds for it.
	if r, blocked := nestedAcceptanceBoxRefusal(acceptanceText(s, sections)); blocked {
		failures = append(failures, r)
	}
	// A box asking for recorded evidence of a run is refused here.
	if r, blocked := evidenceBoxRefusal(acceptanceText(s, sections)); blocked {
		failures = append(failures, r)
	}
	// An acceptance item claiming a zero result on a fixture path proves
	// nothing at landing unless the bead shows the command and its output:
	// it is refused here, beside the other acceptance checks.
	if r, blocked := evidenceRefusal(s, sections); blocked {
		failures = append(failures, r)
	}
	// Both sides present is the only case where drift is visible: one alone is
	// the bead's whole acceptance list, not a second copy to disagree with.
	if strings.TrimSpace(s.Acceptance) != "" {
		if body, ok := acceptanceSection(sections); ok {
			if diff := acceptanceDisagreement(s.Acceptance, body); diff != "" {
				failures = append(failures, Refusal{Field: "acceptance", Reason: "section and field differ: " + diff})
			}
		}
	}
	if paths {
		if r, failed := targetRefusal(s.Description, sections, s.Target, s.BlockerCreates); failed {
			failures = append(failures, r)
		}
	}
	failures = append(failures, otherRigRefusals(s, sections)...)
	failures = append(failures, creatorCiteRefusals(s)...)
	// A directed deletion the revert waiver would not cover is refused here at
	// filing, before a seat builds it.
	if r, refused := directedDeletionRefusal(sections["constraints"], s.HasLabel(revertwaiver.Label)); refused {
		failures = append(failures, r)
	}
	// A deletes-by-spec bead naming no path the revert waiver matches is
	// refused here at filing, not after the work is done.
	if s.HasLabel(revertwaiver.Label) {
		if r, refused := deletesBySpecRefusal(s.Description); refused {
			failures = append(failures, r)
		}
	}
	// A bead whose own estimate is at or over the operator's setting is
	// refused here, when it is linted, rather than at the dispatcher's overrun
	// stop. The check reads the label already on the bead and never
	// estimates one: lint runs thousands of times a week, and an estimate costs
	// seconds.
	if r, refused := storyPointsSizeRefusal(s, opts.LintOverMinutes); refused {
		failures = append(failures, r)
	}
	// A bead carrying no sp-minutes label at all is refused when the caller
	// asks for an estimate, so a filer who never estimated hears it now rather
	// than after the bead is dispatched.
	if r, refused := storyPointsEstimateRefusal(s, opts.RequireEstimate); refused {
		failures = append(failures, r)
	}
	// A bead that declares a change budget over the operator's maximum is
	// refused here, where the size gate refuses, rather than at the landing gate
	// once the work is already done.
	if r, refused := changeBudgetRefusal(s, sections["size"], opts); refused {
		failures = append(failures, r)
	}
	// A follow-up bead's Change line past the done gate's follow-up budget is
	// refused here, where its author can still cut it. A Change line
	// below the band median is advice only, never a refusal.
	if r, refused := followupBudgetRefusal(s, sections["size"], opts); refused {
		failures = append(failures, r)
	}
	if len(failures) > 0 {
		return refusal(failures...)
	}
	size := sections["size"]
	switch {
	case s.HasLabel(NeedsPlanningLabel):
		return LintVerdict{Route: RoutePlanning, Field: "size", Reason: "label " + NeedsPlanningLabel}
	case size != "" && planningRe.MatchString(size):
		return LintVerdict{Route: RoutePlanning, Field: "size", Reason: "size says: " + firstLine(size)}
	case items > MaxAcceptance:
		return LintVerdict{Route: RoutePlanning, Field: "size", Reason: fmt.Sprintf("%d acceptance items (max %d for one worker)", items, MaxAcceptance)}
	}
	// A template without a Size section has nothing to read here.
	if hasSection(t, "size") && !oneWorkerRe.MatchString(size) && !ownerSessionSize(s, size) {
		return refusal(Refusal{Field: "size", Reason: fmt.Sprintf("size %q is not one worker, one MR", firstLine(size))})
	}
	return LintVerdict{Route: RouteDispatch}
}

// ownerSessionSize reports whether size may say one session of the bead's
// owner instead of one worker. Only a bead labeled for the overseer or the
// operator gets that wording; an ordinary bead saying "one overseer session"
// is refused by the one-worker rule. Spec.HasLabel ignores case
// and surrounding space, so a label written " Overseer-Only " counts.
func ownerSessionSize(s Spec, size string) bool {
	if !ownerSessionRe.MatchString(size) {
		return false
	}
	return s.HasLabel(dispatch.OverseerOnlyLabel) || s.HasLabel(dispatch.OperatorOnlyLabel)
}

// The story-point size gate: a bead whose own sp-minutes label is
// at or over lint_over_minutes is refused when it is linted, rather than found
// out at the dispatcher's overrun stop. The grammar of the two label forms read
// here is repeated from internal/storypoints, which imports this package and so
// cannot be imported back; a test in internal/storypoints pins the two copies
// together.
const (
	minutesLabelPrefix = "sp-minutes:"
	noneRungLabel      = "sp-rung:none"
	// reworkLabel marks a bead sent back for rework. Only a rework bead can
	// wear size-ok past the gate: the overseer's waiver is for a rework already
	// built on its kept branch.
	reworkLabel = "rework"
	// ReworkLabel is reworkLabel for callers outside this package.
	ReworkLabel = reworkLabel
	// keptBranchWaiverMaxLines is the most a rework's kept branch may add and
	// still waive the size gates.
	keptBranchWaiverMaxLines = taskfile.MaxReworkAddedLines
)

// storyPointsSizeRefusal is the size gate's verdict on a spec: the refusal when
// the bead's own estimate says it is at or over overMinutes, false otherwise.
// Off (overMinutes <= 0) reads no label. A waived rework (ReworkWaived) passes,
// as does one whose rung is none: no estimate could be made, so no label can
// judge the size. A bead labeled size-ok without rework is refused like any
// other.
func storyPointsSizeRefusal(s Spec, overMinutes float64) (Refusal, bool) {
	if !sizeGateApplies(s, overMinutes) {
		return Refusal{}, false
	}
	label, minutes, found, err := storyPointsMinutes(s.Labels)
	if err != nil || !found || minutes < overMinutes {
		return Refusal{}, false
	}
	return Refusal{Field: "size", Reason: fmt.Sprintf(
		"%s is at or over lint_over_minutes %s: split the bead into beads under %s minutes each, one deliverable each, or remove the label with the reason if the estimate is wrong (a rework bead the overseer marks %s with a comment passes, when its work is already built on its kept branch)",
		label, minutesString(overMinutes), minutesString(overMinutes), sizeOkLabel)}, true
}

// storyPointsEstimateRefusal is the estimate requirement's verdict on a spec:
// the refusal when the bead carries no sp-minutes label or one that cannot be
// read, false otherwise. Off (required false) reads no label. A bead whose
// sp-rung is none passes: the estimate answered that none could be made, which
// is an estimate's answer and not a missing one. A label that does not parse,
// or two labels that disagree, is refused rather than passed: with the size gate
// off, nothing else reads it, and a requirement that cannot check the estimate
// must not answer that it did. The none rung does not excuse it — the
// estimator writes that label with the sp-minutes ones removed, so a bead
// carrying both holds a broken record, not an answer.
func storyPointsEstimateRefusal(s Spec, required bool) (Refusal, bool) {
	if !required {
		return Refusal{}, false
	}
	id := s.ID
	if id == "" {
		id = "<bead-id>"
	}
	_, _, found, err := storyPointsMinutes(s.Labels)
	if err != nil {
		return Refusal{Field: "estimate", Reason: fmt.Sprintf(
			"%s: run gt spec estimate %s to rewrite the estimate, or delete the sp-minutes estimate and record %s with the reason", err, id, noneRungLabel)}, true
	}
	if found || s.HasLabel(noneRungLabel) {
		return Refusal{}, false
	}
	return Refusal{Field: "estimate", Reason: fmt.Sprintf(
		"no story-point estimate (no sp-minutes label): run gt spec lint --estimate %s, or gt spec estimate %s", id, id)}, true
}

// changeBudgetRefusal is the lint's verdict on a bead's declared change budget
// (changeBudgetGrammar): the refusal when the budget is over opts.BudgetMaxLines,
// when the Change line does not parse, or when the line is absent and
// opts.BudgetRequired asks for one. The gate is off when both
// settings are at their off value, so a caller that sets neither reads no
// budget and answers what it answered before the gate existed. A bead for the
// overseer or the operator is not held to it: its budget counts a session's
// work, not one polecat's landing. A rework ReworkWaived waives is not held to
// the maximum either: the overseer waived its size on the work already built,
// or its kept branch's count waives it.
func changeBudgetRefusal(s Spec, size string, opts LintOptions) (Refusal, bool) {
	if opts.BudgetMaxLines <= 0 && !opts.BudgetRequired {
		return Refusal{}, false
	}
	if s.HasLabel(dispatch.OverseerOnlyLabel) || s.HasLabel(dispatch.OperatorOnlyLabel) {
		return Refusal{}, false
	}
	budget, found, err := ParseChangeBudget(size)
	if err != nil {
		return Refusal{Field: "size", Reason: err.Error()}, true
	}
	if !found {
		if !opts.BudgetRequired {
			return Refusal{}, false
		}
		return Refusal{Field: "size", Reason: "the Size section states no change budget: add a line such as " +
			strconv.Quote(changeBudgetGrammar) + ", counting the lines you expect to add"}, true
	}
	if opts.BudgetMaxLines <= 0 || budget.Lines <= opts.BudgetMaxLines {
		return Refusal{}, false
	}
	if ReworkWaived(s) {
		return Refusal{}, false
	}
	return Refusal{Field: "size", Reason: fmt.Sprintf(
		"the Size section declares at most %d added lines, over the change budget maximum of %d: split the bead by package (one bead per package) or by test group (one bead per group of acceptance boxes that share a fake)",
		budget.Lines, opts.BudgetMaxLines)}, true
}

// followupLabel is land.FollowUpLabel's spelling. internal/land imports this
// package, so the lint cannot read the constant from there, and the two
// spellings are kept in step by hand.
const followupLabel = "om-followup"

// followupMaxAddedLines and followupMaxFiles are land's default follow-up
// budget (land.DefaultFollowupMaxAddedLines and land.DefaultFollowupMaxFiles),
// spelled here for the same reason followupLabel is.
const (
	followupMaxAddedLines = 80
	followupMaxFiles      = 3
)

// followupBudgetRefusal is the lint's verdict on an om-followup bead's Change
// line: a follow-up fixes one finding from a passing review, and
// gt done refuses a change past the follow-up budget, so a bead that declares
// more is refused here where its author can still cut it. A bead without the
// label, a Change line that does not parse (changeBudgetRefusal owns that
// reading) or one that is absent (the bead declares no budget to judge), and a
// declaration within both limits are not refused.
func followupBudgetRefusal(s Spec, size string, opts LintOptions) (Refusal, bool) {
	if !s.HasLabel(followupLabel) {
		return Refusal{}, false
	}
	budget, found, err := ParseChangeBudget(size)
	if err != nil || !found {
		return Refusal{}, false
	}
	maxAdded, maxFiles := opts.FollowupMaxAddedLines, opts.FollowupMaxFiles
	if maxAdded <= 0 {
		maxAdded = followupMaxAddedLines
	}
	if maxFiles <= 0 {
		maxFiles = followupMaxFiles
	}
	if budget.Lines <= maxAdded && budget.Files <= maxFiles {
		return Refusal{}, false
	}
	declared := fmt.Sprintf("%d added lines", budget.Lines)
	if budget.Files > 0 {
		declared += fmt.Sprintf(" in %d files", budget.Files)
	}
	return Refusal{Field: "size", Reason: fmt.Sprintf(
		"the Change line declares %s, over the follow-up budget of %d added lines and %d files: "+
			"cut the bead by finding or by file, and do not declare more (gt done refuses a follow-up change past this budget)",
		declared, maxAdded, maxFiles)}, true
}

// The change budget's warning: the lint warns when a declared
// budget falls under changeBudgetWarnMinPerBox added lines per acceptance box,
// since a bead that landed on its first attempt added a median 34 lines per
// box. It is advisory: the landing, not the lint, shows what a budget really
// needed, so the author is told the measured number instead of refused.
const (
	// changeBudgetWarnMinPerBox is the declared added lines per acceptance box
	// below which the lint warns.
	changeBudgetWarnMinPerBox = 20
	// changeBudgetWarnText is the one WARN line such a bead gets: the declared
	// lines, the box count and the measured median.
	changeBudgetWarnText = "declared %d lines for %d boxes: beads that landed on their first attempt added a median 34 lines per box"
)

// changeBudgetWarning is the WARN line a bead whose Size section declares fewer
// than changeBudgetWarnMinPerBox added lines per acceptance box gets. Empty
// when the Size section states no budget, when the Change line does not parse
// (the refusal owns that reading), and when the budget is at or over
// changeBudgetWarnMinPerBox lines per box; a bead with no boxes is that last
// case, since zero boxes leave no per-box budget to fall short of.
func changeBudgetWarning(size string, boxes int) string {
	budget, found, err := ParseChangeBudget(size)
	if err != nil || !found {
		return ""
	}
	if budget.Lines >= changeBudgetWarnMinPerBox*boxes {
		return ""
	}
	return fmt.Sprintf(changeBudgetWarnText, budget.Lines, boxes)
}

// gateCoverageWarnings returns the one WARN line a bead whose Gate runs no test
// for a package its Constraints edit gets. The check reads the Constraints
// paths the way the target check does, keeping only Go files that are not
// reference-only: a package the bead changes and the Gate never runs leaves
// the polecat's change untested by the gate the bead states. It is advisory —
// the landing, not the lint, decides what the branch needed — so the route and
// exit code are unchanged. A bead with no go test Gate line, or with no
// editable Go path in Constraints, gets no warning.
func gateCoverageWarnings(constraints, gate string) []string {
	dirs, all := gateTestPackageDirs(gate)
	if len(dirs) == 0 && !all {
		return nil
	}
	var uncovered []string
	seen := map[string]bool{}
	for _, p := range constraintFilePaths(constraints) {
		if !strings.HasSuffix(p, ".go") {
			continue
		}
		if referenceOnly(constraints, p) {
			continue
		}
		dir := path.Dir(p)
		if seen[dir] || gateCoversDir(dir, dirs, all) {
			continue
		}
		seen[dir] = true
		uncovered = append(uncovered, dir)
	}
	if len(uncovered) == 0 {
		return nil
	}
	sort.Strings(uncovered)
	noun, each := "package", "it"
	if len(uncovered) > 1 {
		noun, each = "packages", "each"
	}
	return []string{fmt.Sprintf(
		"the Gate runs no go test for %s %s, which the Constraints edit: add a narrow -run line for %s to the Gate, such as go test ./%s -run '<TestName>'",
		noun, strings.Join(uncovered, ", "), each, uncovered[0])}
}

// gateTestPackageDirs returns the directories the Gate's go test commands run,
// and whether one runs every package (./...). Only the relative package forms
// count: ./<dir>, ./<dir>/... and ./...; a bare import path is not matched,
// the same gap containerSuitePackageArg documents.
func gateTestPackageDirs(gate string) (dirs []string, all bool) {
	for _, line := range strings.Split(gate, "\n") {
		for _, segment := range shellSegments(line) {
			args, ok := goTestArgs(strings.Fields(segment))
			if !ok {
				continue
			}
			for _, arg := range args {
				if arg == "./..." || arg == "..." {
					all = true
					continue
				}
				arg = strings.TrimSuffix(arg, "/...")
				if !strings.HasPrefix(arg, "./") {
					continue
				}
				if dir := path.Clean(strings.TrimPrefix(arg, "./")); dir != "." && !strings.HasPrefix(dir, "..") {
					dirs = append(dirs, dir)
				}
			}
		}
	}
	return dirs, all
}

// gateCoversDir reports whether the Gate's go test commands run dir or a
// parent directory: a go test ./<dir> line covers every path under that
// directory (as does ./<dir>/...), and ./... covers them all.
func gateCoversDir(dir string, dirs []string, all bool) bool {
	if all {
		return true
	}
	for _, d := range dirs {
		if dir == d || strings.HasPrefix(dir, d+"/") {
			return true
		}
	}
	return false
}

// StoryPointsSizeGateWarning is the WARN line a bead whose sp-minutes labels
// cannot be read gets while the gate is on: the label is not a small bead's, it
// is a bead the gate did not judge, and a check that did not run must not read
// as one that passed. Empty when the gate is off, the bead is waived, or the
// labels read. Lint puts it in its verdict's Warnings; the dispatcher calls it
// to say the same thing on a bead it slings.
func StoryPointsSizeGateWarning(s Spec, overMinutes float64) string {
	if !sizeGateApplies(s, overMinutes) {
		return ""
	}
	if _, _, _, err := storyPointsMinutes(s.Labels); err != nil {
		return "the size gate did not run: " + err.Error()
	}
	return ""
}

// SizeWaived reports whether labels carry the overseer's size waiver.
func SizeWaived(labels []string) bool {
	s := Spec{Labels: labels}
	return s.HasLabel(sizeOkLabel) && s.HasLabel(reworkLabel)
}

// ReworkWaived reports whether s is waived from the size gates: the overseer's
// size-ok label on a rework (SizeWaived), or a rework whose kept branch adds
// from 1 to keptBranchWaiverMaxLines lines; KeptBranchAdded 0 waives nothing.
func ReworkWaived(s Spec) bool {
	if SizeWaived(s.Labels) {
		return true
	}
	return s.HasLabel(reworkLabel) && s.KeptBranchAdded >= 1 && s.KeptBranchAdded <= keptBranchWaiverMaxLines
}

// AutoWaived reports whether the kept-branch rule, not a size-ok label, waived
// s from a refusal it would otherwise earn: s lacks size-ok, ReworkWaived(s)
// holds, and the story-point gate or change budget refuses it at count 0.
func AutoWaived(s Spec, sizeSection string, opts LintOptions) bool {
	if s.HasLabel(sizeOkLabel) || !ReworkWaived(s) {
		return false
	}
	s.KeptBranchAdded = 0
	if _, refused := storyPointsSizeRefusal(s, opts.LintOverMinutes); refused {
		return true
	}
	_, refused := changeBudgetRefusal(s, sizeSection, opts)
	return refused
}

// sizeGateApplies reports whether the size gate reads s at all: it is off at
// zero or below, and a bead with no estimate (sp-rung:none) is never judged by
// a label. A waived rework (ReworkWaived) is exempt; size-ok on any other bead
// does not waive the gate.
func sizeGateApplies(s Spec, overMinutes float64) bool {
	return overMinutes > 0 && !ReworkWaived(s) && !s.HasLabel(noneRungLabel)
}

// storyPointsMinutes reads the one sp-minutes:<n> label among labels. A label
// with the prefix that does not parse, or two labels that disagree, is an
// error: an unreadable size is not a small one, and picking between two values
// could pass a bead the larger one refuses.
func storyPointsMinutes(labels []string) (label string, minutes float64, found bool, err error) {
	for _, raw := range labels {
		l := strings.TrimSpace(raw)
		rest, ok := cutMinutesLabelPrefix(l)
		if !ok {
			continue
		}
		m, ok := parseMinutesLabel(rest)
		if !ok {
			return "", 0, false, fmt.Errorf("the label %q is unreadable as sp-minutes", l)
		}
		if found && m != minutes {
			return "", 0, false, fmt.Errorf("the labels %q and %q disagree on the bead's minutes", label, l)
		}
		label, minutes, found = l, m, true
	}
	return label, minutes, found, nil
}

// cutMinutesLabelPrefix returns the value after an sp-minutes: prefix. The
// prefix is matched ignoring case, as HasLabel matches a label's name: a bead
// labeled "SP-MINUTES:40" carries an estimate like any other, and reading only
// the lower-case spelling would leave that bead's gate silently unrun.
func cutMinutesLabelPrefix(l string) (string, bool) {
	if len(l) < len(minutesLabelPrefix) || !strings.EqualFold(l[:len(minutesLabelPrefix)], minutesLabelPrefix) {
		return "", false
	}
	return l[len(minutesLabelPrefix):], true
}

// parseMinutesLabel reads the value of an sp-minutes label, accepting exactly
// the spellings internal/storypoints writes: a positive, finite number in its
// shortest decimal form. Another spelling is refused rather than rounded into a
// size the bead never declared.
func parseMinutesLabel(rest string) (float64, bool) {
	m, err := strconv.ParseFloat(rest, 64)
	if err != nil || math.IsNaN(m) || math.IsInf(m, 0) || m <= 0 || minutesString(m) != rest {
		return 0, false
	}
	return m, true
}

// minutesString renders minutes as the sp-minutes label carries them, so the
// refusal names the setting the way the label names the estimate.
func minutesString(m float64) string {
	return strconv.FormatFloat(m, 'f', -1, 64)
}

func hasSection(t Template, name string) bool {
	for _, s := range t.Sections {
		if strings.EqualFold(s, name) {
			return true
		}
	}
	return false
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) > 80 {
		s = s[:77] + "..."
	}
	return s
}
