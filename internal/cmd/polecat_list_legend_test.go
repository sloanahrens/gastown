package cmd

import (
	"strings"
	"testing"
)

// TestPolecatListLegend: the legend line appears exactly when a row prints the filled mark.
func TestPolecatListLegend(t *testing.T) {
	t.Parallel()
	cases := []struct {
		rows []PolecatListItem
		want string
	}{
		{[]PolecatListItem{{SessionRunning: true}}, "session listed; for a sandbox seat"},
		{[]PolecatListItem{{}}, ""},
		{nil, ""},
	}
	for _, c := range cases {
		if got := polecatListRunningLegend(c.rows); (c.want == "") != (got == "") || (c.want != "" && !strings.Contains(got, c.want)) {
			t.Fatalf("rows %v: legend = %q, want containing %q or empty", c.rows, got, c.want)
		}
	}
}
