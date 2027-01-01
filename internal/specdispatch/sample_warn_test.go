package specdispatch

import (
	"strings"
	"testing"
)

const sampleTwoWarn = "acceptance quotes TestOne, TestTwo in sample text: the landing gate reads each as a test that must exist; spell the sample without the Test prefix"

func sampleTestVerdict(text string) LintVerdict {
	s := goodSpec()
	s.Acceptance = "- [ ] " + text
	return Lint(s, defaultTemplate())
}

// A Test-shaped name in acceptance sample output earns one warning naming
// every such name once, sorted; the other rows earn none.
func TestSampleTestNameWarning(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, text, want string }{
		{"two names in a sample span", "stderr reads `TestTwo failed then TestOne failed and TestTwo again` after", sampleTwoWarn},
		{"name alone in backticks", "`TestOne` runs", ""},
		{"name in plain words", "TestOne runs", ""},
		{"name in a go test span", "run `go test -run TestOne ./...`", ""},
		{"name with a trailing star", "the family `TestOne* cases fail here`", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := sampleTestVerdict(tc.text)
			if v.Route != RouteDispatch {
				t.Fatalf("route = %q, want %q", v.Route, RouteDispatch)
			}
			var got []string
			for _, w := range v.Warnings {
				if strings.HasPrefix(w, "acceptance quotes ") {
					got = append(got, w)
				}
			}
			if tc.want == "" && len(got) != 0 || tc.want != "" && (len(got) != 1 || got[0] != tc.want) {
				t.Errorf("warnings = %q, want %q", got, tc.want)
			}
			if line, clean := v.Line("gt-good"), Lint(goodSpec(), defaultTemplate()).Line("gt-good"); line != clean {
				t.Errorf("verdict line = %q, want unchanged %q", line, clean)
			}
		})
	}
}
