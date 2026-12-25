package daemon

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/promptstamp"
	"github.com/steveyegge/gastown/internal/session"
)

// refreshSeatComments refreshes each live sandbox seat's TASK.md for a comment after its start (TaskAt, or CreatedAt when zero), newer than the last refreshed one and not by the seat; failures log and retry next tick and ended seats drop (gt-tudbcw).
func (d *Daemon) refreshSeatComments() {
	if !d.seatCommentRunning.CompareAndSwap(false, true) {
		return
	}
	defer d.seatCommentRunning.Store(false)
	defer d.recoverPatrolPanic("seat_comments")
	names, err := session.SandboxSessions(d.config.TownRoot)
	if err != nil {
		d.logger.Printf("seat_comments: cannot list sandbox records; will retry")
		return
	}
	if d.seatCommentAt == nil {
		d.seatCommentAt = map[string]time.Time{}
	}
	for _, name := range names {
		rec, ok, err := session.ReadSandboxRecord(d.config.TownRoot, name)
		if err != nil {
			d.logger.Printf("seat_comments: cannot read sandbox record %s; will retry", name)
		} else if ok {
			if err := d.refreshSeatComment(rec); err != nil {
				d.logger.Printf("seat_comments: %s: %s; will retry", rec.Session, err)
			}
		}
	}
	maps.DeleteFunc(d.seatCommentAt, func(seat string, _ time.Time) bool { return !slices.Contains(names, seat) })
}

// refreshSeatComment refreshes rec's TASK.md for a newer comment from another writer (gt-tudbcw).
func (d *Daemon) refreshSeatComment(rec session.SandboxRecord) error {
	if rec.WorkBead != "" {
		start, last := rec.TaskAt, d.seatCommentAt[rec.Session]
		if start.IsZero() {
			start = rec.CreatedAt
		}
		reader, ok := d.workBeads(d.workBeadsEnv(rec.Rig), workBeadReadTimeout).(interface {
			Comments(string) ([]beads.Comment, error)
		})
		if !ok {
			return fmt.Errorf("work-bead reader cannot read comments")
		}
		comments, err := reader.Comments(rec.WorkBead)
		if err != nil {
			return fmt.Errorf("reading comments: %w", err)
		}
		seat := promptstamp.Author(rec.Rig, rec.Polecat)
		var newest time.Time
		for _, c := range comments {
			if c.Author == seat {
				continue
			}
			at, err := time.Parse(time.RFC3339, strings.TrimSpace(c.CreatedAt))
			if err != nil {
				return fmt.Errorf("comment %s created_at: %w", c.ID, err)
			}
			if at.After(start) && at.After(last) && at.After(newest) {
				newest = at
			}
		}
		if !newest.IsZero() {
			res, err := d.escalationCloseRefresh(rec.Rig, rec.Polecat, rec.WorkBead)
			if errors.Is(err, polecat.ErrIssueTerminal) {
				// A closed bead renders no task file, so this comment is final and a retry cannot succeed (gt-9xaaa5).
				d.seatCommentAt[rec.Session] = newest
				d.logger.Printf("seat_comments: %s: bead %s is closed, TASK.md not refreshed", rec.Session, rec.WorkBead)
				return nil
			}
			if err != nil {
				return fmt.Errorf("TASK.md refresh failed: %w", err)
			}
			if res == session.SandboxTaskRefreshNothing {
				return errors.New("TASK.md refresh wrote nothing")
			}
			d.seatCommentAt[rec.Session] = newest
			d.logger.Printf("seat_comments: %s: bead %s: TASK.md refreshed for the comment at %s", rec.Session, rec.WorkBead, newest.Format(time.RFC3339))
		}
	}
	return nil
}
