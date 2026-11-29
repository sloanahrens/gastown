package cmd

import (
	"errors"

	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/tmux"
)

// recordRoleLister is a sessionLister that answers a sandboxed seat's GT_ROLE
// from its sandbox record when the read through the sandbox fails for any
// reason but the session being gone, as every read does in a container with no
// openshell gateway (the dashboard). Every other read is the wrapped lister's.
type recordRoleLister struct {
	sessionLister
	townRoot string
}

// GetEnvironment answers GT_ROLE from the seat's sandbox record when the
// wrapped read fails with an error other than tmux.ErrSessionNotFound and the
// record names a role. A read that fails because the session is gone, names
// another key, succeeds, or has no record to answer from is the wrapped read's.
func (l recordRoleLister) GetEnvironment(name, key string) (string, error) {
	value, err := l.sessionLister.GetEnvironment(name, key)
	if key != "GT_ROLE" || err == nil || errors.Is(err, tmux.ErrSessionNotFound) {
		return value, err
	}
	if role, ok := session.SandboxRole(l.townRoot, name); ok {
		return role, nil
	}
	return value, err
}
