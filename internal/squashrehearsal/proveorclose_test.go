package squashrehearsal

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
)

const proveOrCloseToken = "abcdefgh12345678"

// proveFake is a fake database/sql server: it lists the marker when marked and counts the handles closed.
type proveFake struct {
	marked   bool
	closeErr error
	closes   atomic.Int64
}
type proveConnector struct{ fake *proveFake }

func (c proveConnector) Connect(context.Context) (driver.Conn, error) { return c.fake, nil }
func (c proveConnector) Driver() driver.Driver                        { return nil }
func (*proveFake) Prepare(string) (driver.Stmt, error)                { return nil, driver.ErrSkip }
func (*proveFake) Begin() (driver.Tx, error)                          { return nil, driver.ErrSkip }
func (f *proveFake) Close() error                                     { f.closes.Add(1); return f.closeErr }
func (f *proveFake) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &proveRows{empty: !f.marked}, nil
}

type proveRows struct{ empty bool }

func (*proveRows) Columns() []string { return []string{"Database"} }
func (*proveRows) Close() error      { return nil }
func (r *proveRows) Next(dest []driver.Value) error {
	if r.empty {
		return io.EOF
	}
	dest[0] = scratchMarker + proveOrCloseToken
	r.empty = true
	return nil
}

func TestSquashRehearseProveOrClose(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		closeErr   error
		want       string
		wantCloses int64
	}{
		{name: "marked server stays open", want: "<nil>"},
		{name: "missing marker closes the handle", want: `prove scratch: no database "squash_scratch_` + proveOrCloseToken + `" on the server`, wantCloses: 1},
		{name: "failed close is returned", closeErr: errors.New("close refused"), want: `prove scratch: no database "squash_scratch_` + proveOrCloseToken + `" on the server` + "\nclose refused", wantCloses: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &proveFake{marked: tc.wantCloses == 0, closeErr: tc.closeErr}
			db := sql.OpenDB(proveConnector{fake})
			defer db.Close()
			err := ProveOrClose(t.Context(), db, proveOrCloseToken)
			got := fmt.Sprint(err)
			if got != tc.want || db.Stats().MaxOpenConnections != 1 || fake.closes.Load() != tc.wantCloses {
				t.Fatalf("ProveOrClose() = %q, want %q; %d max connections, want 1; closed %d times, want %d", got, tc.want, db.Stats().MaxOpenConnections, fake.closes.Load(), tc.wantCloses)
			}
		})
	}
}
