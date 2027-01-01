package landworker

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// batcher lands several waiting works in one pass, stacking at most maxStack.
type batcher interface {
	LandBatchUpTo(ctx context.Context, works []land.Work, maxStack int) ([]land.BatchOutcome, error)
}

var _ batcher = (*land.Lander)(nil)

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

// batchCollectLimit is how many collected works handOff holds before it
// flushes an offer.
const batchCollectLimit = 8

// handOff lands work now for a stored-only pass, else collects it for the
// pass's batch and flushes every batchCollectLimit works when batchSize is 2
// or more, else every work; it reports whether it collected.
func (w *Worker) handOff(ctx context.Context, work land.Work, issue *beads.Issue, storedOnly bool, rep *Report) bool {
	if storedOnly {
		w.landOne(ctx, work, rep)
		return false
	}
	w.batch = append(w.batch, batchItem{work, issue})
	limit := 1
	if w.batchSize() >= 2 {
		limit = batchCollectLimit
	}
	if len(w.batch) >= limit {
		w.flushBatch(ctx, rep)
	}
	return true
}

// stopped reports whether the pass is draining or its context is done, so no
// further landing may start.
func (w *Worker) stopped(ctx context.Context) bool {
	return w.draining() || ctx.Err() != nil
}

// flushBatch lands the collected works: first every work labeled LabelRevert
// lands alone, then the rest go to LandBatchUpTo with batchSize, a lone work
// or a batch size under 2 through landOne, until none is left; a work left
// past a full batch is offered again. Once the pass is draining or canceled it
// starts no further landing and drops the works it has not started: a dropped
// work keeps its ready label, gets no outcome memo, and a later pass lists it
// again. Each started work's outcome memo is recorded once its landing settles.
func (w *Worker) flushBatch(ctx context.Context, rep *Report) {
	items := w.batch
	w.batch = nil
	if len(items) == 0 || w.stopped(ctx) {
		return
	}
	handled := make(map[string]bool, len(items))
	var offer []batchItem
	for _, it := range items {
		if !beads.HasLabel(it.issue, LabelRevert) {
			offer = append(offer, it)
			continue
		}
		if w.stopped(ctx) {
			break
		}
		w.landOneActive(ctx, it.work, rep)
		handled[it.work.BeadID] = true
	}
	for len(offer) > 0 && !w.stopped(ctx) {
		if len(offer) == 1 || w.batchSize() < 2 {
			for _, it := range offer {
				if w.stopped(ctx) {
					break
				}
				w.landOneActive(ctx, it.work, rep)
				handled[it.work.BeadID] = true
			}
			break
		}
		ids, next := w.landBatch(ctx, offer, rep)
		for _, id := range ids {
			handled[id] = true
		}
		offer = next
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

// landBatch offers items to LandBatchUpTo once with batchSize, settles each
// non-Left outcome as a landing would, lands each other Left work through
// landOne in order until the pass is draining or canceled, and returns the
// beads it handled and the Left works after a full batch's last member for the
// next offer. LandBatchUpTo's error rides the one batch log line only; a work
// with no outcome is Left. A dropped work is absent from both returns.
func (w *Worker) landBatch(ctx context.Context, items []batchItem, rep *Report) ([]string, []batchItem) {
	works := make([]land.Work, len(items))
	for i, it := range items {
		works[i] = it.work
	}
	defer w.recoverLanding(rep, works...)
	timeout := w.LandTimeout
	if timeout <= 0 {
		timeout = DefaultLandTimeout
	}
	size := w.batchSize()
	// Each work the batch may stack gets the time one landing gets alone: a
	// deadline ceiling for the batch, not a wait, so it is not timed out where
	// its singles pass.
	lctx, cancel := context.WithTimeout(ctx, timeout*time.Duration(min(len(works), size)))
	end := w.markActive(works[0].BeadID)
	defer end()
	outcomes, batchErr := w.Lander.(batcher).LandBatchUpTo(lctx, works, size)
	cancel()
	var settled, left []land.BatchOutcome
	var leftAt []int
	var top string
	var landed, counted int
	lastBatched := -1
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
		if len(o.Result.BatchBeads) > 0 {
			counted++
			lastBatched = i
		}
		if o.Left {
			left = append(left, o)
			leftAt = append(leftAt, i)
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
	// A full batch that hit its cap left the works listed after its last member
	// for the next offer; every other Left work lands alone, in order, right
	// after the batch.
	full := counted == size
	var next []batchItem
	for k, o := range left {
		if w.stopped(ctx) {
			break
		}
		if full && leftAt[k] > lastBatched {
			next = append(next, items[leftAt[k]])
			continue
		}
		w.landOneActive(ctx, o.Work, rep)
		handled = append(handled, o.Work.BeadID)
	}
	return handled, next
}
