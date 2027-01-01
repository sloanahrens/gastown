package attention

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/tiersweep"
)

// tierBudgetListMax caps the packages each summary list names.
const tierBudgetListMax = 10

// TierBudgetItem returns an item for a budget run with any overrun not excused
// by load or an unreadable log. It lists confirmed non-wall overruns, wall
// overruns whose package has no confirmed CPU overrun, and every unconfirmed
// non-wall overrun. It returns false only when every overrun is excused (or
// there are none) and the log was readable.
func TierBudgetItem(r tiersweep.BudgetRecord) (Item, bool) {
	confirmedCPU := map[string]bool{}
	for _, o := range r.Over {
		if o.Kind == "cpu" && o.Confirmed && !o.Excused {
			confirmedCPU[o.Package] = true
		}
	}
	var listed, wallListed, onceListed []string
	total, wallTotal, onceTotal := 0, 0, 0
	for _, o := range r.Over {
		if o.Excused {
			continue
		}
		secs := strconv.FormatFloat(o.Seconds, 'f', -1, 64)
		switch {
		case o.Kind == "wall" && confirmedCPU[o.Package]:
			continue
		case o.Kind == "wall":
			wallTotal++
			if len(wallListed) < tierBudgetListMax {
				cpu, load := "not recorded", "not recorded"
				if o.CPUSeconds != 0 {
					cpu = strconv.FormatFloat(o.CPUSeconds, 'f', -1, 64) + "s"
				}
				if o.Load1 != 0 {
					load = strconv.FormatFloat(o.Load1, 'f', -1, 64)
				}
				wallListed = append(wallListed, fmt.Sprintf("%s wall %ss, user CPU %s, load %s", o.Package, secs, cpu, load))
			}
		case o.Kind != "wall" && !o.Confirmed:
			onceTotal++
			if len(onceListed) < tierBudgetListMax {
				label := fmt.Sprintf("%s over once, not confirmed: %s %ss", o.Kind, o.Package, secs)
				switch o.Kind {
				case "cpu":
					label = fmt.Sprintf("CPU over once, not confirmed: %s %ss", o.Package, secs)
				case "unmeasured":
					label = fmt.Sprintf("unmeasured once, not confirmed: %s", o.Package)
				}
				onceListed = append(onceListed, label)
			}
		case o.Confirmed:
			total++
			if len(listed) < tierBudgetListMax {
				listed = append(listed, fmt.Sprintf("%s (%s %ss)", o.Package, o.Kind, secs))
			}
		}
	}
	if total == 0 && wallTotal == 0 && onceTotal == 0 && r.Unreadable == "" {
		return Item{}, false
	}
	joined := func(n int, entries []string) string {
		s := strings.Join(entries, ", ")
		if more := n - len(entries); more > 0 {
			s += fmt.Sprintf(", and %d more", more)
		}
		return s
	}
	var parts []string
	if total > 0 {
		noun := "packages"
		if total == 1 {
			noun = "package"
		}
		parts = append(parts, fmt.Sprintf("%d %s over: %s", total, noun, joined(total, listed)))
	}
	if wallTotal > 0 {
		parts = append(parts, joined(wallTotal, wallListed))
	}
	if onceTotal > 0 {
		parts = append(parts, joined(onceTotal, onceListed))
	}
	if r.Unreadable != "" {
		if len(r.Over) == 0 {
			parts = append(parts, "nothing was judged: "+r.Unreadable)
		} else {
			parts = append(parts, "that part of the run could not be read: "+r.Unreadable)
		}
	}
	return Item{
		Key:      "tier-budget:over",
		Kind:     KindTierBudgetOver,
		Severity: SeverityLow,
		Summary:  "unit tier time budget: " + strings.Join(parts, "; "),
	}, true
}

const tierBudgetStaleAfter = 72 * time.Hour

// TierBudgetStaleItem returns an item when the daily unit tier time-budget check has no finished record within tierBudgetStaleAfter of now or has none at all, and none when the log was unreadable.
func TierBudgetStaleItem(r tiersweep.BudgetRecord, now time.Time) (Item, bool) {
	if r.Unreadable != "" || (!r.At.IsZero() && now.Sub(r.At) <= tierBudgetStaleAfter) {
		return Item{}, false
	}
	summary := "unit tier time budget: no check has finished yet"
	if !r.At.IsZero() {
		summary = "unit tier time budget: no check has finished since " + r.At.Format(time.RFC3339)
	}
	return Item{Key: "tier-budget:stale", Kind: KindTierBudgetOver, Severity: SeverityLow, Summary: summary}, true
}
