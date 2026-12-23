package daemon

import (
	"slices"
	"testing"
)

// tickerGuardExempt are ticker patrols the guard does not require in
// jobOverdueTickerJobs or in evaluatePatrolDue. Each entry says why.
var tickerGuardExempt = map[string]bool{
	// spec_dispatch has its own start grace (jobOverdueSpecDispatchAfterStart), not the table's one-cadence rule.
	"spec_dispatch": true,
}

// TestEveryTickerPatrolIsInTheTableOrPersisted fails, naming the patrol, when a patrol
// that starts a ticker is neither in jobOverdueTickerJobs nor decides its due time with
// evaluatePatrolDue (gt-ifdede). The guard walks the literal patrolTicker names plus
// patrolTickerAlways(), which covers the patrols that pass a named constant or make their
// ticker with clk().NewTicker. A patrol whose ticker is an inline time.NewTicker in Run and
// is not in patrolTickerAlways() is outside what this guard can see: a new patrol should go
// through patrolTicker or be added to patrolTickerAlways().
func TestEveryTickerPatrolIsInTheTableOrPersisted(t *testing.T) {
	t.Parallel()
	names := append(tickerPatrolNames(t, "."), patrolTickerAlways()...)
	slices.Sort(names)
	names = slices.Compact(names)
	persisted := persistedDueNames(t, ".")
	for _, name := range names {
		if jobOverdueTickerJobs[name] || persisted[name] || tickerGuardExempt[name] {
			continue
		}
		t.Errorf("patrol %q starts a ticker but is not in jobOverdueTickerJobs and does not use evaluatePatrolDue", name)
	}
}
