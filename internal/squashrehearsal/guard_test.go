package squashrehearsal

import (
	"strings"
	"testing"
)

// TestSquashRehearseGuard holds CheckTarget to the refusals that keep a
// rehearsal off the live server: each row changes one field of a valid target.
func TestSquashRehearseGuard(t *testing.T) {
	t.Parallel()
	valid := Target{Addr: "127.0.0.1:3308", Database: "rehearsal_1", Token: "abcdefgh12345678"}
	cases := []struct {
		name    string
		target  Target
		wantErr string
	}{
		{name: "loopback v4", target: valid},
		{name: "loopback v6", target: Target{Addr: "[::1]:3308", Database: valid.Database, Token: valid.Token}},
		{name: "port 65535", target: Target{Addr: "127.0.0.1:65535", Database: valid.Database, Token: valid.Token}},
		{name: "unparseable", target: Target{Addr: "127.0.0.1", Database: valid.Database, Token: valid.Token}, wantErr: "is not host:port"},
		{name: "non-loopback", target: Target{Addr: "10.0.0.1:3308", Database: valid.Database, Token: valid.Token}, wantErr: "is not a loopback address"},
		{name: "signed live port", target: Target{Addr: "127.0.0.1:+3307", Database: valid.Database, Token: valid.Token}, wantErr: "has a port that is not all digits"},
		{name: "negative port", target: Target{Addr: "127.0.0.1:-1", Database: valid.Database, Token: valid.Token}, wantErr: "has a port that is not all digits"},
		{name: "port zero", target: Target{Addr: "127.0.0.1:0", Database: valid.Database, Token: valid.Token}, wantErr: "is not a port from 1 to 65535"},
		{name: "port above 65535", target: Target{Addr: "127.0.0.1:65536", Database: valid.Database, Token: valid.Token}, wantErr: "is not a port from 1 to 65535"},
		{name: "live port", target: Target{Addr: "127.0.0.1:3307", Database: valid.Database, Token: valid.Token}, wantErr: "is the live server's port"},
		{name: "bad database", target: Target{Addr: valid.Addr, Database: "bad name", Token: valid.Token}, wantErr: "is not a database name"},
		{name: "bad token", target: Target{Addr: valid.Addr, Database: valid.Database, Token: "abcdefg!"}, wantErr: "is not 8 to 32"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := CheckTarget(tc.target)
			if (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("CheckTarget(%s) = %v, want error containing %q (empty means nil)", tc.name, err, tc.wantErr)
			}
		})
	}
}
