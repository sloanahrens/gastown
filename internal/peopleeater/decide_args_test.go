package peopleeater

import (
	"strings"
	"testing"
)

const (
	decideTestURL     = "https://pe.test"
	decideTestKeyFile = "keys/operator.key"
	decideTestID      = "proposal-0123abcd"
	// decideTestSentinel stands in for a pasted key: it is not a flag name and not an id.
	decideTestSentinel = "NOTAKEY-Sentinel-91"
)

func TestDecideArgsParsesBothFlagsInEitherOrder(t *testing.T) {
	t.Parallel()
	words := []struct{ word, decision string }{
		{"approve", "approved"},
		{"refuse", "rejected"},
	}
	layouts := []struct {
		name string
		argv func(word string) []string
	}{
		{"url then key file, before the words", func(w string) []string {
			return []string{"--url", decideTestURL, "--key-file", decideTestKeyFile, w, decideTestID}
		}},
		{"key file then url, before the words", func(w string) []string {
			return []string{"--key-file", decideTestKeyFile, "--url", decideTestURL, w, decideTestID}
		}},
		{"words first, then key file then url", func(w string) []string {
			return []string{w, decideTestID, "--key-file", decideTestKeyFile, "--url", decideTestURL}
		}},
		{"url between the words and key file", func(w string) []string {
			return []string{"--url", decideTestURL, w, decideTestID, "--key-file", decideTestKeyFile}
		}},
	}
	for _, w := range words {
		for _, layout := range layouts {
			t.Run(w.word+" with "+layout.name, func(t *testing.T) {
				t.Parallel()
				got, err := ParseDecideArgs(layout.argv(w.word))
				if err != nil {
					t.Fatalf("ParseDecideArgs(%q) error = %v; want nil", layout.argv(w.word), err)
				}
				want := DecideArgs{URL: decideTestURL, KeyFile: decideTestKeyFile, Decision: w.decision, ID: decideTestID}
				if got != want {
					t.Errorf("ParseDecideArgs(%q) = %+v; want %+v", layout.argv(w.word), got, want)
				}
			})
		}
	}
}

func TestDecideArgsNamesTheFlagItRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		flag string
	}{
		{"missing --url", []string{"--key-file", decideTestKeyFile, "approve", decideTestID}, "--url"},
		{"missing --key-file", []string{"--url", decideTestURL, "approve", decideTestID}, "--key-file"},
		{"--url given twice", []string{"--url", decideTestURL, "--url", decideTestURL, "--key-file", decideTestKeyFile, "approve", decideTestID}, "--url"},
		{"--key-file given twice", []string{"--key-file", decideTestKeyFile, "--key-file", decideTestKeyFile, "--url", decideTestURL, "approve", decideTestID}, "--key-file"},
		{"--url at the end with no value", []string{"--key-file", decideTestKeyFile, "approve", decideTestID, "--url"}, "--url"},
		{"--key-file followed by another flag", []string{"--key-file", "--url", decideTestURL, "approve", decideTestID}, "--key-file"},
		{"--url with an empty value", []string{"--url", "", "--key-file", decideTestKeyFile, "approve", decideTestID}, "--url"},
		{"an unknown flag", []string{"--url", decideTestURL, "--key-file", decideTestKeyFile, "--force", "approve", decideTestID}, "--force"},
		{"--url written with =", []string{"--url=" + decideTestURL, "--key-file", decideTestKeyFile, "approve", decideTestID}, "--url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseDecideArgs(tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.flag) {
				t.Errorf("ParseDecideArgs(%d args) error = %v; want an error naming %s", len(tc.args), err, tc.flag)
			}
		})
	}
}

func TestDecideArgsRefusesABadWordsOrId(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		words []string
		want  string
	}{
		{"no decision word", nil, "decision word"},
		{"an unknown first word", []string{"ratify", decideTestID}, "approve or refuse"},
		{"a missing id", []string{"approve"}, "proposal id is missing"},
		{"an id with no dash", []string{"approve", "proposal0123abcd"}, "proposal id has the wrong shape"},
		{"an id with a short hash", []string{"approve", "proposal-0123abc"}, "proposal id has the wrong shape"},
		{"an id with an upper-case hash", []string{"approve", "proposal-0123ABCD"}, "proposal id has the wrong shape"},
		{"an id with a kind over twenty letters", []string{"approve", "abcdefghijklmnopqrstu-0123abcd"}, "proposal id has the wrong shape"},
		{"an id with a digit in the kind", []string{"approve", "proposal2-0123abcd"}, "proposal id has the wrong shape"},
		{"an extra argument", []string{"approve", decideTestID, "now"}, "extra argument"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := append([]string{"--url", decideTestURL, "--key-file", decideTestKeyFile}, tc.words...)
			_, err := ParseDecideArgs(args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ParseDecideArgs(words %q) error = %v; want an error containing %q", tc.words, err, tc.want)
			}
		})
	}
}

func TestDecideArgsErrorsNeverEchoAValue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
	}{
		{"a pasted key as the decision word", []string{"--url", decideTestURL, "--key-file", decideTestKeyFile, decideTestSentinel, decideTestID}},
		{"a pasted key as the id", []string{"--url", decideTestURL, "--key-file", decideTestKeyFile, "approve", decideTestSentinel}},
		{"a pasted key as an extra argument", []string{"--url", decideTestURL, "--key-file", decideTestKeyFile, "approve", decideTestID, decideTestSentinel}},
		{"a pasted key after = on a known flag", []string{"--url=" + decideTestSentinel, "--key-file", decideTestKeyFile, "approve", decideTestID}},
		{"a pasted key as an unknown flag", []string{"--" + decideTestSentinel, "--url", decideTestURL, "--key-file", decideTestKeyFile, "approve", decideTestID}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseDecideArgs(tc.args)
			if err == nil {
				t.Fatalf("ParseDecideArgs(%d args) error = nil; want a refusal", len(tc.args))
			}
			if strings.Contains(err.Error(), decideTestSentinel) {
				t.Errorf("ParseDecideArgs refusal %q echoes the pasted value; it must name only the argument", err)
			}
		})
	}
}
