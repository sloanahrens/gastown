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

// The daily record's CPU history and load factor bounds.
const (
	budgetRunsKeep      = 7   // runs of CPU figures the record keeps
	budgetMinCPUSeconds = 0.5 // least package figure a run keeps
	budgetCompareMin    = 10  // fewest compared packages a factor is taken from
	budgetFactorMax     = 2.0 // highest load factor a run can have
)

// JudgeBudget reads a budget run's log and judges its overruns against prev.
// The caller fills At and SHA. Runs is prev.Runs plus this run's CPU: figures
// at 0.5 s or more, trimmed to the last 7; Factor is the median over compared
// packages of this run divided by their lowest prev.Runs figure, clamped to
// [1, 2], 1 with fewer than 10 compared and 0 with none. A CPU overrun whose
// seconds divided by Factor are at or under the limit is Excused and not
// confirmed, and an excused prev overrun confirms nothing; any other overrun
// is confirmed when firm or when prev holds the same package and kind.
// Overruns sort by seconds over the kind's limit, highest first, then package
// name, with unmeasured last. Unreadable is one line when an alarm line was
// unread or a non-zero exit read no overrun; overruns that were read are kept.
func JudgeBudget(log string, exitCode int, prev BudgetRecord) BudgetRecord {
	overs, unread := ParseBudgetOvers(log)
	rec := BudgetRecord{Over: overs, Runs: prev.Runs}
	if cpus := parseBudgetCPUs(log); len(cpus) > 0 {
		cur := map[string]float64{}
		for pkg, s := range cpus {
			if s >= budgetMinCPUSeconds {
				cur[pkg] = s
			}
		}
		rec.Runs = append(slices.Clone(prev.Runs), cur)
		if len(rec.Runs) > budgetRunsKeep {
			rec.Runs = rec.Runs[len(rec.Runs)-budgetRunsKeep:]
		}
		rec.Compared, rec.Factor = budgetLoadFactor(prev.Runs, cpus)
	}
	for i := range rec.Over {
		o := &rec.Over[i]
		if o.Kind == "cpu" && rec.Factor > 0 && o.Seconds/rec.Factor <= budgetCPU.Seconds() {
			o.Excused = true
			continue
		}
		o.Confirmed = o.Firm || slices.ContainsFunc(prev.Over, func(p BudgetOver) bool {
			return !p.Excused && p.Package == o.Package && p.Kind == o.Kind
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

// budgetLoadFactor returns the compared count and load factor: the median of
// cur over each package's lowest figure in runs, clamped to [1, budgetFactorMax],
// 1 with fewer than budgetCompareMin compared packages, and 0, 0 with none.
func budgetLoadFactor(runs []map[string]float64, cur map[string]float64) (compared int, factor float64) {
	ref := map[string]float64{}
	for _, run := range runs {
		for pkg, s := range run {
			if old, ok := ref[pkg]; !ok || s < old {
				ref[pkg] = s
			}
		}
	}
	var ratios []float64
	for pkg, s := range cur {
		if r := ref[pkg]; r > 0 {
			ratios = append(ratios, s/r)
		}
	}
	if len(ratios) == 0 {
		return 0, 0
	}
	if len(ratios) < budgetCompareMin {
		return len(ratios), 1
	}
	slices.Sort(ratios)
	mid := ratios[len(ratios)/2]
	if len(ratios)%2 == 0 {
		mid = (ratios[len(ratios)/2-1] + mid) / 2
	}
	return len(ratios), min(max(mid, 1), budgetFactorMax)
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
