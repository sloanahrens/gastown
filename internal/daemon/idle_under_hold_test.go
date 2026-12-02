package daemon

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/stretchr/testify/require"
)

// TestJudgeIdleUnderHold pins the raise and escalate decisions, the age from the
// oldest reason, and the unreadable and future-start refusals (gt-a01c7y).
func TestJudgeIdleUnderHold(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	at := func(kind string, age time.Duration) dispatch.RedHoldReason {
		return dispatch.RedHoldReason{Kind: kind, Since: now.Add(-age)}
	}
	hold := func(reasons ...dispatch.RedHoldReason) dispatch.RedHoldRecord {
		return dispatch.RedHoldRecord{Reasons: reasons}
	}
	tests := []struct {
		name         string
		rec          dispatch.RedHoldRecord
		lastLanding  time.Time
		freeSeats    bool
		wantRaise    bool
		wantEscalate bool
		wantAge      time.Duration
	}{
		{"59 minutes raises nothing", hold(at("sweep-red", 59*time.Minute)), time.Time{}, true, false, false, 59 * time.Minute},
		{"60 minutes with a free seat and no landing raises", hold(at("sweep-red", 60*time.Minute)), time.Time{}, true, true, false, 60 * time.Minute},
		{"no free seat raises nothing", hold(at("sweep-red", 90*time.Minute)), time.Time{}, false, false, false, 90 * time.Minute},
		{"a landing 10 minutes ago raises nothing", hold(at("sweep-red", 90*time.Minute)), now.Add(-10 * time.Minute), true, false, false, 90 * time.Minute},
		{"a landing exactly 60 minutes ago raises nothing", hold(at("sweep-red", 90*time.Minute)), now.Add(-60 * time.Minute), true, false, false, 90 * time.Minute},
		{"an empty record raises nothing", hold(), time.Time{}, true, false, false, 0},
		{"119 minutes raises without escalating", hold(at("sweep-red", 119*time.Minute)), time.Time{}, true, true, false, 119 * time.Minute},
		{"120 minutes escalates", hold(at("sweep-red", 120*time.Minute)), time.Time{}, true, true, true, 120 * time.Minute},
		{"a recent landing at 120 minutes escalates nothing", hold(at("sweep-red", 120*time.Minute)), now.Add(-10 * time.Minute), true, false, false, 120 * time.Minute},
		{"the age comes from the oldest of several reasons", hold(at("sweep-red", 30*time.Minute), at("main-red", 75*time.Minute)), time.Time{}, true, true, false, 75 * time.Minute},
		{"a reason with no start time raises nothing", hold(dispatch.RedHoldReason{Kind: "main-red"}), time.Time{}, true, false, false, 0},
		{"an unreadable reason vetoes an old readable one", hold(at("sweep-red", 90*time.Minute), dispatch.RedHoldReason{Kind: "main-red"}), time.Time{}, true, false, false, 0},
		{"a future start time is clamped to zero", hold(dispatch.RedHoldReason{Kind: "sweep-red", Since: now.Add(30 * time.Minute)}), time.Time{}, true, false, false, 0},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := judgeIdleUnderHold(tt.rec, now, tt.lastLanding, tt.freeSeats)
			require.Equal(t, tt.wantRaise, got.Raise)
			require.Equal(t, tt.wantEscalate, got.Escalate)
			require.Equal(t, tt.wantAge, got.Age)
		})
	}
}

// TestJudgeIdleUnderHoldSummaryText pins the exact Summary text: both labels with
// whole-minute ages, the closing sentence, an unreadable reason named instead of
// reading as a quiet hold, and no negative age (gt-a01c7y).
func TestJudgeIdleUnderHoldSummaryText(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	at := func(kind, rig string, age time.Duration) dispatch.RedHoldReason {
		return dispatch.RedHoldReason{Kind: kind, Rig: rig, Since: now.Add(-age)}
	}
	hold := func(reasons ...dispatch.RedHoldReason) dispatch.RedHoldRecord {
		return dispatch.RedHoldRecord{Reasons: reasons}
	}
	tests := []struct {
		name string
		rec  dispatch.RedHoldRecord
		want string
	}{
		{
			"a two reason hold lists both labels with their ages",
			hold(at("sweep-red", "", 90*time.Minute), at("main-red", "devops", 45*time.Minute)),
			"town idle under the red hold: sweep-red 90m, main-red (devops) 45m. The overseer owns the cure unless the operator reserved it in words.",
		},
		{"a quiet hold has no summary", hold(), ""},
		{
			"a reason with no start time is named instead of reading as quiet",
			hold(at("sweep-red", "", 90*time.Minute), dispatch.RedHoldReason{Kind: "main-red"}),
			"town idle under the red hold: main-red has no start time, so the hold cannot be judged.",
		},
		{
			"an unreadable reason with an empty label is named by position",
			hold(dispatch.RedHoldReason{}),
			"town idle under the red hold: reason 1 has no start time, so the hold cannot be judged.",
		},
		{
			"a future start time prints as zero minutes",
			hold(at("sweep-red", "", 75*time.Minute), dispatch.RedHoldReason{Kind: "main-red", Since: now.Add(30 * time.Minute)}),
			"town idle under the red hold: sweep-red 75m, main-red 0m. The overseer owns the cure unless the operator reserved it in words.",
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, judgeIdleUnderHold(tt.rec, now, time.Time{}, true).Summary)
		})
	}
}
