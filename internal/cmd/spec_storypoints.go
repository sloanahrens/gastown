package cmd

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/specdispatch"
	"github.com/steveyegge/gastown/internal/storypoints"
	"github.com/steveyegge/gastown/internal/storypoints/estimate"
)

// The story-point step (gt-5d9k2f.14, gt-5d9k2f.18) runs the estimate on each
// bead the dispatcher is about to sling, just before the sling. The shadow
// setting only observes, and a failed or timed-out estimate is one logged line.
// The split route reads the same estimate: a bead at or over its trigger is
// labeled for splitting instead of slung, and a bead the route cannot judge is
// slung because the route cannot judge it, never because it looks small.

// specStoryPointTimeout bounds one estimate as the tick sees it.
const specStoryPointTimeout = 20 * time.Second

// specStoryPointGrace is the wait past the estimate's deadline before a timeout.
const specStoryPointGrace = 2 * time.Second

// specStoryPointSplitNotePrefix begins the comment the split route writes on a
// bead it holds. The annotate seam keys the comment by its prefix, so a later
// tick cannot write a second copy.
const specStoryPointSplitNotePrefix = "SPLIT ROUTE v1"

// specSplitStaleNotePrefix begins the one-line note the stale-drop writes on a
// bead whose split label it takes off. It deliberately does not begin with
// specStoryPointSplitNotePrefix: the annotate seam matches by prefix, and the
// drop's note must not stand in for a later hold note on the same bead.
const specSplitStaleNotePrefix = "SPLIT LABEL STALE v1"

// specSplitHysteresis is the band a bead already labeled under the split trigger
// must clear before the route holds it: an estimate of unchanged text moves
// between runs, so a bead near the trigger would otherwise flip between
// dispatchable and held (gt-7dbjk5).
const specSplitHysteresis = 0.5

// specSplitAutoLabel marks a split label the route itself added. The route adds
// it first and only together with the split label, so a split label with no
// marker was put there by a person, another tool, or the route before this
// marker existed. The marker is what tells the route's split label apart from
// a person's.
const specSplitAutoLabel = "sp-split-auto"

// specSPSlungPrefix begins the label the tick writes on a bead it slings at or
// over the split trigger without holding it. The label's reason says why the
// route left the bead to a seat instead, so the landing record can read that
// reason rather than infer it from what the route happened to be doing
// (gt-l04nj0). The label is written once and never removed.
const specSPSlungPrefix = "sp-slung:"

// The reasons the sp-slung label records, one for each way the split route
// leaves a bead at or over its trigger to a seat.
const (
	// specSPSlungShape marks a bead whose estimate came from the shape-only
	// rung, the weakest one, which the route never acts on.
	specSPSlungShape = "shape"
	// specSPSlungUnjudged marks a bead whose estimate named no value the route
	// can read, so the route could not judge it.
	specSPSlungUnjudged = "unjudged"
	// specSPSlungOff marks a bead slung while the split route's trigger was 0.
	specSPSlungOff = "off"
	// specSPSlungSizeOk marks a size-ok rework bead at or over the trigger: its
	// work is already built on its kept branch, so the route slings it instead
	// of holding it for a split (gt-egtgf5).
	specSPSlungSizeOk = "size-ok"
)

// errNoStoryPointEstimator reports a tick that has the setting on and no
// estimate wired.
var errNoStoryPointEstimator = errors.New("no estimator is wired")

// specStoryPointAnswer is one estimate run as the tick saw it.
type specStoryPointAnswer struct {
	outcome  specEstimateOutcome
	err      error
	timedOut bool
}

// specStoryPointStepResult is the step's effect on one bead: the lines the tick
// logs, and the skip line when the split route keeps the bead off a seat.
type specStoryPointStepResult struct {
	Notices []string
	Errors  []string
	Hold    string
}

// specStoryPointRun answers one bead's estimate under the tick's timeout. The
// estimate runs on its own goroutine, so a timeout returns to the tick without
// waiting for it. The deferred cancel stops the estimate when this returns, so
// the timeout branch leaves it to that; a context error from the canceled
// estimate is returned unwritten (gt-floskq).
func specStoryPointRun(env specDispatchEnv, beadID string) specStoryPointAnswer {
	if env.StoryPointEstimate == nil {
		return specStoryPointAnswer{err: errNoStoryPointEstimator}
	}
	ctx, cancel := context.WithTimeout(context.Background(), specStoryPointTimeout)
	defer cancel()
	done := make(chan specStoryPointAnswer, 1)
	go func() {
		outcome, err := env.StoryPointEstimate(ctx, beadID)
		done <- specStoryPointAnswer{outcome: outcome, err: err}
	}()
	after := env.After
	if after == nil {
		after = time.After
	}
	select {
	case answer := <-done:
		if errors.Is(answer.err, estimate.ErrEmbedderBusy) {
			answer.err = fmt.Errorf("embedder busy: Ollama did not answer in %s: %w", specStoryPointTimeout, answer.err)
		} else if errors.Is(answer.err, context.DeadlineExceeded) {
			return specStoryPointAnswer{timedOut: true}
		}
		return answer
	case <-after(specStoryPointTimeout + specStoryPointGrace):
		return specStoryPointAnswer{timedOut: true}
	}
}

// specStoryPointStep runs the estimate for one bead and applies the settings
// that read it. It writes nothing when both settings are off.
func specStoryPointStep(env specDispatchEnv, beadID string, latest specdispatch.Spec) specStoryPointStepResult {
	var res specStoryPointStepResult
	// The earlier estimate is read from the labels the board gave, before this
	// run writes a new sp-minutes label over it.
	var earlier specEstimateOutcome
	specEstimateFromLabels(&earlier, latest.Labels)
	splitOver := env.StoryPointSplitOver
	if splitOver > 0 && latest.HasLabel(specdispatch.SplitLabel) {
		// The ready board reads a split bead apart from the candidates, so this
		// only catches a label that landed after the board read. A label the
		// bead's own estimate has outlived no longer holds it: the drop leaves
		// its note and takes the label off, and this tick slings the bead
		// (gt-71y4v3). A label that is not stale, and one whose drop failed,
		// keeps the bead held as before.
		dropped, line, err := specSplitStaleDropper(splitOver, env.DryRun, env.Annotate, env.RemoveLabel)(
			&beads.Issue{ID: beadID, Labels: latest.Labels})
		if line != "" {
			res.Notices = append(res.Notices, line)
		}
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", beadID, err))
		}
		if !dropped {
			res.Hold = specSplitHeldLine(beadID, latest.Labels, splitOver)
		}
		return res
	}
	answer := specStoryPointRun(env, beadID)
	// The estimate appends its log line whatever the settings read next, so a
	// failed append is reported even when the shadow setting is off.
	if line := specEstimateLogLine(beadID, answer.outcome); line != "" {
		res.Notices = append(res.Notices, line)
	}
	if env.StoryPointShadow {
		if line := specStoryPointShadowLine(beadID, answer); line != "" {
			res.Notices = append(res.Notices, line)
		}
	}
	if splitOver <= 0 {
		// The route is off, so it judged no bead: a bead whose estimate is at
		// or over the trigger records the off route as the reason it was slung
		// (gt-l04nj0).
		if line := specSPSlung(env, beadID, latest, earlier.Minutes, answer.outcome.Minutes, specSPSlungOff); line != "" {
			res.Errors = append(res.Errors, line)
		}
		return res
	}
	minutes, rung, reason := specSplitVerdict(answer)
	if reason != "" {
		res.Notices = append(res.Notices, fmt.Sprintf("%s: %s%s; slung because the route cannot judge it",
			beadID, specdispatch.SkipSplitOver, reason))
		// The route can read no verdict from the fresh estimate, so the bead's
		// own labels carry its estimate for the record (gt-l04nj0).
		if line := specSPSlung(env, beadID, latest, earlier.Minutes, answer.outcome.Minutes, specSPSlungUnjudged); line != "" {
			res.Errors = append(res.Errors, line)
		}
		return res
	}
	// A bead already under the trigger is held only past the band, so noise near
	// the trigger does not flip it; one at or over the trigger is judged as before.
	hold := splitOver
	if earlier.Minutes > 0 && earlier.Minutes < splitOver {
		hold += specSplitHysteresis
	}
	if specSplitRungWeak(rung) || minutes < hold {
		// A shape-only estimate is the weakest rung and is never acted on; an
		// estimate under the trigger is a bead the seat can take. A shape-only
		// bead at or over the trigger records the rung as the reason it was
		// slung (gt-l04nj0).
		if specSplitRungWeak(rung) {
			if line := specSPSlung(env, beadID, latest, earlier.Minutes, minutes, specSPSlungShape); line != "" {
				res.Errors = append(res.Errors, line)
			}
		}
		return res
	}
	// A size-ok rework is not held. Its size was waived on the operator's ruling
	// (12-04) because the work is already built on its kept branch, so the route
	// slings it, records size-ok as the reason, and writes no split label or note
	// (gt-egtgf5).
	if latest.HasLabel(land.LabelRework) && latest.HasLabel(specdispatch.SizeOkLabel) {
		if line := specSPSlung(env, beadID, latest, earlier.Minutes, minutes, specSPSlungSizeOk); line != "" {
			res.Errors = append(res.Errors, line)
		}
		return res
	}
	points := answer.outcome.Points
	if !storypoints.Valid(points) {
		// An unchanged estimate whose bead did not keep an sp: label still has
		// its minutes, so the note names the point those minutes make.
		if p, err := storypoints.FromMinutes(minutes); err == nil {
			points = p
		}
	}
	// The note goes first: the label is what the guard above reads on the next
	// tick, so a label that landed before a failed note would hold the bead
	// without its note. Annotate keys the note by its prefix, so a retry after a
	// label that did not land writes no second copy.
	if err := env.Annotate(beadID, specStoryPointSplitNotePrefix, specSplitNote(answer.outcome, points, minutes, splitOver)); err != nil {
		// A note that did not land leaves the bead unlabeled: it is held here,
		// and the next tick judges it again and writes the note.
		res.Errors = append(res.Errors, fmt.Sprintf("%s: split note: %v", beadID, err))
	} else if line := specSplitLabels(env, beadID, latest); line != "" {
		// A label that did not land does not change the estimate: the bead is
		// held here, and the next tick retries the write that failed.
		res.Errors = append(res.Errors, line)
	}
	res.Hold = fmt.Sprintf("%s: %sestimated %s min (sp:%d, rung %s), at or over the %s-minute trigger; held for splitting",
		beadID, specdispatch.SkipSplitOver, specMinutesText(minutes), points, rung, specTriggerText(splitOver))
	return res
}

// specSplitLabels writes the split label the route holds a bead with, marker
// first, and returns the error line when a write did not land. The split label
// is never written without its marker, so a failed marker leaves the bead
// without either label. A marker the bead already wears, from an earlier tick
// whose split write failed, is not written again.
func specSplitLabels(env specDispatchEnv, beadID string, latest specdispatch.Spec) string {
	if !latest.HasLabel(specSplitAutoLabel) {
		if err := env.AddLabel(beadID, specSplitAutoLabel); err != nil {
			return fmt.Sprintf("%s: %s label: %v", beadID, specSplitAutoLabel, err)
		}
	}
	if err := env.AddLabel(beadID, specdispatch.SplitLabel); err != nil {
		return fmt.Sprintf("%s: split label: %v", beadID, err)
	}
	return ""
}

// specSPSlung writes the sp-slung:<reason> label on a bead the tick slings
// without holding it, when the estimate the bead's labels record or the one
// this tick made is at or over the split trigger, and returns the error line
// when that write failed. The label records why the route left a bead at or
// over its trigger to a seat. A bead under the trigger gets none, and neither
// does a bead the hysteresis band keeps under the trigger it is judged against.
// A bead that already wears an sp-slung label is left alone, so a second tick
// adds no second reason.
func specSPSlung(env specDispatchEnv, beadID string, latest specdispatch.Spec, stored, fresh float64, reason string) string {
	if !specSPSlungAtOrOver(stored, fresh, env.StoryPointSplitOver) {
		return ""
	}
	for _, label := range latest.Labels {
		if strings.HasPrefix(label, specSPSlungPrefix) {
			return ""
		}
	}
	label := specSPSlungPrefix + reason
	// A seam that is not wired cannot write the reason, and the tick must not
	// read the missing label as a bead that was never at or over the trigger.
	if env.AddLabel == nil {
		return fmt.Sprintf("%s: %s label: no label writer is wired", beadID, label)
	}
	if err := env.AddLabel(beadID, label); err != nil {
		return fmt.Sprintf("%s: %s label: %v", beadID, label, err)
	}
	return ""
}

// specSPSlungAtOrOver reports whether the estimate the bead's labels record, or
// the one this tick made, is at or over the trigger. A value of 0 is an
// estimate absent or one the route could not read, not a reading of 0 minutes
// that clears a zero trigger.
func specSPSlungAtOrOver(stored, fresh, trigger float64) bool {
	return (stored > 0 && stored >= trigger) || (fresh > 0 && fresh >= trigger)
}

// specStoryPointShadowLine is the one line the shadow setting logs for a
// failed or unusable estimate, or "" when the estimate wrote its labels and
// note.
func specStoryPointShadowLine(beadID string, answer specStoryPointAnswer) string {
	if answer.timedOut {
		return fmt.Sprintf("%s: story points shadow: no estimate within %s", beadID, specStoryPointTimeout)
	}
	if err := specShadowErr(answer.outcome, answer.err); err != nil {
		return fmt.Sprintf("%s: story points shadow: %s", beadID, firstErrLine(err))
	}
	return ""
}

// specSplitVerdict reads the estimate the split route acts on. A bead whose
// estimate could not be made, or whose labels hold no usable value, returns a
// reason: the route cannot judge it, and the caller says so as it slings.
func specSplitVerdict(answer specStoryPointAnswer) (minutes float64, rung, reason string) {
	switch {
	case answer.timedOut:
		return 0, "", fmt.Sprintf("no estimate within %s", specStoryPointTimeout)
	case answer.err != nil:
		return 0, "", firstErrLine(answer.err)
	case answer.outcome.Action == "none":
		if why := strings.TrimSpace(answer.outcome.Reason); why != "" {
			return 0, "", why
		}
		return 0, "", "the estimate records no reason"
	case answer.outcome.Rung == "" || answer.outcome.Rung == "none":
		return 0, "", "the estimate records no rung"
	case !specSplitRungWeak(answer.outcome.Rung) && !specSplitRungActs(answer.outcome.Rung):
		return 0, "", fmt.Sprintf("the estimate's rung %q is not one the route reads", answer.outcome.Rung)
	case math.IsNaN(answer.outcome.Minutes) || math.IsInf(answer.outcome.Minutes, 0) || answer.outcome.Minutes <= 0:
		return 0, "", "the estimate records no minutes"
	}
	return answer.outcome.Minutes, answer.outcome.Rung, ""
}

// specSplitRungActs reports whether the route acts on an estimate made at
// rung. The route acts on `all`, `shape-jev` and `shape-embed`, and not on
// `shape`: the shape-only rung is the single-input estimate, and the design
// sets it aside until the shadow recompute clears its correlation bar. A
// shape-embed estimate is a two-input rung, and it is the normal rung now that
// the estimate no longer asks Jev (gt-vel5tc). Its scale is set by the 0.92
// blend of shape and embed alone (gt-q6g6w7), which is what lets it act
// without the minutes jump gt-s93y6n saw when a failed Jev call fell back to it.
func specSplitRungActs(rung string) bool {
	switch rung {
	case "all", "shape-jev", "shape-embed":
		return true
	}
	return false
}

// specSplitLabelStale reports whether a bead's split label is stale: its own
// labels record an estimate the route acts on, and that estimate reads under
// the trigger. A bird that splits a bead and re-estimates it updates sp-minutes
// and leaves the split label in place, so the label outlives the estimate it
// was cut for (gt-07z6ay). A label at a rung the route does not act on is stale
// whatever minutes it carries; a label set with no readable rung, or a trigger
// of 0, is never stale (gt-ie2ehm). A split label the route added to a size-ok
// rework is stale whatever estimate it carries (gt-clqup4).
func specSplitLabelStale(labels []string, trigger float64) bool {
	spec := specdispatch.Spec{Labels: labels}
	if trigger <= 0 || !spec.HasLabel(specdispatch.SplitLabel) {
		return false
	}
	if specSplitSizeOkAuto(labels) {
		return true
	}
	var o specEstimateOutcome
	specEstimateFromLabels(&o, labels)
	if specSplitRungWeak(o.Rung) {
		return true
	}
	minutes, rung, reason := specSplitVerdict(specStoryPointAnswer{outcome: o})
	if reason != "" || !specSplitRungActs(rung) {
		return false
	}
	return minutes < trigger
}

// specSplitSizeOkAuto reports whether a bead wears a split label the route added
// to a size-ok rework: the split label with its sp-split-auto marker, the rework
// label and size-ok. The route slings a size-ok rework rather than holding it
// (gt-egtgf5), so such a label is stale whatever estimate the bead carries. A
// split label without the marker is a person's, and this does not match it.
func specSplitSizeOkAuto(labels []string) bool {
	spec := specdispatch.Spec{Labels: labels}
	return spec.HasLabel(specdispatch.SplitLabel) && spec.HasLabel(specSplitAutoLabel) &&
		spec.HasLabel(land.LabelRework) && spec.HasLabel(specdispatch.SizeOkLabel)
}

// specSplitRungWeak reports whether rung is one the split route should not hold
// a bead on: a split label recorded at shape is stale whatever minutes it
// carries. shape-embed is not weak. It is the normal rung since the 2026-11-24
// operator decision (gt-gl12sr), so a split label recorded there is kept by the
// stale-label drop. The route reads this same check wherever it sets a
// shape-only estimate aside, so the weak rung is named in one place. The rung is
// named here rather than read from specSplitRungActs, so the route's next rung
// decision does not move which labels count as stale (gt-ie2ehm).
func specSplitRungWeak(rung string) bool {
	switch rung {
	case "shape":
		return true
	}
	return false
}

// specSplitStaleDrop is the tick's drop of a split label its own estimate has
// outlived. It reports whether the label was dropped (or, in a dry run, would
// be), the one line the tick logs for the decision, and the write that failed.
// A failed drop leaves the label on, so the caller holds the bead.
type specSplitStaleDrop func(issue *beads.Issue) (dropped bool, line string, err error)

// specSplitStaleDropper is the drop over the tick's own seams: the note is
// written first through annotate, then the label is taken off through remove.
// The note goes first for the route's reason: a note that landed before a
// failed removal leaves the label to hold the bead and names why it is stale,
// and the annotate seam keys it by prefix so the retry writes no second copy.
// A dry run writes nothing and says so, and the bead is treated as the writing
// tick would treat it after the drop.
func specSplitStaleDropper(trigger float64, dryRun bool, annotate func(beadID, key, text string) error, remove func(beadID, label string) error) specSplitStaleDrop {
	return func(issue *beads.Issue) (bool, string, error) {
		if !specSplitLabelStale(issue.Labels, trigger) {
			return false, "", nil
		}
		line := specSplitStaleLine(issue.ID, issue.Labels, trigger)
		if dryRun {
			return true, line + "; a dry run drops nothing", nil
		}
		// A seam that is not wired cannot drop the label, so the bead stays
		// held: unknown is never read as dropped.
		if annotate == nil || remove == nil {
			return false, "", errors.New("split label stale: no note writer and label remover are wired")
		}
		if err := annotate(issue.ID, specSplitStaleNotePrefix, specSplitStaleNote(issue.Labels, trigger)); err != nil {
			return false, "", fmt.Errorf("split label stale note: %w", err)
		}
		if err := remove(issue.ID, specdispatch.SplitLabel); err != nil {
			return false, "", fmt.Errorf("split label removal: %w", err)
		}
		return true, line + "; the label is dropped and the bead is offered to dispatch again", nil
	}
}

// specSplitStaleLine is the tick's line for a split label its own estimate has
// outlived: the minutes and rung the labels record and the trigger they are
// under, or the weak rung that made the label stale by itself.
func specSplitStaleLine(beadID string, labels []string, trigger float64) string {
	if specSplitSizeOkAuto(labels) {
		return fmt.Sprintf("%s: split label stale: the bead is a size-ok rework, so the route slings it rather than holding it for splitting", beadID)
	}
	var o specEstimateOutcome
	specEstimateFromLabels(&o, labels)
	minutes, rung, _ := specSplitVerdict(specStoryPointAnswer{outcome: o})
	if specSplitRungWeak(o.Rung) {
		return fmt.Sprintf("%s: split label stale: its own labels record rung %s, one the route should not hold a bead on", beadID, o.Rung)
	}
	return fmt.Sprintf("%s: split label stale: its own labels read %s min (rung %s), under the %s-minute trigger",
		beadID, specMinutesText(minutes), rung, specTriggerText(trigger))
}

// specSplitStaleNote is the one-line note the drop leaves on the bead: the
// estimate its own labels record and the trigger it is under, or the weak rung
// that made the label stale, and what the route did with the label. One line,
// because it is a record of a decision and not a second copy of the hold note.
func specSplitStaleNote(labels []string, trigger float64) string {
	if specSplitSizeOkAuto(labels) {
		return fmt.Sprintf("%s: the bead is a size-ok rework, so the route slings it rather than holding it for splitting; the label is stale, so the dispatcher drops it and offers the bead to dispatch again.",
			specSplitStaleNotePrefix)
	}
	var o specEstimateOutcome
	specEstimateFromLabels(&o, labels)
	minutes, rung, _ := specSplitVerdict(specStoryPointAnswer{outcome: o})
	if specSplitRungWeak(o.Rung) {
		return fmt.Sprintf("%s: its own labels record rung %s, one the route should not hold a bead on; the label is stale, so the dispatcher drops it and offers the bead to dispatch again.",
			specSplitStaleNotePrefix, o.Rung)
	}
	points := o.Points
	if !storypoints.Valid(points) {
		// An estimate whose bead kept no sp: label still has its minutes, so
		// the note names the point those minutes make.
		if p, err := storypoints.FromMinutes(minutes); err == nil {
			points = p
		}
	}
	return fmt.Sprintf("%s: its own labels read %s min (sp:%d, rung %s), under the %s-minute split trigger; the label is stale, so the dispatcher drops it and offers the bead to dispatch again.",
		specSplitStaleNotePrefix, specMinutesText(minutes), points, rung, specTriggerText(trigger))
}

// specSplitHeldLine is the tick's skip line for a bead wearing the split label:
// the route that holds it, the estimate the bead's own labels record, and the
// trigger that estimate is at or over. The label is the split's record and
// outlasts the children it was cut into (hq-et8bc), so the line is written with
// the route's setting off as well; a bead whose labels no longer stand the
// decision up says what they say and claims no trigger. The decision is the
// route's own: specSplitVerdict reads the labels, and the trigger is the
// dispatcher's setting, passed in rather than copied.
func specSplitHeldLine(beadID string, labels []string, trigger float64) string {
	var o specEstimateOutcome
	specEstimateFromLabels(&o, labels)
	minutes, rung, why := specSplitVerdict(specStoryPointAnswer{outcome: o})
	if why != "" {
		return fmt.Sprintf("%s: %salready labeled for splitting; its labels name no estimate the route can read (%s)",
			beadID, specdispatch.SkipSplitOver, why)
	}
	points := o.Points
	if !storypoints.Valid(points) {
		// An estimate whose bead kept no sp: label still has its minutes, so
		// the line names the point those minutes make.
		if p, err := storypoints.FromMinutes(minutes); err == nil {
			points = p
		}
	}
	estimate := fmt.Sprintf("estimated %s min (sp:%d, rung %s)", specMinutesText(minutes), points, rung)
	if trigger <= 0 || specSplitRungWeak(rung) || minutes < trigger {
		return fmt.Sprintf("%s: %salready labeled for splitting; %s", beadID, specdispatch.SkipSplitOver, estimate)
	}
	return fmt.Sprintf("%s: %s%s, at or over the %s-minute trigger; held for splitting",
		beadID, specdispatch.SkipSplitOver, estimate, specTriggerText(trigger))
}

// specSplitNote is the comment the split route leaves on a bead it holds: the
// estimate that put it over the trigger and the past beads hm found nearest.
func specSplitNote(o specEstimateOutcome, points int, minutes, trigger float64) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: estimated %s minutes (sp:%d, rung %s), at or over the %s-minute split trigger.\n",
		specStoryPointSplitNotePrefix, specMinutesText(minutes), points, o.Rung, specTriggerText(trigger))
	b.WriteString("The dispatcher does not sling this bead; a person or bird splits it into beads a seat can take.\n")
	if o.Neighbors != "" {
		b.WriteString(o.Neighbors)
	} else {
		b.WriteString("nearest beads: not recorded by the estimate")
	}
	return b.String()
}

// specMinutesText is an estimate's minutes as the note and the tick line show
// them: one decimal, the precision the bead's sp-minutes label keeps.
func specMinutesText(m float64) string {
	return strconv.FormatFloat(m, 'f', 1, 64)
}

// specTriggerText is the split trigger as the operator set it, without padding.
func specTriggerText(m float64) string {
	return strconv.FormatFloat(m, 'f', -1, 64)
}

// specStoryPointEstimate is the production estimate: the estimate command's own
// run, under the tick's context, writing the same labels and note gt spec
// estimate writes, so the shadow report can read the sp: label. The outcome
// carries the estimate the split route reads; a bead the shape cannot judge
// comes back with an action of none and the reason, so the tick logs why.
func specStoryPointEstimate(townRoot string) func(ctx context.Context, beadID string) (specEstimateOutcome, error) {
	return specStoryPointEstimateFor(
		func(beadID string) specEstimateStore {
			return beads.New(resolveBeadDirFromTownRoot(townRoot, beadID))
		},
		func(beadID string) specEstimateRunner {
			return specEstimateRunner{
				Estimate: estimate.Estimate,
				Deps: func() (estimate.Deps, error) {
					return specEstimateDeps(townRoot, specBeadRig(townRoot, beadID), os.Stderr)
				},
				Log: specEstimateAppendLog(townRoot, time.Now),
			}
		})
}

// specStoryPointEstimateFor is specStoryPointEstimate with the store and the
// runner given for a bead, so a test drives the labels and the note the shadow
// writes without bd, hm or Jev.
func specStoryPointEstimateFor(newStore func(beadID string) specEstimateStore, runnerFor func(beadID string) specEstimateRunner) func(ctx context.Context, beadID string) (specEstimateOutcome, error) {
	return func(ctx context.Context, beadID string) (specEstimateOutcome, error) {
		return specEstimateBead(ctx, beadID, newStore(beadID), specEstimateOpts{}, runnerFor(beadID))
	}
}

// specShadowErr is the shadow estimate's verdict on one run: the run's own
// error, or the reason a bead the shape could not judge got no estimate. An
// estimate that was written, and a bead whose estimate was already current, are
// nil.
func specShadowErr(outcome specEstimateOutcome, err error) error {
	if err != nil {
		return err
	}
	if outcome.Action == "none" {
		return errors.New("no estimate: " + outcome.Reason)
	}
	return nil
}
