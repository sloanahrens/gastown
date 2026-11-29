package squashrehearsal

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

// TestSquashRehearseConnect holds Connect to its refusal order.
func TestSquashRehearseConnect(t *testing.T) {
	t.Parallel()
	const token = "abcdefgh12345678"
	valid := Target{Addr: "127.0.0.1:3308", Database: "rehearsal_1", Token: token}
	cases := []struct {
		name      string
		target    Target
		marked    bool
		openErr   error
		wantErr   string
		wantOpens int
	}{
		{name: "marked server returns the handle", target: valid, marked: true, wantOpens: 1},
		{name: "refused target never opens", target: Target{Addr: "127.0.0.1:3307", Database: "rehearsal_1", Token: token}, wantErr: `target address "127.0.0.1:3307" is the live server's port`},
		{name: "open error returns no handle", target: valid, openErr: errors.New("dial tcp 127.0.0.1:3308: connection refused"), wantErr: "dial tcp 127.0.0.1:3308: connection refused", wantOpens: 1},
		{name: "missing marker returns nil", target: valid, wantErr: `prove scratch: no database "squash_scratch_` + token + `" on the server`, wantOpens: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &proveFake{marked: tc.marked}
			opens, dialed := 0, ""
			open := func(dsn string) (*sql.DB, error) {
				opens, dialed = opens+1, dsn
				if tc.openErr != nil {
					return nil, tc.openErr
				}
				return sql.OpenDB(proveConnector{fake}), nil
			}
			cfg := Config{Target: tc.target, MaxRuntime: 90 * time.Second}
			db, err := Connect(t.Context(), cfg, open)
			if db != nil {
				defer db.Close()
			}
			if (db != nil) != (tc.wantErr == "") || (err != nil && err.Error() != tc.wantErr) {
				t.Fatalf("Connect() returned handle=%v err=%v; want handle=%v err=%q", db != nil, err, tc.wantErr == "", tc.wantErr)
			}
			if opens != tc.wantOpens || (opens > 0 && dialed != DSN(cfg)) {
				t.Fatalf("opened %d times (dsn %q), want %d (dsn %q)", opens, dialed, tc.wantOpens, DSN(cfg))
			}
		})
	}
}
