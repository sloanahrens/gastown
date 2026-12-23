package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/workspace"
)

// fakeUsersReader answers a read from a scripted list. With err set, every
// read fails instead.
type fakeUsersReader struct {
	accounts        []doltUserAccount
	err             error
	databases       []string
	databasesErr    error
	grants          []string
	grantsErr       error
	sqlGrants       []string
	sqlGrantsErr    error
	sqlDatabases    []string
	sqlDatabasesErr error
	databaseReads   int // SHOW DATABASES reads, so a server without bdgwsql reads none
	grantReads      int // gateway-grant reads, so a server without bdgw reads none
	sqlReads        int // sql-account grant reads, so a server without bdgwsql reads none
	closed          bool
}

var (
	errUsersRead      = errors.New("server went away")
	errUsersDatabases = errors.New("SHOW DATABASES failed")
	errUsersGrants    = errors.New("SHOW GRANTS failed")
	errUsersRows      = errors.New("the rows ended in an error")
)

func (r *fakeUsersReader) ReadAccounts(context.Context) ([]doltUserAccount, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.accounts, nil
}

func (r *fakeUsersReader) ReadGatewayGrants(context.Context) ([]string, []string, error) {
	r.grantReads++
	if r.databasesErr != nil {
		return nil, nil, r.databasesErr
	}
	if r.grantsErr != nil {
		return nil, nil, r.grantsErr
	}
	return r.databases, r.grants, nil
}

func (r *fakeUsersReader) ReadSQLAccountGrants(context.Context) ([]string, error) {
	r.sqlReads++
	if r.sqlGrantsErr != nil {
		return nil, r.sqlGrantsErr
	}
	return r.sqlGrants, nil
}

func (r *fakeUsersReader) ReadDatabases(context.Context) ([]string, error) {
	r.databaseReads++
	if r.sqlDatabasesErr != nil {
		return nil, r.sqlDatabasesErr
	}
	return r.sqlDatabases, nil
}

func (r *fakeUsersReader) Close() error {
	r.closed = true
	return nil
}

// usersDeps builds deps around reader, so a test runs the command without a
// workspace or a server.
func usersDeps(out io.Writer, reader doltUsersReader) doltUsersDeps {
	return doltUsersDeps{
		open: func(context.Context) (doltUsersReader, error) { return reader, nil },
		file: func() (string, bool, error) { return "", false, nil },
		out:  out,
	}
}

// The list names every account, marks the empty-password one, and closes with
// a summary.
func TestDoltUsersPrintsEachAccount(t *testing.T) {
	t.Parallel()
	reader := &fakeUsersReader{accounts: []doltUserAccount{
		{User: "root", Host: "%", EmptyPassword: true},
		{User: "app", Host: "10.0.0.1"},
	}}
	var out bytes.Buffer

	if err := runDoltUsers(context.Background(), usersDeps(&out, reader), false); err != nil {
		t.Fatalf("runDoltUsers: %v", err)
	}
	if !reader.closed {
		t.Error("the reader was not closed")
	}

	want := "root@%        password: empty\n" +
		"app@10.0.0.1  password: set\n" +
		"town credential file: absent\n" +
		"2 accounts, 1 with an empty password\n"
	if got := out.String(); got != want {
		t.Errorf("output =\n%q\nwant\n%q", got, want)
	}
}

// --check exits non-zero when an account has an empty password, and the error
// names that account.
func TestDoltUsersCheckFailsOnAnEmptyPassword(t *testing.T) {
	t.Parallel()
	reader := &fakeUsersReader{accounts: []doltUserAccount{
		{User: "root", Host: "%", EmptyPassword: true},
		{User: "app", Host: "10.0.0.1"},
	}}
	var out bytes.Buffer

	err := runDoltUsers(context.Background(), usersDeps(&out, reader), true)
	if err == nil {
		t.Fatal("--check accepted an account with an empty password")
	}
	if !strings.Contains(err.Error(), "root@%") {
		t.Errorf("--check error %q does not name the account root@%%", err)
	}
	if strings.Contains(err.Error(), "app@") {
		t.Errorf("--check error %q names app@10.0.0.1, which has a password", err)
	}
	if out.Len() == 0 {
		t.Error("--check printed no account list")
	}
}

// --check exits zero when every password is set.
func TestDoltUsersCheckPassesWhenEveryPasswordIsSet(t *testing.T) {
	t.Parallel()
	reader := &fakeUsersReader{accounts: []doltUserAccount{
		{User: "app", Host: "10.0.0.1"},
		{User: "root", Host: "%"},
	}}
	var out bytes.Buffer

	if err := runDoltUsers(context.Background(), usersDeps(&out, reader), true); err != nil {
		t.Fatalf("--check refused a server whose passwords are all set: %v", err)
	}
	if !strings.HasSuffix(out.String(), "2 accounts, none with an empty password\n") {
		t.Errorf("output = %q, want a summary saying no password is empty", out.String())
	}
}

// TestDoltUsersGatewayGrants: --check reads the gateway's grants only when the
// server holds bdgw@%, and fails on an ungranted database or a failed read.
func TestDoltUsersGatewayGrants(t *testing.T) {
	t.Parallel()
	const grantGT, grantRiga = "GRANT SELECT ON `gt`.* TO `bdgw`@`%`", "GRANT SELECT ON `riga`.* TO `bdgw`@`%`"
	root, gateway := doltUserAccount{User: "root", Host: "%"}, doltUserAccount{User: "bdgw", Host: "%"}
	cases := []struct {
		name      string
		reader    *fakeUsersReader
		want      string
		wantReads int
	}{
		{"ungranted database", &fakeUsersReader{accounts: []doltUserAccount{root, gateway}, databases: []string{"gt", "riga"}, grants: []string{grantGT}}, "databases with no grant for bdgw@%: riga", 1},
		{"every database granted", &fakeUsersReader{accounts: []doltUserAccount{root, gateway}, databases: []string{"gt", "riga"}, grants: []string{grantGT, grantRiga}}, "", 1},
		{"no gateway account", &fakeUsersReader{accounts: []doltUserAccount{root}, databases: []string{"gt"}}, "", 0},
		{"database list fails", &fakeUsersReader{accounts: []doltUserAccount{root, gateway}, databasesErr: errUsersDatabases}, "reading what the gateway's account may reach: SHOW DATABASES failed", 1},
		{"grant read fails", &fakeUsersReader{accounts: []doltUserAccount{root, gateway}, grantsErr: errUsersGrants}, "reading what the gateway's account may reach: SHOW GRANTS failed", 1},
		{"empty password first", &fakeUsersReader{accounts: []doltUserAccount{{User: "root", Host: "%", EmptyPassword: true}, gateway}, databases: []string{"gt"}}, "accounts with an empty password: root@%", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := runDoltUsers(context.Background(), usersDeps(io.Discard, tc.reader), true)
			if tc.want == "" && err != nil {
				t.Fatalf("--check refused a server it should pass: %v", err)
			} else if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("error = %v, want one saying %q", err, tc.want)
			}
			if tc.reader.grantReads != tc.wantReads {
				t.Errorf("gateway grant reads = %d, want %d", tc.reader.grantReads, tc.wantReads)
			}
		})
	}
}

// TestDoltUsersSQLAccountGrants: --check fails when the sql account bdgwsql@%
// holds more than SELECT, naming the account and each excess line, and a failed
// read of its grants fails the check. Without the account nothing is read: the
// fake's grants are excess and its read fails, so a read would fail the check.
func TestDoltUsersSQLAccountGrants(t *testing.T) {
	t.Parallel()
	const grantSelect, grantInsert, grantAll = "GRANT SELECT ON *.* TO `bdgwsql`@`%`", "GRANT SELECT, INSERT ON *.* TO `bdgwsql`@`%`", "GRANT ALL PRIVILEGES ON *.* TO `bdgwsql`@`%`"
	root, sqlAccount := doltUserAccount{User: "root", Host: "%"}, doltUserAccount{User: "bdgwsql", Host: "%"}
	cases := []struct {
		name   string
		reader *fakeUsersReader
		want   string
	}{
		{"no sql account", &fakeUsersReader{accounts: []doltUserAccount{root}, sqlGrants: []string{grantInsert}, sqlGrantsErr: errUsersGrants}, ""},
		{"SELECT only", &fakeUsersReader{accounts: []doltUserAccount{root, sqlAccount}, sqlGrants: []string{grantSelect}}, ""},
		{"INSERT beside SELECT", &fakeUsersReader{accounts: []doltUserAccount{root, sqlAccount}, sqlGrants: []string{grantInsert}}, "account bdgwsql@%: holds more than SELECT: " + grantInsert},
		{"ALL PRIVILEGES", &fakeUsersReader{accounts: []doltUserAccount{root, sqlAccount}, sqlGrants: []string{grantAll}}, "account bdgwsql@%: holds more than SELECT: " + grantAll},
		{"control character in a line", &fakeUsersReader{accounts: []doltUserAccount{root, sqlAccount}, sqlGrants: []string{grantInsert + "\x1b[2J"}}, "account bdgwsql@%: holds more than SELECT: " + grantInsert + " [2J"},
		{"grant read fails", &fakeUsersReader{accounts: []doltUserAccount{root, sqlAccount}, sqlGrantsErr: errUsersGrants}, "reading what the sql account may do: SHOW GRANTS failed"},
		{"empty password first", &fakeUsersReader{accounts: []doltUserAccount{{User: "root", Host: "%", EmptyPassword: true}, sqlAccount}, sqlGrants: []string{grantInsert}, sqlGrantsErr: errUsersGrants}, "accounts with an empty password: root@%"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := runDoltUsers(context.Background(), usersDeps(io.Discard, tc.reader), true)
			if tc.want == "" && err != nil {
				t.Fatalf("--check refused a server it should pass: %v", err)
			} else if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("error = %v, want one saying %q", err, tc.want)
			}
			if strings.Contains(fmt.Sprint(err), "\x1b") {
				t.Errorf("error %q carries the raw control character", err)
			}
		})
	}
}

// TestDoltUsersSQLAccountNoGrants: --check fails when the listed sql account
// bdgwsql@% reads back no grant rows, since an empty list has no excess and would
// pass. A read error keeps its wrapped text, and without the account nothing is
// read.
func TestDoltUsersSQLAccountNoGrants(t *testing.T) {
	t.Parallel()
	const noSuchGrant = "There is no such grant defined for user 'bdgwsql' on host '%'"
	root, sqlAccount := doltUserAccount{User: "root", Host: "%"}, doltUserAccount{User: "bdgwsql", Host: "%"}
	cases := []struct {
		name         string
		reader       *fakeUsersReader
		want         string
		wantSQLReads int
	}{
		{"no rows", &fakeUsersReader{accounts: []doltUserAccount{root, sqlAccount}}, "account bdgwsql@%: SHOW GRANTS returned no rows", 1},
		{"missing grant read error", &fakeUsersReader{accounts: []doltUserAccount{root, sqlAccount}, sqlGrantsErr: errors.New(noSuchGrant)}, "reading what the sql account may do: " + noSuchGrant, 1},
		{"no sql account", &fakeUsersReader{accounts: []doltUserAccount{root}, sqlGrantsErr: errUsersGrants}, "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := runDoltUsers(context.Background(), usersDeps(io.Discard, tc.reader), true)
			if tc.want == "" && err != nil {
				t.Fatalf("--check refused a server it should pass: %v", err)
			} else if tc.want != "" && (err == nil || err.Error() != tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if tc.reader.sqlReads != tc.wantSQLReads {
				t.Errorf("sql-account grant reads = %d, want %d", tc.reader.sqlReads, tc.wantSQLReads)
			}
		})
	}
}

// TestDoltUsersSQLAccountDatabaseGrants: --check fails when a database the server
// serves has no SELECT grant for bdgwsql@%, naming each one. A *.* grant grants
// every database, a failed database list is an error and not a pass, and without
// the account no database list is read.
func TestDoltUsersSQLAccountDatabaseGrants(t *testing.T) {
	t.Parallel()
	const grantHQ, grantPE, grantEverything = "GRANT SELECT ON `hq`.* TO `bdgwsql`@`%`", "GRANT SELECT ON `pe`.* TO `bdgwsql`@`%`", "GRANT SELECT ON *.* TO `bdgwsql`@`%`"
	root, sqlAccount := doltUserAccount{User: "root", Host: "%"}, doltUserAccount{User: "bdgwsql", Host: "%"}
	served := []string{"hq", "pe", "be", "openexec"}
	cases := []struct {
		name      string
		reader    *fakeUsersReader
		want      string
		wantReads int
	}{
		{"ungranted databases", &fakeUsersReader{accounts: []doltUserAccount{root, sqlAccount}, sqlGrants: []string{grantHQ, grantPE}, sqlDatabases: served}, "databases with no grant for bdgwsql@%: be, openexec", 1},
		{"wildcard grant", &fakeUsersReader{accounts: []doltUserAccount{root, sqlAccount}, sqlGrants: []string{grantEverything}, sqlDatabases: served}, "", 1},
		{"database list fails", &fakeUsersReader{accounts: []doltUserAccount{root, sqlAccount}, sqlGrants: []string{grantHQ, grantPE}, sqlDatabasesErr: errUsersDatabases}, "reading the databases the sql account must reach: SHOW DATABASES failed", 1},
		{"no sql account", &fakeUsersReader{accounts: []doltUserAccount{root}, sqlDatabases: served}, "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := runDoltUsers(context.Background(), usersDeps(io.Discard, tc.reader), true)
			if tc.want == "" && err != nil {
				t.Fatalf("--check refused a server it should pass: %v", err)
			} else if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("error = %v, want one saying %q", err, tc.want)
			}
			if tc.reader.databaseReads != tc.wantReads {
				t.Errorf("database list reads = %d, want %d", tc.reader.databaseReads, tc.wantReads)
			}
		})
	}
}

// TestDoltUsersSQLAccountReadsGrants: the reader runs the sql account's SHOW
// GRANTS and returns its lines; a failed query returns an error and no lines.
func TestDoltUsersSQLAccountReadsGrants(t *testing.T) {
	t.Parallel()
	const grant = "GRANT SELECT ON *.* TO `bdgwsql`@`%`"
	ok := &usersFakeServer{columns: []string{"name"}, rows: [][]driver.Value{{grant}}}
	if got, err := openFakeUsersReader(t, ok).ReadSQLAccountGrants(context.Background()); err != nil || len(got) != 1 || got[0] != grant {
		t.Errorf("ReadSQLAccountGrants = %q, %v; want the one grant line", got, err)
	}
	// The gateway's grants answer differently, so a reader that sends bdgw's
	// statement returns the INSERT line and fails here.
	both := &usersFakeServer{columns: []string{"name"}, rowsByQuery: map[string][][]driver.Value{
		doltserver.GatewaySQLGrantsQuery: {{grant}},
		doltserver.GatewayGrantsQuery:    {{"GRANT SELECT, INSERT ON *.* TO `bdgw`@`%`"}},
	}}
	if got, err := openFakeUsersReader(t, both).ReadSQLAccountGrants(context.Background()); err != nil || len(got) != 1 || got[0] != grant {
		t.Errorf("ReadSQLAccountGrants with the gateway's grants also answered = %q, %v; want only the sql account's SELECT line", got, err)
	}
	got, err := openFakeUsersReader(t, &usersFakeServer{queryErr: errUsersRead}).ReadSQLAccountGrants(context.Background())
	if !errors.Is(err, errUsersRead) || got != nil {
		t.Errorf("ReadSQLAccountGrants on a failed query = %q, %v; want no lines and an error wrapping %v", got, err, errUsersRead)
	}
}

// One account reads in the singular.
func TestDoltUsersSummaryCountsOneAccount(t *testing.T) {
	t.Parallel()
	reader := &fakeUsersReader{accounts: []doltUserAccount{{User: "root", Host: "%"}}}
	var out bytes.Buffer

	if err := runDoltUsers(context.Background(), usersDeps(&out, reader), false); err != nil {
		t.Fatalf("runDoltUsers: %v", err)
	}
	want := "root@%  password: set\ntown credential file: absent\n1 account, none with an empty password\n"
	if got := out.String(); got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// A control character in an account name is printed as a space, so a server
// name cannot move the cursor or set the title of the terminal it lands in.
func TestDoltUsersSanitizesControlCharactersInAccountNames(t *testing.T) {
	t.Parallel()
	reader := &fakeUsersReader{accounts: []doltUserAccount{{User: "ro\x07ot", Host: "%"}}}
	var out bytes.Buffer

	if err := runDoltUsers(context.Background(), usersDeps(&out, reader), false); err != nil {
		t.Fatalf("runDoltUsers: %v", err)
	}
	want := "ro ot@%  password: set\ntown credential file: absent\n1 account, none with an empty password\n"
	if got := out.String(); got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// A read that fails is an error naming the cause, and no account list.
func TestDoltUsersReportsReadError(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer

	err := runDoltUsers(context.Background(), usersDeps(&out, &fakeUsersReader{err: errUsersRead}), false)
	if !errors.Is(err, errUsersRead) {
		t.Fatalf("runDoltUsers error = %v, want it to wrap %v", err, errUsersRead)
	}
	if out.Len() != 0 {
		t.Errorf("printed %q after a failed read, want nothing", out.String())
	}
}

// A server that lists no account is an error, never a green --check.
func TestDoltUsersReportsAnEmptyAccountList(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer

	err := runDoltUsers(context.Background(), usersDeps(&out, &fakeUsersReader{}), true)
	if err == nil {
		t.Fatal("--check passed on an account list that is empty")
	}
	if out.Len() != 0 {
		t.Errorf("printed %q for an empty account list, want nothing", out.String())
	}
}

// A server that will not open is an error, and no account list.
func TestDoltUsersReportsOpenFailure(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	deps := doltUsersDeps{
		open: func(context.Context) (doltUsersReader, error) { return nil, errUsersRead },
		out:  &out,
	}

	err := runDoltUsers(context.Background(), deps, false)
	if !errors.Is(err, errUsersRead) {
		t.Fatalf("runDoltUsers error = %v, want it to wrap %v", err, errUsersRead)
	}
	if out.Len() != 0 {
		t.Errorf("printed %q when the server would not open, want nothing", out.String())
	}
}

// failingUsersWriter refuses every write, so the write-error branch runs.
type failingUsersWriter struct{}

var errUsersWrite = errors.New("broken pipe")

func (failingUsersWriter) Write([]byte) (int, error) { return 0, errUsersWrite }

func TestDoltUsersReportsWriteError(t *testing.T) {
	t.Parallel()
	reader := &fakeUsersReader{accounts: []doltUserAccount{{User: "root", Host: "%"}}}
	deps := doltUsersDeps{
		open: func(context.Context) (doltUsersReader, error) { return reader, nil },
		file: func() (string, bool, error) { return "", false, nil },
		out:  failingUsersWriter{},
	}

	if err := runDoltUsers(context.Background(), deps, false); !errors.Is(err, errUsersWrite) {
		t.Errorf("runDoltUsers error = %v, want %v", err, errUsersWrite)
	}
}

// writeTownDoltFile writes body as town's credential file with perm; an empty body writes none.
func writeTownDoltFile(t *testing.T, town, body string, perm os.FileMode) {
	t.Helper()
	dir := filepath.Join(town, "settings")
	if body == "" {
		return
	}
	if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "dolt-credentials"), []byte(body), perm)); err != nil {
		t.Fatal(err)
	}
}

// The file line says whether the town's credential file is present and which
// user it names; the password in the file never reaches the output.
func TestDoltUsersPrintsTheFileStatusNotThePassword(t *testing.T) {
	t.Parallel()
	const storedWord = "fixture-pass-4471"
	for _, tc := range []struct{ name, body, line string }{
		{"absent", "", "town credential file: absent\n"},
		{"present", "user=ops\npassword=" + storedWord + "\n", "town credential file: present, user ops\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeTownDoltFile(t, town, tc.body, 0o600)
			var out bytes.Buffer
			deps := usersDeps(&out, &fakeUsersReader{accounts: []doltUserAccount{{User: "root", Host: "%"}}})
			deps.file = townFileReader(func() (string, error) { return town, nil })

			err := runDoltUsers(context.Background(), deps, false)
			want := "root@%  password: set\n" + tc.line + "1 account, none with an empty password\n"
			if got := out.String(); err != nil || got != want || strings.Contains(got, storedWord) {
				t.Errorf("runDoltUsers error = %v, output = %q, want %q and no password", err, got, want)
			}
		})
	}
}

// A credential file that is insecure or malformed, or a town that cannot be
// found, is an error naming the file or the cause, and no account list is printed.
func TestDoltUsersRefusesAnUnreadableFile(t *testing.T) {
	t.Parallel()
	errTownNotFound := errors.New("no town here")
	for _, tc := range []struct {
		name, body string
		perm       os.FileMode
		lookup     error
		want       []string
	}{
		{"insecure mode", "user=ops\n", 0o644, nil, []string{"reading the town credential file", "dolt-credentials"}},
		{"malformed line", "user=ops\nnot-a-pair\n", 0o600, nil, []string{"reading the town credential file", "dolt-credentials"}},
		{"no town", "", 0o600, errTownNotFound, []string{"not in a Gas Town workspace", "no town here"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeTownDoltFile(t, town, tc.body, tc.perm)
			var out bytes.Buffer
			deps := usersDeps(&out, &fakeUsersReader{accounts: []doltUserAccount{{User: "root", Host: "%"}}})
			deps.file = townFileReader(func() (string, error) { return town, tc.lookup })

			err := runDoltUsers(context.Background(), deps, false)
			for _, w := range tc.want {
				if err == nil || !strings.Contains(err.Error(), w) {
					t.Errorf("runDoltUsers error = %v, want it to contain %q", err, w)
				}
			}
			if out.Len() != 0 {
				t.Errorf("printed %q before the refusal, want nothing", out.String())
			}
		})
	}
}

// The fake SQL driver answers the accounts read from memory.
const usersFakeDriverName = "gt_dolt_users_fake"

var (
	usersFakeDriversMu sync.Mutex
	usersFakeDrivers   = make(map[string]*usersFakeServer)
	usersFakeDriverSeq atomic.Uint64
	usersFakeRegister  sync.Once
)

type usersFakeServer struct {
	columns     []string
	rows        [][]driver.Value
	rowsByQuery map[string][][]driver.Value // answers a query it names in place of rows
	rowsErr     error                       // returned by Next once rows are spent, in place of io.EOF
	connectErr  error
	queryErr    error
	closed      bool
}

// registerFakeUsersServer records server under a DSN unique to this call, so
// tests that run in parallel never share a fake.
func registerFakeUsersServer(t *testing.T, server *usersFakeServer) string {
	t.Helper()
	usersFakeRegister.Do(func() { sql.Register(usersFakeDriverName, usersFakeDriver{}) })
	dsn := fmt.Sprintf("fake-users-%d", usersFakeDriverSeq.Add(1))
	usersFakeDriversMu.Lock()
	usersFakeDrivers[dsn] = server
	usersFakeDriversMu.Unlock()
	t.Cleanup(func() {
		usersFakeDriversMu.Lock()
		delete(usersFakeDrivers, dsn)
		usersFakeDriversMu.Unlock()
	})
	return dsn
}

func openFakeUsersReader(t *testing.T, server *usersFakeServer) *mysqlUsersReader {
	t.Helper()
	db, err := sql.Open(usersFakeDriverName, registerFakeUsersServer(t, server))
	if err != nil {
		t.Fatalf("sql.Open on the fake driver: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &mysqlUsersReader{db: db}
}

func fakeUsersDB(t *testing.T, server *usersFakeServer) func(string) (*sql.DB, error) {
	t.Helper()
	dsn := registerFakeUsersServer(t, server)
	return func(string) (*sql.DB, error) { return sql.Open(usersFakeDriverName, dsn) }
}

type usersFakeDriver struct{}

func (usersFakeDriver) Open(dsn string) (driver.Conn, error) {
	usersFakeDriversMu.Lock()
	server, ok := usersFakeDrivers[dsn]
	usersFakeDriversMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("no fake server registered for %q", dsn)
	}
	if server.connectErr != nil {
		return nil, server.connectErr
	}
	return &usersFakeConn{server: server}, nil
}

type usersFakeConn struct{ server *usersFakeServer }

func (c *usersFakeConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare is not used by the reader")
}

func (c *usersFakeConn) Close() error {
	c.server.closed = true
	return nil
}

func (c *usersFakeConn) Begin() (driver.Tx, error) {
	return nil, errors.New("transactions are not used by the reader")
}

func (c *usersFakeConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if query != doltUsersQuery && query != "SHOW DATABASES" && query != doltserver.GatewayGrantsQuery && query != doltserver.GatewaySQLGrantsQuery {
		return nil, fmt.Errorf("unexpected query: %s", query)
	}
	if c.server.queryErr != nil {
		return nil, c.server.queryErr
	}
	columns := c.server.columns
	if columns == nil {
		columns = []string{"user", "host", "authentication_string = ''"}
	}
	rows := c.server.rows
	if byQuery, ok := c.server.rowsByQuery[query]; ok {
		rows = byQuery
	}
	return &usersFakeRows{columns: columns, rows: rows, rowsErr: c.server.rowsErr}, nil
}

type usersFakeRows struct {
	columns []string
	rows    [][]driver.Value
	rowsErr error
	at      int
}

func (r *usersFakeRows) Columns() []string { return r.columns }
func (r *usersFakeRows) Close() error      { return nil }

func (r *usersFakeRows) Next(dest []driver.Value) error {
	if r.at >= len(r.rows) {
		if r.rowsErr != nil {
			return r.rowsErr
		}
		return io.EOF
	}
	copy(dest, r.rows[r.at])
	r.at++
	return nil
}

// The reader runs the one accounts statement and returns each row's user,
// host and whether its password is empty.
func TestDoltUsersReadsTheAccounts(t *testing.T) {
	t.Parallel()
	server := &usersFakeServer{rows: [][]driver.Value{
		{"app", "10.0.0.1", int64(0)},
		{"root", "%", int64(1)},
		{"repl", "10.0.0.2", uint64(1)},
	}}

	got, err := openFakeUsersReader(t, server).ReadAccounts(context.Background())
	if err != nil {
		t.Fatalf("ReadAccounts: %v", err)
	}

	want := []doltUserAccount{
		{User: "app", Host: "10.0.0.1", EmptyPassword: false},
		{User: "root", Host: "%", EmptyPassword: true},
		{User: "repl", Host: "10.0.0.2", EmptyPassword: true},
	}
	if len(got) != len(want) {
		t.Fatalf("ReadAccounts returned %d accounts, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("account %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestDoltUsersReadsTheGatewayGrants: both statements answer; a failed query or a row is an error.
func TestDoltUsersReadsTheGatewayGrants(t *testing.T) {
	t.Parallel()
	ok := &usersFakeServer{columns: []string{"name"}, rows: [][]driver.Value{{"gt"}}}
	if databases, grants, err := openFakeUsersReader(t, ok).ReadGatewayGrants(context.Background()); err != nil || len(databases) != 1 || databases[0] != "gt" || len(grants) != 1 || grants[0] != "gt" {
		t.Errorf("ReadGatewayGrants = %v, %v, %v; want gt from each statement", databases, grants, err)
	}
	if _, _, err := openFakeUsersReader(t, &usersFakeServer{queryErr: errUsersRead}).ReadGatewayGrants(context.Background()); err == nil {
		t.Error("ReadGatewayGrants accepted a failed query")
	}
	if _, _, err := openFakeUsersReader(t, &usersFakeServer{rows: [][]driver.Value{{"gt"}}}).ReadGatewayGrants(context.Background()); err == nil {
		t.Error("ReadGatewayGrants accepted a row that did not scan into one name")
	}
}

// TestDoltUsersReadNamesRowsErr: a read whose rows end in an error returns that
// error, so the gateway check treats the grants as unknown instead of reading
// them as no database missing a grant.
func TestDoltUsersReadNamesRowsErr(t *testing.T) {
	t.Parallel()
	server := &usersFakeServer{columns: []string{"name"}, rows: [][]driver.Value{{"gt"}}, rowsErr: errUsersRows}

	if _, _, err := openFakeUsersReader(t, server).ReadGatewayGrants(context.Background()); !errors.Is(err, errUsersRows) {
		t.Errorf("ReadGatewayGrants error = %v, want it to wrap %v", err, errUsersRows)
	}
}

// The statement asks only whether the password is empty: it never selects the
// authentication string, so the string is never read, printed or logged.
func TestDoltUsersStatementAsksOnlyWhetherThePasswordIsEmpty(t *testing.T) {
	t.Parallel()
	if !strings.Contains(doltUsersQuery, "authentication_string = ''") {
		t.Errorf("the statement %q does not ask for the empty password predicate", doltUsersQuery)
	}
	if !strings.Contains(doltUsersQuery, "FROM mysql.user") {
		t.Errorf("the statement %q does not read mysql.user", doltUsersQuery)
	}
	if strings.Contains(doltUsersQuery, "plugin") {
		t.Errorf("the statement %q selects the authentication plugin", doltUsersQuery)
	}
}

// A row that carries the authentication string cannot be read, so a statement
// changed to select it fails to scan instead of printing the secret.
func TestDoltUsersRefusesAPasswordString(t *testing.T) {
	t.Parallel()
	server := &usersFakeServer{rows: [][]driver.Value{
		{"root", "%", "super-secret-hash"},
	}}

	got, err := openFakeUsersReader(t, server).ReadAccounts(context.Background())
	if err == nil {
		t.Fatalf("ReadAccounts accepted a password string: %+v", got)
	}
	if strings.Contains(err.Error(), "super-secret-hash") {
		t.Errorf("the scan error echoes the value it could not read: %v", err)
	}
}

// The empty-password column is read only in the driver's integer shape (int64,
// or uint64 for an unsigned BIGINT, valued 0 or 1). Anything else is refused,
// even when bool parsing would accept it, so a statement changed to select the
// authentication string fails to scan instead of reporting a weak or strong
// account; a []byte '0' is refused on purpose (the driver gives it only for a
// string-like column, never for the TINY comparison).
func TestDoltUsersScanGuard(t *testing.T) {
	t.Parallel()
	for _, answer := range []driver.Value{"1", "true", "0", []byte("0"), []byte("1"), []byte("2"), []byte(""), int64(2), int64(-1), uint64(2), float64(1)} {
		t.Run(fmt.Sprintf("%T %v", answer, answer), func(t *testing.T) {
			t.Parallel()
			server := &usersFakeServer{rows: [][]driver.Value{{"root", "%", answer}}}
			if got, err := openFakeUsersReader(t, server).ReadAccounts(context.Background()); err == nil {
				t.Fatalf("ReadAccounts accepted %T %v as the empty-password answer: %+v", answer, answer, got)
			}
		})
	}
}

// A failed query, a row that does not scan and an empty flag the server left
// NULL are each an error, never a guessed account.
func TestDoltUsersReportsReadFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		server *usersFakeServer
	}{
		{"the query fails", &usersFakeServer{queryErr: errUsersRead}},
		{"a row does not scan", &usersFakeServer{
			columns: []string{"user", "host"},
			rows:    [][]driver.Value{{"root", "%"}},
		}},
		{"the empty flag is NULL", &usersFakeServer{rows: [][]driver.Value{
			{"root", "%", nil},
		}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := openFakeUsersReader(t, tc.server).ReadAccounts(context.Background()); err == nil {
				t.Fatal("ReadAccounts reported no error for a read it could not trust")
			}
		})
	}
}

// The opener refuses a caller outside a workspace, a connection that will not
// open and a server that does not answer, and each error says where.
func TestDoltUsersOpensTheServer(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	findTown := func() (string, error) { return townRoot, nil }

	cases := []struct {
		name    string
		opener  doltUsersOpener
		wantMsg string
	}{
		{
			name: "not in a workspace",
			opener: doltUsersOpener{
				findTownRoot: func() (string, error) { return "", errUsersRead },
			},
			wantMsg: "not in a Gas Town workspace",
		},
		{
			name: "the connection will not open",
			opener: doltUsersOpener{
				findTownRoot: findTown,
				openDB:       func(string) (*sql.DB, error) { return nil, errUsersRead },
			},
			wantMsg: "opening a connection",
		},
		{
			name: "the server does not answer",
			opener: doltUsersOpener{
				findTownRoot: findTown,
				openDB:       fakeUsersDB(t, &usersFakeServer{connectErr: errUsersRead}),
			},
			wantMsg: "connecting to the Dolt server",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reader, err := tc.opener.open(context.Background())
			if err == nil {
				_ = reader.Close()
				t.Fatal("open accepted a server it could not reach")
			}
			if !errors.Is(err, errUsersRead) {
				t.Errorf("open error = %v, want it to wrap %v", err, errUsersRead)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("open error %q does not say %q", err, tc.wantMsg)
			}
		})
	}
}

// The path a healthy run takes: the opener reaches a server that answers, and
// the reader it returns serves the accounts.
func TestDoltUsersOpensAWorkingServer(t *testing.T) {
	t.Parallel()
	server := &usersFakeServer{rows: [][]driver.Value{
		{"root", "%", int64(1)},
	}}
	opener := doltUsersOpener{
		findTownRoot: func() (string, error) { return t.TempDir(), nil },
		openDB:       fakeUsersDB(t, server),
	}

	reader, err := opener.open(context.Background())
	if err != nil {
		t.Fatalf("open on a server that answers: %v", err)
	}

	got, err := reader.ReadAccounts(context.Background())
	if err != nil {
		t.Fatalf("ReadAccounts: %v", err)
	}
	want := []doltUserAccount{{User: "root", Host: "%", EmptyPassword: true}}
	if len(got) != len(want) || got[0] != want[0] {
		t.Errorf("ReadAccounts = %+v, want %+v", got, want)
	}
	if err := reader.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if !server.closed {
		t.Error("Close did not close the server connection")
	}
}

// The command registers --check beside its name.
func TestDoltUsersRegistersTheCheckFlag(t *testing.T) {
	t.Parallel()
	f := doltUsersCmd.Flags().Lookup("check")
	if f == nil {
		t.Fatal("gt dolt users has no --check flag")
	}
	if f.DefValue != "false" {
		t.Errorf("--check defaults to %q, want false", f.DefValue)
	}
}

// The --check description and the Long text each name the four failures the
// check makes, so the help a reader sees covers every case that exits 1.
func TestDoltUsersCheckHelpNamesEveryFailure(t *testing.T) {
	t.Parallel()
	check := doltUsersCmd.Flags().Lookup("check")
	if check == nil {
		t.Fatal("gt dolt users has no --check flag")
	}
	texts := []struct{ name, text string }{
		{"flag", check.Usage},
		{"long", doltUsersCmd.Long},
	}
	phrases := []string{"empty password", "no grant for bdgw@%", "no grants", "no grant for bdgwsql@%", "more than SELECT"}
	for _, tc := range texts {
		for _, phrase := range phrases {
			t.Run(tc.name+"/"+phrase, func(t *testing.T) {
				t.Parallel()
				if !strings.Contains(tc.text, phrase) {
					t.Errorf("the %s does not name %q:\n%s", tc.name, phrase, tc.text)
				}
			})
		}
	}
}

// capturingUsersDB is fakeUsersDB that also records the dsn the opener built,
// which fakeUsersDB discards.
func capturingUsersDB(t *testing.T, got *string) func(string) (*sql.DB, error) {
	t.Helper()
	open := fakeUsersDB(t, &usersFakeServer{})
	return func(dsn string) (*sql.DB, error) {
		*got = dsn
		return open(dsn)
	}
}

// TestDoltUsersBuildsTheRealDSN drives the production DSN builder over a temp
// town: the DSN the opener hands the driver names the town's Dolt user and
// port, over TCP or the socket the builder prefers, and carries the two
// timeouts the opener asks for. A failure never prints the DSN, which holds
// the credential: it prints the part after the credential's "@".
func TestDoltUsersBuildsTheRealDSN(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	var dsn string
	opener := doltUsersOpener{
		findTownRoot: func() (string, error) { return town, nil },
		openDB:       capturingUsersDB(t, &dsn),
	}
	reader, err := opener.open(context.Background())
	if err != nil {
		t.Fatalf("open over the temp town: %v", err)
	}
	_ = reader.Close()

	port := doltserver.DefaultConfig(town).Port
	userPart, rest, found := strings.Cut(dsn, "@")
	if !found {
		t.Fatal("the opener's DSN has no user part")
	}
	if user, _, _ := strings.Cut(userPart, ":"); user != doltserver.DefaultUser {
		t.Errorf("the DSN's user is %q, want the town's %q", user, doltserver.DefaultUser)
	}
	tests := []struct {
		name string
		want *regexp.Regexp
	}{
		{"the user and the town's address", regexp.MustCompile(fmt.Sprintf(`^(tcp\(127\.0\.0\.1:%d\)|unix\(/tmp/mysql(\.%d)?\.sock\))/`, port, port))},
		{"the two timeouts", regexp.MustCompile(`\?timeout=5s&readTimeout=30s$`)},
	}
	for _, tc := range tests {
		if !tc.want.MatchString(rest) {
			t.Errorf("%s: the DSN after its user part is %q, want it to match %s", tc.name, rest, tc.want)
		}
	}
}

// TestDoltUsersFindsTheTownFromTheWorkingDirectory drives the opener through
// workspace.FindFromCwdOrError, the lookup production hands it: inside a town
// it reaches the driver, outside any it fails with the workspace error first.
func TestDoltUsersFindsTheTownFromTheWorkingDirectory(t *testing.T) { //testpolicy:allow parallel — the working directory is process-wide and is the input under test
	t.Setenv("GT_TOWN_ROOT", "") //testpolicy:allow no-env — the lookup falls back to GT_TOWN_ROOT, so the outside-a-town row needs it empty
	town, bare := t.TempDir(), t.TempDir()
	marker := filepath.Join(town, workspace.PrimaryMarker)
	mkdirErr := os.MkdirAll(filepath.Dir(marker), 0o700)
	if err := errors.Join(mkdirErr, os.WriteFile(marker, []byte("{}"), 0o600)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, dir string
		wantTown  bool
	}{{"inside a town", town, true}, {"outside any town", bare, false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.dir) //testpolicy:allow no-chdir — the working directory is the input under test: the lookup walks up from it
			var dsn, found string
			opener := doltUsersOpener{
				findTownRoot: func() (string, error) {
					root, err := workspace.FindFromCwdOrError()
					found = root
					return root, err
				},
				openDB: capturingUsersDB(t, &dsn),
			}
			reader, err := opener.open(context.Background())
			if err == nil {
				_ = reader.Close()
			}
			want, _ := filepath.EvalSymlinks(town)
			got, _ := filepath.EvalSymlinks(found)
			// What the opener derives from the root it was given; never printed (the DSN holds the credential).
			var wantDSN string
			if found != "" {
				wantDSN = buildDoltDSNFromConfig(doltserver.DefaultConfig(found), "", dsnOpts{Timeout: "5s", ReadTimeout: "30s"})
			}
			switch {
			case tc.wantTown && (err != nil || got != want || dsn != wantDSN):
				t.Errorf("inside the town: err = %v, found %q, DSN is the one derived from it = %v; want the town %q and its DSN", err, found, dsn == wantDSN, town)
			case !tc.wantTown && (!errors.Is(err, workspace.ErrNotFound) || dsn != ""):
				t.Errorf("outside a town: err = %v, reached the driver = %v; want %v and no driver (the walk climbs to /: no ancestor of the temp directory may hold mayor/town.json)", err, dsn != "", workspace.ErrNotFound)
			}
		})
	}
}
