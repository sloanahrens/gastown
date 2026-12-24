package landworker

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// polecatRefPrefix is the origin ref space of a polecat's work branches; a
// branch is polecat/<polecat>/<bead>+<mutation>.
const polecatRefPrefix = "refs/heads/polecat/"

// RemoteRef is an origin ref and the commit it points at.
type RemoteRef struct {
	Name string
	Hash string
}

// reapBeadBranches deletes origin's branches for a bead that has just landed:
// the branch it landed and every earlier attempt for the bead, which no later
// landing preserves because a rework is pushed to a new branch. The head that
// landed stays reachable at refs/landed/<bead>, written by Land before this
// reap can run (gt-as9v8), so the delete takes no history with it. The rig
// repository's copy of the branch that landed goes with it, and only that one
// (deleteLocalBranch, gt-kne58, gt-xpmr7): reaping origin alone left every
// branch the rig ever pushed in its refs/heads forever, and taking the rig's
// copy of an earlier attempt would drop whatever the seat made past the head
// that landed. Best effort: a failed list or delete is logged, and the
// landing's record is already written, so nothing here fails or re-delays it.
//
// A branch another open ready-to-land bead names is kept, on origin and in the
// rig repository alike: that bead's work is on it, and the landed bead's id in
// the name proves nothing about whose commits it holds (gt-9c46mz). The name
// is read from the bead's READY TO LAND block, or, when that block is absent or
// does not parse, from its notes (gt-ebg6yx). A ready list that cannot be read
// keeps every branch of the reap, because an answer that was not read cannot
// clear a branch.
//
// It returns every branch it found for the bead, deleted or not, so the
// landing path can also refresh the seat of each polecat that authored one
// (gt-fn9e6.55).
func (w *Worker) reapBeadBranches(beadID string) []string {
	if beadID == "" {
		return nil
	}
	refs, err := w.Remote.ListRemoteRefs(polecatRefPrefix)
	if err != nil {
		w.logf("%s: listing the polecat branches to delete: %v", beadID, err)
		return nil
	}
	var mine []RemoteRef
	var found []string
	for _, ref := range refs {
		if !branchForBead(ref.Name, beadID) {
			continue
		}
		mine = append(mine, ref)
		found = append(found, strings.TrimPrefix(ref.Name, "refs/heads/"))
	}
	if len(mine) == 0 {
		return nil
	}
	holders, err := w.readyBranchHolders(beadID)
	if err != nil {
		w.logf("%s: kept its polecat branches %s: listing %s beads: %v", beadID, strings.Join(found, ", "), land.LabelReadyToLand, err)
		return found
	}
	deleted := 0
	for _, ref := range mine {
		branch := strings.TrimPrefix(ref.Name, "refs/heads/")
		if holder, held := holders[branch]; held {
			w.logf("%s: kept %s: ready-to-land bead %s names it", beadID, branch, holder)
			continue
		}
		if err := w.Remote.DeleteRemoteBranchIfAt(branch, ref.Hash); err != nil {
			w.logf("%s: deleting %s on origin: %v", beadID, branch, err)
		} else {
			deleted++
		}
		// The local half runs whether or not origin's delete did: a branch
		// already gone from origin is exactly one the rig still holds.
		w.deleteLocalBranch(beadID, branch, ref.Hash, false, w.logf)
	}
	if deleted > 0 {
		w.logf("%s: deleted %d stale polecat branch(es) on origin", beadID, deleted)
	}
	return found
}

// readyBranchHolders maps each polecat branch an open ready-to-land bead other
// than beadID holds to that bead's id. A bead holds the branch its last READY
// TO LAND block names, and — when that block is absent or does not parse — any
// polecat branch its notes name, because the notes are then the only place the
// branch is written and the work is still on it (gt-ebg6yx). The list is the
// landing pass's own (the label, every status but closed), so a deferred bead
// that still waits to land holds its branch too.
func (w *Worker) readyBranchHolders(beadID string) (map[string]string, error) {
	issues, err := w.Beads.List(beads.ListOptions{Label: land.LabelReadyToLand, Priority: -1})
	if err != nil {
		return nil, err
	}
	holders := map[string]string{}
	for _, issue := range issues {
		if issue == nil || issue.ID == beadID {
			continue
		}
		if work, ok := land.ParseReadyNote(issue.Notes); ok {
			holders[work.Branch] = issue.ID
			continue
		}
		for _, branch := range polecatBranchesIn(issue.Notes) {
			holders[branch] = issue.ID
		}
	}
	return holders, nil
}

// polecatBranchesIn returns each polecat branch the free text notes names, once
// each, in the order it first appears. A branch name carries no space, so each
// whitespace-separated field is read with the punctuation prose wraps a name in
// trimmed off, and only a name shaped like a polecat branch — the rule
// beadForBranch reads a branch by — is returned.
func polecatBranchesIn(notes string) []string {
	var found []string
	seen := map[string]bool{}
	for _, field := range strings.Fields(notes) {
		field = strings.Trim(field, "`'\"()[]<>{},;:.*")
		i := strings.Index(field, polecatBranchPrefix)
		if i < 0 {
			continue
		}
		name := field[i:]
		if seen[name] || beadForBranch(name) == "" {
			continue
		}
		seen[name] = true
		found = append(found, name)
	}
	return found
}

// deleteLocalBranch deletes the rig repository's copy of a polecat branch
// whose origin copy has just been reaped (gt-kne58), keeping the branch
// unless its tip holds nothing the landed head lacks. The landing reap and
// the leftover sweep both come through here, so the rig repository loses a
// branch only by one rule; logf is the caller's, because the sweep reports a
// branch at most once a run and the reap reports every bead once.
//
// A branch goes only while its tip is the landed head — the commit whose
// content the landing took — or an ancestor of it (gt-jczy2c): either way the
// head already holds every commit the delete takes, so nothing the target
// does not hold is dropped. The delete is pinned at that tip: a seat that
// committed past the head it landed carries work no landing took, and the rig
// repository's copy is then the only one left, while a branch that moves
// between the check and the delete fails the pin and is kept (gt-xpmr7).
// Git's own merged test can stand in for neither:
// git branch -d reads the repository's own HEAD branch, which here is the rig
// repository's main, and a landing moves the target on the remote, not here
// (gt-22ewa). Everything else keeps the branch, every lookup failure
// included: an unmerged branch deleted by mistake is the one outcome nothing
// here can undo.
func (w *Worker) deleteLocalBranch(beadID, branch, hash string, provenByCaller bool, logf func(format string, args ...any)) {
	head, unproven := w.landedHead(beadID, hash, provenByCaller)
	if unproven != "" {
		logf("%s: kept local %s: %s", beadID, branch, unproven)
		return
	}
	tip, err := w.Remote.LocalBranchTip(branch)
	if err != nil {
		logf("%s: kept local %s: reading it: %v", beadID, branch, err)
		return
	}
	if tip == "" {
		// Already gone: a branch reaped twice has nothing to take again, and
		// that is not an error (gt-kne58).
		return
	}
	if tip != head {
		behind, err := w.Remote.IsAncestor(tip, head)
		if err != nil {
			logf("%s: kept local %s: reading whether its tip %s is behind the landed head %s: %v", beadID, branch, short(tip), short(head), err)
			return
		}
		if !behind {
			logf("%s: kept local %s: its tip %s is not the landed head %s", beadID, branch, short(tip), short(head))
			return
		}
	}
	deleted, err := w.Remote.DeleteLocalBranch(branch, tip)
	if err != nil {
		logf("%s: keeping the local %s: %v", beadID, branch, err)
		return
	}
	if deleted {
		logf("%s: deleted the local polecat branch %s", beadID, branch)
	}
}

// landedHead is the commit a polecat branch of beadID is a copy of: the head
// that landed there, which alone earns the branch its delete. head is "" and
// unproven says what stopped the search when nothing proves one.
//
// provenByCaller is a proof the caller already holds — the sweep passes the
// hash it reached here on, having read the target's content — and a caller
// with none passes false to have one looked for: the head the landings file's
// latest record for the bead names, or, where there is no record, the hash
// itself, where the branch the worker lands contains it. The record's head
// and not the record (gt-xpmr7): the bead having landed somewhere says
// nothing about the branch in hand, which may be an earlier attempt the
// landing never took.
func (w *Worker) landedHead(beadID, hash string, provenByCaller bool) (head, unproven string) {
	if provenByCaller {
		return hash, ""
	}
	if w.Landings != nil {
		rec, found, err := w.Landings.LatestForBead(beadID)
		if err != nil {
			return "", fmt.Sprintf("reading the landings file: %v", err)
		}
		if found {
			if rec.Head == "" {
				return "", "its landing record names no head"
			}
			return rec.Head, ""
		}
	}
	if w.WatchTarget == "" {
		return "", "no landing record and no branch to have merged it into"
	}
	merged, err := w.Remote.Contains(w.WatchTarget, hash)
	if err != nil {
		return "", fmt.Sprintf("testing it against %s: %v", w.WatchTarget, err)
	}
	if !merged {
		return "", "not merged"
	}
	return hash, ""
}

// polecatBranchPrefix is polecatRefPrefix as a branch is named: without the
// refs/heads/ its ref hangs under.
const polecatBranchPrefix = "polecat/"

// authorPolecat returns the polecat a polecat branch names, or "" when branch
// is not one. A branch is polecat/<polecat>/<bead>+<mutation>.
func authorPolecat(branch string) string {
	rest, ok := strings.CutPrefix(branch, polecatBranchPrefix)
	if !ok {
		return ""
	}
	polecat, _, ok := strings.Cut(rest, "/")
	if !ok {
		return ""
	}
	return polecat
}

// branchForBead reports whether a full origin ref name is a polecat branch for
// beadID: polecat/<polecat>/<beadID>+<mutation>. The id is matched through its
// "+" so a child such as gt-x.10 is never taken for gt-x.1.
func branchForBead(refName, beadID string) bool {
	rest, ok := strings.CutPrefix(refName, polecatRefPrefix)
	if !ok {
		return false
	}
	worker, bead, ok := strings.Cut(rest, "/")
	if !ok || worker == "" {
		return false
	}
	return strings.HasPrefix(bead, beadID+"+")
}

// beadForBranch is the bead a polecat branch names, "" when branch is not one.
// The id from the branch reaches bd as an argument, and a branch name is
// whatever its pusher made it, so an id starting with "-" (which bd would read
// as a flag) is no id at all.
func beadForBranch(branch string) string {
	rest, ok := strings.CutPrefix(branch, polecatBranchPrefix)
	if !ok {
		return ""
	}
	polecat, rest, ok := strings.Cut(rest, "/")
	if !ok || polecat == "" {
		return ""
	}
	bead, mutation, ok := strings.Cut(rest, "+")
	if !ok || bead == "" || mutation == "" || !startsBeadID(bead[0]) {
		return ""
	}
	return bead
}

// startsBeadID reports whether c can open a bead id: an alphanumeric, never
// the "-" of a flag.
func startsBeadID(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// BeadForBranch returns the bead that beadForBranch reads from a polecat
// branch, "" when branch is not one. It is exported so a test outside this
// package — internal/sling's parity test — can call the landing worker's
// parser; run.go does not import landworker (gt-iy9apl).
func BeadForBranch(branch string) string {
	return beadForBranch(branch)
}

// DefaultSweepInterval is how often a worker sweeps origin for leftover
// polecat branches when Worker.SweepInterval is unset.
const DefaultSweepInterval = time.Hour

// leftoverBranchMinAge is how old a branch tip must be before the sweep may
// delete it: a branch pushed minutes ago may belong to a landing or a rework
// still in flight.
const leftoverBranchMinAge = time.Hour

// sweepIfDue runs the leftover-branch sweep when SweepInterval has elapsed
// since the last one. The first pass of a worker run sweeps whatever the
// interval, because the run starts after a restart and a restart is what
// leaves a just-landed bead's branches behind.
// A non-empty queue sweeps past the interval; sweptAt is stamped by the
// queue's listing and by the pass's end (gt-j06rsg).
func (w *Worker) sweepIfDue(ctx context.Context) {
	if w.WatchTarget == "" || ctx.Err() != nil {
		return
	}
	interval := w.SweepInterval
	if interval <= 0 {
		interval = DefaultSweepInterval
	}
	// The local sweep runs in each pass that is about to list origin, before the listing, so leftovers found there never stop it.
	// Passes that only work through that list skip it; the list shrinks five a pass, and the next listing runs the local sweep again.
	empty := len(w.sweepQueue) == 0
	if empty && !w.sweptAt.IsZero() && w.now().Sub(w.sweptAt) < interval {
		return
	}
	prefetched := false
	if empty {
		// A failed fetch ends the pass: the origin step judges nothing without
		// it, and a second try in the same pass only doubles a failing call.
		if err := w.sweepLocalBranches(); err != nil {
			w.sweptAt = w.now()
			return
		}
		prefetched = true
	}
	w.sweepLeftoverBranches(ctx, prefetched)
	w.sweptAt = w.now()
}

// sweepLocalBranches deletes the rig repository's local polecat branches that
// are contained in the watch target and checked out nowhere, each pinned at
// the tip the listing returned. It runs at the listing interval and returns
// the target fetch's error, after logging it; on that error sweepIfDue skips
// the origin step too, and both are retried next interval.
func (w *Worker) sweepLocalBranches() error {
	if err := w.Remote.FetchTarget(w.WatchTarget); err != nil {
		w.logf("local polecat branches: fetching %s: %v", w.WatchTarget, err)
		return err
	}
	tips, err := w.Remote.MergedPolecatBranches(w.WatchTarget)
	if err != nil {
		w.logf("local polecat branches: listing those contained in %s: %v", w.WatchTarget, err)
		return nil
	}
	deleted := 0
	for _, tip := range tips {
		ok, err := w.Remote.DeleteLocalBranch(tip.Name, tip.Tip)
		if err != nil {
			w.logf("local polecat branch %s: deleting: %v", tip.Name, err)
			continue
		}
		if ok {
			deleted++
		}
	}
	// A pass that deletes nothing logs nothing, on purpose.
	if deleted > 0 {
		w.logf("deleted %d local polecat branch(es) contained in %s", deleted, w.WatchTarget)
	}
	return nil
}

// sweepBatchSize is how many queued leftover branches one sweep pass answers.
const sweepBatchSize = 5

// sweepQueueDue answers the next batch of leftover polecat branches to judge.
// It lists origin only when the queue is empty and the interval since the last
// listing has passed (the first call always lists), forgetting a remembered
// branch the listing no longer shows, then keeping beadForBranch's refs but
// one the merge test answered not merged at its hash; the caller takes
// answered refs off, and a failed listing is logged, queues nothing and waits.
func (w *Worker) sweepQueueDue() []RemoteRef {
	if len(w.sweepQueue) == 0 {
		interval := w.SweepInterval
		if interval <= 0 {
			interval = DefaultSweepInterval
		}
		if now := w.now(); w.sweptAt.IsZero() || now.Sub(w.sweptAt) >= interval {
			w.sweptAt = now
			refs, err := w.Remote.ListRemoteRefs(polecatRefPrefix)
			if err != nil {
				w.logf("queueing the leftover polecat branches: listing: %v", err)
				return nil
			}
			seen := make(map[string]bool, len(w.sweepNotMerged))
			for _, ref := range refs {
				branch := strings.TrimPrefix(ref.Name, "refs/heads/")
				seen[branch] = true
				if beadForBranch(branch) != "" && w.sweepNotMerged[branch] != ref.Hash {
					w.sweepQueue = append(w.sweepQueue, ref)
				}
			}
			for branch := range w.sweepNotMerged {
				if !seen[branch] {
					delete(w.sweepNotMerged, branch)
				}
			}
		}
	}
	// A copy, so a caller editing its answer cannot overwrite or reorder the
	// queue it is taking from.
	return slices.Clone(w.sweepQueue[:min(sweepBatchSize, len(w.sweepQueue))])
}

// sweepLeftoverBranches deletes a bead's polecat branch on origin and in the
// rig repository for work that is finished and landed, whatever left them
// there: reapBeadBranches runs only in the moment right after a landing, so a
// restart in that window, a bead closed without a landing, and branches
// pushed as transport before the Forgejo cut-over keep their branch forever
// (gt-xz4ir, gt-4j1pl).
// It judges one slice of the queue sweepQueueDue answers, so a pass holds the
// landing worker for a slice; the refs after it stay queued (gt-j06rsg).
//
// Deleting is the riskier half, so a branch goes only when every rule holds:
// its bead is closed or has a landing record, its work is provably on the
// branch the worker lands (WatchTarget), and its tip is older than
// leftoverBranchMinAge. Anything else stays; a branch that is not provably
// merged is reported once per run for a human. The rig repository's own copy
// follows origin's through the reap's local half, so both halves go by one
// rule. Best effort throughout, like reapBeadBranches: a failed list, fetch,
// check or delete is logged and the pass goes on.
//
// The target is fetched once per slice, just before the first merge test; a
// listing that just ran the local sweep has already fetched it (prefetched),
// and fetching per branch made a slice of hundreds pay for the same fetch over
// and over (gt-mcs1uj). A failed fetch judges, deletes and remembers nothing
// of the slice, re-listed next sweep.
func (w *Worker) sweepLeftoverBranches(ctx context.Context, prefetched bool) {
	slice := w.sweepQueueDue()
	if len(slice) == 0 {
		return
	}
	// The beads of this slice's branches with no landing record are read in one
	// batch: one show per branch was about a hundred sequential reads after
	// every start. A store that cannot batch, or a batch that fails, leaves the
	// map empty and sweepBeadDone reads one at a time as before (gt-f5os6z).
	var ids []string
	for _, ref := range slice {
		bead := beadForBranch(strings.TrimPrefix(ref.Name, "refs/heads/"))
		if landed, _ := w.sweepLanded(bead); bead == "" || landed || slices.Contains(ids, bead) {
			continue
		}
		ids = append(ids, bead)
	}
	batch, _ := w.showMultiple(ids)
	deleted := 0
	fetched := prefetched
	for i, ref := range slice {
		// A draining worker is about to restart and a done context has no time
		// left, so the branches after this one stay queued for the next pass.
		if ctx.Err() != nil || w.draining() {
			break
		}
		// Judged, whatever the outcome below, so the next pass answers what
		// follows it on the queue.
		w.sweepQueue = w.sweepQueue[1:]
		branch := strings.TrimPrefix(ref.Name, "refs/heads/")
		bead := beadForBranch(branch)
		if bead == "" {
			continue
		}
		done, err := w.sweepBeadDone(bead, batch)
		if err != nil {
			w.sweepLog(branch, "leftover polecat branch %s: reading bead %s: %v", branch, bead, err)
			continue
		}
		if !done {
			continue
		}
		if !fetched {
			// The merge test reads the rig repository's target, so it is
			// fetched once for the slice, on the first branch that needs it.
			if err := w.Remote.FetchTarget(w.WatchTarget); err != nil {
				w.logf("leftover polecat branches: fetching %s: %v", w.WatchTarget, err)
				// No answer was read: nothing is judged, and the rest of the
				// slice leaves the queue for a later sweep to re-list.
				w.sweepQueue = w.sweepQueue[len(slice)-i-1:]
				break
			}
			fetched = true
		}
		merged, err := w.Remote.BranchLandedOn(w.WatchTarget, branch, ref.Hash)
		if err != nil {
			w.sweepLog(branch, "leftover polecat branch %s: %v", branch, err)
			continue
		}
		if !merged {
			// The one answer worth remembering: not merged, no error. Nothing
			// persists, so a restart judges the branch once more.
			if w.sweepNotMerged == nil {
				w.sweepNotMerged = map[string]string{}
			}
			w.sweepNotMerged[branch] = ref.Hash
			w.sweepLog(branch, "kept %s: not merged into %s", branch, w.WatchTarget)
			continue
		}
		at, err := w.Remote.CommitTime(ref.Hash)
		if err != nil {
			w.sweepLog(branch, "leftover polecat branch %s: reading its tip's time: %v", branch, err)
			continue
		}
		if w.now().Sub(at) < leftoverBranchMinAge {
			continue
		}
		// ref may be minutes old and the delete leases its hash: read the tip again (gt-infrkc).
		tips, err := w.Remote.ListRemoteRefs("refs/heads/" + branch)
		if err != nil {
			w.sweepLog(branch, "leftover polecat branch %s: re-reading its tip: %v", branch, err)
			continue
		}
		pos := slices.IndexFunc(tips, func(tip RemoteRef) bool { return tip.Name == "refs/heads/"+branch })
		if pos < 0 {
			w.sweepLog(branch, "leftover polecat branch %s: already gone", branch)
			continue
		}
		if tips[pos].Hash != ref.Hash {
			w.sweepLog(branch, "kept %s: its tip moved to %s since the sweep read it", branch, tips[pos].Hash)
			continue
		}
		if err := w.Remote.DeleteRemoteBranchIfAt(branch, ref.Hash); err != nil {
			w.sweepLog(branch, "leftover polecat branch %s: deleting: %v", branch, err)
			continue
		}
		w.logf("deleted the leftover polecat branch %s (bead %s)", branch, bead)
		deleted++
		// The rig repository's own copy goes with origin's, through the
		// landing reap's local half so one rule decides what the rig loses:
		// a branch the sweep got this far on is proven done and on the
		// target, and that proof is the one it passes down (gt-4j1pl).
		w.deleteLocalBranch(bead, branch, ref.Hash, true, func(format string, args ...any) {
			w.sweepLog(branch, format, args...)
		})
	}
	if deleted > 0 {
		w.logf("swept %d leftover polecat branch(es) on origin", deleted)
	}
}

// sweepLanded reports whether the landings file records a landing for the bead.
func (w *Worker) sweepLanded(beadID string) (bool, error) {
	if w.Landings == nil {
		return false, nil
	}
	_, found, err := w.Landings.LatestForBead(beadID)
	return found, err
}

// sweepBeadDone reports whether a bead's origin branches are the sweep's
// business: the bead is closed, or the landings file records a landing for
// it. Every other state — open, in progress, blocked, deferred, hooked, or
// one bd cannot answer for — keeps its branches. batch holds the beads the
// sweep read in one call; a bead it lacks is read with Show.
func (w *Worker) sweepBeadDone(beadID string, batch map[string]*beads.Issue) (bool, error) {
	if landed, err := w.sweepLanded(beadID); err != nil {
		return false, err
	} else if landed {
		return true, nil
	}
	issue, ok := batch[beadID]
	if !ok {
		var err error
		if issue, err = w.Beads.Show(beadID); err != nil {
			return false, err
		}
	}
	if issue == nil {
		return false, nil
	}
	return beads.IssueStatus(strings.TrimSpace(issue.Status)).IsTerminal(), nil
}

// sweepLog logs one line about a leftover branch, at most once per branch per
// worker run: the sweep repeats every SweepInterval, and a branch that is
// staying is not news every time.
func (w *Worker) sweepLog(branch, format string, args ...any) {
	if w.sweepLogged == nil {
		w.sweepLogged = map[string]bool{}
	}
	if w.sweepLogged[branch] {
		return
	}
	w.sweepLogged[branch] = true
	w.logf(format, args...)
}
