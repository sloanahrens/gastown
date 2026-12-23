package daemon

import (
	"fmt"
	"maps"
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

// tickerGuardExempt maps a patrol that starts a ticker to why it is neither in
// jobOverdueTickerJobs nor persisted-due.
var tickerGuardExempt = map[string]string{
	"spec_dispatch": "its own 10 minute start grace, jobOverdueSpecDispatchAfterStart",
}

// tickerGuardUnclassified lists the patrols that start a ticker and that nobody has
// read for the start rule yet. gt-9phcso reads each patrol and decides table or
// exempt, and removes its name from this slice as it goes.
var tickerGuardUnclassified = []string{
	"bird_reports", "doctor_dog", "hm_sync", "image_pin_layers", "overseer_report",
	"reconciler", "resource_sampler", "rework_numbers", "scheduled_maintenance", "scheduled_slings",
}

// TestEveryTickerPatrolIsInTheTableOrPersisted fails, naming the patrol, when a patrol
// that starts a ticker is not in jobOverdueTickerJobs, does not persist its due time
// through evaluatePatrolDue, and is not exempt. The walk sees a patrol through a
// literal patrolTicker call, through a package-level string constant passed as that
// call's first argument (tickerPatrolNames resolves it), or through a name in
// patrolTickerAlways(). A patrol whose ticker is an inline time.NewTicker in Run is
// outside what it can see, so a new patrol should go through patrolTicker or be added
// to patrolTickerAlways().
func TestEveryTickerPatrolIsInTheTableOrPersisted(t *testing.T) {
	t.Parallel()
	names := append(tickerPatrolNames(t, "."), patrolTickerAlways()...)
	slices.Sort(names)
	names = slices.Compact(names)
	if msg := tickerWalkFloorFailure(names, 25); msg != "" {
		t.Fatal(msg)
	}
	for _, name := range staleGuardEntries(names, tickerGuardExempt, tickerGuardUnclassified) {
		t.Errorf("tickerGuardExempt names %q, which starts no ticker patrol the walk found; remove it", name)
	}
	exempt := map[string]bool{}
	for name := range tickerGuardExempt {
		exempt[name] = true
	}
	for _, name := range tickerGuardUnclassified {
		exempt[name] = true
	}
	for _, msg := range tickerGuardFailures(missingTickerPatrols(names, jobOverdueTickerJobs, persistedDueNames(t, "."), exempt)) {
		t.Error(msg)
	}
}

func tickerWalkFloorFailure(names []string, floor int) string {
	if len(names) >= floor {
		return ""
	}
	return fmt.Sprintf("the ticker patrol walk found %d names, want at least %d: %q", len(names), floor, names)
}
func TestTickerWalkFloorFailure(t *testing.T) {
	t.Parallel()
	rows := []struct {
		names []string
		want  string
	}{{slices.Repeat([]string{"p"}, 24), "found 24 names, want at least 25"}, {slices.Repeat([]string{"p"}, 25), ""}, {nil, "found 0 names, want at least 25"}}
	for _, r := range rows {
		if got := tickerWalkFloorFailure(r.names, 25); !strings.Contains(got, r.want) || (got == "") != (r.want == "") {
			t.Errorf("tickerWalkFloorFailure(%d names, floor 25) = %q, want a failure containing %q, or empty when want is empty", len(r.names), got, r.want)
		}
	}
}

func staleGuardEntries(names []string, exempt map[string]string, unclassified []string) []string {
	stale := append(slices.Sorted(maps.Keys(exempt)), unclassified...)
	slices.Sort(stale)
	return slices.Compact(slices.DeleteFunc(stale, func(n string) bool { return slices.Contains(names, n) }))
}

func TestStaleGuardEntries(t *testing.T) {
	t.Parallel()
	rows := []struct {
		exempt             map[string]string
		unclassified, want []string
	}{
		{map[string]string{"kept": "why"}, []string{"also_kept"}, nil},
		{map[string]string{"gone_b": "why", "gone_a": "why"}, []string{"gone_c", "kept"}, []string{"gone_a", "gone_b", "gone_c"}},
		{nil, nil, nil},
	}
	for _, r := range rows {
		if got := staleGuardEntries([]string{"kept", "also_kept"}, r.exempt, r.unclassified); !slices.Equal(got, r.want) {
			t.Errorf("staleGuardEntries(%v, %v) = %v, want %v", r.exempt, r.unclassified, got, r.want)
		}
	}
}
