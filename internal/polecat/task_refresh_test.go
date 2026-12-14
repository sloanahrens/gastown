package polecat

import (
	"context"
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/session"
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
func refuseTaskCase(t *testing.T, name string, id string, client beads.Client, invalid bool) {
	var calls [][3]string
	m, _ := refreshManager(t, client, refreshHook(session.SandboxTaskRefreshWritten, nil, &calls))
	got, err := m.RefreshTask(t.Context(), "Toast", id)
	if err == nil || errors.Is(err, ErrIssueInvalid) != invalid || len(calls) != 0 {
		t.Errorf("%s: RefreshTask = (%v, %v), %d hook calls; want error ErrIssueInvalid=%v and no call", name, got, err, len(calls), invalid)
	}
}
func TestRefreshTaskRefusesUnusableBead(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	issue := slungBead(t, db, spawnBead())
	refuseTaskCase(t, "unreadable bead", issue.ID, &steeringBeads{Client: db, failShowAt: 1, showErr: errors.New("dolt is unavailable")}, true)
	refuseTaskCase(t, "comments read fails", issue.ID, &steeringBeads{Client: db, commentsErr: errors.New("dolt is unavailable")}, false)
	db.Seed(beads.Issue{ID: issue.ID, Status: string(beads.StatusClosed)})
	refuseTaskCase(t, "terminal bead", issue.ID, db, true)
}
func TestRefreshTaskNilHookWritesNothing(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	m, _ := refreshManager(t, db, nil)
	if got, err := m.RefreshTask(t.Context(), "Toast", slungBead(t, db, spawnBead()).ID); err != nil || got != session.SandboxTaskRefreshNothing {
		t.Errorf("RefreshTask with a nil hook = (%v, %v), want (Nothing, nil)", got, err)
	}
}
