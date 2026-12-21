package peopleeater

import "strings"

// MaxIdeasPerWeek caps how many try-rated ideas one weekly run files as beads.
const MaxIdeasPerWeek = 5

// ideaTitleRunes caps the title of an idea bead, in runes.
const ideaTitleRunes = 100

// TryIdeas returns the ideas of the weekly report rated try, in report order. An
// idea counts only when its sheet is present and leans try, it has no error and its
// link is non-empty once trimmed. A later idea whose link repeats a kept one is
// dropped, and at most MaxIdeasPerWeek ideas are returned. A report with no scores
// returns nil.
func TryIdeas(w Weekly) []WeeklyIdeaText {
	var out []WeeklyIdeaText
	kept := make(map[string]bool)
	for _, wi := range w.Scores.Ideas {
		if len(out) == MaxIdeasPerWeek {
			break
		}
		if wi.Sheet == nil || wi.Sheet.Lean != "try" || wi.Err != "" {
			continue
		}
		link := strings.TrimSpace(wi.Idea.Link)
		if link == "" || kept[link] {
			continue
		}
		kept[link] = true
		out = append(out, wi.Idea)
	}
	return out
}

// IdeaBeadText returns the title and description of the bead that files idea i from
// the week's report. The title is "idea: " and the idea's title, trimmed and cut to
// 100 runes. The description's first line is "Link: " and the trimmed link, which
// the filer reads to find filed ideas.
func IdeaBeadText(week string, i WeeklyIdeaText) (title, description string) {
	t := []rune(strings.TrimSpace(i.Title))
	if len(t) > ideaTitleRunes {
		t = t[:ideaTitleRunes]
	}
	link := strings.TrimSpace(i.Link)
	return "idea: " + string(t),
		"Link: " + link + "\n\nRated try by the weekly funnel for " + week + ". Review it; it is not a task for a polecat."
}
