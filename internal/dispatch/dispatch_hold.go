package dispatch

import (
	"strings"
	"unicode"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
)

// A dispatch hold is a decision recorded on a bead's own record that takes it
// off the generic dispatch path, so an automatic dispatcher's default sling
// does not override it. The daemon's patrol_scan restart reads it through
// DispatchHoldFields.
//
// These markers are machine-read: before writing or releasing one, read
// docs/concepts/dispatch-holds.md, which states the write form of each and the
// paths that read it. dispatchHoldLabels, dispatchHoldStatuses and
// dispatchHoldProse below are that vocabulary.

// HumanOnlyLabel marks a bead only a person can land: a crew member claims it
// and runs gt done, but the branch comes from the human (a rig's pre-receive
// hook admits no other author), so a polecat slung onto one can only waste a
// seat (gt-me800).
const HumanOnlyLabel = "human-only"

// The overseer-first labels that replace human-only and needs-human. The
// overseer vets or releases a bead wearing OverseerOnlyLabel before any
// dispatcher reads it; OperatorOnlyLabel marks a bead only the operator can
// resolve; NeedsOverseerLabel and NeedsOperatorLabel are the escalation
// spellings beside gt:needs-human. The readers hold all of them beside the
// old names, and the writers still set the old names.
const (
	OverseerOnlyLabel  = "overseer-only"
	OperatorOnlyLabel  = "operator-only"
	NeedsOverseerLabel = "gt:needs-overseer"
	NeedsOperatorLabel = "gt:needs-operator"
)

// routingHoldLabels and humanHoldLabels are the two kinds of decision
// dispatchHoldLabels records, kept apart because a reader that has already
// routed the bead reads only the second one.
//
// routingHoldLabels ask for a seat rather than a hold. needs-pro matches no seat
// (gt-kr91q), so the dispatcher holds a bead wearing it until the label is
// swapped for agent:<name>; a sling that is given its target ignores it
// (SlingHoldFields).
//
// humanHoldLabels are the holds no polecat can settle, however the bead came
// to wear one: the landings the worker left for a person (om gave no verdict,
// a stage timed out, a policy refusal, or land.MaxReworkAttempts rejections;
// gt-hpca9, gt-28ibg), the hand-applied needs-split — a polecat stopped on the
// bead for running past its time, and the bead is cut smaller before anyone
// takes it again (polecat.HandBack) — HumanOnlyLabel, and the overseer-first
// labels that replace it and needs-human, plus LabelQuestionHeld and LabelUnvetted: a follow-up the landing feed filed that no person has vetted
// yet. No seat claims them, so they hold wherever they are read.
//
// Both are matched case-insensitively, since a label is typed by hand.
var (
	routingHoldLabels = []string{"needs-pro"}
	humanHoldLabels   = []string{"gt:needs-human", "needs-human", "needs-overseer", "needs-operator", "needs-split", HumanOnlyLabel, NeedsOverseerLabel, NeedsOperatorLabel, OverseerOnlyLabel, OperatorOnlyLabel, constants.LabelQuestionHeld, constants.LabelUnvetted}
	// dispatchHoldLabels is the two lists in the order the rule reports them,
	// the second read through HumanHoldLabels so the list a reader outside this
	// package sees and the one the rule weighs cannot part. The operator
	// reservation (OperatorReservation) is the third decision a label records,
	// and the one that also reaches through the assignee; it is applied in
	// DispatchHoldFields rather than listed here so a caller reads the same rule
	// before it spends a polecat seat.
	dispatchHoldLabels = append(append([]string(nil), routingHoldLabels...), HumanHoldLabels()...)
)

// holdPrefix begins the labels the birds write on a bead they file for the
// overseer to vet: hold:decision, hold:vet, hold:order. The part after the
// colon names the ruling, so no list can carry every name; the rule matches
// the prefix itself. The match is the exact lower-case prefix, so holdover,
// on-hold and hold are ordinary work.
const holdPrefix = "hold:"

// HumanHoldLabels returns the labels in humanHoldLabels, the holds no polecat
// can settle. A reader that must know the vocabulary before it sees a bead's
// fields — the dashboard's page script, whose copy of the list the page tests
// check against this one — reads it here rather than keeping a second
// definition of it (gt-bgumb7).
func HumanHoldLabels() []string { return append([]string(nil), humanHoldLabels...) }

// dispatchHoldStatuses are the statuses beads calls CategoryFrozen, "excluded
// from bd ready": a dispatcher that fed one would take on work the tracker
// says is not ready. The category test itself is not exported by the SDK, and
// neither is a pinned constant, hence the literals.
var dispatchHoldStatuses = []string{"deferred", "pinned"}

// dispatchHoldProse are the keep-off decisions recorded in a bead's prose,
// listed as they are written so the reason can quote them back.
var dispatchHoldProse = []string{"do not redispatch"}

// DispatchHoldFields reports the hold a bead's own fields assert, or "" when
// they assert none.
//
// It is the shared hold rule for a bead's fields, exported so a caller that has
// a bead's fields but no IssueSource reaches the same verdict instead of a
// second copy of the rule — the witness reads a polecat's hooked bead as JSON
// to decide whether a restart may raise it (gt-n38c6). Comments are not part of
// the rule: bd show --json omits them. status is a plain string so that
// JSON-reading caller needs no SDK type.
func DispatchHoldFields(status string, labels []string, assignee, design, notes string, op *config.OperatorConfig) string {
	for _, held := range dispatchHoldStatuses {
		if status == held {
			return "status " + status
		}
	}
	// The operator reservation is checked before the routing labels: a bead the
	// operator owns is not the town's to route anywhere, and its reason is the
	// one an operator reading the log needs named (gt-21pl0).
	// Only an open, unassigned bead is dispatchable, so only it takes a hold:
	// label. A hooked or in_progress bead keeps its restart read (gt-n38c6).
	return holdFieldReason(labels, assignee, design, notes, op, dispatchable(status, assignee))
}

// dispatchable reports whether a bead is open and unassigned, the state an
// automatic dispatch would take it in.
func dispatchable(status, assignee string) bool {
	return strings.EqualFold(strings.TrimSpace(status), "open") && strings.TrimSpace(assignee) == ""
}

// holdFieldReason is DispatchHoldFields' body past its status arm: the hold a
// bead's labels, assignee and prose assert, whatever its status. prefixHolds
// says whether a hold: label holds the bead, which only a dispatchable bead
// takes.
func holdFieldReason(labels []string, assignee, design, notes string, op *config.OperatorConfig, prefixHolds bool) string {
	if reason := OperatorReservation(labels, assignee, op); reason != "" {
		return reason
	}
	for _, label := range labels {
		for _, held := range dispatchHoldLabels {
			if strings.EqualFold(label, held) {
				return "label " + label
			}
		}
	}
	// The hold: labels carry their ruling after the prefix, so the label lists
	// cannot name them all. This arm runs after them, so a bead that already has
	// a reason keeps it. The server-side ready query cannot filter a prefix, so
	// this arm is what keeps such a bead out of an automatic dispatch.
	if prefixHolds {
		for _, label := range labels {
			if strings.HasPrefix(label, holdPrefix) {
				return "label " + label
			}
		}
	}
	if decision := holdDecisionIn(design); decision != "" {
		return decision + " in design"
	}
	if decision := holdDecisionIn(notes); decision != "" {
		return decision + " in notes"
	}
	return ""
}

// SlingHoldFields reports the hold a sling must not take a bead over, or ""
// when the bead asserts none: the fields a dispatch starting mid-flight can
// find changed, read with routingHoldLabels dropped.
//
// It is the shared rule for the read a dispatch makes at the moment it takes a
// bead — after the guards that ran when the dispatch started, by which time
// the bead's fields may have changed. The status is not part of it: the guards
// at the start read that one, with --force's own semantics (a pinned or hooked
// bead is re-slingable under --force, and without it when its holder is dead),
// and reading it again here would refuse the re-slings those guards admit. The
// routing labels are dropped because a sling is already given its target: a
// bead wearing a routing label is being routed, not held. Every other marker holds, the human labels included — which no guard at the
// start reads at all, so this is the read that keeps a hold written
// mid-dispatch from being overwritten by the dispatch's own hook write
// (gt-0k7kb).
func SlingHoldFields(labels []string, assignee, design, notes string, op *config.OperatorConfig) string {
	// The status is not read here, so the hold: arm asks only that the bead is
	// unassigned: a hooked bead being re-slung under --force keeps its hold-free
	// read.
	unassigned := strings.TrimSpace(assignee) == ""
	return holdFieldReason(withoutLabels(labels, routingHoldLabels), assignee, design, notes, op, unassigned)
}

// HasLabel reports whether labels carries want, matching as the hold rule does
// (case- and space-insensitive, since a label is typed by hand). A caller that
// asks whether a bead wears a hold label, HumanOnlyLabel for one, reads it here
// instead of folding case a second time (gt-qaelo).
func HasLabel(labels []string, want string) bool {
	want = strings.TrimSpace(want)
	for _, label := range labels {
		if strings.EqualFold(strings.TrimSpace(label), want) {
			return true
		}
	}
	return false
}

// HumanHeld reports whether a bead wears a hold only a person can settle:
// HumanOnlyLabel, OverseerOnlyLabel or OperatorOnlyLabel. A rejected or
// reverted bead wearing one keeps its holder, since the holder is the one
// who reads the refusal and can act on it (gt-me800, gt-4rivs).
func HumanHeld(labels []string) bool {
	for _, want := range []string{HumanOnlyLabel, OverseerOnlyLabel, OperatorOnlyLabel} {
		if HasLabel(labels, want) {
			return true
		}
	}
	return false
}

// withoutLabels returns labels with every entry of drop removed, matching as
// the rule does (case- and space-insensitive). The input is never modified.
func withoutLabels(labels, drop []string) []string {
	out := make([]string, 0, len(labels))
	for _, label := range labels {
		if !HasLabel(drop, label) {
			out = append(out, label)
		}
	}
	return out
}

// holdDecisionIn returns the keep-off decision text asserts, or "". The
// decision has to be asserted, not merely mentioned, so a note that quotes the
// wording back — as this feature's own beads do — is not held by it (gt-tq6l).
func holdDecisionIn(text string) string {
	return decisionOnLine(text, dispatchHoldProse)
}

// decisionOnLine returns the first marker of markers that begins a line of
// text, past any list, heading, or quote decoration, or "".
func decisionOnLine(text string, markers []string) string {
	for _, line := range strings.Split(text, "\n") {
		folded := foldDecisionText(stripLineDecoration(line))
		for _, marker := range markers {
			if strings.HasPrefix(folded, foldDecisionText(marker)) {
				return marker
			}
		}
	}
	return ""
}

// stripLineDecoration drops the leading decoration a decision may be written
// behind: "- do not redispatch", "> **DO NOT REDISPATCH**", "## DO NOT
// REDISPATCH".
func stripLineDecoration(line string) string {
	return strings.TrimLeft(strings.TrimSpace(line), "#*->+` \t")
}

// foldDecisionText drops case, hyphens, underscores, and whitespace, so a
// decision matches however it was typed: "do-not-redispatch" and
// "do not re-dispatch" fold onto the same phrase.
func foldDecisionText(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, strings.ToLower(text))
}
