package daemon

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

// jobOverdueNow is the tick every collection in these tests judges against, so
// no test reads the wall clock.
var jobOverdueNow = time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

// jobOverdueItems runs the job-overdue collector once over readings.
func jobOverdueItems(t *testing.T, f *attentionFixture, readings []JobReading) []attention.Item {
	t.Helper()
	f.src.jobList = func(time.Time) ([]JobReading, error) { return readings, nil }
	c := collectorFor(t, f.src, attention.KindJobOverdue)
	items, err := c.collect(context.Background())
	if err != nil {
		t.Fatalf("collector: %v", err)
	}
	return items
}

// An overdue wake job raises one item under the wake key, naming its last run
// age and cadence and resolving through attention.RuleFor to job.overdue_wake;
// the same job on the next tick, run again, raises none (gt-obe5qp).
func TestJobOverdueAttention(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, jobOverdueNow)

	overdue := JobReading{Name: "dolt_gc", State: "overdue", LastRun: jobOverdueNow.Add(-3 * time.Hour), Cadence: time.Hour}
	items := jobOverdueItems(t, f, []JobReading{
		overdue,
		{Name: "dolt_backup", State: "ok", LastRun: jobOverdueNow.Add(-time.Hour), Cadence: 24 * time.Hour},
	})
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one for the overdue job only", items)
	}
	it := items[0]
	if want := jobOverdueWakePrefix + "dolt_gc"; it.Key != want || it.Kind != attention.KindJobOverdue || it.Severity != attention.SeverityLow {
		t.Errorf("item = %+v, want a low job-overdue item keyed the wake key %q", it, want)
	}
	if rule := attention.RuleFor(it); rule != attention.RuleJobOverdueWake {
		t.Errorf("RuleFor(%q) = %q, want %q", it.Key, rule, attention.RuleJobOverdueWake)
	}
	for _, want := range []string{"dolt_gc", "3h0m", "1h0m0s"} {
		if !strings.Contains(it.Summary, want) {
			t.Errorf("summary %q does not name %q", it.Summary, want)
		}
	}

	ranAgain := overdue
	ranAgain.State = "ok"
	ranAgain.LastRun = jobOverdueNow.Add(-time.Minute)
	if items := jobOverdueItems(t, f, []JobReading{ranAgain}); len(items) != 0 {
		t.Errorf("a job that ran again still raises %+v, want the item cleared", items)
	}

	// An overdue job with no recorded run has the zero last-run time: its
	// summary names no run time and keeps its cadence, not an age since year 1
	// (gt-03w0mb).
	neverRun := JobReading{Name: "cache_trim", State: "overdue", Cadence: time.Hour}
	items = jobOverdueItems(t, f, []JobReading{neverRun})
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one for the overdue job with no run", items)
	}
	const wantSummary = "maintenance job cache_trim is overdue: no run recorded, cadence 1h0m0s"
	if items[0].Summary != wantSummary {
		t.Errorf("summary = %q, want %q", items[0].Summary, wantSummary)
	}
}

// TestJobOverdueSummaryNamesTheDeadline: a job judged by its recorded next-due
// time names the missed deadline, never the 24h cadence (gt-clk042).
func TestJobOverdueSummaryNamesTheDeadline(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 22, 46, 32, 0, time.UTC)
	reading := JobReading{
		Name:    "registry_images_prune",
		State:   jobStateOverdue,
		LastRun: time.Date(2026, 12, 7, 20, 30, 12, 0, time.UTC),
		Due:     time.Date(2026, 12, 7, 22, 45, 12, 0, time.UTC),
		Cadence: 24 * time.Hour,
	}
	items := jobOverdueItems(t, newAttentionFixture(t, now), []JobReading{reading})
	const want = "maintenance job registry_images_prune is overdue: the next run was due 1m ago (last run 2h16m ago)"
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one for the overdue job", items)
	}
	if got := items[0].Summary; got != want {
		t.Errorf("summary = %q, want %q: the missed deadline, not the cadence", got, want)
	}
}

// TestJobOverdueSummaryKeepsCadenceText: a job judged by its cadence keeps the
// last-run-and-cadence text, and an overdue job with a recorded due but no run
// keeps the no-run text (gt-clk042).
func TestJobOverdueSummaryKeepsCadenceText(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 22, 46, 32, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		reading JobReading
		want    string
	}{
		{
			name:    "cadence judged",
			reading: JobReading{Name: "cache_trim", State: jobStateOverdue, LastRun: now.Add(-3 * time.Hour), Cadence: time.Hour},
			want:    "maintenance job cache_trim is overdue: last run 3h0m ago, cadence 1h0m0s",
		},
		{
			name:    "due with no run recorded",
			reading: JobReading{Name: "registry_images_prune", State: jobStateOverdue, Due: now.Add(-time.Hour), Cadence: 24 * time.Hour},
			want:    "maintenance job registry_images_prune is overdue: no run recorded, cadence 24h0m0s",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			items := jobOverdueItems(t, newAttentionFixture(t, now), []JobReading{tc.reading})
			if len(items) != 1 {
				t.Fatalf("items = %+v, want one for the overdue job", items)
			}
			if got := items[0].Summary; got != tc.want {
				t.Errorf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}

// The wake key is raised only for the jobs of jobOverdueWakeJobs, and only
// once now is more than twice their cadence past their last run: one test row
// per entry of that table, each resolving through attention.RuleFor to
// job.overdue_wake. Every other key resolves to the info rule (gt-obe5qp).
func TestJobOverdueWake(t *testing.T) {
	t.Parallel()

	// The table is pinned whole: a job added to or removed from it needs this
	// list and its row changed together, or the job silently loses the wake
	// key and the overseer is never woken (gt-eajich).
	if got, want := slices.Sorted(maps.Keys(jobOverdueWakeJobs)), []string{"dolt_gc", "duty:backup", "nightly_backups"}; !slices.Equal(got, want) {
		t.Fatalf("jobOverdueWakeJobs names %q, want %q: a job added to or removed from the table needs this list and its row changed together", got, want)
	}

	// The row per entry of the wake table, at the cadence each job runs at:
	// dolt_gc is the weekly maintenance gc, duty:backup the nightly backup duty,
	// and nightly_backups the folded nightly backup row.
	wakeRows := map[string]struct {
		cadence time.Duration
		age     time.Duration
	}{
		"dolt_gc":         {cadence: MaintenanceGCCadence, age: 3 * MaintenanceGCCadence},
		"duty:backup":     {cadence: 24 * time.Hour, age: 3 * 24 * time.Hour},
		"nightly_backups": {cadence: 24 * time.Hour, age: 3 * 24 * time.Hour},
	}
	for name := range jobOverdueWakeJobs {
		row, ok := wakeRows[name]
		if !ok {
			t.Fatalf("jobOverdueWakeJobs names %q with no test row", name)
		}
		t.Run("wake/"+name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, jobOverdueNow)
			items := jobOverdueItems(t, f, []JobReading{{
				Name:    name,
				State:   jobStateOverdue,
				LastRun: jobOverdueNow.Add(-row.age),
				Cadence: row.cadence,
			}})
			if len(items) != 1 {
				t.Fatalf("items = %+v, want one for %s", items, name)
			}
			if got, want := items[0].Key, jobOverdueWakePrefix+name; got != want {
				t.Errorf("key = %q, want the wake key %q", got, want)
			}
			if rule := attention.RuleFor(items[0]); rule != attention.RuleJobOverdueWake {
				t.Errorf("RuleFor(%q) = %q, want %q", items[0].Key, rule, attention.RuleJobOverdueWake)
			}
		})
	}

	for _, tc := range []struct {
		name    string
		reading JobReading
	}{
		{
			// Overdue, but the last run is an hour short of two cadences.
			name:    "waking job before two cadences",
			reading: JobReading{Name: "dolt_gc", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-(2*MaintenanceGCCadence - time.Hour)), Cadence: MaintenanceGCCadence},
		},
		{
			// Exactly two cadences is not "more than twice".
			name:    "waking job at exactly two cadences",
			reading: JobReading{Name: "duty:backup", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-48 * time.Hour), Cadence: 24 * time.Hour},
		},
		{
			// The backup duty an hour short of two cadences keeps the info key: the
			// wake waits for the second cadence to lapse (gt-tovu8m).
			name:    "duty backup before two cadences",
			reading: JobReading{Name: "duty:backup", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-(2*24*time.Hour - time.Hour)), Cadence: 24 * time.Hour},
		},
		{
			// The retired dolt_backup row names no wake job now, so an overdue
			// reading of it keeps the info key however late (gt-tovu8m).
			name:    "retired dolt_backup past two cadences",
			reading: JobReading{Name: "dolt_backup", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-3 * 24 * time.Hour), Cadence: 24 * time.Hour},
		},
		{
			// A cadence that says nothing proves no missed cadence: the key
			// stays the info one however old the last run.
			name:    "waking job with no cadence",
			reading: JobReading{Name: "dolt_gc", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-100 * time.Hour)},
		},
		{
			// A job outside the wake table keeps the info key however late.
			name:    "other job past two cadences",
			reading: JobReading{Name: "cache_trim", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-100 * time.Hour), Cadence: time.Hour},
		},
	} {
		t.Run("info/"+tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, jobOverdueNow)
			items := jobOverdueItems(t, f, []JobReading{tc.reading})
			if len(items) != 1 {
				t.Fatalf("items = %+v, want one for %s", items, tc.reading.Name)
			}
			if got, want := items[0].Key, "job-overdue:"+tc.reading.Name; got != want {
				t.Errorf("key = %q, want the info key %q", got, want)
			}
			if rule := attention.RuleFor(items[0]); rule != attention.RuleJobOverdue {
				t.Errorf("RuleFor(%q) = %q, want %q", items[0].Key, rule, attention.RuleJobOverdue)
			}
		})
	}
}

// An overdue per-database gc duty raises the wake key on its state alone, so
// the overseer wakes even with a recent last run; an ok one raises nothing
// (gt-n3cwnr).
func TestJobOverdueDutyGCWake(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		reading JobReading
		key     string
		rule    string
	}{
		{
			// The last run is recent and the cadence large: only the state wakes it.
			name:    "overdue gc duty wakes",
			reading: JobReading{Name: JobOverdueDutyGCPrefix + "hm", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-time.Hour), Cadence: 192 * time.Hour},
			key:     jobOverdueWakePrefix + JobOverdueDutyGCPrefix + "hm",
			rule:    attention.RuleJobOverdueWake,
		},
		{
			name:    "overdue backup duty keeps the info key",
			reading: JobReading{Name: "duty:backup", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-time.Hour), Cadence: 24 * time.Hour},
			key:     "job-overdue:duty:backup",
			rule:    attention.RuleJobOverdue,
		},
		{
			// The reconciler judged no backup, so the row is unknown and failed with
			// no recorded run: the wake raises (gt-tovu8m).
			name:    "unknown failed backup duty wakes",
			reading: JobReading{Name: "duty:backup", State: jobStateUnknown, Outcome: jobOutcomeFailed, Cadence: 24 * time.Hour},
			key:     jobOverdueWakePrefix + "duty:backup",
			rule:    attention.RuleJobOverdueWake,
		},
		{
			name:    "overdue archive duty keeps the info key",
			reading: JobReading{Name: "duty:archive", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-time.Hour), Cadence: 7 * 24 * time.Hour},
			key:     "job-overdue:duty:archive",
			rule:    attention.RuleJobOverdue,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			items := jobOverdueItems(t, newAttentionFixture(t, jobOverdueNow), []JobReading{tc.reading})
			if len(items) != 1 {
				t.Fatalf("items = %+v, want one for %s", items, tc.reading.Name)
			}
			if got := items[0].Key; got != tc.key {
				t.Errorf("key = %q, want %q", got, tc.key)
			}
			if rule := attention.RuleFor(items[0]); rule != tc.rule {
				t.Errorf("RuleFor(%q) = %q, want %q", items[0].Key, rule, tc.rule)
			}
		})
	}

	t.Run("ok gc duty raises nothing", func(t *testing.T) {
		t.Parallel()
		reading := JobReading{Name: JobOverdueDutyGCPrefix + "hm", State: "ok", LastRun: jobOverdueNow.Add(-time.Minute), Cadence: 192 * time.Hour}
		if items := jobOverdueItems(t, newAttentionFixture(t, jobOverdueNow), []JobReading{reading}); len(items) != 0 {
			t.Errorf("items = %+v, want none for an ok gc duty", items)
		}
	})
}

// A job whose newest outcome failed raises one item even when it is not
// overdue; a job both overdue and failed raises one item, not two; a later ok
// outcome clears it, and a row neither overdue nor failed raises nothing.
func TestJobOverdueAttentionFailed(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, jobOverdueNow)
	failed := JobReading{Name: "cache_trim", State: "ok", Outcome: "failed", LastRun: jobOverdueNow.Add(-2 * time.Hour), Cadence: 24 * time.Hour}
	// A recorded due time does not replace the failed text (gt-clk042).
	failed.Due = jobOverdueNow.Add(-time.Hour)
	for _, tc := range []struct {
		name    string
		reading JobReading
		want    int
	}{
		{"failed not overdue", failed, 1},
		{"overdue and failed", JobReading{Name: "cache_trim", State: jobStateOverdue, Outcome: "failed", LastRun: jobOverdueNow.Add(-3 * time.Hour), Cadence: 24 * time.Hour}, 1},
		{"ok outcome", JobReading{Name: "cache_trim", State: "ok", Outcome: "ok", LastRun: jobOverdueNow.Add(-time.Minute), Cadence: 24 * time.Hour}, 0},
		{"refused outcome", JobReading{Name: "cache_trim", State: "ok", Outcome: "refused", LastRun: jobOverdueNow.Add(-time.Minute), Cadence: 24 * time.Hour}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := jobOverdueItems(t, f, []JobReading{tc.reading})
			if len(items) != tc.want {
				t.Fatalf("items = %+v, want %d", items, tc.want)
			}
			if tc.want == 1 && (items[0].Key != "job-overdue:cache_trim" || items[0].Kind != attention.KindJobOverdue || items[0].Severity != attention.SeverityLow) {
				t.Errorf("item = %+v, want a low job-overdue item keyed job-overdue:cache_trim", items[0])
			}
		})
	}

	// The failed text says the job failed and when it ran; a failed row with no
	// run time says so rather than naming a bogus age.
	for _, tc := range []struct {
		reading JobReading
		want    string
	}{
		{failed, "2h0m"},
		{JobReading{Name: "cache_trim", State: "unknown", Outcome: jobOutcomeFailed}, "no run time recorded"},
	} {
		items := jobOverdueItems(t, f, []JobReading{tc.reading})
		if len(items) != 1 || !strings.Contains(items[0].Summary, "failed") || !strings.Contains(items[0].Summary, tc.want) {
			t.Errorf("items = %+v, want one summary naming failed and %q", items, tc.want)
		}
	}
}

// An operator hold parks the spec dispatcher's ticker on purpose, so a lapsed
// spec_dispatch cadence is the hold and not a fault: an overdue spec_dispatch
// reading raises nothing under a hold, while a failed one, an overdue reading
// of another job, an empty hold reason and no hold wired all raise (gt-h3s6hc).
func TestJobOverdueHeldDispatch(t *testing.T) {
	t.Parallel()
	held := func() string { return "operator dispatch hold" }
	specOverdue := JobReading{Name: specDispatchJobName, State: jobStateOverdue, LastRun: jobOverdueNow.Add(-13 * time.Minute), Cadence: time.Minute}
	specFailed := specOverdue
	specFailed.Outcome = jobOutcomeFailed
	otherOverdue := JobReading{Name: "cache_trim", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-3 * time.Hour), Cadence: time.Hour}

	for _, tc := range []struct {
		name    string
		hold    func() string
		reading JobReading
		want    string
	}{
		{"held dispatch stays quiet", held, specOverdue, ""},
		{"held other job still raises", held, otherOverdue, "job-overdue:cache_trim"},
		{"held failed dispatch still raises", held, specFailed, "job-overdue:" + specDispatchJobName},
		{"empty hold reason raises", func() string { return "" }, specOverdue, "job-overdue:" + specDispatchJobName},
		{"nil hold raises", nil, specOverdue, "job-overdue:" + specDispatchJobName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, jobOverdueNow)
			f.src.dispatchHold = tc.hold
			items := jobOverdueItems(t, f, []JobReading{tc.reading})
			if tc.want == "" {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none: %s", items, tc.name)
				}
				return
			}
			if len(items) != 1 || items[0].Key != tc.want {
				t.Fatalf("items = %+v, want one keyed %q", items, tc.want)
			}
		})
	}
}

// A paused landing worker records no run, so its lapsed cadence is the hold (gt-7zmvjo).
func TestJobOverdueHeldLanding(t *testing.T) {
	t.Parallel()
	held := func() string { return "overseer: drain the queue" }
	landing := JobReading{Name: landingWorkerJobName, State: jobStateOverdue, LastRun: jobOverdueNow.Add(-12 * time.Minute), Cadence: time.Minute}
	for _, tc := range []struct {
		name    string
		hold    func() string
		reading JobReading
		want    []string
	}{
		{"held landing worker stays quiet", held, landing, nil},
		{"held other job still raises", held, JobReading{Name: "cache_trim", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-3 * time.Hour), Cadence: time.Hour}, []string{"job-overdue:cache_trim"}},
		{"held failed landing worker still raises", held, JobReading{Name: landingWorkerJobName, State: jobStateOverdue, Outcome: jobOutcomeFailed, LastRun: jobOverdueNow.Add(-12 * time.Minute), Cadence: time.Minute}, []string{"job-overdue:" + landingWorkerJobName}},
		{"empty hold reason raises", func() string { return "" }, landing, []string{"job-overdue:" + landingWorkerJobName}},
		{"nil hold raises", nil, landing, []string{"job-overdue:" + landingWorkerJobName}},
	} {
		f := newAttentionFixture(t, jobOverdueNow)
		f.src.landingHold = tc.hold
		var keys []string
		for _, it := range jobOverdueItems(t, f, []JobReading{tc.reading}) {
			keys = append(keys, it.Key)
		}
		if !slices.Equal(keys, tc.want) {
			t.Errorf("%s: keys = %q, want %q", tc.name, keys, tc.want)
		}
	}
}

func TestAttentionSourcesCarryTheLandingHold(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, jobOverdueNow)
	writeLandingHoldFile(t, f.d, "overseer: drain the queue\n")
	src := f.d.attentionSources(jobOverdueNow)
	if src.landingHold == nil || src.landingHold() != "overseer: drain the queue" {
		t.Fatal("landingHold does not return landing.hold's reason")
	}
}

// TestAttentionSourcesCarryAnyLandingHold pins the wiring for a non-file hold (gt-ivhcmr).
func TestAttentionSourcesCarryAnyLandingHold(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, jobOverdueNow)
	f.d.landingHolds.hold(landingHoldShutdownDrain)
	src := f.d.attentionSources(jobOverdueNow)
	if src.landingHold == nil || !strings.Contains(src.landingHold(), landingHoldShutdownDrain) {
		t.Fatal("landingHold does not name the shutdown-drain hold")
	}
	f.src.landingHold = src.landingHold
	landing := JobReading{Name: landingWorkerJobName, State: jobStateOverdue, LastRun: jobOverdueNow.Add(-12 * time.Minute), Cadence: time.Minute}
	if items := jobOverdueItems(t, f, []JobReading{landing}); len(items) != 0 {
		t.Errorf("a landing_worker under the shutdown drain raised %d items, want none", len(items))
	}
}

// An idle town has nothing to roll, so a fresh nothing-due decision leaves an
// overdue update reading quiet; a failed reading, a stale decision, another job
// and a nil updateIdle raise (gt-bvr0cq).
func TestJobOverdueUpdateIdle(t *testing.T) {
	t.Parallel()
	idle := func(now time.Time) bool { return now.Equal(jobOverdueNow) }
	updateOverdue := JobReading{Name: updatePatrolJobName, State: jobStateOverdue, LastRun: jobOverdueNow.Add(-30 * time.Hour), Cadence: 24 * time.Hour}
	updateFailed := updateOverdue
	updateFailed.Outcome = jobOutcomeFailed
	otherOverdue := JobReading{Name: "cache_trim", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-3 * time.Hour), Cadence: time.Hour}
	for _, tc := range []struct {
		name    string
		idle    func(time.Time) bool
		reading JobReading
		want    string
	}{
		{"idle update stays quiet", idle, updateOverdue, ""},
		{"idle other job still raises", idle, otherOverdue, "job-overdue:cache_trim"},
		{"idle failed update still raises", idle, updateFailed, "job-overdue:" + updatePatrolJobName},
		{"stale or absent decision raises", func(time.Time) bool { return false }, updateOverdue, "job-overdue:" + updatePatrolJobName},
		{"nil idle raises", nil, updateOverdue, "job-overdue:" + updatePatrolJobName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, jobOverdueNow)
			f.src.updateIdle = tc.idle
			items := jobOverdueItems(t, f, []JobReading{tc.reading})
			if tc.want == "" {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none: %s", items, tc.name)
				}
				return
			}
			if len(items) != 1 || items[0].Key != tc.want {
				t.Fatalf("items = %+v, want one keyed %q", items, tc.want)
			}
		})
	}
}

// After a town hold lifts the spec dispatcher's last run is from before the
// hold, so it reads overdue by the whole length of the hold. Within the grace
// that matches the least grace of internal/jobs that is the hold's tail and
// raises nothing; past it, for a run recorded after the lift, a failed
// reading, and a nil or zero held time, the job raises as today (gt-87ot1n).
func TestJobOverdueAfterHold(t *testing.T) {
	t.Parallel()
	at := func(ts time.Time) func() time.Time { return func() time.Time { return ts } }
	spec := JobReading{Name: specDispatchJobName, State: jobStateOverdue, LastRun: jobOverdueNow.Add(-time.Hour), Cadence: time.Minute}
	failed, after := spec, spec
	failed.Outcome = jobOutcomeFailed
	after.LastRun = jobOverdueNow.Add(-30 * time.Second)
	other := JobReading{Name: "cache_trim", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-time.Hour), Cadence: time.Minute}
	for _, tc := range []struct {
		name   string
		heldAt func() time.Time
		job    JobReading
		want   bool
	}{
		{"one minute after the hold", at(jobOverdueNow.Add(-time.Minute)), spec, false},
		{"eleven minutes after the hold", at(jobOverdueNow.Add(-11 * time.Minute)), spec, true},
		{"a run recorded after the lift", at(jobOverdueNow.Add(-time.Minute)), after, true},
		{"zero held time", at(time.Time{}), spec, true},
		{"nil dispatchHeldAt", nil, spec, true},
		{"failed reading", at(jobOverdueNow.Add(-time.Minute)), failed, true},
		{"another job is not skipped", at(jobOverdueNow.Add(-time.Minute)), other, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, jobOverdueNow)
			f.src.dispatchHeldAt = tc.heldAt
			if items := jobOverdueItems(t, f, []JobReading{tc.job}); (len(items) == 1) != tc.want {
				t.Fatalf("items = %+v, want raise=%v", items, tc.want)
			}
		})
	}
}

// A daemon that has just started has not had time to record the spec
// dispatcher's run, so a spec_dispatch reading whose last run is from before
// the start raises nothing inside jobOverdueHoldGrace after it: the lapsed
// cadence is the restart, not a fault. Past the grace, for a run recorded after
// the start, a failed reading, another job's reading, and a nil or zero start
// the job raises as today (gt-mgdb77).
func TestJobOverdueAfterStart(t *testing.T) {
	t.Parallel()
	at := func(ts time.Time) func() time.Time { return func() time.Time { return ts } }
	spec := JobReading{Name: specDispatchJobName, State: jobStateOverdue, LastRun: jobOverdueNow.Add(-time.Hour), Cadence: time.Minute}
	failed, after := spec, spec
	failed.Outcome = jobOutcomeFailed
	after.LastRun = jobOverdueNow.Add(-30 * time.Second)
	other := JobReading{Name: "cache_trim", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-time.Hour), Cadence: time.Minute}
	for _, tc := range []struct {
		name      string
		startedAt func() time.Time
		job       JobReading
		want      bool
	}{
		{"one minute after the start", at(jobOverdueNow.Add(-time.Minute)), spec, false},
		{"eleven minutes after the start", at(jobOverdueNow.Add(-11 * time.Minute)), spec, true},
		{"a run recorded after the start", at(jobOverdueNow.Add(-time.Minute)), after, true},
		{"zero start time", at(time.Time{}), spec, true},
		{"nil daemonStartedAt", nil, spec, true},
		{"failed reading", at(jobOverdueNow.Add(-time.Minute)), failed, true},
		{"another job is not skipped", at(jobOverdueNow.Add(-time.Minute)), other, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, jobOverdueNow)
			f.src.daemonStartedAt = tc.startedAt
			if items := jobOverdueItems(t, f, []JobReading{tc.job}); (len(items) == 1) != tc.want {
				t.Fatalf("items = %+v, want raise=%v", items, tc.want)
			}
		})
	}
}

// A table ticker job last run before the start raises nothing until its first run is late (gt-65583t).
func TestJobOverdueTickerAfterStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, job        string
		start, last, now time.Time
		want             bool
	}{
		{"22:22 case, not yet late", "image_pins", jobOverdueNow.Add(-17 * time.Minute), jobOverdueNow.Add(-40 * time.Minute), jobOverdueNow, false},
		{"past start plus cadence plus grace", "image_pins", jobOverdueNow.Add(-17 * time.Minute), jobOverdueNow.Add(-40 * time.Minute), jobOverdueNow.Add(24 * time.Minute), true},
		{"restart loop, recent start", "image_pins", jobOverdueNow.Add(-5 * time.Minute), jobOverdueNow.Add(-71 * time.Minute), jobOverdueNow, true},
		{"not in the table", "cache_trim", jobOverdueNow.Add(-17 * time.Minute), jobOverdueNow.Add(-40 * time.Minute), jobOverdueNow, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, tc.now)
			f.src.daemonStartedAt = func() time.Time { return tc.start }
			items := jobOverdueItems(t, f, []JobReading{{Name: tc.job, State: jobStateOverdue, LastRun: tc.last, Cadence: 30 * time.Minute, Grace: 10 * time.Minute}})
			if (len(items) == 1) != tc.want || (tc.want && items[0].Key != "job-overdue:"+tc.job) {
				t.Fatalf("items = %+v, want raise=%v under job-overdue:%s", items, tc.want, tc.job)
			}
		})
	}
}

// doctor_dog is in the table, so its reading last run before the start raises
// nothing inside the bound; unlisted_patrol, a job outside the table, raises (gt-puc4qk).
func TestJobOverdueTickerTableHoldsDoctorDog(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ job, wantKey string }{
		{"doctor_dog", ""},
		{"unlisted_patrol", "job-overdue:unlisted_patrol"},
	} {
		t.Run(tc.job, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, jobOverdueNow)
			f.src.daemonStartedAt = func() time.Time { return jobOverdueNow.Add(-17 * time.Minute) }
			items := jobOverdueItems(t, f, []JobReading{{Name: tc.job, State: jobStateOverdue, LastRun: jobOverdueNow.Add(-40 * time.Minute), Cadence: 30 * time.Minute, Grace: 10 * time.Minute}})
			if tc.wantKey == "" && len(items) != 0 || tc.wantKey != "" && (len(items) != 1 || items[0].Key != tc.wantKey) {
				t.Fatalf("items = %+v, want %q", items, tc.wantKey)
			}
		})
	}
}

// The exported rule is pinned at the 22:22 case and just past its bound (gt-0923hn).
func TestTickerQuietAfterStartDirect(t *testing.T) {
	t.Parallel()
	start := jobOverdueNow.Add(-17 * time.Minute)
	last := jobOverdueNow.Add(-40 * time.Minute)
	for _, tc := range []struct {
		name string
		now  time.Time
		want bool
	}{
		{"22:22 case, not yet late", jobOverdueNow, true},
		{"just past start plus cadence plus grace", start.Add(30*time.Minute + 10*time.Minute + time.Second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := TickerQuietAfterStart("image_pins", last, false, 30*time.Minute, 10*time.Minute, start, tc.now); got != tc.want {
				t.Errorf("TickerQuietAfterStart = %v, want %v", got, tc.want)
			}
		})
	}
}

// The ticker start grace must leave these cases raising: a failed outcome, a
// zero start, a run after the start, a job outside the table and a wake job (gt-sog7vb).
func TestJobOverdueTickerStartGraceLeavesOtherCases(t *testing.T) {
	t.Parallel()
	base := JobReading{Name: "image_pins", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-40 * time.Minute), Cadence: 30 * time.Minute, Grace: 10 * time.Minute}
	baseStart := jobOverdueNow.Add(-17 * time.Minute)
	failed, afterStart, unlisted, gc := base, base, base, base
	failed.Outcome = jobOutcomeFailed
	afterStart.LastRun = jobOverdueNow.Add(-10 * time.Minute)
	unlisted.Name = "unlisted_patrol"
	gc.Name = "dolt_gc"
	gc.LastRun = jobOverdueNow.Add(-3 * base.Cadence)
	for _, tc := range []struct {
		name    string
		reading JobReading
		start   time.Time
		wantKey string
	}{
		{name: "failed outcome", reading: failed, start: baseStart, wantKey: "job-overdue:image_pins"},
		{name: "zero start", reading: base, start: time.Time{}, wantKey: "job-overdue:image_pins"},
		{name: "run after the start", reading: afterStart, start: baseStart, wantKey: "job-overdue:image_pins"},
		{name: "job outside the table", reading: unlisted, start: baseStart, wantKey: "job-overdue:unlisted_patrol"},
		{name: "wake job three cadences old", reading: gc, start: baseStart, wantKey: jobOverdueWakePrefix + "dolt_gc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, jobOverdueNow)
			f.src.daemonStartedAt = func() time.Time { return tc.start }
			items := jobOverdueItems(t, f, []JobReading{tc.reading})
			if len(items) != 1 || items[0].Key != tc.wantKey {
				t.Fatalf("items = %+v, want one item under %s", items, tc.wantKey)
			}
		})
	}
}

// The attention sources are built with the daemon's start time read from the
// state file it writes at startup, the same source townhealth reads: a saved
// start is answered, and a missing or unparsable state is the zero time, which
// skips nothing (gt-h9gvol).
func TestJobOverdueAfterStartWiring(t *testing.T) {
	t.Parallel()
	startedAt := jobOverdueNow.Add(-time.Hour)
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, root string)
		want  time.Time
	}{
		{"saved state", func(t *testing.T, root string) {
			t.Helper()
			if err := SaveState(root, &State{StartedAt: startedAt}); err != nil {
				t.Fatal(err)
			}
		}, startedAt},
		{"no state file", func(*testing.T, string) {}, time.Time{}},
		{"unparsable state", func(t *testing.T, root string) {
			t.Helper()
			file := StateFile(root)
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, jobOverdueNow)
			tc.write(t, f.d.config.TownRoot)
			src := f.d.attentionSources(jobOverdueNow)
			if src.daemonStartedAt == nil {
				t.Fatal("daemonStartedAt is not wired")
			}
			if got := src.daemonStartedAt(); !got.Equal(tc.want) {
				t.Errorf("daemonStartedAt = %v, want %v", got, tc.want)
			}
		})
	}
}

// The daemon records the time its ticker returned on the town hold, and the
// attention sources it builds read that same time: the skip is wired to the
// hold the dispatcher honours (gt-87ot1n).
func TestJobOverdueAfterHoldWiring(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, jobOverdueNow)
	writeOperatorHold(t, f.d.config.TownRoot)
	if f.d.triggerSpecDispatch() {
		t.Fatal("a tick started under the operator hold")
	}
	src := f.d.attentionSources(jobOverdueNow)
	if src.dispatchHeldAt == nil {
		t.Fatal("dispatchHeldAt is not wired")
	}
	if got := src.dispatchHeldAt(); !got.Equal(jobOverdueNow) {
		t.Errorf("dispatchHeldAt = %v, want the hold tick's time %v", got, jobOverdueNow)
	}
}

// With no list source wired the collector raises nothing and no error: only
// the daemon start code's wiring (gt-poy10l) can supply the list.
func TestJobOverdueAttentionSource(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, jobOverdueNow)
	c := collectorFor(t, f.src, attention.KindJobOverdue)
	if items, err := c.collect(context.Background()); err != nil || len(items) != 0 {
		t.Errorf("no source: items %+v, err %v, want neither", items, err)
	}
}

// An unreadable list raises one item keyed job-overdue:list naming the read
// failure, never a list with no overdue jobs, and the item clears on the tick
// the list reads again. The states that raise nothing are named rows, each
// with the reason it is silent (gt-1ytq9f).
func TestJobOverdueAttentionRefusals(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		reading JobReading
	}{
		{"no_cadence", JobReading{Name: "cache_trim", State: jobStateNoCadence}},
		{"never_run on a disabled patrol", JobReading{Name: "cloud_check", State: jobStateNeverRun, Cadence: time.Hour}},
		{"unknown with an absent source", JobReading{Name: "dolt_backup", State: jobStateUnknown, Cadence: 24 * time.Hour}},
	} {
		t.Run("silent/"+tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, jobOverdueNow)
			if items := jobOverdueItems(t, f, []JobReading{tc.reading}); len(items) != 0 {
				t.Errorf("items = %+v, want none: %s raises nothing", items, tc.name)
			}
		})
	}

	t.Run("unreadable list", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("patrol config: unexpected end of JSON")
		f := newAttentionFixture(t, jobOverdueNow)
		f.src.jobList = func(time.Time) ([]JobReading, error) { return nil, boom }
		c := collectorFor(t, f.src, attention.KindJobOverdue)
		items, err := c.collect(context.Background())
		if err != nil {
			t.Fatalf("collector: %v, a failed read is the item", err)
		}
		if len(items) != 1 {
			t.Fatalf("items = %+v, want one for the unreadable list", items)
		}
		it := items[0]
		if it.Key != jobOverdueListKey || it.Kind != attention.KindJobOverdue || it.Severity != attention.SeverityLow {
			t.Errorf("item = %+v, want a low job-overdue item keyed %q", it, jobOverdueListKey)
		}
		for _, want := range []string{"cannot be read", boom.Error()} {
			if !strings.Contains(it.Summary, want) {
				t.Errorf("summary %q does not name %q", it.Summary, want)
			}
		}

		// The next tick reads the list again, so the queue replaces the item.
		f.src.jobList = func(time.Time) ([]JobReading, error) { return nil, nil }
		next := collectAttention(context.Background(), attention.State{Items: items},
			[]attentionCollector{c}, func(string, ...any) {})
		if got, ok := attention.Find(attention.State{Items: next}, jobOverdueListKey); ok {
			t.Errorf("the list item survived a readable tick: %+v", got)
		}
	})
}

// A maintenance job whose patrol the daemon reports off raises no item even
// past its cadence; the same reading with the patrol on raises one (gt-9r7i8p).
func TestJobOverdueOffPatrol(t *testing.T) {
	t.Parallel()
	overdue := JobReading{Name: "main_branch_test", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-3 * time.Hour), Cadence: time.Hour}
	for _, tc := range []struct {
		off  bool
		want int
	}{{true, 0}, {false, 1}} {
		f := newAttentionFixture(t, jobOverdueNow)
		f.src.patrolOff = func(string) bool { return tc.off }
		items := jobOverdueItems(t, f, []JobReading{overdue})
		if len(items) != tc.want {
			t.Fatalf("patrol off=%v: items = %+v, want %d", tc.off, items, tc.want)
		}
	}
}

// The daemon's builder wires the skip to patrolOffReason: a patrol the town
// disables reads off and an active one reads on (gt-9r7i8p).
func TestJobOverdueOffWiring(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, jobOverdueNow)
	f.src.d.disabledPatrols = map[string]bool{"main_branch_test": true}
	src := f.src.d.attentionSources(jobOverdueNow)
	if src.patrolOff == nil || !src.patrolOff("main_branch_test") || src.patrolOff("dolt_gc") {
		t.Errorf("patrolOff nil or not reading disabled_patrols; want main_branch_test off, dolt_gc on")
	}
}

// The skip keeps what it must: a nil patrolOff skips nothing, an off job raises
// nothing even when it failed or is a wake job, and a wake job with no skip
// still raises its wake key (gt-wenfxj).
func TestJobOverdueOffKeeps(t *testing.T) {
	t.Parallel()
	off := func(string) bool { return true }
	for _, tc := range []struct {
		name    string
		off     func(string) bool
		reading JobReading
		want    string
	}{
		{"nil patrolOff keeps the overdue item", nil, JobReading{Name: "cache_trim", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-3 * time.Hour), Cadence: time.Hour}, "job-overdue:cache_trim"},
		{"off job both overdue and failed raises none", off, JobReading{Name: "cache_trim", State: jobStateOverdue, Outcome: jobOutcomeFailed, LastRun: jobOverdueNow.Add(-3 * time.Hour), Cadence: time.Hour}, ""},
		{"off failed job raises none", off, JobReading{Name: "cache_trim", State: "ok", Outcome: jobOutcomeFailed, LastRun: jobOverdueNow.Add(-2 * time.Hour), Cadence: 24 * time.Hour}, ""},
		{"off wake job raises none", off, JobReading{Name: "dolt_gc", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-3 * MaintenanceGCCadence), Cadence: MaintenanceGCCadence}, ""},
		{"nil patrolOff keeps the dolt_gc wake key", nil, JobReading{Name: "dolt_gc", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-3 * MaintenanceGCCadence), Cadence: MaintenanceGCCadence}, jobOverdueWakePrefix + "dolt_gc"},
		{"nil patrolOff keeps the duty:backup wake key", nil, JobReading{Name: "duty:backup", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-3 * 24 * time.Hour), Cadence: 24 * time.Hour}, jobOverdueWakePrefix + "duty:backup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, jobOverdueNow)
			f.src.patrolOff = tc.off
			items := jobOverdueItems(t, f, []JobReading{tc.reading})
			if tc.want == "" {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none", items)
				}
				return
			}
			if len(items) != 1 || items[0].Key != tc.want {
				t.Fatalf("items = %+v, want one keyed %q", items, tc.want)
			}
		})
	}
}

// TestJobListFromPassesTownRoot pins that the job list the daemon hands the
// collector reads the daemon's own town root at the tick's time. The list is
// passed in as a parameter, so the test never assigns JobListSource.
func TestJobListFromPassesTownRoot(t *testing.T) {
	t.Parallel()
	const townRoot = "/gt/job-town"
	d := &Daemon{config: &Config{TownRoot: townRoot}}
	var gotRoot string
	var gotNow time.Time
	read := d.jobListFrom(func(root string, now time.Time) ([]JobReading, error) {
		gotRoot, gotNow = root, now
		return nil, nil
	})
	if _, err := read(jobOverdueNow); err != nil {
		t.Fatalf("read: %v", err)
	}
	if gotRoot != townRoot {
		t.Errorf("list saw town root %q, want %q", gotRoot, townRoot)
	}
	if !gotNow.Equal(jobOverdueNow) {
		t.Errorf("list saw now %v, want %v", gotNow, jobOverdueNow)
	}
}

// TestJobListFromNilListStaysNil pins that a daemon with no job list source
// wired gets no list at all, so the job-overdue collector raises nothing.
func TestJobListFromNilListStaysNil(t *testing.T) {
	t.Parallel()
	d := &Daemon{config: &Config{TownRoot: "/gt/job-town"}}
	if read := d.jobListFrom(nil); read != nil {
		t.Errorf("jobListFrom(nil) = non-nil, want nil")
	}
}

// An overdue tier_sweep reading raises nothing while a configured sweep rig has
// a young in-flight mark: the cycle records its run when it ends, so a cycle
// longer than the cadence is its own work, not a fault (gt-yqd94y). A failed
// reading still raises, and no mark, an old mark or an unreadable mark (logged)
// raises as today; a nil reader or no configured rigs skips nothing.
func TestJobOverdueTierSweepInFlight(t *testing.T) {
	t.Parallel()
	young := tierSweepInFlightMark{SHA: "abc123", Started: jobOverdueNow.Add(-10 * time.Minute)}
	old := tierSweepInFlightMark{SHA: "abc123", Started: jobOverdueNow.Add(-tierSweepRunBudget)}
	unreadable := errors.New("parse mark: unexpected end of JSON input")
	overdue := JobReading{Name: tierSweepJobName, State: jobStateOverdue, LastRun: jobOverdueNow.Add(-45 * time.Minute), Cadence: 30 * time.Minute}
	failed := overdue
	failed.Outcome = jobOutcomeFailed
	other := JobReading{Name: "cache_trim", State: jobStateOverdue, LastRun: jobOverdueNow.Add(-3 * time.Hour), Cadence: time.Hour}
	// twoRigs is the configured set: alpha has no mark, gastown is the young one.
	twoRigs := func() []string { return []string{"alpha", "gastown"} }
	marks := func(byRig map[string]tierSweepInFlightMark) func(string) (tierSweepInFlightMark, error) {
		return func(rig string) (tierSweepInFlightMark, error) {
			if mark, ok := byRig[rig]; ok {
				return mark, nil
			}
			return tierSweepInFlightMark{}, fs.ErrNotExist
		}
	}
	for _, tc := range []struct {
		name    string
		rigs    func() []string
		read    func(string) (tierSweepInFlightMark, error)
		reading JobReading
		want    bool
		wantLog string
	}{
		{"a young mark on one configured rig skips the reading", twoRigs, marks(map[string]tierSweepInFlightMark{"gastown": young}), overdue, false, ""},
		{"a mark at the budget raises", twoRigs, marks(map[string]tierSweepInFlightMark{"gastown": old}), overdue, true, ""},
		{"no mark raises", twoRigs, marks(nil), overdue, true, ""},
		{"an unreadable mark raises and is logged", twoRigs, func(string) (tierSweepInFlightMark, error) { return tierSweepInFlightMark{}, unreadable }, overdue, true, "not read"},
		{"a failed reading raises even with a young mark", twoRigs, marks(map[string]tierSweepInFlightMark{"gastown": young}), failed, true, ""},
		{"another job is not skipped", twoRigs, marks(map[string]tierSweepInFlightMark{"gastown": young}), other, true, ""},
		{"a nil reader skips nothing", twoRigs, nil, overdue, true, ""},
		{"no configured rigs skips nothing", func() []string { return nil }, marks(map[string]tierSweepInFlightMark{"gastown": young}), overdue, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, jobOverdueNow)
			f.src.tierSweepRigs = tc.rigs
			f.src.tierSweepInFlight = tc.read
			items := jobOverdueItems(t, f, []JobReading{tc.reading})
			if raised := len(items) == 1; raised != tc.want {
				t.Fatalf("items = %+v, want raise=%v", items, tc.want)
			}
			if tc.want && items[0].Key != "job-overdue:"+tc.reading.Name {
				t.Errorf("key = %q, want job-overdue:%s", items[0].Key, tc.reading.Name)
			}
			if !strings.Contains(f.logs.String(), tc.wantLog) {
				t.Errorf("log = %q, want containing %q", f.logs.String(), tc.wantLog)
			}
		})
	}
}

// The collector's in-flight read is wired to the town's mark files: the mark the
// sweep writes is answered, and a rig with none is fs.ErrNotExist (gt-yqd94y).
func TestJobOverdueTierSweepInFlightWiring(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, jobOverdueNow)
	mark := tierSweepInFlightMark{SHA: "abc123", Started: jobOverdueNow.Add(-time.Minute)}
	if err := writeTierSweepInFlight(f.d.config.TownRoot, attentionRig, mark); err != nil {
		t.Fatalf("write mark: %v", err)
	}
	read := f.d.attentionSources(jobOverdueNow).tierSweepInFlight
	if read == nil {
		t.Fatal("tierSweepInFlight is not wired")
	}
	if got, err := read(attentionRig); err != nil || got.SHA != mark.SHA || !got.Started.Equal(mark.Started) {
		t.Errorf("read(%s) = %+v, %v; want the written mark", attentionRig, got, err)
	}
	if _, err := read("no-such-rig"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("read(no mark) err = %v, want fs.ErrNotExist", err)
	}
}
