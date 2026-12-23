package daemon

import (
	"slices"
	"testing"
)

func missingTickerPatrols(names []string, inTable, persisted, exempt map[string]bool) []string {
	return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return inTable[n] || persisted[n] || exempt[n] })
}

func TestMissingTickerPatrols(t *testing.T) {
	t.Parallel()
	table := map[string]bool{"in_table": true}
	persisted := map[string]bool{"persisted": true}
	exempt := map[string]bool{"exempt": true}
	rows := []struct{ names, want []string }{
		{[]string{"lost"}, []string{"lost"}},
		{[]string{"in_table"}, nil},
		{[]string{"persisted"}, nil},
		{[]string{"exempt"}, nil},
		{[]string{"zeta", "in_table", "alpha"}, []string{"zeta", "alpha"}},
		{nil, nil},
	}
	for _, r := range rows {
		if got := missingTickerPatrols(r.names, table, persisted, exempt); !slices.Equal(got, r.want) {
			t.Errorf("missingTickerPatrols(%v) = %v, want %v", r.names, got, r.want)
		}
	}
}
