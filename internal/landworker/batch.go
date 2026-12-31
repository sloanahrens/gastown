package landworker

import (
	"context"
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// batcher lands several waiting works in one pass.
type batcher interface {
	LandBatch(ctx context.Context, works []land.Work) ([]land.BatchOutcome, error)
}

// batchItem is a collected work and the listed row it came from, whose outcome
// memo is recorded once the landing settles.
type batchItem struct {
	work  land.Work
	issue *beads.Issue
}

// batchSize is how many works one pass may land together: BatchMax's answer
// when it is at least 2 and Lander can batch, else 1; draining lands one.
func (w *Worker) batchSize() int {
	if w.draining() || w.BatchMax == nil {
		return 1
	}
	n := w.BatchMax()
	if n < 2 {
		return 1
	}
	if _, ok := w.Lander.(batcher); !ok {
		return 1
	}
	return n
}

// chunkWorks cuts works into consecutive chunks of at most size, keeping order; a size under 2 gives one each.
func chunkWorks(works []land.Work, size int) [][]land.Work {
	if size < 2 {
		size = 1
	}
	chunks := make([][]land.Work, 0, (len(works)+size-1)/size)
	for start := 0; start < len(works); start += size {
		chunks = append(chunks, works[start:min(start+size, len(works))])
	}
	return chunks
}

// handOff lands work now for a stored-only pass, else collects it for the
// pass's batch and flushes at batchSize; it reports whether it collected.
func (w *Worker) handOff(ctx context.Context, work land.Work, issue *beads.Issue, storedOnly bool, rep *Report) bool {
	if storedOnly {
		w.landOne(ctx, work, rep)
		return false
	}
	w.batch = append(w.batch, batchItem{work, issue})
	if len(w.batch) >= w.batchSize() {
		w.flushBatch(ctx, rep)
	}
	return true
}

// flushBatch lands collected works in order, in chunks of batchSize: one goes
// to landOne, more to landBatch. A stopped pass drops them, and each issue's
// outcome memo is recorded once its landing settles.
func (w *Worker) flushBatch(ctx context.Context, rep *Report) {
	items := w.batch
	w.batch = nil
	if len(items) == 0 {
		return
	}
	if ctx.Err() == nil {
		works := make([]land.Work, len(items))
		for i, it := range items {
			works[i] = it.work
		}
		for _, chunk := range chunkWorks(works, w.batchSize()) {
			if len(chunk) == 1 {
				w.landOne(ctx, chunk[0], rep)
			} else {
				w.landBatch(ctx, chunk, rep)
			}
		}
	}
	for _, it := range items {
		w.rememberOutcome(it.issue)
	}
}

// landBatch calls LandBatch once, settles each non-Left outcome as a landing
// would, then lands each Left work through landOne in order. LandBatch's error
// rides the one batch log line only; a work with no outcome is Left.
func (w *Worker) landBatch(ctx context.Context, works []land.Work, rep *Report) {
	timeout := w.LandTimeout
	if timeout <= 0 {
		timeout = DefaultLandTimeout
	}
	lctx, cancel := context.WithTimeout(ctx, timeout)
	outcomes, batchErr := w.Lander.(batcher).LandBatch(lctx, works)
	cancel()
	var settled, left []land.BatchOutcome
	var top string
	var landed int
	ids := make([]string, 0, len(works))
	for i, work := range works {
		ids = append(ids, work.BeadID)
		o := land.BatchOutcome{Work: work, Left: true}
		if i < len(outcomes) {
			o = outcomes[i]
			if o.Work.BeadID == "" {
				o.Work = work
			}
		}
		if o.Left {
			left = append(left, o)
			continue
		}
		settled = append(settled, o)
		if o.Result.LandedCommit != "" {
			top = o.Result.LandedCommit
		}
		if classify(ctx, o.Err) == outLanded {
			landed++
		}
	}
	summary := fmt.Sprintf("%d landed, %d left", landed, len(left))
	if batchErr != nil {
		summary += fmt.Sprintf(": %v", batchErr)
	}
	w.logf("batch %s: top %s: %s", strings.Join(ids, ","), short(top), summary)
	for _, o := range settled {
		w.settleLanding(ctx, o.Work, o.Result, o.Err, rep)
	}
	for _, o := range left {
		w.landOne(ctx, o.Work, rep)
	}
}
