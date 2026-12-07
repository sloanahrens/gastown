package townhealth

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A lifted dispatch hold is not silence: the ticker returns on the hold with no
// tick (gt-w61yng). The last three rows pin that older verdicts still come first.
func TestDispatchAfterHold(t *testing.T) {
	t.Parallel()
	old, lifted := ago(time.Hour), ago(30*time.Second)
	for _, tc := range []struct {
		name    string
		rec     DispatchRecord
		started time.Time
		verdict Verdict
		value   string
		detail  string
	}{
		{"just lifted", DispatchRecord{Active: true, HeldAt: lifted}, old, Green, "no ticks", "town hold 30s ago"},
		{"just lifted, daemon younger than the window", DispatchRecord{Active: true, HeldAt: lifted}, ago(2 * time.Minute), Green, "no ticks", "town hold"},
		{"just lifted, daemon start unknown", DispatchRecord{Active: true, HeldAt: lifted}, time.Time{}, Green, "no ticks", "town hold"},
		{"long lifted", DispatchRecord{Active: true, HeldAt: ago(10 * time.Minute)}, old, Red, "silent", "no tick in the last 10m"},
		{"never held", DispatchRecord{Active: true}, old, Red, "silent", "no tick in the last 10m"},
		{"off outranks a recent hold", DispatchRecord{HeldAt: lifted}, old, Red, "off", "spec_dispatch is off"},
		{"parked outranks a recent hold", DispatchRecord{Active: true, Parked: "the seat settings could not be read: x", HeldAt: lifted}, old, Red, "parked", "could not be read"},
		{"a red hold outranks a recent hold", DispatchRecord{Active: true, RedHold: "sweep-red", HeldAt: lifted}, old, Red, "held by red hold (sweep-red)", "the red hold stands"},
		{"a standing hold outranks a recent hold", DispatchRecord{Hold: "operator dispatch hold present", HeldAt: lifted}, old, Green, "held", "operator dispatch hold present"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.dispatch = tc.rec
			f.started = tc.started
			got := field(t, Compute(context.Background(), inputs(f)), "dispatch")
			if got.Verdict != tc.verdict || got.Value != tc.value || !strings.Contains(got.Detail, tc.detail) {
				t.Errorf("dispatch = %+v, want %s %q with detail %q", got, tc.verdict, tc.value, tc.detail)
			}
		})
	}
}
