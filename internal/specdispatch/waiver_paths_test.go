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

func TestDirectedDeletionWaiver(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, constraints string
		labels            []string
		refuse            bool
		wants             []string
	}{
		{"labeled bare sibling", "Delete cmd/a/reconcile.go and reconcile_test.go, the branch in cmd/a/main.go", []string{revertwaiver.Label}, true, []string{"reconcile_test.go", "cmd/a/reconcile_test.go", "in its own Delete sentence"}},
		{"unlabeled full path", "Delete cmd/a/reconcile.go and reconcile_test.go, the branch in cmd/a/main.go", nil, true, []string{"cmd/a/reconcile.go", revertwaiver.Label}},
		{"unlabeled bare then slashed", "Delete reconcile_test.go, lib.sh and cmd/a/reconcile.go", nil, true, []string{"cmd/a/reconcile.go", revertwaiver.Label}},
		{"labeled dir without slash", "Delete internal/llm", []string{revertwaiver.Label}, true, []string{"internal/llm", "internal/llm/"}},
		{"labeled shallow dir", "Delete internal/", []string{revertwaiver.Label}, true, []string{"internal/: directory less than two components deep", "internal/old/"}},
		{"labeled deep dir", "Delete internal/llm/x/", []string{revertwaiver.Label}, false, nil},
		{"labeled dotted number is not a path", "Delete internal/llm/x/ and 1.0 notes", []string{revertwaiver.Label}, false, nil},
		{"labeled root file", "Delete README.md", []string{revertwaiver.Label}, false, nil},
		{"labeled root Makefile", "Delete Makefile", []string{revertwaiver.Label}, false, nil},
		{"labeled uppercase basename", "Delete cmd/Makefile", []string{revertwaiver.Label}, false, nil},
		{"labeled removes line full paths", "- This bead removes merged code by design. Deleted: cmd/a/reconcile.go, internal/old/x.go", []string{revertwaiver.Label}, false, nil},
		{"labeled removes line bad path", "- This bead removes merged code by design. Deleted: internal/llm", []string{revertwaiver.Label}, true, []string{"internal/llm", "internal/llm/"}},
		{"unlabeled deletes a function or row", "- Delete the legacy helper function and its row.", nil, false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := specNaming(t, "A thing exists.", tc.constraints)
			s.Labels = tc.labels
			s.Target = targetOf("cmd/a/reconcile.go", "cmd/a/reconcile_test.go", "cmd/a/main.go", "cmd/Makefile", "internal/old/x.go")
			v := Lint(s, defaultTemplate())
			if (v.Route == RouteRefuse) != tc.refuse {
				t.Fatalf("verdict %s, want refuse %t: %s", v.Route, tc.refuse, v.Line(s.ID))
			}
			if _, ok := refusalNaming(v, tc.wants...); tc.refuse && !ok {
				t.Errorf("no refusal names %v: %+v", tc.wants, v.Refusals)
			}
		})
	}
}
