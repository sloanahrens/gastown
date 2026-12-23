package daemon

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/steveyegge/gastown/internal/doltserver"
)

// doltGrantsUsersQuery lists the gateway accounts that exist on the server.
const doltGrantsUsersQuery = "SELECT user FROM mysql.user WHERE host = '" + doltserver.GatewayAccountHost +
	"' AND user IN ('" + doltserver.GatewayUser + "', '" + doltserver.GatewaySQLUser + "')"

// doltGrantsAccounts pairs each gateway account with the statement that lists
// its grants, in the order the read asks for them.
var doltGrantsAccounts = []struct {
	user  string
	query string
}{
	{doltserver.GatewayUser, doltserver.GatewayGrantsQuery},
	{doltserver.GatewaySQLUser, doltserver.GatewaySQLGrantsQuery},
}

// readDoltGrants reads what the Dolt grants check needs: the databases the
// server serves and the grant lines of each gateway account that exists. It
// connects the way doltServerVersion does. A failed query fails the whole read,
// so a partial read can never pass as a clean grant set.
func (d *Daemon) readDoltGrants(ctx context.Context) (doltGrantsRead, error) {
	open := d.doltImageDB
	if open == nil {
		open = sql.Open
	}
	db, err := open("mysql", d.doltImageServerDSN())
	if err != nil {
		return doltGrantsRead{}, err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	databases, err := doltGrantsColumn(ctx, db, "SHOW DATABASES")
	if err != nil {
		return doltGrantsRead{}, err
	}
	users, err := doltGrantsColumn(ctx, db, doltGrantsUsersQuery)
	if err != nil {
		return doltGrantsRead{}, err
	}
	found := make(map[string]bool, len(users))
	for _, user := range users {
		found[user] = true
	}
	read := doltGrantsRead{Databases: databases, Grants: make(map[string][]string)}
	for _, account := range doltGrantsAccounts {
		if !found[account.user] {
			continue
		}
		grants, err := doltGrantsColumn(ctx, db, account.query)
		if err != nil {
			return doltGrantsRead{}, err
		}
		read.Grants[account.user] = grants
	}
	return read, nil
}

// doltGrantsColumn runs query and returns the first column of each row, in
// server order. An error names the query.
func doltGrantsColumn(ctx context.Context, db *sql.DB, query string) ([]string, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", query, err)
	}
	defer func() { _ = rows.Close() }()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, fmt.Errorf("%s: %w", query, err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", query, err)
	}
	return values, nil
}
