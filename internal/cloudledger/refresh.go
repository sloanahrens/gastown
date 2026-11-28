package cloudledger

import (
	"context"
	"errors"
	"time"
)

// RefreshOffDir writes the apps OffApps reads from s to dir as the off markers,
// and reports dir as ready only when this call's write landed: a partial read
// still writes the apps it confirmed, while a failed write leaves ready false
// so the caller does not read markers the write never replaced.
func RefreshOffDir(ctx context.Context, s Source, dir string, now time.Time) (ready bool, err error) {
	apps, readErr := OffApps(ctx, s, now)
	if writeErr := WriteOffDir(dir, apps); writeErr != nil {
		return false, errors.Join(readErr, writeErr)
	}
	return true, readErr
}
