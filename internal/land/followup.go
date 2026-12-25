package land

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/specdispatch"
)

// The post-landing follow-up feed: after a landing om approved, the worker files
// shaped beads for the behavior minors om raised and did not block on,
// de-duplicated against the beads earlier landings filed (gt-s01pn). A minor of
// any other class stays in the reviews log, with no bead and no note
// (gt-wjtfzj). A finding that really must be fixed refuses the landing instead;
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
	// CloseFollowup closes follow-up id with reason.
	CloseFollowup(id, reason string) error
}

// ErrBundleFull is what appending to an open bundle reports, wrapped, when the
// bundle has no room for the addition (no Goal bullet, no box to place it by, or
// the boxes of a landing already there): the feed files a new bundle on it and
// reports any other error as the failure it is.
var ErrBundleFull = errors.New("follow-up bundle has no room for the addition")

// fileFollowups files the follow-up beads this landing earns, or comments on
// the bead an earlier landing already filed for one of its findings (gt-s01pn);
// a finding the backpressure bound holds back is logged and dropped (gt-ls7r1o).
//
// It runs once the landing is recorded and every failure is logged and dropped:
// the record is written, and nothing here may change the result or hold the
// landing past followUpTimeout.
func (l *Lander) fileFollowups(repo Repo, base string, w Work, res Result) {
	if l.Followups == nil {
		return // the feed is off for this rig
	}
	// Only om's own approval. skipped, error: and overseer: are not verdicts om
	// reached, and a landing it rejected was rejected rather than recorded.
	if res.Verdict.Verdict != VerdictApprove {
		return
	}
	// There is no score floor: a rework round can approve below the bar, and its
	// behavior minors are still worth the bead (gt-wjtfzj). There is no ceiling
	// either: a landing that risks a great deal and still passes leaves as many
	// minors as one that barely passes, and the review stays strictest when every
	// finding of a passing landing is written down (gt-4ty22).
	findings := followupCandidates(followupFindings(res.Verdict.Findings))
	if len(findings) == 0 {
		return
	}
	// The switch is read once per landing with findings to file (gt-hqjr8a).
	if l.FollowupSwitch != nil {
		on, err := l.FollowupSwitch()
		if err != nil {
			l.logf("%s: could not read landing.followups (%v); acting on the value it returned", w.BeadID, err)
		}
		if !on {
			l.logf("%s: landing.followups is off; filing and commenting nothing for this landing", w.BeadID)
			return
		}
	}
	// The pod-engine doc is read once for the whole feed run, at base, and every
	// group the run files is checked against that one read (gt-nlw44e). A doc that
	// cannot be read pins nothing, and the line says so once.
	pinDoc, err := readPodEngineDoc(repo, base)
	if err != nil {
		l.logf("%s: could not read %s at %s to see which files it pins (%v); no follow-up group is marked pinned", w.BeadID, podEngineDocFile, base, err)
	}
	// The feed runs on its own goroutine so its limit can abandon it. The context
	// carries the limit in: past it the feed writes no bead (gt-nrsxhf). Its lines
	// are handed back and read only before the limit, so a feed that outlives it
	// cannot interleave with the next landing's log (gt-s01pn).
	ctx, cancel := context.WithTimeout(context.Background(), followUpTimeout)
	defer cancel()
	done := make(chan []string, 1)
	go func() { done <- l.followupFeed(ctx, w, res, findings, pinDoc) }()
	select {
	case lines := <-done:
		if ctx.Err() == nil {
			for _, line := range lines {
				l.logf("%s: %s", w.BeadID, line)
			}
			return
		}
	case <-ctx.Done():
	}
	l.logf("%s: the follow-up feed did not finish in %s; the landing is unaffected; landing %s has %d finding(s), and any without a follow-up bead remain in the verdict record", w.BeadID, followUpTimeout, shortSHA(res.LandedCommit), len(findings))
}

// followupFeed is the feed's I/O for one landing: the de-duplication read, the
// comments a repeat earns, and the beads the new findings earn. It returns the
// lines it wants logged and never returns an error — every failure is a line
// the caller logs and the landing does not see.
func (l *Lander) followupFeed(ctx context.Context, w Work, res Result, findings []FollowupCandidate, pinDoc string) (lines []string) {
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
	existing, err := l.Followups.ListFollowups(FollowUpLabel)
	if err != nil {
		// Filing with no view of what exists would file a paraphrase of an
		// existing bead for every finding of every landing, so a failed read
		// files nothing.
		return append(lines, fmt.Sprintf("could not list the %s beads (%v); filing nothing for this landing", FollowUpLabel, err))
	}
	lines = append(lines, l.closeStaleUnvetted(existing)...)
	// The beads an earlier attempt at this landing filed. They are this
	// landing's own work, so a retry says nothing to them — the "seen again"
	// comment is for a finding another landing raised (gt-4ty22).
	own := followupIDsForCommit(existing, res.LandedCommit)
	// The backpressure bound is not checked here. A finding that repeats an
	// existing bead earns its "seen again" comment however many beads are open,
	// so only the fresh findings meet the bound, in fileFollowupBeads, which
	// logs and drops what it cannot file (gt-qaelo).
	var fresh []FollowupCandidate
	for _, c := range findings {
		switch d := Decide(c, existing, 0); d.Action {
		case DedupeComment:
			// The finding is already filed: the repeat goes on that bead's
			// history, and nothing new is filed for it.
			// Past the limit no comment is written; the finding has its bead (gt-nrsxhf).
			if own[d.Target] || ctx.Err() != nil {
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
	_, filed := l.fileFollowupBeads(ctx, w, res, fresh, existing, pinDoc)
	return append(lines, filed...)
}

// closeStaleUnvetted closes open, unassigned LabelUnvetted follow-ups older than
// 72 hours and marks them closed in existing; a failed close or zero stamp stays open and logs one line (gt-3wjmmr).
func (l *Lander) closeStaleUnvetted(existing []ExistingFollowup) (lines []string) {
	cutoff := l.now().Add(-72 * time.Hour)
	for i := range existing {
		e := &existing[i]
		if e.Status != "open" || strings.TrimSpace(e.Assignee) != "" || !slices.Contains(e.Labels, constants.LabelUnvetted) {
			continue
		}
		if e.CreatedAt.IsZero() {
			lines = append(lines, fmt.Sprintf("follow-up %s wears %s with no created stamp; left open", e.ID, constants.LabelUnvetted))
		} else if e.CreatedAt.Before(cutoff) {
			if err := l.Followups.CloseFollowup(e.ID, "no-changes: not vetted within 3 days; the finding stays in om's record"); err != nil {
				lines = append(lines, fmt.Sprintf("could not close the unvetted follow-up %s (%v); it stays open", e.ID, err))
			} else {
				e.Status = "closed"
			}
		}
	}
	return lines
}

// fileFollowupBeads files the beads the fresh findings of one landing earn —
// one for the landing, or one per package — and leaves one comment on the work
// bead naming them. existing is the de-duplication read, so the backpressure
// bound is applied to every bead the landing files rather than once to the
// landing: a landing that splits into three beads stops at the bound instead of
// carrying the open count past it (gt-4ty22). The week's budget is applied the same
// way: a plan that would carry the feed past its share of the week's landings
// is held back with the findings below it (gt-y5wvum). It returns the beads it
// filed and the lines it wants logged, which name how many findings the bound
// held back. Past ctx's limit it writes nothing more and names no unfiled finding.
func (l *Lander) fileFollowupBeads(ctx context.Context, w Work, res Result, fresh []FollowupCandidate, existing []ExistingFollowup, pinDoc string) (filed []ExistingFollowup, lines []string) {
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
	var held []FollowupCandidate
	// stop is the line that says why the feed stopped creating beads, once it has:
	// an append never counts against the bound or the budget, so the plans below
	// the stop that have an open bundle still append (gt-n9v7r7).
	var stop func(held int) string
	// The source bead's Constraints and Gate are read once, by the first bead filed (gt-m0pfuq).
	var srcConstraints, srcGate string
	sourced := false
	groups := followupGroups(fresh)
	markPinnedGroups(groups, pinDoc)
	for i, p := range plans {
		g := groups[i]
		// Past the limit the plan files nothing; fileFollowups logs the run (gt-nrsxhf).
		if ctx.Err() != nil {
			continue
		}
		// A bundle that refuses an append (ErrBundleFull: no room, or a body
		// InsertFollowupLines cannot place the addition in) is dropped from the
		// candidates and the lookup asked again, so a refusing older bundle never
		// shadows a newer one; a new bundle is filed when none is left, and for
		// the rest of a group that overflowed the one it appended to
		// (gt-hx4s0j, gt-ntkwh0).
		done, remaining := false, p.Findings
	lookup:
		for candidates := heldBundles(existing); ; {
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
			// Past the limit the append is not made (gt-nrsxhf).
			if ctx.Err() != nil {
				done = true
				break lookup
			}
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
				// The group is dropped after the failure is logged; no queue keeps it.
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
		// that cannot be filed drops its findings and every later one's, and
		// the appended part is never dropped again.
		for from := 0; from < len(remaining); from += followupFindingsPerBead {
			chunk := remaining[from:min(from+followupFindingsPerBead, len(remaining))]
			if stop == nil && open+len(ids) >= bound {
				at := open + len(ids)
				stop = func(held int) string { return l.holdBack(at, bound, held) }
			}
			if stop == nil && !BudgetAllows(filedThisWeek+len(ids), landedThisWeek, budget) {
				at := filedThisWeek + len(ids)
				stop = func(held int) string {
					return fmt.Sprintf("%d %s beads for %d landings in the last 7 days, at the %d-percent weekly budget; dropped %s for this landing",
						at, FollowUpLabel, landedThisWeek, budget, findingsPhrase(held))
				}
			}
			if stop != nil {
				held = append(held, remaining[from:]...)
				break
			}
			if ctx.Err() != nil {
				break
			}
			if !sourced && l.SourceSections != nil {
				sourced = true
				var err error
				if srcConstraints, srcGate, err = l.SourceSections(w.BeadID); err != nil {
					srcConstraints, srcGate = "", ""
					lines = append(lines, fmt.Sprintf("could not read the Constraints and Gate of %s (%v); filing its follow-up with today's body", w.BeadID, err))
				}
			}
			spec := heldFollowupSpec(bundleSpecFrom(w, res, day, followupGroup{Key: g.Key, Package: g.Package, Pinned: g.Pinned, Findings: chunk}, srcConstraints, srcGate))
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
		return filed, lines
	}
	// The work bead is where a reader of the landing finds what its minors
	// became, so the beads filed or appended to are named there and nowhere else
	// (gt-4ty22).
	if err := l.Beads.AddComment(w.BeadID, followupFiledComment(ids, appended, res)); err != nil {
		lines = append(lines, fmt.Sprintf("could not comment the filed follow-up onto %s (%v)", w.BeadID, err))
	}
	return filed, lines
}

// heldBundles filters the follow-ups the feed considers to those that still
// wear LabelUnvetted: a bundle whose label was removed has been vetted and is
// left alone, so FindOpenBundle picks the next held bundle, or the feed files
// a new bead (gt-m6ocj9).
func heldBundles(existing []ExistingFollowup) []ExistingFollowup {
	held := make([]ExistingFollowup, 0, len(existing))
	for _, e := range existing {
		if slices.Contains(e.Labels, constants.LabelUnvetted) {
			held = append(held, e)
		}
	}
	return held
}

// holdBack is what the feed says and does when the backpressure bound keeps
// findings from beads: the line it logs, and the item it hands the attention
// sink, every time the bound holds something back (gt-4ty22).
func (l *Lander) holdBack(open, bound, held int) string {
	if l.FollowupAlert != nil {
		l.FollowupAlert(fmt.Sprintf("%d %s beads are open, at the %d-bead backpressure bound: %s of this landing got no bead, and the feed files nothing more until the open count falls back",
			open, FollowUpLabel, bound, findingsPhrase(held)))
	}
	return fmt.Sprintf("%d %s beads are open, at the %d-bead backpressure bound; dropped %s for this landing",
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

// followupFindings keeps the findings a follow-up bead is for: the behavior
// minors. Any other severity is either info, which om already decided is not
// worth fixing, or a major or critical, which refuses the landing back to the
// author rather than reaching a recorded landing (gt-oi4je). A minor of any
// other class, class-less ones included, is not filed (gt-wjtfzj).
func followupFindings(findings []Finding) []Finding {
	var out []Finding
	for _, f := range findings {
		if omSeverity(f.Severity) == omSeverityMinor && f.Class == FindingClassBehaviour {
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
// the group's package and the UTC day, held with LabelUnvetted like the bead the
// feed files (gt-m6ocj9), the bead the feed creates when no open bundle takes the
// group, so the plan and the bead the feed files are one value (gt-4x669z), and
// the daemon test drives its findings through the same function to the bead the
// store holds (gt-4unmqk); its Spec has no source sections (gt-m0pfuq).
func FollowupPlans(w Work, res Result, day time.Time, fresh []FollowupCandidate) []FollowupPlan {
	groups := followupGroups(fresh)
	plans := make([]FollowupPlan, 0, len(groups))
	for _, g := range groups {
		plans = append(plans, FollowupPlan{Spec: heldFollowupSpec(bundleSpec(w, res, day, g)), Findings: g.Findings})
	}
	return plans
}

// heldFollowupSpec is spec carrying LabelUnvetted beside its labels, so a bead
// the feed files is held until someone vets it (gt-m6ocj9).
func heldFollowupSpec(spec FollowupSpec) FollowupSpec {
	spec.Labels = append(slices.Clone(spec.Labels), constants.LabelUnvetted)
	return spec
}

// followupPresubmitLine is the Gate line every filed body ends with; a source Gate ending in it keeps it once (gt-3w77xl).
const followupPresubmitLine = "gt done presubmit; the landing runs make gate"

// endsWithPresubmitLine reports whether text's last non-blank line, trimmed, is followupPresubmitLine.
func endsWithPresubmitLine(text string) bool {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(lines[len(lines)-1]) == followupPresubmitLine
}

// followupBody is the filed bead's description in the shape the spec
// dispatcher lints: the findings with their location and om's id, and the five
// sections a bead must carry to be dispatchable at all; constraints and gate are
// the source bead's text, and "" leaves a part as it is (gt-m0pfuq).
func followupBody(w Work, res Result, g followupGroup, acceptance, constraints, gate string) string {
	var b strings.Builder
	in := ""
	if g.Package != "" {
		in = " in " + g.Package
	}
	fmt.Fprintf(&b, "## Goal\nFixed: the %s om raised on %s%s and did not block on, from the landing approved at %.2f (landed commit %s).\n",
		findingsPhrase(len(g.Findings)), w.BeadID, in, res.Verdict.Score, res.LandedCommit)
	b.WriteString("\n")
	hasClaim := false
	for _, c := range g.Findings {
		fmt.Fprintf(&b, "- %s\n", c.Detail)
		if line := followupClaimLine(c.Claim); line != "" {
			b.WriteString(line + "\n")
			hasClaim = true
		}
	}
	b.WriteString("\n")
	b.WriteString(followupCheckMainNote)
	b.WriteString(followupNoChangeNote)
	if hasClaim {
		b.WriteString("\n" + followupClaimWarning + "\n")
	}
	b.WriteString("\n## Constraints\n")
	source := followupSourceText(constraints, w.BeadID, followupSourceLimit)
	b.WriteString(followupEditsNote(g.Key))
	for _, p := range followupSourceTestFiles(g.Key, source) {
		fmt.Fprintf(&b, "You may also edit %s, which the constraints of %s name; create %s if it does not exist.\n", p, w.BeadID, p)
	}
	if g.Pinned {
		b.WriteString(followupPinnedNote)
	}
	b.WriteString(followupRevertNote)
	if constraints != "" {
		fmt.Fprintf(&b, "\n### Constraints of %s, for reference\nThey bind where a fix touches what they cover. Work they ask for has already landed.\n%s", w.BeadID, source)
	}
	b.WriteString("\n## Out of scope\nAnything the findings do not name.\n")
	sourceGate := followupSourceText(gate, w.BeadID, 0)
	b.WriteString("\n## Gate\n" + sourceGate)
	if !endsWithPresubmitLine(sourceGate) {
		b.WriteString(followupPresubmitLine + "\n")
	}
	fmt.Fprintf(&b, "\n## Size\none worker, one landing\nChange: at most %d added lines in %d files.\n",
		DefaultFollowupMaxAddedLines, DefaultFollowupMaxFiles)
	b.WriteString("\n## Acceptance\n")
	b.WriteString(acceptance)
	b.WriteString("\n")
	return b.String()
}

// followupSourceLimit caps the bytes of a source Constraints text a filed body
// carries; the cut mark names the source bead (gt-m0pfuq).
const followupSourceLimit = 3000

// followupSourceText is a source bead's text as a filed body carries it: cut past
// limit bytes (0 means none), each line that starts "## " indented two spaces, and
// ended by a newline (gt-m0pfuq).
func followupSourceText(text, id string, limit int) string {
	if limit > 0 && len(text) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = fmt.Sprintf("%s [cut: %d bytes not shown; read %s]", text[:cut], len(text)-cut, id)
	}
	text = strings.TrimPrefix(strings.ReplaceAll("\n"+text, "\n## ", "\n  ## "), "\n")
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text
}

// followupClaimLimit caps the bytes of om's account shown under a Goal bullet;
// longer text is cut on a rune boundary and the rest stays in the verdict record.
const followupClaimLimit = 1200

// followupClaimWarning warns a seat that om's notes are unverified, added once
// to a Goal carrying any om: line.
const followupClaimWarning = "The om: lines are the reviewer's notes. They may hold a guess nobody ran or a wrong example: " +
	"check each against origin/main before you change anything. A behavior a note calls intended stays."

// followupClaimLine flattens om's account onto one indented line under its Goal
// bullet, so it can add no section or box; an empty account has no line.
func followupClaimLine(claim string) string {
	text := NoteField(claim)
	if text == "" {
		return ""
	}
	if len(text) <= followupClaimLimit {
		return "  om: " + text
	}
	cut := followupClaimLimit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return fmt.Sprintf("  om: %s [cut: %d bytes not shown; the verdict record has the rest]", text[:cut], len(text)-cut)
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

// followupNoChangeNote ends a seat with nothing to change without a commit: the
// seat escalates NO CHANGE NEEDED and ends DEFERRED, and the town closes the bead
// with its reason. The id is not known when the body is built, so the note names
// the bead as "this bead".
const followupNoChangeNote = "If no finding needs a change, change nothing and make no commit: run gt escalate \"NO CHANGE NEEDED this bead: <why, per finding>\", " +
	"then gt done --status DEFERRED. The town closes the bead with your reason.\n"

// followupEditsNote is the Constraints sentence naming the files a group's fix
// edits: the group's key, and its test file for a Go key. A bead titled by one
// file is worked as that file and its test, not the package's other files
// (gt-pdjkig). The test file is named with "create ... if it does not exist"
// because a source file need not have one on the target branch, and the
// dispatcher refuses a bead whose Constraints name a file the branch lacks; the
// sentence then adds that the seat may add to it when it already exists. An
// empty key names no file, so it keeps the sentence that sends the seat to the
// findings.
func followupEditsNote(key string) string {
	const rest = " Keep the rig's gate green. Do not widen the change.\n"
	switch {
	case key == "":
		return "Only the files the findings name." + rest
	case strings.HasSuffix(key, ".go"):
		return "Edit only " + key + ", and create " + strings.TrimSuffix(key, ".go") + "_test.go if it does not exist; add to it if it does." + rest
	}
	return "Edit only " + key + "." + rest
}

var followupTestPathRe = regexp.MustCompile(`^(?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.-]+_test\.go$`)

// followupSourceTestFiles is the test files in a Go cut key's directory the
// source Constraints reference text names, first-seen and once each, minus the
// key's own test file (gt-e2z5za); quotes, brackets and a full stop are dropped.
func followupSourceTestFiles(key, ref string) []string {
	if !strings.HasSuffix(key, ".go") {
		return nil
	}
	dir, own := path.Dir(key), strings.TrimSuffix(key, ".go")+"_test.go"
	var out []string
	seen := map[string]bool{}
	const trim = " \t`'\"()[]<>{}:,"
	for _, tok := range strings.FieldsFunc(ref, func(r rune) bool { return strings.ContainsRune(" \t\r\n,;", r) }) {
		p := strings.TrimPrefix(strings.TrimRight(strings.TrimLeft(tok, trim), trim+"."), "./")
		if followupTestPathRe.MatchString(p) && path.Clean(p) == p && p != own && !seen[p] && path.Dir(p) == dir {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// followupPinnedNote is the Constraints sentence a group whose file the
// pod-engine doc lists carries: the doc is a third file the fix edits, and its
// rows match by function and line text rather than line number (gt-w1dc6n). An
// unpinned group carries no sentence.
const followupPinnedNote = "\n" + podEngineDocFile + " lists this file's call lines: edit it too when a call's function or line text changes, " +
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
// and the location when om named one.
func findingItems(findings []FollowupCandidate) []string {
	out := make([]string, 0, len(findings))
	for _, c := range findings {
		item := findingResolved + NoteField(c.Title)
		if loc := location(c.Path, c.Line); loc != "" {
			item += " (" + loc + ")"
		}
		out = append(out, item)
	}
	return out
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
