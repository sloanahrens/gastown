package townstate

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// shortestSecretPrefix returns a listed token prefix, preferring the shortest so
// a glued word stays a realistic length.
func shortestSecretPrefix(t *testing.T) string {
	t.Helper()
	prefix := ""
	for _, p := range config.SecretValuePrefixes() {
		if prefix == "" || len(p) < len(prefix) {
			prefix = p
		}
	}
	if prefix == "" {
		t.Fatal("config.SecretValuePrefixes is empty")
	}
	return prefix
}

// TestValueShapeTokenBytes: a value glued after a character a token cannot hold,
// after a replaced escape or percent-encoded byte, or after a leading _ is one
// value:shape finding in plain text and in a JSON string value; ordinary words,
// a short prefix, a path and a URL with ordinary parts are clean (gt-sxrzjo).
// Tokens are built at run time and a failure message never prints one.
func TestValueShapeTokenBytes(t *testing.T) {
	t.Parallel()
	prefix := shortestSecretPrefix(t)
	token := prefix + strings.Repeat("a", 24)
	short := prefix + strings.Repeat("a", 15-len(prefix))
	hyphenated := "ri" + prefix + strings.Repeat("a", 10) + "-" + strings.Repeat("b", 10)
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"glued after *", "notes*" + token + " end", []string{"value:shape"}},
		{"glued after |", "notes|" + token + " end", []string{"value:shape"}},
		{"glued after ~", "notes~" + token + " end", []string{"value:shape"}},
		{"glued after a literal backslash escape", "notes\\t" + token + " end", []string{"value:shape"}},
		{"glued directly after a bare backslash", "notes\\" + token + " end", []string{"value:shape"}},
		{"glued after a percent-encoded byte", "notes%20" + token + " end", []string{"value:shape"}},
		{"glued directly after a bare percent", "notes%" + token + " end", []string{"value:shape"}},
		{"glued after /", "notes/" + token + " end", []string{"value:shape"}},
		{"glued after a leading _", "_" + token, []string{"value:shape"}},
		{"token as a path part", "/srv/" + token + "/file.txt", []string{"value:shape"}},
		{"token as a URL path part", "https://example.com/" + token, []string{"value:shape"}},
		{"listed prefix after a letter in a hyphenated word", hyphenated + " end", nil},
		{"listed prefix under 16 characters after |", "notes|" + short + " end", nil},
		{"a path with ordinary parts", "/srv/notes/draft-report.txt", nil},
		{"a URL with ordinary parts", "https://example.com/guide/getting-started", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			quoted, err := json.Marshal(c.in)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			inputs := []struct {
				name string
				data []byte
			}{
				{"text", []byte(c.in + "\n")},
				{"json string", []byte(`{"note":` + string(quoted) + `}`)},
			}
			for _, in := range inputs {
				if got := FindCredentials(in.data); !reflect.DeepEqual(got, c.want) {
					t.Fatalf("%s (%s): FindCredentials = %q, want %q", c.name, in.name, got, c.want)
				}
			}
		})
	}
}

// TestValueShapeTokenPassCountsOnce: a token the earlier passes already counted,
// alone or inside a word they flagged, is not counted again by the token-byte
// pass (gt-sxrzjo). Tokens are built at run time and a failure message never
// prints one.
func TestValueShapeTokenPassCountsOnce(t *testing.T) {
	t.Parallel()
	token := shortestSecretPrefix(t) + strings.Repeat("a", 24)
	for _, c := range []struct {
		name string
		in   string
	}{
		{"plain token counted once", "use " + token + " here"},
		{"token inside a word an earlier pass counted", "use " + token + "%20tail here"},
		{"token before a glue character an earlier pass ignores", "use " + token + "* here"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			quoted, err := json.Marshal(c.in)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			inputs := []struct {
				name string
				data []byte
			}{
				{"text", []byte(c.in + "\n")},
				{"json string", []byte(`{"note":` + string(quoted) + `}`)},
			}
			for _, in := range inputs {
				if got := FindCredentials(in.data); len(got) != 1 || got[0] != valueShapeRule {
					t.Fatalf("%s (%s): FindCredentials = %q, want one %s", c.name, in.name, got, valueShapeRule)
				}
			}
		})
	}
}

// TestValueShapeWordsOffsets: every word valueShapeWords returns starts at its
// offset in the input, including after a replaced backslash or percent escape and
// after leading _ . - are dropped (gt-sxrzjo).
func TestValueShapeWordsOffsets(t *testing.T) {
	t.Parallel()
	token := shortestSecretPrefix(t) + strings.Repeat("a", 24)
	cases := []struct {
		name   string
		in     string
		starts []int
		words  []string
	}{
		{"plain words", "alpha beta", []int{0, 6}, []string{"alpha", "beta"}},
		{"after a backslash escape", "\\n" + token, []int{1, 2}, []string{"n" + token, token}},
		{"after a bare backslash", "\\" + token, []int{1, 2}, []string{token, token[1:]}},
		{"after a unicode escape", "\\u0041" + token, []int{1, 6}, []string{"u0041" + token, token}},
		{"after a percent-encoded byte", "%20" + token, []int{1, 3}, []string{"20" + token, token}},
		{"leading _ is dropped from the word and its offset", "_" + token, []int{1}, []string{token}},
		{"after a path slash", "/dir/" + token, []int{1, 5}, []string{"dir", token}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := valueShapeWords(c.in)
			if len(got) != len(c.words) {
				t.Fatalf("valueShapeWords returned %d words, want %d", len(got), len(c.words))
			}
			for i, w := range got {
				if w.text != c.words[i] {
					t.Fatalf("word %d text differs from the expected word", i)
				}
				if w.start != c.starts[i] {
					t.Fatalf("word %d starts at %d, want %d", i, w.start, c.starts[i])
				}
				if w.start < 0 || w.start+len(w.text) > len(c.in) || c.in[w.start:w.start+len(w.text)] != w.text {
					t.Fatalf("word %d at offset %d is not the slice of the input at that offset", i, w.start)
				}
			}
		})
	}
}
