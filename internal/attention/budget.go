package attention

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/steveyegge/gastown/internal/tiersweep"
)

// tierBudgetListMax caps the confirmed packages the summary lists.
const tierBudgetListMax = 10

// TierBudgetItem returns the single item for a budget run with confirmed overruns or an unreadable log, and none otherwise (hq-jk295).
func TierBudgetItem(r tiersweep.BudgetRecord) (Item, bool) {
	var summary string
	if r.Unreadable != "" {
		summary = "unit tier time budget: nothing was judged: " + r.Unreadable
	} else {
		var listed []string
		total := 0
		for _, o := range r.Over {
			if !o.Confirmed {
				continue
			}
			total++
			if len(listed) < tierBudgetListMax {
				listed = append(listed, fmt.Sprintf("%s (%s %ss)", o.Package, o.Kind, strconv.FormatFloat(o.Seconds, 'f', -1, 64)))
			}
		}
		if total == 0 {
			return Item{}, false
		}
		summary = fmt.Sprintf("unit tier time budget: %d packages over: %s", total, strings.Join(listed, ", "))
		if more := total - len(listed); more > 0 {
			summary += fmt.Sprintf(", and %d more", more)
		}
	}
	return Item{
		Key:      "tier-budget:over",
		Kind:     KindTierBudgetOver,
		Severity: SeverityLow,
		Summary:  summary,
	}, true
}
