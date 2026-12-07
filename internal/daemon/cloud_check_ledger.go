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

// cloudLedgerReleaseStaleAfter bounds the release bot's newest row at four runs
// of its 30 minute cadence (gt-wz1j7i).
const cloudLedgerReleaseStaleAfter = 2 * time.Hour

// cloudLedgerStale says whether the cloud ledger still receives the patrol's
// rows and, when the source lists its apps, the release bot's rows. Any read
// error but a missing heartbeat or release is returned, never read as fresh.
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
	lister, ok := source.(cloudledger.ReleaseLister)
	if !ok {
		return "", false, nil
	}
	apps, err := lister.Apps(ctx)
	if err != nil {
		return "", false, err
	}
	var newest time.Time
	for _, app := range apps {
		rel, err := source.LastRelease(ctx, app)
		if err != nil {
			if !errors.Is(err, cloudledger.ErrNoRelease) {
				return "", false, err
			}
			continue
		}
		if rel.At.After(newest) {
			newest = rel.At
		}
	}
	if newest.IsZero() {
		return "cloud ledger: no release bot row recorded", true, nil
	}
	if age := now.Sub(newest); age > cloudLedgerReleaseStaleAfter {
		return fmt.Sprintf("cloud ledger: newest release bot row is %s old", age.Round(time.Second)), true, nil
	}
	return "", false, nil
}
