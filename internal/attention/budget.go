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

// TierBudgetItem returns an item for a budget run with confirmed non-wall overruns, wall overruns of packages with no CPU overrun, or an unreadable log, listing confirmed packages then wall-only overruns then the unreadable cause and saying nothing was judged only when Over is empty, and none otherwise (hq-jk295).
func TierBudgetItem(r tiersweep.BudgetRecord) (Item, bool) {
	cpu := map[string]bool{}
	for _, o := range r.Over {
		if o.Kind == "cpu" {
			cpu[o.Package] = true
		}
	}
	var listed, wallListed []string
	total, wallTotal := 0, 0
	for _, o := range r.Over {
		if o.Kind == "wall" {
			if cpu[o.Package] {
				continue
			}
			wallTotal++
			if len(wallListed) < tierBudgetListMax {
				wallListed = append(wallListed, fmt.Sprintf("wall only, no bead: %s %ss", o.Package, strconv.FormatFloat(o.Seconds, 'f', -1, 64)))
			}
			continue
		}
		if !o.Confirmed {
			continue
		}
		total++
		if len(listed) < tierBudgetListMax {
			listed = append(listed, fmt.Sprintf("%s (%s %ss)", o.Package, o.Kind, strconv.FormatFloat(o.Seconds, 'f', -1, 64)))
		}
	}
	if total == 0 && wallTotal == 0 && r.Unreadable == "" {
		return Item{}, false
	}
	var parts []string
	if total > 0 {
		noun := "packages"
		if total == 1 {
			noun = "package"
		}
		over := fmt.Sprintf("%d %s over: %s", total, noun, strings.Join(listed, ", "))
		if more := total - len(listed); more > 0 {
			over += fmt.Sprintf(", and %d more", more)
		}
		parts = append(parts, over)
	}
	if wallTotal > 0 {
		wall := strings.Join(wallListed, ", ")
		if more := wallTotal - len(wallListed); more > 0 {
			wall += fmt.Sprintf(", and %d more", more)
		}
		parts = append(parts, wall)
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

// TierBudgetStaleItem returns an item when the daily unit tier time-budget check has no finished record within tierBudgetStaleAfter of now or has none at all, and none when the log was unreadable (hq-jk295).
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
