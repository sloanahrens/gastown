package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/dashboard"
)

func pctAt(v float64) *float64         { return &v }
func instantAt(t time.Time) *time.Time { return &t }

func TestClaudePlanSamplesFromRows(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	fiveReset, weekReset := base.Add(3*time.Hour), base.Add(72*time.Hour)
	row := func(off time.Duration, sevenPct float64) beads.Sample {
		return beads.Sample{At: base.Add(off), FiveHourPct: pctAt(41), FiveHourResetsAt: instantAt(fiveReset),
			SevenDayPct: pctAt(sevenPct), SevenDayResetsAt: instantAt(weekReset)}
	}
	drop := func(edit func(*beads.Sample)) beads.Sample {
		s := row(0, 9)
		edit(&s)
		return s
	}
	sample := func(off time.Duration, sevenPct float64) dashboard.ClaudePlanSample {
		return dashboard.ClaudePlanSample{T: base.Add(off).Unix(), FiveHour: 41, SevenDay: sevenPct, FiveHourResetsAt: fiveReset.Unix(), SevenDayResetsAt: weekReset.Unix()}
	}
	cases := []struct {
		name string
		rows []beads.Sample
		want []dashboard.ClaudePlanSample
	}{
		{"complete rows come back oldest first", []beads.Sample{row(2*time.Minute, 12), row(0, 10), row(time.Minute, 11)},
			[]dashboard.ClaudePlanSample{sample(0, 10), sample(time.Minute, 11), sample(2*time.Minute, 12)}},
		{"a row with no time is skipped", []beads.Sample{drop(func(s *beads.Sample) { s.At = time.Time{} }), row(time.Minute, 10)},
			[]dashboard.ClaudePlanSample{sample(time.Minute, 10)}},
		{"a row with no seven-day percentage is skipped", []beads.Sample{drop(func(s *beads.Sample) { s.SevenDayPct = nil }), row(time.Minute, 10)},
			[]dashboard.ClaudePlanSample{sample(time.Minute, 10)}},
		{"a row with no seven-day reset is skipped", []beads.Sample{drop(func(s *beads.Sample) { s.SevenDayResetsAt = nil }), row(time.Minute, 10)},
			[]dashboard.ClaudePlanSample{sample(time.Minute, 10)}},
		{"a row with a zero seven-day reset is skipped", []beads.Sample{drop(func(s *beads.Sample) { s.SevenDayResetsAt = instantAt(time.Time{}) }), row(time.Minute, 10)},
			[]dashboard.ClaudePlanSample{sample(time.Minute, 10)}},
		{"a row without five-hour fields is kept with them at zero", []beads.Sample{drop(func(s *beads.Sample) { s.FiveHourPct, s.FiveHourResetsAt = nil, nil })},
			[]dashboard.ClaudePlanSample{{T: base.Unix(), SevenDay: 9, SevenDayResetsAt: weekReset.Unix()}}},
		{"a zero five-hour reset reads as no reset", []beads.Sample{drop(func(s *beads.Sample) { s.FiveHourResetsAt = instantAt(time.Time{}) })},
			[]dashboard.ClaudePlanSample{{T: base.Unix(), FiveHour: 41, SevenDay: 9, SevenDayResetsAt: weekReset.Unix()}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := claudePlanSamplesFromRows(c.rows); !reflect.DeepEqual(got, c.want) {
				t.Errorf("claudePlanSamplesFromRows() = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestLoadClaudePlanSamples(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	fiveReset, weekReset := now.Add(3*time.Hour), now.Add(72*time.Hour)
	claudeRow := func(at time.Time, sevenPct float64) beads.Sample {
		return beads.Sample{Kind: beads.SampleKindClaudePlan, At: at, FiveHourPct: pctAt(41), FiveHourResetsAt: instantAt(fiveReset),
			SevenDayPct: pctAt(sevenPct), SevenDayResetsAt: instantAt(weekReset)}
	}
	sample := func(at time.Time, sevenPct float64) dashboard.ClaudePlanSample {
		return dashboard.ClaudePlanSample{T: at.Unix(), FiveHour: 41, SevenDay: sevenPct, FiveHourResetsAt: fiveReset.Unix(), SevenDayResetsAt: weekReset.Unix()}
	}

	t.Run("rows inside the 90-day window come back as samples, oldest first", func(t *testing.T) {
		t.Parallel()
		store := beadsfake.New()
		for _, r := range []beads.Sample{
			claudeRow(now.Add(-time.Minute), 12),
			claudeRow(now.AddDate(0, 0, -10), 20),
			claudeRow(now.AddDate(0, 0, -89), 30),
			claudeRow(now.AddDate(0, 0, -91), 99),
		} {
			if err := store.WriteCostSample(t.Context(), r); err != nil {
				t.Fatalf("WriteCostSample: %v", err)
			}
		}
		d := &Daemon{clock: clockwork.NewFakeClockAt(now), openCostSampleBeads: func() beads.Client { return store }}
		got, err := d.loadClaudePlanSamples(t.Context())
		if err != nil {
			t.Fatalf("loadClaudePlanSamples() error = %v, want nil", err)
		}
		want := []dashboard.ClaudePlanSample{sample(now.AddDate(0, 0, -89), 30), sample(now.AddDate(0, 0, -10), 20), sample(now.Add(-time.Minute), 12)}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("loadClaudePlanSamples() = %+v, want %+v", got, want)
		}
	})

	t.Run("a store that does not open is an error, not no samples", func(t *testing.T) {
		t.Parallel()
		d := &Daemon{clock: clockwork.NewFakeClockAt(now)}
		got, err := d.loadClaudePlanSamples(t.Context())
		if err == nil {
			t.Fatalf("loadClaudePlanSamples() error = nil, want the store's open error")
		}
		if got != nil {
			t.Errorf("loadClaudePlanSamples() samples = %+v, want none on error", got)
		}
	})

	t.Run("a failing read is an error, not no samples", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("bd sample list: connection refused")
		store := beadsfake.New()
		store.FailWith("sample list", boom)
		d := &Daemon{clock: clockwork.NewFakeClockAt(now), openCostSampleBeads: func() beads.Client { return store }}
		got, err := d.loadClaudePlanSamples(t.Context())
		if !errors.Is(err, boom) {
			t.Fatalf("loadClaudePlanSamples() error = %v, want %v", err, boom)
		}
		if got != nil {
			t.Errorf("loadClaudePlanSamples() samples = %+v, want none on error", got)
		}
	})

	t.Run("no rows is no samples and no error", func(t *testing.T) {
		t.Parallel()
		store := beadsfake.New()
		d := &Daemon{clock: clockwork.NewFakeClockAt(now), openCostSampleBeads: func() beads.Client { return store }}
		got, err := d.loadClaudePlanSamples(t.Context())
		if err != nil {
			t.Fatalf("loadClaudePlanSamples() error = %v, want nil", err)
		}
		if len(got) != 0 {
			t.Errorf("loadClaudePlanSamples() = %+v, want no samples", got)
		}
	})
}

// TestClaudeWeeksIsAHeartbeatStep finds the claude-weeks step by name. It is
// upkeep, not lifecycle, so an E-stopped town keeps its weekly history, and
// running it saves the closed week of the store's rows under the town.
func TestClaudeWeeksIsAHeartbeatStep(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	reset := now.Add(-time.Hour) // the week closed an hour ago

	var step *heartbeatStep
	names := make([]string, 0, len(heartbeatSteps))
	for i := range heartbeatSteps {
		names = append(names, heartbeatSteps[i].name)
		if heartbeatSteps[i].name == "claude-weeks" {
			step = &heartbeatSteps[i]
		}
	}
	if step == nil {
		t.Fatal(`heartbeatSteps has no step named "claude-weeks"`)
	}
	if i := slices.Index(names, "claude-weeks"); i < 1 || names[i-1] != "red-hold" {
		t.Errorf("heartbeat steps = %v, want claude-weeks right after red-hold", names)
	}
	if step.lifecycle {
		t.Errorf("claude-weeks is lifecycle, want upkeep: an E-stopped town keeps its weekly history")
	}

	town, store := t.TempDir(), beadsfake.New()
	row := beads.Sample{Kind: beads.SampleKindClaudePlan, At: reset.AddDate(0, 0, -1), SevenDayPct: pctAt(35), SevenDayResetsAt: instantAt(reset)}
	if err := store.WriteCostSample(t.Context(), row); err != nil {
		t.Fatalf("WriteCostSample: %v", err)
	}
	var logs bytes.Buffer
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0), clock: clockwork.NewFakeClockAt(now), openCostSampleBeads: func() beads.Client { return store }}
	step.run(d)

	data, err := os.ReadFile(filepath.Join(town, ".runtime", "claude-plan", "weeks.jsonl"))
	if err != nil {
		t.Fatalf("reading the weekly history: %v; log = %q", err, logs.String())
	}
	want := fmt.Sprintf(`{"start_at":%d,"resets_at":%d,"final_pct":35}`+"\n", reset.AddDate(0, 0, -7).Unix(), reset.Unix())
	if string(data) != want {
		t.Errorf("weekly history = %q, want %q", data, want)
	}
}

func TestSaveClaudeWeeksStep(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	reset := now.Add(-time.Hour) // the week closed an hour ago
	row := func(at time.Time, sevenPct float64) beads.Sample {
		return beads.Sample{Kind: beads.SampleKindClaudePlan, At: at, SevenDayPct: pctAt(sevenPct), SevenDayResetsAt: instantAt(reset)}
	}
	run := func(t *testing.T, town string, store beads.Client) string {
		var logs bytes.Buffer
		(&Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0), clock: clockwork.NewFakeClockAt(now), openCostSampleBeads: func() beads.Client { return store }}).saveClaudeWeeks(t.Context())
		return logs.String()
	}
	weeksPath := func(town string) string { return filepath.Join(town, ".runtime", "claude-plan", "weeks.jsonl") }

	t.Run("rows of a closed week are saved to the history under the town", func(t *testing.T) {
		t.Parallel()
		town, store := t.TempDir(), beadsfake.New()
		for _, r := range []beads.Sample{row(reset.AddDate(0, 0, -2), 20), row(reset.AddDate(0, 0, -1), 35)} {
			if err := store.WriteCostSample(t.Context(), r); err != nil {
				t.Fatalf("WriteCostSample: %v", err)
			}
		}
		run(t, town, store)
		data, err := os.ReadFile(weeksPath(town))
		if err != nil {
			t.Fatalf("reading the weekly history: %v", err)
		}
		want := fmt.Sprintf(`{"start_at":%d,"resets_at":%d,"final_pct":35}`+"\n", reset.AddDate(0, 0, -7).Unix(), reset.Unix())
		if string(data) != want {
			t.Errorf("weekly history = %q, want %q", data, want)
		}
	})

	t.Run("a failing load is logged and writes no history", func(t *testing.T) {
		t.Parallel()
		town, store := t.TempDir(), beadsfake.New()
		boom := errors.New("bd sample list: connection refused")
		store.FailWith("sample list", boom)
		if logs := run(t, town, store); !strings.Contains(logs, boom.Error()) {
			t.Errorf("log = %q, want the load error %q", logs, boom.Error())
		}
		if _, err := os.Stat(weeksPath(town)); !os.IsNotExist(err) {
			t.Errorf("weekly history stat error = %v, want it absent", err)
		}
	})

	t.Run("a failing save is logged and writes no history", func(t *testing.T) {
		t.Parallel()
		town, store := t.TempDir(), beadsfake.New()
		// A regular file where the runtime directory goes fails the history read before any write.
		if err := os.WriteFile(filepath.Join(town, ".runtime"), nil, 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := store.WriteCostSample(t.Context(), row(reset.AddDate(0, 0, -1), 35)); err != nil {
			t.Fatalf("WriteCostSample: %v", err)
		}
		if logs := run(t, town, store); strings.Count(logs, "\n") != 1 || !strings.Contains(logs, "weeks.jsonl") {
			t.Errorf("log = %q, want one line naming weeks.jsonl", logs)
		}
	})

	t.Run("no samples writes no history and logs nothing", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		if logs := run(t, town, beadsfake.New()); logs != "" {
			t.Errorf("log = %q, want no line", logs)
		}
		if _, err := os.Stat(filepath.Join(town, ".runtime")); !os.IsNotExist(err) {
			t.Errorf("runtime directory stat error = %v, want it absent", err)
		}
	})
}
