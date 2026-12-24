package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/notify"
)

// handBackKind compares a refused submission with the last hand-back for its bead and boxes.
type handBackKind int

const (
	handBackFirst handBackKind = iota
	handBackSameSubmission
	handBackLaterSubmission
)

// handBackRecord keeps the submission last handed back per bead and box list in
// one file under the town runtime, so a restarted daemon reads it. An unreadable
// or unparseable file is an error, never an empty record.
type handBackRecord struct {
	path  string
	write func(path string, v any) error
}

// handBackMu is held by handBackRefusal from classify to the last write. Each
// pass opens its own record, so the lock is shared by the process, not kept on
// the record; the record's methods do not lock.
var handBackMu sync.Mutex

func newHandBackRecord(path string) *handBackRecord {
	return &handBackRecord{path: path, write: func(p string, v any) error {
		return atomicfile.WriteJSONWithPerm(p, v, 0o600)
	}}
}

// handBackKey keys an entry by bead and box list; %q keeps two lists from sharing a key.
func handBackKey(bead string, boxes []string) string {
	return fmt.Sprintf("%q", append([]string{bead}, boxes...))
}

// handBackSubmissionID identifies one submission by its head and submitted_at.
func handBackSubmissionID(head string, submittedAt time.Time) string {
	return head + "@" + submittedAt.UTC().Format(time.RFC3339Nano)
}

func (r *handBackRecord) load() (map[string]string, error) {
	body, err := os.ReadFile(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the hand-back record %s: %w", r.path, err)
	}
	var entries map[string]string
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, fmt.Errorf("the hand-back record %s does not parse: %w", r.path, err)
	}
	if entries == nil {
		return nil, fmt.Errorf("the hand-back record %s holds no object", r.path)
	}
	return entries, nil
}

// classify says how the submission (head, submittedAt) of bead, refused for boxes, compares with the last hand-back.
func (r *handBackRecord) classify(bead string, boxes []string, head string, submittedAt time.Time) (handBackKind, error) {
	entries, err := r.load()
	if err != nil {
		return handBackFirst, err
	}
	last, ok := entries[handBackKey(bead, boxes)]
	switch {
	case !ok:
		return handBackFirst, nil
	case last == handBackSubmissionID(head, submittedAt):
		return handBackSameSubmission, nil
	}
	return handBackLaterSubmission, nil
}

// record stores the submission as handed back for bead and boxes. A failed read or write is returned.
func (r *handBackRecord) record(bead string, boxes []string, head string, submittedAt time.Time) error {
	return r.update(func(entries map[string]string) {
		entries[handBackKey(bead, boxes)] = handBackSubmissionID(head, submittedAt)
	})
}

// forget removes the entry of bead and boxes, so a hand-back that did not happen is not remembered. A failed read or write is returned.
func (r *handBackRecord) forget(bead string, boxes []string) error {
	return r.update(func(entries map[string]string) {
		delete(entries, handBackKey(bead, boxes))
	})
}

// update applies change to the entries and writes them back. A failed read or write is returned.
func (r *handBackRecord) update(change func(entries map[string]string)) error {
	entries, err := r.load()
	if err != nil {
		return err
	}
	change(entries)
	if err := r.write(r.path, entries); err != nil {
		return fmt.Errorf("writing the hand-back record %s: %w", r.path, err)
	}
	return nil
}

// handBackNotice logs the hand-back in one line, then comments on the bead why. A failed comment is returned.
func handBackNotice(logger *log.Logger, comment func(beadID, text string) error, bead string, boxes []string) error {
	why := strings.Join(boxes, "; ")
	logger.Printf("seat hand-back: handed %s back to its seat: %d unchecked box(es): %s", bead, len(boxes), why)
	if err := comment(bead, "daemon handed this bead back to its seat: the submission was refused for unchecked boxes: "+why); err != nil {
		return fmt.Errorf("commenting the hand-back on %s: %w", bead, err)
	}
	return nil
}

// handBackEscalation files the hand-back of bead as a low escalation raised as
// actor, the seat's address, and closes it at once with a reason naming the
// hand-back; an open one is closed, not filed twice; a failed call is returned.
func (h *patrolScanHost) handBackEscalation(beadID, actor, refusal string) error {
	bd := h.recoveryBeads()
	fingerprint := notify.FingerprintLabel(seatEscalationKey(beadID, refusal))
	open, err := beads.ListEscalationsByFingerprint(bd, fingerprint)
	if err != nil {
		return fmt.Errorf("looking for the bead's open hand-back escalation: %w", err)
	}
	ids := make([]string, 0, len(open))
	for _, issue := range open {
		ids = append(ids, issue.ID)
	}
	if len(ids) == 0 {
		issue, err := beads.CreateEscalationBead(bd, seatEscalationHeadline(refusal), &beads.EscalationFields{
			Severity:    config.SeverityLow,
			Reason:      refusal,
			Source:      seatEscalationSource,
			EscalatedBy: actor,
			EscalatedAt: h.d.clk().Now().UTC().Format(time.RFC3339),
			RelatedBead: beadID,
			Fingerprint: fingerprint,
		})
		if err != nil {
			return fmt.Errorf("filing the hand-back escalation for %s: %w", beadID, err)
		}
		ids = append(ids, issue.ID)
	}
	reason := "hand-back of " + beadID + ": the daemon handed the bead back to its seat"
	for _, id := range ids {
		if err := beads.CloseEscalation(bd, id, "daemon", reason); err != nil {
			return fmt.Errorf("closing the hand-back escalation %s: %w", id, err)
		}
	}
	return nil
}
