package cmd

import (
	"reflect"
	"testing"
)

// TestDoltUngrantedDatabases covers the grant shapes SHOW GRANTS returns: a
// named database, USAGE alone, every database, and the server's own schemas.
func TestDoltUngrantedDatabases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		databases, grants, want []string
	}{
		{"no line names it", []string{"riga", "gt", "be"}, []string{"GRANT SELECT ON `gt`.* TO `bdgw`@`%`"}, []string{"riga", "be"}},
		{"a `name`.* line grants it", []string{"gt"}, []string{"GRANT SELECT, INSERT ON `gt`.* TO `bdgw`@`%`"}, nil},
		{"USAGE alone grants nothing", []string{"gt"}, []string{"GRANT USAGE ON `gt`.* TO `bdgw`@`%`"}, []string{"gt"}},
		{"*.* with a privilege grants every database", []string{"gt", "riga"}, []string{"GRANT ALL PRIVILEGES ON *.* TO `bdgw`@`%`"}, nil},
		{"the server's schemas are never reported", []string{"information_schema", "mysql", "gt"}, nil, []string{"gt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := doltUngrantedDatabases(tc.databases, tc.grants); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("doltUngrantedDatabases(%v, %v) = %v, want %v", tc.databases, tc.grants, got, tc.want)
			}
		})
	}
}
