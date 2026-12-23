package daemon

import "testing"

// TestDoltGrantsCheckNamesUngrantedDatabases drives doltGrantsMissing with each
// account's SHOW GRANTS lines. Each row names the account and databases that
// must appear, in order, and nothing else.
func TestDoltGrantsCheckNamesUngrantedDatabases(t *testing.T) {
	t.Parallel()
	const prefix = "Dolt databases with no SELECT grant: "
	tests := []struct {
		name string
		read doltGrantsRead
		want string
	}{
		{
			name: "bdgwsql missing one database",
			read: doltGrantsRead{
				Databases: []string{"hq", "pe"},
				Grants: map[string][]string{
					"bdgw": {
						"GRANT SELECT ON `hq`.* TO 'bdgw'@'%'",
						"GRANT SELECT ON `pe`.* TO 'bdgw'@'%'",
					},
					"bdgwsql": {
						"GRANT SELECT ON `hq`.* TO 'bdgwsql'@'%'",
					},
				},
			},
			want: prefix + "bdgwsql@%: pe",
		},
		{
			name: "both accounts missing a database, bdgw named first",
			read: doltGrantsRead{
				Databases: []string{"hq", "pe"},
				Grants: map[string][]string{
					"bdgwsql": {
						"GRANT SELECT ON `pe`.* TO 'bdgwsql'@'%'",
					},
					"bdgw": {
						"GRANT SELECT ON `hq`.* TO 'bdgw'@'%'",
					},
				},
			},
			want: prefix + "bdgw@%: pe; bdgwsql@%: hq",
		},
		{
			name: "one account missing two databases, in server order",
			read: doltGrantsRead{
				Databases: []string{"alpha", "beta", "gamma"},
				Grants: map[string][]string{
					"bdgw": {"GRANT USAGE ON *.* TO 'bdgw'@'%'"},
				},
			},
			want: prefix + "bdgw@%: alpha, beta, gamma",
		},
		{
			name: "account with no entry is skipped",
			read: doltGrantsRead{
				Databases: []string{"hq", "pe"},
				Grants: map[string][]string{
					"bdgwsql": {"GRANT USAGE ON *.* TO 'bdgwsql'@'%'"},
				},
			},
			want: prefix + "bdgwsql@%: hq, pe",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := doltGrantsMissing(tc.read); got != tc.want {
				t.Errorf("doltGrantsMissing() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestDoltGrantsCheckEmptyWhenNothingMissing covers the rows where every
// database is granted, so the check names no account and returns "".
func TestDoltGrantsCheckEmptyWhenNothingMissing(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		read doltGrantsRead
	}{
		{
			name: "every database granted to both accounts",
			read: doltGrantsRead{
				Databases: []string{"hq", "pe"},
				Grants: map[string][]string{
					"bdgw": {
						"GRANT SELECT ON `hq`.* TO 'bdgw'@'%'",
						"GRANT SELECT ON `pe`.* TO 'bdgw'@'%'",
					},
					"bdgwsql": {
						"GRANT SELECT ON `hq`.* TO 'bdgwsql'@'%'",
						"GRANT SELECT ON `pe`.* TO 'bdgwsql'@'%'",
					},
				},
			},
		},
		{
			name: "one SELECT on every database for an account",
			read: doltGrantsRead{
				Databases: []string{"hq", "pe"},
				Grants: map[string][]string{
					"bdgw": {"GRANT SELECT ON *.* TO 'bdgw'@'%'"},
				},
			},
		},
		{
			name: "no grants read for any account",
			read: doltGrantsRead{
				Databases: []string{"hq", "pe"},
				Grants:    map[string][]string{},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := doltGrantsMissing(tc.read); got != "" {
				t.Errorf("doltGrantsMissing() = %q, want empty", got)
			}
		})
	}
}
