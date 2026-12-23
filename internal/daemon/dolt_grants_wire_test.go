package daemon

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/doltserver"
)

// doltGrantsServerRows answers the grants read for a server that serves hq and
// pe, with both gateway accounts present and each granted both databases.
func doltGrantsServerRows() map[string][]string {
	return map[string][]string{
		"SHOW DATABASES":                 {"hq", "pe"},
		doltGrantsUsersQuery:             {"bdgw", "bdgwsql"},
		doltserver.GatewayGrantsQuery:    {"GRANT USAGE ON *.* TO `bdgw`@`%`", "GRANT SELECT ON `hq`.* TO `bdgw`@`%`", "GRANT SELECT ON `pe`.* TO `bdgw`@`%`"},
		doltserver.GatewaySQLGrantsQuery: {"GRANT USAGE ON *.* TO `bdgwsql`@`%`", "GRANT SELECT ON `hq`.* TO `bdgwsql`@`%`", "GRANT SELECT ON `pe`.* TO `bdgwsql`@`%`"},
	}
}

func TestDoltGrantsWireReadsServedDatabasesAndGrants(t *testing.T) {
	t.Parallel()
	rows := doltGrantsServerRows()
	conn := &doltFakeConnector{rows: rows}
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, doltImageDB: doltFakeOpenDB(conn)}

	got, err := d.readDoltGrants(context.Background())

	if err != nil {
		t.Fatalf("readDoltGrants() = %v, want the read", err)
	}
	if !slices.Equal(got.Databases, []string{"hq", "pe"}) {
		t.Errorf("Databases = %v, want [hq pe]", got.Databases)
	}
	wantGrants := map[string][]string{
		doltserver.GatewayUser:    rows[doltserver.GatewayGrantsQuery],
		doltserver.GatewaySQLUser: rows[doltserver.GatewaySQLGrantsQuery],
	}
	for user, want := range wantGrants {
		if !slices.Equal(got.Grants[user], want) {
			t.Errorf("Grants[%q] = %v, want %v", user, got.Grants[user], want)
		}
	}
	wantQueries := []string{"SHOW DATABASES", doltGrantsUsersQuery, doltserver.GatewayGrantsQuery, doltserver.GatewaySQLGrantsQuery}
	if !slices.Equal(conn.queries, wantQueries) {
		t.Errorf("queries = %v, want %v", conn.queries, wantQueries)
	}
}

func TestDoltGrantsWireOmitsAbsentGatewayAccount(t *testing.T) {
	t.Parallel()
	rows := doltGrantsServerRows()
	rows[doltGrantsUsersQuery] = []string{"bdgw"}
	conn := &doltFakeConnector{rows: rows}
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, doltImageDB: doltFakeOpenDB(conn)}

	got, err := d.readDoltGrants(context.Background())

	if err != nil {
		t.Fatalf("readDoltGrants() = %v, want the read", err)
	}
	if _, ok := got.Grants[doltserver.GatewaySQLUser]; ok {
		t.Errorf("Grants has a %q entry, want none: the account has no row", doltserver.GatewaySQLUser)
	}
	if slices.Contains(conn.queries, doltserver.GatewaySQLGrantsQuery) {
		t.Errorf("queries = %v, want no grants read for the absent account", conn.queries)
	}
}

// TestDoltGrantsWireUnreadableRowIsAnError drives the two row-read failures:
// a NULL value that cannot scan into a string, and a read that fails after the
// last row. Each fails the read with no partial read.
func TestDoltGrantsWireUnreadableRowIsAnError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		conn *doltFakeConnector
	}{
		{
			name: "a NULL database name does not scan",
			conn: &doltFakeConnector{rows: doltGrantsServerRows(), nullRows: map[string]bool{"SHOW DATABASES": true}},
		},
		{
			name: "the databases read fails after its rows",
			conn: &doltFakeConnector{rows: doltGrantsServerRows(), rowErr: map[string]error{"SHOW DATABASES": errors.New("stream reset")}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, doltImageDB: doltFakeOpenDB(tc.conn)}

			got, err := d.readDoltGrants(context.Background())

			if err == nil {
				t.Fatalf("readDoltGrants() = %+v, want the read to fail", got)
			}
			if !strings.Contains(err.Error(), "SHOW DATABASES") {
				t.Errorf("error %q does not name the query SHOW DATABASES", err)
			}
			if got.Databases != nil || got.Grants != nil {
				t.Errorf("readDoltGrants() = %+v with an error, want no partial read", got)
			}
		})
	}
}

func TestDoltGrantsWireFailedQueryIsAnError(t *testing.T) {
	t.Parallel()
	queryErr := errors.New("connection reset")
	tests := []struct {
		name    string
		query   string
		openErr error
	}{
		{name: "the databases list fails", query: "SHOW DATABASES"},
		{name: "the account list fails", query: doltGrantsUsersQuery},
		{name: "the gateway grants fail", query: doltserver.GatewayGrantsQuery},
		{name: "the sql grants fail", query: doltserver.GatewaySQLGrantsQuery},
		{name: "the pool does not open", openErr: errors.New("invalid DSN")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn := &doltFakeConnector{rows: doltGrantsServerRows(), fails: map[string]error{}}
			open := doltFakeOpenDB(conn)
			want := queryErr
			if tc.openErr != nil {
				open = func(string, string) (*sql.DB, error) { return nil, tc.openErr }
				want = tc.openErr
			} else {
				conn.fails[tc.query] = queryErr
			}
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, doltImageDB: open}

			got, err := d.readDoltGrants(context.Background())

			if !errors.Is(err, want) {
				t.Fatalf("readDoltGrants() error = %v, want %v", err, want)
			}
			if tc.query != "" && !strings.Contains(err.Error(), tc.query) {
				t.Errorf("error %q does not name the query %q", err, tc.query)
			}
			if got.Databases != nil || got.Grants != nil {
				t.Errorf("readDoltGrants() = %+v with an error, want no partial read", got)
			}
		})
	}
}

// TestDoltGrantsWirePermissionGap runs the check on a read whose gateway grants
// query is refused: the account cannot see its own grants. The refusal must end
// the check with one item that says the grants are unreadable and names the
// query, not a clean check.
func TestDoltGrantsWirePermissionGap(t *testing.T) {
	t.Parallel()
	conn := &doltFakeConnector{
		rows:  doltGrantsServerRows(),
		fails: map[string]error{doltserver.GatewayGrantsQuery: errors.New("command denied")},
	}
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, doltImageDB: doltFakeOpenDB(conn)}
	check := &doltGrantsCheck{read: d.readDoltGrants}
	logged := 0
	logf := func(string, ...any) { logged++ }
	now := time.Date(2026, time.December, 23, 20, 0, 0, 0, time.UTC)

	check.run(context.Background(), now, logf)

	items := check.observed()
	if len(items) != 1 {
		t.Fatalf("observed() = %d items, want one dolt-grants-missing item", len(items))
	}
	if items[0].Kind != attention.KindDoltGrantsMissing {
		t.Errorf("Kind = %v, want %v", items[0].Kind, attention.KindDoltGrantsMissing)
	}
	wantSummary := "grants unreadable: " + doltserver.GatewayGrantsQuery + ": command denied"
	if items[0].Summary != wantSummary {
		t.Errorf("Summary = %q, want %q", items[0].Summary, wantSummary)
	}
	if logged != 1 {
		t.Errorf("logf called %d times, want once", logged)
	}
}
