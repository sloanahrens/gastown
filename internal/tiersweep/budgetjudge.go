package tiersweep

import (
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/steveyegge/gastown/internal/testpolicy"
)

// budgetCPU is the per-package user CPU limit the budget tool enforces.
const budgetCPU = 10 * time.Second

// JudgeBudget reads a budget run's log and judges its overruns against prev.
// The caller fills At and SHA. A firm overrun is confirmed at once; any other
// is confirmed only when prev holds the same package and kind. Overruns sort
// by seconds over the kind's limit, highest first, then package name, with
// unmeasured last. Unreadable is one line when an alarm line was unread or a
// non-zero exit read no overrun; overruns that were read are kept.
func JudgeBudget(log string, exitCode int, prev BudgetRecord) BudgetRecord {
	overs, unread := ParseBudgetOvers(log)
	rec := BudgetRecord{Over: overs}
	for i := range rec.Over {
		o := &rec.Over[i]
		o.Confirmed = o.Firm || slices.ContainsFunc(prev.Over, func(p BudgetOver) bool {
			return p.Package == o.Package && p.Kind == o.Kind
		})
	}
	sort.SliceStable(rec.Over, func(i, j int) bool {
		a, b := rec.Over[i], rec.Over[j]
		if (a.Kind == "unmeasured") != (b.Kind == "unmeasured") {
			return b.Kind == "unmeasured"
		}
		if ra, rb := overRatio(a), overRatio(b); ra != rb {
			return ra > rb
		}
		return a.Package < b.Package
	})
	if len(unread) > 0 {
		rec.Unreadable = fmt.Sprintf("%d unread budget line(s), first: %q", len(unread), unread[0])
	} else if exitCode != 0 && len(rec.Over) == 0 {
		rec.Unreadable = fmt.Sprintf("budget exited %d with no overrun line", exitCode)
	}
	return rec
}

// overRatio returns an overrun's seconds over its kind's limit; unmeasured returns -1.
func overRatio(o BudgetOver) float64 {
	if o.Kind == "cpu" {
		return o.Seconds / budgetCPU.Seconds()
	}
	if o.Kind == "wall" {
		return o.Seconds / testpolicy.FastTierMaxWall.Seconds()
	}
	return -1
}
