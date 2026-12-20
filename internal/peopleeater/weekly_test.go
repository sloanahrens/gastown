package peopleeater

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseWeekly(t *testing.T) {
	t.Parallel()
	const full = `{"month":"2026-12","committed_micros":26000000,"cap_micros":50000000,"drafts":{"week":"2026-W51","drafts":[{"platform":"x","text":"draft text","source":"idea-1"}]},"scores":{"week":"2026-W51","ideas":[{"idea":{"Title":"Lean idea","Link":"https://example.test/lean"},"sheet":{"lean":"yes"},"error":""},{"idea":{"title":"Broken idea","link":"https://example.test/broken"},"error":"sheet missing"}]},"cards":{"held":[{"id":"c-1","kind":"spend","text":"hold for review"}],"approved":3,"rejected":1}}`
	fullWant := Weekly{Month: "2026-12", CommittedMicros: 26000000, CapMicros: 50000000, Drafts: WeeklyDrafts{Week: "2026-W51", Drafts: []WeeklyDraft{{Platform: "x", Text: "draft text", Source: "idea-1"}}},
		Scores: WeeklyScores{Week: "2026-W51", Ideas: []WeeklyIdea{{Idea: WeeklyIdeaText{Title: "Lean idea", Link: "https://example.test/lean"}, Sheet: &WeeklySheet{Lean: "yes"}},
			{Idea: WeeklyIdeaText{Title: "Broken idea", Link: "https://example.test/broken"}, Err: "sheet missing"}}},
		Cards: WeeklyCards{Held: []WeeklyCard{{ID: "c-1", Kind: "spend", Text: "hold for review"}}, Approved: 3, Rejected: 1}}
	cases := []struct {
		name, body, wantErr string
		want                Weekly
	}{
		{"a full body decodes into every field", full, "", fullWant},
		{"invalid JSON is named without the body", "not-json-body", "peopleeater: parse weekly response: invalid JSON", Weekly{}},
		{"an empty month is an error", `{"month":"","cap_micros":50000000}`, "peopleeater: parse weekly response: empty month", Weekly{}},
		{"a cap_micros of 0 is not positive", `{"month":"2026-12","cap_micros":0}`, "peopleeater: parse weekly response: cap_micros not positive", Weekly{}},
		{"a committed_micros of -1 is negative", `{"month":"2026-12","committed_micros":-1,"cap_micros":50000000}`, "peopleeater: parse weekly response: committed_micros negative", Weekly{}},
		{"an unknown top-level key is ignored", `{"month":"2026-12","cap_micros":50000000,"extra":{"x":1}}`, "", Weekly{Month: "2026-12", CapMicros: 50000000}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseWeekly([]byte(tc.body))
			if (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("parseWeekly error = %v; want one containing %q", err, tc.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), tc.body) {
				t.Errorf("parseWeekly error = %q; want none carrying the response body", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("parseWeekly = %+v; want %+v", got, tc.want)
			}
		})
	}
}
