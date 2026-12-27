package attention

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// TestSweepHoldNotice pins the medium item for a sweep hold: its summary names
// the owner, reason and end time, or the read error (gt-pp9070).
func TestSweepHoldNotice(t *testing.T) {
	t.Parallel()

	until := time.Date(2026, 12, 25, 13, 0, 0, 0, time.UTC)
	active := SweepHoldNoticeItem("operator", "deployer sitting", until, nil)
	broken := SweepHoldNoticeItem("", "", time.Time{}, errors.New("parse sweep hold x: bad"))
	if want := "a person's sweep hold is set until 2026-12-25T13:00:00Z: owner operator, reason deployer sitting"; active.Summary != want {
		t.Errorf("active Summary = %q, want %q", active.Summary, want)
	}
	if want := "a person's sweep hold record cannot be read: parse sweep hold x: bad"; broken.Summary != want {
		t.Errorf("broken Summary = %q, want %q", broken.Summary, want)
	}
	for _, it := range []Item{active, broken} {
		if it.Key != "sweep-held:sitting" || it.Kind != KindSweepHeld || it.Severity != SeverityMedium {
			t.Errorf("Key, Kind, Severity = %q, %q, %q", it.Key, it.Kind, it.Severity)
		}
	}
	// The kind is listed and its item maps to the info rule, so it shows without waking anyone.
	f, ok := Flags(RuleFor(active))
	if !slices.Contains(Kinds(), KindSweepHeld) || RuleFor(active) != RuleSweepHeld || !ok || f != flagsInfo {
		t.Errorf("listed or rule wrong: rule %q, flags %+v (%v)", RuleFor(active), f, ok)
	}
}
