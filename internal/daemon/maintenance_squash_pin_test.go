package daemon

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/doltsquash"
)

// TestSquashRunPinsOneConnection drives the real engine over a fake driver that
// drops connection 1's second statement: the run fails with no statement on a
// second connection, and a failed connect errors naming the database alone.
func TestSquashRunPinsOneConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		connectErr error
		wantStmts  []int
		wantErr    string
	}{
		{"a connection dropped mid-run fails the run", nil, []int{2}, ""},
		{"a connect failure names the database", errors.New("no route to the server"), nil, "gt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := squashDueDaemon(t)
			fake := &pinFakeDriver{connectErr: tc.connectErr}
			d.maint.squashOpenDB = func(string) (*sql.DB, error) { return sql.OpenDB(fake), nil }
			if tc.connectErr != nil {
				d.maint.squashRun = func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error) {
					t.Error("the engine was called after the connect failed")
					return doltsquash.RunResult{}, nil
				}
			}
			_, err := d.runSquashDatabase(context.Background(), "gt", squashTestNow,
				&agentconfig.SquashSettings{KeepDays: 14, MaxRuntime: time.Minute})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("runSquashDatabase error = %v, want an error containing %q", err, tc.wantErr)
			}
			if !slices.Equal(fake.stmts, tc.wantStmts) {
				t.Fatalf("statements per connection = %v, want %v", fake.stmts, tc.wantStmts)
			}
		})
	}
}

// pinFakeDriver: connection 1's second statement gets driver.ErrBadConn; later ones are refused.
// first and width are statement 1's rows; zero width keeps main's branch row.
type pinFakeDriver struct {
	connectErr error
	stmts      []int
	conn       int
	first      [][]driver.Value
	width      int
}

func (f *pinFakeDriver) Connect(context.Context) (driver.Conn, error) {
	if f.connectErr != nil {
		return nil, f.connectErr
	}
	f.stmts = append(f.stmts, 0)
	f.conn = len(f.stmts) - 1
	return f, nil
}
func (f *pinFakeDriver) Driver() driver.Driver               { return f }
func (f *pinFakeDriver) Open(string) (driver.Conn, error)    { return nil, errors.New("pin fake: open") }
func (f *pinFakeDriver) Close() error                        { return nil }
func (f *pinFakeDriver) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (f *pinFakeDriver) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (f *pinFakeDriver) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	f.stmts[f.conn]++
	if f.conn > 0 {
		return nil, errors.New("pin fake: second connection")
	}
	if f.stmts[f.conn] > 1 {
		return nil, driver.ErrBadConn
	}
	if f.width == 0 {
		return &squashFakeRows{rows: [][]driver.Value{{"main", "0123456789abcdef0123456789abcdef"}}, width: 2}, nil
	}
	return &squashFakeRows{rows: f.first, width: f.width}, nil
}

// TestSquashRecoverAndRetainPinOneConnection drives recovery and retention over
// the pin fake: a dropped second statement fails with no statement on a second
// connection, and a connect failure names the database alone.
func TestSquashRecoverAndRetainPinOneConnection(t *testing.T) {
	t.Parallel()
	const hash = "0123456789abcdef0123456789abcdef"
	settings := &agentconfig.SquashSettings{KeepDays: 14, Retain: 48 * time.Hour, MaxRuntime: time.Minute}
	for _, fn := range []struct {
		name  string
		first [][]driver.Value
		width int
		call  func(*Daemon) error
	}{
		{"recovery", [][]driver.Value{{"compact-work", hash}, {"main", hash}}, 2,
			func(d *Daemon) error {
				_, err := d.recoverSquashDatabase(context.Background(), "gt", squashTestNow, settings)
				return err
			}},
		{"retention", [][]driver.Value{{"gt"}}, 1,
			func(d *Daemon) error {
				_, err := d.retainSquashDatabase(context.Background(), "gt", squashTestNow, squashTestNow.Add(-72*time.Hour), settings)
				return err
			}},
	} {
		t.Run(fn.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name       string
				connectErr error
				wantStmts  []int
				wantErr    string
			}{
				{"a connection dropped mid-check fails the check", nil, []int{2}, ""},
				{"a connect failure names the database", errors.New("no route to the server"), nil, "gt"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					d, _, _ := squashDueDaemon(t)
					fake := &pinFakeDriver{connectErr: tc.connectErr, first: fn.first, width: fn.width}
					d.maint.squashOpenDB = func(string) (*sql.DB, error) { return sql.OpenDB(fake), nil }
					err := fn.call(d)
					if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
						t.Fatalf("%s error = %v, want an error containing %q", fn.name, err, tc.wantErr)
					}
					if !slices.Equal(fake.stmts, tc.wantStmts) {
						t.Fatalf("statements per connection = %v, want %v", fake.stmts, tc.wantStmts)
					}
				})
			}
		})
	}
}
