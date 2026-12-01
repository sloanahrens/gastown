package land

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/specdispatch"
)

// The post-landing follow-up feed: after a landing om approved at or above the
// rig's own bar, the worker files shaped beads for the minor findings om raised
// and did not block on, de-duplicated against the beads earlier landings filed
// (gt-s01pn); a comment or test_style minor becomes one note on the bead instead
// (gt-u643bb). A finding that really must be fixed refuses the landing instead;
// this feed is for the ones worth fixing and not worth holding the queue for
// (gt-4ty22).

const (
	// FollowUpLabel is the label every filed bead wears and the one a later run
	// lists to find the beads it must de-duplicate against. A landing whose own
	// bead wears it files nothing (gt-4ty22).
	FollowUpLabel = "om-followup"

	// DefaultFollowupBackpressure is the open follow-up count at which the feed
	// stops filing for a rig that configures none. It is backpressure rather
	// than a cap, so the count falling back under it resumes the feed on the
	// next landing (gt-4ty22).
	DefaultFollowupBackpressure = 40

	// DefaultFollowupMaxAddedLines is the added-line budget a follow-up bead
	// may spend for a rig that configures none (gt-eyum7q).
	DefaultFollowupMaxAddedLines = 80

	// DefaultFollowupMaxFiles is the file-count budget a follow-up bead may
	// touch for a rig that configures none (gt-eyum7q).
	DefaultFollowupMaxFiles = 3

	// followUpPriority is the priority a filed bead takes: every finding a
	// passing review leaves is a minor, which is work nobody is waiting on, so
	// it sorts below the queue's own beads.
	followUpPriority = 3

	// followUpTimeout bounds the whole feed — the de-duplication read, the
	// comments and the file. The landing is already recorded when it runs, so a
	// Dolt that is slow or wedged costs a log line and nothing else.
	followUpTimeout = 20 * time.Second

	// FollowUpListLimit bounds the de-duplication read, so the feed's cost does
	// not grow with a town's whole history of follow-ups. A bead past the bound
	// is not de-duplicated against, which costs at most a repeat bead.
	FollowUpListLimit = 1000

	// followupFindingsPerBead is how many om-fp findings an open follow-up bundle
	// carries before it is full: a bundle at this count takes no more, and the
	// lookup opens a new one beside it. Six findings never fit the budget gt done
	// enforces (gt-hp9ce8).
	followupFindingsPerBead = 3

	// followupQueueAlertOver is the queued-finding count the feed's alert is
	// raised over: the backpressure bound counts open beads, so a queue longer
	// than this is the signal that held findings are piling up with no bead
	// (gt-7nbxgw, gt-rkew3w).
	followupQueueAlertOver = 40
)

// FollowupSpec is one follow-up bead to file.
type FollowupSpec struct {
	Title string
	Body  string
	// Acceptance is the box lines of the body's Acceptance section. It is set
	// on the bead's acceptance field, which gt done reads, so the boxes the
	// worker ticks are the ones the body lists (gt-ejsl5v).
	Acceptance string
	Labels     []string
	Priority   int
}

// FollowupBeads is the beads surface the feed reads and writes.
//
// It stands beside Beads rather than joining it because both methods carry this
// package's own types: Beads is the surface beads.Client itself satisfies
// (`var _ Beads = beads.Client(nil)`), and beadsfake — which land's tests pass
// as Beads — cannot import this package (a test-time import cycle), so a method
// returning ExistingFollowup can never be part of it.
type FollowupBeads interface {
	// CreateFollowup files spec and returns the new bead's id.
	CreateFollowup(spec FollowupSpec) (id string, err error)
	// ListFollowups returns the beads labeled label, open and closed, at most
	// a bounded number of them: the set a landing de-duplicates against.
	ListFollowups(label string) ([]ExistingFollowup, error)
	// AppendFollowup adds a landing's lines, boxes and labels to the open bundle
	// id, wrapping ErrBundleFull when it has no room for them.
	AppendFollowup(id string, add FollowupAddition) error
}

// ErrBundleFull is what appending to an open bundle reports, wrapped, when the
// bundle has no room for the addition (no Goal bullet, no box to place it by, or
// the boxes of a landing already there): the feed files a new bundle on it and
// reports any other error as the failure it is.
var ErrBundleFull = errors.New("follow-up bundle has no room for the addition")

// followupSkips is what a landing's feed dropped because FollowupSkip named a
// reason: how many findings, each reason once (gt-3v8jno), and one audit entry per
// finding, with its class, file, reason and fingerprint, in the order skipped
// (gt-xwdiiy). A finding is keyed by its fingerprint because the feed reads a queue
// line more than once while it decides whether the line is covered.
type followupSkips struct {
	// answers is the hook's answer for each finding of a landing's pass, by the
	// finding's bead and fingerprint: the drain and the compaction read a queue
	// line up to three times, and a stateful hook that answered differently on a
	// second ask left the line half consumed (gt-r66hk7).
	answers    map[followupAnswerKey]string
	entries    []FollowupSkipped // one per skipped finding, in the order skipped (gt-xwdiiy)
	findings   map[string]bool
	reasons    map[string]bool
	count      int
	reasonList []string
	// failure is the first panic of the landing's FollowupSkip, rendered for the
	// one log line that reports it: the hook is asked more than once per queued
	// finding, so a policy that panics every call is still named once per landing
	// rather than once per call (gt-g97vlb).
	failure string
}

// skipped is the audit entry of each finding the hook dropped this pass, in the
// order they were dropped (gt-xwdiiy).
func (s *followupSkips) skipped() []FollowupSkipped { return s.entries }

// guarded runs one call of a policy function the daemon sets, on the feed
// goroutine, which has no recover of its own: a panic must end neither the feed nor
// the landing worker, so it gives the empty answer, and the first panic of the
// landing is kept as the one line that reports it (gt-g97vlb, gt-xwdiiy).
func (s *followupSkips) guarded(what, then string, call func() string) (answer string) {
	defer func() {
		if v := recover(); v != nil && s.failure == "" {
			s.failure = fmt.Sprintf("the follow-up %s failed (%v); %s", what, v, then)
		}
	}()
	return call()
}

// followupAnswerKey is what the skip hook is asked about: the landing and the whole
// candidate, every field the hook can read. A coarser key (the fingerprint
// normalizes the title) let two candidates the hook answers differently share the
// first one's answer; every field is a string or an int, so it is a valid key and
// one hook input is one answer (gt-5evt7q). Touched is left out because a slice
// would make the key non-comparable, and because the feed sets it on a replay
// after the hook has answered, so the hook never reads it (gt-vn8dhf).
type followupAnswerKey struct {
	bead                                            string
	id, path, title, detail, claim, severity, class string
	line                                            int
}

// answerKey is the key c's answer is kept under for the landing bead.
func answerKey(bead string, c FollowupCandidate) followupAnswerKey {
	return followupAnswerKey{bead: bead, id: c.ID, path: c.Path, title: c.Title, detail: c.Detail,
		claim: c.Claim, severity: c.Severity, class: c.Class, line: c.Line}
}

func newFollowupSkips() *followupSkips {
	return &followupSkips{answers: map[followupAnswerKey]string{}, findings: map[string]bool{}, reasons: map[string]bool{}}
}

// record counts a finding the policy skipped, keeps its reason once and, the first
// time it sees the finding's fingerprint, keeps its audit entry: classOf is called
// only then, so the class function is asked once per skipped finding of a pass
// (gt-xwdiiy).
func (s *followupSkips) record(c FollowupCandidate, reason string, classOf func() string) {
	if key := Fingerprint(c.Path, c.Title); !s.findings[key] {
		s.findings[key] = true
		s.count++
		// The entry names the finding by its fingerprint and file, never its title
		// or its claim: the text stays in the landing that raised it (gt-xwdiiy).
		s.entries = append(s.entries, FollowupSkipped{Class: classOf(), File: c.Path, Reason: reason, Fingerprint: key})
	}
	if !s.reasons[reason] {
		s.reasons[reason] = true
		s.reasonList = append(s.reasonList, reason)
	}
}

// skippedCandidates drops the candidates FollowupSkip names a reason for,
// before the de-duplication decision, the queue or a bead body sees them, and
// records each so the feed logs it (gt-3v8jno). A nil hook keeps every
// candidate, which is how every rig behaves until the daemon sets one, and a
// hook that panics keeps the candidate it was asked about too (gt-g97vlb).
func (l *Lander) skippedCandidates(w Work, cands []FollowupCandidate, skips *followupSkips) []FollowupCandidate {
	if l.FollowupSkip == nil {
		return cands
	}
	kept := make([]FollowupCandidate, 0, len(cands))
	for _, c := range cands {
		// The hook is a policy the daemon sets, and the feed goroutine it is
		// asked on has no recover of its own: a panic must keep the finding
		// rather than end the landing worker with the landing it was filing for.
		// It is kept like an empty reason and named once per landing, and the
		// hook is still asked exactly once per candidate (gt-g97vlb), and once
		// per finding in a pass: the answer, a panic's included, is kept.
		key := answerKey(w.BeadID, c)
		reason, asked := skips.answers[key]
		if !asked {
			reason = skips.guarded("skip policy", "keeping the finding", func() string { return l.FollowupSkip(w, c) })
			skips.answers[key] = reason
		}
		if reason == "" {
			kept = append(kept, c)
			continue
		}
		skips.record(c, reason, func() string {
			if l.FollowupClass == nil {
				return ""
			}
			return skips.guarded("class function", "recording the empty class", func() string { return l.FollowupClass(c) })
		})
	}
	return kept
}

// fileFollowups files the follow-up beads this landing earns, or comments on
// the bead an earlier landing already filed for one of its findings, and files
// what an earlier landing's backpressure bound held back (gt-s01pn, gt-3arxj).
//
// It runs once the landing is recorded and every failure is logged and dropped:
// the record is written, and nothing here may change the result or hold the
// queue past followUpTimeout.
func (l *Lander) fileFollowups(repo Repo, base string, w Work, res Result) {
	if l.Followups == nil {
		return // the feed is off for this rig
	}
	// Only om's own approval. skipped, error: and overseer: are not verdicts om
	// reached, and a landing it rejected was rejected rather than recorded.
	if res.Verdict.Verdict != VerdictApprove {
		return
	}
	// The floor is the rig's own threshold at base, read the way the review read
	// it: the landing om approved at its bar is the one worth a follow-up. There
	// is no ceiling — a landing that risks a great deal and still passes leaves
	// as many minors as one that barely passes, and the review stays strictest
	// when every finding of a passing landing is written down (gt-4ty22).
	threshold, err := OMThresholdAt(repo, base)
	if err != nil {
		l.logf("%s: could not read the .om.json threshold the follow-up feed floors on (%v); reading it as 0", w.BeadID, err)
	}
	var findings []FollowupCandidate
	var noted []Finding
	skips := newFollowupSkips()
	if res.Verdict.Score >= threshold {
		// A comment or test_style minor is a note on this landing's own bead
		// rather than a follow-up bead, and the split comes before the
		// de-duplication, so it is never filed and never queued (gt-u643bb).
		filed, notes := splitNoted(followupFindings(res.Verdict.Findings))
		noted = notes
		findings = l.skippedCandidates(w, followupCandidates(filed), skips)
	}
	// The feed runs for a landing with nothing of its own to file too, because
	// that landing is the room a held landing was waiting for (gt-3arxj), and
	// when the policy skipped everything: the line is the only record (gt-3v8jno).
	// A landing whose minors are all notes runs for the note alone (gt-u643bb).
	if len(findings) == 0 && len(noted) == 0 && l.Reviews == nil && skips.count == 0 {
		return
	}
	// The pod-engine doc is read once for the whole feed run, at the base the
	// threshold was read at, and every group the run files is checked against
	// that one read (gt-nlw44e). A doc that cannot be read pins nothing, and the
	// line says so once.
	pinDoc, err := readPodEngineDoc(repo, base)
	if err != nil {
		l.logf("%s: could not read %s at %s to see which files it pins (%v); no follow-up group is marked pinned", w.BeadID, podEngineDocFile, base, err)
	}
	// The feed runs on its own goroutine so its timeout can abandon it, and it
	// hands its log lines back rather than writing them, so a feed that
	// outlives the timeout cannot interleave with the next landing's log
	// (gt-s01pn).
	done := make(chan []string, 1)
	go func() { done <- l.followupFeed(w, res, findings, noted, skips, pinDoc, base) }()
	select {
	case lines := <-done:
		for _, line := range lines {
			l.logf("%s: %s", w.BeadID, line)
		}
	case <-time.After(followUpTimeout):
		l.logf("%s: the follow-up feed did not finish in %s; the landing is unaffected", w.BeadID, followUpTimeout)
	}
}

// followupFeed is the feed's I/O for one landing: the de-duplication read, the
// comments a repeat earns, and the beads the new findings earn. It returns the
// lines it wants logged and never returns an error — every failure is a line
// the caller logs and the landing does not see.
func (l *Lander) followupFeed(w Work, res Result, findings []FollowupCandidate, noted []Finding, skips *followupSkips, pinDoc, base string) (lines []string) {
	// Logged on every path, including a feed that files nothing (gt-3v8jno), and
	// through these lines rather than written directly, so a feed the landing
	// abandons on its timeout cannot interleave with the next landing's log
	// (gt-g97vlb).
	defer func() {
		// The pass's skipped findings are written once, here, after both the
		// landing's own and the queue's were asked. A failed append is a line and is
		// never retried: a later chunk can fail after earlier ones are on disk
		// (gt-vl0bl6).
		// A nil Reviews is a Lander with no reviews log: the daemon always sets it
		// (landing_worker.go, landings.go), and every other use of it in the feed
		// is nil-guarded the same way (queuedForRig, the queue writes), so there is
		// nowhere to record and no line to log.
		if got := skips.skipped(); len(got) > 0 && l.Reviews != nil {
			rec := FollowupSkipsRecord{BeadID: w.BeadID, Rig: w.Rig, At: l.now().UTC(), Findings: got}
			if err := l.Reviews.AppendSkipsChunked(rec); err != nil {
				lines = append(lines, fmt.Sprintf("could not record %s for %s in the reviews log (%v); the landing is unaffected and the write is not retried", findingsPhrase(len(got)), w.BeadID, err))
			}
		}
		if skips.failure != "" {
			lines = append(lines, skips.failure)
		}
		if skips.count > 0 {
			lines = append(lines, fmt.Sprintf("skipped %s: %s", findingsPhrase(skips.count), strings.Join(skips.reasonList, "; ")))
		}
	}()
	// The queue is read first, so a landing with nothing of its own to file and
	// no queue behind it costs one read of the review log and nothing else
	// (gt-3arxj).
	queued, err := l.queuedForRig(w.Rig)
	if err != nil {
		lines = append(lines, fmt.Sprintf("could not read the %s queue the reviews log keeps (%v); filing nothing from it for this landing", FollowUpLabel, err))
	}
	if len(findings) == 0 && len(noted) == 0 && len(queued) == 0 {
		return lines
	}
	issue, err := l.Beads.Show(w.BeadID)
	if err != nil {
		// Only a read work bead can rule out that this landing is itself a
		// follow-up, and a follow-up of a follow-up is how the feed would never
		// drain: every fix generates its own new minors.
		return append(lines, fmt.Sprintf("could not read the work bead to see whether it is a %s bead itself (%v); filing nothing for this landing", FollowUpLabel, err))
	}
	if beads.HasLabel(issue, FollowUpLabel) {
		return append(lines, fmt.Sprintf("the bead is a %s follow-up itself, and a follow-up of a follow-up never drains the feed; filing nothing", FollowUpLabel))
	}
	if len(noted) > 0 {
		// The note needs no de-duplication read, and a failed write is a line
		// and nothing else (gt-u643bb).
		if err := l.Beads.AddComment(w.BeadID, followupNoteComment(w, res, noted)); err != nil {
			lines = append(lines, fmt.Sprintf("could not note the %s on %s (%v)", findingsPhrase(len(noted)), w.BeadID, err))
		}
	}
	existing, err := l.Followups.ListFollowups(FollowUpLabel)
	if err != nil {
		// Filing with no view of what exists would file a paraphrase of an
		// existing bead for every finding of every landing, so a failed read
		// files nothing.
		return append(lines, fmt.Sprintf("could not list the %s beads (%v); filing nothing for this landing", FollowUpLabel, err))
	}
	// What an earlier landing's bound held back is older work than this
	// landing's findings, so it goes out first, while the bound leaves it room
	// (gt-3arxj).
	var waiting []QueuedFollowup
	lines, existing, waiting = l.drainQueue(queued, existing, lines, skips, pinDoc, base)
	if len(waiting) < len(queued) {
		lines = append(lines, l.compactQueue(w.Rig, existing, skips, base)...)
	}
	// The bead bound counts beads, so it can hold at 40 while held findings pile
	// up behind it with no bead of their own: a queue longer than
	// followupQueueAlertOver findings after this landing's drain is that, and one
	// alert per landing names it (gt-rkew3w). The count is over the lines the
	// drain left waiting, not the lines after the consumed ones: the drain skips
	// past a held line and still consumes a line behind it, so the two are not
	// the same (gt-rkew3w). A nil sink reports nothing, and a queue the feed
	// could not read is empty here, its line already logged.
	if n := queuedFindingCount(waiting); n > followupQueueAlertOver && l.FollowupAlert != nil {
		l.FollowupAlert(fmt.Sprintf("%d follow-up findings are queued with no bead, at the %d-bead bound", n, l.followupBackpressure()))
	}
	// The beads an earlier attempt at this landing filed. They are this
	// landing's own work, so a retry says nothing to them — the "seen again"
	// comment is for a finding another landing raised (gt-4ty22).
	own := followupIDsForCommit(existing, res.LandedCommit)
	// The backpressure bound is not checked here. A finding that repeats an
	// existing bead earns its "seen again" comment however many beads are open,
	// so only the fresh findings meet the bound, in fileFollowupBeads, which
	// holds back what it cannot file (gt-qaelo).
	var fresh []FollowupCandidate
	for _, c := range findings {
		switch d := Decide(c, existing, 0); d.Action {
		case DedupeComment:
			// The finding is already filed: the repeat goes on that bead's
			// history, and nothing new is filed for it.
			if own[d.Target] {
				continue
			}
			if err := l.Beads.AddComment(d.Target, followupComment(w, res, c)); err != nil {
				lines = append(lines, fmt.Sprintf("could not comment %s for the finding it repeats (%v)", d.Target, err))
			}
		default:
			fresh = append(fresh, c)
		}
	}
	if len(fresh) == 0 {
		return lines
	}
	_, held, filed := l.fileFollowupBeads(w, res, fresh, existing, pinDoc)
	lines = append(lines, filed...)
	return append(lines, l.queueHeld(w, res, held)...)
}

// queuedForRig is the queue lines this rig's landings left, oldest first.
func (l *Lander) queuedForRig(rig string) ([]QueuedFollowup, error) {
	if l.Reviews == nil {
		return nil, nil
	}
	queued, err := l.Reviews.Queued()
	if err != nil {
		return nil, err
	}
	out := make([]QueuedFollowup, 0, len(queued))
	for _, q := range queued {
		if q.Rig == rig {
			out = append(out, q)
		}
	}
	return out, nil
}

// queuedFindingCount is how many findings the rig's queue still holds, each
// finding once however many queue lines name it: a line is read more than once
// while the feed decides whether it is covered, so the count is of findings, not
// of reads (gt-7nbxgw). A finding om gave no id cannot be matched to another, so
// each such finding counts on its own.
func queuedFindingCount(queued []QueuedFollowup) int {
	seen := make(map[string]bool)
	n := 0
	for _, q := range queued {
		for _, f := range q.Findings {
			if id := strings.TrimSpace(f.ID); id != "" {
				if seen[id] {
					continue
				}
				seen[id] = true
			}
			n++
		}
	}
	return n
}

// drainQueue files the findings earlier landings held back in the queue, oldest
// line first, while the bound leaves room. A line whose findings a bead
// already carries — filed by an earlier drain or by the landing that raised
// them, and whether that bead is open or closed — is left alone: the queue line
// is the feed's own bookkeeping, so there is nothing to comment and nothing to
// file again (gt-3arxj). A line the feed holds back again — by the bound, the
// week's budget, or a write — stays where it is rather than being queued twice.
// It returns the lines it wants logged, the beads the drain filed so the caller
// de-duplicates against them too, and the queue lines the feed is not done with:
// a line every finding of which is covered may be compacted away, while a line
// still waiting stays for a landing with room. The waiting lines need not be a
// tail of the queue — a held line can sit ahead of a consumed one — so the alert
// counts them rather than the lines after the consumed ones (gt-3arxj,
// gt-rkew3w).
func (l *Lander) drainQueue(queued []QueuedFollowup, existing []ExistingFollowup, lines []string, skips *followupSkips, pinDoc, base string) ([]string, []ExistingFollowup, []QueuedFollowup) {
	bound := l.followupBackpressure()
	var waiting []QueuedFollowup
	for i, q := range queued {
		if openFollowups(existing) >= bound {
			// A landing with no room files nothing from the queue, and the queue
			// waits for the count to fall.
			return lines, existing, append(waiting, queued[i:]...)
		}
		fresh := l.queuedCandidates(q, base, existing, skips)
		if len(fresh) == 0 {
			continue
		}
		w := Work{BeadID: q.Bead, Rig: q.Rig}
		res := Result{LandedCommit: q.Landed, Verdict: Verdict{Verdict: VerdictApprove, Score: q.Score}}
		filed, held, more := l.fileFollowupBeads(w, res, fresh, existing, pinDoc)
		lines = append(lines, more...)
		existing = append(existing, filed...)
		if len(held) > 0 {
			// fileFollowupBeads logged the actual hold above: the bound, the
			// week's budget, or a failed write, so the line names no cause
			// (gt-9r0owg).
			lines = append(lines, fmt.Sprintf("the feed held %s of the queue on %s back again; the queue line stays for a landing with room", findingsPhrase(len(held)), q.Bead))
		}
		// A line is consumed only once every finding on it is covered: a bead
		// that could not be filed leaves its line waiting, whatever the feed
		// logged about it (gt-3arxj).
		if len(l.queuedCandidates(q, base, existing, skips)) > 0 {
			waiting = append(waiting, q)
		}
	}
	return lines, existing, waiting
}

// compactQueue drops the queue lines the feed is done with from the review log,
// so a town's log does not carry every queue line it ever wrote and every
// landing does not rescan them (gt-3arxj). A line still waiting, and every
// verdict, is left exactly as it was. A log that cannot be compacted is a feed
// line and nothing more: the findings it names are already covered, so the
// queue still drains, just slower.
//
// The log is the town's and existing is this rig's beads, so only this rig's
// lines can be judged covered: another rig's line whose findings read like one
// of this rig's beads is still waiting to be filed in its own rig, and
// dropping it would lose the finding (gt-3arxj).
func (l *Lander) compactQueue(rig string, existing []ExistingFollowup, skips *followupSkips, base string) []string {
	if l.Reviews == nil {
		return nil
	}
	res, err := l.Reviews.Compact(func(q QueuedFollowup) bool {
		return q.Rig == rig && len(l.queuedCandidates(q, base, existing, skips)) == 0
	})
	if err != nil {
		return []string{fmt.Sprintf("could not compact the %s of its consumed queue lines (%v)", ReviewsFileName, err)}
	}
	var lines []string
	if res.Unread > 0 {
		lines = append(lines, fmt.Sprintf("skipped %d line(s) too long to examine in the %s; compaction kept them as they were", res.Unread, ReviewsFileName))
	}
	if res.Dropped > 0 {
		lines = append(lines, fmt.Sprintf("dropped %d consumed queue line(s) from the %s", res.Dropped, ReviewsFileName))
	}
	return lines
}

// fileFollowupBeads files the beads the fresh findings of one landing earn —
// one for the landing, or one per package — and leaves one comment on the work
// bead naming them. existing is the de-duplication read, so the backpressure
// bound is applied to every bead the landing files rather than once to the
// landing: a landing that splits into three beads stops at the bound instead of
// carrying the queue past it (gt-4ty22). The week's budget is applied the same
// way: a plan that would carry the feed past its share of the week's landings
// is held back with the findings below it (gt-y5wvum). It returns the beads it
// filed, the findings the bound held back, and the lines it wants logged.
func (l *Lander) fileFollowupBeads(w Work, res Result, fresh []FollowupCandidate, existing []ExistingFollowup, pinDoc string) (filed []ExistingFollowup, held []FollowupCandidate, lines []string) {
	day := l.now().UTC()
	plans := FollowupPlans(w, res, day, fresh)
	bound := l.followupBackpressure()
	open := openFollowups(existing)
	// The budget measures a week of the feed: the beads it has filed in the
	// last seven days against the landings in the same days. A rig with no
	// landings file wired has no weekly budget, and the line says so
	// (gt-y5wvum). A file that exists and cannot be read is a read the code
	// could not make: it says nothing about room, so it is not read as room.
	// The configured budget stands with the week's landings at none, which
	// allows only the week's first followupBudgetFloor beads; a broken log
	// therefore holds the feed rather than filing every plan through it
	// (gt-5hyv80).
	cutoff := l.now().Add(-FollowupBudgetWindow)
	filedThisWeek, undated := FiledSince(existing, cutoff)
	// A bead whose filed stamp did not parse cannot be placed in a week, so the
	// count leaves it out and the feed says so: a parse failure reads as a bead
	// the count could not date, never as one that was not filed (gt-ytgo9c).
	if undated > 0 {
		lines = append(lines, fmt.Sprintf("%d %s bead(s) have no readable filed stamp and are outside the week's count of %d; they still count against the open-bead bound", undated, FollowUpLabel, filedThisWeek))
	}
	landedThisWeek := 0
	budget := l.FollowupBudgetPercent
	if l.Landings == nil {
		budget = -1
		lines = append(lines, "no landings file is wired, so filing without a weekly budget for this landing")
	} else if landed, err := LandedSince(l.Landings, cutoff); err != nil {
		lines = append(lines, fmt.Sprintf("could not read the week's landings the follow-up budget counts against (%v); holding past the first %d beads", err, followupBudgetFloor))
	} else {
		landedThisWeek = landed
	}
	if budget == 0 {
		budget = DefaultFollowupBudgetPercent
	}
	var ids, appended []string
	// stop is the line that says why the feed stopped creating beads, once it has:
	// an append never counts against the bound or the budget, so the plans below
	// the stop that have an open bundle still append (gt-n9v7r7).
	var stop func(held int) string
	groups := followupGroups(fresh)
	markPinnedGroups(groups, pinDoc)
	for i, p := range plans {
		g := groups[i]
		// A bundle that refuses an append (ErrBundleFull: no room, or a body
		// InsertFollowupLines cannot place the addition in) is dropped from the
		// candidates and the lookup asked again, so a refusing older bundle never
		// shadows a newer one; a new bundle is filed when none is left, and for
		// the rest of a group that overflowed the one it appended to
		// (gt-hx4s0j, gt-ntkwh0).
		done, remaining := false, p.Findings
	lookup:
		for candidates := existing; ; {
			bundle, ok := FindOpenBundle(candidates, day, g.Key)
			if !ok {
				break
			}
			// A group larger than the room left in the bundle fills it and
			// files the rest as bundles of their own, at most
			// followupFindingsPerBead findings each (gt-ntkwh0); the room is the
			// findings-per-bead cap less what the bundle carries (gt-fpfw9y).
			take, rest := g, []FollowupCandidate(nil)
			if room := followupFindingsPerBead - fingerprintLabelCount(bundle.Labels); len(g.Findings) > room {
				take = followupGroup{Key: g.Key, Package: g.Package, Pinned: g.Pinned, Findings: g.Findings[:room]}
				rest = g.Findings[room:]
			}
			add := bundleAddition(w, res, take)
			err := l.Followups.AppendFollowup(bundle.ID, add)
			switch {
			case errors.Is(err, ErrBundleFull):
				// An empty addition fits any body that has a Goal bullet and an
				// Acceptance box, so false means the body is malformed.
				why := "full"
				if _, fits := InsertFollowupLines(bundle.Description, FollowupAddition{}); !fits {
					why = "malformed"
				}
				lines = append(lines, fmt.Sprintf("the follow-up bead %s refused an append (%s); trying the next open bundle", bundle.ID, why))
				candidates = slices.DeleteFunc(slices.Clone(candidates), func(e ExistingFollowup) bool { return e.ID == bundle.ID })
			case err != nil:
				// The group is held, not dropped: the feed's queue keeps held
				// findings for a later landing (gt-ntkwh0 queues a failed write
				// itself and supersedes this).
				held = append(held, p.Findings...)
				lines = append(lines, fmt.Sprintf("could not append %s to the follow-up bead %s (%v)", findingsPhrase(len(p.Findings)), bundle.ID, err))
				done = true
				break lookup
			default:
				for j := range existing {
					if existing[j].ID == bundle.ID {
						existing[j].Labels = append(slices.Clone(existing[j].Labels), add.Labels...)
					}
				}
				appended = append(appended, bundle.ID)
				lines = append(lines, fmt.Sprintf("appended %s of the landing at %.2f to %s", findingsPhrase(len(take.Findings)), res.Verdict.Score, bundle.ID))
				if len(rest) == 0 {
					done = true
				} else {
					remaining = rest
				}
				break lookup
			}
		}
		if done {
			continue
		}
		// What is left of the group is filed in bundles of at most
		// followupFindingsPerBead findings each, the cap an open bundle fills
		// to, so a group of seven files 3, 3 and 1 and no bundle is born over
		// the cap. Each bundle counts against the bound and the budget; one
		// that cannot be filed holds its findings and every later one's, which
		// the feed's queue keeps for a later landing, and the appended part is
		// never queued again.
		for from := 0; from < len(remaining); from += followupFindingsPerBead {
			chunk := remaining[from:min(from+followupFindingsPerBead, len(remaining))]
			if stop == nil && open+len(ids) >= bound {
				at := open + len(ids)
				stop = func(held int) string { return l.holdBack(at, bound, held) }
			}
			if stop == nil && !BudgetAllows(filedThisWeek+len(ids), landedThisWeek, budget) {
				at := filedThisWeek + len(ids)
				stop = func(held int) string {
					return fmt.Sprintf("%d %s beads for %d landings in the last 7 days, at the %d-percent weekly budget; held back %s for this landing",
						at, FollowUpLabel, landedThisWeek, budget, findingsPhrase(held))
				}
			}
			if stop != nil {
				held = append(held, remaining[from:]...)
				break
			}
			spec := bundleSpec(w, res, day, followupGroup{Key: g.Key, Package: g.Package, Pinned: g.Pinned, Findings: chunk})
			id, err := l.Followups.CreateFollowup(spec)
			if err != nil {
				held = append(held, remaining[from:]...)
				lines = append(lines, fmt.Sprintf("could not file the follow-up bead for %s (%v)", findingsPhrase(len(chunk)), err))
				break
			}
			ids = append(ids, id)
			// CreatedAt is the feed's clock, so a later call in this same feed
			// counts this bead in the week's filed total (gt-y5wvum).
			filed = append(filed, ExistingFollowup{ID: id, Title: spec.Title, Description: spec.Body, Status: "open", Labels: spec.Labels, CreatedAt: l.now()})
			// A bundle filed here is one the later groups of this landing look
			// up. A landing has one group per cut key, so no later group carries
			// this bundle's labels and the lookup never finds it; the line stays
			// so a repeated key appends rather than files a second bead (gt-v7dolf).
			existing = append(existing, filed[len(filed)-1])
			lines = append(lines, fmt.Sprintf("filed %s for %s of the landing at %.2f", id, findingsPhrase(len(chunk)), res.Verdict.Score))
		}
	}
	if stop != nil {
		lines = append(lines, stop(len(held)))
	}
	if len(ids)+len(appended) == 0 {
		return filed, held, lines
	}
	// The work bead is where a reader of the landing finds what its minors
	// became, so the beads filed or appended to are named there and nowhere else
	// (gt-4ty22).
	if err := l.Beads.AddComment(w.BeadID, followupFiledComment(ids, appended, res)); err != nil {
		lines = append(lines, fmt.Sprintf("could not comment the filed follow-up onto %s (%v)", w.BeadID, err))
	}
	return filed, held, lines
}

// queueHeld records the findings the bound held back in the reviews log, so the
// landing's own record keeps them whole and a later landing with room files
// them (gt-3arxj). A log that cannot be written is named in the feed's lines:
// the findings are as lost as they were before, and the landing is unaffected.
func (l *Lander) queueHeld(w Work, res Result, held []FollowupCandidate) []string {
	if len(held) == 0 {
		return nil
	}
	if l.Reviews == nil {
		return []string{fmt.Sprintf("no reviews log to queue the %s the bound held back", findingsPhrase(len(held)))}
	}
	q := QueuedFollowup{Bead: w.BeadID, Rig: w.Rig, At: l.now().UTC(),
		Landed: res.LandedCommit, Score: res.Verdict.Score, Findings: heldFindingTexts(held)}
	if err := l.Reviews.AppendQueue(q); err != nil {
		return []string{fmt.Sprintf("could not queue the %s the bound held back (%v)", findingsPhrase(len(held)), err)}
	}
	return []string{fmt.Sprintf("queued the %s the bound held back in the %s, to file when the open count falls", findingsPhrase(len(held)), ReviewsFileName)}
}

// queuedCandidates is a queue line's findings as the feed files them: the
// minors om raised that file a bead at all, that FollowupSkip keeps and that no
// bead already carries (gt-3arxj, gt-3v8jno). A noted finding is dropped here
// too, so an old queue line never files one (gt-u643bb).
//
// base is this landing's base: each finding the queue would file is marked with
// the short commits that touched its file in the queue line's landing..base, so
// a body says the file changed since the landing (gt-vn8dhf).
func (l *Lander) queuedCandidates(q QueuedFollowup, base string, existing []ExistingFollowup, skips *followupSkips) []FollowupCandidate {
	// The queue line keeps the landing's bead and rig, not its branch or head.
	filed, _ := splitNoted(followupFindings(queuedFindings(q.Findings)))
	cands := l.skippedCandidates(Work{BeadID: q.Bead, Rig: q.Rig}, followupCandidates(filed), skips)
	var fresh []FollowupCandidate
	for _, c := range cands {
		if Decide(c, existing, 0).Action == DedupeComment {
			continue
		}
		// The mark is set after the skip hook and the decision, so neither reads
		// it and the answer it caches is keyed without it (gt-vn8dhf).
		c.Touched = l.pathTouched(q.Landed, base, c.Path)
		fresh = append(fresh, c)
	}
	return fresh
}

// pathTouched is the short commits that touched path in landed..base: the mark a
// replayed finding carries when its file changed since the landing (gt-vn8dhf).
// The hook is a function the daemon sets, and the feed goroutine has no recover
// of its own, so a panic gives the empty answer rather than ending the landing
// worker with the landing it was filing for. No hook, an empty range, a finding
// om named no file for, or an answer of nothing but blanks leave the finding
// unmarked.
func (l *Lander) pathTouched(landed, base, path string) (touched []string) {
	if l.PathTouched == nil || landed == "" || base == "" || strings.TrimSpace(path) == "" {
		return nil
	}
	defer func() {
		if v := recover(); v != nil {
			touched = nil
		}
	}()
	for _, sha := range l.PathTouched(landed, base, path) {
		if sha = strings.TrimSpace(sha); sha != "" {
			touched = append(touched, sha)
		}
	}
	return touched
}

// heldFindingTexts is the findings the bound held back, as the queue line keeps
// them: scrubbed like a verdict's findings, because the queue line is the same
// review log (gt-uxbi5y).
func heldFindingTexts(held []FollowupCandidate) []ReviewFindingText {
	out := make([]ReviewFindingText, 0, len(held))
	for _, c := range held {
		out = append(out, ReviewFindingText{ID: c.ID, Severity: c.Severity, File: scrubClaim(c.Path), Line: c.Line, Title: scrubClaim(c.Title), Claim: boundedClaim(scrubClaim(c.Claim)), Class: c.Class})
	}
	return out
}

// queuedFindings reads a queue line's findings back as om's own shape, so a
// held finding is filed by the same code that files a fresh one (gt-3arxj).
func queuedFindings(texts []ReviewFindingText) []Finding {
	out := make([]Finding, 0, len(texts))
	for _, t := range texts {
		out = append(out, Finding{ID: t.ID, Severity: t.Severity, Path: t.File, Line: t.Line, Title: t.Title, Detail: t.Claim, Class: t.Class})
	}
	return out
}

// holdBack is what the feed says and does when the backpressure bound keeps
// findings from beads: the line it logs, and the item it hands the attention
// sink, every time the bound holds something back (gt-4ty22).
func (l *Lander) holdBack(open, bound, held int) string {
	if l.FollowupAlert != nil {
		l.FollowupAlert(fmt.Sprintf("%d %s beads are open, at the %d-bead backpressure bound: %s of this landing got no bead, and the feed files nothing more until the open count falls back",
			open, FollowUpLabel, bound, findingsPhrase(held)))
	}
	return fmt.Sprintf("%d %s beads are open, at the %d-bead backpressure bound; held back %s for this landing",
		open, FollowUpLabel, bound, findingsPhrase(held))
}

// FollowupBackpressureOrDefault is the open om-followup count at which a feed
// stops filing: the rig's configured count, or DefaultFollowupBackpressure when
// it configures none.
func FollowupBackpressureOrDefault(configured int) int {
	if configured > 0 {
		return configured
	}
	return DefaultFollowupBackpressure
}

// followupBackpressure is the open follow-up count at which this lander's feed
// stops filing.
func (l *Lander) followupBackpressure() int {
	return FollowupBackpressureOrDefault(l.FollowupBackpressure)
}

// followupGroup is one bead's worth of a landing's findings. Key is the source
// file the bead's work belongs to (followupCutKey). Package is the package the
// bead was filed for, and is "" for a finding om named no path for or one in a
// file at the repository root.
type followupGroup struct {
	Key     string
	Package string
	// Pinned is true when the pod-engine doc pins the file the work of one of
	// the group's findings belongs to (markPinnedGroups, gt-nlw44e).
	Pinned   bool
	Findings []FollowupCandidate
}

// podEngineDocFile is the doc that pins source files to file:line. The feed
// reads it at the landing's base and asks podEnginePinned which of the files
// its groups' work belongs to the doc pins (gt-nlw44e).
const podEngineDocFile = "docs/design/pod-engine.md"

// readPodEngineDoc is the pod-engine doc's text at base. A doc absent at base
// is no pins and no error. Any other read failure returns an empty text with
// the error, so a partial read can never pin a file.
func readPodEngineDoc(repo Repo, base string) (string, error) {
	text, err := repo.ShowFileAtRev(base, podEngineDocFile)
	switch {
	case errors.Is(err, git.ErrNotAtRef):
		return "", nil
	case err != nil:
		return "", err
	}
	return text, nil
}

// markPinnedGroups sets Pinned on each group whose findings' work the doc
// pins. A finding's work belongs to the source file it is keyed to, so a test
// file counts as its source (followupCutKey). A group is one bead, so it pins
// when any one of its findings' files is pinned. An empty doc pins nothing.
func markPinnedGroups(groups []followupGroup, doc string) {
	for i := range groups {
		for _, c := range groups[i].Findings {
			if podEnginePinned(doc, followupCutKey(c.Path)) {
				groups[i].Pinned = true
				break
			}
		}
	}
}

// followupGroups splits a landing's findings into the beads they file: one bead
// per cut key (the source file a finding's work belongs to), in sorted key
// order. A file's findings are work one worker takes; a package spread across
// two files is two pieces of work, not one (gt-mew3vm, gt-zfwsgg).
func followupGroups(findings []FollowupCandidate) []followupGroup {
	byKey := map[string][]FollowupCandidate{}
	var order []string
	for _, c := range findings {
		key := followupCutKey(c.Path)
		if _, seen := byKey[key]; !seen {
			order = append(order, key)
		}
		byKey[key] = append(byKey[key], c)
	}
	sort.Strings(order)
	var out []followupGroup
	for _, key := range order {
		out = append(out, followupGroup{Key: key, Package: followupPackage(key), Findings: byKey[key]})
	}
	return out
}

// followupPackage is the package a finding belongs to: the directory its file
// sits in. A finding om named no path for has no package, and so does one in a
// file at the repository root — path.Dir spells that ".", which is not a
// package any worker takes (gt-4ty22).
func followupPackage(fpath string) string {
	fpath = strings.TrimSpace(fpath)
	if fpath == "" {
		return ""
	}
	if dir := path.Dir(path.Clean(fpath)); dir != "." {
		return dir
	}
	return ""
}

// followupFindings keeps the findings a follow-up bead is for: the minors. Any
// other severity is either info, which om already decided is not worth fixing,
// or a major or critical, which refuses the landing back to the author rather
// than reaching a recorded landing (gt-oi4je).
func followupFindings(findings []Finding) []Finding {
	var out []Finding
	for _, f := range findings {
		if omSeverity(f.Severity) == omSeverityMinor {
			out = append(out, f)
		}
	}
	return out
}

// followupCandidates renders each finding as the candidate the decision reads
// and the body lists, so both read the same text.
func followupCandidates(findings []Finding) []FollowupCandidate {
	out := make([]FollowupCandidate, 0, len(findings))
	for _, f := range findings {
		out = append(out, FollowupCandidate{
			ID: f.ID, Path: f.Path, Title: f.Title, Severity: f.Severity, Line: f.Line,
			Detail: findingLine(f), Claim: f.Detail, Class: f.Class,
		})
	}
	return out
}

// followupIDsForCommit is the follow-ups that name commit in their body: the
// beads an earlier attempt at this landing filed. A retry files no second bead
// for them and has nothing to say to them either, but only for them — an
// attempt that filed one package of three leaves the other two to the retry,
// so one filed bead never stands for the whole landing (gt-4ty22).
func followupIDsForCommit(existing []ExistingFollowup, commit string) map[string]bool {
	if commit == "" {
		return nil
	}
	var ids map[string]bool
	for _, e := range existing {
		if !strings.Contains(e.Description, commit) {
			continue
		}
		if ids == nil {
			ids = map[string]bool{}
		}
		ids[e.ID] = true
	}
	return ids
}

// openFollowups counts the follow-ups that are still open. Everything a bead
// can be that is not closed is work still waiting, which is what the
// backpressure bound measures.
func openFollowups(existing []ExistingFollowup) int {
	n := 0
	for _, e := range existing {
		if !followupClosed(e) {
			n++
		}
	}
	return n
}

// followupClosed reports whether a follow-up is closed, whatever bd spelled
// the status as.
func followupClosed(e ExistingFollowup) bool {
	return strings.EqualFold(strings.TrimSpace(e.Status), "closed")
}

// FollowupPlan is one follow-up bead a landing files and the findings it
// carries, so the held-back findings and the filed spec come from one group.
type FollowupPlan struct {
	Spec     FollowupSpec
	Findings []FollowupCandidate
}

// FollowupPlans is the follow-up beads for the fresh findings of a landing, one
// per group, in the order the feed visits them. A plan's Spec is bundleSpec for
// the group's package and the UTC day, the bead the feed creates when no open
// bundle takes the group, so the plan and the bead the feed files are one value
// (gt-4x669z), and the daemon test drives its findings through the same function
// to the bead the store holds (gt-4unmqk).
func FollowupPlans(w Work, res Result, day time.Time, fresh []FollowupCandidate) []FollowupPlan {
	groups := followupGroups(fresh)
	plans := make([]FollowupPlan, 0, len(groups))
	for _, g := range groups {
		plans = append(plans, FollowupPlan{Spec: bundleSpec(w, res, day, g), Findings: g.Findings})
	}
	return plans
}

// followupBody is the filed bead's description in the shape the spec
// dispatcher lints: the findings with their location and om's id, and the five
// sections a bead must carry to be dispatchable at all.
func followupBody(w Work, res Result, g followupGroup, acceptance string) string {
	var b strings.Builder
	in := ""
	if g.Package != "" {
		in = " in " + g.Package
	}
	fmt.Fprintf(&b, "## Goal\nFixed: the %s om raised on %s%s and did not block on, from the landing approved at %.2f (landed commit %s).\n",
		findingsPhrase(len(g.Findings)), w.BeadID, in, res.Verdict.Score, res.LandedCommit)
	b.WriteString("\n")
	for _, c := range g.Findings {
		fmt.Fprintf(&b, "- %s\n", c.Detail)
	}
	b.WriteString("\n")
	b.WriteString(followupCheckMainNote)
	b.WriteString("\n## Constraints\n")
	b.WriteString(followupEditsNote(g.Key))
	if g.Pinned {
		b.WriteString(followupPinnedNote)
	}
	b.WriteString(followupRevertNote)
	b.WriteString("\n## Out of scope\nAnything the findings do not name.\n")
	b.WriteString("\n## Gate\ngt done presubmit; the landing runs make gate\n")
	fmt.Fprintf(&b, "\n## Size\none worker, one landing\nChange: at most %d added lines in %d files.\n",
		DefaultFollowupMaxAddedLines, DefaultFollowupMaxFiles)
	b.WriteString("\n## Acceptance\n")
	b.WriteString(acceptance)
	b.WriteString("\n")
	return b.String()
}

// followupAcceptance is the box lines of a filed bead's Acceptance section, one
// per item and no trailing newline. The body's section and the bead's
// acceptance field are both this text, so the two cannot drift apart (gt-ejsl5v).
func followupAcceptance(findings []FollowupCandidate) string {
	items := acceptanceItems(findings)
	lines := make([]string, 0, len(items))
	for _, item := range items {
		lines = append(lines, "- [ ] "+item)
	}
	return strings.Join(lines, "\n")
}

// followupCheckMainNote closes every generated bead's Goal with the step a seat
// works by hand when a finding is already fixed on main: check it there first,
// and a fix main already carries is recorded in the commit body and ticked
// rather than reworked (gt-pdjkig).
const followupCheckMainNote = "Check each finding against origin/main before you start; one already fixed there needs no change, " +
	"so say so in the commit body and tick its box.\n"

// followupEditsNote is the Constraints sentence naming the files a group's fix
// edits: the group's key, and its test file for a Go key. A bead titled by one
// file is worked as that file and its test, not the package's other files
// (gt-pdjkig). The test file is named with "create ... if it does not exist"
// because a source file need not have one on the target branch, and the
// dispatcher refuses a bead whose Constraints name a file the branch lacks. An
// empty key names no file, so it keeps the sentence that sends the seat to the
// findings.
func followupEditsNote(key string) string {
	const rest = " Keep the rig's gate green. Do not widen the change.\n"
	switch {
	case key == "":
		return "Only the files the findings name." + rest
	case strings.HasSuffix(key, ".go"):
		return "Edit only " + key + ", and create " + strings.TrimSuffix(key, ".go") + "_test.go if it does not exist." + rest
	}
	return "Edit only " + key + "." + rest
}

// followupPinnedNote is the Constraints sentence a group whose file the
// pod-engine doc pins carries: the doc is a third file the fix edits, and its
// pinned line numbers are rewritten from the quoted text rather than by hand
// (gt-w1dc6n). An unpinned group carries no sentence.
const followupPinnedNote = "\n" + podEngineDocFile + " pins this file by line: edit it too, line numbers only, " +
	"by running go test ./internal/podengine -update-lines; it is the third file this bead may touch, " +
	"with the source file and its test file\n\n"

// followupRevertNote is the paragraph every generated bead carries in its
// Constraints. It names no override, because agents read it and bypass the
// revert check it describes (gt-j0puq).
const followupRevertNote = "If the fix removes or rewrites a line an earlier landing added, gt done's revert " +
	"check will refuse it. Do not work around the refusal: say so in a comment on this bead, naming each file " +
	"the fix deletes (or a directory of at least two path components, with a trailing slash), and ask the " +
	"operator for a deletes-by-spec waiver.\n"

// findingResolved opens an acceptance item that asks for one outcome, a fix: a
// finding whose file is not known to have changed since its landing, and the
// folded item that mixes the findings past specdispatch.MaxAcceptance. A
// finding's title may state a defect or ask for a change, so a box that restates
// it asks the worker to leave the defect in place: om read a correct fix as
// contradicting such a box and rejected it twice (gt-u4xrr). The box names the
// finding as resolved, which a diff that fixes it satisfies whatever the title's
// grammar (gt-twr9x).
const findingResolved = "Finding resolved: "

// findingResolvedOrFixed opens the box of a finding whose file changed since its
// landing (Touched): the change may already be the fix, so the box accepts the
// finding as already fixed on origin/main and gives the commits that changed the
// file (gt-vn8dhf). Nothing is closed on it: the worker still decides.
const findingResolvedOrFixed = "Finding resolved, or already fixed on origin/main (the file changed in %s): "

// acceptanceItems is the filed bead's acceptance list: one item per finding,
// with the ones past specdispatch.MaxAcceptance folded into the last item,
// which is the most one worker's landing can carry.
func acceptanceItems(findings []FollowupCandidate) []string {
	limit := specdispatch.MaxAcceptance
	if len(findings) <= limit {
		return findingItems(findings)
	}
	out := findingItems(findings[:limit-1])
	return append(out, fmt.Sprintf("%sthe remaining %d findings under Goal", findingResolved, len(findings)-limit+1))
}

// findingItems is one acceptance item per finding: "Finding resolved: <title>",
// and the location when om named one. A finding replayed after its file changed
// since the landing opens its item by accepting it as already fixed
// (gt-vn8dhf).
func findingItems(findings []FollowupCandidate) []string {
	out := make([]string, 0, len(findings))
	for _, c := range findings {
		item := findingResolved + NoteField(c.Title)
		if len(c.Touched) > 0 {
			item = fmt.Sprintf(findingResolvedOrFixed, strings.Join(c.Touched, ", ")) + NoteField(c.Title)
		}
		if loc := location(c.Path, c.Line); loc != "" {
			item += " (" + loc + ")"
		}
		out = append(out, item)
	}
	return out
}

// findingTouchedNote closes a bundle's Goal bullet with the short commits that
// touched the finding's file since its landing, and is empty for a finding whose
// file is not known to have changed (gt-vn8dhf). It sits beside the box wording
// so the two read as one sentence about the same commits.
func findingTouchedNote(c FollowupCandidate) string {
	if len(c.Touched) == 0 {
		return ""
	}
	return "; the file changed since the landing in " + strings.Join(c.Touched, ", ")
}

// findingLine renders one finding as the body lists it: the title, the location
// and om's own id, which is what a reader follows back to the verdict. A field
// om left empty is left out rather than shown blank.
func findingLine(f Finding) string {
	var parts []string
	if loc := location(f.Path, f.Line); loc != "" {
		parts = append(parts, "at "+loc)
	}
	if id := strings.TrimSpace(f.ID); id != "" {
		parts = append(parts, "om finding "+id)
	}
	if severity := strings.TrimSpace(f.Severity); severity != "" {
		parts = append(parts, severity)
	}
	line := NoteField(f.Title)
	if len(parts) > 0 {
		line += " (" + strings.Join(parts, ", ") + ")"
	}
	return line
}

// location is a finding's path and line as "path:line"; a line om left at zero
// is the path alone, and a finding with no path has no location.
func location(path string, line int) string {
	path = strings.TrimSpace(path)
	switch {
	case path == "":
		return ""
	case line > 0:
		return fmt.Sprintf("%s:%d", path, line)
	}
	return path
}

// followupFiledComment is the line the feed leaves on the work bead naming the
// beads this landing earned, so a reader of the landed work finds its minors
// without reading the follow-up beads themselves.
func followupFiledComment(ids, appended []string, res Result) string {
	var parts []string
	if len(ids) > 0 {
		what := "follow-up"
		if len(ids) > 1 {
			what = "follow-ups"
		}
		parts = append(parts, fmt.Sprintf("%s filed for this landing: %s", what, strings.Join(ids, ", ")))
	}
	if len(appended) > 0 {
		parts = append(parts, fmt.Sprintf("appended to the open follow-up for this landing: %s", strings.Join(appended, ", ")))
	}
	return fmt.Sprintf("%s (om approved at %.2f)", strings.Join(parts, "; "), res.Verdict.Score)
}

// followupComment is the line a repeat leaves on the bead that already filed
// the finding: it came back, on this landing, at this score.
func followupComment(w Work, res Result, c FollowupCandidate) string {
	severity := strings.TrimSpace(c.Severity)
	if severity == "" {
		severity = "finding"
	}
	return fmt.Sprintf("seen again on %s (om %s, %.2f, %s)", w.BeadID, severity, res.Verdict.Score, shortSHA(res.LandedCommit))
}

// findingsPhrase is "1 finding" or "3 findings", the count the body and the
// feed's log line both spell out.
func findingsPhrase(n int) string {
	if n == 1 {
		return "1 finding"
	}
	return fmt.Sprintf("%d findings", n)
}
