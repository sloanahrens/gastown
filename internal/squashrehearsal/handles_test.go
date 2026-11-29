package squashrehearsal

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// handleFake is the package's proveFake that refuses statements sent before
// the scratch proof and fails the gc statement when gcErr is set. The handle
// opens as its own connection through handleConnector, which has no Close, so
// a handle is closed once, by its *sql.DB.
type handleFake struct {
	proveFake
	proven bool
	gcErr  error
}

type handleConnector struct{ f *handleFake }

func (c handleConnector) Connect(context.Context) (driver.Conn, error) { return c.f, nil }
func (handleConnector) Driver() driver.Driver                          { return nil }
func (f *handleFake) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	switch {
	case q == "SHOW DATABASES":
		f.proven = true
	case !f.proven:
		return nil, errors.New("statement sent on an unproven handle")
	case q == doltsquash.GCFullStatement && f.gcErr != nil:
		return nil, f.gcErr
	}
	return f.proveFake.QueryContext(ctx, q, args)
}

// TestSquashRehearseHandles holds recordFresh and gcFresh to one new proven
// handle per operation, closed on every path that opened one, with every
// failure returned.
func TestSquashRehearseHandles(t *testing.T) {
	t.Parallel()
	cfg := Config{Target: Target{Addr: "127.0.0.1:3308", Database: "rehearsal_1", Token: proveOrCloseToken}}
	before := doltsquash.Before{Tip: "tip-1"}
	openErr, recordErr, gcErr, closeErr := errors.New("open refused"), errors.New("record refused"), errors.New("gc refused"), errors.New("close refused")
	gc := func(ctx context.Context, c Config, env Env) (doltsquash.Before, error) {
		return doltsquash.Before{}, gcFresh(ctx, c, env)
	}
	cases := []struct {
		name                    string
		run                     func(context.Context, Config, Env) (doltsquash.Before, error)
		open, record, gc, close error
		wantErr, wantTip        string
		wantCloses              int
	}{
		{"record reads over a new proven handle", recordFresh, nil, nil, nil, nil, "", "tip-1", 1},
		{"gc runs over a new proven handle", gc, nil, nil, nil, nil, "", "", 1},
		{"record connect error", recordFresh, openErr, nil, nil, nil, "open refused", "", 0},
		{"gc connect error", gc, openErr, nil, nil, nil, "open refused", "", 0},
		{"record error is returned", recordFresh, nil, recordErr, nil, nil, "record refused", "", 1},
		{"record and close errors are joined", recordFresh, nil, recordErr, nil, closeErr, "record refused\nclose refused", "", 1},
		{"record close error is returned", recordFresh, nil, nil, nil, closeErr, "close refused", "tip-1", 1},
		{"failed gc statement is returned", gc, nil, nil, gcErr, nil, "gc refused", "", 1},
		{"gc and close errors are joined", gc, nil, nil, gcErr, closeErr, "gc refused\nclose refused", "", 1},
		{"gc close error is returned", gc, nil, nil, nil, closeErr, "close refused", "", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opens := 0
			fake := &handleFake{proveFake: proveFake{marked: true, closeErr: tc.close}, gcErr: tc.gc}
			env := Env{Open: func(string) (*sql.DB, error) {
				opens++
				if tc.open != nil {
					return nil, tc.open
				}
				return sql.OpenDB(handleConnector{fake}), nil
			}, Record: func(ctx context.Context, ex doltsquash.Exec) (doltsquash.Before, error) {
				if tc.record != nil {
					return doltsquash.Before{}, tc.record
				}
				if _, err := ex.Exec(ctx, "RECORD"); err != nil {
					return doltsquash.Before{}, err
				}
				return before, nil
			}}
			got, err := tc.run(t.Context(), cfg, env)
			if (err == nil) != (tc.wantErr == "") || (err != nil && err.Error() != tc.wantErr) {
				t.Fatalf("run() error = %v, want %q (empty means nil)", err, tc.wantErr)
			}
			if closes := int(fake.closes.Load()); opens != 1 || closes != tc.wantCloses || got.Tip != tc.wantTip {
				t.Fatalf("opened %d times, closed %d, record tip %q; want 1, %d, %q", opens, closes, got.Tip, tc.wantCloses, tc.wantTip)
			}
		})
	}
}
