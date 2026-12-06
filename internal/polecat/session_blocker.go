package polecat

import "fmt"

// brokenIdleReclaimSessionBlocker answers whether the polecat's tmux session
// blocks reclaiming its seat. It returns "session_state=unverified" when there
// is no tmux probe, "session_state=lookup_error: <err>" when the probe fails,
// "session_state=running" when the session is up, and "" when it is gone.
// removePartialOrphanPolecatDir (manager.go) is its caller.
func (m *Manager) brokenIdleReclaimSessionBlocker(name string) string {
	if m.tmux == nil {
		return "session_state=unverified"
	}
	sessionName := m.sessionName(name)
	running, err := m.tmux.HasSession(sessionName)
	if err != nil {
		return fmt.Sprintf("session_state=lookup_error: %v", err)
	}
	if running {
		return "session_state=running"
	}
	return ""
}
