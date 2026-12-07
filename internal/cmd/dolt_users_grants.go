package cmd

import "strings"

// doltUngrantedDatabases names the databases the bd gateway's Dolt user has no
// grant on, in input order. A SHOW GRANTS line grants a database when it names
// it as `name`.*, or grants every database when it names *.*, with a privilege
// other than USAGE; USAGE alone grants nothing. information_schema and mysql
// belong to the server, so they are never reported. Nil when every database is
// granted.
func doltUngrantedDatabases(databases, grants []string) []string {
	granted := make(map[string]bool)
	for _, line := range grants {
		if name, ok := doltGrantTarget(line); ok {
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

// doltGrantTarget reads what one SHOW GRANTS line grants: a database name, "*"
// for every database, or ok false when the line grants nothing on a database's
// tables.
func doltGrantTarget(line string) (string, bool) {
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
