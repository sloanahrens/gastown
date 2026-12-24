package constants

// Bead families that record town runtime rather than work a polecat can take
// from them. One list shared by every consumer that asks the same question
// (`gt ready`, the sling backpressure guard, the dispatch patrol): the
// families are defined once here, and a consumer
// that needs one of the two halves can ask for it — the durable issue types
// and labels for bd filters and client-side checks — without keeping its own
// drifting copy (gt-b9wq: the callers asked the same question and drifted
// while the lists were separate; gt-0q80: moved here so the store's ready
// query can carry the same exclusions server-side that the CLI path already
// sends).
//
// The durable types and the labels are the same families expressed in two
// bead kinds: a bead's issue_type and its label both carry the family
// ("gt:agent" is the label an agent bead wears; "message" is the issue_type
// mail beads can be typed with even when the label is the only signal).

// EpicBeadType is the bead type of a container of work. A polecat takes the
// epic's children, so the epic itself is never dispatchable.
const EpicBeadType = "epic"

// NonDispatchableBeadTypes are the bead kinds that record town runtime — a
// message, a handoff note, an agent identity, and the deacon's event records
// (a compaction report, a reaper run).
//
// "event" is here rather than in BeadsInfraTypesList because that list
// answers a different question: a consumer that filters on the infra types
// alone misses the runtime beads that lost their type and now read as plain
// tasks wearing a "gt:" label.
var NonDispatchableBeadTypes = []string{
	"wisp",
	"message",
	"handoff",
	"merge-request",
	"agent",
	"queue",
	"convoy",
	"formula",
	"event",
}

// LabelTownHealth labels the daemon's record of one crossing of the town
// health signal (gt-s3rec.3): a notice the operator is told about, not work.
const LabelTownHealth = "gt:townhealth"

// LabelSpecDispatchFailed marks a work bead whose dispatch failed for a reason
// it cannot clear itself, so the bead stays out of the dispatcher's queue
// until an operator removes the label (gt-q6zoo). It lives here rather than in
// internal/specdispatch, which is where the dispatcher reads it, because
// internal/townhealth's dispatch field counts the beads wearing it: spelling
// the label in a health detail line must not pull the whole decision core into
// that package's imports.
const LabelSpecDispatchFailed = "spec-dispatch-failed"

// LabelSpecDispatchTimeout is written with LabelSpecDispatchFailed when the
// sling that failed was killed at its own bound, which is the host's load
// rather than the bead's defect: the dispatcher clears the failure label and
// slings such a bead again while its retries remain, and a failure of any other
// kind removes this label (gt-vaivp). It lives beside LabelSpecDispatchFailed
// because the daemon writes and the dispatcher reads the two as one pair, and
// the labels are spelled outside internal/specdispatch.
const LabelSpecDispatchTimeout = "spec-dispatch-timeout"

// LabelSpecDispatchContention marks a work bead whose sling lost its bond to
// database contention after its retry schedule was spent (gt-iv5n4l). It sits
// beside the other spec-dispatch labels so the daemon and the dispatcher spell
// it the same way.
const LabelSpecDispatchContention = "spec-dispatch-contention"

// LabelQuestionHeld is written by gt ask on a rig bead a question holds, and
// the daemon clears it when no open question lists the bead. internal/dispatch
// and internal/specdispatch both read it; internal/question imports neither.
const LabelQuestionHeld = "question-held"

// LabelUnvetted marks a follow-up bead the landing feed filed that no one has
// vetted yet; the dispatcher's excludedLabels keeps it out of every seat's
// queue until a person removes the label (gt-m6ocj9).
const LabelUnvetted = "gt:unvetted"

// NonDispatchableBeadLabels are the "gt:" labels that mark a bead as a member
// of a runtime family, regardless of the issue_type it carries. An escalation
// waits on the operator, a message on its recipient, an agent
// bead is a polecat's own identity, and a merge request is the refinery's
// queue: none of them carries work a polecat can take.
//
// Mail is the representative case: a mail bead is typed "task" (so no type
// filter reaches it) and is distinguished only by its "gt:message" label.
var NonDispatchableBeadLabels = []string{
	"gt:agent",
	"gt:convoy",
	"gt:escalation",
	"gt:formula",
	"gt:handoff",
	"gt:keep",
	"gt:merge-request",
	"gt:merge-slot",
	"gt:message",
	"gt:queue",
	"gt:rig",
	"gt:role",
	"gt:standing-orders",
	LabelTownHealth,
	"gt:wisp",
}

// NonDispatchableBeadWispTypes are the NonDispatchableBeadTypes, excluding
// "wisp" itself: the store's wisp scan walks the wisps table, where every row
// is by definition a wisp, so the entry for the wisp kind would exclude the
// entire scan (gt-0q80).
func NonDispatchableBeadWispTypes() []string {
	out := make([]string, 0, len(NonDispatchableBeadTypes))
	for _, t := range NonDispatchableBeadTypes {
		if t != "wisp" {
			out = append(out, t)
		}
	}
	return out
}
