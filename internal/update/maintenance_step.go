package update

import (
	"context"
	"errors"
	"fmt"
)

// MaintenanceStep advances the pre-roll maintenance one step without waiting.
// It returns waiting true while a cycle runs, with out an outcome only when
// waiting is false; started true skips Due and Start so a duty still due after
// a failed cycle cannot start a second one (gt-e6rea2).
func MaintenanceStep(ctx context.Context, seams MaintenanceSeams, started bool) (out MaintenanceOutcome, waiting bool) {
	if err := ctx.Err(); err != nil {
		return MaintenanceOutcome{Outcome: MaintenanceFailed, Detail: fmt.Sprintf("wait for maintenance: %v", err)}, false
	}
	if started {
		if seams.Running() {
			return MaintenanceOutcome{Detail: "maintenance running"}, true
		}
		return MaintenanceOutcome{Outcome: MaintenanceDone, Detail: "maintenance finished"}, false
	}
	if !seams.Live() {
		return MaintenanceOutcome{Outcome: MaintenanceDone, Detail: "maintenance is not live"}, false
	}
	due, err := seams.Due(ctx)
	if err != nil {
		return MaintenanceOutcome{Outcome: MaintenanceFailed, Detail: fmt.Sprintf("read due maintenance: %v", err)}, false
	}
	if !due {
		return MaintenanceOutcome{Outcome: MaintenanceDone, Detail: "nothing due"}, false
	}
	if err := seams.Start(ctx); err != nil {
		if errors.Is(err, ErrMaintenanceDeferred) {
			return MaintenanceOutcome{Outcome: MaintenanceDeferred, Detail: "the daemon declined"}, false
		}
		return MaintenanceOutcome{Outcome: MaintenanceFailed, Detail: fmt.Sprintf("start maintenance: %v", err)}, false
	}
	if seams.Running() {
		return MaintenanceOutcome{Detail: "maintenance running"}, true
	}
	return MaintenanceOutcome{Outcome: MaintenanceDone, Detail: "maintenance finished"}, false
}
