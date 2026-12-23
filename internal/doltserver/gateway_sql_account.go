package doltserver

import "strings"

// GatewaySQLUser is the Dolt account the bd gateway's sql verb runs as.
const GatewaySQLUser = "bdgwsql"

// GatewaySQLGrantsQuery is the statement that lists the sql account's grants.
const GatewaySQLGrantsQuery = "SHOW GRANTS FOR '" + GatewaySQLUser + "'@'" + GatewayAccountHost + "'"

// SQLAccountExcessGrants names the SHOW GRANTS lines that give the sql account
// anything beyond SELECT, in input order; nil when none does. SELECT and USAGE
// are allowed. A line is excess when it does not start with GRANT, when its
// privilege list holds anything else (ALL and ALL PRIVILEGES included), when it
// ends with WITH GRANT OPTION, or when it has no ON clause. A line that cannot
// be read is excess, so the check fails closed. Case is ignored: a lower-case
// grant select reads as SELECT.
func SQLAccountExcessGrants(grants []string) []string {
	var excess []string
	for _, line := range grants {
		if sqlAccountLineExcess(line) {
			excess = append(excess, line)
		}
	}
	return excess
}

// sqlAccountLineExcess reports whether one SHOW GRANTS line gives the sql
// account more than SELECT and USAGE.
func sqlAccountLineExcess(line string) bool {
	upper := strings.ToUpper(line)
	if !strings.HasPrefix(upper, "GRANT ") || strings.HasSuffix(upper, "WITH GRANT OPTION") {
		return true
	}
	privileges, _, found := strings.Cut(upper, " ON ")
	if !found {
		return true
	}
	for _, privilege := range strings.Split(strings.TrimPrefix(privileges, "GRANT "), ",") {
		switch strings.TrimSpace(privilege) {
		case "SELECT", "USAGE":
		default:
			return true
		}
	}
	return false
}
