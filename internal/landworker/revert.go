package landworker

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/promote"
)

// LabelRevert marks a work bead the red-main owner filed to revert one
// landing that turned main red.
const LabelRevert = "gt:revert"

// RevertWorker is the submitter a revert bead's READY TO LAND block records:
// the daemon files and queues the revert itself, so there is no polecat or crew
// session to name. The landing worker refuses a submission that records no
// submitter, and one under the human's identity, so a revert with an empty
// worker would never land and a red main would stay red.
const RevertWorker = "daemon"

// LabelInstallNow marks a work bead whose landing an operator wants followed
// by an install of gt at once, rather than at the next quiet point.
const LabelInstallNow = "gt:install-now"

// RevertNoteMarker opens the notes block that names what a revert bead
// reverts. The landing worker reads it after the revert lands to reopen the
// culprit.
const RevertNoteMarker = "REVERT OF"

// MainState is what the red-main owner remembers about a rig's main between
// verdicts and across daemon restarts.
type MainState struct {
	// LastGreen is the newest commit a post-landing run passed at.
	LastGreen string `json:"last_green,omitempty"`
	// LastGreenAt is when a run first passed at LastGreen, the clock the
	// townhealth promote field judges a waiting promotion candidate by.
	// It moves with LastGreen and never on its own, so a
	// restarted worker re-running the same commit does not reset the wait.
	LastGreenAt time.Time `json:"last_green_at,omitzero"`
	// LastRun is the newest commit a post-landing run reached a verdict at.
	// The worker reads it to tell a direct push from main it has tested.
	LastRun string `json:"last_run,omitempty"`
	// Revert is the revert this owner has in flight, nil when none is. A
	// dispatcher outside this process reads it to leave the rig's red-main
	// beads alone until the revert lands.
	Revert *PendingRevert `json:"revert,omitempty"`
	// PostLandPending is the status-mode verdicts still waiting on CI, oldest
	// first, so a restarted worker resumes each one.
	PostLandPending []PendingPostLand `json:"post_land_pending,omitempty"`
	// PostLandDropped records pending entries the bound dropped, so the
	// attention queue can say verdicts were lost instead of a log line only.
	PostLandDropped *PostLandDropped `json:"post_land_dropped,omitempty"`
	// UnknownRuns counts the consecutive post-landing runs that reached no
	// verdict because a rerun could not run and none that ran failed.
	// The attention item in gt-8ceklp reads the streak; this
	// record only keeps it.
	UnknownRuns int `json:"unknown_runs,omitempty"`
	// UnknownCommit is the newest commit an UNKNOWN run could not judge.
	UnknownCommit string `json:"unknown_commit,omitempty"`
	// UnknownCause is the first line of the first rerun error behind the
	// newest UNKNOWN, scrubbed of credential shapes and cut to 160 bytes, so
	// an attention item can say why main stayed unjudged.
	UnknownCause string `json:"unknown_cause,omitempty"`
	// promote.State is the rig's GitHub promotion record,
	// embedded so it lands in this same file: one rig, one main record, read
	// by the red-main owner, the tier sweep and town health alike.
	promote.State
}

// PendingRevert is a revert the red-main owner has started but not finished
// with: the culprit whose landing is being reverted, the revert work bead
// once it is filed (empty while the branch is still being built), and when
// the build began.
type PendingRevert struct {
	Culprit string `json:"culprit"`
	Bead    string `json:"bead,omitempty"`
	// StartedAt is when the build was first recorded. A dispatcher reads a
	// record still carrying no bead long past it as abandoned, so a crash
	// mid-build cannot hold a rig's red-main beads forever. State
	// written before the field reads as zero, which is equally stale.
	StartedAt time.Time `json:"started_at,omitzero"`
}

// MainStateStore persists a rig's MainState. The daemon keeps it beside the
// red-main status line (.runtime/red-main/<rig>.json).
type MainStateStore interface {
	Load() (MainState, error)
	Save(MainState) error
}

// MemoryMainState is a MainStateStore that lives only as long as the process.
type MemoryMainState struct {
	mu sync.Mutex
	st MainState
}

func (m *MemoryMainState) Load() (MainState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st, nil
}

func (m *MemoryMainState) Save(st MainState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.st = st
	return nil
}

// RevertBuilder commits the revert of rec.LandedCommit on a branch named
// branch, pushes it to origin, and returns the pushed head.
type RevertBuilder func(ctx context.Context, rec land.LandingRecord, branch string) (string, error)

// RevertTitle is the title of the revert bead for culprit. It is the key an
// open revert is found by, so one culprit is never reverted twice at once.
func RevertTitle(rig, culprit string) string {
	return fmt.Sprintf("revert (%s): %s", rig, culprit)
}

// RevertBranch is the branch a revert of culprit's landing is pushed to.
func RevertBranch(culprit, landed string) string {
	return "revert/" + culprit + "-" + short(landed)
}

// FormatRevertNote renders the REVERT OF block for a revert of rec.
func FormatRevertNote(rec land.LandingRecord) string {
	return fmt.Sprintf("%s\nculprit: %s\nlanded_commit: %s", RevertNoteMarker, land.NoteField(rec.BeadID), land.NoteField(rec.LandedCommit))
}

// ParseRevertNote reads the last REVERT OF block in notes.
func ParseRevertNote(notes string) (culprit, landed string, ok bool) {
	idx := strings.LastIndex(notes, RevertNoteMarker+"\n")
	if idx < 0 {
		return "", "", false
	}
	lines := strings.SplitN(notes[idx+len(RevertNoteMarker)+1:], "\n", 3)
	for _, line := range lines[:min(2, len(lines))] {
		key, value, _ := strings.Cut(line, ":")
		switch strings.TrimSpace(key) {
		case "culprit":
			culprit = strings.TrimSpace(value)
		case "landed_commit":
			landed = strings.TrimSpace(value)
		}
	}
	return culprit, landed, culprit != "" && landed != ""
}

// by names who put pl.Commit on main, for status lines and bead text.
func (pl PostLand) by() string {
	if pl.Direct {
		return fmt.Sprintf("direct push %s..%s", short(pl.From), short(pl.Commit))
	}
	return "landed by " + pl.BeadID
}

// recordVerdict remembers that a run at pl.Commit was green or red.
func (r *RedMain) recordVerdict(pl PostLand, green bool) {
	if r.State == nil {
		return
	}
	st, err := r.State.Load()
	if err != nil {
		r.logf("reading the main state: %v", err)
		return
	}
	st.LastRun = pl.Commit
	// A decided verdict ends any UNKNOWN streak.
	st.UnknownRuns = 0
	st.UnknownCommit = ""
	st.UnknownCause = ""
	if green {
		if st.LastGreen != pl.Commit {
			st.LastGreenAt = time.Now().UTC()
		}
		st.LastGreen = pl.Commit
	}
	if err := r.State.Save(st); err != nil {
		r.logf("saving the main state: %v", err)
	}
}

// recordUnknown remembers that a run at pl.Commit reached no verdict: a rerun
// could not run and none that ran failed. It counts the streak and
// keeps the newest commit with the first line of the first rerun error, so an
// attention item can say why main stayed unjudged. LastRun is left alone: an
// UNKNOWN is not a verdict.
func (r *RedMain) recordUnknown(pl PostLand, cause string) {
	if r.State == nil {
		return
	}
	st, err := r.State.Load()
	if err != nil {
		r.logf("reading the main state: %v", err)
		return
	}
	st.UnknownRuns++
	st.UnknownCommit = pl.Commit
	st.UnknownCause = cause
	if err := r.State.Save(st); err != nil {
		r.logf("saving the main state: %v", err)
	}
}

// setRevertInFlight records the revert this owner is building or has queued.
// The state is what tells a dispatcher that this rig's breakage is already
// being undone, so a polecat is not sent to fix forward in parallel with the
// revert. bead is "" until the revert work bead is filed.
func (r *RedMain) setRevertInFlight(culprit, bead string) {
	if r.State == nil {
		return
	}
	st, err := r.State.Load()
	if err != nil {
		r.logf("reading the main state to record the revert of %s: %v", culprit, err)
		return
	}
	if st.Revert != nil && st.Revert.Culprit == culprit {
		if st.Revert.Bead == bead {
			return
		}
		// Filing the bead continues the build the owner already recorded, so
		// the start time — the dispatcher's staleness clock — is kept.
		rv := *st.Revert
		rv.Bead = bead
		st.Revert = &rv
	} else {
		st.Revert = &PendingRevert{Culprit: culprit, Bead: bead, StartedAt: time.Now().UTC()}
	}
	if err := r.State.Save(st); err != nil {
		r.logf("saving the main state with the revert of %s: %v", culprit, err)
	}
}

// clearRevertInFlight forgets the revert in flight: it landed, was rejected,
// or could not be built, so a dispatcher is free to take the red-main beads
// again.
func (r *RedMain) clearRevertInFlight() {
	if r.State == nil {
		return
	}
	st, err := r.State.Load()
	if err != nil {
		r.logf("reading the main state to clear the revert: %v", err)
		return
	}
	if st.Revert == nil {
		return
	}
	st.Revert = nil
	if err := r.State.Save(st); err != nil {
		r.logf("saving the main state without the revert: %v", err)
	}
}

// maybeRevert files a revert of pl's landing when its diff can have moved
// what failed and it is either the only landing between the last green commit
// and the red one or the one member of a batch landing that can have done so:
// then it is the culprit. It returns what it did, for the status line, or ""
// when a revert is not this owner's call (a direct push, revert tracking off).
func (r *RedMain) maybeRevert(ctx context.Context, pl PostLand, b blame) string {
	if pl.Direct || pl.BeadID == "" || r.State == nil || r.Landings == nil || r.Revert == nil {
		return ""
	}
	st, err := r.State.Load()
	if err != nil {
		r.logf("reading the main state: %v", err)
		return "no revert: main state unreadable"
	}
	if st.LastGreen == "" {
		return "no revert: no green commit recorded yet"
	}
	rec, found, err := r.Landings.LatestForBead(pl.BeadID)
	if err != nil || !found || rec.LandedCommit != pl.Commit {
		r.logf("no landing record of %s at %s (found %v, err %v); not reverting", pl.BeadID, short(pl.Commit), found, err)
		return "no revert: no landing record for the red commit"
	}
	if len(rec.BatchBeads) > 0 {
		member, why := r.batchCulprit(ctx, rec, st.LastGreen, b)
		if why != "" {
			return "no revert: " + why
		}
		rec = member
	} else if rec.Base != st.LastGreen {
		return fmt.Sprintf("no revert: more than one change since the last green %s", short(st.LastGreen))
	}
	culprit := rec.BeadID
	culpritIssue, err := r.Beads.Show(culprit)
	if err != nil {
		r.logf("reading %s: %v", culprit, err)
		return "no revert: culprit bead unreadable"
	}
	if beads.HasLabel(culpritIssue, LabelRevert) {
		return "no revert: the culprit is itself a revert"
	}
	if id := r.openRevert(culprit); id != "" {
		switch r.requeueStranded(id) {
		case strandedQueued:
			r.setRevertInFlight(culprit, id)
			return fmt.Sprintf("revert of %s already open as %s", culprit, id)
		case strandedRequeued:
			r.setRevertInFlight(culprit, id)
			return fmt.Sprintf("revert of %s open as %s was not queued; queued it", culprit, id)
		case strandedUnknown:
			// Holding the red-main beads would be a guess about a bead this
			// run cannot read: free them, and the next red run reads again.
			r.clearRevertInFlight()
			return fmt.Sprintf("no revert: %s cannot be read, so it is neither queued nor replaced", id)
		case strandedFailed:
			r.clearRevertInFlight()
			return fmt.Sprintf("no revert: %s is open but not queued, and repairing it failed", id)
		}
		// strandedClosed: the stranded bead is gone, so a revert is filed anew.
	}
	// The cancellation guard comes before the diff read: a run the stop cut
	// short spends no git read on an attribution it will not act on.
	if ctx.Err() != nil {
		return ""
	}
	if why := r.unattributableFromDiff(ctx, rec, b); why != "" {
		return "no revert: " + why
	}
	branch := RevertBranch(culprit, rec.LandedCommit)
	// The build is the start of the revert, and it can take a while: a
	// dispatcher that reads the state mid-build must already see the revert
	// coming, or it fills a seat with the fix-forward this revert supersedes.
	r.setRevertInFlight(culprit, "")
	head, err := r.Revert(ctx, rec, branch)
	if err != nil {
		r.clearRevertInFlight()
		r.logf("building the revert of %s (%s): %v", culprit, short(rec.LandedCommit), err)
		return fmt.Sprintf("no revert: building it failed (%v)", land.NoteField(err.Error()))
	}
	id, err := r.fileRevert(rec, branch, head)
	// A non-empty id means the revert bead exists and is queued. A bead
	// whose queueing failed is not in flight: the next red run finds it open
	// and finishes queueing it (requeueStranded).
	if id != "" {
		r.setRevertInFlight(culprit, id)
	} else {
		r.clearRevertInFlight()
	}
	if err != nil {
		r.logf("filing the revert of %s: %v", culprit, err)
		return fmt.Sprintf("no revert: filing it failed (%v)", land.NoteField(err.Error()))
	}
	return fmt.Sprintf("reverting %s as %s", culprit, id)
}

// blame is what one red post-landing run held responsible: the Go packages
// still red after their rerun. A run that named no package (a build the merged
// tree failed) has no unit a diff can be checked against.
type blame struct {
	packages []string
}

// redBlame reads a run's failing units from stillRed, which holds
// redMainNoPackage when the run named no Go package.
func redBlame(stillRed []string) blame {
	var b blame
	for _, p := range stillRed {
		if p != redMainNoPackage {
			b.packages = append(b.packages, p)
		}
	}
	return b
}

// goVerdictInputsRE is the paths whose change can move a Go test's verdict:
// the sources, the module files, the Makefile whose targets run the tier, and
// the test policy that decides which packages pass.
var goVerdictInputsRE = regexp.MustCompile(`(\.go$|go\.mod$|go\.sum$|Makefile$|^internal/testpolicy/)`)

// unattributable names a Go package a red run blamed that a landing with those
// changed paths cannot have moved, or "" when it can have moved every blamed
// package. Every Go input counts for every package (a package's dependencies
// span the module), so the check over-approximates "downstream" instead of
// guessing an import graph: only a landing that changed no Go code at all is
// ruled out of a Go failure.
func unattributable(changed []string, b blame) string {
	if len(b.packages) > 0 && !anyMatch(changed, goVerdictInputsRE) {
		return fmt.Sprintf("%s: the landing changed no Go input (%s)", strings.Join(b.packages, ", "), pathsBrief(changed))
	}
	return ""
}

// unattributableFromDiff is unattributable over the landing of rec. A red run
// that blamed no unit keeps the revert it always had (nothing names what the
// landing would have to have moved), and a diff this cannot read is no
// attribution.
func (r *RedMain) unattributableFromDiff(ctx context.Context, rec land.LandingRecord, b blame) string {
	if len(b.packages) == 0 {
		return ""
	}
	if r.Diff == nil {
		return "the landing's changed paths are unreadable"
	}
	changed, err := r.Diff(ctx, rec)
	if err != nil {
		r.logf("reading what %s changed (%s..%s): %v", rec.BeadID, short(rec.Base), short(rec.LandedCommit), err)
		return "the landing's changed paths are unreadable"
	}
	return unattributable(changed, b)
}

// batchCulprit names the one member of the batch landing rec whose diff can
// have moved what the red run blamed, or says why the batch points at no
// single member. why is empty exactly when member is that culprit.
func (r *RedMain) batchCulprit(ctx context.Context, rec land.LandingRecord, lastGreen string, b blame) (member land.LandingRecord, why string) {
	if len(rec.BatchBeads) == 0 {
		return land.LandingRecord{}, fmt.Sprintf("landing %s names no batch members", rec.BeadID)
	}
	if r.Landings == nil {
		return land.LandingRecord{}, fmt.Sprintf("no landings file to read the records of the batch %s", rec.BeadID)
	}
	members := make([]land.LandingRecord, 0, len(rec.BatchBeads))
	for _, id := range rec.BatchBeads {
		m, found, err := r.Landings.LatestForBead(id)
		if err != nil {
			r.logf("reading the landing record of batch member %s: %v", id, err)
			return land.LandingRecord{}, fmt.Sprintf("the landing record of batch member %s is unreadable", id)
		}
		if !found {
			return land.LandingRecord{}, fmt.Sprintf("no landing record for batch member %s", id)
		}
		members = append(members, m)
	}
	// A stack only qualifies when it starts at the last green commit and ends
	// at the red one: otherwise a member outside the batch can have broken main.
	if members[0].Base != lastGreen {
		return land.LandingRecord{}, fmt.Sprintf("batch member %s is based on %s, not the last green %s", members[0].BeadID, short(members[0].Base), short(lastGreen))
	}
	top := members[len(members)-1]
	if top.LandedCommit != rec.LandedCommit {
		return land.LandingRecord{}, fmt.Sprintf("batch member %s landed %s, not the red commit %s", top.BeadID, short(top.LandedCommit), short(rec.LandedCommit))
	}
	var culprits []land.LandingRecord
	for _, m := range members {
		if r.unattributableFromDiff(ctx, m, b) == "" {
			culprits = append(culprits, m)
		}
	}
	if len(culprits) != 1 {
		return land.LandingRecord{}, fmt.Sprintf("%d members of the batch can have moved what failed (%s)", len(culprits), strings.Join(rec.BatchBeads, ", "))
	}
	return culprits[0], ""
}

func anyMatch(paths []string, re *regexp.Regexp) bool {
	for _, p := range paths {
		if re.MatchString(strings.TrimSpace(p)) {
			return true
		}
	}
	return false
}

// pathsBrief is up to namesBrief changed paths, for a log line.
func pathsBrief(paths []string) string {
	if len(paths) == 0 {
		return "nothing"
	}
	const namesBrief = 5
	if len(paths) > namesBrief {
		return fmt.Sprintf("%s, ... (%d more)", strings.Join(paths[:namesBrief], ", "), len(paths)-namesBrief)
	}
	return strings.Join(paths, ", ")
}

// openRevert is the open revert bead for culprit on this rig, or "".
func (r *RedMain) openRevert(culprit string) string {
	issues, err := r.Beads.List(beads.ListOptions{Label: LabelRevert, Priority: -1, Limit: 0})
	if err != nil {
		r.logf("listing %s beads: %v", LabelRevert, err)
		return ""
	}
	title := RevertTitle(r.Rig, culprit)
	for _, is := range issues {
		if is.Title == title && !beads.IssueStatus(strings.TrimSpace(is.Status)).IsTerminal() {
			return is.ID
		}
	}
	return ""
}

// fileRevert creates the revert's work bead and hands it to the landing
// worker, which lands it through Land like any other work. The ready label
// goes on last, so the worker never sees the bead without its request. The id
// comes back only once the bead is queued: when a write after the create
// fails, the bead exists but waits for requeueStranded, and the error names it.
func (r *RedMain) fileRevert(rec land.LandingRecord, branch, head string) (string, error) {
	is, err := r.Beads.Create(beads.CreateOptions{
		Title:    RevertTitle(r.Rig, rec.BeadID),
		Labels:   []string{LabelRevert},
		Priority: 0,
		Description: fmt.Sprintf("The daemon's post-landing run found main red at %s, and %s's landing was the only change since the last green commit %s, so it is reverted (gt-v4ssj.4.1). "+
			"This bead lands the revert through the landing worker; when it lands, %s is reopened with the %s label.",
			rec.LandedCommit, rec.BeadID, rec.Base, rec.BeadID, land.LabelRework),
	})
	if err != nil {
		return "", err
	}
	work := land.Work{Branch: branch, Head: head, Target: rec.Target, Worker: RevertWorker, Submitted: time.Now().UTC()}
	if err := r.Beads.AppendNotes(is.ID, land.FormatReadyNote(work)+"\n\n"+FormatRevertNote(rec)); err != nil {
		return "", fmt.Errorf("%s created but not queued: %w", is.ID, err)
	}
	if err := r.queueRevert(is.ID); err != nil {
		return "", fmt.Errorf("%s created but not queued: %w", is.ID, err)
	}
	return is.ID, nil
}

// queueRevert puts the ready label on a revert bead, the only write that makes
// the landing worker see it, then touches the rig's ready stamp so an idle
// worker lists it on its next pass instead of waiting for its ceiling.
// A failed stamp is logged and not returned: the label is what
// queues the work, and the ceiling bounds the delay the stamp would have
// removed.
func (r *RedMain) queueRevert(id string) error {
	if err := r.Beads.Update(id, beads.UpdateOptions{AddLabels: []string{land.LabelReadyToLand}}); err != nil {
		return err
	}
	if err := land.TouchReadyStamp(r.TownRoot, r.Rig, time.Now()); err != nil {
		r.logf("stamping the ready-to-land list for queued revert %s: %v", id, err)
	}
	return nil
}

// strandedOutcome is what requeueStranded did with an open revert bead.
type strandedOutcome int

const (
	// strandedQueued: the bead is queued, or past queueing (landing,
	// rejected); nothing to do.
	strandedQueued strandedOutcome = iota
	// strandedRequeued: the bead had its request but not its label, and has
	// the label now.
	strandedRequeued
	// strandedFailed: the bead is stranded and could not be repaired.
	strandedFailed
	// strandedUnknown: the bead or its landing record could not be read, so
	// neither queueing it nor replacing it is this run's call.
	strandedUnknown
	// strandedClosed: the bead never got its request, so the branch and head
	// it would land are unknown; it is closed and the revert filed anew.
	strandedClosed
)

// revertPastQueueing reports a revert bead the red-main owner must not queue
// again: the ready label is its request in the worker's hands, and the two
// refusal labels are the worker's answer to it.
func revertPastQueueing(is *beads.Issue) bool {
	return beads.HasLabel(is, land.LabelReadyToLand) || beads.HasLabel(is, land.LabelRework) || land.HasNeedsPerson(is)
}

// requeueStranded finishes filing an open revert bead a failed write left
// unqueued (fileRevert), so red main gets its revert instead of an "already
// open" bead the landing worker never sees. A bead a rejection or a landing
// has moved on (rework, one of the gt:needs-human, gt:needs-overseer or
// gt:needs-operator labels, or a landing record) is left alone, since its
// missing label is the worker's doing.
func (r *RedMain) requeueStranded(id string) strandedOutcome {
	is, err := r.Beads.Show(id)
	if err != nil || is == nil {
		// Reading a bead this run cannot see is not evidence it is queued:
		// counting it as queued holds the red-main beads on a guess, which
		// is the stranding this repair exists to end.
		r.logf("reading the open revert %s: %v", id, err)
		return strandedUnknown
	}
	if revertPastQueueing(is) {
		return strandedQueued
	}
	// A landed bead is past queueing: the worker records the landing and then
	// closes the bead, and a crash between the two leaves it open without the
	// ready label. The landings file answers "did this land?" as data; the
	// notes only say it in prose.
	if r.Landings != nil {
		if _, found, err := r.Landings.LatestForBead(id); err != nil {
			r.logf("reading the landing record of the open revert %s: %v", id, err)
			return strandedUnknown
		} else if found {
			return strandedQueued
		}
	}
	if _, ok := land.ParseReadyNote(is.Notes); ok {
		if err := r.queueRevert(id); err != nil {
			r.logf("queueing the stranded revert %s: %v", id, err)
			return strandedFailed
		}
		return strandedRequeued
	}
	// The request note was never written, so there is no branch or head to
	// queue and the bead only blocks the next revert by its title. Only a
	// bead with the ready label can be claimed (the worker lists by it), so
	// re-reading right before the close is what keeps a bead some other
	// writer queued meanwhile from being closed under the worker.
	if now, err := r.Beads.Show(id); err != nil || now == nil {
		r.logf("re-reading the unqueued revert %s before closing it: %v", id, err)
		return strandedUnknown
	} else if revertPastQueueing(now) || beads.IssueStatus(strings.TrimSpace(now.Status)).IsTerminal() {
		return strandedQueued
	}
	if err := r.Beads.CloseWithReason("the revert was never queued: its request was not written, so a new revert bead replaces it", id); err != nil {
		r.logf("closing the unqueued revert %s: %v", id, err)
		return strandedFailed
	}
	return strandedClosed
}

// revertOf reads the bead a landing worker just landed or rejected and
// returns what it reverts, when it is one of this owner's reverts.
func (r *RedMain) revertOf(beadID string) (culprit, landed string, ok bool) {
	is, err := r.Beads.Show(beadID)
	if err != nil {
		return "", "", false
	}
	return r.revertIn(is)
}

// revertIn returns what the bead read as is reverts, when it is one of this
// owner's reverts.
func (r *RedMain) revertIn(is *beads.Issue) (culprit, landed string, ok bool) {
	if is == nil || !beads.HasLabel(is, LabelRevert) {
		return "", "", false
	}
	culprit, landed, ok = ParseRevertNote(is.Notes)
	if ok && is.Title != RevertTitle(r.Rig, culprit) {
		return "", "", false
	}
	return culprit, landed, ok
}

// IsRevert reports whether beadID may be one of this owner's revert beads. It
// reads the bead and writes nothing, so a deferred landing's bookkeeping job may
// call it on the queue goroutine, where RevertLanded must not run.
// A bead it cannot read answers true: RevertLanded reads it again on the
// worker's goroutine and ignores any landing that is not a revert, while false
// would leave a landed revert unfinished for good.
func (r *RedMain) IsRevert(beadID string) bool {
	is, err := r.Beads.Show(beadID)
	if err != nil {
		r.logf("reading %s to see whether it is a revert: %v; treating it as one", beadID, err)
		return true
	}
	_, _, ok := r.revertIn(is)
	return ok
}

// RevertOwed reports the revert whose landing the landings file records while
// this owner still has it in flight: RevertLanded never finished, because the
// process stopped between finishing the record and the call. The in-flight
// record is what survived the restart. RevertLanded clears it after the comment
// and the reopen, so a stop inside those writes leaves the revert owed and the
// call is made again; only once that clear is saved is a told revert never owed
// again. It writes nothing.
func (r *RedMain) RevertOwed() (land.Work, land.Result, bool, error) {
	if r.State == nil || r.Landings == nil {
		r.logf("no main state or landings file, so a revert whose completion a restart dropped cannot be found")
		return land.Work{}, land.Result{}, false, nil
	}
	st, err := r.State.Load()
	if err != nil {
		return land.Work{}, land.Result{}, false, fmt.Errorf("reading the main state for the revert in flight: %w", err)
	}
	// A record with no bead is a build that filed none: nothing landed.
	if st.Revert == nil || st.Revert.Bead == "" {
		return land.Work{}, land.Result{}, false, nil
	}
	rec, found, err := r.Landings.LatestForBead(st.Revert.Bead)
	if err != nil {
		return land.Work{}, land.Result{}, false, fmt.Errorf("reading the landing record of the revert %s: %w", st.Revert.Bead, err)
	}
	if !found {
		// No record: the revert has not landed, so there is nothing to tell.
		return land.Work{}, land.Result{}, false, nil
	}
	return land.Work{BeadID: rec.BeadID, Rig: rec.Rig, Branch: rec.Branch, Head: rec.Head, Target: rec.Target, Worker: RevertWorker},
		land.Result{LandedCommit: rec.LandedCommit, PatchID: rec.PatchID}, true, nil
}

// RevertLanded finishes a revert once the landing worker has landed it: the
// culprit is commented on and reopened with the rework label. Any other
// landing is ignored.
func (r *RedMain) RevertLanded(_ context.Context, work land.Work, res land.Result) {
	culprit, landed, ok := r.revertOf(work.BeadID)
	if !ok {
		return
	}
	msg := fmt.Sprintf("Reverted by %s (%s): main went red at %s and this landing was the only change since the last green commit. "+
		"Reopened for rework. The reverted commits are still in main's history, so a plain re-merge of the old branch brings nothing back: "+
		"start from main, re-apply the change (git revert %s), fix it, and submit again.",
		work.BeadID, res.LandedCommit, landed, res.LandedCommit)
	if err := r.Beads.AddComment(culprit, msg); err != nil {
		r.logf("commenting on %s: %v", culprit, err)
	}
	open := string(beads.StatusOpen)
	update := beads.UpdateOptions{
		Status:    &open,
		AddLabels: []string{land.LabelRework},
		Force:     true,
	}
	// A human-only culprit keeps its holder, as a rejection does: only a
	// person can produce its branch. An overseer-only or
	// operator-only culprit is kept the same way. A culprit a bird
	// holds keeps that bird, which submitted the branch. An
	// unreadable culprit keeps its assignee too, since the holder is not known
	// to be wrong.
	if cul, err := r.Beads.Show(culprit); err != nil {
		r.logf("reading %s for its holder: %v", culprit, err)
	} else if cul != nil && !dispatch.HumanHeld(cul.Labels) && (r.BirdOwned == nil || !r.BirdOwned(cul.Assignee)) {
		unassigned := ""
		update.Assignee = &unassigned
	}
	if err := r.Beads.Update(culprit, update); err != nil {
		r.logf("reopening %s for rework: %v", culprit, err)
	}
	// The revert is told, so the red-main beads are a dispatcher's again: the
	// fix forward is the reopened culprit's, not theirs. The clear
	// runs last, after the comment and the reopen whether or not they returned
	// an error: while the record stands, a restart still sees the revert owed
	// and tells it again, so a stop between these writes repeats the comment
	// instead of losing the reopen. A bd call that failed is cleared too, or a
	// revert it cannot write to would be retold on every start for ever.
	r.clearRevertInFlight()
	r.status(fmt.Sprintf("main reverted %s's landing %s as %s; %s reopened for rework", culprit, short(landed), short(res.LandedCommit), culprit))
}

// RevertRejected handles a rework rejection of a revert: no polecat reworks
// a revert, so the bead is closed and the red-main beads stand. It reports
// whether work was a revert.
func (r *RedMain) RevertRejected(work land.Work, rej *land.Rejection) bool {
	culprit, _, ok := r.revertOf(work.BeadID)
	if !ok {
		return false
	}
	// No revert is in flight once it is rejected, so the red-main beads are
	// the fix forward again.
	r.clearRevertInFlight()
	reason := fmt.Sprintf("revert of %s did not land (%s): %s; the red-main beads stand", culprit, rej.Kind, land.NoteField(rej.Reason))
	if err := r.Beads.Update(work.BeadID, beads.UpdateOptions{RemoveLabels: []string{land.LabelRework}}); err != nil {
		r.logf("removing %s from %s: %v", land.LabelRework, work.BeadID, err)
	}
	if err := r.Beads.CloseWithReason(reason, work.BeadID); err != nil {
		r.logf("closing %s: %v", work.BeadID, err)
	}
	r.status("main still red: " + reason)
	return true
}

// PostLandDropped is the durable record of pending post-land entries dropped at
// the bound: how many, the oldest sha, and when the last drop happened.
type PostLandDropped struct {
	Count  int       `json:"count"`
	Oldest string    `json:"oldest"` // the oldest sha dropped
	At     time.Time `json:"at"`
}
