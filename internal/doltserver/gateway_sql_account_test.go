package doltserver

import (
	"reflect"
	"testing"
)

// TestSQLAccountExcessGrants covers one grant shape per row: SELECT and USAGE
// are allowed, and every other privilege, option, statement or unreadable line
// is excess.
func TestSQLAccountExcessGrants(t *testing.T) {
	t.Parallel()
	const (
		selectAll = "GRANT SELECT ON *.* TO `bdgwsql`@`%`"
		usageAll  = "GRANT USAGE ON *.* TO `bdgwsql`@`%`"
		insert    = "GRANT SELECT, INSERT ON *.* TO `bdgwsql`@`%`"
		allPriv   = "GRANT ALL PRIVILEGES ON *.* TO `bdgwsql`@`%`"
		all       = "GRANT ALL ON *.* TO `bdgwsql`@`%`"
		grantOpt  = "GRANT SELECT ON *.* TO `bdgwsql`@`%` WITH GRANT OPTION"
		revoke    = "REVOKE SELECT ON *.* FROM `bdgwsql`@`%`"
		noOn      = "GRANT SELECT TO `bdgwsql`@`%`"
		noPrivs   = "GRANT  ON *.* TO `bdgwsql`@`%`"
	)
	for _, tc := range []struct {
		name         string
		grants, want []string
	}{
		{"SELECT alone gives no excess", []string{selectAll}, nil},
		{"USAGE alone gives no excess", []string{usageAll}, nil},
		{"SELECT and USAGE together give no excess", []string{selectAll, usageAll}, nil},
		{"a lower-case line reads as SELECT only", []string{"grant select on *.* to `bdgwsql`@`%`"}, nil},
		{"INSERT beside SELECT is excess", []string{insert}, []string{insert}},
		{"ALL PRIVILEGES is excess", []string{allPriv}, []string{allPriv}},
		{"ALL is excess", []string{all}, []string{all}},
		{"WITH GRANT OPTION is excess", []string{grantOpt}, []string{grantOpt}},
		{"a REVOKE line is excess", []string{revoke}, []string{revoke}},
		{"an empty line is excess", []string{""}, []string{""}},
		{"a line with no ON clause is excess", []string{noOn}, []string{noOn}},
		{"an empty privilege list is excess", []string{noPrivs}, []string{noPrivs}},
		{"only the excess lines return, in input order", []string{selectAll, insert, usageAll, all}, []string{insert, all}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := SQLAccountExcessGrants(tc.grants); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("SQLAccountExcessGrants(%q) = %q, want %q", tc.grants, got, tc.want)
			}
		})
	}
}

// TestSQLAccountGrantsQuery names the sql account at host % in the grants query.
func TestSQLAccountGrantsQuery(t *testing.T) {
	t.Parallel()
	const want = "SHOW GRANTS FOR 'bdgwsql'@'%'"
	if GatewaySQLGrantsQuery != want {
		t.Errorf("GatewaySQLGrantsQuery = %q, want %q", GatewaySQLGrantsQuery, want)
	}
}
