package specdispatch

// The skip-reason prefixes of a bead the dispatcher cannot start until a
// person or a seat of its class changes. The code that writes a skip reason
// and the daemon's dispatch.idle check that matches it both name these, so a
// reworded reason cannot silently turn a standoff into a "waiting" count.
const (
	SkipUnshaped                 = "unshaped"
	SkipNotEligible              = "not eligible"
	SkipUnknownFormula           = "unknown formula"
	SkipBadFormulaVars           = "bad formula vars"
	SkipConflictingFormulaLabels = "conflicting formula labels"
	SkipBadFormulaLabel          = "bad formula label"
	// SkipHeld starts a hold reason; SkipContainer starts the one OpenChildHold
	// writes after it.
	SkipHeld      = "held: "
	SkipContainer = "container:"
	SkipNoSeat    = "no seat:"
	SkipRigHold   = "rig hold:"
	// SkipPerTickLimit is a clean bead left for a later tick by the per-tick
	// limit; the limit's number follows it.
	SkipPerTickLimit = "clean, per-tick limit"
	// SkipStartupBackoff starts the reason a bead stays unslung while its rest
	// after a failed session start runs (dispatch.StartupBackoff).
	SkipStartupBackoff = "startup backoff:"
	// SkipContentionBackoff starts the reason a bead stays unslung while the
	// retry its lost bond scheduled is still ahead (ContentionWaiting); the
	// retry time follows. Like SkipStartupBackoff it ends by itself, so the
	// daemon's idle rule does not list it.
	SkipContentionBackoff = "contention backoff until "
	// SkipBlocked starts the tick's skip reason for a candidate a blocking
	// dependency keeps off a seat, with the blockers following (gt-ndad8). The
	// daemon's dispatch.idle rule matches this prefix, so the tick's skip line
	// is the only writer: the peer-hold answer the overlap guard weighs has its
	// own prefix below (gt-mz7v7).
	SkipBlocked = "blocked by "
	// SkipPeerBlocked starts specPeerHeldFrom's answer for a peer its own
	// unresolved blockers keep off the ready board: a verdict the overlap guard
	// weighs, never a line the tick reports, so it does not wear SkipBlocked
	// (gt-mz7v7).
	SkipPeerBlocked = "peer blocked by "
	// SkipSplitOver starts the reason a bead the story-point split route held
	// is reported under: its estimate is at or over the trigger, and a person
	// or bird has to cut it into smaller beads. The split label keeps it off
	// the dispatcher's later ticks, so the line is for the tick that held it
	// (gt-5d9k2f.18).
	SkipSplitOver = "split: "
	// SkipLiveSeat starts LiveSeatHold's reason for a bead a live sandbox
	// record's branch still names; the seat follows (gt-712i5k).
	SkipLiveSeat = "live sandbox seat: "
	// SkipLandingQueue starts the spec tick's skip reason for a candidate its
	// rig's landing gate holds while the landing queue drains; the gate's
	// reason follows it (gt-e08761).
	SkipLandingQueue = "landing queue:"
)
