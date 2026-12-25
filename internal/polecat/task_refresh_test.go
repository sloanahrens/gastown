package polecat

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/taskfile"
)

func refreshHook(result session.SandboxTaskRefreshResult, err error, calls *[][3]string) func(context.Context, string, string, string) (session.SandboxTaskRefreshResult, error) {
	return func(_ context.Context, townRoot, sessionName, text string) (session.SandboxTaskRefreshResult, error) {
		*calls = append(*calls, [3]string{townRoot, sessionName, text})
		return result, err
	}
}
func refreshManager(t *testing.T, db beads.Client, hook func(context.Context, string, string, string) (session.SandboxTaskRefreshResult, error)) (*SessionManager, string) {
	town := t.TempDir()
	return &SessionManager{rig: &rig.Rig{Name: "gastown", Path: town + "/gastown"}, beadsAt: func(string) beads.Client { return db }, taskRefresher: hook, warn: func(string, ...any) {}}, town
}
func TestRefreshTaskHandsHookTheCurrentTaskText(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	issue := slungBead(t, db, beads.CreateOptions{Title: "t", Description: "d", Acceptance: "## Acceptance\n\n- [ ] old box"})
	preparedSpawnSpec(t, launchForTaskFile(t, db, issue.ID))
	db.Seed(beads.Issue{ID: issue.ID, Title: "t", Description: "d", AcceptanceCriteria: "## Acceptance\n\n- [x] new box"})
	var calls [][3]string
	m, town := refreshManager(t, db, refreshHook(session.SandboxTaskRefreshBoxesChanged, errors.New("write refused"), &calls))
	got, err := m.RefreshTask(t.Context(), "Toast", issue.ID)
	want := [3]string{town, m.SessionName("Toast"), string(preparedSpawnSpec(t, launchForTaskFile(t, db, issue.ID)).TaskFile)}
	if got != session.SandboxTaskRefreshBoxesChanged || err == nil || len(calls) != 1 || calls[0] != want {
		t.Fatalf("RefreshTask = (%v, %v), calls %v; want BoxesChanged, the hook error, and %v", got, err, calls, want)
	}
}
func refuseTaskCase(t *testing.T, name string, id string, client beads.Client, invalid, terminal bool) {
	var calls [][3]string
	m, _ := refreshManager(t, client, refreshHook(session.SandboxTaskRefreshWritten, nil, &calls))
	got, err := m.RefreshTask(t.Context(), "Toast", id)
	if err == nil || errors.Is(err, ErrIssueInvalid) != invalid || errors.Is(err, ErrIssueTerminal) != terminal || len(calls) != 0 {
		t.Errorf("%s: RefreshTask = (%v, %v), %d hook calls; want ErrIssueInvalid=%v, ErrIssueTerminal=%v, and no call", name, got, err, len(calls), invalid, terminal)
	}
}
func TestRefreshTaskRefusesUnusableBead(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	issue := slungBead(t, db, spawnBead())
	refuseTaskCase(t, "unreadable bead", issue.ID, &steeringBeads{Client: db, failShowAt: 1, showErr: errors.New("dolt is unavailable")}, true, false)
	refuseTaskCase(t, "comments read fails", issue.ID, &steeringBeads{Client: db, commentsErr: errors.New("dolt is unavailable")}, false, false)
	db.Seed(beads.Issue{ID: issue.ID, Status: string(beads.StatusClosed)})
	refuseTaskCase(t, "terminal bead", issue.ID, db, true, true)
}
func TestRefreshTaskNilHookWritesNothing(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	m, _ := refreshManager(t, db, nil)
	if got, err := m.RefreshTask(t.Context(), "Toast", slungBead(t, db, spawnBead()).ID); err != nil || got != session.SandboxTaskRefreshNothing {
		t.Errorf("RefreshTask with a nil hook = (%v, %v), want (Nothing, nil)", got, err)
	}
}

// sinceSeatStart refreshes seat Toast's TASK.md with record as its sandbox record
// (nil for none) and returns the new-comments section the hook was handed.
func sinceSeatStart(t *testing.T, record *session.SandboxRecord) (string, bool) {
	t.Helper()
	db := beadsfake.New()
	issue := slungBead(t, db, spawnBead())
	var calls [][3]string
	m, town := refreshManager(t, db, refreshHook(session.SandboxTaskRefreshWritten, nil, &calls))
	m.beadsAt = func(string) beads.Client {
		return &steeringBeads{Client: db, comments: []beads.Comment{
			{Author: "overseer", Text: "before the seat", CreatedAt: "2026-12-24T00:30:00Z"},
			{Author: "overseer", Text: "between TaskAt and CreatedAt", CreatedAt: "2026-12-24T01:30:00Z"},
		}}
	}
	if record != nil {
		record.Session, record.Rig, record.Polecat = m.SessionName("Toast"), "gastown", "Toast"
		if err := session.WriteSandboxRecord(town, *record); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.RefreshTask(t.Context(), "Toast", issue.ID); err != nil || len(calls) != 1 {
		t.Fatalf("RefreshTask = %v with %d hook calls; want one call and no error", err, len(calls))
	}
	return taskfile.NewComments(calls[0][2])
}

// The section starts at the record's TaskAt, or at its CreatedAt when it has no
// TaskAt, and a seat with no record gets no section (gt-sodcn5).
func TestRefreshTaskNamesTheCommentsSinceTheSeatStarted(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC)
	section, ok := sinceSeatStart(t, &session.SandboxRecord{TaskAt: time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC), CreatedAt: created})
	if !ok || !strings.Contains(section, "between TaskAt and CreatedAt") || strings.Contains(section, "before the seat") {
		t.Errorf("with TaskAt, new-comments section = %q, %v; want the comment after TaskAt, not the one before", section, ok)
	}
	if section, _ := sinceSeatStart(t, &session.SandboxRecord{CreatedAt: created}); strings.Contains(section, "between TaskAt and CreatedAt") {
		t.Errorf("without TaskAt, new-comments section = %q; want the comment before CreatedAt left out", section)
	}
	if section, ok := sinceSeatStart(t, nil); ok {
		t.Errorf("with no sandbox record, new-comments section = %q; want none", section)
	}
}
func TestRefreshTaskRefusesAnUnreadableRecord(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	issue := slungBead(t, db, spawnBead())
	var calls [][3]string
	m, town := refreshManager(t, db, refreshHook(session.SandboxTaskRefreshWritten, nil, &calls))
	if err := os.MkdirAll(session.SandboxRegistryDir(town), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(session.SandboxRegistryDir(town), m.SessionName("Toast")+".json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := m.RefreshTask(t.Context(), "Toast", issue.ID); err == nil || got != session.SandboxTaskRefreshNothing || len(calls) != 0 {
		t.Errorf("RefreshTask = (%v, %v) with %d hook calls; want Nothing, an error, and no call", got, err, len(calls))
	}
}
