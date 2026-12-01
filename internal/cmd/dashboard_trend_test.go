package cmd

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landings"
	"github.com/steveyegge/gastown/internal/polecat/spans"

	_ "time/tzdata" // the fall-back test loads America/Chicago, so it must not depend on the host's zoneinfo
)

func dur(d time.Duration) *time.Duration { return &d }

// An empty town still has a full set of local hours, oldest first, all zero.
func TestBuildTrendEmptyHasEveryHour(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 30, 0, 0, time.Local)
	tr := buildTrend(now, nil, nil, nil, nil)
	if len(tr.Hours) != trendHours {
		t.Fatalf("hours = %d, want %d", len(tr.Hours), trendHours)
	}
	if want := time.Date(2026, 10, 2, 19, 0, 0, 0, time.Local); !tr.Hours[0].Hour.Equal(want) {
		t.Errorf("first hour = %v, want %v", tr.Hours[0].Hour, want)
	}
	if want := time.Date(2026, 10, 3, 18, 0, 0, 0, time.Local); !tr.Hours[trendHours-1].Hour.Equal(want) {
		t.Errorf("last hour = %v, want %v", tr.Hours[trendHours-1].Hour, want)
	}
	for i, h := range tr.Hours {
		if h.Landed != 0 || h.Rejected != 0 || h.LoadAvg != nil || h.LoadMax != nil {
			t.Errorf("hour %d = %+v, want zeroes and no load", i, h)
		}
	}
	if len(tr.Stages) != 0 {
		t.Errorf("stages = %+v, want none", tr.Stages)
	}
}

// Landings and rejections land in their own local hour, on both sides of
// midnight, and one older than the window is left out.
func TestBuildTrendCountsHourAndSpansMidnight(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 1, 30, 0, 0, time.Local)
	at := func(hour int, day int, minute int) time.Time {
		return time.Date(2026, 10, day, hour, minute, 0, 0, time.Local)
	}
	recs := []omRecord{
		omTestRec("gt-a", "approve", 0.9, "daemon", at(23, 2, 30)), // previous evening
		omTestRec("gt-b", "approve", 0.9, "daemon", at(0, 3, 10)),
		omTestRec("gt-c", "approve", 0.9, "daemon", at(1, 3, 5)),
		omTestRec("gt-old", "approve", 0.9, "daemon", at(12, 1, 0)), // outside the window
	}
	rejs := []omRejection{{At: at(0, 3, 20), Bead: "gt-r", Kind: "review"}}

	tr := buildTrend(now, recs, nil, rejs, nil)
	byHour := map[int]dashboard.TrendHour{}
	for _, h := range tr.Hours {
		byHour[h.Hour.Hour()] = h
	}
	if h := byHour[23]; h.Landed != 1 || h.Rejected != 0 {
		t.Errorf("hour 23 (previous day) = %+v", h)
	}
	if h := byHour[0]; h.Landed != 1 || h.Rejected != 1 {
		t.Errorf("hour 0 = %+v", h)
	}
	if h := byHour[1]; h.Landed != 1 || h.Rejected != 0 {
		t.Errorf("hour 1 = %+v", h)
	}
	total := 0
	for _, h := range tr.Hours {
		total += h.Landed
	}
	if total != 3 {
		t.Errorf("counted %d landings, want 3 (the window drops the rest)", total)
	}
}

// The same instant recorded in local time and in UTC must be one bucket: the
// landings files and the daemon log stamp in UTC, the hours are local.
func TestBuildTrendCountsAUTCInstantInItsLocalHour(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 30, 0, 0, time.Local)
	local := time.Date(2026, 10, 3, 18, 10, 0, 0, time.Local)
	tr := buildTrend(now, []omRecord{
		omTestRec("gt-a", "approve", 0.9, "daemon", local),
		omTestRec("gt-b", "approve", 0.9, "daemon", local.UTC()),
	}, nil, nil, nil)
	if got := tr.Hours[trendHours-1].Landed; got != 2 {
		t.Errorf("landed in the last hour = %d, want 2 (a UTC record counts in its local hour)", got)
	}
}

// A repeated fall-back hour is two instants an hour apart in UTC that read the
// same wall clock. The trend and the velocity series must split them the same
// way: each occurrence is its own bucket, and every velocity hour holds the
// same landings in the trend (gt-0czgpt). The zone is America/Chicago, whose
// clocks went back on 2026-11-01 at 02:00 CDT, so 01:00 to 01:59 repeats.
func TestTrendBucketsMatchVelocityAcrossAFallBack(t *testing.T) {
	t.Parallel()
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC) // 02:00 CST, after the repeat
	recs := []omRecord{
		omTestRec("gt-first", "approve", 0.9, "daemon", time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC)),  // 01:30 CDT
		omTestRec("gt-second", "approve", 0.9, "daemon", time.Date(2026, 11, 1, 7, 30, 0, 0, time.UTC)), // 01:30 CST
	}
	for i := range recs {
		recs[i].PolecatSecs = 900
	}

	tr := buildTrendIn(now, recs, nil, nil, nil, loc)
	vel := buildVelocityIn(now, recs, nil, nil, loc)
	if vel == nil {
		t.Fatal("velocity = nil, want the two landings' hours")
	}

	var wallOne []dashboard.TrendHour
	for _, h := range tr.Hours {
		if h.Hour.Hour() == 1 {
			wallOne = append(wallOne, h)
		}
	}
	if len(wallOne) != 2 || wallOne[0].Hour.Equal(wallOne[1].Hour) {
		t.Fatalf("trend hours at 01:00 = %v, want the two occurrences as two buckets", wallOne)
	}
	if wallOne[0].Landed != 1 || wallOne[1].Landed != 1 {
		t.Errorf("trend landed at 01:00 CDT, 01:00 CST = %d, %d, want 1, 1", wallOne[0].Landed, wallOne[1].Landed)
	}

	for _, v := range vel.Hours {
		trendLanded := -1
		for _, h := range tr.Hours {
			if h.Hour.Equal(v.Hour) {
				trendLanded = h.Landed
			}
		}
		if got, want := trendLanded, v.Weighted+v.Unweighted; got != want {
			t.Errorf("hour %v: trend landed %d, velocity landed %d, want the same bucket", v.Hour, got, want)
		}
	}
}

// The last-hour figure is the rolling 60 minutes up to now, not the clock hour
// the buckets cut: a landing 59 minutes back is in, one 61 minutes back and one
// still ahead of now are out (gt-n89i71).
func TestBuildTrendLandedLastHour(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 3, 18, 30, 0, 0, time.UTC)
	cases := []struct {
		name string
		at   time.Time
		want int
	}{
		{"59 minutes back counts", now.Add(-59 * time.Minute), 1},
		{"61 minutes back does not count", now.Add(-61 * time.Minute), 0},
		{"after now does not count", now.Add(time.Minute), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recs := []omRecord{omTestRec("gt-a", "approve", 0.9, "daemon", tc.at)}
			tr := buildTrendIn(now, recs, nil, nil, nil, time.UTC)
			if tr.LandedLastHour != tc.want {
				t.Errorf("landed last hour = %d, want %d for a landing at %v", tr.LandedLastHour, tc.want, tc.at)
			}
		})
	}
}

// Loads average and max per hour, and an hour with no sample keeps nil load
// fields.
func TestBuildTrendLoadPerHour(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.Local)
	hour := localHour(now)
	loads := []dashboard.LoadPoint{
		{At: hour.Add(-time.Hour).Add(10 * time.Minute), Load: 2},
		{At: hour.Add(-time.Hour).Add(40 * time.Minute), Load: 6},
		{At: hour, Load: 9},
	}

	tr := buildTrend(now, nil, nil, nil, loads)
	byHour := map[int]dashboard.TrendHour{}
	for _, h := range tr.Hours {
		byHour[h.Hour.Hour()] = h
	}
	if h := byHour[17]; h.LoadAvg == nil || *h.LoadAvg != 4 || h.LoadMax == nil || *h.LoadMax != 6 {
		t.Errorf("hour 17 load = avg %v max %v, want 4 and 6", h.LoadAvg, h.LoadMax)
	}
	if h := byHour[18]; h.LoadAvg == nil || *h.LoadAvg != 9 || h.LoadMax == nil || *h.LoadMax != 9 {
		t.Errorf("hour 18 load = avg %v max %v, want 9 and 9", h.LoadAvg, h.LoadMax)
	}
	if h := byHour[12]; h.LoadAvg != nil || h.LoadMax != nil {
		t.Errorf("an hour with no sample must have nil load, got %+v", h)
	}
}

// More stage points than the chart draws are thinned across the whole 24 hours,
// not cut to the newest few hours: every bucket keeps its slowest point, and the
// slowest point of the window survives.
func TestBuildTrendThinsStagesAcrossTheWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.Local)
	start := localHour(now).Add(-(trendHours - 1) * time.Hour)
	span := trendHours * time.Hour
	const n, slowIdx = 400, 250
	var stages []omStage
	for i := range n {
		gate := 40 * time.Second
		if i == slowIdx {
			gate = 300 * time.Second
		}
		stages = append(stages, omStage{At: start.Add(time.Duration(i) * span / n), Bead: "gt-x", Gate: dur(gate), OM: dur(90 * time.Second)})
	}
	slowAt := start.Add(time.Duration(slowIdx) * span / n)

	tr := buildTrend(now, nil, stages, nil, nil)
	if len(tr.Stages) != trendMaxStages {
		t.Fatalf("stages = %d, want %d (one per bucket)", len(tr.Stages), trendMaxStages)
	}
	bucket := span / trendMaxStages
	if at := tr.Stages[0].At; at.Sub(start) >= bucket {
		t.Errorf("oldest kept stage = %v, want in the first bucket from %v", at, start)
	}
	if at := tr.Stages[len(tr.Stages)-1].At; at.Sub(start) < span-bucket {
		t.Errorf("newest kept stage = %v, want in the last bucket of the window", at)
	}
	slowKept := false
	for i, p := range tr.Stages {
		if i > 0 && !p.At.After(tr.Stages[i-1].At) {
			t.Errorf("stage %d at %v is not after the one before it at %v", i, p.At, tr.Stages[i-1].At)
		}
		slowKept = slowKept || p.At.Equal(slowAt)
	}
	if !slowKept {
		t.Errorf("the slowest stage at %v was thinned away", slowAt)
	}
}

// Under the cap every stage point is returned as it was, oldest first.
func TestBuildTrendKeepsEveryStageUnderTheCap(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.Local)
	var stages []omStage
	for i := range 100 {
		stages = append(stages, omStage{At: now.Add(-time.Duration(i) * 10 * time.Minute), Bead: "gt-x", Gate: dur(time.Duration(i+1) * time.Second)})
	}

	tr := buildTrend(now, nil, stages, nil, nil)
	if len(tr.Stages) != len(stages) {
		t.Fatalf("stages = %d, want all %d", len(tr.Stages), len(stages))
	}
	for i, p := range tr.Stages {
		want := now.Add(-time.Duration(99-i) * 10 * time.Minute)
		if !p.At.Equal(want) || p.GateSecs != float64(100-i) {
			t.Fatalf("stage %d = %v gate %v, want %v gate %d", i, p.At, p.GateSecs, want, 100-i)
		}
	}
}

// The load history file is trimmed at startup, tolerates garbage and a missing
// file, and gains a line per append.
func TestBuildTrendLoadHistoryFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.Local)
	l := newDashLoads(dir, func() time.Time { return now })
	if pts := l.points(); len(pts) != 0 {
		t.Fatalf("a missing file must be no history, got %+v", pts)
	}

	path := filepath.Join(dir, ".runtime", "dashboard-load.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-30 * time.Hour)
	recent := now.Add(-time.Hour)
	body := "not a sample\n" +
		`{"at":"` + old.Format(time.RFC3339) + `","load":1.5}` + "\n" +
		`{"at":"` + recent.Format(time.RFC3339) + `","load":3.25}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	l = newDashLoads(dir, func() time.Time { return now })
	pts := l.points()
	if len(pts) != 1 || pts[0].Load != 3.25 || !pts[0].At.Equal(recent) {
		t.Fatalf("points = %+v, want only the recent sample", pts)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), "not a sample") || strings.Contains(string(after), old.Format(time.RFC3339)) {
		t.Errorf("startup must trim the file, got %q", after)
	}

	l.append(now.Add(-time.Minute), 5.5)
	pts = l.points()
	if len(pts) != 2 || pts[1].Load != 5.5 {
		t.Fatalf("after append = %+v", pts)
	}
	after, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), `"load":5.5`) {
		t.Errorf("append must write the file, got %q", after)
	}
}

// TestDashLoadsPointsJoinsFileAndMemory: points() joins the file's in-window
// samples with the in-window memory samples, one per instant with the memory
// value kept on a tie, oldest first. The file is read on each call, so a sample
// another writer appends reaches the page, and a read-only writer's memory still
// serves the page.
func TestDashLoadsPointsJoinsFileAndMemory(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.Local)
	pt := func(d time.Duration, load float64) dashboard.LoadPoint {
		return dashboard.LoadPoint{At: now.Add(-d), Load: load}
	}
	// refuse makes the writer's next create fail as a read-only town does.
	refuse := func(l *dashLoads) {
		l.openFile = func(name string, _ int, _ fs.FileMode) (*os.File, error) {
			return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EROFS}
		}
	}
	// daemon replaces the history file with these samples.
	daemon := func(t *testing.T, path string, pts ...dashboard.LoadPoint) {
		var b []byte
		for _, p := range pts {
			b = loadLine(b, p)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name  string
		setup func(t *testing.T, l *dashLoads)
		want  []dashboard.LoadPoint
	}{
		{
			name: "file only",
			setup: func(t *testing.T, l *dashLoads) {
				daemon(t, l.path, pt(2*time.Hour, 1), pt(30*time.Minute, 4))
			},
			want: []dashboard.LoadPoint{pt(2*time.Hour, 1), pt(30*time.Minute, 4)},
		},
		{
			name: "memory only",
			setup: func(t *testing.T, l *dashLoads) {
				refuse(l)
				l.append(now.Add(-time.Hour), 1)
				l.append(now.Add(-10*time.Minute), 2)
			},
			want: []dashboard.LoadPoint{pt(time.Hour, 1), pt(10*time.Minute, 2)},
		},
		{
			name: "memory newer than the file",
			setup: func(t *testing.T, l *dashLoads) {
				l.append(now.Add(-2*time.Hour), 1)
				l.append(now.Add(-time.Hour), 2)
				refuse(l)
				l.append(now.Add(-30*time.Minute), 3)
				l.append(now.Add(-10*time.Minute), 4)
			},
			want: []dashboard.LoadPoint{pt(2*time.Hour, 1), pt(time.Hour, 2), pt(30*time.Minute, 3), pt(10*time.Minute, 4)},
		},
		{
			name: "file and memory at one instant",
			setup: func(t *testing.T, l *dashLoads) {
				refuse(l)
				l.append(now.Add(-time.Hour), 2)
				daemon(t, l.path, pt(2*time.Hour, 1), pt(time.Hour, 9))
			},
			want: []dashboard.LoadPoint{pt(2*time.Hour, 1), pt(time.Hour, 2)},
		},
		{
			name: "missing file",
			setup: func(t *testing.T, l *dashLoads) {
				l.append(now.Add(-2*time.Hour), 1)
				if err := os.Remove(l.path); err != nil {
					t.Fatal(err)
				}
				refuse(l)
				l.append(now.Add(-time.Hour), 2)
			},
			want: []dashboard.LoadPoint{pt(2*time.Hour, 1), pt(time.Hour, 2)},
		},
		{
			name: "empty file",
			setup: func(t *testing.T, l *dashLoads) {
				refuse(l)
				l.append(now.Add(-time.Hour), 2)
				daemon(t, l.path)
			},
			want: []dashboard.LoadPoint{pt(time.Hour, 2)},
		},
		{
			name: "file holding only old samples",
			setup: func(t *testing.T, l *dashLoads) {
				refuse(l)
				l.append(now.Add(-time.Hour), 2)
				daemon(t, l.path, pt(30*time.Hour, 1))
			},
			want: []dashboard.LoadPoint{pt(time.Hour, 2)},
		},
		{
			name: "unreadable file",
			setup: func(t *testing.T, l *dashLoads) {
				refuse(l)
				l.append(now.Add(-time.Hour), 2)
				if err := os.MkdirAll(l.path, 0o755); err != nil {
					t.Fatal(err)
				}
			},
			want: []dashboard.LoadPoint{pt(time.Hour, 2)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l := newDashLoads(t.TempDir(), func() time.Time { return now })
			l.logf = func(string, ...any) {}
			tt.setup(t, l)
			if got := l.points(); !sameLoadPoints(got, tt.want) {
				t.Errorf("points() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// sameLoadPoints reports whether two histories hold the same loads at the same
// instants, in the same order.
func sameLoadPoints(a, b []dashboard.LoadPoint) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].At.Equal(b[i].At) || a[i].Load != b[i].Load {
			return false
		}
	}
	return true
}

func TestBuildRecentLandingsJoinsStagesAndOrdersNewestFirst(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	d := func(s int) *time.Duration { v := time.Duration(s) * time.Second; return &v }
	recs := []omRecord{
		{Record: landings.Record{Bead: "gt-old", Rig: "gastown", Branch: "polecat/agate/gt-old+x", LandedCommit: "0123456789abcdef", OMVerdict: "approve", OMScore: 0.8, Route: "daemon", LandedAt: now.Add(-3 * time.Hour)}},
		{Record: landings.Record{Bead: "gt-new", Rig: "gastown", Branch: "polecat/basalt/gt-new+y", LandedCommit: "fedcba9876543210", OMVerdict: "approve", OMScore: 0.9, Route: "daemon", LandedAt: now.Add(-10 * time.Minute)}, RiskPaths: []string{"internal/git/git.go"}},
		{Record: landings.Record{Bead: "gt-manual", Rig: "gastown", Branch: "operator/dashboard", OMVerdict: "skipped", Route: "overseer-manual", LandedAt: now.Add(-5 * time.Hour)}},
		{Record: landings.Record{Bead: "gt-ancient", Rig: "gastown", OMVerdict: "approve", LandedAt: now.Add(-30 * time.Hour)}},
	}
	stages := []omStage{{At: now.Add(-11 * time.Minute), Bead: "gt-new", Lint: d(12), Gate: d(34), OM: d(100)}}
	score := 0.55
	rejs := []omRejection{{At: now.Add(-20 * time.Minute), Bead: "gt-new", Kind: "review", Detail: "om requested changes (score 0.55, 5 finding(s))", Score: &score}}

	var asked []string
	rows := buildRecentLandings(now, recs, stages, rejs, nil, nil, func(rig, id string) string { asked = append(asked, rig+"/"+id); return "title of " + id }, landingNames{}, nil, nil, nil, nil, nil, 30)

	if len(rows) != 4 {
		t.Fatalf("%d rows, want 4 (the 30-hour-old landing is outside the day): %+v", len(rows), rows)
	}
	order := []string{rows[0].Bead + ":" + rows[0].Outcome, rows[1].Bead + ":" + rows[1].Outcome, rows[2].Bead, rows[3].Bead}
	if order[0] != "gt-new:landed" || order[1] != "gt-new:rejected" || order[2] != "gt-old" || order[3] != "gt-manual" {
		t.Errorf("order = %v, want newest first", order)
	}
	r := rows[0]
	if r.Polecat != "basalt" || r.Commit != "fedcba98" || !r.Risk || r.Verdict != "approved" || r.Title != "title of gt-new" {
		t.Errorf("landed row = %+v", r)
	}
	if r.GateSecs == nil || *r.GateSecs != 34 || r.OMSecs == nil || *r.OMSecs != 100 || r.LintSecs == nil || *r.LintSecs != 12 {
		t.Errorf("stage times not joined: %+v", r)
	}
	rj := rows[1]
	if rj.Kind != "review" || rj.Rig != "gastown" || rj.Score == nil || *rj.Score != 0.55 || rj.Detail == "" {
		t.Errorf("rejected row = %+v", rj)
	}
	if rows[3].Polecat != "operator" || rows[3].Verdict != "skipped" {
		t.Errorf("a crew landing names its builder, and landed without review: %+v", rows[3])
	}
	if len(asked) != 3 {
		t.Errorf("titles asked %d times (%v), want once per bead: gt-new, gt-old, gt-manual", len(asked), asked)
	}
}

// A landing that reused a stored review carries its cost beside the reused
// mark, landed or rejected; one whose om ran carries the time and not the mark.
// The stage lines go through the reader's own parse, so the suffix that sets
// the mark is the one the log writes (gt-i99dm3).
func TestLandingRowOMReused(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 18, 0, 0, 0, time.Local)
	r := &omReader{}
	r.parseLogLine("2026/11/26 17:50:00 landing_worker: [land] gt-reused: stages: ci 1m32s, om reused (38s, 2m5s old)")
	r.parseLogLine("2026/11/26 17:51:00 landing_worker: [land] gt-ran: stages: lint 4s, gate 1m, om 40s")
	r.parseLogLine("2026/11/26 17:52:00 landing_worker: [land] gt-rej: stages: ci 1m32s, om reused (38s, 2m5s old)")
	r.parseLogLine("2026/11/26 17:53:00 landing_worker: [land] gt-rej: rejected (review): om requested changes")
	if len(r.stages) != 3 {
		t.Fatalf("parsed %d stage lines, want 3: %+v", len(r.stages), r.stages)
	}
	recs := []omRecord{
		{Record: landings.Record{Bead: "gt-reused", Rig: "gastown", OMVerdict: "approve", LandedAt: now.Add(-10 * time.Minute)}},
		{Record: landings.Record{Bead: "gt-ran", Rig: "gastown", OMVerdict: "approve", LandedAt: now.Add(-9 * time.Minute)}},
	}
	rejs := []omRejection{{At: now.Add(-7 * time.Minute), Bead: "gt-rej", Kind: "review", Detail: "om requested changes"}}
	rows := buildRecentLandings(now, recs, r.stages, rejs, nil, nil, nil, landingNames{}, nil, nil, nil, nil, nil, recentLandingRows)
	byBead := map[string]dashboard.LandingRow{}
	for _, row := range rows {
		byBead[row.Bead] = row
	}
	reused, ok := byBead["gt-reused"]
	if !ok {
		t.Fatalf("no row for gt-reused: %+v", rows)
	}
	if !reused.Reused || reused.OMSecs == nil || *reused.OMSecs != 38 {
		t.Errorf("reused landing row = reused %v, om %v; want the flag set and 38s", reused.Reused, reused.OMSecs)
	}
	rj, ok := byBead["gt-rej"]
	if !ok {
		t.Fatalf("no row for gt-rej: %+v", rows)
	}
	if rj.Outcome != "rejected" || !rj.Reused || rj.OMSecs == nil || *rj.OMSecs != 38 {
		t.Errorf("rejected reused row = outcome %q, reused %v, om %v; want rejected, the flag and 38s", rj.Outcome, rj.Reused, rj.OMSecs)
	}
	ran, ok := byBead["gt-ran"]
	if !ok {
		t.Fatalf("no row for gt-ran: %+v", rows)
	}
	if ran.Reused || ran.OMSecs == nil || *ran.OMSecs != 40 {
		t.Errorf("ran landing row = reused %v, om %v; want the om time and not the flag", ran.Reused, ran.OMSecs)
	}
	// The page reads the wire form, so a reused row names both om_reused and
	// the cost its stored review took; a run row names only om_secs.
	wire := func(row dashboard.LandingRow) map[string]any {
		t.Helper()
		b, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("marshal row %s: %v", row.Bead, err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("unmarshal row %s: %v", row.Bead, err)
		}
		return m
	}
	if m := wire(reused); m["om_reused"] != true || m["om_secs"] != float64(38) {
		t.Errorf("reused row's wire form = %v, want om_reused true and om_secs 38", m)
	}
	if m := wire(ran); m["om_secs"] != float64(40) {
		t.Errorf("ran row's om_secs = %v, want 40", m["om_secs"])
	} else if _, ok := m["om_reused"]; ok {
		t.Errorf("ran row carries om_reused %v, want the key absent", m["om_reused"])
	}
}

// Every landing in the window, up to the table's row bound, is a row, newest
// first, so the pane can scroll all of them; a title is looked up only for the
// first recentTitleRows of them, since each lookup can be a bd read (gt-1kttu).
func TestBuildRecentLandingsKeepsEveryRowAndAsksTitlesOnlyForTheFirstTen(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	var recs []omRecord
	for i := 0; i < 50; i++ {
		recs = append(recs, omRecord{Record: landings.Record{Bead: fmt.Sprintf("gt-%d", i), Rig: "gastown", OMVerdict: "approve", LandedAt: now.Add(-time.Duration(i) * time.Minute)}})
	}
	asked := 0
	rows := buildRecentLandings(now, recs, nil, nil, nil, nil, func(rig, id string) string { asked++; return "" }, landingNames{}, nil, nil, nil, nil, nil, recentLandingRows)
	if len(rows) != 50 {
		t.Fatalf("rows = %d, want every landing in the window (50): the pane scrolls them, nothing is cut at ten", len(rows))
	}
	if asked != recentTitleRows {
		t.Fatalf("title lookups = %d, want %d: a title read can cost a bd call, so only the first rows are looked up", asked, recentTitleRows)
	}
	if rows[0].Bead != "gt-0" || rows[49].Bead != "gt-49" {
		t.Errorf("not newest first: first %s last %s", rows[0].Bead, rows[49].Bead)
	}
}

// A landed row carries the agent and priority its landing record holds, and a
// record written without them leaves both absent from the row and the JSON
// (gt-tnml1k).
func TestBuildRecentLandingsCarriesAgentAndPriority(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	p1 := 1
	recs := []omRecord{
		{Record: landings.Record{Bead: "gt-new", Rig: "gastown", OMVerdict: "approve", LandedAt: now.Add(-time.Minute), Agent: "claude-haiku", Priority: &p1}},
		{Record: landings.Record{Bead: "gt-old", Rig: "gastown", OMVerdict: "approve", LandedAt: now.Add(-2 * time.Minute)}},
	}
	rows := buildRecentLandings(now, recs, nil, nil, nil, nil, nil, landingNames{}, nil, nil, nil, nil, nil, recentLandingRows)
	if len(rows) != 2 || rows[0].Bead != "gt-new" {
		t.Fatalf("rows = %+v, want gt-new then gt-old", rows)
	}
	if rows[0].Agent != "claude-haiku" || rows[0].Priority == nil || *rows[0].Priority != 1 {
		t.Errorf("row with a record that carries both = agent %q, priority %v; want claude-haiku and 1", rows[0].Agent, rows[0].Priority)
	}
	if rows[1].Agent != "" || rows[1].Priority != nil {
		t.Errorf("row with a record that carries neither = agent %q, priority %v; want both absent", rows[1].Agent, rows[1].Priority)
	}
	kept, err := json.Marshal(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(kept), `"agent":"claude-haiku"`) || !strings.Contains(string(kept), `"priority":1`) {
		t.Errorf("row JSON %s lacks the agent or priority key", kept)
	}
	bare, err := json.Marshal(rows[1])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(bare), `"agent"`) || strings.Contains(string(bare), `"priority"`) {
		t.Errorf("row JSON %s has an agent or priority key with no value", bare)
	}
}

// pastTenLandings is n landed gastown rows, gt-0 newest, the shape a day of
// landings reads in.
func pastTenLandings(now time.Time, n int) []omRecord {
	var recs []omRecord
	for i := 0; i < n; i++ {
		recs = append(recs, omRecord{Record: landings.Record{Bead: fmt.Sprintf("gt-%d", i), Rig: "gastown", OMVerdict: "approve", LandedAt: now.Add(-time.Duration(i) * time.Minute)}})
	}
	return recs
}

// titleReads is the title cache over a fake bd: show counts each read by bead
// id, answers a title made from the id, and fails for the ids in failing.
func titleReads(shown map[string]int, failing ...string) *tailBeads {
	return titleReadsBounded(shown, tailTitleCacheSize, failing...)
}

// titleReadsBounded is titleReads with the cache bounded at max titles.
func titleReadsBounded(shown map[string]int, max int, failing ...string) *tailBeads {
	return newTailBeads(func(rig, id string) (*beads.Issue, error) {
		shown[id]++
		for _, f := range failing {
			if f == id {
				return nil, fmt.Errorf("bd show %s: timed out", id)
			}
		}
		return &beads.Issue{ID: id, Title: "title of " + id}, nil
	}, max)
}

// shownTotal is the number of bd reads a fake bd has answered.
func shownTotal(shown map[string]int) int {
	n := 0
	for _, c := range shown {
		n += c
	}
	return n
}

// TestRecentLandingsUseCachedTitlesPastTen: with the titles of rows 11 to 30
// already cached, the rows past ten take those titles without a read, and the
// title lookup runs only for the first ten, which the cache does not hold.
func TestRecentLandingsUseCachedTitlesPastTen(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	shown := map[string]int{}
	reads := titleReads(shown)
	for i := recentTitleRows; i < 30; i++ {
		reads.title("gastown", fmt.Sprintf("gt-%d", i))
	}
	clear(shown)
	var asked []string
	title := func(rig, id string) string { asked = append(asked, id); return reads.title(rig, id) }
	cached := func(rig, id string) (string, bool) { return reads.cachedTitle(id) }
	rows := buildRecentLandings(now, pastTenLandings(now, 30), nil, nil, nil, nil, title, landingNames{}, nil, nil, nil, cached, nil, recentLandingRows)
	if len(rows) != 30 {
		t.Fatalf("rows = %d, want 30", len(rows))
	}
	for _, r := range rows {
		if r.Title != "title of "+r.Bead {
			t.Errorf("row %s title = %q, want its cached title", r.Bead, r.Title)
		}
	}
	var want []string
	for i := 0; i < recentTitleRows; i++ {
		want = append(want, fmt.Sprintf("gt-%d", i))
	}
	if !reflect.DeepEqual(asked, want) {
		t.Errorf("title lookups = %v, want only the first ten rows %v", asked, want)
	}
	if n := shownTotal(shown); n != recentTitleRows {
		t.Errorf("bd reads = %d, want %d: the cached rows past ten must not read", n, recentTitleRows)
	}
}

// TestRecentLandingsFillTitlesOverPolls: from an empty cache, a poll reads at
// most the first ten titles plus recentExtraTitleLookups more, and the cache
// they fill is what the next poll reads, so four polls title all 30 rows.
func TestRecentLandingsFillTitlesOverPolls(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	shown := map[string]int{}
	reads := titleReads(shown)
	title := func(rig, id string) string { return reads.title(rig, id) }
	cached := func(rig, id string) (string, bool) { return reads.cachedTitle(id) }
	bound := recentTitleRows + recentExtraTitleLookups
	var rows []dashboard.LandingRow
	for poll := 1; poll <= 4; poll++ {
		before := shownTotal(shown)
		rows = buildRecentLandings(now, pastTenLandings(now, 30), nil, nil, nil, nil, title, landingNames{}, nil, nil, nil, cached, nil, recentLandingRows)
		if n := shownTotal(shown) - before; n > bound {
			t.Fatalf("poll %d read %d titles, want at most %d", poll, n, bound)
		}
	}
	for _, r := range rows {
		if r.Title != "title of "+r.Bead {
			t.Errorf("row %s title = %q after four polls, want its title", r.Bead, r.Title)
		}
	}
}

// TestDashboardTitleCacheHoldsAFullPage: the dashboard's reader is bounded at
// least at recentLandingRows, so the titles of a full page all fit and the fill
// can settle. A reader bounded lower evicts titles the page still shows
// (gt-bjhc3r). TestDashboardHubReadsTitlesThroughOpenDashboardBeads guards
// that newDashboardHub builds this reader and no other.
func TestDashboardTitleCacheHoldsAFullPage(t *testing.T) {
	t.Parallel()
	if got := openDashboardBeads(t.TempDir()).max; got < recentLandingRows {
		t.Fatalf("dashboard title bound = %d, want at least %d: a full page's titles must all fit", got, recentLandingRows)
	}
}

// TestRecentLandingsConvergeOnFullPage: a page of recentLandingRows rows, the
// most the dashboard shows, takes every title over polls from a reader bounded
// at the dashboard's production bound. Each bead is read once, and every row is
// titled once the fill has had the polls it needs at recentExtraTitleLookups a
// poll. A reader bounded below the page evicts the titles it fetched and never
// settles (gt-bjhc3r).
func TestRecentLandingsConvergeOnFullPage(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	shown := map[string]int{}
	reads := titleReadsBounded(shown, openDashboardBeads(t.TempDir()).max)
	title := func(rig, id string) string { return reads.title(rig, id) }
	cached := func(rig, id string) (string, bool) { return reads.cachedTitle(id) }
	// Seconds apart, so the whole page sits inside the day the dashboard keeps.
	var recs []omRecord
	for i := 0; i < recentLandingRows; i++ {
		recs = append(recs, omRecord{Record: landings.Record{Bead: fmt.Sprintf("gt-%d", i), Rig: "gastown", OMVerdict: "approve", LandedAt: now.Add(-time.Duration(i) * time.Second)}})
	}
	polls := recentLandingRows/recentExtraTitleLookups + 1
	var rows []dashboard.LandingRow
	for poll := 0; poll < polls; poll++ {
		rows = buildRecentLandings(now, recs, nil, nil, nil, nil, title, landingNames{}, nil, nil, nil, cached, nil, recentLandingRows)
	}
	if len(rows) != recentLandingRows {
		t.Fatalf("rows = %d, want %d", len(rows), recentLandingRows)
	}
	for _, r := range rows {
		if r.Title != "title of "+r.Bead {
			t.Fatalf("row %s title = %q after %d polls, want its title", r.Bead, r.Title, polls)
		}
	}
	if n := shownTotal(shown); n != recentLandingRows {
		t.Errorf("bd reads = %d, want %d: each bead is read once", n, recentLandingRows)
	}
}

// TestRecentLandingsFailedLookupIsNotRetriedInPoll: a title read that fails
// leaves the row's title empty, and the bead is asked once in the poll even
// when a second row names the same bead.
func TestRecentLandingsFailedLookupIsNotRetriedInPoll(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	shown := map[string]int{}
	reads := titleReads(shown, "gt-3")
	title := func(rig, id string) string { return reads.title(rig, id) }
	cached := func(rig, id string) (string, bool) { return reads.cachedTitle(id) }
	// Twelve rows leave the second bead's row past ten with lookup budget left,
	// so only the poll's own answer for gt-3 can keep it from a second read.
	recs := pastTenLandings(now, 12)
	recs = append(recs, omRecord{Record: landings.Record{Bead: "gt-3", Rig: "gastown", OMVerdict: "approve", LandedAt: now.Add(-40 * time.Minute)}})
	rows := buildRecentLandings(now, recs, nil, nil, nil, nil, title, landingNames{}, nil, nil, nil, cached, nil, recentLandingRows)
	if shown["gt-3"] != 1 {
		t.Errorf("bd reads for gt-3 = %d, want 1: a failed lookup is not asked again in the same poll", shown["gt-3"])
	}
	for _, r := range rows {
		if r.Bead == "gt-3" && r.Title != "" {
			t.Errorf("row gt-3 title = %q, want empty after a failed read", r.Title)
		}
	}
}

// TestBuildRecentLandingsFillsShipTime covers the four rows the Ship column
// tells apart: a deployed landing shows its dispatch-to-deploy seconds, a
// landed bead with a dispatch line shows pending, a hand-slung bead with no
// dispatch line shows neither, and a rejection never carries a ship time. The
// tracker runs on a fixed clock and a fake ancestry, so nothing waits on a
// real clock or a real git.
func TestBuildRecentLandingsFillsShipTime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	track := newTailDeploys(func() time.Time { return now }, fakeTailAncestry("1111aaaa 2222bbbb", "4444dddd 2222bbbb"), now.Add(-24*time.Hour))
	track.observe([]tailLine{
		daemonAt("2026-10-03T17:00:00Z", "spec_dispatch: dispatched: gt-deployed: slung to gastown/opal on x (seat 1/3)"),
		daemonAt("2026-10-03T17:03:00Z", "landing_worker: [land] gt-deployed: landed 1111aaaa on origin/main (patch-id 9e9e)"),
		daemonAt("2026-10-03T17:04:00Z", "spec_dispatch: dispatched: gt-pending: slung to gastown/jade on x (seat 1/3)"),
		daemonAt("2026-10-03T17:06:00Z", "landing_worker: [land] gt-pending: landed 3333cccc on origin/main (patch-id 9e9e)"),
		daemonAt("2026-10-03T17:07:00Z", "landing_worker: [land] gt-slung: landed 4444dddd on origin/main (patch-id 9e9e)"),
		// One restart installs gt-deployed and the hand-slung gt-slung; it does
		// not contain gt-pending's commit, so that bead stays waiting.
		daemonAt("2026-10-03T17:10:00Z", "upgrade-restart: running 2222bbbb covers marker 2222bbbb; cleared"),
		daemonAt("2026-10-03T17:15:00Z", "landing_worker: [land] gt-rejected: rejected (review): om requested changes"),
	})
	recs := []omRecord{
		omTestRec("gt-deployed", "approve", 0.9, "daemon", at("2026-10-03T17:03:00Z")),
		omTestRec("gt-pending", "approve", 0.9, "daemon", at("2026-10-03T17:06:00Z")),
		omTestRec("gt-slung", "skipped", 0, "overseer-manual", at("2026-10-03T17:07:00Z")),
	}
	rejs := []omRejection{{At: at("2026-10-03T17:15:00Z"), Bead: "gt-rejected", Kind: "review"}}

	rows := buildRecentLandings(now, recs, nil, rejs, nil, track.shipStatus, func(string, string) string { return "" }, landingNames{}, nil, nil, nil, nil, nil, 30)
	byBead := map[string]dashboard.LandingRow{}
	for _, r := range rows {
		byBead[r.Bead+":"+r.Outcome] = r
	}
	if r := byBead["gt-deployed:landed"]; r.ShipSecs == nil || *r.ShipSecs != 600 || r.ShipPending {
		t.Errorf("deployed row ship = %v pending %v, want 600s", r.ShipSecs, r.ShipPending)
	}
	if r := byBead["gt-pending:landed"]; r.ShipSecs != nil || !r.ShipPending {
		t.Errorf("pending row ship = %v pending %v, want pending", r.ShipSecs, r.ShipPending)
	}
	if r := byBead["gt-slung:landed"]; r.ShipSecs != nil || r.ShipPending {
		t.Errorf("hand-slung row ship = %v pending %v, want neither", r.ShipSecs, r.ShipPending)
	}
	if r := byBead["gt-rejected:rejected"]; r.ShipSecs != nil || r.ShipPending {
		t.Errorf("rejected row ship = %v pending %v, want neither", r.ShipSecs, r.ShipPending)
	}
}

// TestBuildRecentLandingsShipCellPerRig covers what the Ship cell says for each
// ship definition: gastown's restart time reads as dispatched-to-deployed, an
// app rig's staging time as dispatched-to-staging-deployed, an app landing
// whose staging run failed carries the run's state, and a rig with no ship
// definition (devops) shows a dash and is never pending (gt-lqqjj).
func TestBuildRecentLandingsShipCellPerRig(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.UTC)
	track := newTailDeploys(func() time.Time { return now }, fakeTailAncestry("1111aaaa 2222bbbb"), now.Add(-24*time.Hour))
	track.setShipDefinitions("gastown",
		shipRigOf(map[string]string{
			"gt-shipped": "gastown", "fr-shipped": "fractals", "bv-broken": "beaver", "dv-nothing": "devops",
		}),
		fakeStaging(map[string]dashboard.StagingShip{
			"fractals\x00aaaa1111": {State: dashboard.StagingDeployed, At: at("2026-10-03T17:20:00Z")},
			"beaver\x00bbbb2222":   {State: dashboard.StagingFailed, RunState: "failure"},
		}),
	)
	track.observe([]tailLine{
		daemonAt("2026-10-03T17:00:00Z", "spec_dispatch: dispatched: gt-shipped: slung to gastown/opal on x (seat 1/3)"),
		daemonAt("2026-10-03T17:03:00Z", "landing_worker: [land] gt-shipped: landed 1111aaaa on origin/main (patch-id 9e9e)"),
		daemonAt("2026-10-03T17:04:00Z", "upgrade-restart: running 2222bbbb covers marker 2222bbbb; cleared"),
		daemonAt("2026-10-03T17:00:00Z", "spec_dispatch: dispatched: fr-shipped: slung to fractals/opal on x (seat 1/3)"),
		daemonAt("2026-10-03T17:02:00Z", "landing_worker: [land] fr-shipped: landed aaaa1111 on origin/main (patch-id 1)"),
		daemonAt("2026-10-03T17:00:00Z", "spec_dispatch: dispatched: bv-broken: slung to beaver/opal on x (seat 1/3)"),
		daemonAt("2026-10-03T17:02:00Z", "landing_worker: [land] bv-broken: landed bbbb2222 on origin/main (patch-id 2)"),
		daemonAt("2026-10-03T17:00:00Z", "spec_dispatch: dispatched: dv-nothing: slung to devops/opal on x (seat 1/3)"),
		daemonAt("2026-10-03T17:02:00Z", "landing_worker: [land] dv-nothing: landed dddd3333 on origin/main (patch-id 3)"),
	})
	recs := []omRecord{
		{Record: landings.Record{Bead: "gt-shipped", Rig: "gastown", OMVerdict: "approve", LandedAt: at("2026-10-03T17:03:00Z")}},
		{Record: landings.Record{Bead: "fr-shipped", Rig: "fractals", OMVerdict: "approve", LandedAt: at("2026-10-03T17:02:00Z")}},
		{Record: landings.Record{Bead: "bv-broken", Rig: "beaver", OMVerdict: "approve", LandedAt: at("2026-10-03T17:02:00Z")}},
		{Record: landings.Record{Bead: "dv-nothing", Rig: "devops", OMVerdict: "approve", LandedAt: at("2026-10-03T17:02:00Z")}},
	}

	rows := buildRecentLandings(now, recs, nil, nil, nil, track.shipStatus, func(string, string) string { return "" }, landingNames{}, nil, nil, nil, nil, nil, 30)
	byBead := map[string]dashboard.LandingRow{}
	for _, r := range rows {
		byBead[r.Bead] = r
	}
	if r := byBead["gt-shipped"]; r.ShipSecs == nil || r.ShipVia != "deploy" || r.ShipPending {
		t.Errorf("gt-shipped ship = %v via %q pending %v, want a deploy time", r.ShipSecs, r.ShipVia, r.ShipPending)
	}
	if r := byBead["fr-shipped"]; r.ShipSecs == nil || *r.ShipSecs != 1200 || r.ShipVia != "staging" || r.ShipPending {
		t.Errorf("fr-shipped ship = %v via %q pending %v, want 1200s via staging", r.ShipSecs, r.ShipVia, r.ShipPending)
	}
	if r := byBead["bv-broken"]; r.ShipSecs != nil || !r.ShipPending || !r.ShipFailed || r.ShipRunState != "failure" {
		t.Errorf("bv-broken ship = %v pending %v failed %v state %q, want staging failed", r.ShipSecs, r.ShipPending, r.ShipFailed, r.ShipRunState)
	}
	if r := byBead["dv-nothing"]; r.ShipSecs != nil || r.ShipPending || r.ShipFailed || r.ShipVia != "" {
		t.Errorf("dv-nothing ship = %+v, want a dash", r)
	}
}

func TestPolecatOfBranch(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"polecat/agate/gt-1+abc": "agate", "polecat/x": "", "operator/dashboard": "operator", "": "", "polecat/mica/gt-2.1+q": "mica", "main": "",
		"crew/heron/dv-zqw7.4": "heron", "crew/jay/gt-byiyo": "jay", "crew/heron": "heron", "crew": "",
		"crew//gt-1": "", "crew/": "",
	} {
		if got := polecatOfBranch(in); got != want {
			t.Errorf("polecatOfBranch(%q) = %q, want %q", in, got, want)
		}
	}
}

// A landing on the reserved ops branch ("crew/ops/<bead>") was pushed by the
// operator and submitted through the town path, not built by an agent called
// ops: the Landings By and Polecat cells name the actor of the bead's newest
// "Submitted for landing" comment (gt-6ua0sn).
func TestLandingRowsOpsBranchNamesItsSubmitter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 18, 0, 0, 0, time.UTC)
	recs := []omRecord{{Record: landings.Record{
		Bead: "gt-dxtrer", Rig: "gastown", Branch: "crew/ops/gastown-post-land",
		OMVerdict: "approve", LandedAt: now.Add(-time.Minute),
	}}}
	var asked int
	submittedBy := func(rig, bead string) string {
		asked++
		if rig != "gastown" || bead != "gt-dxtrer" {
			return ""
		}
		return "town/crew/overseer"
	}

	rows := buildRecentLandings(now, recs, nil, nil, nil, nil, nil, landingNames{submitter: submittedBy}, nil, nil, nil, nil, nil, 30)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want the one landing", len(rows))
	}
	r := rows[0]
	if asked != 1 {
		t.Errorf("the submitter was read %d times, want once for the ops row", asked)
	}
	if r.Polecat != "overseer" {
		t.Errorf("Polecat = %q, want the submitter's name overseer", r.Polecat)
	}
	// The By cell draws a crew row's crew_agent.
	if r.CrewAgent != "overseer" {
		t.Errorf("By (CrewAgent) = %q, want the submitter's name overseer", r.CrewAgent)
	}
	if !r.Crew {
		t.Errorf("an ops branch is a crew-style landing, want the row marked crew: %+v", r)
	}
	// A crew-style landing has no polecat seat, so its Polecat time cell stays
	// a dash rather than reading time the seat never spent.
	if r.PolecatSecs != nil {
		t.Errorf("PolecatSecs = %v, want a dash for a crew-style landing", *r.PolecatSecs)
	}
	for _, row := range rows {
		if strings.Contains(row.Polecat, "ops") || strings.Contains(row.CrewAgent, "ops") {
			t.Errorf("row %s names ops as its builder: Polecat %q, By %q", row.Bead, row.Polecat, row.CrewAgent)
		}
	}
}

// An ops branch whose submission names no readable actor reads "operator":
// never the empty string, and never the branch's own "ops" (gt-6ua0sn).
func TestLandingRowsOpsBranchWithoutASubmitterReadsOperator(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 18, 0, 0, 0, time.UTC)
	recs := []omRecord{{Record: landings.Record{
		Bead: "gt-dxtrer", Rig: "gastown", Branch: "crew/ops/gastown-post-land",
		OMVerdict: "approve", LandedAt: now.Add(-time.Minute),
	}}}
	for name, submittedBy := range map[string]func(rig, bead string) string{
		"no submitter":          func(string, string) string { return "" },
		"no submitter lookup":   nil,
		"blank submitter actor": func(string, string) string { return "  " },
	} {
		rows := buildRecentLandings(now, recs, nil, nil, nil, nil, nil, landingNames{submitter: submittedBy}, nil, nil, nil, nil, nil, 30)
		if len(rows) != 1 {
			t.Fatalf("%s: rows = %d, want the one landing", name, len(rows))
		}
		if got := rows[0].Polecat; got != "operator" {
			t.Errorf("%s: Polecat = %q, want operator", name, got)
		}
		if got := rows[0].CrewAgent; got != "operator" {
			t.Errorf("%s: By = %q, want operator", name, got)
		}
	}
}

// An ops branch whose comments cannot be read reads the page's unreadable
// mark, never "operator": a failed read must not claim the operator submitted
// the landing (gt-f1fc2f).
func TestLandingRowsOpsBranchWithUnreadableCommentsReadsUnknown(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 18, 0, 0, 0, time.UTC)
	recs := []omRecord{{Record: landings.Record{
		Bead: "gt-dxtrer", Rig: "gastown", Branch: "crew/ops/gastown-post-land",
		OMVerdict: "approve", LandedAt: now.Add(-time.Minute),
	}}}
	unreadable := func(string, string) string { return submitterUnknown }
	rows := buildRecentLandings(now, recs, nil, nil, nil, nil, nil, landingNames{submitter: unreadable}, nil, nil, nil, nil, nil, 30)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want the one landing", len(rows))
	}
	if got := rows[0].Polecat; got != submitterUnknown {
		t.Errorf("Polecat = %q with unreadable comments, want %q", got, submitterUnknown)
	}
	if got := rows[0].CrewAgent; got != submitterUnknown {
		t.Errorf("By = %q with unreadable comments, want %q", got, submitterUnknown)
	}
}

// Every branch but the reserved ops one keeps the builder it names today, and
// the bead is not read for its submitter (gt-6ua0sn).
func TestLandingRowsOtherBranchesKeepTheirBuilder(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 18, 0, 0, 0, time.UTC)
	for branch, want := range map[string]string{
		"crew/dementus/gt-dxtrer":   "dementus",
		"polecat/ace/gt-dxtrer+abc": "ace",
		"crew":                      "",
		"crew/":                     "",
		"operator/dashboard":        "operator",
	} {
		recs := []omRecord{{Record: landings.Record{
			Bead: "gt-dxtrer", Rig: "gastown", Branch: branch,
			OMVerdict: "approve", LandedAt: now.Add(-time.Minute),
		}}}
		asked := false
		submittedBy := func(string, string) string { asked = true; return "town/crew/overseer" }
		rows := buildRecentLandings(now, recs, nil, nil, nil, nil, nil, landingNames{submitter: submittedBy}, nil, nil, nil, nil, nil, 30)
		if len(rows) != 1 {
			t.Fatalf("%s: rows = %d, want the one landing", branch, len(rows))
		}
		if got := rows[0].Polecat; got != want {
			t.Errorf("branch %q Polecat = %q, want %q", branch, got, want)
		}
		if asked {
			t.Errorf("branch %q read the bead's submitter, want only an ops branch to", branch)
		}
	}
}

// A rejected landing on the ops branch is named from the same rule: the
// submission log names the branch, and the bead names who submitted it
// (gt-6ua0sn).
func TestLandingRowsOpsRejectedRowNamesItsSubmitter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 18, 0, 0, 0, time.UTC)
	subs := []land.SubmissionRecord{
		{Rig: "gastown", Bead: "gt-dxtrer", Branch: "crew/ops/gastown-post-land", SeenAt: now.Add(-time.Hour)},
	}
	rejs := []omRejection{{At: now.Add(-30 * time.Minute), Bead: "gt-dxtrer", Kind: "review"}}
	submittedBy := func(string, string) string { return "town/crew/overseer" }

	rows := buildRecentLandings(now, nil, nil, rejs, nil, nil, nil, landingNames{submitter: submittedBy}.withSubmissions(subs), nil, nil, nil, nil, nil, 30)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want the one rejection", len(rows))
	}
	if got := rows[0].Polecat; got != "overseer" {
		t.Errorf("rejected ops row Polecat = %q, want overseer", got)
	}
	rows = buildRecentLandings(now, nil, nil, rejs, nil, nil, nil, landingNames{}.withSubmissions(subs), nil, nil, nil, nil, nil, 30)
	if got := rows[0].Polecat; got != "operator" {
		t.Errorf("rejected ops row with no submitter = %q, want operator", got)
	}
}

// A rejected landing's By column names the polecat or crew member that
// submitted it: the one on its last submitted branch, "polecat/<name>/..." or
// "crew/<name>/...". A bead whose submission names no branch, and one with no
// submission at all, draws the dash — never a model name, which is not a
// submitter (gt-gclus).
func TestBuildRecentLandingsNamesARejectedRowFromItsBranch(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 26, 20, 30, 0, 0, time.UTC)
	subs := []land.SubmissionRecord{
		// gt-resubmitted was submitted twice: the newest branch is the name.
		{Rig: "gastown", Bead: "gt-resubmitted", Branch: "polecat/mica/gt-resubmitted+old", SeenAt: now.Add(-3 * time.Hour)},
		{Rig: "gastown", Bead: "gt-resubmitted", Branch: "polecat/agate/gt-resubmitted+new", SeenAt: now.Add(-time.Hour)},
		{Rig: "gastown", Bead: "gt-crew", Branch: "crew/heron/gt-js6di-merge", SeenAt: now.Add(-2 * time.Hour)},
		{Rig: "gastown", Bead: "gt-nobranch", Branch: "", SeenAt: now.Add(-2 * time.Hour)},
	}
	rejs := []omRejection{
		{At: now.Add(-50 * time.Minute), Bead: "gt-resubmitted", Kind: "review"},
		{At: now.Add(-50 * time.Minute), Bead: "gt-crew", Kind: "conflict"},
		{At: now.Add(-50 * time.Minute), Bead: "gt-nobranch", Kind: "review"},
		{At: now.Add(-50 * time.Minute), Bead: "gt-unknown", Kind: "review"},
	}

	rows := buildRecentLandings(now, nil, nil, rejs, nil, nil, nil, landingNames{}.withSubmissions(subs), nil, nil, nil, nil, nil, 30)
	byBead := map[string]dashboard.LandingRow{}
	for _, r := range rows {
		byBead[r.Bead] = r
	}
	for bead, want := range map[string]string{
		"gt-resubmitted": "agate",
		"gt-crew":        "heron",
		"gt-nobranch":    "",
		"gt-unknown":     "",
	} {
		if got := byBead[bead].Polecat; got != want {
			t.Errorf("%s By = %q, want %q", bead, got, want)
		}
	}

	// A caller with no lookup names no one: the rejection is still a row, and
	// nothing is read to fill its By in.
	for _, r := range buildRecentLandings(now, nil, nil, rejs, nil, nil, nil, landingNames{}, nil, nil, nil, nil, nil, 30) {
		if r.Polecat != "" {
			t.Errorf("%s By = %q with no lookup, want a dash", r.Bead, r.Polecat)
		}
	}
}

// A rejection reassigns the bead, so by the time the row is drawn the bead's
// holder is a different polecat: the running row the caller built names the new
// holder (mica), and the rejected row still names the agent on the last
// submitted branch (agate). Reading the bead instead would name the wrong one
// (gt-gclus).
func TestAReassignedBeadsRejectedRowStillNamesItsSubmitter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 26, 20, 30, 0, 0, time.UTC)
	subs := []land.SubmissionRecord{
		{Rig: "gastown", Bead: "gt-reassigned", Branch: "polecat/agate/gt-reassigned+1", SeenAt: now.Add(-2 * time.Hour)},
	}
	// agate submits, the rejection reassigns the bead to mica: production reads
	// the holder as polecatOfAssignee over the bead's assignee, so the running
	// row names mica while the rejected row keeps naming agate.
	assignee := "gastown/polecats/agate"
	polecatFor := func(rig, bead string) string { return polecatOfAssignee(assignee) }
	if got := polecatFor("gastown", "gt-reassigned"); got != "agate" {
		t.Fatalf("holder before the reassignment = %q, want agate", got)
	}
	assignee = "gastown/polecats/mica"
	live := runningRows(
		[]omMerge{{At: now.Add(-10 * time.Minute), Bead: "gt-reassigned"}},
		func(string) string { return "gastown" },
		polecatFor,
	)
	rejs := []omRejection{{At: now.Add(-time.Hour), Bead: "gt-reassigned", Kind: "review"}}

	rows := buildRecentLandings(now, nil, nil, rejs, live, nil, nil, landingNames{}.withSubmissions(subs), nil, nil, nil, nil, nil, 30)
	var rejected, running *dashboard.LandingRow
	for i := range rows {
		switch rows[i].Outcome {
		case "rejected":
			rejected = &rows[i]
		case "running":
			running = &rows[i]
		}
	}
	if running == nil || running.Polecat != "mica" {
		t.Fatalf("running row = %+v, want the bead's new holder mica", running)
	}
	if rejected == nil || rejected.Polecat != "agate" {
		t.Fatalf("rejected row = %+v, want the submitter on the last submitted branch, agate", rejected)
	}
}

// A rejection line names no rig, and a bead with no landed record has no landed
// record to name one, so the row takes its rig from the bead's prefix (gt-a64mi).
// Without it the row falls back to gastown and the crew and submitter lookups
// ask the wrong rig, so a beads-rig crew landing draws a blank By.
func TestBuildRecentLandingsRejectedRowOfAnUnlandedBeadTakesItsRigFromThePrefix(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 5, 14, 0, 0, 0, time.UTC)
	subs := []land.SubmissionRecord{
		{Rig: "beads", Bead: "be-xu2.22", Branch: "crew/dipper/be-xu2.22", SeenAt: now.Add(-time.Hour)},
	}
	rejs := []omRejection{{At: now.Add(-30 * time.Minute), Bead: "be-xu2.22", Kind: "review"}}
	rigOfBead := func(bead string) string {
		if strings.HasPrefix(bead, "be-") {
			return "beads"
		}
		return ""
	}
	var whoAsked, crewAsked []string
	submitters := landingNames{}.withSubmissions(subs).who
	crewOf := crewLandingLookup(subs)
	who := func(rig, bead string) string { whoAsked = append(whoAsked, rig); return submitters(rig, bead) }
	crew := func(rig, bead string) bool { crewAsked = append(crewAsked, rig); return crewOf(rig, bead) }

	rows := buildRecentLandings(now, nil, nil, rejs, nil, nil, nil, landingNames{who: who}, crew, nil, rigOfBead, nil, nil, 30)
	if len(rows) != 1 {
		t.Fatalf("%d rows, want 1: %+v", len(rows), rows)
	}
	row := rows[0]
	if row.Rig != "beads" {
		t.Errorf("Rig = %q, want beads: the bead has no landed record, so its prefix routes it", row.Rig)
	}
	if row.Polecat != "dipper" || !row.Crew || row.CrewAgent != "dipper" {
		t.Errorf("row = %+v, want the crew member dipper from the beads-rig branch", row)
	}
	if len(crewAsked) == 0 {
		t.Fatal("crew lookup was never asked")
	}
	for _, rig := range append(whoAsked, crewAsked...) {
		if rig != "beads" {
			t.Errorf("a lookup was asked for rig %q, want beads", rig)
		}
	}
}

// When the bead has a landed record, its rig is the landed record's, and the
// prefix is not consulted for the row. The prefix here names the wrong rig, so a
// row that took the prefix first would draw gastown (gt-a64mi).
func TestBuildRecentLandingsLandedRigOutranksThePrefix(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 5, 14, 0, 0, 0, time.UTC)
	recs := []omRecord{
		{Record: landings.Record{Bead: "be-xu2.22", Rig: "beads", Branch: "crew/dipper/be-xu2.22", OMVerdict: "approve", LandedAt: now.Add(-2 * time.Hour)}},
	}
	rejs := []omRejection{{At: now.Add(-30 * time.Minute), Bead: "be-xu2.22", Kind: "review"}}
	rigOfBead := func(string) string { return "gastown" }

	rows := buildRecentLandings(now, recs, nil, rejs, nil, nil, nil, landingNames{}, nil, nil, rigOfBead, nil, nil, 30)
	var rejected *dashboard.LandingRow
	for i := range rows {
		if rows[i].Outcome == "rejected" {
			rejected = &rows[i]
		}
	}
	if rejected == nil {
		t.Fatalf("no rejected row in %+v", rows)
	}
	if rejected.Rig != "beads" {
		t.Errorf("rejected Rig = %q, want beads: the landed record's rig outranks the prefix", rejected.Rig)
	}
}

// A prefix no route claims answers "", and the row keeps the gastown fallback it
// had before the prefix lookup existed: the same row, field for field, as a
// caller that passes no prefix lookup (gt-a64mi).
func TestBuildRecentLandingsUnknownPrefixKeepsTodaysRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 5, 14, 0, 0, 0, time.UTC)
	subs := []land.SubmissionRecord{
		{Rig: "gastown", Bead: "gt-unrouted", Branch: "polecat/agate/gt-unrouted+x", SeenAt: now.Add(-time.Hour)},
	}
	rejs := []omRejection{{At: now.Add(-30 * time.Minute), Bead: "gt-unrouted", Kind: "review"}}
	unrouted := func(string) string { return "" }

	withPrefix := buildRecentLandings(now, nil, nil, rejs, nil, nil, nil, landingNames{}.withSubmissions(subs), nil, nil, unrouted, nil, nil, 30)
	before := buildRecentLandings(now, nil, nil, rejs, nil, nil, nil, landingNames{}.withSubmissions(subs), nil, nil, nil, nil, nil, 30)
	if !reflect.DeepEqual(withPrefix, before) {
		t.Errorf("rows with an unrouted prefix = %+v, want the same as with no prefix lookup = %+v", withPrefix, before)
	}
	if len(before) != 1 || before[0].Rig != "gastown" || before[0].Polecat != "agate" {
		t.Errorf("row = %+v, want gastown rig and submitter agate", before)
	}
}

// The lookup production passes buildRecentLandings is landingRig(townRoot), a
// bead-level lookup through the town's routes table (dashboard.go), not a
// hand-built stub. This drives that lookup over a real routes.jsonl: a rejected
// row of a never-landed bead takes the rig the table routes its prefix to, and
// the crew and submitter lookups are asked for that rig. It fails if landingRig
// stops reading the table, leaving the row on the gastown fallback (gt-a64mi).
func TestBuildRecentLandingsRigComesFromTheProductionRoutesFile(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	routes := `{"prefix":"be-","path":"beads/mayor/rig"}
`
	if err := os.WriteFile(filepath.Join(beadsDir, beads.RoutesFileName), []byte(routes), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 5, 14, 0, 0, 0, time.UTC)
	subs := []land.SubmissionRecord{
		{Rig: "beads", Bead: "be-xu2.22", Branch: "crew/dipper/be-xu2.22", SeenAt: now.Add(-time.Hour)},
	}
	rejs := []omRejection{{At: now.Add(-30 * time.Minute), Bead: "be-xu2.22", Kind: "review"}}
	names, crewOf := landingNames{}.withSubmissions(subs).who, crewLandingLookup(subs)
	who := func(rig, bead string) string {
		if rig != "beads" {
			t.Errorf("submitter lookup for rig %q, want the rig the route table names", rig)
		}
		return names(rig, bead)
	}
	crew := func(rig, bead string) bool {
		if rig != "beads" {
			t.Errorf("crew lookup for rig %q, want the rig the route table names", rig)
		}
		return crewOf(rig, bead)
	}

	rows := buildRecentLandings(now, nil, nil, rejs, nil, nil, nil, landingNames{who: who}, crew, nil, landingRig(townRoot), nil, nil, 30)
	if len(rows) != 1 {
		t.Fatalf("%d rows, want 1: %+v", len(rows), rows)
	}
	if row := rows[0]; row.Rig != "beads" || row.Polecat != "dipper" || !row.Crew || row.CrewAgent != "dipper" {
		t.Errorf("row = %+v, want dipper's crew row of the beads rig the routes file names", rows[0])
	}
}

// A landed row's By is unchanged: it keeps the polecat or crew member its own
// landing record's branch names, and takes no name from the submission log,
// which may name an earlier submission of the bead. A landed record with no
// branch stays a dash (gt-gclus).
func TestBuildRecentLandingsLeavesALandedRowsByAlone(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 26, 20, 30, 0, 0, time.UTC)
	subs := []land.SubmissionRecord{
		{Rig: "gastown", Bead: "gt-landed", Branch: "polecat/agate/gt-landed+1", SeenAt: now.Add(-2 * time.Hour)},
	}
	recs := []omRecord{
		{Record: landings.Record{Bead: "gt-landed", Rig: "gastown", Branch: "crew/heron/gt-landed", OMVerdict: "approve", LandedAt: now.Add(-time.Hour)}},
		{Record: landings.Record{Bead: "gt-nobranch", Rig: "gastown", OMVerdict: "approve", LandedAt: now.Add(-time.Hour)}},
	}

	rows := buildRecentLandings(now, recs, nil, nil, nil, nil, nil, landingNames{}.withSubmissions(subs), nil, nil, nil, nil, nil, 30)
	byBead := map[string]dashboard.LandingRow{}
	for _, r := range rows {
		byBead[r.Bead] = r
	}
	if got := byBead["gt-landed"].Polecat; got != "heron" {
		t.Errorf("landed row By = %q, want heron from its own record's branch", got)
	}
	if got := byBead["gt-nobranch"].Polecat; got != "" {
		t.Errorf("landed row with no branch By = %q, want a dash", got)
	}
}

// The names the dashboard shows come from the first-sight submission log, at
// the path the landing worker writes it to. The beads are never read, so no
// reassignment can change what a row says. The om review log is not a source:
// its agent field is the model the seat ran on, which the By column must not
// show as the submitter (gt-gclus).
func TestDashSubmittersReadsTheSubmissionLog(t *testing.T) {
	t.Parallel()
	town := t.TempDir()

	subPath := land.SubmissionsSeenPath(town)
	if err := os.MkdirAll(filepath.Dir(subPath), 0o700); err != nil {
		t.Fatal(err)
	}
	subs := `{"seen_at":"2026-10-26T19:00:00Z","bead":"gt-rejected","rig":"gastown","branch":"crew/heron/gt-rejected","head":"1111aaaa"}
{"seen_at":"2026-10-26T19:30:00Z","bead":"gt-other","rig":"gastown","branch":"polecat/mica/gt-other+1","head":"2222bbbb"}
`
	if err := os.WriteFile(subPath, []byte(subs), 0o600); err != nil {
		t.Fatal(err)
	}
	// A review record names the model gt-agent's seat ran on. It is not a
	// submitter, so the lookup names no one for that bead.
	revFile := land.TownReviewsFile(town)
	if err := os.MkdirAll(filepath.Dir(revFile.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	revs := `{"bead":"gt-agent","rig":"gastown","attempt":1,"score":0.4,"verdict":"request_changes","agent":"claude-haiku","findings":2,"bar":0.8,"at":"2026-10-26T19:30:00Z"}
`
	if err := os.WriteFile(revFile.Path, []byte(revs), 0o600); err != nil {
		t.Fatal(err)
	}

	submitters := newDashSubmitters(town, nil)
	who := submitters.get()
	for bead, want := range map[string]string{
		"gt-rejected": "heron",
		"gt-other":    "mica",
		"gt-agent":    "",
		"gt-nobody":   "",
	} {
		if got := who("gastown", bead); got != want {
			t.Errorf("%s By = %q, want %q", bead, got, want)
		}
	}
	// The same records say which landings a crew session built: heron's branch
	// is a crew branch, mica's a polecat's, and a bead the log never saw has
	// neither (gt-kmp7c).
	crew := submitters.crewLookup()
	for bead, want := range map[string]bool{
		"gt-rejected": true,
		"gt-other":    false,
		"gt-nobody":   false,
	} {
		if got := crew("gastown", bead); got != want {
			t.Errorf("%s crew = %v, want %v", bead, got, want)
		}
	}
}

// The lookup follows the log: once a bead is resubmitted the row names the
// newest submitter, so a cached lookup that ignored the file's growth would
// keep showing the old name (gt-gclus).
func TestDashSubmittersRereadsWhenTheLogGrows(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	subPath := land.SubmissionsSeenPath(town)
	if err := os.MkdirAll(filepath.Dir(subPath), 0o700); err != nil {
		t.Fatal(err)
	}
	first := `{"seen_at":"2026-10-26T19:00:00Z","bead":"gt-rework","rig":"gastown","branch":"polecat/agate/gt-rework+1","head":"1111aaaa"}
`
	if err := os.WriteFile(subPath, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newDashSubmitters(town, nil)
	if got := s.get()("gastown", "gt-rework"); got != "agate" {
		t.Fatalf("By = %q after the first submission, want agate", got)
	}

	// The bead comes back from rework and mica resubmits it: the last submitted
	// branch is now mica's.
	second := first + `{"seen_at":"2026-10-26T20:00:00Z","bead":"gt-rework","rig":"gastown","branch":"polecat/mica/gt-rework+2","head":"3333cccc"}
`
	if err := os.WriteFile(subPath, []byte(second), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.get()("gastown", "gt-rework"); got != "mica" {
		t.Errorf("By = %q after the resubmission, want mica: the lookup must re-read a log that grew", got)
	}
}

// writeUnreadableSubmissionLog puts a submission log at path whose one line is
// past the reader's line buffer, so reading it fails without the file going
// missing or locked: a read error a later poll can find cured on the same
// stamp.
func writeUnreadableSubmissionLog(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	broken := strings.Repeat("x", 2<<20) + "\n"
	if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	return broken
}

// A submission log that cannot be read is reported, not dropped, and names
// "?": a dash would claim the submitter is unknown, and an unreadable log does
// not know that (gt-gclus, gt-72xqp).
func TestDashSubmittersReportsAnUnreadableLog(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	subPath := land.SubmissionsSeenPath(town)
	writeUnreadableSubmissionLog(t, subPath)

	var lines []string
	submitters := newDashSubmitters(town, func(format string, args ...any) {
		lines = append(lines, fmt.Sprintf(format, args...))
	})
	if got := submitters.get()("gastown", "gt-rework"); got != "?" {
		t.Errorf("By = %q with an unreadable log, want \"?\"", got)
	}
	// The records that would say a landing was a crew's are unreadable too, so
	// the row draws a dash rather than claiming a crew built it (gt-kmp7c).
	if submitters.crewLookup()("gastown", "gt-rework") {
		t.Errorf("crew = true with an unreadable log, want false")
	}
	if len(lines) != 1 {
		t.Fatalf("reported %d line(s) %q, want one saying the read failed", len(lines), lines)
	}
	if !strings.Contains(lines[0], subPath) {
		t.Errorf("reported %q, want the log's path %s named", lines[0], subPath)
	}
}

// A log that stays unreadable is reported once, not on every poll: the page
// asks for the lookup on each publish, and the same failure again says nothing
// new. A failure that moved, a log that becomes readable, and a failure after
// a good read are all news (gt-72xqp).
func TestDashSubmittersReportsAPersistentFailureOnce(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	subPath := land.SubmissionsSeenPath(town)
	writeUnreadableSubmissionLog(t, subPath)

	var lines []string
	s := newDashSubmitters(town, func(format string, args ...any) {
		lines = append(lines, fmt.Sprintf(format, args...))
	})
	for i := 0; i < 3; i++ {
		if got := s.get()("gastown", "gt-rework"); got != "?" {
			t.Fatalf("poll %d By = %q with an unreadable log, want \"?\"", i, got)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("reported %d line(s) %q over three polls of one unreadable log, want one", len(lines), lines)
	}

	// The log grew and is still unreadable: a failure at a new stamp is news.
	if err := os.WriteFile(subPath, []byte(strings.Repeat("y", 3<<20)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.get()("gastown", "gt-rework"); got != "?" {
		t.Fatalf("By = %q with the moved log still unreadable, want \"?\"", got)
	}
	if len(lines) != 2 {
		t.Fatalf("reported %d line(s) %q, want a second for the failure at the new stamp", len(lines), lines)
	}

	good := `{"seen_at":"2026-10-26T19:00:00Z","bead":"gt-rework","rig":"gastown","branch":"polecat/agate/gt-rework+1","head":"1111aaaa"}`
	if err := os.WriteFile(subPath, []byte(good+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.get()("gastown", "gt-rework"); got != "agate" {
		t.Fatalf("By = %q once the log is readable, want agate", got)
	}
	if len(lines) != 2 {
		t.Fatalf("reported %d line(s) %q, want none for a read that succeeded", len(lines), lines)
	}

	// Broken again after a good read: that failure is reported too, never
	// swallowed as the one before it.
	if err := os.WriteFile(subPath, []byte(strings.Repeat("z", 2<<20)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.get()("gastown", "gt-rework"); got != "?" {
		t.Fatalf("By = %q with the log unreadable again, want \"?\"", got)
	}
	if len(lines) != 3 {
		t.Fatalf("reported %d line(s) %q, want the failure after a good read reported again", len(lines), lines)
	}
}

// A read that failed is not remembered: the next poll reads the log again even
// though the file did not move, so a log that becomes readable on the same
// stamp is picked up instead of reading "?" until something writes it
// (gt-gclus).
func TestDashSubmittersRetriesAFailedRead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	subPath := land.SubmissionsSeenPath(town)
	broken := writeUnreadableSubmissionLog(t, subPath)
	// Pin the mtime, and cure the log in place below with the broken one's
	// size: its stamp then does not move, so only a read that was never cached
	// can name the submitter.
	pinned := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(subPath, pinned, pinned); err != nil {
		t.Fatal(err)
	}

	s := newDashSubmitters(town, nil)
	if got := s.get()("gastown", "gt-rework"); got != "?" {
		t.Fatalf("By = %q with an unreadable log, want \"?\"", got)
	}

	good := `{"seen_at":"2026-10-26T19:00:00Z","bead":"gt-rework","rig":"gastown","branch":"polecat/agate/gt-rework+1","head":"1111aaaa"}`
	// The readable log is the record on one line and blank lines after it: the
	// reader skips a blank line, so the size matches the broken log's while
	// every line is short enough to read.
	cured := good + "\n" + strings.Repeat("\n", len(broken)-len(good)-1)
	if err := os.WriteFile(subPath, []byte(cured), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(subPath, pinned, pinned); err != nil {
		t.Fatal(err)
	}

	if got := s.get()("gastown", "gt-rework"); got != "agate" {
		t.Errorf("By = %q once the log is readable, want agate: a failed read must not be cached", got)
	}
}

// TestRunningLandingsLifecycle drives the daemon.log merge bookkeeping through
// the four states a bead's landing can be in: merged and still running, landed
// (no longer running), rejected (no longer running), and merged before a
// daemon restart (a ghost: the restart killed the pass, so nothing is running).
func TestRunningLandingsLifecycle(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 4, 19, 40, 0, 0, time.Local)
	since := now.Add(-trendHours * time.Hour)
	r := &omReader{}
	for _, line := range []string{
		"2026/10/04 19:36:21 landing_worker: [land] gt-live: merged adbe8221 onto origin/main (2c1888b5) as c3b7fe9c; gating the merged tree, then om review",
		"2026/10/04 19:30:27 landing_worker: [land] gt-done: merged 408a979e onto origin/main (ba00cbb7) as b11b439c; gating the merged tree, then om review",
		"2026/10/04 19:30:29 landing_worker: [land] gt-done: landed b11b439c on origin/main (patch-id 4b174513)",
		"2026/10/04 19:24:00 landing_worker: [land] gt-rej: merged 66ce5867 onto origin/main (c0e6fd98) as 7dc230af; pushing the merge candidate",
		"2026/10/04 19:25:00 landing_worker: [land] gt-rej: rejected (review): om requested changes",
		// Two merges for one bead: a requeued landing re-merges, and only its
		// newest merge is the one in flight.
		"2026/10/04 19:20:00 landing_worker: [land] gt-retry: merged 1111aaaa onto origin/main (ba00cbb7) as 2222bbbb; gating the merged tree",
		"2026/10/04 19:28:00 landing_worker: [land] gt-retry: rejected (gate): gate failed on the merged tree",
		"2026/10/04 19:33:00 landing_worker: [land] gt-retry: merged 1111aaaa onto origin/main (ba00cbb7) as 3333cccc; gating the merged tree",
	} {
		r.parseLogLine(line)
	}
	got := r.running(since)
	if len(got) != 2 {
		t.Fatalf("running = %+v, want the live merge and the requeued one", got)
	}
	if got[0].Bead != "gt-live" || got[1].Bead != "gt-retry" {
		t.Errorf("running beads = %s, %s; want gt-live then gt-retry (newest merge first)", got[0].Bead, got[1].Bead)
	}
	if want := time.Date(2026, 10, 4, 19, 36, 21, 0, time.Local); !got[0].At.Equal(want) {
		t.Errorf("gt-live merge at %v, want %v", got[0].At, want)
	}

	// A restart closes every merge in flight: the pass is gone with the process.
	r.parseLogLine("2026/10/04 19:38:00 Daemon starting (PID 4242)")
	if got := r.running(since); len(got) != 0 {
		t.Errorf("running after a daemon start = %+v, want none", got)
	}
	// A landing merged after the start is live again.
	r.parseLogLine("2026/10/04 19:39:00 landing_worker: [land] gt-next: merged 4444dddd onto origin/main (ba00cbb7) as 5555eeee; gating the merged tree")
	if got := r.running(since); len(got) != 1 || got[0].Bead != "gt-next" {
		t.Errorf("running after a fresh merge = %+v, want gt-next", got)
	}
}

// TestRunningLandingsDropOutOfWindow keeps a merge the log still holds but the
// table's window has passed out of the running set, so an old ghost cannot be
// revived by a merge line that aged out of the scan.
func TestRunningLandingsDropOutOfWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 4, 19, 40, 0, 0, time.Local)
	r := &omReader{}
	r.parseLogLine("2026/10/03 09:00:00 landing_worker: [land] gt-old: merged 1111aaaa onto origin/main (2222bbbb) as 3333cccc; gating the merged tree")
	if got := r.running(now.Add(-trendHours * time.Hour)); len(got) != 0 {
		t.Errorf("running = %+v, want none: the merge is a day old", got)
	}
}

// TestBuildRecentLandingsPutsRunningRowsOnTopUncapped is the table's contract
// for a live landing: it is a row above every finished one, and the cap counts
// finished landings only, so a busy day cannot hide a landing in flight. The
// cap keeps the newest finished rows; the limit here is the test's own, and
// what production passes is pinned by
// TestBuildRecentLandingsBoundsTheTableAtTheProductionCap (gt-1j1bf).
func TestBuildRecentLandingsPutsRunningRowsOnTopUncapped(t *testing.T) {
	const capRows = 10
	t.Parallel()
	now := time.Date(2026, 10, 4, 19, 40, 0, 0, time.UTC)
	var recs []omRecord
	for i := 0; i < 40; i++ {
		recs = append(recs, omTestRec(fmt.Sprintf("gt-%d", i), "approve", 0.9, "daemon", now.Add(-time.Duration(i+1)*time.Minute)))
	}
	live := []dashboard.LandingRow{{At: now.Add(-time.Minute), Bead: "gt-live", Rig: "gastown", Outcome: "running"}}
	rows := buildRecentLandings(now, recs, nil, nil, live, nil, nil, landingNames{}, nil, nil, nil, nil, nil, capRows)

	if len(rows) != capRows+1 {
		t.Fatalf("rows = %d, want %d: the live row is not one of the capped finished rows", len(rows), capRows+1)
	}
	if rows[0].Bead != "gt-live" || rows[0].Outcome != "running" {
		t.Errorf("row 0 = %+v, want the running landing on top", rows[0])
	}
	for i, r := range rows[1:] {
		if r.Outcome != "landed" {
			t.Fatalf("row %d = %+v, want a finished landing below the live one", i+1, r)
		}
	}
	if rows[1].Bead != "gt-0" || rows[capRows].Bead != fmt.Sprintf("gt-%d", capRows-1) {
		t.Errorf("finished rows run %s..%s, want the newest cap (gt-0..gt-%d)", rows[1].Bead, rows[capRows].Bead, capRows-1)
	}
}

// TestBuildRecentLandingsBoundsTheTableAtTheProductionCap pins the row bound
// production passes: a non-positive value would bound nothing, and a day with
// more rows than the cap keeps the newest ones rather than growing the table
// with the log (gt-1j1bf).
func TestBuildRecentLandingsBoundsTheTableAtTheProductionCap(t *testing.T) {
	t.Parallel()
	if recentLandingRows <= 0 {
		t.Fatalf("recentLandingRows = %d: a non-positive cap bounds nothing", recentLandingRows)
	}
	now := time.Date(2026, 10, 4, 19, 40, 0, 0, time.UTC)
	const over = 5
	recs := make([]omRecord, 0, recentLandingRows+over)
	for i := range recentLandingRows + over {
		recs = append(recs, omTestRec(fmt.Sprintf("gt-%d", i), "approve", 0.9, "daemon", now.Add(-time.Duration(i)*time.Second)))
	}
	rows := buildRecentLandings(now, recs, nil, nil, nil, nil, nil, landingNames{}, nil, nil, nil, nil, nil, recentLandingRows)
	if len(rows) != recentLandingRows {
		t.Fatalf("rows = %d, want %d: the table keeps its bound", len(rows), recentLandingRows)
	}
	last := recentLandingRows - 1
	if rows[0].Bead != "gt-0" || rows[last].Bead != fmt.Sprintf("gt-%d", last) {
		t.Errorf("rows run %s..%s, want the newest %d (gt-0..gt-%d)", rows[0].Bead, rows[last].Bead, recentLandingRows, last)
	}
}

// TestRunningRowsCarryRigAndPolecat checks the two facts a live row has no
// landing record to read: the rig its bead's prefix routes to, and the polecat
// holding the bead.
func TestRunningRowsCarryRigAndPolecat(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 4, 19, 36, 21, 0, time.Local)
	rows := runningRows([]omMerge{{At: at, Bead: "ma-7js"}},
		func(bead string) string { return map[string]string{"ma-7js": "mango"}[bead] },
		func(rig, bead string) string {
			if rig != "mango" || bead != "ma-7js" {
				t.Errorf("polecat lookup for %s/%s, want the rig the row resolved", rig, bead)
			}
			return "opal"
		})
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	if r := rows[0]; r.Bead != "ma-7js" || r.Rig != "mango" || r.Polecat != "opal" || r.Outcome != "running" || !r.At.Equal(at) {
		t.Errorf("live row = %+v, want mango/opal running at %v", r, at)
	}
}

// TestLandingRigFollowsTheRoutesFile covers every rig with a landing worker,
// not just the one that logs the most: the rig comes from the town's routes, so
// a bead of any rig resolves, and one no route claims stays blank.
func TestLandingRigFollowsTheRoutesFile(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	routes := `{"prefix":"gt-","path":"gastown/mayor/rig"}
{"prefix":"ma-","path":"mango/mayor/rig"}
`
	if err := os.WriteFile(filepath.Join(beadsDir, beads.RoutesFileName), []byte(routes), 0o644); err != nil {
		t.Fatal(err)
	}
	rigFor := landingRig(townRoot)
	for bead, want := range map[string]string{"gt-xeiwt": "gastown", "ma-7js": "mango", "zz-1": ""} {
		if got := rigFor(bead); got != want {
			t.Errorf("landingRig(%q) = %q, want %q", bead, got, want)
		}
	}
}

func TestPolecatOfAssignee(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"gastown/polecats/mica": "mica", "gastown/crew/operator": "", "": "", "mica": "", "gastown/polecats/": "",
	} {
		if got := polecatOfAssignee(in); got != want {
			t.Errorf("polecatOfAssignee(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestDashLoadsTrimsTheFilePeriodically: a long-lived dashboard samples the
// host about every 10s, so the file must not grow with every sample ever
// taken. Past a bounded number of appends the writer rewrites it with just
// the kept window, which is the only thing that removes a sample the window
// has rolled past (gt-2czgm).
func TestDashLoadsTrimsTheFilePeriodically(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	start := time.Date(2026, 10, 3, 18, 0, 0, 0, time.Local)
	cur := start
	l := newDashLoads(dir, func() time.Time { return cur })
	path := filepath.Join(dir, ".runtime", "dashboard-load.jsonl")

	// Three samples land inside the window.
	stale := []time.Time{start, start.Add(-time.Hour), start.Add(-2 * time.Hour)}
	for i, at := range stale {
		l.append(at, float64(i)+1)
	}

	// Two days pass: those samples are now outside the 24h window, so only a
	// rewrite can clear them from the file.
	cur = start.Add(48 * time.Hour)
	for i := 0; i < loadRewriteEvery; i++ {
		l.append(cur.Add(time.Duration(i)*time.Second), 9.5)
	}

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range stale {
		if strings.Contains(string(body), at.Format(time.RFC3339)) {
			t.Errorf("the file still holds the trimmed sample %s; a periodic rewrite must drop it", at.Format(time.RFC3339))
		}
	}
	// The rewrite is a temp file renamed into place, so nothing is left over.
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".runtime", "dashboard-load-*.jsonl")); len(leftovers) != 0 {
		t.Errorf("temp files left behind: %v", leftovers)
	}
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm() != 0o644 {
		t.Errorf("file mode = %v, want 0644", fi.Mode().Perm())
	}
}

// TestBuildRecentLandingsCarriesThePolecatTime covers the column's row data: a
// landing's record carries the time its bead's polecat seats spent hooked on
// it, with the attempts that make it up and the bound the record marks, lower
// or — for a time read from the bead's dispatch — upper; a record with no time
// of its own (a crew landing, or one written before the reading existed)
// carries none, so the page draws a dash (gt-90wi1, gt-v7ptp).
func TestBuildRecentLandingsCarriesThePolecatTime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC)
	recs := []omRecord{
		{Record: landings.Record{
			Bead: "gt-timed", Rig: "gastown", Branch: "polecat/opal/gt-timed+x", OMVerdict: "approve", LandedAt: now.Add(-time.Minute),
			PolecatSecs: 1380, PolecatLowerBound: true,
			PolecatAttempts: []land.PolecatAttempt{{Seat: "gastown/opal", Secs: 840}, {Seat: "gastown/jade", Secs: 540}},
		}},
		{Record: landings.Record{
			Bead: "gt-upper", Rig: "gastown", Branch: "polecat/morsov/gt-upper+z", OMVerdict: "approve", LandedAt: now.Add(-time.Minute),
			PolecatSecs: 1200, PolecatUpperBound: true,
			PolecatAttempts: []land.PolecatAttempt{{Seat: "gastown/morsov", Secs: 1200, UpperBound: true, From: land.PolecatFromSling}},
		}},
		{Record: landings.Record{
			Bead: "gt-open", Rig: "gastown", Branch: "polecat/onyx/gt-open+y", OMVerdict: "approve", LandedAt: now.Add(-2 * time.Minute),
			PolecatLowerBound: true,
			PolecatAttempts:   []land.PolecatAttempt{{Seat: "gastown/onyx", LowerBound: true}},
		}},
		{Record: landings.Record{
			Bead: "gt-crew", Rig: "gastown", Branch: "operator/dashboard", OMVerdict: "skipped", LandedAt: now.Add(-3 * time.Minute),
		}},
	}

	rows := buildRecentLandings(now, recs, nil, nil, nil, nil, nil, landingNames{}, nil, nil, nil, nil, nil, 30)
	byBead := map[string]dashboard.LandingRow{}
	for _, r := range rows {
		byBead[r.Bead] = r
	}

	if r := byBead["gt-timed"]; r.PolecatSecs == nil || *r.PolecatSecs != 1380 || !r.PolecatLowerBound {
		t.Errorf("timed row polecat time = %v lower bound %v, want 1380 and a lower bound", r.PolecatSecs, r.PolecatLowerBound)
	}
	if got, want := byBead["gt-timed"].PolecatAttempts, []dashboard.PolecatAttempt{{Seat: "gastown/opal", Secs: 840}, {Seat: "gastown/jade", Secs: 540}}; !reflect.DeepEqual(got, want) {
		t.Errorf("timed row attempts = %+v, want %+v", got, want)
	}
	// A time read from the bead's dispatch reaches the row marked an upper
	// bound, not downgraded to a floor or dropped (gt-v7ptp).
	if r := byBead["gt-upper"]; r.PolecatSecs == nil || *r.PolecatSecs != 1200 || !r.PolecatUpperBound || r.PolecatLowerBound {
		t.Errorf("upper row polecat time = %v upper %v lower %v, want 1200 and an upper bound", r.PolecatSecs, r.PolecatUpperBound, r.PolecatLowerBound)
	}
	if got, want := byBead["gt-upper"].PolecatAttempts, []dashboard.PolecatAttempt{{Seat: "gastown/morsov", Secs: 1200, UpperBound: true}}; !reflect.DeepEqual(got, want) {
		t.Errorf("upper row attempts = %+v, want %+v", got, want)
	}
	// An open attempt adds no time to the record: the column draws a dash and
	// the hover still lists the attempt, marked a floor as the record has it.
	if r := byBead["gt-open"]; r.PolecatSecs != nil || !r.PolecatLowerBound || len(r.PolecatAttempts) != 1 || !r.PolecatAttempts[0].LowerBound {
		t.Errorf("open-attempt row = %+v, want no time and one lower-bound attempt", r)
	}
	if r := byBead["gt-crew"]; r.PolecatSecs != nil || r.PolecatLowerBound || r.PolecatAttempts != nil {
		t.Errorf("crew row carries a polecat time: %+v", r)
	}
}

// A rejected row carries the polecat time its bead's spans log reads the way a
// landed record reads it, and a bead with no reading keeps a dash. The reader
// answers a running row's question with a different total, so a rejected row
// that took that reading would show it instead (gt-kmp7c).
func TestBuildRecentLandingsReadsARejectedRowsPolecatTime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC)
	rejs := []omRejection{
		{At: now.Add(-10 * time.Minute), Bead: "gt-rej", Kind: "review"},
		{At: now.Add(-20 * time.Minute), Bead: "gt-none", Kind: "gate"},
	}
	read := func(bead string, asOf time.Time) (float64, []land.PolecatAttempt, bool) {
		if bead != "gt-rej" {
			return 0, nil, false
		}
		if !asOf.IsZero() {
			// What a landing still running would read: the time so far, a floor.
			return 1500, []land.PolecatAttempt{{Seat: "gastown/opal", Secs: 1500, LowerBound: true}}, true
		}
		return 1380, []land.PolecatAttempt{{Seat: "gastown/opal", Secs: 1380}}, false
	}

	rows := buildRecentLandings(now, nil, nil, rejs, nil, nil, nil, landingNames{}, nil, read, nil, nil, nil, 30)
	byBead := map[string]dashboard.LandingRow{}
	for _, r := range rows {
		byBead[r.Bead] = r
	}
	if r := byBead["gt-rej"]; r.PolecatSecs == nil || *r.PolecatSecs != 1380 || r.PolecatLowerBound || len(r.PolecatAttempts) != 1 || r.PolecatAttempts[0].Seat != "gastown/opal" {
		t.Errorf("rejected row polecat time = %+v, want the 1380s reading and its seat, not the 1500s one a running row reads", r)
	}
	if r := byBead["gt-none"]; r.PolecatSecs != nil || r.PolecatAttempts != nil {
		t.Errorf("rejected row with no reading = %+v, want no polecat time", r)
	}
}

// A running row carries the time its bead's seats have spent so far, with the
// lower-bound mark: the landing has not ended, so the total is a floor. The
// reader counts a hooked seat from its start to the as-of time, so the row's
// total says which time the row was read at (gt-kmp7c).
func TestBuildRecentLandingsReadsARunningRowsTimeSoFar(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC)
	started := now.Add(-23 * time.Minute)
	live := []dashboard.LandingRow{{At: now.Add(-time.Minute), Bead: "gt-run", Rig: "gastown", Outcome: "running"}}
	read := func(bead string, asOf time.Time) (float64, []land.PolecatAttempt, bool) {
		if asOf.IsZero() {
			// The landed reading: an attempt still open adds no time.
			return 0, []land.PolecatAttempt{{Seat: "gastown/onyx", LowerBound: true}}, true
		}
		secs := asOf.Sub(started).Seconds()
		return secs, []land.PolecatAttempt{{Seat: "gastown/onyx", Secs: secs, LowerBound: true}}, true
	}

	rows := buildRecentLandings(now, nil, nil, nil, live, nil, nil, landingNames{}, nil, read, nil, nil, nil, 30)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want the one running row", rows)
	}
	if r := rows[0]; r.PolecatSecs == nil || *r.PolecatSecs != 1380 || !r.PolecatLowerBound {
		t.Errorf("running row polecat time = %v lower bound %v, want 1380s (its seat's time up to now) and the lower-bound mark", r.PolecatSecs, r.PolecatLowerBound)
	}
	if len(rows[0].PolecatAttempts) != 1 || rows[0].PolecatAttempts[0].Secs != 1380 {
		t.Errorf("running row attempts = %+v, want the seat's 1380s so far", rows[0].PolecatAttempts)
	}
}

// A landing built on a crew session's branch is marked crew, and a polecat's
// landing is not: the page reads crew in place of a dash for the first (gt-kmp7c).
func TestBuildRecentLandingsMarksACrewBranchRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC)
	recs := []omRecord{
		{Record: landings.Record{Bead: "gt-crew", Rig: "gastown", Branch: "crew/operator/gt-crew", OMVerdict: "approve", LandedAt: now.Add(-time.Minute)}},
		{Record: landings.Record{Bead: "gt-pc", Rig: "gastown", Branch: "polecat/opal/gt-pc+x", OMVerdict: "approve", LandedAt: now.Add(-2 * time.Minute)}},
	}

	rows := buildRecentLandings(now, recs, nil, nil, nil, nil, nil, landingNames{}, nil, nil, nil, nil, nil, 30)
	byBead := map[string]dashboard.LandingRow{}
	for _, r := range rows {
		byBead[r.Bead] = r
	}
	if !byBead["gt-crew"].Crew {
		t.Errorf("crew branch row is not marked crew: %+v", byBead["gt-crew"])
	}
	// The crew branch names its agent, so the row carries it for the By cell;
	// a polecat branch carries none.
	if got := byBead["gt-crew"].CrewAgent; got != "operator" {
		t.Errorf("crew branch row CrewAgent = %q, want the branch's agent operator", got)
	}
	if byBead["gt-pc"].Crew {
		t.Errorf("polecat branch row is marked crew: %+v", byBead["gt-pc"])
	}
	if got := byBead["gt-pc"].CrewAgent; got != "" {
		t.Errorf("polecat branch row CrewAgent = %q, want none", got)
	}
}

// A crew branch that names no agent ("crew//<bead>", "crew/") is still a crew
// row, and the row carries no agent: the page reads an empty crew_agent as
// "bird", so a builder that named the branch's first path element would draw a
// crew called "crew" instead. A running row keeps the polecat holding the
// bead in Polecat, but its agent still comes from the branch, which names
// none (gt-830fd, gt-3m5pj).
func TestBuildRecentLandingsMarksANoAgentCrewBranchRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC)
	recs := []omRecord{
		{Record: landings.Record{Bead: "gt-empty-agent", Rig: "gastown", Branch: "crew//gt-empty-agent", OMVerdict: "approve", LandedAt: now.Add(-time.Minute)}},
		{Record: landings.Record{Bead: "gt-bare", Rig: "gastown", Branch: "crew/", OMVerdict: "approve", LandedAt: now.Add(-2 * time.Minute)}},
	}
	live := []dashboard.LandingRow{
		{At: now.Add(-3 * time.Minute), Bead: "gt-running", Rig: "gastown", Polecat: "ace", Outcome: "running"},
	}
	subs := []land.SubmissionRecord{{Rig: "gastown", Bead: "gt-running", Branch: "crew//gt-running"}}

	rows := buildRecentLandings(now, recs, nil, nil, live, nil, nil, landingNames{}.withSubmissions(subs), crewLandingLookup(subs), nil, nil, nil, nil, 30)
	byBead := map[string]dashboard.LandingRow{}
	for _, r := range rows {
		byBead[r.Bead] = r
	}
	for bead, wantPolecat := range map[string]string{"gt-empty-agent": "", "gt-bare": "", "gt-running": "ace"} {
		r := byBead[bead]
		if !r.Crew {
			t.Errorf("%s is not marked crew: %+v", bead, r)
		}
		if r.CrewAgent != "" {
			t.Errorf("%s CrewAgent = %q, want none: the branch names no agent", bead, r.CrewAgent)
		}
		if r.Polecat != wantPolecat {
			t.Errorf("%s Polecat = %q, want %q", bead, r.Polecat, wantPolecat)
		}
	}
}

// spanTestClock is the spans store's clock, pinned so that the logs these tests
// write carry the times they name rather than the wall clock.
type spanTestClock struct{ at time.Time }

func (c spanTestClock) Now() time.Time { return c.at }

// The polecat-time reader the dashboard builds reads the spans log of the town
// it was handed — the landing worker's own store — so a rejected row and a
// landed record read one source. A seat still hooked adds no time to a landed
// reading, and its time so far once the row is read as of now (gt-kmp7c).
func TestSpanPolecatTimesReadsTheTownsSpansLog(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	start := time.Date(2026, 10, 26, 13, 50, 0, 0, time.UTC)
	store := spans.New(spans.DefaultDir(town), spanTestClock{at: start})
	if err := store.Start("gt-hooked", "gastown/opal"); err != nil {
		t.Fatal(err)
	}
	if err := store.Start("gt-done", "gastown/onyx"); err != nil {
		t.Fatal(err)
	}
	if err := store.End("gt-done", "gastown/onyx", spans.ReasonDone, start.Add(11*time.Minute)); err != nil {
		t.Fatal(err)
	}

	read := spanPolecatTimes(town)

	secs, attempts, lower := read("gt-done", time.Time{})
	if secs != 660 || len(attempts) != 1 || attempts[0].Seat != "gastown/onyx" || lower {
		t.Errorf("landed bead read = %v secs %+v lower %v, want 660s from gastown/onyx", secs, attempts, lower)
	}
	if secs, attempts, lower := read("gt-hooked", time.Time{}); secs != 0 || len(attempts) != 1 || attempts[0].Secs != 0 || !lower {
		t.Errorf("hooked bead's landed reading = %v secs %+v lower %v, want no time and a lower bound", secs, attempts, lower)
	}
	secs, attempts, lower = read("gt-hooked", start.Add(10*time.Minute))
	if secs != 600 || len(attempts) != 1 || attempts[0].Secs != 600 || !lower {
		t.Errorf("hooked bead's time so far = %v secs %+v lower %v, want 600s and a lower bound", secs, attempts, lower)
	}
	if secs, attempts, _ := read("gt-absent", start); secs != 0 || attempts != nil {
		t.Errorf("bead with no log = %v secs %+v, want nothing", secs, attempts)
	}
}

// The reader keeps a bead's summary only while its log is unchanged: a seat
// still hooked ends its attempt, and the next read shows the closed time rather
// than the reading the earlier poll kept (gt-kmp7c).
func TestSpanPolecatTimesRereadsALogThatMoved(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	start := time.Date(2026, 10, 26, 13, 50, 0, 0, time.UTC)
	store := spans.New(spans.DefaultDir(town), spanTestClock{at: start})
	if err := store.Start("gt-run", "gastown/opal"); err != nil {
		t.Fatal(err)
	}

	read := spanPolecatTimes(town)
	if secs, _, _ := read("gt-run", start.Add(10*time.Minute)); secs != 600 {
		t.Fatalf("time so far = %v secs, want 600", secs)
	}

	// The seat ends the attempt: the log grows, so the next read is a new one.
	if err := store.End("gt-run", "gastown/opal", spans.ReasonDone, start.Add(12*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if secs, attempts, lower := read("gt-run", start.Add(20*time.Minute)); secs != 720 || lower || len(attempts) != 1 || attempts[0].Secs != 720 {
		t.Errorf("closed reading = %v secs %+v lower %v, want the 720s attempt and no lower bound", secs, attempts, lower)
	}
}

// A poll answers from the last read while the bead's log has not moved: the
// Landings table asks for every rejected row's time on each publish, and a
// rejected bead's log never changes again, so going back to the disk each time
// would spend it on an answer that cannot have changed. The log here keeps its
// size and time and names a different seat, which only a fresh read would show
// (gt-kmp7c).
func TestSpanPolecatTimesAnswersAnUnchangedLogFromTheLastRead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	start := time.Date(2026, 10, 26, 13, 50, 0, 0, time.UTC)
	store := spans.New(spans.DefaultDir(town), spanTestClock{at: start})
	if err := store.Start("gt-a", "gastown/opal"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(spans.DefaultDir(town), "gt-a.jsonl")
	pinned := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(path, pinned, pinned); err != nil {
		t.Fatal(err)
	}

	read := spanPolecatTimes(town)
	if _, attempts, _ := read("gt-a", start.Add(5*time.Minute)); len(attempts) != 1 || attempts[0].Seat != "gastown/opal" {
		t.Fatalf("first read seats = %+v, want gastown/opal", attempts)
	}

	log, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(log), "gastown/opal", "gastown/onyx", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, pinned, pinned); err != nil {
		t.Fatal(err)
	}
	if _, attempts, _ := read("gt-a", start.Add(5*time.Minute)); len(attempts) != 1 || attempts[0].Seat != "gastown/opal" {
		t.Errorf("second read seats = %+v, want the kept gastown/opal: a log whose size and time are unchanged is answered from the last read", attempts)
	}
}

// A log the store cannot read leaves the bead's time unknown rather than zero:
// the reader marks the total a lower bound, as the landing record does for the
// same log, so the row shows a floor instead of a dash that claims no seat ever
// worked the bead (gt-kmp7c).
func TestSpanPolecatTimesReportsAnUnreadableLog(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// A directory where the bead's log belongs: present, so the stamp reads, but
	// not the regular file the store reads and errors on.
	if err := os.MkdirAll(filepath.Join(spans.DefaultDir(town), "gt-bad.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	read := spanPolecatTimes(town)
	if secs, attempts, lower := read("gt-bad", time.Now()); secs != 0 || attempts != nil || !lower {
		t.Errorf("unreadable log read = %v secs %+v lower %v, want no time and a lower bound", secs, attempts, lower)
	}
}

// A row with no record of its own — one the worker is still landing, and one it
// rejected — takes crew from the submission lookup: its branch is not in the
// landings file yet, so without the lookup the Polecat cell would draw a dash
// for a crew build rather than saying crew (gt-kmp7c).
func TestBuildRecentLandingsMarksARejectedOrRunningCrewRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC)
	live := []dashboard.LandingRow{
		{At: now.Add(-time.Minute), Bead: "gt-running", Rig: "gastown", Outcome: "running"},
		{At: now.Add(-2 * time.Minute), Bead: "gt-running-pc", Rig: "gastown", Outcome: "running"},
	}
	rejs := []omRejection{{At: now.Add(-3 * time.Minute), Bead: "gt-rejected", Kind: "review"}}
	crew := func(rig, bead string) bool {
		return rig == "gastown" && (bead == "gt-running" || bead == "gt-rejected")
	}
	// The submission log names who built the newest branch: the crew agent on a
	// crew branch, the polecat on a polecat's.
	who := func(rig, bead string) string {
		if bead == "gt-running-pc" {
			return "opal"
		}
		return "overseer"
	}

	rows := buildRecentLandings(now, nil, nil, rejs, live, nil, nil, landingNames{who: who}, crew, nil, nil, nil, nil, 30)
	byBead := map[string]dashboard.LandingRow{}
	for _, r := range rows {
		byBead[r.Bead] = r
	}
	for bead, want := range map[string]bool{"gt-running": true, "gt-rejected": true, "gt-running-pc": false} {
		if got := byBead[bead].Crew; got != want {
			t.Errorf("%s Crew = %v, want %v", bead, got, want)
		}
	}
	// A crew row without a branch of its own takes the branch's agent from the
	// submission log, so the By cell names the crew member and not the bead's
	// assignee; a polecat row takes none (gt-830fd).
	for bead, want := range map[string]string{"gt-running": "overseer", "gt-rejected": "overseer", "gt-running-pc": ""} {
		if got := byBead[bead].CrewAgent; got != want {
			t.Errorf("%s CrewAgent = %q, want %q", bead, got, want)
		}
	}
}

// A running landing whose bead is held by a crew member names the submitter,
// not the route: the By cell read the rig's name for gt-3hcp9 while it was
// landing (the bug this pins).
func TestLivePolecatNameNamesTheSubmitterWhenNoPolecatHoldsTheBead(t *testing.T) {
	t.Parallel()
	holder := func(rig, bead string) string { return "" }
	submitter := func(rig, bead string) string { return "overseer" }
	got := livePolecatName(holder, submitter)("gastown", "gt-3hcp9")
	if got != "overseer" {
		t.Errorf("By = %q, want the submitter overseer", got)
	}
}

func TestLivePolecatNamePrefersThePolecatHoldingTheBead(t *testing.T) {
	t.Parallel()
	holder := func(rig, bead string) string { return "bullet" }
	submitter := func(rig, bead string) string { return "overseer" }
	if got := livePolecatName(holder, submitter)("gastown", "gt-dv04y"); got != "bullet" {
		t.Errorf("By = %q, want the polecat bullet", got)
	}
}

func TestLivePolecatNameIsEmptyWhenNoOneNamesTheBead(t *testing.T) {
	t.Parallel()
	none := func(rig, bead string) string { return "" }
	if got := livePolecatName(none, none)("gastown", "gt-x"); got != "" {
		t.Errorf("By = %q, want empty", got)
	}
}

// TestDashboardLandingsNoRowAfterNow builds the Landings table from a log
// holding the container's UTC region: read as local time those rejections are
// six hours in the future, so the table would sort them above the true newest
// event. The parser follows the container cutover, and the guard catches what
// a tail read could not see.
func TestDashboardLandingsNoRowAfterNow(t *testing.T) {
	t.Parallel()
	cst := time.FixedZone("CST", -6*3600)
	now := time.Date(2026, 11, 5, 22, 46, 0, 0, time.UTC) // 16:46 CST
	logPath := omTestLogFile(t,
		// The container cutover: these lines are UTC, and the owner line makes
		// the start sequence and every line after it UTC.
		"2026/11/04 18:08:19 Loaded patrol config from /gt/settings/config.json",
		"2026/11/04 18:09:20 Loaded patrol config from /gt/settings/config.json",
		"2026/11/04 18:10:02 Daemon starting (PID 1)",
		"2026/11/04 18:10:02 Daemon owner: container \"gt-daemon-1\"",
		// Older than the 24 hour window at its true instant, but inside it if
		// read as local time: the guard cannot fix this one.
		"2026/11/04 22:34:05 landing_worker: [land] gt-old: rejected (review): om requested changes (score 0.50, 3 finding(s))",
		"2026/11/05 22:34:05 landing_worker: [land] gt-new: rejected (review): om requested changes (score 0.40, 2 finding(s))",
	)
	r := &omReader{logPath: logPath, loc: cst, now: func() time.Time { return now }}
	if err := r.scanLog(); err != nil {
		t.Fatalf("scanLog: %v", err)
	}
	recs := []omRecord{{Record: landings.Record{
		Bead: "gt-l", Rig: "gastown", Branch: "polecat/coma/gt-l+abc", LandedCommit: "0123456789abcdef",
		OMVerdict: "approve", LandedAt: time.Date(2026, 11, 5, 22, 40, 0, 0, time.UTC),
	}}}
	rows := buildRecentLandings(now, recs, nil, r.rejects, nil, nil, nil, landingNames{}, nil, nil, nil, nil, nil, 30)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want the landed record and the rejection inside the day", rows)
	}
	if rows[0].Bead != "gt-l" || rows[0].Outcome != "landed" {
		t.Errorf("rows[0] = %+v, want the newest event (the landing at 22:40)", rows[0])
	}
	if rows[1].Bead != "gt-new" || rows[1].Outcome != "rejected" {
		t.Errorf("rows[1] = %+v, want gt-new rejected at 22:34:05", rows[1])
	}
	for _, row := range rows {
		if row.At.After(now) {
			t.Errorf("%s at %v is after now %v", row.Bead, row.At.UTC(), now)
		}
	}
}

// A load history on a read-only town is a state, not a failure: the first create
// the filesystem refuses latches the writer and logs one line, the writer stops
// trying until the dashboard restarts, and the in-memory history keeps serving
// the page. The load series is the dashboard writer this package holds; the size
// reports and the spend watch file are covered in internal/dashboard. The report
// files are written by internal/daemon, not this package, so it has no case for them.
func TestWriterReadOnly(t *testing.T) {
	t.Parallel()

	t.Run("load_series", loadSeriesReadOnly)
}

// A writer built with no logf still latches on a read-only refusal: the load
// series stops trying and does not panic on the line it would have written.
func TestLatchReadOnlyNilLogger(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.Local)
	l := newDashLoads(t.TempDir(), func() time.Time { return now })
	l.logf = nil
	var opens int
	l.openFile = func(name string, _ int, _ fs.FileMode) (*os.File, error) {
		opens++
		return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EROFS}
	}

	for i := range 3 {
		l.append(now.Add(time.Duration(i)*time.Second), float64(i))
	}
	if opens != 1 {
		t.Errorf("a nil logf let the read-only history be opened %d times, want one attempt", opens)
	}
	if pts := l.points(); len(pts) != 3 {
		t.Errorf("the in-memory history holds %d points, want the 3 appended", len(pts))
	}
}

// loadSeriesReadOnly is the load series' read-only case: the append and the
// rewrite each latch on the first refusal.
func loadSeriesReadOnly(t *testing.T) {
	t.Parallel()

	erofs := func(name string) error { return &fs.PathError{Op: "open", Path: name, Err: syscall.EROFS} }
	now := time.Date(2026, 10, 3, 18, 0, 0, 0, time.Local)

	t.Run("append", func(t *testing.T) {
		t.Parallel()
		l := newDashLoads(t.TempDir(), func() time.Time { return now })
		var opens int
		var logs []string
		l.openFile = func(name string, _ int, _ fs.FileMode) (*os.File, error) {
			opens++
			return nil, erofs(name)
		}
		l.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

		for i := range 3 {
			l.append(now.Add(time.Duration(i)*time.Second), float64(i))
		}
		if opens != 1 {
			t.Errorf("the read-only history was opened %d times, want one attempt", opens)
		}
		if len(logs) != 1 {
			t.Errorf("the read-only history logged %d lines, want one: %q", len(logs), logs)
		}
		if pts := l.points(); len(pts) != 3 {
			t.Errorf("the in-memory history holds %d points, want the 3 appended", len(pts))
		}
	})

	t.Run("rewrite", func(t *testing.T) {
		t.Parallel()
		l := newDashLoads(t.TempDir(), func() time.Time { return now })
		var creates int
		var logs []string
		l.createTemp = func(dir, pattern string) (*os.File, error) {
			creates++
			return nil, erofs(filepath.Join(dir, pattern))
		}
		l.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

		l.append(now, 1)
		l.rewrite(l.points())
		l.append(now.Add(time.Second), 2)
		if creates != 1 {
			t.Errorf("the read-only rewrite created %d files, want one attempt", creates)
		}
		if len(logs) != 1 {
			t.Errorf("the read-only rewrite logged %d lines, want one: %q", len(logs), logs)
		}
	})
}

// rejectedFieldsFor builds the batched reader buildRecentLandings takes, from
// one answer per bead, and records the keys it was asked for.
func rejectedFieldsFor(t *testing.T, answers map[string]rejectedBeadFields, err error, asked *[][]rejectedBeadKey) func([]rejectedBeadKey) (map[rejectedBeadKey]rejectedBeadFields, error) {
	t.Helper()
	return func(keys []rejectedBeadKey) (map[rejectedBeadKey]rejectedBeadFields, error) {
		if asked != nil {
			*asked = append(*asked, keys)
		}
		if err != nil {
			return nil, err
		}
		out := make(map[rejectedBeadKey]rejectedBeadFields, len(keys))
		for _, k := range keys {
			if f, ok := answers[k.Bead]; ok {
				out[k] = f
			}
		}
		return out, nil
	}
}

// TestDashboardRejectedRowShowsTheBeadsModelPriorityAndPoints: a rejection with
// no landed record draws the model, the P-pill and the points estimate its bead
// carries, which today it does not (gt-4ppnp3).
func TestDashboardRejectedRowShowsTheBeadsModelPriorityAndPoints(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 18, 18, 0, 0, 0, time.UTC)
	rejs := []omRejection{{At: now.Add(-10 * time.Minute), Bead: "gt-4ppnp3", Kind: "review", Detail: "om requested changes"}}
	fields := rejectedFieldsFor(t, map[string]rejectedBeadFields{
		"gt-4ppnp3": {Priority: ptrInt(1), SPEstimate: ptrInt(8), Agent: "sbx-flash"},
	}, nil, nil)

	rows := buildRecentLandings(now, nil, nil, rejs, nil, nil, nil, landingNames{}, nil, nil, nil, nil, fields, 30)
	if len(rows) != 1 {
		t.Fatalf("%d rows, want the one rejection: %+v", len(rows), rows)
	}
	r := rows[0]
	if r.Outcome != "rejected" {
		t.Fatalf("outcome = %q, want rejected", r.Outcome)
	}
	if r.Priority == nil || *r.Priority != 1 {
		t.Errorf("Priority = %v, want 1", r.Priority)
	}
	if r.SPEstimate == nil || *r.SPEstimate != 8 {
		t.Errorf("SPEstimate = %v, want 8", r.SPEstimate)
	}
	if r.Agent != "sbx-flash" {
		t.Errorf("Agent = %q, want sbx-flash", r.Agent)
	}
}

// TestDashboardRejectedRowFieldsStayEmptyWhenTheReadFails: a read that errors,
// or that finds no bead, leaves the row as it was and never blocks it
// (gt-4ppnp3).
func TestDashboardRejectedRowFieldsStayEmptyWhenTheReadFails(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 18, 18, 0, 0, 0, time.UTC)
	rejs := []omRejection{{At: now.Add(-10 * time.Minute), Bead: "gt-4ppnp3", Kind: "review", Detail: "om requested changes"}}
	cases := []struct {
		name    string
		answers map[string]rejectedBeadFields
		err     error
	}{
		{name: "the read errors", err: fmt.Errorf("bd show: store unavailable")},
		{name: "the bead is not found", answers: map[string]rejectedBeadFields{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows := buildRecentLandings(now, nil, nil, rejs, nil, nil, nil, landingNames{}, nil, nil, nil, nil,
				rejectedFieldsFor(t, tc.answers, tc.err, nil), 30)
			if len(rows) != 1 {
				t.Fatalf("%d rows, want the rejection still built: %+v", len(rows), rows)
			}
			r := rows[0]
			if r.Outcome != "rejected" || r.Kind != "review" || r.Detail == "" {
				t.Errorf("row = %+v, want the rejection built with its kind and detail", r)
			}
			if r.Priority != nil || r.SPEstimate != nil || r.Agent != "" {
				t.Errorf("fields = P%v sp %v agent %q, want all empty", r.Priority, r.SPEstimate, r.Agent)
			}
		})
	}
}

// TestDashboardRejectedRowTakesTheLandedRecordsFields: a rejection whose bead
// landed earlier takes the record's fields and asks the bead reader for
// nothing (gt-4ppnp3).
func TestDashboardRejectedRowTakesTheLandedRecordsFields(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 18, 18, 0, 0, 0, time.UTC)
	recs := []omRecord{{Record: landings.Record{
		Bead: "gt-4ppnp3", Rig: "gastown", Branch: "polecat/x/gt-4ppnp3+y", OMVerdict: "approve",
		LandedAt: now.Add(-2 * time.Hour), Agent: "sbx-haiku", Priority: ptrInt(2), SPEstimate: ptrInt(5),
	}}}
	rejs := []omRejection{{At: now.Add(-time.Hour), Bead: "gt-4ppnp3", Kind: "gate", Detail: "gate failed"}}
	var asked [][]rejectedBeadKey

	rows := buildRecentLandings(now, recs, nil, rejs, nil, nil, nil, landingNames{}, nil, nil, nil, nil,
		rejectedFieldsFor(t, nil, nil, &asked), 30)
	var rejected *dashboard.LandingRow
	for i := range rows {
		if rows[i].Outcome == "rejected" {
			rejected = &rows[i]
		}
	}
	if rejected == nil {
		t.Fatalf("no rejected row in %+v", rows)
	}
	if rejected.Agent != "sbx-haiku" || rejected.Priority == nil || *rejected.Priority != 2 || rejected.SPEstimate == nil || *rejected.SPEstimate != 5 {
		t.Errorf("rejected row = agent %q P%v sp %v, want the landed record's sbx-haiku, P2, sp5", rejected.Agent, rejected.Priority, rejected.SPEstimate)
	}
	if len(asked) != 0 {
		t.Errorf("the bead reader was asked %v, want nothing for a bead whose record carries the fields", asked)
	}
}

// TestDashboardRejectedRowFieldsReadOnlyTheKeptRows: the batch read covers the
// rows the table keeps after its bound, not the day's rejections (gt-4ppnp3).
func TestDashboardRejectedRowFieldsReadOnlyTheKeptRows(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 18, 18, 0, 0, 0, time.UTC)
	rejs := []omRejection{
		{At: now.Add(-2 * time.Hour), Bead: "gt-old", Kind: "review", Detail: "old"},
		{At: now.Add(-10 * time.Minute), Bead: "gt-new", Kind: "review", Detail: "new"},
	}
	var asked [][]rejectedBeadKey

	rows := buildRecentLandings(now, nil, nil, rejs, nil, nil, nil, landingNames{}, nil, nil, nil, nil,
		rejectedFieldsFor(t, nil, nil, &asked), 1)
	if len(rows) != 1 || rows[0].Bead != "gt-new" {
		t.Fatalf("rows = %+v, want the newest rejection only", rows)
	}
	if len(asked) != 1 {
		t.Fatalf("asked %d times (%v), want one batched read", len(asked), asked)
	}
	if len(asked[0]) != 1 || asked[0][0].Bead != "gt-new" {
		t.Errorf("asked for %v, want only the kept bead gt-new", asked[0])
	}
}

// TestDashboardRejectCountRejectedRows: a rejected row carries how often its
// bead was refused by the row's own time, counted over every record the reader
// handed in, so a bead first refused before the day the table draws still
// reads 2 on its second refusal (gt-qyc95m).
func TestDashboardRejectCountRejectedRows(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 18, 18, 0, 0, 0, time.UTC)
	rejs := []omRejection{
		{At: now.Add(-30 * time.Hour), Bead: "gt-old", Kind: "review"}, // before the day drawn, still counted
		{At: now.Add(-2 * time.Hour), Bead: "gt-old", Kind: "gate"},
		{At: now.Add(-5 * time.Hour), Bead: "gt-twice", Kind: "review"},
		{At: now.Add(-3 * time.Hour), Bead: "gt-twice", Kind: "review"},
	}
	rows := buildRecentLandings(now, nil, nil, rejs, nil, nil, nil, landingNames{}, nil, nil, nil, nil, nil, recentLandingRows)

	type rowKey struct {
		bead  string
		count int
	}
	var got []rowKey
	for _, r := range rows {
		got = append(got, rowKey{r.Bead, r.RejectCount})
	}
	want := []rowKey{{"gt-old", 2}, {"gt-twice", 2}, {"gt-twice", 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rows (bead, reject count) = %v, want %v: the 30-hour-old refusal counts but is not drawn", got, want)
	}
}

// TestDashboardRejectCountLandedRow: a landed row carries the refusals before
// its landing, 0 on a first try, and a refusal after the landing is not rework
// the landing took (gt-qyc95m).
func TestDashboardRejectCountLandedRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 18, 18, 0, 0, 0, time.UTC)
	recs := []omRecord{
		{Record: landings.Record{Bead: "gt-reworked", Rig: "gastown", OMVerdict: "approve", LandedAt: now.Add(-time.Hour)}},
		{Record: landings.Record{Bead: "gt-firsttry", Rig: "gastown", OMVerdict: "approve", LandedAt: now.Add(-2 * time.Hour)}},
	}
	rejs := []omRejection{
		{At: now.Add(-30 * time.Hour), Bead: "gt-reworked", Kind: "review"},
		{At: now.Add(-5 * time.Hour), Bead: "gt-reworked", Kind: "review"},
		{At: now.Add(-30 * time.Minute), Bead: "gt-reworked", Kind: "review"}, // refused again after it landed
	}
	rows := buildRecentLandings(now, recs, nil, rejs, nil, nil, nil, landingNames{}, nil, nil, nil, nil, nil, recentLandingRows)

	landed := map[string]int{}
	for _, r := range rows {
		if r.Outcome == "landed" {
			landed[r.Bead] = r.RejectCount
		}
	}
	want := map[string]int{"gt-reworked": 2, "gt-firsttry": 0}
	if !reflect.DeepEqual(landed, want) {
		t.Errorf("landed rows' reject counts = %v, want %v", landed, want)
	}
}

// TestDashboardRejectCountUnreadableRecords: a rejection read that returns no
// records, and a bead read that fails, both leave the row built — never an
// error — with the count the records it did get carry (gt-qyc95m).
func TestDashboardRejectCountUnreadableRecords(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 18, 18, 0, 0, 0, time.UTC)
	recs := []omRecord{{Record: landings.Record{Bead: "gt-landed", Rig: "gastown", OMVerdict: "approve", LandedAt: now.Add(-time.Hour)}}}
	rejs := []omRejection{
		{At: now.Add(-30 * time.Hour), Bead: "gt-retry", Kind: "review"},
		{At: now.Add(-10 * time.Minute), Bead: "gt-retry", Kind: "review"},
	}
	cases := []struct {
		name  string
		recs  []omRecord
		rejs  []omRejection
		bead  string
		count int
	}{
		{name: "the rejection read returns nothing", recs: recs, bead: "gt-landed", count: 0},
		{name: "the bead read fails", rejs: rejs, bead: "gt-retry", count: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows := buildRecentLandings(now, tc.recs, nil, tc.rejs, nil, nil, nil, landingNames{}, nil, nil, nil, nil,
				rejectedFieldsFor(t, nil, fmt.Errorf("bd show: store unavailable"), nil), recentLandingRows)
			var found *dashboard.LandingRow
			for i := range rows {
				if rows[i].Bead == tc.bead {
					found = &rows[i]
				}
			}
			if found == nil {
				t.Fatalf("rows = %+v, want the %s row still built", rows, tc.bead)
			}
			if found.RejectCount != tc.count {
				t.Errorf("RejectCount = %d, want %d", found.RejectCount, tc.count)
			}
		})
	}
}

// TestDashboardRejectCountRunningRowCountsAllRecords: a running row says how
// often its bead was refused over every record the reader handed in, so a bead
// refused 25 hours ago and merging again still reads 2 on the row the operator
// watches; the day the table draws does not bound that count (gt-6eb4qk).
func TestDashboardRejectCountRunningRowCountsAllRecords(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 18, 18, 0, 0, 0, time.UTC)
	live := []dashboard.LandingRow{
		{At: now.Add(-time.Minute), Bead: "gt-retry", Rig: "gastown", Outcome: "running"},
		{At: now.Add(-2 * time.Minute), Bead: "gt-firsttry", Rig: "gastown", Outcome: "running"},
	}
	rejs := []omRejection{
		{At: now.Add(-25 * time.Hour), Bead: "gt-retry", Kind: "review"}, // before the day drawn, still a refusal
		{At: now.Add(-5 * time.Minute), Bead: "gt-retry", Kind: "gate"},
	}

	rows := buildRecentLandings(now, nil, nil, rejs, live, nil, nil, landingNames{}, nil, nil, nil, nil, nil, recentLandingRows)

	got := map[string]int{}
	for _, r := range rows {
		if r.Outcome == "running" {
			got[r.Bead] = r.RejectCount
		}
	}
	want := map[string]int{"gt-retry": 2, "gt-firsttry": 0}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("running rows' reject counts = %v, want %v", got, want)
	}
}

// TestDashboardRejectCountRunningRowNoRecords: a rejection log that read
// nothing leaves the running row built, with a count of 0 — the row is never
// dropped for want of records (gt-6eb4qk).
func TestDashboardRejectCountRunningRowNoRecords(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 18, 18, 0, 0, 0, time.UTC)
	live := []dashboard.LandingRow{{At: now.Add(-time.Minute), Bead: "gt-run", Rig: "gastown", Outcome: "running"}}

	rows := buildRecentLandings(now, nil, nil, nil, live, nil, nil, landingNames{}, nil, nil, nil, nil, nil, recentLandingRows)

	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want the running row still built with no rejection records", rows)
	}
	if rows[0].Outcome != "running" || rows[0].RejectCount != 0 {
		t.Errorf("row = %+v, want a running row with RejectCount 0", rows[0])
	}
}
