// Package omlessons clusters om's review findings into rejection classes, so
// the weekly lessons pass counts the same classes every week (gt-tsetu).
//
// A class is a row of the table below: an id, a name, the directive rule that
// covers it, the keywords a finding is matched by, and the om classes it can
// mean. A finding joins the first row matching its words whose om classes hold
// its class (any row when it has none); one matching no row that carries one of
// om's classes is counted under its om class in a row Cluster appends after the
// table's; one with no om class, or one that is none of om's six, is
// unclassified, and its title is listed so a missing class is named before it
// is added.
package omlessons

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

const (
	// DefaultDays is the length of a window when the operator names none: a
	// week, the cadence of the lessons pass.
	DefaultDays = 7

	// Unclassified is the id the report counts a finding under when no class
	// matches it.
	Unclassified = "unclassified"

	// ExampleBeadLimit is how many bead ids a class row names as examples.
	ExampleBeadLimit = 3

	// ClassNoRedWhenRemoved is the id of the class a finding joins when it says
	// the test the change added passes with the fix removed.
	ClassNoRedWhenRemoved = "no-red-when-removed"
)

// Class is one rejection class: a row of the table that turns om's finding
// text into a count.
type Class struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Rule is the number the class's rule carries in the directive's "What om
	// rejects" list, or 0 when no numbered rule covers it.
	Rule int `json:"rule,omitempty"`
	// NoSeatAction marks a class no seat can act on: its Proposal drafts nothing.
	NoSeatAction bool `json:"-"`
	// NoRow marks a row Cluster appends for findings no table row took: no
	// Proposal drafts one and no rule covers it.
	NoRow bool `json:"-"`
	// Title and Claim are the lowercase substrings a finding is matched by,
	// against its title and its claim: one hit in either is a match.
	Title []string `json:"-"`
	Claim []string `json:"-"`
	// OmClasses are the om classes a finding of this kind can carry, as the
	// land.FindingClass* constants. A finding whose Class is none of them passes
	// this row over; an empty set takes no finding that carries a class.
	OmClasses []string `json:"-"`
}

// classes is the table, most specific first: a finding joins the first row it
// matches, so a broad keyword must follow the narrow row that should claim it.
// The rows are seeded from the directive's "What om rejects" rules and the
// phrasings it quotes; a row is added when the report's unclassified list
// shows the same title week after week.
var classes = []Class{
	{
		ID: "fail-open", Name: "an error reads as success", Rule: 1, OmClasses: []string{land.FindingClassBehaviour, land.FindingClassDesign, land.FindingClassMissingTest},
		Title: []string{"fail-open", "fail open", "reads as clean", "as clean", "reads as success", "as success", "as approval", "does not apply", "treated as absent", "as if it succeeded", "suppresses escalation"},
		Claim: []string{"fail-open", "fail open", "reads the error", "reads a failed", "treats the error", "cannot tell a failed", "suppresses the escalation"},
	},
	{
		ID: "silent-drop", Name: "a bad input is dropped without a word", Rule: 1, OmClasses: []string{land.FindingClassBehaviour, land.FindingClassDesign, land.FindingClassMissingTest},
		Title: []string{"silently", "swallows", "discards", "drops the input", "ignores the error", "no error is returned"},
		Claim: []string{"silently", "swallowed", "discarded", "no error is returned", "drops the"},
	},
	{
		ID: "missing-refusal-test", Name: "a refusal branch has no test", Rule: 3, OmClasses: []string{land.FindingClassMissingTest, land.FindingClassBehaviour},
		Title: []string{"refusal branch", "failing branch", "no assertion", "lacks a test", "lacks tests", "untested", "error path has no"},
		Claim: []string{"no test drives", "only the success path", "is not tested", "no assertion", "the refusal branch"},
	},
	{
		ID: ClassNoRedWhenRemoved, Name: "no test goes red when the code is removed", Rule: 2, OmClasses: []string{land.FindingClassMissingTest, land.FindingClassTestStyle},
		Title: []string{"passes with the", "passed with the", "passes without", "would still pass", "goes red", "fails without the", "test always passes"},
		Claim: []string{"would still pass", "still passes", "went red", "goes red", "fails when removed", "would pass with"},
	},
	{
		ID: "wall-clock-wait", Name: "a wait or sleep on the wall clock", Rule: 0, OmClasses: []string{land.FindingClassTestStyle, land.FindingClassMissingTest, land.FindingClassDesign, land.FindingClassBehaviour},
		Title: []string{"sleeps", "a sleep", "time.sleep", "sleeping", "wall clock", "wall-clock", "polls until", "busy-wait", "a wait of"},
		Claim: []string{"sleeps", "a sleep", "time.sleep", "sleeping", "wall clock", "wall-clock", "the real clock", "waits for the clock", "real time"},
	},
	{
		ID: "non-hermetic-test", Name: "package state or a test on the host", Rule: 7, OmClasses: []string{land.FindingClassTestStyle, land.FindingClassMissingTest, land.FindingClassDesign, land.FindingClassBehaviour},
		Title: []string{"non-hermetic", "not hermetic", "hermetic", "host's", "hosts", "environment variable", "package-level", "global state", "live town", "tempdir"},
		Claim: []string{"hermetic", "os.getenv", "the host's", "package-level", "global state", "developer's environment"},
	},
	{
		ID: "doc-contradicts-code", Name: "a doc says what the code does not do", Rule: 14, OmClasses: []string{land.FindingClassComment, land.FindingClassBehaviour},
		Title: []string{"contradicts", "stale doc", "documentation says", "the doc says"},
		Claim: []string{"contradicts", "documentation says", "the doc says", "no longer true"},
	},
	{
		ID: "comment-claim", Name: "a comment carries a line number or an untrue claim", Rule: 14, OmClasses: []string{land.FindingClassComment},
		Title: []string{"comment", "line number", "misleading", "misstates"},
		Claim: []string{"the comment", "comment says", "comment describes", "comment claims", "the code does not", "misstates", "line number"},
	},
	{
		ID: "scope-widened", Name: "the change reaches past its scope", Rule: 9, OmClasses: []string{land.FindingClassProcess, land.FindingClassDesign, land.FindingClassBehaviour},
		Title: []string{"outside the scope", "outside the stated scope", "outside the bead's", "unrelated", "unexplained"},
		Claim: []string{"unrelated", "outside the stated scope", "widens the", "not part of the bead"},
	},
	{
		ID: "secret-in-output", Name: "a secret reaches output", Rule: 11, OmClasses: []string{land.FindingClassBehaviour, land.FindingClassDesign},
		Title: []string{"a secret", "a password", "a credential", "credential on", "credentials in", "token in the", "token printed", "token on the command line", "captured output", "captured command output", "echoes", "echoed"},
		Claim: []string{"a secret", "a password", "a credential", "credential on", "credentials in", "token in the", "token printed", "token on the command line", "captured output", "captured command output", "echoes", "echoed"},
	},
	{
		ID: "script-holds-logic", Name: "a new script holds the logic", Rule: 8, OmClasses: []string{land.FindingClassBehaviour, land.FindingClassDesign},
		Title: []string{"shell script", "new script", "python script", "bash script", ".sh file", ".py file"},
		Claim: []string{"shell script", "new script", "python script", "bash script", "adds a script"},
	},
	{
		ID: "unverified-claim", Name: "a verification claim shows no output", Rule: 6, OmClasses: []string{land.FindingClassProcess},
		Title: []string{"no shown output", "without output", "no output", "unfalsifiable", "verification claim", "says it passed"},
		Claim: []string{"no output", "not shown", "without showing", "did not show", "unfalsifiable"},
	},
	{
		ID: "reviewer-did-not-run", Name: "om could not run the gate or check test-first order", Rule: 0, NoSeatAction: true, OmClasses: []string{land.FindingClassProcess, land.FindingClassMissingTest},
		Title: []string{"gate not run", "gate not executed", "gate commands not executed", "test not run here", "test-first order", "integration-tagged tests not checked", "red-first order", "red-before-fix", "gate commands not run", "integration-tagged tests in the package are not", "integration-tagged files in the package are not"},
		Claim: []string{"not run during this review", "not executed during this review", "not re-run here"},
	},
}

// omClassOrder is om's six finding classes, in the order land declares them:
// a finding no table row takes is counted under its class row in this order.
var omClassOrder = []string{
	land.FindingClassBehaviour,
	land.FindingClassDesign,
	land.FindingClassMissingTest,
	land.FindingClassTestStyle,
	land.FindingClassComment,
	land.FindingClassProcess,
}

// omClassRowID is the id of the row for findings of omClass no table row took.
func omClassRowID(omClass string) string { return "om-" + omClass }

// omClassRowName is that row's name.
func omClassRowName(omClass string) string {
	return "om class " + omClass + ", no row's words"
}

// ClassNames maps each class id of the table to its name, so a battery can
// offer the table's classes as the options of a question. The map is a copy:
// a caller may not change the table through it.
func ClassNames() map[string]string {
	names := make(map[string]string, len(classes))
	for _, c := range classes {
		names[c.ID] = c.Name
	}
	return names
}

// Bounds is one window: half-open, from Start's first moment to End's.
type Bounds struct {
	Start, End time.Time
}

// Span is the two windows one report covers.
type Span struct {
	Current, Prior Bounds
	// Days is each window's length, in calendar days.
	Days int
}

// Windows returns the two windows a report covers: Days days ending with
// today when since is zero, or starting on since's day when it is not. Each
// window is a whole number of calendar days in now's location.
func Windows(now, since time.Time, days int) (Span, error) {
	if days < 1 {
		return Span{}, fmt.Errorf("--days %d: want at least one day", days)
	}
	var cur Bounds
	if since.IsZero() {
		cur.End = dayStart(now).AddDate(0, 0, 1)
		cur.Start = cur.End.AddDate(0, 0, -days)
	} else {
		cur.Start = dayStart(since)
		cur.End = cur.Start.AddDate(0, 0, days)
	}
	return Span{
		Current: cur,
		Prior:   Bounds{Start: cur.Start.AddDate(0, 0, -days), End: cur.Start},
		Days:    days,
	}, nil
}

func dayStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

func (b Bounds) holds(at time.Time) bool {
	return !at.Before(b.Start) && at.Before(b.End)
}

// Report is one run's clustering: each class's figures in the two windows,
// the findings no class matched, and how many verdicts carried no finding text
// to classify.
type Report struct {
	Days         int                 `json:"days"`
	Window       Window              `json:"window"`
	Prior        Window              `json:"prior"`
	Classes      []ClassRow          `json:"classes"`
	Unclassified []UnclassifiedTitle `json:"unclassified"`
}

// Window is one window's days and the verdicts the clustering could not read
// findings from.
type Window struct {
	// First and Last are the window's first and last calendar days, both
	// counted.
	First string `json:"first"`
	Last  string `json:"last"`
	// Verdicts counts every verdict record in the window, whether it carried
	// finding text or not.
	Verdicts int `json:"verdicts"`
	// NoFindingText counts the records written before the log kept finding
	// text, whose findings are in no class and so in no count.
	NoFindingText int `json:"no_finding_text"`
}

// ReviewsWithText returns how many verdicts in the window carried finding text,
// the divisor of a findings-per-review rate. It is not positive when no
// verdict did, so callers check before dividing.
func (w Window) ReviewsWithText() int {
	return w.Verdicts - w.NoFindingText
}

// ClassRow is one class's figures in the current window and the one before it.
type ClassRow struct {
	ID      string      `json:"id"`
	Name    string      `json:"name"`
	Rule    int         `json:"rule,omitempty"`
	Current ClassCounts `json:"current"`
	Prior   ClassCounts `json:"prior"`
	// NoSeatAction copies the class's flag: Proposals drafts nothing for it.
	NoSeatAction bool `json:"-"`
	// NoRow copies the class's flag: the row stands for findings no table row
	// took, and Proposals drafts nothing for it.
	NoRow bool `json:"-"`
	// ExampleBeads are the first ExampleBeadLimit bead ids, in sorted order, of
	// the current window's findings in the class. They are the first ids, not a
	// sample, so a rerun over the same log names the same beads.
	ExampleBeads []string `json:"-"`
}

// ClassCounts is how one window's findings fell into a class.
type ClassCounts struct {
	// Findings counts every finding of the class, whatever its severity.
	Findings int `json:"findings"`
	// Majors counts the findings whose severity blocking accepts: major or
	// critical.
	Majors int `json:"majors,omitempty"`
	// Beads counts the beads it found them on.
	Beads int `json:"beads"`
	// Rounds counts the attempts after the first on beads where the class
	// carried a blocking finding: a class whose findings were all minor
	// burned no round of its own.
	Rounds int `json:"rounds"`
}

// UnclassifiedTitle is one finding title no class matched, with its count in
// each window.
type UnclassifiedTitle struct {
	// Title is empty for a finding the log kept with no title.
	Title   string `json:"title"`
	Current int    `json:"current"`
	Prior   int    `json:"prior"`
}

// Cluster counts records, the verdicts read from the review log, by class in
// the span's two windows. A record outside both windows counts nothing.
func Cluster(records []land.ReviewRecord, sp Span) Report {
	cur, pri := newWindowTally(), newWindowTally()
	for _, rec := range records {
		var t *windowTally
		switch {
		case sp.Current.holds(rec.At):
			t = cur
		case sp.Prior.holds(rec.At):
			t = pri
		default:
			continue
		}
		t.add(rec)
	}
	rep := Report{
		Days:         sp.Days,
		Window:       cur.window(sp.Current),
		Prior:        pri.window(sp.Prior),
		Classes:      make([]ClassRow, 0, len(classes)),
		Unclassified: unclassifiedTitles(cur, pri),
	}
	for _, c := range classes {
		rep.Classes = append(rep.Classes, ClassRow{
			ID: c.ID, Name: c.Name, Rule: c.Rule, NoSeatAction: c.NoSeatAction,
			Current: cur.counts(c.ID), Prior: pri.counts(c.ID),
			ExampleBeads: cur.examples(c.ID),
		})
	}
	for _, omClass := range omClassOrder {
		id := omClassRowID(omClass)
		current, prior := cur.counts(id), pri.counts(id)
		if current == (ClassCounts{}) && prior == (ClassCounts{}) {
			continue
		}
		rep.Classes = append(rep.Classes, ClassRow{
			ID: id, Name: omClassRowName(omClass), Rule: 0, NoRow: true,
			Current: current, Prior: prior, ExampleBeads: cur.examples(id),
		})
	}
	return rep
}

type classTally struct {
	findings      int
	majors        int
	beads         map[string]struct{}
	blockingBeads map[string]struct{}
}

type windowTally struct {
	verdicts      int
	noFindingText int
	classes       map[string]*classTally
	unclassified  map[string]int
	// attempts is each bead's highest attempt in the window, so the rounds a
	// class burned are the attempts past the first on the beads it blocked.
	attempts map[string]int
}

func newWindowTally() *windowTally {
	return &windowTally{
		classes:      map[string]*classTally{},
		unclassified: map[string]int{},
		attempts:     map[string]int{},
	}
}

func (w *windowTally) add(rec land.ReviewRecord) {
	w.verdicts++
	if rec.Attempt > w.attempts[rec.BeadID] {
		w.attempts[rec.BeadID] = rec.Attempt
	}
	// A record written before the log kept finding text names no finding, so
	// it can be counted for its verdict and for nothing else.
	if len(rec.FindingText) == 0 {
		w.noFindingText++
		return
	}
	for _, f := range rec.FindingText {
		id := Classify(f)
		if id == Unclassified {
			if !slices.Contains(omClassOrder, f.Class) {
				w.unclassified[strings.TrimSpace(f.Title)]++
				continue
			}
			id = omClassRowID(f.Class)
		}
		t := w.class(id)
		t.findings++
		t.beads[rec.BeadID] = struct{}{}
		if blocking(f.Severity) {
			t.majors++
			t.blockingBeads[rec.BeadID] = struct{}{}
		}
	}
}

func (w *windowTally) class(id string) *classTally {
	t := w.classes[id]
	if t == nil {
		t = &classTally{beads: map[string]struct{}{}, blockingBeads: map[string]struct{}{}}
		w.classes[id] = t
	}
	return t
}

func (w *windowTally) counts(id string) ClassCounts {
	t := w.classes[id]
	if t == nil {
		return ClassCounts{}
	}
	rounds := 0
	for bead := range t.blockingBeads {
		if burned := w.attempts[bead] - 1; burned > 0 {
			rounds += burned
		}
	}
	return ClassCounts{Findings: t.findings, Majors: t.majors, Beads: len(t.beads), Rounds: rounds}
}

// examples returns the first ExampleBeadLimit bead ids, sorted, that carry a
// finding of the class in the window.
func (w *windowTally) examples(id string) []string {
	t := w.classes[id]
	if t == nil {
		return nil
	}
	ids := make([]string, 0, len(t.beads))
	for bead := range t.beads {
		ids = append(ids, bead)
	}
	sort.Strings(ids)
	if len(ids) > ExampleBeadLimit {
		ids = ids[:ExampleBeadLimit]
	}
	return ids
}

func (w *windowTally) window(b Bounds) Window {
	return Window{
		First:         b.Start.Format(land.OmStatsDayLayout),
		Last:          b.End.AddDate(0, 0, -1).Format(land.OmStatsDayLayout),
		Verdicts:      w.verdicts,
		NoFindingText: w.noFindingText,
	}
}

// Classify returns the id of the first class f matches by keyword and by its om
// class, or Unclassified. A finding with no om class matches by its words
// alone; one whose class is not in a row's OmClasses passes that row over, so a
// later row may still take it. A class matching no row's set is never treated
// as an empty class.
func Classify(f land.ReviewFindingText) string {
	if f.Class == "" {
		return ClassifyWords(f)
	}
	title, claim := strings.ToLower(f.Title), strings.ToLower(f.Claim)
	for _, c := range classes {
		if !slices.Contains(c.OmClasses, f.Class) {
			continue
		}
		if matchesAny(c.Title, title) || matchesAny(c.Claim, claim) {
			return c.ID
		}
	}
	return Unclassified
}

// ClassifyWords returns the id of the first class f's title or claim matches by
// keyword, or Unclassified, reading the words alone and not f.Class.
func ClassifyWords(f land.ReviewFindingText) string {
	title, claim := strings.ToLower(f.Title), strings.ToLower(f.Claim)
	for _, c := range classes {
		if matchesAny(c.Title, title) || matchesAny(c.Claim, claim) {
			return c.ID
		}
	}
	return Unclassified
}

func matchesAny(keywords []string, text string) bool {
	for _, keyword := range keywords {
		if strings.Contains(text, keyword) {
			return true
		}
	}
	return false
}

// blocking reports whether severity is one om refuses a landing for, padded or
// shifted in case as om writes it.
func blocking(severity string) bool {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical", "major":
		return true
	}
	return false
}

// unclassifiedTitles lists every title no class matched, most frequent first.
func unclassifiedTitles(cur, pri *windowTally) []UnclassifiedTitle {
	titles := make([]string, 0, len(cur.unclassified)+len(pri.unclassified))
	seen := map[string]bool{}
	for _, t := range []map[string]int{cur.unclassified, pri.unclassified} {
		for title := range t {
			if !seen[title] {
				seen[title] = true
				titles = append(titles, title)
			}
		}
	}
	out := make([]UnclassifiedTitle, 0, len(titles))
	for _, title := range titles {
		out = append(out, UnclassifiedTitle{
			Title:   title,
			Current: cur.unclassified[title],
			Prior:   pri.unclassified[title],
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Current != out[j].Current {
			return out[i].Current > out[j].Current
		}
		if out[i].Prior != out[j].Prior {
			return out[i].Prior > out[j].Prior
		}
		return out[i].Title < out[j].Title
	})
	return out
}
