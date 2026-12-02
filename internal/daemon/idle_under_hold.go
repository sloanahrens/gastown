package daemon

import (
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/dispatch"
)

const (
	// idleUnderHoldRaiseAfter is how long one red hold must stand before the
	// daemon raises it, given a free seat and no landing in the same window.
	idleUnderHoldRaiseAfter = 60 * time.Minute
	// idleUnderHoldEscalateAfter is how long it must stand before the raise is
	// also an escalation.
	idleUnderHoldEscalateAfter = 120 * time.Minute
)

// idleUnderHoldEnd is the exact sentence a raising Summary ends with.
const idleUnderHoldEnd = "The overseer owns the cure unless the operator reserved it in words."

// idleUnderHoldVerdict is the judgment of one red hold. Raise and Escalate are
// the decisions, Age is the oldest reason's age (zero when it is unknown), and
// Summary is set when Raise is true and when a reason has no start time; it is
// empty otherwise, so a quiet hold reads as nothing.
type idleUnderHoldVerdict struct {
	Raise    bool
	Escalate bool
	Age      time.Duration
	Summary  string
}

// judgeIdleUnderHold judges one red hold against now, the last landing and the
// free-seat state, reading no clock and no file. Raise needs a reason, an age at
// or over idleUnderHoldRaiseAfter, a free seat, and no landing at or within that
// window (a zero lastLanding is none); Escalate adds
// idleUnderHoldEscalateAfter. A zero Since is unreadable: it vetoes the raise
// and names itself in the Summary.
func judgeIdleUnderHold(rec dispatch.RedHoldRecord, now, lastLanding time.Time, freeSeats bool) idleUnderHoldVerdict {
	var v idleUnderHoldVerdict
	if len(rec.Reasons) == 0 {
		return v
	}
	oldest := time.Time{}
	unreadable := false
	for _, r := range rec.Reasons {
		switch {
		case r.Since.IsZero():
			unreadable = true
		case oldest.IsZero() || r.Since.Before(oldest):
			oldest = r.Since
		}
	}
	if unreadable {
		v.Summary = idleUnderHoldUnreadableSummary(rec)
		return v
	}
	v.Age = now.Sub(oldest)
	if v.Age < 0 {
		v.Age = 0
	}
	// A landing at or within the raise window suppresses the raise.
	landedRecently := !lastLanding.IsZero() && now.Sub(lastLanding) <= idleUnderHoldRaiseAfter
	if v.Age < idleUnderHoldRaiseAfter || !freeSeats || landedRecently {
		return v
	}
	v.Raise = true
	v.Escalate = v.Age >= idleUnderHoldEscalateAfter
	v.Summary = idleUnderHoldSummary(rec, now)
	return v
}

// idleUnderHoldSummary lists each reason in record order as "<label> <minutes>m",
// then the closing sentence; a reason with no label is named by its position.
func idleUnderHoldSummary(rec dispatch.RedHoldRecord, now time.Time) string {
	parts := make([]string, 0, len(rec.Reasons))
	for i, r := range rec.Reasons {
		parts = append(parts, fmt.Sprintf("%s %dm", idleUnderHoldReasonName(r, i), wholeMinutes(now.Sub(r.Since))))
	}
	return "town idle under the red hold: " + strings.Join(parts, ", ") + ". " + idleUnderHoldEnd
}

// idleUnderHoldUnreadableSummary names every reason with no start time, so the
// caller raises a loud item instead of reading the hold as quiet.
func idleUnderHoldUnreadableSummary(rec dispatch.RedHoldRecord) string {
	names := make([]string, 0, len(rec.Reasons))
	for i, r := range rec.Reasons {
		if r.Since.IsZero() {
			names = append(names, idleUnderHoldReasonName(r, i))
		}
	}
	verb := "has"
	if len(names) > 1 {
		verb = "have"
	}
	return "town idle under the red hold: " + strings.Join(names, ", ") + " " + verb + " no start time, so the hold cannot be judged."
}

// idleUnderHoldReasonName returns the reason's label, or its 1-based position
// when the label is empty.
func idleUnderHoldReasonName(r dispatch.RedHoldReason, i int) string {
	if label := r.Label(); label != "" {
		return label
	}
	return fmt.Sprintf("reason %d", i+1)
}

// wholeMinutes truncates d to whole minutes and clamps a future time to zero,
// so the Summary never prints a negative age.
func wholeMinutes(d time.Duration) int {
	if d < 0 {
		return 0
	}
	return int(d / time.Minute)
}
