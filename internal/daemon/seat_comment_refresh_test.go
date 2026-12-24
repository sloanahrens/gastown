package daemon

import (
	"errors"
	"io"
	"log"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/session"
)

type seatCommentReader struct {
	comments  []beads.Comment
	reads     int
	failFirst bool
}

func (seatCommentReader) Show(string) (*beads.Issue, error)              { return nil, nil }
func (seatCommentReader) List(beads.ListOptions) ([]*beads.Issue, error) { return nil, nil }
func (r *seatCommentReader) Comments(string) ([]beads.Comment, error) {
	r.reads++
	if r.failFirst && r.reads == 1 {
		return nil, errors.New("read failed")
	}
	return r.comments, nil
}

// A new comment refreshes the seat's TASK.md once, its own comment does not, and a failed read or refresh is retried next tick (gt-tudbcw).
func TestSeatCommentRefresh(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	okAt := start.Add(time.Hour).Format(time.RFC3339)
	for _, tt := range []struct {
		name, author, createdAt      string
		failRead, failRefresh, plain bool
		taskAt                       time.Time
		ticks, want                  int
	}{
		{"new comment refreshes once", "overseer", okAt, false, false, false, time.Time{}, 3, 1},
		{"seat's own comment does not", "gastown/polecats/toast", okAt, false, false, false, start, 2, 0},
		{"failed refresh is retried", "overseer", okAt, false, true, false, start, 3, 2},
		{"failed comment read is retried", "overseer", okAt, true, false, false, start, 2, 1},
		{"unreadable comment time is refused", "overseer", "bad", false, false, false, start, 1, 0},
		{"reader without comments is refused", "overseer", okAt, false, false, true, start, 1, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			var r workBeadReader = &seatCommentReader{comments: []beads.Comment{{ID: "c1", Author: tt.author, CreatedAt: tt.createdAt}}, failFirst: tt.failRead}
			if tt.plain {
				r = quietReader{}
			}
			rec := session.SandboxRecord{Session: "gastown-toast", Rig: "gastown", Polecat: "toast", WorkBead: "gt-work", CreatedAt: start, TaskAt: tt.taskAt}
			if err := session.WriteSandboxRecord(town, rec); err != nil {
				t.Fatal(err)
			}
			calls := 0
			d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0), openWorkBeads: func([]string, time.Duration) workBeadReader { return r }}
			d.escalationCloseRefresh = func(string, string, string) (session.SandboxTaskRefreshResult, error) {
				calls++
				if tt.failRefresh && calls == 1 {
					return session.SandboxTaskRefreshNothing, errors.New("boom")
				}
				return session.SandboxTaskRefreshWritten, nil
			}
			for i := 0; i < tt.ticks; i++ {
				d.refreshSeatComments()
			}
			if calls != tt.want {
				t.Fatalf("after %d ticks: %d refreshes, want %d", tt.ticks, calls, tt.want)
			}
		})
	}
}
