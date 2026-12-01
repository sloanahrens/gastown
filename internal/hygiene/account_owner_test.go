package hygiene

import (
	"slices"
	"strings"
	"testing"
)

// TestAccountOwnerSegmentOfRepositoryURLIsExcused pins the one excuse the
// operator ruled for: the account word as the owner segment of a github.com
// repository URL is not a blocked-word finding, and every other place it can
// sit still is one (gt-seaq9b).
func TestAccountOwnerSegmentOfRepositoryURLIsExcused(t *testing.T) {
	t.Parallel()
	word := planted("sloana", "hrens")
	url := "https://github.com/" + word + "/beads"
	cases := []struct {
		name string
		path string
		line string
		want []string
	}{
		{"owner segment", "docs/link.md", "See " + url + " for the history.", nil},
		{"word in any case", "docs/link.md", "https://github.com/" + strings.ToUpper(word) + "/beads", nil},
		{"host starts the line", "docs/link.md", "github.com/" + word + "/beads is the source", nil},
		{"word elsewhere on the URL line", "docs/link.md", url + " and " + word + " again", []string{RuleBlockedWord}},
		{"prefixed host", "docs/link.md", "https://mirror.github.com/" + word + "/beads", []string{RuleBlockedWord}},
		{"suffixed host", "docs/link.md", "https://github.com.example/" + word + "/beads", []string{RuleBlockedWord}},
		{"hyphenated host", "docs/link.md", "https://github.com-proxy/" + word + "/beads", []string{RuleBlockedWord}},
		{"scp form", "docs/link.md", "git@github.com:" + word + "/beads.git", []string{RuleBlockedWord}},
		{"no repository", "docs/link.md", "github.com/" + word, []string{RuleBlockedWord}},
		{"empty repository", "docs/link.md", "https://github.com/" + word + "/", []string{RuleBlockedWord}},
		{"word as repository name", "docs/link.md", "https://github.com/anowner/" + word, []string{RuleBlockedWord}},
		{"owner segment with a suffix", "docs/link.md", "https://github.com/" + word + ".x/beads", []string{RuleBlockedWord}},
		{"path name", "docs/" + word + "/notes.md", "nothing here", []string{RuleBlockedWord}},
		{"other rules still judge the line", "docs/link.md", url + " under " + planted("/home/", "jane", "/notes"), []string{RuleHomePath}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fsys := singleFile(tc.path, tc.line+"\n")
			findings, _, err := Scan(fsys, []string{tc.path}, DefaultRules(), blockedFrom(t, word), nil)
			if err != nil {
				t.Fatalf("Scan: %v", err)
			}
			got := make([]string, 0, len(findings))
			for _, finding := range findings {
				got = append(got, finding.Rule)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("rules = %v, want %v", got, tc.want)
			}
		})
	}
}
