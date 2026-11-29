package doltsquash

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

// TestSquashRehearseSQLExec drives SQLExec through a fake driver: a good read,
// a query that fails before it returns a result set, and the two read failures
// a result set can report.
func TestSquashRehearseSQLExec(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		conn driver.Connector
		want Rows
		err  string
	}{
		{"a good read", &scanFake{cols: []string{"name", "note"}, rows: [][]driver.Value{{"one", nil}}},
			Rows{Columns: []string{"name", "note"}, Data: [][]string{{"one", ""}}}, ""},
		{"a failed query", queryFailsFake{err: errors.New("server closed the connection")},
			Rows{}, "server closed the connection"},
		// driver.Value is any at compile time, so the fake can hand back a
		// value the text scanner refuses.
		{"a value that cannot be scanned", &scanFake{cols: []string{"n"}, rows: [][]driver.Value{{struct{}{}}}},
			Rows{}, "unsupported Scan"},
		{"a driver error after the last row", &scanFake{cols: []string{"n"}, rows: [][]driver.Value{{"1"}}, err: io.ErrUnexpectedEOF},
			Rows{}, "unexpected EOF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := sql.OpenDB(tc.conn)
			defer db.Close()
			got, err := (SQLExec{Conn: db}).Exec(context.Background(), "SELECT 1")
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("Exec error = %v, want it to name %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Exec = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// queryFailsFake is a database/sql driver whose one query fails before it
// returns a result set.
type queryFailsFake struct{ err error }

func (f queryFailsFake) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f queryFailsFake) Driver() driver.Driver                        { return f }
func (f queryFailsFake) Open(string) (driver.Conn, error)             { return f, nil }
func (f queryFailsFake) Prepare(string) (driver.Stmt, error)          { return nil, driver.ErrSkip }
func (f queryFailsFake) Close() error                                 { return nil }
func (f queryFailsFake) Begin() (driver.Tx, error)                    { return nil, driver.ErrSkip }
func (f queryFailsFake) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, f.err
}
