package land

import (
	"errors"
	"strings"
	"testing"
)

const digestA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
const digestB = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

type pinGrep struct {
	files []string
	err   error
	calls int
}

func (g *pinGrep) GrepFilesAtRev(string, ...string) ([]string, error) {
	g.calls++
	return g.files, g.err
}

// TestDigestsOnlyInPin covers each acceptance row; the fake makes the call count observable.
func TestDigestsOnlyInPin(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		digests, files []string
		grepErr        error
		want           string
		calls          int
	}{
		{"pin file only", []string{digestA}, []string{ManifestPath}, nil, "", 1},
		{"nothing holds them", []string{digestA}, nil, nil, "", 1},
		{"second file", []string{digestA, digestB}, []string{ManifestPath, "docs/render.md"}, nil, "pin copy: gt-apply digest also held by [docs/render.md] (only " + ManifestPath + " may hold it)", 1},
		{"six files name five", []string{digestB}, []string{"f1", "f2", "f3", "f4", "f5", "f6"}, nil, "pin copy: gt-apply digest also held by [f1 f2 f3 f4 f5] (only " + ManifestPath + " may hold it)", 1},
		{"no digest", nil, nil, nil, "pin copy: no digest given", 0},
		{"uppercase digest", []string{strings.ToUpper(digestA)}, nil, nil, "pin copy: digest \"" + strings.ToUpper(digestA) + "\" is not 64 lowercase hex characters", 0},
		{"grep failure", []string{digestA}, nil, errors.New("grep refused"), "grep pin digests at rev: grep refused", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := &pinGrep{files: tc.files, err: tc.grepErr}
			err := DigestsOnlyInPin(g, "rev", tc.digests...)
			if (tc.want == "" && err != nil) || (tc.want != "" && (err == nil || err.Error() != tc.want)) || g.calls != tc.calls {
				t.Fatalf("DigestsOnlyInPin = %v (%d calls), want %q (%d calls)", err, g.calls, tc.want, tc.calls)
			}
		})
	}
}
