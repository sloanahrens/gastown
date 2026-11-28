package daemon

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/attention"
)

// attentionSlowestLogged is how many collector runs the budget line names.
const attentionSlowestLogged = 3

// timeAttentionCollectors wraps every collector so its run is timed, and
// returns the wrapped set and a func naming the three slowest runs, longest
// first, as "<kind> <duration>, ..." (gt-y5g5rt). A collector the tick never
// started is not named.
func timeAttentionCollectors(collectors []attentionCollector, clk clockwork.Clock) ([]attentionCollector, func() string) {
	type run struct {
		kind attention.Kind
		took time.Duration
	}
	var (
		mu   sync.Mutex
		runs []run
	)
	wrapped := make([]attentionCollector, len(collectors))
	for i, c := range collectors {
		collect := c.collect
		c.collect = func(ctx context.Context) ([]attention.Item, error) {
			start := clk.Now()
			items, err := collect(ctx)
			took := clk.Since(start)
			mu.Lock()
			runs = append(runs, run{kind: c.kind, took: took})
			mu.Unlock()
			return items, err
		}
		wrapped[i] = c
	}
	summary := func() string {
		mu.Lock()
		ranked := append([]run(nil), runs...)
		mu.Unlock()
		sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].took > ranked[j].took })
		if len(ranked) > attentionSlowestLogged {
			ranked = ranked[:attentionSlowestLogged]
		}
		parts := make([]string, 0, len(ranked))
		for _, r := range ranked {
			parts = append(parts, fmt.Sprintf("%s %s", r.kind, r.took.Round(time.Millisecond)))
		}
		return strings.Join(parts, ", ")
	}
	return wrapped, summary
}

// attentionAuditLine renders how long the resolved-FAIL risk audit before the
// collectors took, for a tick whose context is done. A live tick returns "", so
// the line reports an overrun and not every tick's timing (gt-g8yqiq).
func attentionAuditLine(ctxErr error, took time.Duration) string {
	if ctxErr == nil {
		return ""
	}
	return fmt.Sprintf("attention: risk audit took %s", took.Round(time.Millisecond))
}
