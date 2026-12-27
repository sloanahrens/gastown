package daemon

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/specdispatch"
	"github.com/steveyegge/gastown/internal/testpolicy"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

func TestTierBudgetBead(t *testing.T) {
	t.Parallel()
	tmpl := specdispatch.Template{Sections: append(append([]string{}, specdispatch.DefaultSections...), "Testing"), Source: "test"}
	for _, c := range []struct {
		kind, sec, limit string
		seconds          float64
	}{
		{"cpu", "11s", "10s user CPU", 11},
		{"wall", "13.9s", testpolicy.FastTierMaxWall.String() + " wall time per package", 13.9},
		{"unmeasured", "1.234s", "none: the run recorded no CPU time", 1.234},
		{"weird", "5s", "unknown overrun kind weird", 5},
	} {
		t.Run(c.kind, func(t *testing.T) {
			t.Parallel()
			title, desc, acc := TierBudgetBead(tiersweep.BudgetOver{Package: "internal/a", Kind: c.kind, Seconds: c.seconds}, "abc1234", tmpl)
			if want := "tier budget: internal/a over its time budget"; title != want {
				t.Errorf("title = %q, want %q", title, want)
			}
			for _, want := range []string{"## Acceptance\n\n" + acc, "## Testing\n\nPackage internal/a", "kind " + c.kind, c.sec, "limit " + c.limit, "commit abc1234", "cheaper", "Do not raise a budget", "overbudget.txt", "unconverted.txt", "skip a test", "The overseer profiles the package, names the tests or the shared cost to change here, then removes the label needs-overseer."} {
				if !strings.Contains(desc, want) {
					t.Errorf("description lacks %q:\n%s", want, desc)
				}
			}
			if !strings.HasPrefix(acc, "- [ ] ") || !strings.Contains(acc, "removes cost") || !strings.Contains(acc, "none of those") {
				t.Errorf("acceptance = %q, want a box naming cost removed and none of the forbidden changes", acc)
			}
			files := map[string]struct{}{"internal/testpolicy/overbudget.txt": {}, "internal/testpolicy/unconverted.txt": {}}
			spec := specdispatch.Spec{Title: title, Description: desc, Acceptance: acc, Target: &specdispatch.TargetTree{Branch: "main", Files: files}}
			if v := specdispatch.Lint(spec, tmpl); !v.Clean() {
				t.Fatalf("specdispatch.Lint refused the %s description: %s\ndescription:\n%s", c.kind, v.ShapeNote(), desc)
			}
		})
	}
}
