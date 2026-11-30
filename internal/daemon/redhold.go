package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/landworker"
	"github.com/steveyegge/gastown/internal/update"
	"github.com/steveyegge/gastown/internal/version"
)

// redHoldSweepCycles is the consecutive red sweep cycles on one rig that hold dispatch.
const redHoldSweepCycles = 2

// redHoldBehind is the number of landings not in the installed build that holds
// dispatch: the deployed daemon has drifted from main.
const redHoldBehind = 100

// redHoldGreenStale is how long a swept rig may go without a fully green cycle
// before dispatch is held.
const redHoldGreenStale = 3 * time.Hour

// redHoldSweep is one rig's sweep history, the newest date its green tip was
// proven, and whether its last result was unread.
type redHoldSweep struct {
	Rig       string
	RedCycles int
	NoResult  bool
	// GreenAt is the newer of the rig's LastGreenAt and LastGreenConfirmedAt; the
	// zero time means the rig has proven no green tip.
	GreenAt time.Time
}

// redHoldInputs is what the triggers decide from.
type redHoldInputs struct {
	Sweeps []redHoldSweep
	// Waiting is the landings on main that are not in the installed build.
	Waiting int
	// WaitingUnread marks the count unread: behind-main keeps its previous
	// reason and every other trigger still reads.
	WaitingUnread bool
	// UpdateOutcome is the last update run's outcome; "", "ok" and "running"
	// are healthy and anything else holds as roll-failed.
	UpdateOutcome string
	// UpdateTarget is the commit the update run rolled to.
	UpdateTarget string
	// ImagesRetries is the failed images builds recorded for one green sha.
	ImagesRetries int
	// PairStuck is the green shas whose image pair never became ready.
	PairStuck []string
	// MainRed is the rigs whose main is red; the caller reads it.
	MainRed []string
}

// redHoldSweepOf converts one rig's sweep record into the evaluator's input; ok
// is false for an unknown record, which the caller leaves out to keep its prior
// state. A RED tier is no-result when the record names tierSweepRunnerNoResult
// as its cause or as its failing name.
func redHoldSweepOf(rig string, st tierSweepState, err error) (redHoldSweep, bool) {
	if err != nil {
		return redHoldSweep{}, false
	}
	s := redHoldSweep{Rig: rig, RedCycles: st.RedCycles}
	for _, tier := range st.Tiers {
		if tier.Verdict != tierSweepRed {
			continue
		}
		if tier.Cause == tierSweepRunnerNoResult || tierSweepNoRunResult(tier) {
			s.NoResult = true
			break
		}
	}
	return s, true
}

// redHoldWaitingKey keys unreadLog for the waiting count; no rig directory name can be it.
const redHoldWaitingKey = "\x00waiting"

// redHoldUpdateKey keys unreadLog for the update outcome; no rig directory name can be it.
const redHoldUpdateKey = "\x00update"

// redHoldMainRedKey keys unreadLog for the main-red read; no rig directory name can be it.
const redHoldMainRedKey = "\x00mainred"

// redHoldSources is where redHoldInputsOf reads the rigs' sweep records: the rig
// names in read order, the reader for one name, the waiter for the count of
// landings not in the installed build, the reader for the update run's outcome
// and target commit, the stuck pairs, the main-red readers, and the clock. A nil
// Waiting, Update, PairStuck or MainState contributes nothing.
//
// MainState reads one rig's land-main record; RevertOpen answers whether the
// revert bead that record names is still open, so a marker left behind after
// its bead closed never holds dispatch (gt-gqlbm1).
type redHoldSources struct {
	Rigs       []string
	Read       func(rig string) (tierSweepState, error)
	Waiting    func() (int, error)                                     // nil means no count
	Update     func() (outcome, target string, err error)              // nil means no outcome
	PairStuck  func() []string                                         // nil means no pairs
	MainState  func(rig string) (landworker.MainState, error)          // nil means no main-red read
	RevertOpen func(rig, beadID string) (bool, error)                  // nil means the revert cannot be proven over
	Write      func(townRoot string, rec dispatch.RedHoldRecord) error // publishes the pruned record; nil means dispatch.WriteRedHold
	ClearLift  func(townRoot string) error                             // nil means dispatch.ClearLift
	Now        func() time.Time                                        // nil means time.Now
}

// redHoldInputsOf converts every rig's sweep record into the evaluator's inputs.
// A rig whose record could not be read is left out of the inputs, keeping its
// prior state, and named in the second value in Rigs order so the caller can log
// it. Each sweep carries its rig's newer LastGreenAt and LastGreenConfirmedAt as
// GreenAt, zero when the rig has neither; there is no town-wide oldest date, so
// green staleness is judged per sweep and one undated rig hides no other
// (gt-xhnnm1). ImagesRetries is the largest count across the known rigs.
func redHoldInputsOf(src redHoldSources) (redHoldInputs, []string) {
	var in redHoldInputs
	var unknown []string
	for _, rig := range src.Rigs {
		st, err := src.Read(rig)
		s, ok := redHoldSweepOf(rig, st, err)
		if !ok {
			unknown = append(unknown, rig)
			continue
		}
		// LastGreenAt dates the cycle that proved the tip, so it never moves while
		// main idles; LastGreenConfirmedAt dates the last skip that found the tip
		// unchanged. The newer of the two is when the green tip was last proven or
		// re-confirmed, so a run of skips keeps the evidence fresh (gt-fxb1id).
		greenAt := st.LastGreenAt
		if st.LastGreenConfirmedAt.After(greenAt) {
			greenAt = st.LastGreenConfirmedAt
		}
		s.GreenAt = greenAt
		in.Sweeps = append(in.Sweeps, s)
		// A count recorded for another tip reads as zero retries.
		retries := 0
		if st.LastGreenSHA != "" && st.ImagesRetrySHA == st.LastGreenSHA {
			retries = st.ImagesRetries
		}
		in.ImagesRetries = max(in.ImagesRetries, retries)
	}
	return in, unknown
}

// redHoldGroup is one kind's reasons at one scope: rig is "" for the town, and a
// rig name for a hold that covers only that rig.
type redHoldGroup struct {
	kind   string
	rig    string
	detail []string
}

// evalRedHold returns the reasons that hold dispatch: one per kind and scope,
// sorted by kind then scope with the town scope first, each keeping prev's Since
// when the same kind and scope already held and taking now when new. A red sweep
// holds dispatch only when it is gastown's: at or above redHoldSweepCycles it is
// sweep-no-result when unread, sweep-red otherwise, with Detail naming the rig. A
// sweep of any other rig adds no red reason, so work keeps flowing there while
// the dispatcher files its fix tasks (operator ruling 11-29). A sweep whose
// GreenAt is older than redHoldGreenStale is green-stale at the same scope, its
// Detail prefixed with the rig name for a rig other than gastown; the zero
// GreenAt is unknown and adds nothing, so a rig that has never had a green sweep
// is never paused and one undated rig hides no other (gt-xhnnm1). Waiting at or
// above redHoldBehind is behind-main; an unread count keeps prev's behind-main
// reason. An UpdateOutcome other than "", "ok" or "running" is roll-failed;
// ImagesRetries at or above tierSweepImagesRetryMax is images-failed; any
// PairStuck sha is pair-stuck; any MainRed rig is main-red, with Detail naming
// every rig.
func evalRedHold(in redHoldInputs, now time.Time, prev dispatch.RedHoldRecord) dispatch.RedHoldRecord {
	groups := map[[2]string]*redHoldGroup{}
	add := func(kind, rig, detail string) {
		key := [2]string{kind, rig}
		g := groups[key]
		if g == nil {
			g = &redHoldGroup{kind: kind, rig: rig}
			groups[key] = g
		}
		g.detail = append(g.detail, detail)
	}
	for _, s := range in.Sweeps {
		if age := now.Sub(s.GreenAt); !s.GreenAt.IsZero() && age > redHoldGreenStale {
			detail := fmt.Sprintf("no green sweep for %dh", int(age.Hours()))
			rig := ""
			if s.Rig != rebuildGTSourceRig {
				rig = s.Rig
				detail = s.Rig + ": " + detail
			}
			add(dispatch.RedHoldGreenStale, rig, detail)
		}
		// A red sweep holds dispatch only when it is gastown's; elsewhere it adds
		// nothing so work keeps flowing, and the rig pauses only on green-stale
		// (operator ruling 11-29).
		if s.RedCycles < redHoldSweepCycles || s.Rig != rebuildGTSourceRig {
			continue
		}
		kind := dispatch.RedHoldSweepRed
		if s.NoResult {
			kind = dispatch.RedHoldSweepNoResult
		}
		add(kind, "", fmt.Sprintf("%s: %d red cycles", s.Rig, s.RedCycles))
	}
	if in.WaitingUnread {
		for _, r := range prev.Reasons {
			if r.Kind == dispatch.RedHoldBehindMain {
				add(r.Kind, "", r.Detail)
			}
		}
	} else if in.Waiting >= redHoldBehind {
		add(dispatch.RedHoldBehindMain, "", fmt.Sprintf("%d landings behind main", in.Waiting))
	}
	if o := in.UpdateOutcome; o != "" && o != "ok" && o != "running" {
		add(dispatch.RedHoldRollFailed, "", fmt.Sprintf("update %s at %s", o, redHoldShort(in.UpdateTarget)))
	}
	if in.ImagesRetries >= tierSweepImagesRetryMax {
		add(dispatch.RedHoldImagesFailed, "", fmt.Sprintf("images build failed %d times", in.ImagesRetries))
	}
	if len(in.MainRed) > 0 {
		add(dispatch.RedHoldMainRed, "", "main red: "+strings.Join(in.MainRed, ", "))
	}
	if len(in.PairStuck) > 0 {
		shas := make([]string, len(in.PairStuck))
		for i, sha := range in.PairStuck {
			shas[i] = redHoldShort(sha)
		}
		add(dispatch.RedHoldPairStuck, "", "stuck pair: "+strings.Join(shas, ", "))
	}
	keys := make([][2]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b [2]string) int {
		if c := strings.Compare(a[0], b[0]); c != 0 {
			return c
		}
		return strings.Compare(a[1], b[1])
	})
	var reasons []dispatch.RedHoldReason
	for _, key := range keys {
		g := groups[key]
		since := now
		for _, r := range prev.Reasons {
			if r.Kind == g.kind && r.Rig == g.rig {
				since = r.Since
				break
			}
		}
		reasons = append(reasons, dispatch.RedHoldReason{Kind: g.kind, Rig: g.rig, Since: since, Detail: strings.Join(g.detail, ", ")})
	}
	return dispatch.RedHoldRecord{Reasons: reasons}
}

// checkRedHold is the heartbeat's red hold step: it evaluates every swept rig's
// record and the roll sources, and publishes daemon/red-hold from them.
func (d *Daemon) checkRedHold() {
	if d.redHoldUnread == nil {
		d.redHoldUnread = map[string]bool{}
	}
	src := redHoldSources{
		Rigs:       tierSweepRigs(d.patrol(), d.getKnownRigs()),
		Read:       func(rig string) (tierSweepState, error) { return readTierSweepState(d.config.TownRoot, rig) },
		Waiting:    d.redHoldWaiting,
		Update:     d.redHoldUpdate,
		PairStuck:  d.redHoldPairStuck,
		MainState:  d.redHoldMainState,
		RevertOpen: d.redHoldRevertOpen,
		Now:        d.clk().Now,
	}
	if err := runRedHold(d.config.TownRoot, src, d.redHoldUnread, d.logger.Printf); err != nil {
		d.logger.Printf("red hold step: %v", err)
	}
}

// redHoldWaiting counts the landings waiting to deploy, as the update patrol
// reads them: the town's gt source checkout and the installed build's commit.
// A town with no checkout is an error, not zero: without the checkout nothing
// proves a landing is not in the installed build. The step keeps the previous
// behind-main reason on an error and logs that the count went unread.
func (d *Daemon) redHoldWaiting() (int, error) {
	repoRoot, err := version.GetRepoRootForTown(d.config.TownRoot)
	if err != nil {
		return 0, fmt.Errorf("read the town's gt source checkout: %w", err)
	}
	info, ok := d.rebuildGTStale(repoRoot)
	if !ok {
		return 0, errors.New("the installed build's staleness could not be read")
	}
	return d.updateLandingsWaiting(repoRoot, info.BinaryCommit)
}

// redHoldUpdate reads the last update run's outcome and the commit it set out to
// install; no state is "", "" and no error, an unreadable one is an error.
func (d *Daemon) redHoldUpdate() (string, string, error) {
	store := update.Store{Dir: update.Dir(d.config.TownRoot)}
	st, err := store.Read()
	if errors.Is(err, update.ErrNoState) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return string(st.Outcome), st.Target.SHA, nil
}

// redHoldPairStuck is the commits whose image pair never became ready, as the
// pair check last raised them.
func (d *Daemon) redHoldPairStuck() []string {
	var shas []string
	for _, it := range d.pairReady.observed() {
		if it.Kind == attention.KindDeployPairStuck {
			shas = append(shas, it.SHA)
		}
	}
	return shas
}

// redHoldMainState reads one rig's land-main record. A missing file is the zero
// state (not red); an unreadable one is the error, which keeps the previous hold.
func (d *Daemon) redHoldMainState(rig string) (landworker.MainState, error) {
	return fileMainState{path: RedMainStatePath(d.config.TownRoot, rig)}.Load()
}

// redHoldMainRedOf reports whether a rig's main reads red: its last run past
// the last green, or a revert still in flight. A revert is in flight only while
// it has no bead yet or its bead is open; a closed or missing bead means the
// revert is over, so a marker left behind never holds dispatch (gt-gqlbm1). A
// bead that cannot be read is the error, which keeps the previous hold.
func redHoldMainRedOf(rig string, st landworker.MainState, revertOpen func(rig, beadID string) (bool, error)) (bool, error) {
	if st.LastRun != "" && st.LastRun != st.LastGreen {
		return true, nil
	}
	if st.Revert == nil {
		return false, nil
	}
	if st.Revert.Bead == "" || revertOpen == nil {
		return true, nil
	}
	return revertOpen(rig, st.Revert.Bead)
}

// redHoldRevertOpen reports whether the revert bead a rig's record names is
// still open, read through the rig's work beads as the dispatcher's own
// revertBeadOpen does (internal/cmd/spec.go). A bead Show cannot find is over;
// any other read failure is the error, keeping the previous hold.
func (d *Daemon) redHoldRevertOpen(rig, beadID string) (bool, error) {
	is, err := d.rigWorkBeads(rig).Show(beadID)
	if errors.Is(err, beads.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !beads.IssueStatus(strings.TrimSpace(is.Status)).IsTerminal(), nil
}

// redHoldShort returns the first 12 characters of a commit id, or the whole id
// when it is shorter.
func redHoldShort(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// redHoldPruneRigs drops the reasons of a rig that is no longer swept and keeps
// town reasons and swept rigs' reasons. An empty rigs list returns rec unchanged,
// so a failed rig listing never opens a hold.
func redHoldPruneRigs(rec dispatch.RedHoldRecord, rigs []string) dispatch.RedHoldRecord {
	if len(rigs) == 0 {
		return rec
	}
	var kept []dispatch.RedHoldReason
	for _, r := range rec.Reasons {
		if r.Rig != "" && !slices.Contains(rigs, r.Rig) {
			continue
		}
		kept = append(kept, r)
	}
	rec.Reasons = kept
	return rec
}

// runRedHold evaluates the sweep sources and publishes the red hold, writing the
// record and logging the change once. An unreadable sweep record keeps that rig's
// previous reasons (redHoldKeepUnread) while every other rig and trigger still
// reads; an unreadable update state, main-red read or lift request leaves the
// rest untouched, so it never clears a hold; an unread waiting count keeps only
// its behind-main reason and every other trigger still reads. Each outage is
// logged once until it reads again; unreadLog holds those across heartbeats and
// is non-nil. A lift request lifts the hold and is recorded when the evaluation
// is clear; otherwise it is refused, with the labels still holding recorded and
// logged, including a reason carried for an unread rig and the unread rig itself
// when it carries none.
func runRedHold(townRoot string, src redHoldSources, unreadLog map[string]bool, logf func(format string, args ...any)) error {
	in, unknown := redHoldInputsOf(src)
	prev, err := dispatch.ReadRedHold(townRoot)
	if err != nil {
		return fmt.Errorf("read red hold: %w", err)
	}
	// A removed rig is released even when a source below cannot be read.
	pruned := redHoldPruneRigs(prev, src.Rigs)
	if line := redHoldChangeLine(prev, pruned); line != "" {
		write := src.Write
		if write == nil {
			write = dispatch.WriteRedHold
		}
		if err := write(townRoot, pruned); err != nil {
			return fmt.Errorf("write pruned red hold: %w", err)
		}
		logf("%s", line)
		prev = pruned
	}
	// Forget the rigs that read again, so a later outage logs anew; the waiting
	// count, the update state and the main-red read are forgotten below.
	maps.DeleteFunc(unreadLog, func(key string, _ bool) bool {
		return key != redHoldWaitingKey && key != redHoldUpdateKey && key != redHoldMainRedKey && !slices.Contains(unknown, key)
	})
	if len(unknown) > 0 {
		for _, rig := range unknown {
			if !unreadLog[rig] {
				unreadLog[rig] = true
				logf("red hold: sweep record unreadable for %s; keeping that rig's previous reasons", rig)
			}
		}
	}
	if src.Waiting != nil {
		waiting, err := src.Waiting()
		if err != nil {
			in.WaitingUnread = true
			if !unreadLog[redHoldWaitingKey] {
				unreadLog[redHoldWaitingKey] = true
				logf("red hold: waiting landings unreadable; keeping the previous state")
			}
		} else {
			in.Waiting = waiting
		}
	}
	if !in.WaitingUnread {
		delete(unreadLog, redHoldWaitingKey)
	}
	if src.Update != nil {
		outcome, target, err := src.Update()
		if err != nil {
			if !unreadLog[redHoldUpdateKey] {
				unreadLog[redHoldUpdateKey] = true
				logf("red hold: update state unreadable; keeping the previous state")
			}
			return nil
		}
		in.UpdateOutcome, in.UpdateTarget = outcome, target
	}
	delete(unreadLog, redHoldUpdateKey)
	if src.PairStuck != nil {
		in.PairStuck = src.PairStuck()
	}
	if src.MainState != nil {
		for _, rig := range src.Rigs {
			st, err := src.MainState(rig)
			if err != nil {
				if !unreadLog[redHoldMainRedKey] {
					unreadLog[redHoldMainRedKey] = true
					logf("red hold: main-red read unreadable; keeping the previous state")
				}
				return nil
			}
			red, err := redHoldMainRedOf(rig, st, src.RevertOpen)
			if err != nil {
				if !unreadLog[redHoldMainRedKey] {
					unreadLog[redHoldMainRedKey] = true
					logf("red hold: main-red read unreadable; keeping the previous state")
				}
				return nil
			}
			if red {
				in.MainRed = append(in.MainRed, rig)
			}
		}
	}
	delete(unreadLog, redHoldMainRedKey)
	now := src.Now
	if now == nil {
		now = time.Now
	}
	at := now()
	next := evalRedHold(in, at, prev)
	next = redHoldKeepUnread(next, prev, unknown)
	req, requested, err := dispatch.ReadLift(townRoot)
	if err != nil {
		return fmt.Errorf("read lift request: %w", err)
	}
	// An unread record may hide a red unseen, so a lift is refused while any
	// record is unread, even with no reason carried or evaluated (gt-q78ccb).
	if requested && len(next.Reasons) == 0 && len(unknown) == 0 {
		return liftRedHold(townRoot, req, at, logf)
	}
	if line := redHoldChangeLine(prev, next); line != "" {
		if err := dispatch.WriteRedHold(townRoot, next); err != nil {
			return fmt.Errorf("write red hold: %w", err)
		}
		logf("%s", line)
	}
	if requested {
		clearLift := src.ClearLift
		if clearLift == nil {
			clearLift = dispatch.ClearLift
		}
		return refuseRedHoldLift(townRoot, next, unknown, at, clearLift, logf)
	}
	return nil
}

// liftRedHold applies a granted request: it removes the hold file, appends one
// ledger line, logs the lift and clears the request. The first failure stops the
// sequence with the request in place, so the next heartbeat repeats the lift.
func liftRedHold(townRoot string, req dispatch.LiftRequest, at time.Time, logf func(format string, args ...any)) error {
	step, err := "write red hold", dispatch.WriteRedHold(townRoot, dispatch.RedHoldRecord{})
	if err == nil {
		step, err = "record red hold lift", appendRedHoldLift(townRoot, at, req.Reason, req.By)
	}
	if err == nil {
		logf("red hold: lifted by %s: %s", req.By, req.Reason)
		step, err = "clear lift request", dispatch.ClearLift(townRoot)
	}
	if err != nil {
		return fmt.Errorf("lift red hold: %s: %w", step, err)
	}
	return nil
}

// redHoldStillHolding names every label holding automatic dispatch: the record's
// kinds and, because an unread record may hide a red unseen, "unread (<rig>)" for
// each rig whose sweep record could not be read. Sorted, so the refusal reads the
// same whatever order the rigs were read in.
func redHoldStillHolding(rec dispatch.RedHoldRecord, unknown []string) []string {
	seen := make(map[string]bool, len(rec.Reasons)+len(unknown))
	var still []string
	for _, label := range redHoldKinds(rec) {
		seen[label] = true
		still = append(still, label)
	}
	for _, rig := range unknown {
		label := "unread (" + rig + ")"
		if !seen[label] {
			seen[label] = true
			still = append(still, label)
		}
	}
	slices.Sort(still)
	return still
}

// refuseRedHoldLift answers a request the evaluation did not grant: it publishes
// the refusal with the labels still holding, each naming its rig when set and
// each unread rig named as such, logs the refusal and clears the request. A
// refusal that cannot be published, or a request that cannot be cleared, returns
// with the request in place, so the next heartbeat refuses again.
func refuseRedHoldLift(townRoot string, next dispatch.RedHoldRecord, unknown []string, at time.Time, clearLift func(townRoot string) error, logf func(format string, args ...any)) error {
	still := redHoldStillHolding(next, unknown)
	if err := dispatch.WriteRefusal(townRoot, dispatch.LiftRefusal{At: at, Still: still}); err != nil {
		return fmt.Errorf("record lift refusal: %w", err)
	}
	logf("red hold: lift refused, still: %s", strings.Join(still, ", "))
	if err := clearLift(townRoot); err != nil {
		return fmt.Errorf("clear lift request: %w", err)
	}
	return nil
}

// appendRedHoldLift appends one lift line to the town's ledger at
// <town>/.runtime/red-hold/ledger.jsonl, creating the file and its directory.
// The one O_APPEND write of one line cannot interleave with a concurrent append.
func appendRedHoldLift(townRoot string, at time.Time, reason, by string) error {
	path := filepath.Join(townRoot, ".runtime", "red-hold", "ledger.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	werr := json.NewEncoder(f).Encode(map[string]any{"at": at, "reason": reason, "by": by, "lifted": true})
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

// redHoldChangeLine says what the daemon logs when the red hold changes: "" when
// the label set is unchanged, 'red hold: set: <sorted labels>' when next holds a
// different set, and 'red hold: cleared' when none remain. Since and Detail do
// not count, so a reason that merely refreshed them logs nothing; a reason that
// moved to another rig does, because its label does.
func redHoldChangeLine(prev, next dispatch.RedHoldRecord) string {
	prevKinds, nextKinds := redHoldKinds(prev), redHoldKinds(next)
	if slices.Equal(prevKinds, nextKinds) {
		return ""
	}
	if len(nextKinds) == 0 {
		return "red hold: cleared"
	}
	return "red hold: set: " + strings.Join(nextKinds, ", ")
}

// redHoldKinds returns the record's distinct labels, sorted. A label is the kind
// and, when the reason names one, its rig (dispatch.RedHoldReason.Label), so the
// same kind on another scope is a different label.
func redHoldKinds(rec dispatch.RedHoldRecord) []string {
	seen := make(map[string]bool, len(rec.Reasons))
	for _, r := range rec.Reasons {
		seen[r.Label()] = true
	}
	return slices.Sorted(maps.Keys(seen))
}
