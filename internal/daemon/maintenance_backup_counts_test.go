package daemon

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"
)

// cf serves archiveFakeConn through sql.OpenDB, with no server.
type cf struct{ s *archiveFakeServer }

func (c cf) Connect(context.Context) (driver.Conn, error) { return archiveFakeConn{c.s}, nil }
func (c cf) Driver() driver.Driver                        { return archiveFakeDriver{c.s} }

func TestDoltBackupCounts(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, db string, server archiveFakeServer, openErr, wantErr bool) {
		t.Parallel()
		d, _ := gcTestDaemon(t)
		d.maint.countsOpenDB = func(string) (*sql.DB, error) {
			if openErr {
				return nil, driver.ErrBadConn
			}
			return sql.OpenDB(cf{s: &server}), nil
		}
		got, err := d.maintenance().backupCounts(context.Background(), d, db)
		if (err != nil) != wantErr {
			t.Fatalf("doltBackupCounts(%q) = %+v, %v; want error=%v", db, got, err, wantErr)
		}
		if err == nil && (got.Issues != 3 || got.Events != 7) {
			t.Errorf("counts = %+v, want issues=3 events=7", got)
		}
		if !wantErr && server.query != "SELECT (SELECT COUNT(*) FROM `hq`.issues), (SELECT COUNT(*) FROM `hq`.events)" {
			t.Errorf("query = %q", server.query)
		}
	}
	ok := archiveFakeServer{columns: []string{"issues", "events"}, rows: [][]driver.Value{{int64(3), int64(7)}}}
	bad := archiveFakeServer{columns: []string{"issues", "events"}, rows: [][]driver.Value{{"x", int64(1)}}}
	t.Run("counts", func(t *testing.T) { run(t, "hq", ok, false, false) })
	t.Run("bad database", func(t *testing.T) { run(t, "../etc", archiveFakeServer{}, false, true) })
	t.Run("open failure", func(t *testing.T) { run(t, "hq", archiveFakeServer{}, true, true) })
	t.Run("query failure", func(t *testing.T) { run(t, "hq", archiveFakeServer{queryErr: driver.ErrBadConn}, false, true) })
	t.Run("no row", func(t *testing.T) { run(t, "hq", archiveFakeServer{}, false, true) })
	t.Run("row read failure", func(t *testing.T) { run(t, "hq", archiveFakeServer{nextErr: driver.ErrBadConn}, false, true) })
	t.Run("scan failure", func(t *testing.T) { run(t, "hq", bad, false, true) })
}
