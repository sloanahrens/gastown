package doltserver

import (
	"context"
	"fmt"
	"strings"
)

// GatewayUser is the Dolt account the bd gateway connects as.
const GatewayUser = "bdgw"

// GatewayAccountHost is the host part of the gateway's account name.
const GatewayAccountHost = "%"

// GatewayGrantsQuery is the statement that lists the gateway account's grants.
const GatewayGrantsQuery = "SHOW GRANTS FOR '" + GatewayUser + "'@'" + GatewayAccountHost + "'"

// UngrantedDatabases names the databases the bd gateway's Dolt user has no
// grant on, in input order. A SHOW GRANTS line grants a database when it names
// it as `name`.*, or grants every database when it names *.*, with a privilege
// other than USAGE; USAGE alone grants nothing. information_schema and mysql
// belong to the server, so they are never reported. Nil when every database is
// granted.
func UngrantedDatabases(databases, grants []string) []string {
	granted := make(map[string]bool)
	for _, line := range grants {
		if name, ok := grantTarget(line); ok {
			granted[name] = true
		}
	}
	var ungranted []string
	for _, db := range databases {
		if db != "information_schema" && db != "mysql" && !granted[db] && !granted["*"] {
			ungranted = append(ungranted, db)
		}
	}
	return ungranted
}

// grantTarget reads what one SHOW GRANTS line grants: a database name, "*"
// for every database, or ok false when the line grants nothing on a database's
// tables.
func grantTarget(line string) (string, bool) {
	privileges, rest, found := strings.Cut(line, " ON ")
	if !found || !strings.HasPrefix(privileges, "GRANT ") {
		return "", false
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(privileges, "GRANT ")), "USAGE") {
		return "", false
	}
	object, _, _ := strings.Cut(rest, " TO ")
	name, found := strings.CutSuffix(strings.TrimSpace(object), ".*")
	if !found {
		return "", false
	}
	return strings.Trim(strings.TrimSpace(name), "`"), true
}

// gatewayGrantLines reads whether the gateway account exists on config's server
// and, if it does, its SHOW GRANTS lines in server order. A missing account is
// present false with no error; a failed read is an error, never an absent answer.
func (h *host) gatewayGrantLines(config *Config) (present bool, grants []string, err error) {
	dsn, err := config.tcpDSN()
	if err != nil {
		return false, nil, fmt.Errorf("gateway grants: building the DSN: %w", err)
	}
	db, err := h.openMySQL(dsn)
	if err != nil {
		return false, nil, fmt.Errorf("gateway grants: opening the connection: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), remoteDoltTimeout)
	defer cancel()

	var count int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM mysql.user WHERE user = ? AND host = ?", GatewayUser, GatewayAccountHost).Scan(&count); err != nil {
		return false, nil, fmt.Errorf("gateway grants: counting the account: %w", err)
	}
	if count == 0 {
		return false, nil, nil
	}

	rows, err := db.QueryContext(ctx, GatewayGrantsQuery)
	if err != nil {
		return false, nil, fmt.Errorf("gateway grants: reading the grants: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return false, nil, fmt.Errorf("gateway grants: scanning a grant line: %w", err)
		}
		grants = append(grants, line)
	}
	if err := rows.Err(); err != nil {
		return false, nil, fmt.Errorf("gateway grants: reading the grant lines: %w", err)
	}
	return true, grants, nil
}

// GatewayGrantState is what the bd gateway's Dolt account may do with one
// database; the zero value, GatewayGrantUnknown, comes back only with an error.
type GatewayGrantState int

const (
	GatewayGrantUnknown GatewayGrantState = iota // the account could not be read
	GatewayAbsent                                // the server has no gateway account
	GatewayGranted                               // the account may open the database
	GatewayNotGranted                            // the account exists and may not open the database
)

// gatewayGrant answers whether the gateway account may open database on
// config's server. database is compared in Go and never written into SQL.
func (h *host) gatewayGrant(config *Config, database string) (GatewayGrantState, error) {
	present, grants, err := h.gatewayGrantLines(config)
	if err != nil {
		return GatewayGrantUnknown, fmt.Errorf("gateway grant on %q: %w", database, err)
	}
	if !present {
		return GatewayAbsent, nil
	}
	if len(UngrantedDatabases([]string{database}, grants)) == 0 {
		return GatewayGranted, nil
	}
	return GatewayNotGranted, nil
}

// GatewayGrant is (*host).gatewayGrant on the real machine.
func GatewayGrant(townRoot, database string) (GatewayGrantState, error) {
	return std.gatewayGrant(std.DefaultConfig(townRoot), database)
}

// GatewayGrantStatement is the GRANT an operator runs when the gateway account
// may not open database. The name is checked here by databaseIdentifier: a
// refused name returns an error and no statement.
func GatewayGrantStatement(database string) (string, error) {
	ident, err := databaseIdentifier(database)
	if err != nil {
		return "", err
	}
	return "GRANT SELECT,INSERT,UPDATE,DELETE,CREATE,ALTER,DROP,INDEX,REFERENCES,EXECUTE ON " + ident + ".* TO 'bdgw'@'%';", nil
}
