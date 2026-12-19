package rig

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/doltserver"
)

// checkGatewayGrant accepts an absent account or a grant on name's database, and refuses with the GRANT line to run.
func (m *Manager) checkGatewayGrant(name string) error {
	grant := m.gatewayGrant
	if grant == nil {
		grant = func(name string) (doltserver.GatewayGrantState, error) {
			return doltserver.GatewayGrant(m.townRoot, name)
		}
	}
	state, err := grant(name)
	if err != nil {
		return fmt.Errorf("checking the gateway grant on database %q: %w", name, err)
	}
	if state == doltserver.GatewayAbsent || state == doltserver.GatewayGranted {
		return nil
	}
	if state == doltserver.GatewayNotGranted {
		return fmt.Errorf("the gateway account %s has no grant on database %q; run this statement as an account that may grant:\n%s\nthen run `gt rig add` again (the database stays; a second run finds it)", doltserver.GatewayUser, name, doltserver.GatewayGrantStatement(name))
	}
	return fmt.Errorf("unreadable gateway grant state %d for database %q", state, name)
}
