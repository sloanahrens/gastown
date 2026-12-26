package townstate

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestRedactShapedWords: each row plants a token-shaped value built at run time
// and checks that no part survives, JSON stays valid, and clean lines are kept.
func TestRedactShapedWords(t *testing.T) {
	t.Parallel()
	prefix := shortestSecretPrefix(t)
	token := prefix + strings.Repeat("a", 24)
	other := prefix + strings.Repeat("b", 24)
	long := prefix + strings.Repeat("c", 16)
	cases := []struct {
		name, in, want string
	}{
		{"value with =", "use " + long + "=" + strings.Repeat("d", 8) + " here\n", "use " + redactedMarker + " here\n"},
		{"value with :", "use " + long + ":" + strings.Repeat("e", 8) + " here\n", "use " + redactedMarker + " here\n"},
		{"value at end of line", "note " + token + "\n", "note " + redactedMarker + "\n"},
		{"value at end of input", "note " + token, "note " + redactedMarker},
		{"value in a JSON string", `{"note":"` + token + `"}`, `{"note":"` + redactedMarker + `"}`},
		{"value followed by an escaped quote", `{"note":"` + token + `\""}`, `{"note":"` + redactedMarker + `\""}`},
		{"value in backticks", "run `" + token + "` now\n", "run `" + redactedMarker + " now\n"},
		{"value beside non-ASCII text", "café " + token + "à fin\n", "café " + redactedMarker + " fin\n"},
		{"token followed by à (bytes C3 A0)", token + "à", redactedMarker},
		{"token followed by Å (bytes C3 85)", token + "Å", redactedMarker},
		{"token followed by U+00A0", token + "\u00a0", redactedMarker + "\u00a0"},
		{"token followed by an invalid UTF-8 byte", token + "\xa0 end", redactedMarker + " end"},
		{"two values on one line", "one " + token + " two " + other + "\n", "one " + redactedMarker + " two " + redactedMarker + "\n"},
		{"value directly after a newline escape", `{"note":"line\n` + token + `"}`, `{"note":"line\n` + redactedMarker + `"}`},
		{"value directly after a tab escape", `{"note":"line\t` + token + `"}`, `{"note":"line\t` + redactedMarker + `"}`},
		{"value directly after a \\u0020 escape", `{"note":"line\u0020` + token + `"}`, `{"note":"line\u0020` + redactedMarker + `"}`},
		{"value between escaped quotes", `{"note":"\"` + token + `\""}`, `{"note":"\"` + redactedMarker + `\""}`},
		{"line with no token", "the setting a=b and the ratio c:d are ordinary\n", "the setting a=b and the ratio c:d are ordinary\n"},
	}
	tail := strings.Repeat("f", 8)
	for _, ch := range []struct{ name, raw string }{
		{"+", "+"},
		{"/", "/"},
		{"!", "!"},
		{"|", "|"},
		{"#", "#"},
		{"&", "&"},
		{"%", "%"},
		{`\\`, `\\`},
	} {
		cases = append(cases, struct{ name, in, want string }{
			"token followed by " + ch.name,
			token + ch.raw + tail + " word",
			redactedMarker + " word",
		})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := RedactShapedWords([]byte(c.in))
			if json.Valid([]byte(c.in)) && !json.Valid(got) {
				t.Fatal("a JSON input did not stay valid JSON")
			}
			if string(got) != c.want {
				t.Fatalf("output differs from the expected redacted bytes (%d bytes, want %d)", len(got), len(c.want))
			}
		})
	}
}

// TestRedactFirstKept: a blanking start that falls on a whitespace or quote
// escape moves to the unit after it, so the escape itself is never blanked.
func TestRedactFirstKept(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, in   string
		from, want int
	}{
		{"newline escape", `\nabc`, 0, 1},
		{"space escape", `\u0020abc`, 0, 1},
		{"two escapes", `\t\"abc`, 0, 2},
		{"plain character", `abc`, 1, 1},
		{"escape that is no stop", `\\\\abc`, 0, 0},
		{"stops to the end", `a\n\n`, 1, 3},
	} {
		units, _ := redactUnits([]byte(c.in))
		if got := redactFirstKept(units, c.from); got != c.want {
			t.Errorf("%s: redactFirstKept = %d, want %d", c.name, got, c.want)
		}
	}
}
