package update

import (
	"context"
	"errors"
	"time"
)

// ErrMaintenanceDeferred is what Start returns when it declines to run the cycle.
var ErrMaintenanceDeferred = errors.New("maintenance deferred")

// Outcome words for MaintenanceOutcome.Outcome. Nothing in this package yields MaintenanceTimedOut.
const (
	MaintenanceDone     = "done"
	MaintenanceTimedOut = "timed out"
	MaintenanceDeferred = maintenanceDeferred
	MaintenanceFailed   = maintenanceFailed
)

// MaintenanceSeams is the maintenance cycle as the pre-roll step sees it: Start
// returns with the cycle running or finished and ErrMaintenanceDeferred
// declines it; Now reads the step's clock.
type MaintenanceSeams interface {
	Live() bool
	Due(ctx context.Context) (bool, error)
	Start(ctx context.Context) error
	Running() bool
	Now() time.Time
}

// MaintenanceOutcome is how the step ended: Outcome is one of the Maintenance
// words above and Detail is why, for the daemon's attention item. The roll
// proceeds on every outcome.
type MaintenanceOutcome struct {
	Outcome string
	Detail  string
}
