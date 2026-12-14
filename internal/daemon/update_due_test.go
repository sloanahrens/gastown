package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/update"
)

var testUpdateSettings = config.UpdateSettings{
	Enabled:     true,
	MinInterval: 3 * time.Hour,
	MaxRuntime:  2 * time.Hour,
}

// The clock's hour alone never makes an update due: at 03:30 with nothing
// waiting, the event rule does not fire and no run is due.
func TestUpdateDueIgnoresTheClockHour(t *testing.T) {
	t.Parallel()

	windowStart := time.Date(2026, 3, 10, 3, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		now   time.Time
		facts UpdateFacts
	}{
		{"at 03:30, never run", windowStart.Add(30 * time.Minute), UpdateFacts{}},
		{"at 03:30, last run yesterday", windowStart.Add(30 * time.Minute), UpdateFacts{LastStarted: windowStart.AddDate(0, 0, -1)}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			due, reason := updateDue(tt.now, testUpdateSettings, tt.facts)
			if due {
				t.Fatalf("updateDue() due = true (reason %q), want false: nothing is waiting", reason)
			}
			if !strings.Contains(reason, "nothing due") {
				t.Errorf("updateDue() reason = %q, want it to contain %q", reason, "nothing due")
			}
		})
	}
}

func TestUpdateDueWhenMainMovedAfterMinInterval(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		mainMoved  bool
		waiting    int
		lastEnded  time.Time
		wantDue    bool
		wantReason string
	}{
		{"moved, waiting, ended 4h ago", true, 2, now.Add(-4 * time.Hour), true, "main moved"},
		{"moved, waiting, ended exactly min interval ago", true, 1, now.Add(-testUpdateSettings.MinInterval), true, "main moved"},
		{"moved, waiting, ended 1h ago", true, 2, now.Add(-1 * time.Hour), false, "nothing due"},
		{"moved, nothing waiting", true, 0, now.Add(-4 * time.Hour), false, "nothing due"},
		{"moved, waiting, never run before", true, 1, time.Time{}, true, "main moved"},
		{"main unmoved, waiting, never run before", false, 2, time.Time{}, false, "nothing due"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			facts := UpdateFacts{MainMoved: tt.mainMoved, Waiting: tt.waiting, LastEnded: tt.lastEnded}
			due, reason := updateDue(now, testUpdateSettings, facts)
			if due != tt.wantDue {
				t.Fatalf("updateDue() due = %v, want %v (reason %q)", due, tt.wantDue, reason)
			}
			if !strings.Contains(reason, tt.wantReason) {
				t.Errorf("updateDue() reason = %q, want it to contain %q", reason, tt.wantReason)
			}
		})
	}
}

// A run that failed or aborted on main's current target is not due under
// either rule until main moves; a run on an older target, or one that did not
// fail, keeps today's answer.
func TestUpdateDueHoldsAFailedRunOnMainsTarget(t *testing.T) {
	t.Parallel()

	const target, older = "a1b2c3", "0f0f0f"
	noon := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	lastNight := time.Date(2026, 3, 9, 3, 10, 0, 0, time.UTC)
	tests := []struct {
		name       string
		now        time.Time
		facts      UpdateFacts
		wantDue    bool
		wantReason string
	}{
		{
			name: "failed on main's target, min interval elapsed, main moved and waiting",
			now:  noon,
			facts: UpdateFacts{
				MainMoved: true, Waiting: 2,
				LastStarted: noon.Add(-5 * time.Hour), LastEnded: noon.Add(-4 * time.Hour),
				LastOutcome: update.OutcomeFailed, LastTarget: target, MainSHA: target,
			},
			wantDue:    false,
			wantReason: "gt update by hand",
		},
		{
			name: "aborted on main's target, main unmoved",
			now:  noon,
			facts: UpdateFacts{
				LastStarted: lastNight, LastEnded: lastNight.Add(time.Minute),
				LastOutcome: update.OutcomeAborted, LastTarget: target, MainSHA: target,
			},
			wantDue:    false,
			wantReason: "gt update by hand",
		},
		{
			name: "failed on main's target, main unmoved",
			now:  noon,
			facts: UpdateFacts{
				LastStarted: lastNight, LastEnded: lastNight.Add(time.Minute),
				LastOutcome: update.OutcomeFailed, LastTarget: target, MainSHA: target,
			},
			wantDue:    false,
			wantReason: "gt update by hand",
		},
		{
			name: "failed on main's target, main sha unknown",
			now:  noon,
			facts: UpdateFacts{
				LastStarted: lastNight, LastEnded: lastNight.Add(time.Minute),
				LastOutcome: update.OutcomeFailed, LastTarget: target,
			},
			wantDue:    false,
			wantReason: "main's sha is unknown",
		},
		{
			name: "failed on an older target, main moved and waiting",
			now:  noon,
			facts: UpdateFacts{
				MainMoved: true, Waiting: 1,
				LastStarted: noon.Add(-5 * time.Hour), LastEnded: noon.Add(-4 * time.Hour),
				LastOutcome: update.OutcomeFailed, LastTarget: older, MainSHA: target,
			},
			wantDue:    true,
			wantReason: "main moved",
		},
		{
			name: "failed on an older target, main moved and a landing waiting",
			now:  noon,
			facts: UpdateFacts{
				MainMoved: true, Waiting: 1,
				LastStarted: lastNight, LastEnded: lastNight.Add(time.Minute),
				LastOutcome: update.OutcomeFailed, LastTarget: older, MainSHA: target,
			},
			wantDue:    true,
			wantReason: "main moved",
		},
		{
			name: "partial on main's target, main moved and a landing waiting",
			now:  noon,
			facts: UpdateFacts{
				MainMoved: true, Waiting: 1,
				LastStarted: lastNight, LastEnded: lastNight.Add(time.Minute),
				LastOutcome: update.OutcomePartial, LastTarget: target, MainSHA: target,
			},
			wantDue:    true,
			wantReason: "main moved",
		},
		{
			name: "interrupted on main's target, main moved and a landing waiting",
			now:  noon,
			facts: UpdateFacts{
				MainMoved: true, Waiting: 1,
				LastStarted: lastNight, LastEnded: lastNight.Add(time.Minute),
				LastOutcome: update.OutcomeInterrupted, LastTarget: target, MainSHA: target,
			},
			wantDue:    true,
			wantReason: "main moved",
		},
		{
			name: "ok on main's target, main moved and a landing waiting",
			now:  noon,
			facts: UpdateFacts{
				MainMoved: true, Waiting: 1,
				LastStarted: lastNight, LastEnded: lastNight.Add(time.Minute),
				LastOutcome: update.OutcomeOK, LastTarget: target, MainSHA: target,
			},
			wantDue:    true,
			wantReason: "main moved",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			due, reason := updateDue(tt.now, testUpdateSettings, tt.facts)
			if due != tt.wantDue {
				t.Fatalf("updateDue() due = %v, want %v (reason %q)", due, tt.wantDue, reason)
			}
			if !strings.Contains(reason, tt.wantReason) {
				t.Errorf("updateDue() reason = %q, want it to contain %q", reason, tt.wantReason)
			}
		})
	}
}

// A running commit behind the last roll's target is a deliberate rollback: it
// holds while main still equals that target, under either rule, and is due as
// before once main moves past it or when the fact is false.
func TestUpdateDueRollbackHolds(t *testing.T) {
	t.Parallel()

	const target = "0123456789abcdef0123456789abcdef01234567"
	const moved = "fedcba9876543210fedcba9876543210fedcba98"
	const holdReason = "the running commit is behind the last roll's target 0123456789ab: a rollback holds until main moves past it"
	noon := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	endedLongAgo := noon.Add(-4 * time.Hour)

	tests := []struct {
		name       string
		now        time.Time
		facts      UpdateFacts
		wantDue    bool
		wantReason string
	}{
		{
			name: "behind, main on the target, a landing waiting: not due",
			now:  noon,
			facts: UpdateFacts{
				RunningBehindLastTarget: true, LastTarget: target, MainSHA: target,
				MainMoved: true, Waiting: 2, LastEnded: endedLongAgo,
			},
			wantDue:    false,
			wantReason: holdReason,
		},
		{
			name: "behind, main on the target, no landing waiting: not due",
			now:  noon,
			facts: UpdateFacts{
				RunningBehindLastTarget: true, LastTarget: target, MainSHA: target,
			},
			wantDue:    false,
			wantReason: holdReason,
		},
		{
			name: "behind, main moved past the target, two landings waiting: due",
			now:  noon,
			facts: UpdateFacts{
				RunningBehindLastTarget: true, LastTarget: target, MainSHA: moved,
				MainMoved: true, Waiting: 2, LastEnded: endedLongAgo,
			},
			wantDue:    true,
			wantReason: "main moved",
		},
		{
			name: "behind, main moved past the target, a landing waiting: due",
			now:  noon,
			facts: UpdateFacts{
				RunningBehindLastTarget: true, LastTarget: target, MainSHA: moved,
				MainMoved: true, Waiting: 1, LastEnded: endedLongAgo,
			},
			wantDue:    true,
			wantReason: "main moved",
		},
		{
			name: "not behind, main on the target, two landings waiting: due",
			now:  noon,
			facts: UpdateFacts{
				LastTarget: target, MainSHA: target,
				MainMoved: true, Waiting: 2, LastEnded: endedLongAgo,
			},
			wantDue:    true,
			wantReason: "main moved",
		},
		{
			name: "not behind, main on the target, a landing waiting: due",
			now:  noon,
			facts: UpdateFacts{
				LastTarget: target, MainSHA: target,
				MainMoved: true, Waiting: 1, LastEnded: endedLongAgo,
			},
			wantDue:    true,
			wantReason: "main moved",
		},
		{
			name: "behind, main's sha unknown, main moved and a landing waiting: due",
			now:  noon,
			facts: UpdateFacts{
				RunningBehindLastTarget: true, LastTarget: target,
				MainMoved: true, Waiting: 1, LastEnded: endedLongAgo,
			},
			wantDue:    true,
			wantReason: "main moved",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			due, reason := updateDue(tt.now, testUpdateSettings, tt.facts)
			if due != tt.wantDue {
				t.Fatalf("updateDue() due = %v, want %v (reason %q)", due, tt.wantDue, reason)
			}
			if !strings.Contains(reason, tt.wantReason) {
				t.Errorf("updateDue() reason = %q, want it to contain %q", reason, tt.wantReason)
			}
		})
	}
}

// A town with no gt source checkout cannot read main or install, so no rule
// makes an update due there; the reason names the checkout rather than a hold
// the town could never leave.
func TestUpdateDueRefusesATownWithoutASource(t *testing.T) {
	t.Parallel()

	const target = "a1b2c3"
	noon := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		now   time.Time
		facts UpdateFacts
	}{
		{
			name:  "main unmoved and nothing waiting",
			now:   noon,
			facts: UpdateFacts{SourceMissing: true},
		},
		{
			name: "main moved with a landing waiting",
			now:  noon,
			facts: UpdateFacts{
				SourceMissing: true, MainMoved: true, Waiting: 2,
				LastEnded: noon.Add(-4 * time.Hour),
			},
		},
		{
			name: "the last run failed on main's target",
			now:  noon,
			facts: UpdateFacts{
				SourceMissing: true, LastOutcome: update.OutcomeFailed, LastTarget: target,
				LastStarted: noon.AddDate(0, 0, -1), LastEnded: noon.AddDate(0, 0, -1).Add(time.Minute),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			due, reason := updateDue(tt.now, testUpdateSettings, tt.facts)
			if due {
				t.Fatalf("updateDue() due = true (%q), want false: the town cannot run an update", reason)
			}
			if !strings.Contains(reason, "no gt source checkout") {
				t.Errorf("updateDue() reason = %q, want it to name the missing checkout", reason)
			}
		})
	}
}

// The reader is true only for the latest hold being "nothing due" and fresh: a
// decision an hour old means the patrol stopped deciding.
func TestUpdateNothingDue(t *testing.T) {
	t.Parallel()

	notedAt := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		setup func(d *Daemon)
		now   time.Time
		want  bool
	}{
		{"nothing due noted at now reads true", func(d *Daemon) { d.noteUpdateNotDue(updateNotDueNothing) }, notedAt, true},
		{"nothing due noted exactly the fresh window ago reads true", func(d *Daemon) { d.noteUpdateNotDue(updateNotDueNothing) }, notedAt.Add(updateNothingDueFresh), true},
		{"nothing due noted fresh plus one second ago reads false", func(d *Daemon) { d.noteUpdateNotDue(updateNotDueNothing) }, notedAt.Add(updateNothingDueFresh + time.Second), false},
		{"another hold noted reads false", func(d *Daemon) { d.noteUpdateNotDue("town in standby: x") }, notedAt, false},
		{"nothing due then another hold reads false", func(d *Daemon) {
			d.noteUpdateNotDue(updateNotDueNothing)
			d.noteUpdateNotDue("town in standby: x")
		}, notedAt, false},
		{"nothing due then cleared reads false", func(d *Daemon) {
			d.noteUpdateNotDue(updateNotDueNothing)
			d.clearUpdateNotDue()
		}, notedAt, false},
		{"zero daemon reads false", func(*Daemon) {}, notedAt, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := &Daemon{logger: discardLogger, clock: clockwork.NewFakeClockAt(notedAt)}
			tt.setup(d)
			if got := d.updateNothingDue(tt.now); got != tt.want {
				t.Errorf("updateNothingDue(%v) = %v, want %v", tt.now, got, tt.want)
			}
		})
	}
}

func TestUpdateNeverDueUnderStandbyRunningPendingOrDisabled(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	dueFacts := UpdateFacts{
		MainMoved: true,
		Waiting:   1,
		LastEnded: now.Add(-4 * time.Hour),
	}

	due, reason := updateDue(now, testUpdateSettings, dueFacts)
	if !due {
		t.Fatalf("baseline updateDue() = false (%q), want the event rule to fire", reason)
	}
	if !strings.Contains(reason, "main moved") {
		t.Fatalf("baseline updateDue() reason = %q, want it to name main moved", reason)
	}

	tests := []struct {
		name       string
		settings   config.UpdateSettings
		facts      UpdateFacts
		wantReason string
	}{
		{"disabled", config.UpdateSettings{MinInterval: 3 * time.Hour, MaxRuntime: 2 * time.Hour}, dueFacts, "disabled"},
		{"standby", testUpdateSettings, UpdateFacts{Standby: "operator hold", MainMoved: true, Waiting: 1, LastEnded: now.Add(-4 * time.Hour)}, "operator hold"},
		{"running", testUpdateSettings, UpdateFacts{Running: true, MainMoved: true, Waiting: 1, LastEnded: now.Add(-4 * time.Hour)}, "in progress"},
		{"install pending", testUpdateSettings, UpdateFacts{InstallPending: true, MainMoved: true, Waiting: 1, LastEnded: now.Add(-4 * time.Hour)}, "install"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			due, reason := updateDue(now, tt.settings, tt.facts)
			if due {
				t.Fatalf("updateDue() = true, want false under %s", tt.name)
			}
			if !strings.Contains(reason, tt.wantReason) {
				t.Errorf("updateDue() reason = %q, want it to name %q", reason, tt.wantReason)
			}
		})
	}
}
