package squashrehearsal

import (
	"context"
	"fmt"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// lockDatabase is the database the run marker holds on the scratch server.
const lockDatabase = "squash_rehearsal_lock"

// ServerMarker is doltsquash.Marker as a database on the scratch server.
// Ctx is required: Hold and Release send through it.
// A run that dies between Hold and Release leaves squash_rehearsal_lock on
// the scratch server for a person to drop.
type ServerMarker struct {
	Ctx  context.Context
	Exec doltsquash.Exec
	held bool // Hold created the database, so Release may drop it.
}

// Hold creates the lock database; a second run's CREATE fails on the server.
func (m *ServerMarker) Hold() error {
	if _, err := m.Exec.Exec(m.Ctx, "CREATE DATABASE "+lockDatabase); err != nil {
		return fmt.Errorf("run marker %s: another run holds it or it could not be created: %w", lockDatabase, err)
	}
	m.held = true
	return nil
}

// Release drops the lock database, even after Ctx is canceled.
func (m *ServerMarker) Release() error {
	if !m.held {
		return nil
	}
	if _, err := m.Exec.Exec(context.WithoutCancel(m.Ctx), "DROP DATABASE "+lockDatabase); err != nil {
		return fmt.Errorf("run marker %s: dropping it: %w", lockDatabase, err)
	}
	m.held = false
	return nil
}
