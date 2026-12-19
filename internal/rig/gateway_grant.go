package rig

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/doltserver"
)

// CheckGatewayGrant returns nil for an absent gateway account or a grant on
// name's database; a lookup error, an unreadable answer or a missing grant is
// refused. A missing grant carries the GRANT statement and `gt rig add` hint; a
// name GatewayGrantStatement refuses is refused with no statement.
func (m *Manager) CheckGatewayGrant(name string) error {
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
		stmt, err := doltserver.GatewayGrantStatement(name)
		if err != nil {
			return fmt.Errorf("the gateway account %s has no grant on database %q: %w", doltserver.GatewayUser, name, err)
		}
		return fmt.Errorf("the gateway account %s has no grant on database %q; run this statement as an account that may grant:\n%s\nthen run `gt rig add` again (the database stays; a second run finds it)", doltserver.GatewayUser, name, stmt)
	}
	return fmt.Errorf("unreadable gateway grant state %d for database %q", state, name)
}
