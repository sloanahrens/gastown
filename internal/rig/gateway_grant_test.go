package rig

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/doltserver"
)

func TestCheckGatewayGrant(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		state doltserver.GatewayGrantState
		cause error
	}{
		{"not granted", doltserver.GatewayNotGranted, nil},
		{"call error", doltserver.GatewayGrantUnknown, errors.New("denied")},
		{"granted", doltserver.GatewayGranted, nil},
		{"absent", doltserver.GatewayAbsent, nil},
		{"unreadable state", doltserver.GatewayGrantUnknown, nil},
	} {
		err := (&Manager{gatewayGrant: func(string) (doltserver.GatewayGrantState, error) { return tt.state, tt.cause }}).checkGatewayGrant("openexec")
		ok := (err != nil) == (tt.state != doltserver.GatewayGranted && tt.state != doltserver.GatewayAbsent) && (err == nil || strings.Contains(err.Error(), "openexec") && (tt.state != doltserver.GatewayNotGranted || strings.Contains(err.Error(), doltserver.GatewayGrantStatement("openexec"))) && (tt.cause == nil || errors.Is(err, tt.cause)) && (tt.state != doltserver.GatewayGrantUnknown || tt.cause != nil || strings.Contains(err.Error(), "unreadable")))
		if !ok {
			t.Errorf("%s: checkGatewayGrant(openexec) = %v (state %d, cause %v), want an error naming openexec, the statement or wrapped cause as the row requires", tt.name, err, tt.state, tt.cause)
		}
	}
}
