package specdispatch

import (
	"strings"
	"testing"
)

func spellingVerdict(text string) LintVerdict {
	s := goodSpec()
	s.Description = strings.Replace(goodDescription, "A thing exists.", text, 1)
	return Lint(s, defaultTemplate())
}

func TestSpellingWarnNamesWordsOnce(t *testing.T) {
	t.Parallel()
	const want = "fix the bead text: the gate's misspell lint refuses behavio" + "ur (use behavior), cancel" + "led (use canceled) in Go"
	if got := spellingVerdict("The behavio" + "ur was cancel" + "led; Behavio" + "ur.").Warnings; len(got) != 1 || got[0] != want {
		t.Fatalf("warnings = %q, want [%q]", got, want)
	}
}

func TestSpellingWarnQuiet(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, text string }{
		{"US spellings", "behavior, canceled, color, catalog"},
		{"backticks", "Use `" + "behavio" + "ur` here."},
		{"fenced block", "```\n" + "cancel" + "led\n```"},
		{"longer word", "A colo" + "urful result."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := spellingVerdict(tc.text).Warnings; len(got) != 0 {
				t.Errorf("warnings = %q, want none", got)
			}
		})
	}
}

func TestSpellingWarnKeepsRouteAndExit(t *testing.T) {
	t.Parallel()
	uk := spellingVerdict("A cancel" + "led run.")
	us := spellingVerdict("A canceled run.")
	if uk.Route != RouteDispatch || uk.Route != us.Route || len(uk.Warnings) != 1 || len(us.Warnings) != 0 {
		t.Errorf("Route = %s / %s, warnings = %q / %q; want dispatch with one and none", uk.Route, us.Route, uk.Warnings, us.Warnings)
	}
}
