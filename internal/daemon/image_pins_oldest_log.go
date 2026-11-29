package daemon

import (
	"context"
	"time"
)

// imagePinsOldestLog answers the oldest committer time among the commits in
// pin..tip in repo: git log over that range, parsed by oldestCommitTime
// (gt-vupou8). A failed git call and an output oldestCommitTime refuses are
// both returned as errors.
func (d *Daemon) imagePinsOldestLog(ctx context.Context, repo, pin, tip string) (time.Time, error) {
	out, err := d.imagePinsGit(ctx, repo, "log", "--format=%ct", pin+".."+tip)
	if err != nil {
		return time.Time{}, err
	}
	return oldestCommitTime(out)
}
