package daemon

import (
	"context"
	"time"
)

// imagePinsBehindSince answers the oldest committer time in pin..tip after
// fetching the pair; a failed fetch and a failed log are errors (gt-5bptw4).
func (d *Daemon) imagePinsBehindSince(ctx context.Context) func(url, pin, tip string) (time.Time, error) {
	return func(url, pin, tip string) (time.Time, error) {
		repo, err := d.imagePinsFetchPair(ctx, url, pin, tip)
		if err != nil {
			return time.Time{}, err
		}
		return d.imagePinsOldestLog(ctx, repo, pin, tip)
	}
}
