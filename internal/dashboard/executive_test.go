package dashboard

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

func execEq(t *testing.T, name string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %#v; want %#v", name, got, want)
	}
}
func execJSON(t *testing.T, e *Executive) string {
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal executive: %v", err)
	}
	return string(b)
}
func TestNewExecutive(t *testing.T) {
	t.Parallel()
	x := func(n int) string { return strings.Repeat("x", n) }
	cases := []struct {
		name  string
		got   *Executive
		want  *Executive
		json  string
		check func(t *testing.T, e *Executive)
	}{
		{"a full report copies the month, spend and counts", NewExecutive(peopleeater.Weekly{Month: "2026-12", CommittedMicros: 20_000_000, CapMicros: 50_000_000, Cards: peopleeater.WeeklyCards{Approved: 3, Rejected: 2}}),
			&Executive{Month: "2026-12", CommittedMicros: 20_000_000, CapMicros: 50_000_000, Percent: 40, Drafts: []ExecDraft{}, Ideas: []ExecIdea{}, Held: []ExecCard{}, Approved: 3, Rejected: 2}, "", nil},
		{"a spend over the cap reads as 100", NewExecutive(peopleeater.Weekly{CommittedMicros: 60_000_000, CapMicros: 50_000_000}),
			&Executive{CommittedMicros: 60_000_000, CapMicros: 50_000_000, Percent: 100, Drafts: []ExecDraft{}, Ideas: []ExecIdea{}, Held: []ExecCard{}}, "", nil},
		{"a draft is flattened and cut to 600 runes, markup is kept, and a lean outside try, park and kill is empty", NewExecutive(peopleeater.Weekly{CapMicros: 50_000_000, Drafts: peopleeater.WeeklyDrafts{Drafts: []peopleeater.WeeklyDraft{{Text: "a\nb\x01" + x(700)}, {Text: "<b>x</b>"}}},
			Scores: peopleeater.WeeklyScores{Ideas: []peopleeater.WeeklyIdea{{Sheet: &peopleeater.WeeklySheet{Lean: "maybe"}}, {Sheet: &peopleeater.WeeklySheet{Lean: "try"}}}}}),
			&Executive{CapMicros: 50_000_000, Drafts: []ExecDraft{{Text: "a b " + x(596)}, {Text: "<b>x</b>"}}, Ideas: []ExecIdea{{}, {Lean: "try"}}, Held: []ExecCard{}}, "", nil},
		{"12 drafts, 12 ideas and 25 held cards are cut to 10, 10 and 20", NewExecutive(peopleeater.Weekly{CapMicros: 50_000_000, Drafts: peopleeater.WeeklyDrafts{Drafts: make([]peopleeater.WeeklyDraft, 12)},
			Scores: peopleeater.WeeklyScores{Ideas: make([]peopleeater.WeeklyIdea, 12)}, Cards: peopleeater.WeeklyCards{Held: make([]peopleeater.WeeklyCard, 25)}}),
			&Executive{CapMicros: 50_000_000, Drafts: make([]ExecDraft, 10), Ideas: make([]ExecIdea, 10), Held: make([]ExecCard, 20)}, "", nil},
		{"month, platform, source, title, error and card id are cut to their caps in runes", NewExecutive(peopleeater.Weekly{Month: x(40), CapMicros: 1,
			Drafts: peopleeater.WeeklyDrafts{Week: x(40), Drafts: []peopleeater.WeeklyDraft{{Platform: x(30), Source: x(50)}}},
			Scores: peopleeater.WeeklyScores{Week: x(40), Ideas: []peopleeater.WeeklyIdea{{Idea: peopleeater.WeeklyIdeaText{Title: x(130)}, Err: x(100)}}},
			Cards:  peopleeater.WeeklyCards{Held: []peopleeater.WeeklyCard{{ID: x(50)}}}}), nil, "",
			func(t *testing.T, e *Executive) {
				if len(e.Drafts) != 1 || len(e.Ideas) != 1 || len(e.Held) != 1 {
					t.Fatalf("capped fields kept %d drafts, %d ideas, %d held; want 1 each", len(e.Drafts), len(e.Ideas), len(e.Held))
				}
				execEq(t, "capped rune lengths", []int{utf8.RuneCountInString(e.Month), utf8.RuneCountInString(e.DraftWeek), utf8.RuneCountInString(e.Drafts[0].Platform), utf8.RuneCountInString(e.Drafts[0].Source), utf8.RuneCountInString(e.Ideas[0].Title), utf8.RuneCountInString(e.Ideas[0].Err), utf8.RuneCountInString(e.Held[0].ID)}, []int{16, 16, 16, 40, 120, 80, 40})
			}},
		{"UnknownExecutive keeps only a note cut to 120 runes", UnknownExecutive(" \n" + x(200)),
			&Executive{Note: x(120), Drafts: []ExecDraft{}, Ideas: []ExecIdea{}, Held: []ExecCard{}}, "", nil},
		{"UnknownExecutive encodes its empty lists as []", UnknownExecutive("x"),
			&Executive{Note: "x", Drafts: []ExecDraft{}, Ideas: []ExecIdea{}, Held: []ExecCard{}}, `{"month":"","committed_micros":0,"cap_micros":0,"percent":0,"note":"x","draft_week":"","drafts":[],"score_week":"","ideas":[],"held":[],"approved":0,"rejected":0}`, nil},
		{"a report with no drafts encodes its lists as []", NewExecutive(peopleeater.Weekly{Month: "2026-12", CapMicros: 1}),
			&Executive{Month: "2026-12", CapMicros: 1, Drafts: []ExecDraft{}, Ideas: []ExecIdea{}, Held: []ExecCard{}}, `{"month":"2026-12","committed_micros":0,"cap_micros":1,"percent":0,"draft_week":"","drafts":[],"score_week":"","ideas":[],"held":[],"approved":0,"rejected":0}`, nil},
		{"a report with a zero cap is unknown, not a zero spend", NewExecutive(peopleeater.Weekly{CommittedMicros: 20_000_000}),
			&Executive{Note: "no spend cap", Drafts: []ExecDraft{}, Ideas: []ExecIdea{}, Held: []ExecCard{}}, "", nil},
		{"a report with a negative cap is unknown, not a zero spend", NewExecutive(peopleeater.Weekly{CommittedMicros: 20_000_000, CapMicros: -1}),
			&Executive{Note: "no spend cap", Drafts: []ExecDraft{}, Ideas: []ExecIdea{}, Held: []ExecCard{}}, "", nil},
		{"half of a huge cap reads as 50 without overflow", NewExecutive(peopleeater.Weekly{CommittedMicros: 9223372036854775806 / 2, CapMicros: 9223372036854775806}),
			&Executive{CommittedMicros: 9223372036854775806 / 2, CapMicros: 9223372036854775806, Percent: 50, Drafts: []ExecDraft{}, Ideas: []ExecIdea{}, Held: []ExecCard{}}, "", nil},
		{"no committed spend against a huge cap reads as 0", NewExecutive(peopleeater.Weekly{CapMicros: 9223372036854775806}),
			&Executive{CapMicros: 9223372036854775806, Drafts: []ExecDraft{}, Ideas: []ExecIdea{}, Held: []ExecCard{}}, "", nil},
		{"a committed spend equal to a huge cap reads as 100", NewExecutive(peopleeater.Weekly{CommittedMicros: 9223372036854775806, CapMicros: 9223372036854775806}),
			&Executive{CommittedMicros: 9223372036854775806, CapMicros: 9223372036854775806, Percent: 100, Drafts: []ExecDraft{}, Ideas: []ExecIdea{}, Held: []ExecCard{}}, "", nil},
		{"a text with a C1 control and a right-to-left override replaces each with a space", NewExecutive(peopleeater.Weekly{CapMicros: 1, Drafts: peopleeater.WeeklyDrafts{Drafts: []peopleeater.WeeklyDraft{{Text: "a\u0085b" + string(rune(0x202e)) + "c"}}}}),
			&Executive{CapMicros: 1, Drafts: []ExecDraft{{Text: "a b c"}}, Ideas: []ExecIdea{}, Held: []ExecCard{}}, "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.want != nil {
				execEq(t, "view", tc.got, tc.want)
			}
			if tc.json != "" {
				execEq(t, "json", execJSON(t, tc.got), tc.json)
			}
			if tc.check != nil {
				tc.check(t, tc.got)
			}
		})
	}
}
