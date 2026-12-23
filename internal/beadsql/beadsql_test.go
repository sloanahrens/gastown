package beadsql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
)

// fakeServer answers the schema-level read and records every statement that
// reaches it.
type fakeServer struct {
	level    any   // value of MAX(version); nil for an empty table
	levelErr error // error for the schema-level read
	// queryErr and execErr fail every query after the schema-level read and
	// every exec; rowsAffectedErr fails only the exec's row count.
	queryErr        error
	execErr         error
	execRows        int64
	rowsAffectedErr error
	mu              sync.Mutex
	seen            []string
}

func (s *fakeServer) Connect(context.Context) (driver.Conn, error) { return fakeConn{s}, nil }
func (s *fakeServer) Driver() driver.Driver                        { return fakeDriver{s} }

func (s *fakeServer) statements() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.seen...)
}

type fakeDriver struct{ s *fakeServer }

func (d fakeDriver) Open(string) (driver.Conn, error) { return fakeConn(d), nil }

type fakeConn struct{ s *fakeServer }

func (c fakeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("prepare unsupported") }
func (c fakeConn) Close() error                        { return nil }
func (c fakeConn) Begin() (driver.Tx, error)           { return nil, errors.New("tx unsupported") }

func (c fakeConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.s.mu.Lock()
	c.s.seen = append(c.s.seen, query)
	c.s.mu.Unlock()
	if query == SchemaLevelQuery {
		if c.s.levelErr != nil {
			return nil, c.s.levelErr
		}
		return &fakeRows{cols: []string{"version"}, rows: [][]driver.Value{{c.s.level}}}, nil
	}
	if c.s.queryErr != nil {
		return nil, c.s.queryErr
	}
	return &fakeRows{cols: []string{"n"}, rows: [][]driver.Value{{int64(7)}}}, nil
}

func (c fakeConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.s.mu.Lock()
	c.s.seen = append(c.s.seen, query)
	c.s.mu.Unlock()
	if c.s.execErr != nil {
		return nil, c.s.execErr
	}
	return fakeResult{rows: c.s.execRows, err: c.s.rowsAffectedErr}, nil
}

// fakeResult is an exec's result, with a row count that may fail.
type fakeResult struct {
	rows int64
	err  error
}

func (r fakeResult) LastInsertId() (int64, error) { return 0, nil }
func (r fakeResult) RowsAffected() (int64, error) { return r.rows, r.err }

type fakeRows struct {
	cols []string
	rows [][]driver.Value
}

func (r *fakeRows) Columns() []string { return r.cols }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

func open(t *testing.T, s *fakeServer) (*DB, error) {
	t.Helper()
	return New(context.Background(), sql.OpenDB(s), "hq")
}

func TestNewAcceptsTheDeclaredLevel(t *testing.T) {
	t.Parallel()
	s := &fakeServer{level: int64(SchemaVersion)}
	db, err := open(t, s)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM issues").Scan(&n); err != nil || n != 7 {
		t.Fatalf("read = %d, %v", n, err)
	}
	if db.Name() != "hq" {
		t.Fatalf("Name = %q", db.Name())
	}
}

// TestPreRollGuardSchemaVersionRefusesADatabaseAt66 pins the schema level at
// 67 ahead of the migration window and shows the refusal a database still at
// 66 meets: the pre-roll pair carries bd at 67 before any database has
// migrated (gt-tgje6t, gt-jgsmoj).
func TestPreRollGuardSchemaVersionRefusesADatabaseAt66(t *testing.T) {
	t.Parallel()
	if SchemaVersion != 67 {
		t.Fatalf("SchemaVersion = %d, want 67", SchemaVersion)
	}
	_, err := open(t, &fakeServer{level: int64(66)})
	var mismatch *SchemaMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("New over a database at 66: err = %v, want *SchemaMismatchError", err)
	}
	if mismatch.Found != 66 {
		t.Errorf("Found = %d, want 66", mismatch.Found)
	}
	for _, want := range []string{"at bd schema 66", "written for 67", "beadsql.SchemaVersion"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal lacks %q: %v", want, err)
		}
	}
}

func TestNewRefusesAnyOtherLevel(t *testing.T) {
	t.Parallel()
	for _, level := range []any{int64(SchemaVersion + 1), int64(SchemaVersion - 1), nil} {
		s := &fakeServer{level: level}
		_, err := open(t, s)
		var mismatch *SchemaMismatchError
		if !errors.As(err, &mismatch) {
			t.Fatalf("level %v: err = %v, want *SchemaMismatchError", level, err)
		}
		msg := err.Error()
		if strings.Contains(msg, "\n") || !strings.Contains(msg, `"hq"`) || !strings.Contains(msg, "beadsql.SchemaVersion") {
			t.Errorf("refusal is not one line naming the database and the fix: %q", msg)
		}
		if got := s.statements(); len(got) != 1 {
			t.Errorf("level %v: statements after refusal = %v, want only the level read", level, got)
		}
	}
}

func TestNewNamesANonBeadsDatabase(t *testing.T) {
	t.Parallel()
	_, err := open(t, &fakeServer{levelErr: errors.New("Error 1146 (HY000): table not found: schema_migrations")})
	if !errors.Is(err, ErrNotBeads) {
		t.Fatalf("err = %v, want ErrNotBeads", err)
	}
	_, err = open(t, &fakeServer{levelErr: errors.New("connection refused")})
	if err == nil || errors.Is(err, ErrNotBeads) {
		t.Fatalf("a failed read must be an error and not ErrNotBeads: %v", err)
	}
}

func TestDBRefusesWritesBeforeTheServer(t *testing.T) {
	t.Parallel()
	s := &fakeServer{level: int64(SchemaVersion)}
	db, err := open(t, s)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if _, err := db.QueryContext(ctx, "UPDATE issues SET status = 'closed'"); !errors.Is(err, ErrNotReadOnly) {
		t.Fatalf("QueryContext(UPDATE) = %v, want ErrNotReadOnly", err)
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT DOLT_COMMIT('-am', 'x')").Scan(&n); !errors.Is(err, ErrNotReadOnly) {
		t.Fatalf("QueryRowContext(dolt_commit) = %v, want ErrNotReadOnly", err)
	}
	if got := s.statements(); len(got) != 1 {
		t.Fatalf("refused statements reached the server: %v", got)
	}
}

func TestReadOnly(t *testing.T) {
	t.Parallel()
	for _, q := range []string{
		"SELECT COUNT(*) FROM issues",
		"  select id from wisps w LEFT JOIN wisp_labels l ON w.id = l.issue_id",
		"(SELECT 1)",
		"SHOW DATABASES",
		"SELECT commit_hash FROM `hq`.dolt_log ORDER BY date LIMIT 2",
		"SELECT id FROM issues WHERE title LIKE 'a; DELETE FROM issues'",
		"SELECT id FROM issues WHERE description LIKE '%dolt_commit(%'",
		"SELECT id FROM issues WHERE title = 'it''s; fine'",
		"SELECT 1;",
		"SELECT updated_at FROM issues",
		"SELECT 1 /* a comment */",
		"SELECT id FROM issues -- note",
		"SELECT 1 # note",
		"SELECT 'a /* not a comment */'",
		"SELECT id FROM issues WHERE title = 'it''s -- fine'",
		"EXPLAIN SELECT 1",
		"EXPLAIN FORMAT=TREE SELECT 1",
		"DESCRIBE issues",
		"DESC issues",
	} {
		if err := ReadOnly(q); err != nil {
			t.Errorf("ReadOnly(%q) = %v, want nil", q, err)
		}
	}
	for _, q := range []string{
		"UPDATE issues SET status = 'closed'",
		"DELETE FROM wisps",
		"INSERT INTO labels VALUES ('a', 'b')",
		"REPLACE INTO config VALUES ('k', 'v')",
		"CALL DOLT_COMMIT('-am', 'x')",
		"SELECT DOLT_COMMIT('-am', 'x')",
		"select dolt_reset ('--hard')",
		"SELECT 1; DELETE FROM issues",
		"SELECT * FROM issues INTO OUTFILE '/tmp/x'",
		"SELECT id FROM issues FOR UPDATE",
		"WITH x AS (SELECT 1) DELETE FROM issues",
		"SET @@autocommit = 0",
		"",
		// A comment between a dolt_* name and its paren is still a call.
		"SELECT dolt_commit/**/('-Am','x')",
		"SELECT dolt_commit /* c */ ('-Am','x')",
		"SELECT dolt_reset-- c\n('--hard')",
		// An executable or optimizer-hint comment, and an unterminated one.
		"SELECT 1 /*! DELETE FROM issues */",
		"SELECT /*+ MAX_EXECUTION_TIME(1000) */ 1",
		"SELECT 1 /* unterminated",
		// A quote inside a comment opens no string, so the ';' is seen.
		"SELECT 1 /* ' */; DELETE FROM issues",
		// EXPLAIN runs the statement it analyzes, so only a SELECT may follow it.
		"EXPLAIN ANALYZE UPDATE issues SET status = 'closed'",
		"EXPLAIN ANALYZE SELECT 1",
		"EXPLAIN UPDATE issues SET status = 'closed'",
		"EXPLAIN FORMAT=TREE UPDATE issues SET a = 1",
		"DESC UPDATE issues SET a = 1",
		"DESCRIBE WITH x AS (SELECT 1) DELETE FROM issues",
	} {
		if err := ReadOnly(q); !errors.Is(err, ErrNotReadOnly) {
			t.Errorf("ReadOnly(%q) = %v, want ErrNotReadOnly", q, err)
		}
	}
}
