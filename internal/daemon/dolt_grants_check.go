package daemon

import (
	"strings"

	"github.com/steveyegge/gastown/internal/doltserver"
)

// doltGrantsRead is what the Dolt grants check reads from the server: the
// databases it serves, and each gateway account's SHOW GRANTS lines. Grants
// holds only the accounts that exist.
type doltGrantsRead struct {
	Databases []string
	Grants    map[string][]string
}

// doltGrantsMissing is the text of the attention item for the databases a
// gateway account has no SELECT grant on, or "" when no account is missing one.
// The accounts are named in order, bdgw then bdgwsql; an account with no entry
// in Grants is skipped.
func doltGrantsMissing(read doltGrantsRead) string {
	var accounts []string
	for _, user := range []string{doltserver.GatewayUser, doltserver.GatewaySQLUser} {
		grants, ok := read.Grants[user]
		if !ok {
			continue
		}
		ungranted := doltserver.UngrantedDatabases(read.Databases, grants)
		if len(ungranted) == 0 {
			continue
		}
		accounts = append(accounts, user+"@"+doltserver.GatewayAccountHost+": "+strings.Join(ungranted, ", "))
	}
	if len(accounts) == 0 {
		return ""
	}
	return "Dolt databases with no SELECT grant: " + strings.Join(accounts, "; ")
}
