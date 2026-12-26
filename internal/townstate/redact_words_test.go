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
		{"two values on one line", "one " + token + " two " + other + "\n", "one " + redactedMarker + " two " + redactedMarker + "\n"},
		{"line with no token", "the setting a=b and the ratio c:d are ordinary\n", "the setting a=b and the ratio c:d are ordinary\n"},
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
