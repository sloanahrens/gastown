package doltserver

import (
	"database/sql/driver"
	"errors"
	"reflect"
	"testing"
)

// TestUngrantedDatabases covers the grant shapes SHOW GRANTS returns: a
// named database, USAGE alone, every database, and the server's own schemas.
func TestUngrantedDatabases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		databases, grants, want []string
	}{
		{"no line names it", []string{"riga", "gt", "be"}, []string{"GRANT SELECT ON `gt`.* TO `bdgw`@`%`"}, []string{"riga", "be"}},
		{"a `name`.* line grants it", []string{"gt"}, []string{"GRANT SELECT, INSERT ON `gt`.* TO `bdgw`@`%`"}, nil},
		{"USAGE alone grants nothing", []string{"gt"}, []string{"GRANT USAGE ON `gt`.* TO `bdgw`@`%`"}, []string{"gt"}},
		{"*.* with a privilege grants every database", []string{"gt", "riga"}, []string{"GRANT ALL PRIVILEGES ON *.* TO `bdgw`@`%`"}, nil},
		{"the server's schemas are never reported", []string{"information_schema", "mysql", "gt"}, nil, []string{"gt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := UngrantedDatabases(tc.databases, tc.grants); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("UngrantedDatabases(%v, %v) = %v, want %v", tc.databases, tc.grants, got, tc.want)
			}
		})
	}
}

// TestGatewayGrant drives gatewayGrant through the remote fake, row by grant shape.
func TestGatewayGrant(t *testing.T) {
	t.Parallel()
	denied := errors.New("Access denied for user 'gt'@'%'")
	tests := []struct {
		name   string
		server *remoteFakeServer
		want   GatewayGrantState
		cause  error
	}{
		{"no account", &remoteFakeServer{}, GatewayAbsent, nil},
		{"a grant naming the database", &remoteFakeServer{accounts: 1, grants: [][]driver.Value{{"GRANT SELECT, INSERT ON `openexec`.* TO `bdgw`@`%`"}}}, GatewayGranted, nil},
		{"a *.* grant", &remoteFakeServer{accounts: 1, grants: [][]driver.Value{{"GRANT ALL PRIVILEGES ON *.* TO `bdgw`@`%`"}}}, GatewayGranted, nil},
		{"a grant on another database", &remoteFakeServer{accounts: 1, grants: [][]driver.Value{{"GRANT ALL PRIVILEGES ON `hq`.* TO `bdgw`@`%`"}}}, GatewayNotGranted, nil},
		{"USAGE alone", &remoteFakeServer{accounts: 1, grants: [][]driver.Value{{"GRANT USAGE ON *.* TO `bdgw`@`%`"}}}, GatewayNotGranted, nil},
		{"a failed read", &remoteFakeServer{failQuery: "mysql.user", failErr: denied}, GatewayGrantUnknown, denied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, h, townRoot := remoteRigHost(t, tt.server)
			state, err := h.gatewayGrant(h.DefaultConfig(townRoot), "openexec")
			if state != tt.want {
				t.Errorf("gatewayGrant(openexec) = %d, want %d (error %v)", state, tt.want, err)
			}
			if (err != nil) != (tt.cause != nil) || (tt.cause != nil && !errors.Is(err, tt.cause)) {
				t.Errorf("gatewayGrant(openexec) error = %v, want %v", err, tt.cause)
			}
		})
	}
}

// TestGatewayGrantStatement checks the operator's GRANT line for one database,
// and that a name databaseIdentifier refuses gets its error and no statement.
func TestGatewayGrantStatement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, database, want string
		refused              bool
	}{
		{"a good name", "openexec", "GRANT SELECT,INSERT,UPDATE,DELETE,CREATE,ALTER,DROP,INDEX,REFERENCES,EXECUTE ON `openexec`.* TO 'bdgw'@'%';", false},
		{"a name with a backtick", "a`b", "", true},
		{"a name with a semicolon", "hq; DROP DATABASE be", "", true},
		{"an empty name", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := GatewayGrantStatement(tc.database)
			if got != tc.want {
				t.Errorf("GatewayGrantStatement(%q) = %q, want %q", tc.database, got, tc.want)
			}
			if !tc.refused {
				if err != nil {
					t.Errorf("GatewayGrantStatement(%q) error = %v, want nil", tc.database, err)
				}
				return
			}
			_, refusal := databaseIdentifier(tc.database)
			if refusal == nil || err == nil || err.Error() != refusal.Error() {
				t.Errorf("GatewayGrantStatement(%q) error = %v, want databaseIdentifier's refusal %v", tc.database, err, refusal)
			}
		})
	}
}
