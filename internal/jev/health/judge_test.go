package health

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestJudgeLandingCadenceIsOrdinary: a battery whose Cadence string is
// "landing" has no rule of its own; enabled with no log or pass, it is stale
// like any other non-weekly battery.
func TestJudgeLandingCadenceIsOrdinary(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	b := Battery{Name: "sample", ConfigKey: "jev_sample", Cadence: Cadence("landing")}
	row := judge(b, Config{Enabled: map[string]bool{"jev_sample": true}}, Input{}, nil, now)
	assert.Equal(t, Stale, row.Status, "reason %q", row.Reason)
	assert.Equal(t, "no pass recorded", row.Reason)
}

// TestFailingRowFailsTheReport: an enabled battery with no pass is a failing
// row, so ExitFails reports the run as failed; the same battery switched off is
// disabled and does not fail it.
func TestFailingRowFailsTheReport(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	b := Battery{Name: "sample", ConfigKey: "jev_sample", Cadence: Cadence("landing")}

	enabled := judge(b, Config{Enabled: map[string]bool{"jev_sample": true}}, Input{}, nil, now)
	assert.Equal(t, Stale, enabled.Status, "reason %q", enabled.Reason)
	assert.True(t, ExitFails([]Row{enabled}), "a stale row fails the run")

	off := judge(b, Config{Enabled: map[string]bool{"jev_sample": false}}, Input{}, nil, now)
	assert.Equal(t, Disabled, off.Status, "reason %q", off.Reason)
	assert.False(t, ExitFails([]Row{off}), "a disabled row does not fail the run")
}
