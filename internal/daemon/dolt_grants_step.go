package daemon

import (
	"context"

	"github.com/steveyegge/gastown/internal/attention"
)

// checkDoltGrants is the Dolt grants check's heartbeat step. It reads the
// grants and never changes them, so it is not a lifecycle step: an E-stopped
// town still gets the report.
func (d *Daemon) checkDoltGrants() {
	parent := d.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, doltGrantsCheckBudget)
	defer cancel()
	d.doltGrants.run(ctx, d.clk().Now(), d.logger.Printf)
}

// collectDoltGrants returns the item the Dolt grants check holds.
func (s *attentionSources) collectDoltGrants(context.Context) ([]attention.Item, error) {
	if s.doltGrants == nil {
		return nil, nil
	}
	return s.doltGrants(), nil
}
