package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/cloudledger"
)

// cloudLedgerStaleAfter is how old the patrol's heartbeat may be before the
// cloud ledger counts as no longer receiving its rows (gt-ygd53w).
const cloudLedgerStaleAfter = time.Hour

// cloudLedgerStale says whether the cloud ledger still receives the patrol's
// rows, from the age of its heartbeat. Any read error but a missing heartbeat
// is returned, never read as fresh.
func cloudLedgerStale(ctx context.Context, source cloudledger.Source, now time.Time) (line string, stale bool, err error) {
	at, err := source.Heartbeat(ctx)
	if errors.Is(err, cloudledger.ErrNoHeartbeat) {
		return "cloud ledger: no patrol heartbeat recorded", true, nil
	}
	if err != nil {
		return "", false, err
	}
	if age := now.Sub(at); age > cloudLedgerStaleAfter {
		return fmt.Sprintf("cloud ledger: patrol heartbeat is %s old", age.Round(time.Second)), true, nil
	}
	return "", false, nil
}
