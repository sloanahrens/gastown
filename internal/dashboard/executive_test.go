package dashboard

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

func TestNewExecutive(t *testing.T) {
	t.Parallel()
	x := func(n int) string { return strings.Repeat("x", n) }
	cases := []struct {
		name  string
		got   *Executive
		check func(e *Executive) bool
	}{
		{"a full report copies the month, spend and counts", NewExecutive(peopleeater.Weekly{Month: "2026-12", CommittedMicros: 20_000_000, CapMicros: 50_000_000, Cards: peopleeater.WeeklyCards{Approved: 3, Rejected: 2}}),
			func(e *Executive) bool {
				return e.Month == "2026-12" && e.CommittedMicros == 20_000_000 && e.CapMicros == 50_000_000 && e.Percent == 40 && e.Approved == 3 && e.Rejected == 2
			}},
		{"a spend over the cap reads as 100", NewExecutive(peopleeater.Weekly{CommittedMicros: 60_000_000, CapMicros: 50_000_000}),
			func(e *Executive) bool { return e.Percent == 100 }},
		{"a draft is flattened and cut to 600 runes, markup is kept, and a lean outside try, park and kill is empty",
			NewExecutive(peopleeater.Weekly{Drafts: peopleeater.WeeklyDrafts{Drafts: []peopleeater.WeeklyDraft{{Text: "a\nb\x01" + x(700)}, {Text: "<b>x</b>"}}},
				Scores: peopleeater.WeeklyScores{Ideas: []peopleeater.WeeklyIdea{{Sheet: &peopleeater.WeeklySheet{Lean: "maybe"}}, {Sheet: &peopleeater.WeeklySheet{Lean: "try"}}}}}),
			func(e *Executive) bool {
				return e.Drafts[0].Text == "a b "+x(596) && e.Drafts[1].Text == "<b>x</b>" && e.Ideas[0].Lean == "" && e.Ideas[1].Lean == "try"
			}},
		{"12 drafts, 12 ideas and 25 held cards are cut to 10, 10 and 20", NewExecutive(peopleeater.Weekly{Drafts: peopleeater.WeeklyDrafts{Drafts: make([]peopleeater.WeeklyDraft, 12)},
			Scores: peopleeater.WeeklyScores{Ideas: make([]peopleeater.WeeklyIdea, 12)}, Cards: peopleeater.WeeklyCards{Held: make([]peopleeater.WeeklyCard, 25)}}),
			func(e *Executive) bool { return len(e.Drafts) == 10 && len(e.Ideas) == 10 && len(e.Held) == 20 }},
		{"month, platform, source, title, error and card id are cut to their caps in runes", NewExecutive(peopleeater.Weekly{Month: x(40),
			Drafts: peopleeater.WeeklyDrafts{Drafts: []peopleeater.WeeklyDraft{{Platform: x(30), Source: x(50)}}},
			Scores: peopleeater.WeeklyScores{Ideas: []peopleeater.WeeklyIdea{{Idea: peopleeater.WeeklyIdeaText{Title: x(130)}, Err: x(100)}}},
			Cards:  peopleeater.WeeklyCards{Held: []peopleeater.WeeklyCard{{ID: x(50)}}}}),
			func(e *Executive) bool {
				got := []int{utf8.RuneCountInString(e.Month), utf8.RuneCountInString(e.Drafts[0].Platform), utf8.RuneCountInString(e.Drafts[0].Source),
					utf8.RuneCountInString(e.Ideas[0].Title), utf8.RuneCountInString(e.Ideas[0].Err), utf8.RuneCountInString(e.Held[0].ID)}
				return slices.Equal(got, []int{16, 16, 40, 120, 80, 40})
			}},
		{"UnknownExecutive keeps only a note cut to 120 runes", UnknownExecutive(" \n" + x(200)),
			func(e *Executive) bool {
				return e.Note == x(120) && e.CommittedMicros == 0 && e.Percent == 0 && e.Drafts == nil
			}},
		{"a report with no positive cap is unknown, not a zero spend", NewExecutive(peopleeater.Weekly{CommittedMicros: 20_000_000}),
			func(e *Executive) bool { return e.Note != "" && e.CommittedMicros == 0 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !tc.check(tc.got) {
				t.Errorf("%+v does not hold what the case asserts", *tc.got)
			}
		})
	}
}
