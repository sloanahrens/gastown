package townstate

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// TestValueShapeWiderSplits: a token in backticks or with = or : in its first 16
// characters is a value:shape finding in a plain text line and in a JSON string
// value, counted once when it contains a word the base split already flagged
// (gt-bhimcy). Tokens are built at run time and a failure message never prints one.
func TestValueShapeWiderSplits(t *testing.T) {
	t.Parallel()
	prefix := ""
	for _, p := range config.SecretValuePrefixes() {
		if prefix == "" || len(p) < len(prefix) {
			prefix = p
		}
	}
	if prefix == "" {
		t.Fatal("config.SecretValuePrefixes is empty")
	}
	token := prefix + strings.Repeat("a", 24)
	filler := strings.Repeat("z", 12)
	short := prefix + strings.Repeat("a", 8)
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"= after fewer than 16 characters of the value", "use " + prefix + "abc=" + filler + " here", []string{"value:shape"}},
		{": after fewer than 16 characters of the value", "use " + prefix + "abc:" + filler + " here", []string{"value:shape"}},
		{"value wrapped in backticks", "run `" + token + "` now", []string{"value:shape"}},
		{"value glued after a backtick", "run `" + token + " now", []string{"value:shape"}},
		{"NAME=value form is counted once", "NAME=" + token, []string{"value:shape"}},
		{"a value the base split flags is counted once", "use " + token + " here", []string{"value:shape"}},
		{"ordinary words in backticks", "run `make gate` and `go test` now", nil},
		{"ordinary text with = and :", "the setting a=b and the ratio c:d are ordinary", nil},
		{"a listed prefix under 16 characters in backticks", "use `" + short + "` here", nil},
		{"a URL", "see https://example.com/guide/getting-started for setup", nil},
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
					t.Fatalf("%s: FindCredentials = %q, want %q", in.name, got, c.want)
				}
			}
		})
	}
}
