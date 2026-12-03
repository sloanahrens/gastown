package dashboard

import (
	"strings"
	"testing"
	"unicode"
)

// reportsText is a report's text as a page may show it: every control character
// but a newline and a tab is gone — those two carry the report's shape — along
// with the invisible format characters, which can reorder what the operator
// reads. An HTML tag is left as the text it is, because the page writes the
// text with textContent and parses no markup.
func TestReportsTextStripsControlCharacters(t *testing.T) {
	t.Parallel()

	hostile := "line one\nline two\tindent\rcarriage\x07 bell\x1b[31m nul:\x00 rlo:\u202eright-to-left <b>bold</b>"
	got := reportsText(hostile)

	for _, want := range []string{"line one\nline two\tindent", "carriage", "bell", "[31m", "nul:", "rlo:", "right-to-left", "<b>bold</b>"} {
		if !strings.Contains(got, want) {
			t.Errorf("the text lost %q: %q", want, got)
		}
	}
	for _, r := range got {
		if r == '\n' || r == '\t' {
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			t.Errorf("the text kept the invisible rune %U: %q", r, got)
		}
	}
}
