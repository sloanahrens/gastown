package peopleeater

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// tryIdea is a scored idea with the given lean that passes every TryIdeas filter but its lean.
func tryIdea(title, link, lean string) WeeklyIdea {
	return WeeklyIdea{Idea: WeeklyIdeaText{Title: title, Link: link}, Sheet: &WeeklySheet{Lean: lean}}
}

// numberedTry returns n try-rated ideas with distinct titles and links.
func numberedTry(n int) []WeeklyIdea {
	var ideas []WeeklyIdea
	for i := 0; i < n; i++ {
		ideas = append(ideas, tryIdea(fmt.Sprintf("try-%d", i), fmt.Sprintf("https://example.test/%d", i), "try"))
	}
	return ideas
}

// ideaTexts returns the idea text of each scored idea, in order.
func ideaTexts(ideas []WeeklyIdea) []WeeklyIdeaText {
	var out []WeeklyIdeaText
	for _, wi := range ideas {
		out = append(out, wi.Idea)
	}
	return out
}

func TestTryIdeas(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		w    Weekly
		want []WeeklyIdeaText
	}{
		{name: "keeps only try leans with a sheet and no error, in order", w: Weekly{Scores: WeeklyScores{Ideas: []WeeklyIdea{
			tryIdea("try-a", "https://example.test/a", "try"),
			tryIdea("park-b", "https://example.test/b", "park"),
			tryIdea("kill-c", "https://example.test/c", "kill"),
			{Idea: WeeklyIdeaText{Title: "nil-sheet", Link: "https://example.test/d"}},
			{Idea: WeeklyIdeaText{Title: "error", Link: "https://example.test/e"}, Sheet: &WeeklySheet{Lean: "try"}, Err: "sheet missing"},
			tryIdea("try-f", "https://example.test/f", "try"),
		}}}, want: []WeeklyIdeaText{{Title: "try-a", Link: "https://example.test/a"}, {Title: "try-f", Link: "https://example.test/f"}}},
		{name: "a blank link is dropped and a repeated kept link is dropped", w: Weekly{Scores: WeeklyScores{Ideas: []WeeklyIdea{
			tryIdea("empty", "", "try"),
			tryIdea("blank", " \t ", "try"),
			tryIdea("first", "https://example.test/g", "try"),
			tryIdea("repeat", "https://example.test/g", "try"),
		}}}, want: []WeeklyIdeaText{{Title: "first", Link: "https://example.test/g"}}},
		{name: "seven try ideas return the first five", w: Weekly{Scores: WeeklyScores{Ideas: numberedTry(7)}},
			want: ideaTexts(numberedTry(5))},
		{name: "a report with no scores returns nil", w: Weekly{Month: "2026-12"}, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := TryIdeas(tc.w)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("TryIdeas = %+v; want %+v", got, tc.want)
			}
		})
	}
}

func TestIdeaBeadText(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, week, wantTitle, wantDesc string
		idea                            WeeklyIdeaText
	}{
		{name: "a 130-rune title is cut to 100 runes and the first line is the link", week: "2026-W51",
			idea:      WeeklyIdeaText{Title: strings.Repeat("é", 130), Link: "https://example.test/long"},
			wantTitle: "idea: " + strings.Repeat("é", 100),
			wantDesc:  "Link: https://example.test/long\n\nRated try by the weekly funnel for 2026-W51. Review it; it is not a task for a polecat."},
		{name: "the description holds the week after a blank line and a link with spaces is trimmed", week: "2026-W51",
			idea:      WeeklyIdeaText{Title: "  Spaced idea  ", Link: "  https://example.test/spaced \t"},
			wantTitle: "idea: Spaced idea",
			wantDesc:  "Link: https://example.test/spaced\n\nRated try by the weekly funnel for 2026-W51. Review it; it is not a task for a polecat."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			title, desc := IdeaBeadText(tc.week, tc.idea)
			if title != tc.wantTitle {
				t.Errorf("IdeaBeadText title = %q; want %q", title, tc.wantTitle)
			}
			if desc != tc.wantDesc {
				t.Errorf("IdeaBeadText description = %q; want %q", desc, tc.wantDesc)
			}
		})
	}
}
