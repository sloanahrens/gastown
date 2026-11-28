package landworker

import (
	"regexp"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

// RecordQueue holds the landing records a pass has yet to write: Enqueue adds
// one, Pending lists them, and Remove drops one once it is written or its bead
// already carries it.
type RecordQueue interface {
	Enqueue(land.PendingRecord) error
	Pending() ([]land.PendingRecord, error)
	Remove(land.PendingRecord) error
}

// drainRecordQueue writes the landing records an earlier pass queued because bd
// would not take them, and drops each one its bead already carries. A record
// that still cannot be written waits for a later pass, and one line says how
// many do. Nil skips it (gt-qa5ge8).
func (w *Worker) drainRecordQueue() {
	if w.Records == nil {
		return
	}
	recs, err := w.Records.Pending()
	if err != nil {
		w.logf("reading the landing record queue: %v", err)
	}
	var remain int
	for _, rec := range recs {
		if !w.writeQueuedRecord(rec) {
			remain++
		} else if err := w.Records.Remove(rec); err != nil {
			w.logf("%s: removing a landing record its bead now carries: %v", rec.Bead, err)
			remain++
		}
	}
	if remain > 0 {
		w.logf("landing record queue: %d record(s) still waiting for bd", remain)
	}
}

// writeQueuedRecord writes rec through bd and reports whether the queue may
// drop it: false means bd could not be read or written, so it waits.
func (w *Worker) writeQueuedRecord(rec land.PendingRecord) bool {
	var err error
	switch rec.Kind {
	case land.RecordKindNotes:
		var issue *beads.Issue
		if issue, err = w.Beads.Show(rec.Bead); err == nil && !notesRecordPresent(issue.Notes, rec) {
			err = w.Beads.AppendNotes(rec.Bead, rec.Text)
		}
	case land.RecordKindComment:
		var comments []beads.Comment
		if comments, err = w.Beads.Comments(rec.Bead); err == nil && !land.VerdictCommentQueued(comments, rec) {
			err = w.Beads.AddComment(rec.Bead, rec.Text)
		}
	case land.RecordKindAnnotation:
		var comments []beads.Comment
		if comments, err = w.Beads.Comments(rec.Bead); err == nil && !land.AnnotationQueued(comments, rec) {
			err = w.Beads.AddComment(rec.Bead, rec.Text)
		}
	default:
		return false
	}
	if err != nil {
		w.logf("%s: draining a queued %s record: %v", rec.Bead, rec.Kind, err)
		return false
	}
	return true
}

// notesRecordPresent reports whether notes already carry rec. A new-key entry
// is present when the notes hold its text, so a second, different refusal of
// one kind on one head is still written. An entry queued under the old key,
// "<head> <kind>", is present when the notes carry any rejection block of that
// head and kind, as before the key named its text (gt-qvzun2). Every block is
// read, not the last: a note followed by a newer block is still on the bead.
func notesRecordPresent(notes string, rec land.PendingRecord) bool {
	if oldNotesKey(rec.Key) {
		return slices.ContainsFunc(land.Rejections(notes),
			func(r land.RejectionNote) bool { return r.Head+" "+r.Kind == rec.Key })
	}
	return strings.Contains(notes, rec.Text)
}

// oldNotesKeyRE matches a rejection note's old idempotency key: exactly a
// head, one space and a kind. The newer key adds a digest of the note text as
// a third field (gt-m2sqqq), so it never matches and is judged by its text.
var oldNotesKeyRE = regexp.MustCompile(`^[0-9a-fA-F]+ \S+$`)

// oldNotesKey reports whether key is an old-key rejection note record.
func oldNotesKey(key string) bool { return oldNotesKeyRE.MatchString(key) }
