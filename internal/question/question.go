// Package question is the overseer's question convention: a bead in the town
// database under the overseer-question label, whose description carries
// "## Question", "## Recommended answer", "## Held work" and "## Facts"
// sections and whose comments carry the conversation. The overseer asks with
// gt ask, the operator answers with gt answer, and three readers share the
// one parse: gt questions, the dashboard's Attention panel and the daemon's
// question collector.
package question

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/steveyegge/gastown/internal/beads"
)

const (
	// Label is the label a question is filed under.
	Label = "overseer-question"
	// Statuses are the statuses a question can still be answered in.
	Statuses = "open,in_progress,blocked"

	// OverseerPrefix marks a comment as the overseer's own. Bead authors are the
	// git committer for both, so the prefix tells the overseer's note from the
	// operator's reply.
	OverseerPrefix = "[overseer]"

	// FieldMax caps a parsed field in runes. The description is the
	// overseer's own text and a reader has to draw it whatever it holds; the
	// cap bounds a pane a runaway description would otherwise fill.
	FieldMax = 1000

	// TitleMax is the longest title gt ask files.
	TitleMax = 120

	// Priority is the priority gt ask files a question at when it is given
	// none: bd's middle, so a question that says nothing else queues with
	// ordinary work.
	Priority = 2

	// EffortQuick and EffortSession are the effort tags gt ask writes: a
	// question answerable from one glance, and one that wants a sitting.
	EffortQuick   = "quick"
	EffortSession = "session"

	// EffortPrefix leads the label an effort tag is written as, so the tag
	// rides the bead's own labels and needs no new store.
	EffortPrefix = "effort:"

	// AnsweredAtKey is the bead metadata key gt answer sets to the RFC 3339
	// UTC time it recorded the operator's answer; the answered rule reads it
	// instead of guessing from comment text.
	AnsweredAtKey = "answered_at"
)

// The description's section headings, as the parse keys them (lowercased).
const (
	HeadingQuestion    = "question"
	HeadingRecommended = "recommended answer"
	HeadingHeld        = "held work"
	HeadingFacts       = "facts"
)

// ListOptions is the query every reader asks for: every question still open,
// whatever its priority and however many there are. Priority is the no-filter
// sentinel -1 rather than the zero value, which bd reads as a P0-only filter.
var ListOptions = beads.ListOptions{
	Label:    Label,
	Status:   Statuses,
	Priority: -1,
	Limit:    0,
}

// beadID matches a bead id: a lowercase prefix, a hyphen, then the id's runs of
// lowercase letters, digits, dots and hyphens. "gt-cr62m", "hq-cv-abc" and
// "gt-wisp-590yk" are ids; a word of the section's prose is not.
var beadID = regexp.MustCompile(`^[a-z][a-z0-9]*-[a-z0-9][a-z0-9.-]*$`)

// IsBeadID reports whether s has the shape of a bead id.
func IsBeadID(s string) bool { return beadID.MatchString(s) }

// EffortLabel is the label an effort tag is written as, and "" for no tag.
func EffortLabel(effort string) string {
	if effort == "" {
		return ""
	}
	return EffortPrefix + effort
}

// EffortOf reads a question's effort tag off its labels, and "" when it carries
// none. The tag is returned as written: a reader that second-guessed a
// hand-added label would hide the operator's own note instead of showing it.
func EffortOf(labels []string) string {
	for _, l := range labels {
		if tag, ok := strings.CutPrefix(l, EffortPrefix); ok && tag != "" {
			return tag
		}
	}
	return ""
}

// Fields are the parts of a question bead a reader draws.
type Fields struct {
	Title string
	// Question and Recommended are the ## Question and ## Recommended answer
	// sections, each as one line, or empty when the description lacks them.
	Question    string
	Recommended string
	// Held are the bead ids the ## Held work section names.
	Held []string
	// Malformed marks a description without both sections a reader needs.
	Malformed bool
}

// Parse reads one listed bead: the title, the sections of its description, and
// whether that description is shaped the way a reader needs.
func Parse(issue *beads.Issue) Fields {
	sections := Sections(issue.Description)
	q := Field(sections[HeadingQuestion])
	r := Field(sections[HeadingRecommended])
	return Fields{
		Title:       Field(issue.Title),
		Question:    q,
		Recommended: r,
		Held:        HeldIDs(sections[HeadingHeld]),
		Malformed:   q == "" || r == "",
	}
}

// Answered reports whether the operator has answered since the overseer's
// newest note, so the overseer is to act on it. The reply is a person's comment
// without the prefix, or the answered_at record gt answer sets, strictly after
// that note; with no note, any reply counts even when its time does not parse.
// An agent's comment counts for nothing.
func Answered(issue *beads.Issue, comments []beads.Comment) bool {
	var since time.Time // the newest overseer note's time, zero when there is none
	noted := false
	for _, c := range comments {
		if !strings.HasPrefix(c.Text, OverseerPrefix) {
			continue
		}
		noted = true
		if at := commentTime(c); at.After(since) {
			since = at
		}
	}
	return OperatorReplied(issue, comments, since, noted)
}

// OperatorReplied reports whether the operator has replied to issue with a
// person's comment without the overseer prefix or the answered_at record gt
// answer sets, counting only replies strictly after noteAt when hasNote is set;
// with no note any reply counts, even one whose time does not parse.
func OperatorReplied(issue *beads.Issue, comments []beads.Comment, noteAt time.Time, hasNote bool) bool {
	for _, c := range comments {
		if isPerson(c.Author) && !strings.HasPrefix(c.Text, OverseerPrefix) && (!hasNote || commentTime(c).After(noteAt)) {
			return true
		}
	}
	at, ok := answeredAt(issue)
	return ok && (!hasNote || at.After(noteAt))
}

// commentTime is a comment's time, the zero time when it does not parse.
func commentTime(c beads.Comment) time.Time {
	at, _ := time.Parse(time.RFC3339, c.CreatedAt)
	return at
}

// isPerson reports whether an author is a person: an agent's author is a path
// with a "/", the daemon writes as "daemon", and an empty author names no one.
func isPerson(author string) bool {
	return author != "" && !strings.Contains(author, "/") && author != "daemon"
}

// answeredAt reads the answered_at record, false when it is absent or unparsed.
// Each key decodes on its own, so a sibling key that is not a string does not
// hide the record.
func answeredAt(issue *beads.Issue) (time.Time, bool) {
	var meta map[string]json.RawMessage
	if issue == nil || json.Unmarshal(issue.Metadata, &meta) != nil {
		return time.Time{}, false
	}
	var s string
	if json.Unmarshal(meta[AnsweredAtKey], &s) != nil {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, s)
	return at, err == nil
}

// AskedAt is when a question bead was created, and the zero time for a bead
// whose creation time does not parse.
func AskedAt(issue *beads.Issue) time.Time {
	at, _ := time.Parse(time.RFC3339, issue.CreatedAt)
	return at
}

// AgeSec is how long ago a question was asked, nil for a bead that records no
// time it can be measured from: an age of zero would read as "asked just now".
func AgeSec(now, askedAt time.Time) *int64 {
	if askedAt.IsZero() {
		return nil
	}
	d := now.Sub(askedAt)
	if d < 0 {
		d = 0
	}
	sec := int64(d / time.Second)
	return &sec
}

// Sections reads a description's "## Heading" sections, keyed by the
// lowercased heading so a differently capitalised one still parses. A
// description the overseer's tool did not shape yields whatever headings it
// does carry.
func Sections(description string) map[string]string {
	out := map[string]string{}
	heading := ""
	var body []string
	flush := func() {
		if heading != "" {
			out[heading] = strings.Join(body, "\n")
		}
		body = nil
	}
	for _, line := range strings.Split(description, "\n") {
		if name, ok := headingName(line); ok {
			flush()
			heading = name
			continue
		}
		if heading != "" {
			body = append(body, line)
		}
	}
	flush()
	return out
}

// headingName reads a "## Question" line as its heading name, lowercased. A
// line with more than two hashes is a deeper heading the description does not
// define, so it is body text.
func headingName(line string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), "##")
	if !ok || strings.HasPrefix(rest, "#") {
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(rest)), true
}

// Field is one parsed field as a reader draws it: one line, with every control
// and invisible format character gone — the dashboard writes these fields with
// textContent, and a rune that reorders what the operator reads is as much a
// hazard as a tag — and capped at FieldMax runes.
func Field(s string) string {
	flat := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	return CapRunes(strings.Join(strings.Fields(flat), " "), FieldMax)
}

// HeldIDs are the bead ids a ## Held work section names. gt ask writes one id
// per "- " line and may append an annotation after it, so a bullet line yields
// its first token only: the annotation is prose, and its hyphenated words
// ("follow-up", "re-run") match the id shape. A bullet whose first token is
// "none" or "stub:" names no bead. A line that is not a bullet is free prose
// from a hand-written description; its tokens are kept when shaped like an id.
// Either way an id a reader draws is one the operator can paste into bd.
func HeldIDs(body string) []string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "- "); ok {
			if first := strings.Fields(rest); len(first) > 0 {
				if id := strings.Trim(first[0], "._-,;:"); IsBeadID(id) {
					out = append(out, id)
				}
			}
			continue
		}
		for _, token := range strings.FieldsFunc(line, func(r rune) bool {
			return !(unicode.IsLower(r) || unicode.IsDigit(r) || r == '-' || r == '.' || r == '_')
		}) {
			token = strings.Trim(token, "._-")
			if IsBeadID(token) {
				out = append(out, token)
			}
		}
	}
	return out
}

// CapRunes truncates s to n runes. A cap on bytes would cut a multi-byte rune
// in half and hand the page an invalid one.
func CapRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
