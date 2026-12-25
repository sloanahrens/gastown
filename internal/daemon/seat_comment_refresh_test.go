package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/polecat"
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

// A delivery logs one line naming the seat, bead and newest comment's time, and a
// failed refresh logs its error on the retry line (gt-o30ezq).
func TestSeatCommentRefreshLogsEachDelivery(t *testing.T) {
	t.Parallel()
	reader := &seatCommentReader{comments: []beads.Comment{{ID: "c1", Author: "overseer", CreatedAt: "2026-01-02T04:04:00Z"}}}
	town := t.TempDir()
	if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: "gastown-toast", Rig: "gastown", Polecat: "toast", WorkBead: "gt-work", CreatedAt: time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	fail := false
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0), openWorkBeads: func([]string, time.Duration) workBeadReader { return reader }}
	d.escalationCloseRefresh = func(string, string, string) (session.SandboxTaskRefreshResult, error) {
		if fail {
			return session.SandboxTaskRefreshNothing, errors.New("boom")
		}
		return session.SandboxTaskRefreshWritten, nil
	}
	d.refreshSeatComments()
	d.refreshSeatComments()
	reader.comments = append(reader.comments, beads.Comment{ID: "c2", Author: "overseer", CreatedAt: "2026-01-02T05:04:00Z"})
	fail = true
	d.refreshSeatComments()
	fail = false
	d.refreshSeatComments()
	const want = "seat_comments: gastown-toast: bead gt-work: TASK.md refreshed for the comment at 2026-01-02T04:04:00Z\n" +
		"seat_comments: gastown-toast: TASK.md refresh failed: boom; will retry\n" +
		"seat_comments: gastown-toast: bead gt-work: TASK.md refreshed for the comment at 2026-01-02T05:04:00Z\n"
	if got := logs.String(); got != want {
		t.Errorf("daemon log = %q; want one line per delivery and the refresh error on the retry line:\n%q", got, want)
	}
}

// A comment on a closed bead logs one line and records the comment as handled;
// a newer comment is judged again (gt-9xaaa5).
func TestSeatCommentRefreshClosedBeadStopsRetrying(t *testing.T) {
	t.Parallel()
	reader := &seatCommentReader{comments: []beads.Comment{{ID: "c1", Author: "overseer", CreatedAt: "2026-01-02T04:04:00Z"}}}
	town := t.TempDir()
	if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: "gastown-toast", Rig: "gastown", Polecat: "toast", WorkBead: "gt-work", CreatedAt: time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	calls := 0
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0), openWorkBeads: func([]string, time.Duration) workBeadReader { return reader }}
	d.escalationCloseRefresh = func(string, string, string) (session.SandboxTaskRefreshResult, error) {
		calls++
		return session.SandboxTaskRefreshNothing, fmt.Errorf("refresh: %w", polecat.ErrIssueTerminal)
	}
	for i := 0; i < 3; i++ {
		d.refreshSeatComments()
	}
	const closed = "seat_comments: gastown-toast: bead gt-work is closed, TASK.md not refreshed\n"
	if calls != 1 || logs.String() != closed {
		t.Fatalf("after three ticks: %d refreshes, log %q; want 1 and %q", calls, logs.String(), closed)
	}
	reader.comments = append(reader.comments, beads.Comment{ID: "c2", Author: "overseer", CreatedAt: "2026-01-02T05:04:00Z"})
	d.refreshSeatComments()
	if calls != 2 || logs.String() != closed+closed {
		t.Errorf("after a newer comment: %d refreshes, log %q; want 2 and the closed line twice", calls, logs.String())
	}
}

// A refresh that reports nothing written logs no delivery line for that tick, names
// the failure on the retry line, and the next tick tries again (gt-o30ezq).
func TestSeatCommentRefreshNothingWrittenRetries(t *testing.T) {
	t.Parallel()
	reader := &seatCommentReader{comments: []beads.Comment{{ID: "c1", Author: "overseer", CreatedAt: "2026-01-02T04:04:00Z"}}}
	town := t.TempDir()
	if err := session.WriteSandboxRecord(town, session.SandboxRecord{Session: "gastown-toast", Rig: "gastown", Polecat: "toast", WorkBead: "gt-work", CreatedAt: time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	calls := 0
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0), openWorkBeads: func([]string, time.Duration) workBeadReader { return reader }}
	d.escalationCloseRefresh = func(string, string, string) (session.SandboxTaskRefreshResult, error) {
		calls++
		if calls == 1 {
			return session.SandboxTaskRefreshNothing, nil
		}
		return session.SandboxTaskRefreshWritten, nil
	}
	d.refreshSeatComments()
	if calls != 1 {
		t.Fatalf("after the first tick: %d refreshes, want 1", calls)
	}
	if got, want := logs.String(), "seat_comments: gastown-toast: TASK.md refresh wrote nothing; will retry\n"; got != want {
		t.Fatalf("first tick log = %q; want %q", got, want)
	}
	d.refreshSeatComments()
	if calls != 2 {
		t.Fatalf("after the second tick: %d refreshes, want 2", calls)
	}
	const want = "seat_comments: gastown-toast: TASK.md refresh wrote nothing; will retry\n" +
		"seat_comments: gastown-toast: bead gt-work: TASK.md refreshed for the comment at 2026-01-02T04:04:00Z\n"
	if got := logs.String(); got != want {
		t.Errorf("daemon log = %q; want no delivery line on the nothing-written tick:\n%q", got, want)
	}
}
