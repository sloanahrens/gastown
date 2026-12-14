package polecat

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/session"
)

// RefreshTask renders polecat's work bead as a spawn would and hands it to session.SandboxTaskRefresher; an unusable bead or empty text errors, and a nil hook writes nothing.
func (m *SessionManager) RefreshTask(ctx context.Context, polecat, issueID string) (session.SandboxTaskRefreshResult, error) {
	workDir := m.clonePath(polecat)
	issue, err := m.validateIssue(issueID, workDir)
	if err != nil {
		return session.SandboxTaskRefreshNothing, err
	}
	text := m.taskFileFor(issue, workDir)
	if len(text) == 0 {
		return session.SandboxTaskRefreshNothing, fmt.Errorf("refreshing %s: bead %s rendered no task text", polecat, issueID)
	}
	if m.taskRefresher == nil {
		return session.SandboxTaskRefreshNothing, nil
	}
	return m.taskRefresher(ctx, filepath.Dir(m.rig.Path), m.SessionName(polecat), string(text))
}
