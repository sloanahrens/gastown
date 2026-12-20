package dashboard

import (
	"strings"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// Executive is the dashboard's copy of the weekly people-eater report. Its text
// is model output, so every string is flattened and cut to its rune cap here.
type Executive struct {
	Month           string      `json:"month"`
	CommittedMicros int64       `json:"committed_micros"`
	CapMicros       int64       `json:"cap_micros"`
	Percent         int         `json:"percent"`
	Note            string      `json:"note,omitempty"`
	DraftWeek       string      `json:"draft_week"`
	Drafts          []ExecDraft `json:"drafts"`
	ScoreWeek       string      `json:"score_week"`
	Ideas           []ExecIdea  `json:"ideas"`
	Held            []ExecCard  `json:"held"`
	Approved        int         `json:"approved"`
	Rejected        int         `json:"rejected"`
}

type ExecDraft struct {
	Platform string `json:"platform"`
	Text     string `json:"text"`
	Source   string `json:"source"`
}

type ExecIdea struct {
	Title string `json:"title"`
	Lean  string `json:"lean"`
	Err   string `json:"err"`
}

type ExecCard struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// NewExecutive copies w, keeping its first 10 drafts, 10 ideas and 20 held cards.
// A report with no positive cap has no percent, so it is the unknown view.
func NewExecutive(w peopleeater.Weekly) *Executive {
	if w.CapMicros <= 0 {
		return UnknownExecutive("no positive cap in the weekly report")
	}
	e := &Executive{Month: execText(w.Month, 16), CommittedMicros: w.CommittedMicros, CapMicros: w.CapMicros,
		Percent: execPercent(w.CommittedMicros, w.CapMicros), DraftWeek: execText(w.Drafts.Week, 16),
		ScoreWeek: execText(w.Scores.Week, 16), Approved: w.Cards.Approved, Rejected: w.Cards.Rejected,
		Drafts: []ExecDraft{}, Ideas: []ExecIdea{}, Held: []ExecCard{}}
	for _, d := range w.Drafts.Drafts[:min(len(w.Drafts.Drafts), 10)] {
		e.Drafts = append(e.Drafts, ExecDraft{execText(d.Platform, 16), execText(d.Text, 600), execText(d.Source, 40)})
	}
	for _, it := range w.Scores.Ideas[:min(len(w.Scores.Ideas), 10)] {
		idea := ExecIdea{Title: execText(it.Idea.Title, 120), Err: execText(it.Err, 80)}
		if it.Sheet != nil {
			idea.Lean = execLean(it.Sheet.Lean)
		}
		e.Ideas = append(e.Ideas, idea)
	}
	for _, c := range w.Cards.Held[:min(len(w.Cards.Held), 20)] {
		e.Held = append(e.Held, ExecCard{execText(c.ID, 40), execText(c.Text, 600)})
	}
	return e
}

// UnknownExecutive is the view of a report that could not be read: only its note,
// cut to 120 runes, so the page never draws a zero spend.
func UnknownExecutive(note string) *Executive {
	return &Executive{Note: execText(note, 120)}
}

// execText replaces each control character with a space, trims the ends and cuts
// the result to n runes, so a cut never splits a character.
func execText(s string, n int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s))
	if runes := []rune(s); len(runes) > n {
		return string(runes[:n])
	}
	return s
}

// execLean is the lean when it is try, park or kill, and empty otherwise.
func execLean(s string) string {
	if lean := execText(s, 8); lean == "try" || lean == "park" || lean == "kill" {
		return lean
	}
	return ""
}

// execPercent is committed over cap, rounded down, and kept within 0 to 100.
func execPercent(committed, capMicros int64) int {
	return int(min(max(committed, 0), capMicros) * 100 / capMicros)
}
