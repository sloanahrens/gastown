package polecat

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/session"
)

// RefreshTask renders polecat's work bead as a spawn would and hands it to session.SandboxTaskRefresher; an unusable bead or empty text errors, and a nil hook writes nothing. A seat with a sandbox record gets the comments written since the seat started; a record that cannot be read errors and writes nothing (gt-sodcn5).
func (m *SessionManager) RefreshTask(ctx context.Context, polecat, issueID string) (session.SandboxTaskRefreshResult, error) {
	workDir := m.clonePath(polecat)
	issue, err := m.validateIssue(issueID, workDir)
	if err != nil {
		return session.SandboxTaskRefreshNothing, err
	}
	townRoot, sessionName := filepath.Dir(m.rig.Path), m.SessionName(polecat)
	rec, ok, err := session.ReadSandboxRecord(townRoot, sessionName)
	if err != nil {
		return session.SandboxTaskRefreshNothing, fmt.Errorf("refreshing %s: reading its sandbox record: %w", polecat, err)
	}
	var text []byte
	if ok {
		// A record written before TaskAt existed starts at CreatedAt.
		start := rec.TaskAt
		if start.IsZero() {
			start = rec.CreatedAt
		}
		text = m.taskFileSince(issue, workDir, start)
	} else {
		text = m.taskFileFor(issue, workDir)
	}
	if len(text) == 0 {
		return session.SandboxTaskRefreshNothing, fmt.Errorf("refreshing %s: bead %s rendered no task text", polecat, issueID)
	}
	if m.taskRefresher == nil {
		return session.SandboxTaskRefreshNothing, nil
	}
	return m.taskRefresher(ctx, townRoot, sessionName, string(text))
}
