package land

import (
	"fmt"
	"sort"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/specdispatch"
)

// The openers a decision comment may use. Each is matched case-sensitively at
// the start of the comment's trimmed text. An opener grants nothing by itself:
// the author recorded on the comment is what entitles it (gt-0sztd).
const (
	// operatorDecisionOpener records the operator's decision.
	operatorDecisionOpener = "OPERATOR DECISION"
	overseerOpener         = "OVERSEER"
	rebuttalOpener         = "REBUTTAL:"
)

// legacyDecisionOpeners are the operator-decision openers an earlier release
// wrote. They stay accepted so a bead comment that carries one still counts;
// write operatorDecisionOpener in new comments (gt-ywuip).
var legacyDecisionOpeners = []string{"SLOAN DECISION"}

// beadBriefCap bounds BeadBrief in bytes, the room the work-item file gets
// before om truncates it.
const beadBriefCap = 16 << 10

// beadBriefDecisionFloor is the room BeadBrief keeps for the newest decision
// comment when the description's sections would fill the cap: the decision the
// next round must weigh outranks prose the reviewer can read in the description.
const beadBriefDecisionFloor = 4 << 10

const (
	beadBriefTitle            = "# Work item\n"
	beadBriefDecisionsHeading = "\n## Decision comments\n\n"
)

// beadBriefCutLine ends the description part of a brief the cap cut.
const beadBriefCutLine = "[brief cut here at the size cap: the rest of the description is not shown]"

// beadBriefSections are the description sections the brief carries, in the
// order it carries them rather than the order the author wrote them.
var beadBriefSections = []string{"Goal", "Constraints", "Out of scope", "Gate"}

// decisionMarker is one opener a decision comment may use, with the author
// entitled to write it.
type decisionMarker struct {
	opener   string
	entitled func(author string, op *config.OperatorConfig) bool
}

// decisionMarkers is every comment the brief carries. Entitlement comes from
// the comment's Author field and nowhere else: an opener selects a comment only
// when that field is an identity entitled to the opener, since any commenter
// can type an opener (gt-0sztd). ACCEPTED-RISK: is acceptedRiskMarker, the
// opener criteria.go defines, read here with the same allowlist the
// accepted-risk context file uses.
var decisionMarkers = func() []decisionMarker {
	markers := []decisionMarker{
		{operatorDecisionOpener, isOperatorAuthor},
	}
	for _, opener := range legacyDecisionOpeners {
		markers = append(markers, decisionMarker{opener, isOperatorAuthor})
	}
	return append(markers,
		decisionMarker{acceptedRiskMarker, isAcceptedRiskAuthor},
		decisionMarker{overseerOpener, isOverseerAuthor},
		decisionMarker{rebuttalOpener, anyAuthor},
	)
}()

// BeadBrief renders the work-item file om reads at landing (gt-0sztd): Goal,
// Constraints, Out of scope and Gate, then every other non-empty section in
// description order as written except Acceptance, Size and Decision comments,
// then decision comments oldest first under a line naming the author who wrote it.
//
// A section the description lacks or leaves empty is omitted, and a "## " line
// inside a section body is demoted to "### " so the body cannot open a section
// the description never had. The text is capped at beadBriefCap bytes by
// dropping the oldest comment first; the newest is kept even when the sections
// must be cut to make room for it, and cut to fit when it alone outgrows the
// cap. The description part is cut from the end and ends with beadBriefCutLine
// whenever the cap cuts it; the cut lands on a rune boundary, so the file is
// valid UTF-8. A
// description with no sections and a bead with no qualifying comment leave the
// title alone.
//
// An attribution line is built only from the comment's Author and date fields.
// A comment's text is quoted line by line under it (quoteBody), so no line a
// commenter wrote can open a line that reads as an attribution of its own.
// op is the operator identities the town settings name: a comment is the
// operator's decision only when its Author matches one of them, so a town
// that has not set operator.names entitles no operator decision (gt-ywuip).
func BeadBrief(description string, comments []beads.Comment, op *config.OperatorConfig) string {
	head := beadBriefHead(description)
	entries := beadBriefDecisionEntries(comments, op)
	if len(entries) == 0 {
		return cutBriefHead(head, beadBriefCap)
	}
	if room := beadBriefCap - beadBriefDecisionFloor; len(head) > room {
		head = cutBriefHead(head, room)
	}
	// One byte stays for the trailing newline, so the file ends on a line.
	budget := beadBriefCap - len(head) - len(beadBriefDecisionsHeading) - 1
	if budget < 0 {
		budget = 0
	}
	// No heading for a list that fits no comment: an empty heading reads as a
	// section with nothing in it.
	kept := capEntries(entries, budget)
	if kept == "" {
		return head
	}
	return head + beadBriefDecisionsHeading + kept + "\n"
}

// WriteBeadBrief writes BeadBrief's text to a 0600 temp file named
// om-brief-*.txt in dir and returns its path; the caller removes it after the
// review (gt-0sztd). The lander passes it to om as --bead-file (gt-3l5qy),
// which is why nothing in this bead calls it: the wiring is gt-3l5qy's, and
// deleting the writer would leave that bead to rebuild it.
func WriteBeadBrief(dir, description string, comments []beads.Comment, op *config.OperatorConfig) (string, error) {
	return writeTemp(dir, "om-brief-*.txt", []byte(BeadBrief(description, comments, op)))
}

// beadBriefHead renders the title and the sections the description carries: the
// four beadBriefSections in their own order with the canonical heading
// spelling, then every other non-empty section in description order headed as
// the author wrote it.
func beadBriefHead(description string) string {
	sections := specdispatch.Sections(description)
	names := append(append([]string{}, beadBriefSections...), specdispatch.SectionNames(description)...)
	var b strings.Builder
	b.WriteString(beadBriefTitle)
	carried := map[string]bool{}
	for _, name := range names {
		key := strings.ToLower(name)
		if carried[key] || beadBriefOmitted[key] {
			continue
		}
		carried[key] = true
		body := sections[key]
		if body == "" {
			continue
		}
		fmt.Fprintf(&b, "\n## %s\n\n%s\n", name, quoteBody(demoteSectionHeadings(body)))
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

// beadBriefOmitted are the lower-case section names beyond the four the brief
// never carries: om reads Acceptance from the criteria file, Size is not review
// input, and Decision comments must not forge the decisions block.
var beadBriefOmitted = map[string]bool{"acceptance": true, "size": true, "decision comments": true}

// cutBriefHead cuts the description part of a brief to at most n bytes, ending
// it with beadBriefCutLine when it does not fit; a brief that fits is returned
// unchanged.
func cutBriefHead(head string, n int) string {
	if len(head) <= n {
		return head
	}
	keep := max(n-len(beadBriefCutLine)-2, 0)
	return strings.TrimRight(cutToBytes(head, keep), "\n") + "\n" + beadBriefCutLine + "\n"
}

// demoteSectionHeadings moves any "## " line in a section body down to "### ",
// so the body cannot open a section of its own. A body reaches here with such a
// line as example text, from a fenced code block specdispatch.Sections keeps
// whole; in the brief it stays text too (gt-0sztd).
func demoteSectionHeadings(body string) string {
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		code := strings.TrimLeft(line, " \t")
		if !opensSectionHeading(code) {
			continue
		}
		lines[i] = line[:len(line)-len(code)] + "#" + code
	}
	return strings.Join(lines, "\n")
}

// opensSectionHeading reports whether line opens with a second-level heading
// marker: two hashes, then a space or a tab.
func opensSectionHeading(line string) bool {
	rest, ok := strings.CutPrefix(line, "##")
	return ok && (rest == "" || strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "\t"))
}

// beadBriefDecisionEntries returns the decision comments oldest first, each
// rendered by beadBriefDecisionEntry. When any date does not parse the list's
// own order stands, since no date can say where that comment belongs — the rule
// acceptedRiskComments uses.
func beadBriefDecisionEntries(comments []beads.Comment, op *config.OperatorConfig) []string {
	type decision struct {
		text string
		at   int64
	}
	kept := make([]decision, 0, len(comments))
	dated := true
	for _, c := range comments {
		text := strings.TrimSpace(c.Text)
		marker, ok := decisionMarkerFor(text, c.Author, op)
		if !ok {
			continue
		}
		at, parsed := commentTime(c.CreatedAt)
		dated = dated && parsed
		kept = append(kept, decision{text: beadBriefDecisionEntry(marker, c), at: at})
	}
	if dated {
		sort.SliceStable(kept, func(i, j int) bool { return kept[i].at < kept[j].at })
	}
	entries := make([]string, len(kept))
	for i, d := range kept {
		entries[i] = d.text
	}
	return entries
}

// decisionMarkerFor returns the opener text starts with when its author is
// entitled to that opener.
func decisionMarkerFor(text, author string, op *config.OperatorConfig) (string, bool) {
	for _, m := range decisionMarkers {
		if strings.HasPrefix(text, m.opener) && m.entitled(author, op) {
			return m.opener, true
		}
	}
	return "", false
}

// beadBriefDecisionEntry renders one comment under the line that attributes it:
// om weighs a named author's decision, and an assertion with no one behind it is
// not a decision to weigh. The line is built from the Author and date fields
// alone, and the text is quoted beneath it, so a body that embeds an
// attribution header of its own stays body (gt-0sztd).
func beadBriefDecisionEntry(marker string, c beads.Comment) string {
	date := headerField(c.CreatedAt)
	if date == "" {
		date = "an unrecorded date"
	}
	author := headerField(c.Author)
	if author == "" {
		author = "unknown author"
	}
	return fmt.Sprintf("[%s from %s, %s]\n%s", marker, author, date, quoteBody(strings.TrimSpace(c.Text)))
}

// quoteBody puts every line of a comment's text under a ">" marker, so a line
// that would read as an attribution header is quoted instead: the header om
// weighs is the one the code wrote from Author and date, never text the
// commenter supplied (gt-0sztd).
func quoteBody(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			lines[i] = ">"
			continue
		}
		lines[i] = "> " + line
	}
	return strings.Join(lines, "\n")
}

// isOperatorAuthor reports whether author is one of the operator identities the
// town settings name (operator.names). With none configured no author matches,
// which is deliberate: an install that has not set the setting entitles nobody
// (gt-ywuip).
func isOperatorAuthor(author string, op *config.OperatorConfig) bool {
	return op.Matches(author)
}

// isOverseerAuthor reports whether author is the town's overseer, the identity
// that writes OVERSEER comments.
func isOverseerAuthor(author string, _ *config.OperatorConfig) bool {
	return strings.TrimSpace(author) == "town/crew/overseer"
}

// anyAuthor entitles every author. A rebuttal is the work's own answer and
// claims no authority a reviewer must accept: the brief carries it with its
// author named so om checks the claim against the diff, which is why it is not
// gated like the three decision openers.
func anyAuthor(string, *config.OperatorConfig) bool { return true }
