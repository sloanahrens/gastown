package doltserver

import (
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
)

// gatewayGrantLines sends the account count, then the grants only when the
// account exists. A missing account is absent; each failed step is an error
// naming it (gt-mn3goq).
func TestGatewayGrantLines(t *testing.T) {
	t.Parallel()
	const countQuery = "SELECT COUNT(*) FROM mysql.user WHERE user = ? AND host = ?"
	lines := []string{"GRANT USAGE ON *.* TO `bdgw`@`%`", "GRANT ALL PRIVILEGES ON `hq`.* TO `bdgw`@`%`"}
	rows := [][]driver.Value{{lines[0]}, {lines[1]}}
	tests := []struct {
		name          string
		server        *remoteFakeServer
		badCredential bool
		statements    int
		present       bool
		grants        []string
		errStep       string
	}{
		{"no account", &remoteFakeServer{}, false, 1, false, nil, ""},
		{"two grant lines", &remoteFakeServer{accounts: 1, grants: rows}, false, 2, true, lines, ""},
		{"a failed count", &remoteFakeServer{failQuery: "mysql.user", failErr: errors.New("Access denied")}, false, 1, false, nil, "counting"},
		{"a failed grants query", &remoteFakeServer{accounts: 1, failQuery: "SHOW GRANTS", failErr: errors.New("Access denied")}, false, 2, false, nil, "reading the grants"},
		{"a row that cannot be read", &remoteFakeServer{accounts: 1, grants: [][]driver.Value{{nil}}}, false, 2, false, nil, "scanning a grant line"},
		{"a rows error after a line", &remoteFakeServer{accounts: 1, grants: rows[:1], rowsErr: errors.New("connection reset")}, false, 2, false, nil, "reading the grant lines"},
		{"an unreachable server", &remoteFakeServer{openErr: errors.New("dial tcp 10.0.0.5:3307: connection refused")}, false, 0, false, nil, "opening the connection"},
		{"a credential file that cannot be read", &remoteFakeServer{}, true, 0, false, nil, "building the DSN"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, h, townRoot := remoteRigHost(t, tt.server)
			if tt.badCredential {
				writeTownCredential(t, townRoot, "user=gt\npassword=hunter2\nextra=1\n", 0o600)
			}

			present, grants, err := h.gatewayGrantLines(h.DefaultConfig(townRoot))
			if (err != nil) != (tt.errStep != "") || (err != nil && !strings.Contains(err.Error(), tt.errStep)) {
				t.Fatalf("gatewayGrantLines error = %v, want none, or one naming %q", err, tt.errStep)
			}
			if present != tt.present || len(grants) != len(tt.grants) {
				t.Fatalf("gatewayGrantLines = %v, %q; want %v, %q", present, grants, tt.present, tt.grants)
			}
			for i := range grants {
				if grants[i] != tt.grants[i] {
					t.Errorf("grant %d = %q, want %q", i, grants[i], tt.grants[i])
				}
			}

			want := strings.Join([]string{countQuery, GatewayGrantsQuery}[:tt.statements], "\n")
			if got := strings.Join(tt.server.snapshot(), "\n"); got != want {
				t.Errorf("statements = %q, want %q", got, want)
			}
		})
	}
}
