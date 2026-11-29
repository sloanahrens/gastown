package daemon

import (
	"fmt"
	"sort"
	"strings"
)

// archiveStepFailure reports whether the history archive step failed. A nil
// unarchived map means archiving is off. Only an export that returned an error
// is a failure: a database the batch bound or the budget left behind keeps its
// watermark for the next cycle. Failures are named in database name order.
func archiveStepFailure(unarchived map[string]bool, outcomes map[string]archiveDatabaseOutcome) error {
	if unarchived == nil {
		return nil
	}
	databases := make([]string, 0, len(outcomes))
	for db := range outcomes {
		databases = append(databases, db)
	}
	sort.Strings(databases)
	var failed []string
	for _, db := range databases {
		outcome := outcomes[db]
		if outcome.commits.err != nil {
			failed = append(failed, db+" dolt_log: "+outcome.commits.err.Error())
		}
		if outcome.events.err != nil {
			failed = append(failed, db+" events: "+outcome.events.err.Error())
		}
	}
	if len(failed) == 0 {
		return nil
	}
	return fmt.Errorf("history archive failed for %d export(s):\n%s", len(failed), strings.Join(failed, "\n"))
}
