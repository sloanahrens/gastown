package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

// recentBirdReviews reads each crew bird's verdicts in the 7 days before now from the town's review log; only a missing log gives no rows and no error.
func recentBirdReviews(townRoot string, now time.Time) ([]land.BirdReview, error) {
	path := land.TownReviewsFile(townRoot).Path
	fh, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("opening review log %s: %w", path, err)
	}
	defer func() { _ = fh.Close() }()
	reviews, err := land.BirdReviews(fh, now.Add(-7*24*time.Hour))
	if err != nil {
		return nil, fmt.Errorf("reading review log %s: %w", path, err)
	}
	return reviews, nil
}
