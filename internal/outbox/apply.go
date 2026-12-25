package outbox

import (
	"errors"
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// Store is the part of the bead store that Apply writes an outbox through. The
// host supplies the real store; the tests supply a fake.
type Store interface {
	// AppendNotes appends text to beadID's notes.
	AppendNotes(beadID, text string) error
	// SetTitle replaces beadID's title.
	SetTitle(beadID, title string) error
	// SetAcceptance replaces beadID's acceptance text.
	SetAcceptance(beadID, text string) error
	// AddComment adds a comment from author to beadID.
	AddComment(beadID, author, text string) error
	// SetStatus sets beadID's status to status.
	SetStatus(beadID, status string) error
	// Escalate raises an escalation on beadID from actor with text as its
	// request.
	Escalate(beadID, actor, text string) error
}

// ReadyStore is the part of the bead store that marks a bead ready to land,
// which is what a submitted outbox asks for. It is separate from Store because
// only a result that submitted a branch writes it: a store that handles an
// outbox but cannot write the block refuses the submission through Apply's
// error rather than dropping it (gt-qk3ppr).
type ReadyStore interface {
	// MarkReadyToLand appends note, a READY TO LAND block, to beadID's notes
	// and adds the label the landing worker picks the bead by, in one write,
	// as gt done marks its own submission.
	MarkReadyToLand(beadID, note string) error
}

// SplitStore is the part of the bead store that records why a deferred seat
// returned its bead as too large to land in one piece. Only a result with a
// needs_split reason writes it, so a store that cannot record one refuses that
// result through Apply's error rather than dropping the reason.
type SplitStore interface {
	// MarkNeedsSplit records reason as beadID's needs-split reason.
	MarkNeedsSplit(beadID, reason string) error
}

// Seat is the host's identity for the seat an outbox is applied for. Actor is
// the address the seat's comments and escalation are written under. Worker is
// the bare name the READY TO LAND block's Worker line carries: the host names
// the seat, so a result.json cannot claim another worker's submission.
type Seat struct {
	Actor  string
	Worker string
}

// OriginTip is origin's answer for a submission's branch: the commit at
// refs/heads/<branch>, Held false when origin holds no branch of that name, and
// Err the read's own failure. Refusal is the host's refusal of the submission,
// returned once origin's tip matches; the zero value holds no branch and writes
// no block. Unchecked marks that Refusal is the unchecked-boxes refusal, so
// Apply writes none of the result's ticks (gt-5cc67i).
type OriginTip struct {
	Head      string
	Held      bool
	Err       error
	Refusal   string
	Unchecked bool
}

// ReadyRefusal is origin's final answer that the submission is not landable: no
// branch of that name, no commit for it, a tip at another commit, or the host's
// Refusal while origin's tip matches.
type ReadyRefusal struct{ reason error }

func (e *ReadyRefusal) Error() string { return e.reason.Error() }

// OriginReadError is a failed read of origin: no answer at all, so a host keeps
// the seat and reads again.
type OriginReadError struct{ reason error }

func (e *OriginReadError) Error() string { return e.reason.Error() }

// ReadyHeldError is a ready write held because the acceptance write before it
// failed: the bead is not marked ready to land, and a later pass makes the
// ticks and then the label (gt-ujizn3). Bead is the bead whose ready write was
// held, and Err the acceptance write's failure that held it.
type ReadyHeldError struct {
	Bead string
	Err  error
}

func (e *ReadyHeldError) Error() string {
	return fmt.Sprintf("outbox: mark %s ready to land: held, the acceptance write failed: %v", e.Bead, e.Err)
}

// Unwrap returns the acceptance write's failure the ready write was held by.
func (e *ReadyHeldError) Unwrap() error { return e.Err }

// submissionOnOrigin returns why origin's tip does not show s's branch at the
// head it reported, or why the host refuses it, or nil; a failed read is an
// OriginReadError, every other answer a ReadyRefusal.
func submissionOnOrigin(s *Submission, origin OriginTip) error {
	head := strings.TrimSpace(origin.Head)
	switch {
	case origin.Err != nil:
		return &OriginReadError{reason: fmt.Errorf("origin's tip of branch %q cannot be read: %w", s.Branch, origin.Err)}
	case !origin.Held:
		return &ReadyRefusal{reason: fmt.Errorf("origin holds no branch %q", s.Branch)}
	case head == "":
		return &ReadyRefusal{reason: fmt.Errorf("origin names no commit for branch %q", s.Branch)}
	case !strings.HasPrefix(head, s.Head):
		return &ReadyRefusal{reason: fmt.Errorf("origin's branch %q is at %s, not the reported head %s", s.Branch, head, s.Head)}
	case origin.Refusal != "":
		return &ReadyRefusal{reason: errors.New(origin.Refusal)}
	}
	return nil
}

// Apply writes the parts of r that change the bead through store: the seat's
// title, its notes, its acceptance (only the boxes it ticks), its findings, a
// criteria refusal comment, a deferred status, its escalation request and its
// submission. seat.Actor is the author every finding and the refusal comment are
// commented under and the one the escalation is raised from.
//
// A deferred result sets the bead's status to deferred, after the other writes.
// A needs_split reason is recorded through SplitStore before that status write,
// and no status is written when recording it fails. A done result sets no
// status: the landing path owns the status of a task it lands, and a done
// result with a needs_split reason is refused.
//
// A done result that carries a submission marks the bead ready to land last,
// after the escalation: Apply writes the READY TO LAND block with branch, head
// and target from the submission, Worker from seat and Submitted from the
// seat's own stamp, using the builder gt done
// writes its block with (gt-kepije). That block and the ready label in the one
// store write are what the landing worker finds the bead by, only when origin's
// tip of the branch is the reported head and the host sets no refusal
// (gt-e1sd0v, gt-k20xw2). When
// the store refused the acceptance write, that block is held: Apply writes no
// block and returns a *ReadyHeldError, so a later pass writes the ticks and then
// the label (gt-9k6vnx).
//
// The writes run in that order, and every one is attempted even after an
// earlier one failed, so one failed write neither hides the writes after it nor
// reads as success: Apply returns all the failures joined, and nil only when
// every write it made succeeded. A status other than StatusDone or
// StatusDeferred, which Validate does not return, is refused into that joined
// error with no status written: a hand-built Result must not skip the status
// and read as a clean run. An escalation whose text is empty or only whitespace
// is refused the same way, with no escalation raised, and so is a title or an
// acceptance that is empty: either would replace what the bead has with
// nothing. A submission whose branch, head or target is empty or that names a
// branch git would not accept or a head that is not a commit sha gets no block,
// and neither does one that arrives with a status other than StatusDone: a
// deferred seat submits nothing.
//
// r.Acceptance, when set, is the block that replaces the bead's only when it
// differs from acceptance, the host's block, in checkbox marks alone; any other
// replacement is refused: no acceptance written, no tick applied, and one
// comment after the findings says the criteria are unchanged and a seat with a
// wrong criterion runs gt escalate (gt-7r6ifm). r.Ticked holds zero-based
// indexes into it, or into acceptance when none is set; a box ticked in a
// replacement is a tick too. An index outside beads.AcceptanceBoxes is an
// error, and an origin marked Unchecked writes no tick (gt-5cc67i). The
// acceptance is written only when the ticks change the host's block, and a note
// only when r.Notes is not empty; its every line is appended quoted, so none
// starts a town block (gt-6l1adr).
func Apply(store Store, beadID string, seat Seat, acceptance string, r Result, origin OriginTip) error {
	var errs []error
	if r.Title != nil {
		if strings.TrimSpace(*r.Title) == "" {
			errs = append(errs, fmt.Errorf("outbox: set title of %s: the result's title is empty", beadID))
		} else if err := store.SetTitle(beadID, *r.Title); err != nil {
			errs = append(errs, fmt.Errorf("outbox: set title of %s: %w", beadID, err))
		}
	}
	if r.Notes != "" {
		if err := store.AppendNotes(beadID, quoteNotes(r.Notes)); err != nil {
			errs = append(errs, fmt.Errorf("outbox: append notes to %s: %w", beadID, err))
		}
	}
	var acceptanceErr error
	block, ticks, refused := seatAcceptance(acceptance, r)
	if origin.Unchecked {
		ticks = nil
	}
	if r.Acceptance != nil && strings.TrimSpace(*r.Acceptance) == "" {
		refused = false
		errs = append(errs, fmt.Errorf("outbox: set acceptance of %s: the result's acceptance is empty, so the criteria are not replaced", beadID))
	} else if updated, err := ticked(block, ticks); err != nil {
		errs = append(errs, fmt.Errorf("outbox: tick acceptance of %s: %w", beadID, err))
	} else if updated != acceptance {
		if err := store.SetAcceptance(beadID, updated); err != nil {
			acceptanceErr = err
			errs = append(errs, fmt.Errorf("outbox: set acceptance of %s: %w", beadID, err))
		}
	}
	for i, finding := range r.Findings {
		if err := store.AddComment(beadID, seat.Actor, finding); err != nil {
			errs = append(errs, fmt.Errorf("outbox: add finding %d to %s: %w", i, beadID, err))
		}
	}
	if refused {
		if err := store.AddComment(beadID, seat.Actor, replacedCriteria); err != nil {
			errs = append(errs, fmt.Errorf("outbox: add criteria refusal to %s: %w", beadID, err))
		}
	}
	switch r.Status {
	case StatusDone:
		// The landing path sets the status of a task it lands.
		if r.NeedsSplit != "" {
			errs = append(errs, fmt.Errorf("outbox: mark %s needs split: a needs_split reason is only for a %q result", beadID, StatusDeferred))
		}
	case StatusDeferred:
		if err := markNeedsSplit(store, beadID, r.NeedsSplit); err != nil {
			errs = append(errs, err)
		} else if err := store.SetStatus(beadID, string(StatusDeferred)); err != nil {
			errs = append(errs, fmt.Errorf("outbox: set status of %s: %w", beadID, err))
		}
	default:
		errs = append(errs, fmt.Errorf("outbox: set status of %s: result status %q is neither %q nor %q", beadID, r.Status, StatusDone, StatusDeferred))
	}
	if r.Escalation != nil {
		// Raising an empty request, or one of only whitespace, would create an
		// escalation bead carrying no text (gt-5rmlks, gt-n91cyx).
		if strings.TrimSpace(r.Escalation.Text) == "" {
			errs = append(errs, fmt.Errorf("outbox: escalate on %s: escalation text is empty", beadID))
		} else if err := store.Escalate(beadID, seat.Actor, r.Escalation.Text); err != nil {
			errs = append(errs, fmt.Errorf("outbox: escalate on %s: %w", beadID, err))
		}
	}
	if r.Submission != nil {
		// The ready block is held when the acceptance write failed: the landing
		// worker would reject a bead with unchecked boxes, so a later pass writes
		// the ticks and then the label (gt-9k6vnx).
		if acceptanceErr != nil {
			errs = append(errs, &ReadyHeldError{Bead: beadID, Err: acceptanceErr})
		} else if err := MarkReady(store, beadID, seat, r, origin); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// markNeedsSplit records reason as beadID's needs-split reason through store,
// which must be a SplitStore. An empty reason writes nothing; one of only spaces
// and a store that is not a SplitStore are errors.
func markNeedsSplit(store Store, beadID, reason string) error {
	if reason == "" {
		return nil
	}
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("outbox: mark %s needs split: the needs_split reason is only spaces", beadID)
	}
	split, ok := store.(SplitStore)
	if !ok {
		return fmt.Errorf("outbox: mark %s needs split: the store cannot record a needs_split reason", beadID)
	}
	if err := split.MarkNeedsSplit(beadID, reason); err != nil {
		return fmt.Errorf("outbox: mark %s needs split: %w", beadID, err)
	}
	return nil
}

// MarkReady marks beadID ready to land for r's submission. It refuses, with the
// block unwritten, what Validate refuses and what a hand-built Result can still
// carry: a status other than StatusDone, an empty branch, head or target, and a
// branch or head git would not accept. It refuses one whose tip on origin is not
// the reported head, or that the host's Refusal names, with a ReadyRefusal, and
// one whose tip could not be read with an OriginReadError: only the first is
// final (gt-e1sd0v, gt-k20xw2). The Worker line
// is seat.Worker, never a value from the outbox. The block is written through
// the store's ReadyStore: a store that cannot write it refuses the submission
// rather than dropping it. The Gate line says a sandbox seat checked only that
// changed Go files parse and are gofmt-formatted, running no presubmit.
//
// Apply calls it for its last write, unless the acceptance write failed
// (gt-9k6vnx). A host that recorded an earlier pass as having left the write
// undone calls it to make just that one, with the same refusals and the same
// block (gt-qk3ppr).
func MarkReady(store Store, beadID string, seat Seat, r Result, origin OriginTip) error {
	if err := SubmissionProblem(r.Submission, r.Status); err != nil {
		return fmt.Errorf("outbox: mark %s ready to land: %w", beadID, err)
	}
	if err := submissionOnOrigin(r.Submission, origin); err != nil {
		return fmt.Errorf("outbox: mark %s ready to land: %w", beadID, err)
	}
	ready, ok := store.(ReadyStore)
	if !ok {
		return fmt.Errorf("outbox: mark %s ready to land: the store cannot write a %s block", beadID, land.ReadyNoteMarker)
	}
	note := land.FormatReadyNote(land.Work{
		Branch:    r.Submission.Branch,
		Head:      r.Submission.Head,
		Target:    r.Submission.Target,
		Worker:    seat.Worker,
		Submitted: r.Submission.SubmittedAt,
		Gate:      "sandbox seat: Go parse and format only; presubmit not run",
	})
	if err := ready.MarkReadyToLand(beadID, note); err != nil {
		return fmt.Errorf("outbox: mark %s ready to land: %w", beadID, err)
	}
	return nil
}

// quoteNotes puts every line of a seat's notes under a ">" marker, so no line
// of them starts a block the host writes and reads back (gt-6l1adr). An empty
// line becomes ">".
func quoteNotes(notes string) string {
	lines := strings.Split(notes, "\n")
	for i, line := range lines {
		if line == "" {
			lines[i] = ">"
			continue
		}
		lines[i] = "> " + line
	}
	return strings.Join(lines, "\n")
}

// ticked returns acceptance with the checkbox lines named by ticks ticked.
// ticks are zero-based indexes into the checkbox lines of acceptance, read in
// order by beads.AcceptanceBoxes, which carries each box's own line, so a box
// is always ticked where it sits. Only the " " of a box changes: every other
// byte is kept, and a box that is already ticked is left alone. An index outside
// the list is an error and no text is returned for the acceptance.
func ticked(acceptance string, ticks []int) (string, error) {
	boxes := beads.AcceptanceBoxes(acceptance)
	lines := strings.Split(acceptance, "\n")
	changed := false
	for _, i := range ticks {
		if i < 0 || i >= len(boxes) {
			return "", fmt.Errorf("tick index %d is not one of the %d checkbox lines", i, len(boxes))
		}
		box := boxes[i]
		if box.Checked {
			continue
		}
		line := lines[box.Line]
		lines[box.Line] = line[:box.At+1] + "x" + line[box.At+2:]
		boxes[i].Checked = true
		changed = true
	}
	if !changed {
		return acceptance, nil
	}
	return strings.Join(lines, "\n"), nil
}

// seatAcceptance returns host and the seat's ticks when the replacement differs from host only
// in checkbox marks, else host, no ticks and refused.
func seatAcceptance(host string, r Result) (block string, ticks []int, refused bool) {
	if r.Acceptance == nil {
		return host, r.Ticked, false
	}
	if blankBoxes(strings.TrimSpace(host)) != blankBoxes(strings.TrimSpace(*r.Acceptance)) {
		return host, nil, true
	}
	ticks = r.Ticked
	for i, box := range beads.AcceptanceBoxes(*r.Acceptance) {
		if box.Checked {
			ticks = append(ticks[:len(ticks):len(ticks)], i)
		}
	}
	return host, ticks, false
}

// blankBoxes returns text with every criteria checkbox mark blanked to a space.
func blankBoxes(text string) string {
	lines := strings.Split(text, "\n")
	for _, box := range beads.AcceptanceBoxes(text) {
		if box.Checked {
			lines[box.Line] = lines[box.Line][:box.At+1] + " " + lines[box.Line][box.At+2:]
		}
	}
	return strings.Join(lines, "\n")
}

// replacedCriteria is the entry UncheckedAfterTicks returns for a refused replacement over a block with no unchecked box.
const replacedCriteria = "the result's acceptance changes the criteria, which a seat may not do: they are unchanged, run gt escalate"

// UncheckedAfterTicks returns the trimmed text of each boxed item that is still
// unchecked once the seat's ticks are applied to the block the host read. A
// replacement that changes the criteria is refused and its ticks ignored: it
// returns the host's unchecked boxes or, when there are none, replacedCriteria.
// An index outside the boxes or a block with no box returns nil otherwise. A
// host reads it before marking a submitted bead ready to land.
func UncheckedAfterTicks(acceptance string, r Result) []string {
	block, ticks, refused := seatAcceptance(acceptance, r)
	updated, err := ticked(block, ticks)
	if err != nil {
		return nil
	}
	var unchecked []string
	for _, item := range beads.AcceptanceItems(updated) {
		if item.Boxed && !item.Checked {
			unchecked = append(unchecked, item.Line)
		}
	}
	if refused && len(unchecked) == 0 {
		return []string{replacedCriteria}
	}
	return unchecked
}
