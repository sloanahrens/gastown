package doltsquash

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"reflect"
	"strings"
	"testing"
)

// TestSquashRehearseScanRows drives ScanRows through a fake driver: a good read
// with a NULL and each error it returns.
func TestSquashRehearseScanRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fake  *scanFake
		close bool
		err   string
	}{
		{"a good read with a NULL", &scanFake{cols: []string{"name", "note"}, rows: [][]driver.Value{{"one", nil}}}, false, ""},
		{"a closed result set", &scanFake{cols: []string{"n"}, rows: [][]driver.Value{{"1"}}}, true, "Rows are closed"},
		{"a value the scanner refuses", &scanFake{cols: []string{"n"}, rows: [][]driver.Value{{struct{}{}}}}, false, "unsupported Scan"},
		{"a driver error after the last row", &scanFake{cols: []string{"n"}, rows: [][]driver.Value{{"1"}}, err: io.ErrUnexpectedEOF}, false, "unexpected EOF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := sql.OpenDB(tc.fake)
			defer db.Close()
			rows, err := db.QueryContext(context.Background(), "SELECT")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			if tc.close {
				if err := rows.Close(); err != nil {
					t.Fatal(err)
				}
			}
			got, err := ScanRows(rows)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("ScanRows error = %v, want it to name %q", err, tc.err)
				}
			} else if err != nil {
				t.Fatalf("ScanRows: %v", err)
			} else if want := (Rows{Columns: []string{"name", "note"}, Data: [][]string{{"one", ""}}}); !reflect.DeepEqual(got, want) {
				t.Errorf("ScanRows = %+v, want %+v", got, want)
			}
		})
	}
}

// scanFake is a database/sql driver whose one query answers fixed rows, then err.
type scanFake struct {
	cols []string
	rows [][]driver.Value
	err  error
	n    int
}

func (f *scanFake) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *scanFake) Driver() driver.Driver                        { return f }
func (f *scanFake) Open(string) (driver.Conn, error)             { return f, nil }
func (f *scanFake) Prepare(string) (driver.Stmt, error)          { return nil, driver.ErrSkip }
func (f *scanFake) Close() error                                 { return nil }
func (f *scanFake) Begin() (driver.Tx, error)                    { return nil, driver.ErrSkip }
func (f *scanFake) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return f, nil
}
func (f *scanFake) Columns() []string { return f.cols }
func (f *scanFake) Next(dest []driver.Value) error {
	if f.n < len(f.rows) {
		f.n += copy(dest, f.rows[f.n])
		return nil
	}
	if f.err != nil {
		return f.err
	}
	return io.EOF
}
