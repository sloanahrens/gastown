package daemon

import (
	"slices"
	"strings"
	"testing"
)

func missingTickerPatrols(names []string, inTable, persisted, exempt map[string]bool) []string {
	return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return inTable[n] || persisted[n] || exempt[n] })
}

func tickerGuardFailures(missing []string) (msgs []string) {
	for _, n := range missing {
		msgs = append(msgs, "patrol \""+n+"\" starts a ticker but is not in jobOverdueTickerJobs and does not use evaluatePatrolDue: add it to the table with rows, or to tickerGuardExempt with the reason")
	}
	return msgs
}

func TestTickerGuardFailuresNamePatrol(t *testing.T) {
	t.Parallel()
	rows := []struct{ missing, want []string }{{nil, nil}, {[]string{"lost_one"}, []string{"lost_one"}}, {[]string{"lost_one", "lost_two"}, []string{"lost_one", "lost_two"}}}
	for _, r := range rows {
		got := tickerGuardFailures(r.missing)
		for i := range max(len(got), len(r.want)) {
			if i >= len(got) || i >= len(r.want) || !strings.Contains(got[i], "\""+r.want[i]+"\"") || !strings.Contains(got[i], "tickerGuardExempt") {
				t.Errorf("tickerGuardFailures(%v) = %q, want one message per name naming it and tickerGuardExempt", r.missing, got)
			}
		}
	}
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
