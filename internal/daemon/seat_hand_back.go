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
	mu    sync.Mutex
}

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
	r.mu.Lock()
	defer r.mu.Unlock()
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
	r.mu.Lock()
	defer r.mu.Unlock()
	entries, err := r.load()
	if err != nil {
		return err
	}
	entries[handBackKey(bead, boxes)] = handBackSubmissionID(head, submittedAt)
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
