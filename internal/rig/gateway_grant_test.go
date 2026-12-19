package rig

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/doltserver"
)

func TestCheckGatewayGrant(t *testing.T) {
	t.Parallel()
	const db = "openexec"
	stmt, err := doltserver.GatewayGrantStatement(db)
	if err != nil {
		t.Fatalf("GatewayGrantStatement(%q) error = %v, want nil", db, err)
	}
	const bad = "a`b"
	_, badErr := doltserver.GatewayGrantStatement(bad)
	if badErr == nil {
		t.Fatalf("GatewayGrantStatement(%q) error = nil, want a refusal", bad)
	}
	cause := errors.New("connection refused")
	type part struct{ what, text string }
	for _, tt := range []struct {
		name, db string
		state    doltserver.GatewayGrantState
		cause    error
		ok       bool
		want     []part
		wraps    error
		unwrap   error
		forbid   string
	}{
		{"not granted", db, doltserver.GatewayNotGranted, nil, false, []part{
			{"database name", db},
			{"gateway account bdgw", doltserver.GatewayUser},
			{"GatewayGrantStatement line", stmt},
			{"gt rig add rerun hint", "run `gt rig add` again"},
		}, nil, nil, ""},
		{"refused name", bad, doltserver.GatewayNotGranted, nil, false, []part{{"database name", bad}}, nil, badErr, "GRANT"},
		{"lookup error", db, doltserver.GatewayGrantUnknown, cause, false, []part{{"database name", db}}, cause, nil, ""},
		{"unreadable state", db, doltserver.GatewayGrantUnknown, nil, false, []part{{"database name", db}}, nil, nil, ""},
		{"granted", db, doltserver.GatewayGranted, nil, true, nil, nil, nil, ""},
		{"absent", db, doltserver.GatewayAbsent, nil, true, nil, nil, nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := (&Manager{gatewayGrant: func(string) (doltserver.GatewayGrantState, error) { return tt.state, tt.cause }}).CheckGatewayGrant(tt.db)
			if tt.ok {
				if err != nil {
					t.Errorf("CheckGatewayGrant(%q) error = %v, want nil", tt.db, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("CheckGatewayGrant(%q) = nil, want an error", tt.db)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w.text) {
					t.Errorf("%s: error %q does not hold %q", w.what, err, w.text)
				}
			}
			if tt.wraps != nil && !errors.Is(err, tt.wraps) {
				t.Errorf("error %v does not wrap %v", err, tt.wraps)
			}
			if tt.unwrap != nil {
				if got := errors.Unwrap(err); got == nil || got.Error() != tt.unwrap.Error() {
					t.Errorf("error %v does not wrap GatewayGrantStatement's error %v", err, tt.unwrap)
				}
			}
			if tt.forbid != "" && strings.Contains(err.Error(), tt.forbid) {
				t.Errorf("error %q holds %q, want none", err, tt.forbid)
			}
		})
	}
}
