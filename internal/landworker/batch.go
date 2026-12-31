package landworker

import (
	"context"
	"fmt"
	"strings"
	"time"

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

// stopped reports whether the pass is draining or its context is done, so no
// further landing may start.
func (w *Worker) stopped(ctx context.Context) bool {
	return w.draining() || ctx.Err() != nil
}

// flushBatch lands collected works in order, in chunks of batchSize: one goes
// to landOne, more to landBatch. Once the pass is draining or canceled it
// starts no further landing and drops the works it has not started: a dropped
// work keeps its ready label, gets no outcome memo, and a later pass lists it
// again. Each started work's outcome memo is recorded once its landing settles.
func (w *Worker) flushBatch(ctx context.Context, rep *Report) {
	items := w.batch
	w.batch = nil
	if len(items) == 0 || w.stopped(ctx) {
		return
	}
	works := make([]land.Work, len(items))
	for i, it := range items {
		works[i] = it.work
	}
	handled := make(map[string]bool, len(items))
	for _, chunk := range chunkWorks(works, w.batchSize()) {
		if w.stopped(ctx) {
			break
		}
		if len(chunk) == 1 {
			w.landOneActive(ctx, chunk[0], rep)
			handled[chunk[0].BeadID] = true
		} else {
			for _, id := range w.landBatch(ctx, chunk, rep) {
				handled[id] = true
			}
		}
	}
	for _, it := range items {
		if handled[it.work.BeadID] {
			w.rememberOutcome(it.issue)
		}
	}
}

// markActive reports beadID through Active when set and returns the function
// that clears it. A mark made while beadID is already active owns nothing: it
// reports nothing and its function does nothing, so only the call that
// reported the id clears it and a landing started while the bead's own
// processing holds it folds into that window. A mark with no bead id owns
// nothing either. A mark for another bead made inside an open window reports
// its own id and, when it ends, hands Active back to the bead that held it,
// so the outer window is never cleared from inside.
func (w *Worker) markActive(beadID string) func() {
	if w.Active == nil || beadID == "" || w.activeBead == beadID {
		return func() {}
	}
	outer := w.activeBead
	w.activeBead = beadID
	w.Active(beadID)
	ended := false
	return func() {
		if ended || w.activeBead != beadID {
			return
		}
		ended = true
		w.activeBead = outer
		w.Active(outer)
	}
}

// landOneActive lands work through landOne between Active(work.BeadID) and
// Active("") when Active is set.
func (w *Worker) landOneActive(ctx context.Context, work land.Work, rep *Report) {
	end := w.markActive(work.BeadID)
	defer end()
	w.landOne(ctx, work, rep)
}

// landBatch calls LandBatch once, settles each non-Left outcome as a landing
// would, then lands each Left work through landOne in order until the pass is
// draining or canceled, dropping the Left works it does not start. LandBatch's
// error rides the one batch log line only; a work with no outcome is Left. It
// returns the beads it started or settled; the dropped ones are absent.
func (w *Worker) landBatch(ctx context.Context, works []land.Work, rep *Report) []string {
	defer w.recoverLanding(rep, works...)
	timeout := w.LandTimeout
	if timeout <= 0 {
		timeout = DefaultLandTimeout
	}
	// Each member gets the time one landing gets alone: a deadline ceiling
	// for the batch, not a wait, so it is not timed out where its singles pass.
	lctx, cancel := context.WithTimeout(ctx, timeout*time.Duration(len(works)))
	end := w.markActive(works[0].BeadID)
	defer end()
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
	// A counted outcome is one of the batch's own landings: Result.BatchBeads
	// names the batch a push landed together, and an earlier landing finished
	// beside it has none.
	var landedMembers []land.BatchOutcome
	for _, o := range settled {
		if len(o.Result.BatchBeads) == 0 {
			continue
		}
		if oc := classify(ctx, o.Err); oc == outLanded || oc == outRecordIncomplete {
			landedMembers = append(landedMembers, o)
		}
	}
	batched := len(landedMembers) > 0
	handled := make([]string, 0, len(works))
	for _, o := range settled {
		w.settleLanding(ctx, o.Work, o.Result, o.Err, rep, batched)
		handled = append(handled, o.Work.BeadID)
	}
	if batched {
		// One push landed the whole batch: follow the top member once, with the
		// first landed member's base, the tip the batch was built on.
		topMember := landedMembers[len(landedMembers)-1]
		res := topMember.Result
		res.Base = landedMembers[0].Result.Base
		w.followTarget(ctx, topMember.Work, res)
	}
	end()
	for _, o := range left {
		if w.stopped(ctx) {
			break
		}
		w.landOneActive(ctx, o.Work, rep)
		handled = append(handled, o.Work.BeadID)
	}
	return handled
}
