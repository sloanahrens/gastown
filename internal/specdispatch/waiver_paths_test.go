package specdispatch

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/revertwaiver"
)

func TestDeletesBySpec(t *testing.T) {
	t.Parallel()
	cases := []struct {
		goal   string
		labels []string
		refuse bool
	}{
		{"Delete the scripts/release directory.", []string{revertwaiver.Label}, true},
		{"Rework internal/ before release.", []string{revertwaiver.Label}, true},
		{"Restore, return and refresh the setting.", []string{revertwaiver.Label}, true},
		{"Remove README.md and lib.sh.", []string{revertwaiver.Label}, false},
		{"Remove internal/old/ entirely.", []string{revertwaiver.Label}, false},
		{"Delete the scripts/release directory.", nil, false},
	}
	for _, tc := range cases {
		s := goodSpec()
		s.Description = strings.Replace(s.Description, "A thing exists.", tc.goal, 1)
		s.Labels = tc.labels
		v := Lint(s, defaultTemplate())
		if (v.Route == RouteRefuse) != tc.refuse || tc.refuse && v.Field != revertwaiver.Label {
			t.Errorf("%q %v: verdict %s, want refuse %t", tc.goal, tc.labels, v.Line("gt-good"), tc.refuse)
		}
		if tc.refuse && !(strings.Contains(v.Reason, "README.md") && strings.Contains(v.Reason, "internal/old/")) {
			t.Errorf("%q: reason names one form only: %q", tc.goal, v.Reason)
		}
	}
}
