package cloudledger

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"
)

// OffMaxAge bounds the age of an app's skip/app_off line: the release bot runs
// every 30 minutes, so a line older than this no longer says the app is off.
const OffMaxAge = 75 * time.Minute

// errNotLister is a source that cannot name its apps.
var errNotLister = errors.New("cloudledger: source cannot list its apps")

// OffApps returns, in name order, the apps whose newest release line is a skip
// with reason app_off no older than OffMaxAge at now, joining the read failures
// that left other apps on; ErrNoRelease is not a failure.
func OffApps(ctx context.Context, s Source, now time.Time) ([]string, error) {
	lister, ok := s.(ReleaseLister)
	if !ok {
		return nil, errNotLister
	}
	apps, err := lister.Apps(ctx)
	if err != nil {
		return nil, fmt.Errorf("cloudledger: list apps: %w", err)
	}
	var off []string
	var errs []error
	for _, app := range apps {
		rel, err := s.LastRelease(ctx, app)
		if err != nil {
			if !errors.Is(err, ErrNoRelease) {
				errs = append(errs, fmt.Errorf("cloudledger: app %q: %w", app, err))
			}
			continue
		}
		if rel.off(now) {
			off = append(off, app)
		}
	}
	sort.Strings(off)
	return off, errors.Join(errs...)
}

// off reports whether r is a fresh skip/app_off line at now; a zero time is a
// line whose time did not parse and cannot be fresh.
func (r Release) off(now time.Time) bool {
	if r.At.IsZero() || r.Action != "skip" || r.Reason != "app_off" {
		return false
	}
	return now.Sub(r.At) <= OffMaxAge
}
