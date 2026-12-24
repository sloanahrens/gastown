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
