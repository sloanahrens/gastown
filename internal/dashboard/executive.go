package dashboard

import (
	"math/big"
	"strings"
	"time"
	"unicode"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

// Executive is the dashboard's copy of the weekly report, flattened and capped.
type Executive struct {
	// FetchedAt is when the daemon recorded the report; zero when the reader read none.
	FetchedAt       time.Time   `json:"fetched_at,omitzero"`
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

// ExecDraft is one flattened, capped draft.
type ExecDraft struct {
	Platform string `json:"platform"`
	Text     string `json:"text"`
	Source   string `json:"source"`
}

// ExecIdea is one flattened, capped scored idea.
type ExecIdea struct {
	Title string `json:"title"`
	Lean  string `json:"lean"`
	Err   string `json:"err"`
}

// ExecCard is one flattened, capped held card.
type ExecCard struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// NewExecutive copies w, keeping 10 drafts, 10 ideas and 20 held cards; no cap is unknown.
func NewExecutive(w peopleeater.Weekly) *Executive {
	if w.CapMicros <= 0 {
		return UnknownExecutive("no spend cap")
	}
	e := &Executive{Month: execText(w.Month, 16), CommittedMicros: w.CommittedMicros, CapMicros: w.CapMicros,
		Percent: execPercent(w.CommittedMicros, w.CapMicros), DraftWeek: execText(w.Drafts.Week, 16),
		ScoreWeek: execText(w.Scores.Week, 16), Approved: w.Cards.Approved, Rejected: w.Cards.Rejected, Drafts: []ExecDraft{}, Ideas: []ExecIdea{}, Held: []ExecCard{}}
	for _, d := range w.Drafts.Drafts[:min(len(w.Drafts.Drafts), 10)] {
		e.Drafts = append(e.Drafts, ExecDraft{execText(d.Platform, 16), execText(d.Text, 600), execText(d.Source, 40)})
	}
	for _, it := range w.Scores.Ideas[:min(len(w.Scores.Ideas), 10)] {
		idea := ExecIdea{Title: execText(it.Idea.Title, 120), Err: execText(it.Err, 80)}
		if it.Sheet != nil {
			if lean := execText(it.Sheet.Lean, 8); lean == "try" || lean == "park" || lean == "kill" {
				idea.Lean = lean
			}
		}
		e.Ideas = append(e.Ideas, idea)
	}
	for _, c := range w.Cards.Held[:min(len(w.Cards.Held), 20)] {
		e.Held = append(e.Held, ExecCard{execText(c.ID, 40), execText(c.Text, 600)})
	}
	return e
}

// UnknownExecutive is the view of an unreadable report: its note cut to 120 runes.
func UnknownExecutive(note string) *Executive {
	return &Executive{Note: execText(note, 120), Drafts: []ExecDraft{}, Ideas: []ExecIdea{}, Held: []ExecCard{}}
}

// execPercent is committed as a percent of capMicros, rounded down and clamped to 0 to 100; big.Int keeps committed*100 from overflowing.
func execPercent(committed, capMicros int64) int {
	switch {
	case committed <= 0:
		return 0
	case committed >= capMicros:
		return 100
	}
	return int(new(big.Int).Div(new(big.Int).Mul(big.NewInt(committed), big.NewInt(100)), big.NewInt(capMicros)).Int64())
}

// execText replaces each control or format character with a space and cuts to n runes.
func execText(s string, n int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s))
	if runes := []rune(s); len(runes) > n {
		return string(runes[:n])
	}
	return s
}
