package metrics

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// analyseNow is the clock of a test that runs the daily analysis: a day after
// the snapshots and landings the fake town holds, so the first run is due.
var analyseNow = time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC)

// analyseRows is enough landings that the training split (70%) holds the 30
// positives the mango stage needs: 30 of 44.
const analyseRows = 44

func TestDue(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		stamp time.Time
		every time.Duration
		want  bool
	}{
		{"no stamp is due", time.Time{}, DailyEvery, true},
		{"a stamp a minute old is not due", analyseNow.Add(-time.Minute), DailyEvery, false},
		{"a stamp exactly every old is due", analyseNow.Add(-DailyEvery), DailyEvery, true},
		{"a stamp older than every is due", analyseNow.Add(-25 * time.Hour), DailyEvery, true},
		{"a future stamp is due, so a clock set back cannot wedge the run", analyseNow.Add(48 * time.Hour), DailyEvery, true},
		{"a non-positive every is always due", analyseNow, 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := Due(tc.stamp, analyseNow, tc.every); got != tc.want {
				t.Fatalf("Due(%s, %s, %s) = %v, want %v", tc.stamp, analyseNow, tc.every, got, tc.want)
			}
		})
	}
}

// A zero DueAfter follows the interval the caller set: one hourly tick before
// Every, or Every itself when it is an hour or less, so Every alone keeps the
// tick. Both zero is the daily run's own DailyDueAfter, and an explicit
// DueAfter is kept as set.
func TestAnalysisOptionsDueAfterFollowsEvery(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		every    time.Duration
		dueAfter time.Duration
		want     time.Duration
	}{
		{"every two hours defaults to one hour", 2 * time.Hour, 0, time.Hour},
		{"every thirty minutes defaults to thirty minutes", 30 * time.Minute, 0, 30 * time.Minute},
		{"every one hour defaults to one hour", time.Hour, 0, time.Hour},
		{"both zero is the daily run's due threshold", 0, 0, DailyDueAfter},
		{"an explicit due-after is kept", 2 * time.Hour, 45 * time.Minute, 45 * time.Minute},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := AnalysisOptions{Every: tc.every, DueAfter: tc.dueAfter}.withDefaults().DueAfter
			if got != tc.want {
				t.Fatalf("withDefaults with Every %s and DueAfter %s has DueAfter %s, want %s", tc.every, tc.dueAfter, got, tc.want)
			}
		})
	}
}

// DuePeriod names the interval of Every containing now: two hours in one
// interval share a name, and the hour past its end is a new period.
func TestDuePeriod(t *testing.T) {
	t.Parallel()
	stamp := time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		stamp time.Time
		now   time.Time
		every time.Duration
		want  string
	}{
		{"an hour later is the same period", stamp, stamp.Add(time.Hour), DailyEvery, "2026-11-10T03:00:00Z"},
		{"two hours later is the same period", stamp, stamp.Add(2 * time.Hour), DailyEvery, "2026-11-10T03:00:00Z"},
		{"the first hour past the stamp is the next period", stamp, stamp.Add(25 * time.Hour), DailyEvery, "2026-11-11T03:00:00Z"},
		{"an hour before the stamp is in the period that ends at it", stamp, stamp.Add(-time.Hour), DailyEvery, "2026-11-09T03:00:00Z"},
		{"a zero stamp names the UTC day", time.Time{}, analyseNow, DailyEvery, "2026-10-25T00:00:00Z"},
		{"an every with no interval leaves each hour its own", stamp, stamp.Add(time.Hour), 0, "2026-11-10T04:00:00Z"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := DuePeriod(tc.stamp, tc.now, tc.every); got != tc.want {
				t.Fatalf("DuePeriod(%s, %s, %s) = %q, want %q", tc.stamp, tc.now, tc.every, got, tc.want)
			}
		})
	}
}

// The daily run is due one hourly tick before DailyEvery, so the hourly plugin
// keeps the run's hour fixed instead of slipping a tick a day. A stamp 22h59m
// old is not due, one 23h old is, and a future stamp is due so a clock set
// back cannot wedge the run.
func TestRunAnalysisDailyHourBounds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		age  time.Duration
		want bool
	}{
		{"a stamp 22h59m old is not due", 22*time.Hour + 59*time.Minute, false},
		{"a stamp 23h old is due", 23 * time.Hour, true},
		{"a future stamp is due", -time.Hour, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, dayDir := analysisTown(t)
			stamp := analyseNow.Add(-tc.age)
			writeTownFile(t, filepath.Join(town, ".runtime", "metrics", analysisDirName, stampName), stamp.Format(time.RFC3339)+"\n")
			env, _ := analysisEnv(t, town, dayDir, nil)
			if res, err := RunAnalysis(context.Background(), env, analysisOptions(town)); err != nil {
				t.Fatalf("RunAnalysis: %v", err)
			} else if res.Ran != tc.want {
				t.Fatalf("RunAnalysis with the stamp %s = ran %v, want %v", stamp, res.Ran, tc.want)
			}
		})
	}
}

// The plugin ticks hourly and a due run finishes five minutes later, so the
// stamp the next tick reads is the finish, not the start. Due one tick before
// 24h (gt-ct6f3o) the next run is the tick 24 hours after the last, keeping the
// hour of day; due at 24h it is the tick 25 hours after, slipping an hour a day
// (gt-dvp8w4).
func TestRunAnalysisDailyHourStaysFixed(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	opts := analysisOptions(town)
	stampPath := filepath.Join(town, ".runtime", "metrics", analysisDirName, stampName)
	const runLength = 5 * time.Minute
	tick := time.Date(2026, 10, 1, 19, 0, 0, 0, time.UTC)
	clock := tick
	env, _ := analysisEnv(t, town, dayDir, nil)
	env.Now = func() time.Time { return clock }
	var finished time.Time
	var starts []time.Time
	for i := 0; i < 10*24; i++ {
		// The plugin's stamp is when the last due run finished, which is what
		// the hour's due check reads.
		if !finished.IsZero() {
			writeTownFile(t, stampPath, finished.Format(time.RFC3339)+"\n")
		}
		clock = tick
		res, err := RunAnalysis(context.Background(), env, opts)
		if err != nil {
			t.Fatalf("tick %s: RunAnalysis: %v", tick, err)
		}
		if res.Ran {
			starts = append(starts, clock)
			finished = clock.Add(runLength)
		}
		tick = tick.Add(time.Hour)
	}
	if len(starts) != 10 {
		t.Fatalf("ten days made %d runs, want one a day: %v", len(starts), starts)
	}
	want := starts[0].Hour()
	for _, at := range starts[1:] {
		if at.Hour() != want {
			t.Errorf("the run at %s started in hour %d, want every run in hour %d: %v", at, at.Hour(), want, starts)
		}
	}
}

// BeforeRun is the dataset refresh's seam: on a due run it is called once with
// the run's due period, before the run's first step, and a second run finds the
// analysis's stamp current, so it is not due and the refresh does not run again.
func TestAnalyseBeforeRunRunsOnceBeforeTheFirstStep(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	opts := analysisOptions(town)
	var order []string
	var periods []string
	var extracts []extractCall
	extract := analysisExtract(dayDir, &extracts)
	opts.Extract = func(ctx context.Context, dir, docs string) (string, error) {
		order = append(order, "extract")
		return extract(ctx, dir, docs)
	}
	opts.BeforeRun = func(_ context.Context, period string) {
		order = append(order, "refresh")
		periods = append(periods, period)
	}
	env, _ := analysisEnv(t, town, dayDir, nil)

	if res, err := RunAnalysis(context.Background(), env, opts); err != nil || !res.Ran {
		t.Fatalf("first RunAnalysis = %+v, %v, want a due run", res, err)
	}
	if want := []string{"refresh", "extract"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("first run ran %v, want %v", order, want)
	}
	// The stamp was zero, so the period is the UTC day the run happened in.
	if want := []string{"2026-10-25T00:00:00Z"}; !reflect.DeepEqual(periods, want) {
		t.Errorf("BeforeRun periods = %q, want %q", periods, want)
	}
	if res, err := RunAnalysis(context.Background(), env, opts); err != nil || res.Ran {
		t.Fatalf("second RunAnalysis = %+v, %v, want a run that is not due", res, err)
	}
	if want := []string{"refresh", "extract"}; !reflect.DeepEqual(order, want) {
		t.Errorf("after the not-due run the steps ran %v, want the refresh once: %v", order, want)
	}
}

// A run that is not due does not call BeforeRun.
func TestAnalyseBeforeRunSkipsANotDueRun(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	writeTownFile(t, filepath.Join(town, ".runtime", "metrics", analysisDirName, stampName), analyseNow.Add(-time.Minute).Format(time.RFC3339)+"\n")
	opts := analysisOptions(town)
	refreshed := false
	opts.BeforeRun = func(context.Context, string) { refreshed = true }
	env, _ := analysisEnv(t, town, dayDir, nil)

	if res, err := RunAnalysis(context.Background(), env, opts); err != nil || res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v, want a run that is not due", res, err)
	}
	if refreshed {
		t.Error("BeforeRun ran on a run that is not due")
	}
}

// A stamp that cannot be read fails the run before BeforeRun: the day's due state
// is unknown, so the refresh must not run on a guess.
func TestAnalyseBeforeRunSkipsAnUnreadableStamp(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	opts := analysisOptions(town)
	refreshed := false
	opts.BeforeRun = func(context.Context, string) { refreshed = true }
	env, _ := analysisEnv(t, town, dayDir, nil)
	env.ReadFile = func(string) ([]byte, error) { return nil, errors.New("permission denied") }

	if _, err := RunAnalysis(context.Background(), env, opts); err == nil {
		t.Fatal("RunAnalysis with an unreadable stamp returned no error")
	}
	if refreshed {
		t.Error("BeforeRun ran although the stamp could not be read")
	}
}

func TestNeedRebuild(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		built, head string
		want        bool
	}{
		{"no recorded build", "", "abc", true},
		{"the same head", "abc", "abc", false},
		{"a moved head", "abc", "def", true},
		{"a head git did not answer with", "abc", "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := NeedRebuild(tc.built, tc.head); got != tc.want {
				t.Fatalf("NeedRebuild(%q, %q) = %v, want %v", tc.built, tc.head, got, tc.want)
			}
		})
	}
}

// recordedCall is one command the analysis ran, with the environment it was
// given.
type recordedCall struct {
	argv []string
	env  []string
}

// analysisDay is the day directory analysisTown writes the extract's landings
// into, and the day the fake extract reports.
const analysisDay = "2026-10-01"

// analysisTown lays out a fake town: a day's extract output under a date the
// clock disagrees with, a snapshot log, and a peak row. It returns the town and
// the extract's output directory.
func analysisTown(t *testing.T) (town, dayDir string) {
	t.Helper()
	town = t.TempDir()
	// The directory is named for a day the fake clock is not: the analysis must
	// follow the day the extract reports rather than derive a date of its own.
	dayDir = filepath.Join(town, ".runtime", "metrics", analysisDay)
	if err := os.MkdirAll(dayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	header, rows := analysisLandings()
	var csv bytes.Buffer
	if err := WriteLandings(&csv, header, rows); err != nil {
		t.Fatal(err)
	}
	writeTownFile(t, filepath.Join(dayDir, landingsName), csv.String())
	writeTownFile(t, filepath.Join(dayDir, sidecarName), `{"explain_only": ["lines_total"]}`)
	writeTownFile(t, filepath.Join(town, ".runtime", "metrics", "snapshots.jsonl"),
		`{"v":1,"ts":"2026-10-24T10:00:00Z","placement":null,"errors":[],"queue":{"open":3}}
{"v":1,"ts":"2026-10-24T12:00:00Z","placement":null,"errors":[],"queue":{"open":4}}
`)
	writeTownFile(t, filepath.Join(town, ".runtime", "metrics", "resources", peaksFile),
		`{"bead":"gt-a000","ended_at":"2026-10-24T00:30:00Z","peak_mem_bytes":1000,"peak_cpu_pct":12.5,"mem_limit_bytes":2000}
`)
	return town, dayDir
}

// analysisWeeks is how many landings each of five consecutive weeks from
// 2026-09-14 holds: the first three are thick enough for the weekly series and
// the last two are thin.
var analysisWeeks = []int{12, 12, 12, 4, 4}

// analysisLandings is 44 landings whose first 30 train rejected_before_landing:
// enough positives for that target's mango stage, none for the other two. Each
// landing's week is its landed_at's Monday, so the panel's trend holds the
// three thick weeks and leaves the two thin ones out. The table is an extract
// from before the seat class and polecat time existed, so its header leaves
// those two columns out and the panel reports them missing (review F8).
func analysisLandings() (header []string, rows []Row) {
	base := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)
	for week, count := range analysisWeeks {
		monday := base.AddDate(0, 0, 7*week)
		for n := 0; n < count; n++ {
			i := len(rows)
			row := make(Row, len(landingColumns))
			for _, name := range landingColumns {
				row[name] = ""
			}
			row["bead"] = fmt.Sprintf("gt-a%03d", i)
			row["rig"] = "gastown"
			row["landed_at"] = monday.Add(time.Duration(n) * time.Hour).Format(time.RFC3339)
			row["week"] = monday.Format("2006-01-02")
			row["route"] = "om"
			row["om_verdict"] = "approve"
			row["gate_result"] = "pass"
			row["model"] = "opus"
			row["dominant_model"] = "opus"
			row["type"] = "task"
			row["priority"] = "2"
			row["lines_total"] = "100"
			row["attempts"] = "1"
			row["unreadable"] = "0"
			row["rejected_before_landing"] = "0"
			row["manual_rescue"] = "0"
			row["reached_overrun_stop"] = "0"
			if i < 30 {
				row["rejected_before_landing"] = "1"
			} else {
				row["manual_rescue"] = "1"
			}
			// The overrun guard stopped one late landing, so the target skipped
			// for too few positives still has a day to report.
			if i == analyseRows-4 {
				row["reached_overrun_stop"] = "1"
			}
			rows = append(rows, row)
		}
	}
	for _, name := range landingColumns {
		if name == "seat_class" || name == "polecat_secs" {
			continue
		}
		header = append(header, name)
	}
	return header, rows
}

// writeTownFile writes body at path, creating the directories above it.
func writeTownFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// analysisOptions is the analysis's paths for town, with the extract answered
// by the day directory analysisTown wrote and the gateway check opted out, so a
// test that leaves Extract unset states that decision too (gt-xzo9xr).
func analysisOptions(town string) AnalysisOptions {
	return AnalysisOptions{
		MangoGitDir: filepath.Join(town, "mango", ".repo.git"),
		MangoBin:    filepath.Join(town, ".runtime", "metrics", "bin", "mango"),
		Extract:     analysisExtract(filepath.Join(town, ".runtime", "metrics", analysisDay), new([]extractCall)),
		LookPath:    goOnPath,
		BdGateway:   BdGatewayNone,
	}
}

// goOnPath is the LookPath seam of a host with a Go toolchain: the analysis
// builds mango.
func goOnPath(name string) (string, error) {
	return "/usr/local/go/bin/" + name, nil
}

// noGoOnPath is the LookPath seam of a host with no Go toolchain, such as the
// daemon image: the analysis never builds mango.
func noGoOnPath(string) (string, error) {
	return "", exec.ErrNotFound
}

// extractCall is the town and docs directory the analysis gave its extract.
type extractCall struct{ town, docs string }

// analysisExtract is the extract seam for a test: it records the town and docs
// directory it was given and reports dayDir as the day it wrote.
func analysisExtract(dayDir string, calls *[]extractCall) func(context.Context, string, string) (string, error) {
	return func(_ context.Context, town, docs string) (string, error) {
		*calls = append(*calls, extractCall{town: town, docs: docs})
		return dayDir, nil
	}
}

// analysisEnv is an Env over town whose commands are all recorded and answered
// by answer, so a test reads the order and the environment the analysis gave.
func analysisEnv(t *testing.T, town, dayDir string, answer func(recordedCall) ([]byte, error)) (Env, *[]recordedCall) {
	t.Helper()
	calls := &[]recordedCall{}
	if answer == nil {
		answer = analysisAnswer(t, dayDir)
	}
	record := func(extra []string, argv []string) ([]byte, error) {
		call := recordedCall{argv: argv, env: extra}
		*calls = append(*calls, call)
		return answer(call)
	}
	return Env{
		Town:     town,
		Now:      func() time.Time { return analyseNow },
		ReadFile: os.ReadFile,
		ReadDir:  listDir,
		Run:      func(_ context.Context, argv []string) ([]byte, error) { return record(nil, argv) },
		RunEnv:   func(_ context.Context, argv, extra []string) ([]byte, error) { return record(extra, argv) },
	}, calls
}

// analysisAnswer is the fake host's answer: the mango head, a one-file archive,
// a successful build, and mango's own commands writing the canned result where
// explore asked.
func analysisAnswer(t *testing.T, dayDir string) func(recordedCall) ([]byte, error) {
	t.Helper()
	archive := tarOf(t, map[string]string{
		"go-api/go.mod":            "module github.com/owner/mango/go-api\n",
		"go-api/cmd/mango/main.go": "package main\n",
	})
	return func(c recordedCall) ([]byte, error) {
		switch c.argv[0] {
		case "git":
			if hasArg(c.argv, "archive") {
				return archive, nil
			}
			return []byte(analysisHead + "\n"), nil
		case "go":
			return nil, nil
		}
		if len(c.argv) > 1 && c.argv[1] == "explore" {
			dir := filepath.Dir(c.argv[2])
			return nil, os.WriteFile(filepath.Join(dir, "result.json"), []byte(mangoCannedResult), 0o644)
		}
		return nil, nil
	}
}

// analysisHead is the head the fake mango repository reports.
const analysisHead = "0123456789abcdef0123456789abcdef01234567"

// hasArg reports whether argv holds arg.
func hasArg(argv []string, arg string) bool {
	for _, a := range argv {
		if a == arg {
			return true
		}
	}
	return false
}

// tarOf builds the archive git archive writes holding files.
func tarOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAnalysePublishesThePanelOverTheRunners(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	opts := analysisOptions(town)
	// This test expects the mango archive and build, so it opts the box search in.
	opts.BoxSearch = true
	var extracts []extractCall
	opts.Extract = analysisExtract(dayDir, &extracts)
	env, calls := analysisEnv(t, town, dayDir, nil)

	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	if !res.Ran || res.Landings != analyseRows {
		t.Fatalf("result = %+v, want a run over %d landings", res, analyseRows)
	}
	if len(res.Panel.Targets) != len(mangoTargets) {
		t.Fatalf("panel has %d targets, want %d", len(res.Panel.Targets), len(mangoTargets))
	}
	if res.Panel.SnapshotHours != 2 {
		t.Errorf("SnapshotHours = %d, want 2 from the two snapshots", res.Panel.SnapshotHours)
	}
	if got := res.Panel.Targets[0]; got.Skipped || got.Verdict != VerdictNotYet {
		t.Errorf("rejected_before_landing = %+v, want a target that ran with no holdout positives", got)
	}
	if got := res.Panel.Targets[1]; !got.Skipped {
		t.Errorf("manual_rescue = %+v, want it skipped for too few training positives", got)
	}

	dir := filepath.Join(town, ".runtime", "metrics", analysisDirName)
	panelRaw, err := os.ReadFile(filepath.Join(dir, panelName))
	if err != nil {
		t.Fatalf("panel.json: %v", err)
	}
	var published Panel
	if err := json.Unmarshal(panelRaw, &published); err != nil {
		t.Fatalf("panel.json does not parse: %v", err)
	}
	if published.GeneratedAt != analyseNow.Format(time.RFC3339) || published.Items != analyseRows {
		t.Errorf("published panel = %+v, want generated_at %s over %d landings", published, analyseNow.Format(time.RFC3339), analyseRows)
	}
	// The fixture's three thick weeks, oldest first; the two four-landing weeks
	// are thin and the panel leaves them out.
	wantWeekly := []PanelWeek{
		{Week: "2026-09-14", Landings: 12, RejectedShare: 1},
		{Week: "2026-09-21", Landings: 12, RejectedShare: 1},
		{Week: "2026-09-28", Landings: 12, RejectedShare: 0.5},
	}
	if !reflect.DeepEqual(published.Weekly, wantWeekly) {
		t.Errorf("panel.json weekly = %+v, want the thick weeks in order: %+v", published.Weekly, wantWeekly)
	}
	if published.Events == nil || len(published.Events) != 0 {
		t.Errorf("panel.json events = %+v with no events file, want an empty list", published.Events)
	}
	// The day each target's last positive landed comes from its split, so it is
	// on the panel whether or not the target was run.
	if got := published.Targets[0].LastPositive; got != "2026-09-28" {
		t.Errorf("the run target's last positive = %q, want 2026-09-28", got)
	}
	if got := published.Targets[1].LastPositive; got != "2026-10-12" {
		t.Errorf("the skipped target's last positive = %q, want 2026-10-12", got)
	}
	// The footer's facts come from the joined header and the split: the columns
	// the fixture's table lacks, and the first and last day of each side
	// (review F8).
	if want := []string{"seat class", "polecat minutes"}; !reflect.DeepEqual(published.MissingColumns, want) {
		t.Errorf("panel.json missing columns = %v, want the columns the table lacks: %v", published.MissingColumns, want)
	}
	if published.Train == nil || *published.Train != (PanelSpan{From: "2026-09-14", To: "2026-09-28"}) {
		t.Errorf("panel.json train = %+v, want 2026-09-14..2026-09-28", published.Train)
	}
	if published.Holdout == nil || *published.Holdout != (PanelSpan{From: "2026-09-28", To: "2026-10-12"}) {
		t.Errorf("panel.json holdout = %+v, want 2026-09-28..2026-10-12", published.Holdout)
	}
	// Every fixture landing is before the sandbox move, so each side's era counts
	// name that one era, and the two sides together count every landing.
	counted := 0
	for side, eras := range map[string]map[string]int{"train": published.TrainEras, "holdout": published.HoldoutEras} {
		for era, n := range eras {
			if era != eraPreSandbox {
				t.Errorf("panel.json %s eras = %v, want only %s", side, eras, eraPreSandbox)
			}
			counted += n
		}
	}
	if counted != analyseRows {
		t.Errorf("panel.json era counts total %d, want every one of the %d landings", counted, analyseRows)
	}
	stamp, err := os.ReadFile(filepath.Join(dir, stampName))
	if err != nil {
		t.Fatalf("stamp: %v", err)
	}
	if got := strings.TrimSpace(string(stamp)); got != analyseNow.Format(time.RFC3339) {
		t.Errorf("stamp = %q, want %s", got, analyseNow.Format(time.RFC3339))
	}
	joined, err := os.ReadFile(filepath.Join(dir, joinedName))
	if err != nil {
		t.Fatalf("joined landings: %v", err)
	}
	for _, column := range []string{"snap_queue_open", "sandbox_peak_mem_bytes"} {
		if !bytes.Contains(joined, []byte(column)) {
			t.Errorf("joined landings have no %s column:\n%s", column, joined)
		}
	}
	sha, err := os.ReadFile(filepath.Join(filepath.Dir(opts.MangoBin), mangoShaName))
	if err != nil {
		t.Fatalf("mango.sha: %v", err)
	}
	if got := strings.TrimSpace(string(sha)); got != analysisHead {
		t.Errorf("mango.sha = %q, want the built head %s", got, analysisHead)
	}

	// Every command is one the sandbox's exec allowlist names: the run starts no
	// interpreter, so no argv[0] is python3 or a script.
	for _, call := range *calls {
		switch call.argv[0] {
		case "git", "go", opts.MangoBin:
		default:
			t.Errorf("recorded argv %v starts with %q, which is neither git, go nor the mango binary", call.argv, call.argv[0])
		}
	}
	docs := filepath.Join(dir, docsName)
	if want := []extractCall{{town: town, docs: docs}}; !reflect.DeepEqual(extracts, want) {
		t.Errorf("extract seam calls = %+v, want one call over the town and the panel docs %+v", extracts, want)
	}
	// A build is only recorded after it succeeded, so the archive comes first
	// and the next run finds the head current.
	if indexOf(*calls, "go") < indexOf(*calls, "archive") {
		t.Errorf("go build came before git archive: %v", *calls)
	}

	before := len(*calls)
	if again, err := RunAnalysis(context.Background(), env, opts); err != nil || again.Ran {
		t.Fatalf("second RunAnalysis = %+v, %v, want a run that is not due", again, err)
	}
	if len(*calls) != before {
		t.Errorf("the not-due run ran %d commands, want none", len(*calls)-before)
	}
}

// estimateBandMinutes is the sp_minutes each fixture landing carries, by its
// index modulo five: one value inside each estimate band, narrowest first.
var estimateBandMinutes = []string{"5", "7", "9", "11", "13"}

// TestAnalysisPublishesEstimateBands runs the analysis over a table whose
// landings carry sp_minutes and checks the panel.json it publishes holds the
// five estimate bands. Only the landings inside the bands' 28-day window count:
// indexes 24 to 43 of the fixture, four to a band, of which indexes 24 to 29
// are rejected before landing and index 40 reached the overrun stop.
func TestAnalysisPublishesEstimateBands(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	header, rows := analysisLandings()
	for i := range rows {
		rows[i]["sp_minutes"] = estimateBandMinutes[i%len(estimateBandMinutes)]
	}
	var csv bytes.Buffer
	if err := WriteLandings(&csv, header, rows); err != nil {
		t.Fatal(err)
	}
	writeTownFile(t, filepath.Join(dayDir, landingsName), csv.String())
	opts := analysisOptions(town)
	var extracts []extractCall
	opts.Extract = analysisExtract(dayDir, &extracts)
	env, _ := analysisEnv(t, town, dayDir, nil)

	if _, err := RunAnalysis(context.Background(), env, opts); err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	panelRaw, err := os.ReadFile(filepath.Join(town, ".runtime", "metrics", analysisDirName, panelName))
	if err != nil {
		t.Fatalf("panel.json: %v", err)
	}
	var published Panel
	if err := json.Unmarshal(panelRaw, &published); err != nil {
		t.Fatalf("panel.json does not parse: %v", err)
	}
	want := []PanelBand{
		{Band: "6 min or under", Landings: 4, RejectedShare: 0.25, OverrunShare: 0.25, Thin: true},
		{Band: "6 to 8", Landings: 4, RejectedShare: 0.25, Thin: true},
		{Band: "8 to 10", Landings: 4, RejectedShare: 0.25, Thin: true},
		{Band: "10 to 12", Landings: 4, RejectedShare: 0.25, Thin: true},
		{Band: "over 12", Landings: 4, RejectedShare: 0.5, Thin: true},
	}
	if !reflect.DeepEqual(published.EstimateBands, want) {
		t.Errorf("panel.json estimate_bands = %+v, want the five bands over the joined landings: %+v", published.EstimateBands, want)
	}
}

// TestRunAnalysisSearchSplitFollowsTheOptions holds the search's split to the
// two AnalysisOptions that narrow it: UnderMinutes hands the split only the
// landings under the bound, WithinLastEra cuts inside the last era alone, and
// with neither the split covers every joined landing. The joined table keeps
// every landing under either option.
func TestRunAnalysisSearchSplitFollowsTheOptions(t *testing.T) {
	t.Parallel()
	// The fixture's 44 landings split at a sandbox cut into 36 pre-sandbox rows
	// and 8 in the last era, and its last 20 carry an estimate under ten minutes.
	cuts := EraCuts{Sandbox: time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC), Pod: regimePodMoveAt}
	tests := []struct {
		name          string
		underMinutes  float64
		withinLastEra bool
		trainEras     map[string]int
		holdoutEras   map[string]int
		positives     int
	}{
		{"neither option: every landing splits by era", 0, false,
			map[string]int{eraPreSandbox: 36, eraSandbox: 5}, map[string]int{eraSandbox: 3}, 30},
		{"under a bound: only the landings under it split", 10, false,
			map[string]int{eraPreSandbox: 12, eraSandbox: 5}, map[string]int{eraSandbox: 3}, 6},
		{"inside the last era: only its landings split", 0, true,
			map[string]int{eraSandbox: 5}, map[string]int{eraSandbox: 3}, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, dayDir := analysisTown(t)
			header, rows := analysisLandings()
			for i := range rows {
				rows[i]["sp_minutes"] = "20"
				if i >= 24 {
					rows[i]["sp_minutes"] = "5"
				}
			}
			var csv bytes.Buffer
			if err := WriteLandings(&csv, header, rows); err != nil {
				t.Fatal(err)
			}
			writeTownFile(t, filepath.Join(dayDir, landingsName), csv.String())
			opts := analysisOptions(town)
			opts.BoxSearch = true
			opts.EraCuts = func(Env) EraCuts { return cuts }
			opts.UnderMinutes = tc.underMinutes
			opts.WithinLastEra = tc.withinLastEra
			env, _ := analysisEnv(t, town, dayDir, nil)

			res, err := RunAnalysis(context.Background(), env, opts)
			if err != nil {
				t.Fatalf("RunAnalysis: %v", err)
			}
			if res.Panel.Items != analyseRows {
				t.Errorf("panel items = %d, want the joined table's %d landings whatever the split reads", res.Panel.Items, analyseRows)
			}
			if !reflect.DeepEqual(res.Panel.TrainEras, tc.trainEras) {
				t.Errorf("the search's train eras = %v, want %v", res.Panel.TrainEras, tc.trainEras)
			}
			if !reflect.DeepEqual(res.Panel.HoldoutEras, tc.holdoutEras) {
				t.Errorf("the search's holdout eras = %v, want %v", res.Panel.HoldoutEras, tc.holdoutEras)
			}
			if got := res.Panel.Targets[0].Positives; got != tc.positives {
				t.Errorf("the search's train holds %d positives, want %d", got, tc.positives)
			}
		})
	}
}

// TestAnalysisPublishesEraMarks runs the analysis over a town whose regime log
// holds both platform moves on days the backfill constants do not name, and
// checks the panel.json it publishes holds the two runtime-era marks from the
// log, oldest first. The marks' days differ from the constants', so an empty
// EraMarks on the panel meta, or one filled from the constants, fails the row.
func TestAnalysisPublishesEraMarks(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	writeTownFile(t, filepath.Join(town, regimeEventsRuntimeDir, regimeEventsJSONLName),
		regimeLogLine("2026-10-30T06:00:00Z", "platform", regimeSandboxMoveReason)+
			regimeLogLine("2026-11-11T09:00:00Z", "platform", regimePodMoveReason))
	env, _ := analysisEnv(t, town, dayDir, nil)

	if _, err := RunAnalysis(context.Background(), env, analysisOptions(town)); err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	panelRaw, err := os.ReadFile(filepath.Join(town, ".runtime", "metrics", analysisDirName, panelName))
	if err != nil {
		t.Fatalf("panel.json: %v", err)
	}
	var published Panel
	if err := json.Unmarshal(panelRaw, &published); err != nil {
		t.Fatalf("panel.json does not parse: %v", err)
	}
	want := []PanelEvent{
		{Date: "2026-10-30", What: "runtime era: sandbox"},
		{Date: "2026-11-11", What: "runtime era: pod"},
	}
	if !reflect.DeepEqual(published.EraMarks, want) {
		t.Errorf("panel.json era_marks = %+v, want the log's two cuts as marks, oldest first: %+v", published.EraMarks, want)
	}
}

// TestAnalysisPublishesNoEraMarksAsAnEmptyList runs the analysis over a town
// whose cuts name no instant and checks the published panel.json holds an empty
// era_marks list, not null and not an absent key. readEraCuts names both cuts
// from the backfill constants for every town, so the row hands the analysis a
// reader that names none.
func TestAnalysisPublishesNoEraMarksAsAnEmptyList(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	env, _ := analysisEnv(t, town, dayDir, nil)
	opts := analysisOptions(town)
	opts.EraCuts = func(Env) EraCuts { return EraCuts{} }

	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(res.Dir, panelName))
	if err != nil {
		t.Fatalf("panel.json: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"era_marks": []`)) {
		t.Errorf("panel.json = %s, want era_marks written as an empty list", raw)
	}
	var published Panel
	if err := json.Unmarshal(raw, &published); err != nil {
		t.Fatalf("panel.json does not parse: %v", err)
	}
	if published.EraMarks == nil || len(published.EraMarks) != 0 {
		t.Errorf("panel.json era_marks = %+v, want an empty list", published.EraMarks)
	}
}

// TestAnalyseTargetsReturnsTheMangoFailure drives the branch that stops the run
// when the mango stage over one target fails: no panel is built, and the error
// names the target whose stage stopped.
func TestAnalyseTargetsReturnsTheMangoFailure(t *testing.T) {
	t.Parallel()

	header, rows := analysisLandings()
	env := Env{
		ReadFile: os.ReadFile,
		Run: func(context.Context, []string) ([]byte, error) {
			return nil, errors.New("the mango container exited 125")
		},
	}
	_, _, err := analyseTargets(context.Background(), env, AnalysisOptions{MangoBin: "/mango"}, header, SplitByEra(rows, defaultEraCuts()), nil)
	if err == nil {
		t.Fatal("analyseTargets reported no error with a mango stage that failed")
	}
	if !strings.Contains(err.Error(), "rejected_before_landing") {
		t.Errorf("error = %q, want it to name the target whose stage failed", err)
	}
}

// TestAnalysisNeverStartsPython is the daily run with no checkout named: the
// extract runs in process through its seam, so no command the analysis starts
// is python3 or a town-metrics script, and the panel still publishes.
func TestAnalysisNeverStartsPython(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	opts := analysisOptions(town)
	var extracts []extractCall
	opts.Extract = analysisExtract(dayDir, &extracts)
	env, calls := analysisEnv(t, town, dayDir, nil)

	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	if !res.Ran {
		t.Fatal("RunAnalysis was not due on a town with no stamp")
	}
	for _, call := range *calls {
		if call.argv[0] == "python3" || strings.Contains(strings.Join(call.argv, " "), "town-metrics") {
			t.Errorf("the analysis started %v, want no python3 and no town-metrics script", call.argv)
		}
	}
	if len(extracts) != 1 {
		t.Errorf("the extract seam ran %d times, want once", len(extracts))
	}
	if _, err := os.Stat(filepath.Join(town, ".runtime", "metrics", analysisDirName, panelName)); err != nil {
		t.Errorf("panel.json was not published: %v", err)
	}
}

// emptyRun answers every command with no output, so the town's sources read as
// empty and the extract has nothing to report.
func emptyRun(context.Context, string, []string) ([]byte, error) { return nil, nil }

// failingGitRun refuses every git command, which is the first source RealEnv
// reads, so the in-process extract stops before it writes anything.
func failingGitRun(_ context.Context, _ string, argv []string) ([]byte, error) {
	if hasArg(argv, "git") {
		return nil, errors.New("git: no repository")
	}
	return nil, nil
}

// dirRunCall is one command the in-process extract ran, in its directory.
type dirRunCall struct {
	dir  string
	argv []string
}

// recordingDirRun answers every command with no output and records it, so a
// test reads what the default extract ran.
func recordingDirRun(calls *[]dirRunCall) RunnerDir {
	return func(_ context.Context, dir string, argv []string) ([]byte, error) {
		*calls = append(*calls, dirRunCall{dir: dir, argv: argv})
		return nil, nil
	}
}

// TestAnalyseRunsTheExtractInProcess is the default extract, driven through
// RunAnalysis with no Extract seam: the run writes the day's landings itself,
// saves the caches, publishes the panel, and runs every git and bd command
// through Env.RunDir rather than starting python3.
func TestAnalyseRunsTheExtractInProcess(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	opts := analysisOptions(town)
	opts.Extract = nil
	// The in-process extract joins its home-level bead listing to Home; a
	// temporary one keeps this run off the host's.
	opts.Home = t.TempDir()
	var ran []dirRunCall
	env, _ := analysisEnv(t, town, "", nil)
	env.RunDir = recordingDirRun(&ran)

	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	if !res.Ran {
		t.Fatal("RunAnalysis was not due on a town with no stamp")
	}
	if len(ran) == 0 {
		t.Fatal("the in-process extract ran no command through Env.RunDir")
	}
	for _, call := range ran {
		if call.argv[0] == "python3" || strings.Contains(strings.Join(call.argv, " "), "town-metrics") {
			t.Errorf("the extract started %v in %q, want no python3 and no town-metrics script", call.argv, call.dir)
		}
	}
	dayDir := filepath.Join(town, ".runtime", "metrics", analyseNow.Local().Format("2006-01-02"))
	for _, name := range []string{landingsName, sidecarName} {
		if _, err := os.Stat(filepath.Join(dayDir, name)); err != nil {
			t.Errorf("the extract wrote no %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(town, ".runtime", "metrics", "cache", diffstatsCacheName)); err != nil {
		t.Errorf("the caches were not saved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.Dir, panelName)); err != nil {
		t.Errorf("panel.json was not published: %v", err)
	}
}

// TestAnalyseInProcessExtractFailureStopsTheStep gives each step of the default
// extract a failure, driven through RunAnalysis, and requires the run to fail
// with no panel and no stamp published.
func TestAnalyseInProcessExtractFailureStopsTheStep(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		run     RunnerDir
		setup   func(t *testing.T, town string)
		want    string // the step's own name in the error
		wantDay bool   // the error also names the day directory
	}{
		{
			name: "the sources cannot be read",
			run:  failingGitRun,
			setup: func(t *testing.T, town string) {
				// One registered rig, so the om history has a rig whose log can
				// fail; with no registry there is no rig and nothing runs.
				writeTownFile(t, filepath.Join(town, "mayor", "rigs.json"),
					`{"version":1,"rigs":{"alpha":{}}}`)
			},
			want: "real env",
		},
		{
			name: "the day directory cannot be made",
			run:  emptyRun,
			setup: func(t *testing.T, town string) {
				// A file where the day's directory goes: MkdirAll cannot make it.
				day := analyseNow.Local().Format("2006-01-02")
				writeTownFile(t, filepath.Join(town, ".runtime", "metrics", day), "not a directory")
			},
			wantDay: true,
		},
		{
			name: "the caches cannot be saved",
			run:  emptyRun,
			setup: func(t *testing.T, town string) {
				// A dangling link where the cache directory goes: reads of it find
				// nothing, and MkdirAll cannot make it.
				metrics := filepath.Join(town, ".runtime", "metrics")
				if err := os.MkdirAll(metrics, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(town, "missing"), filepath.Join(metrics, "cache")); err != nil {
					t.Fatal(err)
				}
			},
			want: "save caches",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if tc.setup != nil {
				tc.setup(t, town)
			}
			opts := analysisOptions(town)
			opts.Extract = nil
			// A temporary home keeps the in-process extract off the host's.
			opts.Home = t.TempDir()
			env, _ := analysisEnv(t, town, "", nil)
			env.RunDir = tc.run

			_, err := RunAnalysis(context.Background(), env, opts)
			if err == nil {
				t.Fatalf("RunAnalysis ran with %s", tc.name)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to name %q", err, tc.want)
			}
			if tc.wantDay {
				day := filepath.Join(town, ".runtime", "metrics", analyseNow.Local().Format("2006-01-02"))
				if !strings.Contains(err.Error(), day) {
					t.Errorf("error = %q, want it to name the day directory %q", err, day)
				}
			}
			for _, name := range []string{panelName, stampName} {
				if _, err := os.Stat(filepath.Join(town, ".runtime", "metrics", analysisDirName, name)); !os.IsNotExist(err) {
					t.Errorf("%s was published by a run whose extract failed: %v", name, err)
				}
			}
		})
	}
}

// TestAnalyseInProcessExtractNeedsRunDir pins the seam the default extract
// depends on: with no Extract seam and no Env.RunDir, the run stops rather than
// running the extract's git and bd commands somewhere else.
func TestAnalyseInProcessExtractNeedsRunDir(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	opts := analysisOptions(town)
	opts.Extract = nil
	env, calls := analysisEnv(t, town, dayDir, nil)

	_, err := RunAnalysis(context.Background(), env, opts)
	if err == nil {
		t.Fatal("RunAnalysis ran the in-process extract with no Env.RunDir")
	}
	if !strings.Contains(err.Error(), "RunDir") {
		t.Errorf("error = %q, want it to name the missing seam", err)
	}
	if len(*calls) != 0 {
		t.Errorf("the run gave %d commands a runner rather than stopping: %v", len(*calls), *calls)
	}
}

// TestAnalyseMarksTheRegimeEvents writes the town's events file out of date
// order and requires the panel's events in it, oldest first.
func TestAnalyseMarksTheRegimeEvents(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	writeTownFile(t, filepath.Join(town, regimeEventsFile),
		`{"v":1,"events":[{"date":"2026-10-10","what":"sonnet seats replaced flash seats"},`+
			`{"date":"2026-09-28","what":"gate raised"}]}`)
	env, _ := analysisEnv(t, town, dayDir, nil)

	res, err := RunAnalysis(context.Background(), env, analysisOptions(town))
	if err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	want := []PanelEvent{
		{Date: "2026-09-28", What: "gate raised"},
		{Date: "2026-10-10", What: "sonnet seats replaced flash seats"},
	}
	if !reflect.DeepEqual(res.Panel.Events, want) {
		t.Errorf("panel events = %+v, want the file's events in date order: %+v", res.Panel.Events, want)
	}
}

// TestAnalyseWritesThePanelWhenTheEventsFileIsUnreadable keeps a failed events
// read off the run's critical path: the panel still publishes, with no events,
// and the report line names the file the reader could not use.
func TestAnalyseWritesThePanelWhenTheEventsFileIsUnreadable(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	writeTownFile(t, filepath.Join(town, regimeEventsFile), "not json\n")
	env, _ := analysisEnv(t, town, dayDir, nil)
	opts := analysisOptions(town)
	var reported []string
	opts.Reportf = func(format string, args ...any) { reported = append(reported, fmt.Sprintf(format, args...)) }

	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(res.Dir, panelName))
	if err != nil {
		t.Fatalf("panel.json: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"events": []`)) {
		t.Errorf("panel.json = %s, want it written with an empty events list", raw)
	}
	named := false
	for _, line := range reported {
		if strings.Contains(line, regimeEventsFile) {
			named = true
		}
	}
	if !named {
		t.Errorf("the run reported %v, want a line naming %s", reported, regimeEventsFile)
	}
}

// TestPanelWeeklyReportsARowItCannotRead keeps a bad landings row off the run's
// critical path: the trend is empty and the report line names it, so the panel
// publishes without a trend rather than not at all, the same as a failed events
// read.
func TestPanelWeeklyReportsARowItCannotRead(t *testing.T) {
	t.Parallel()

	var reported []string
	got := panelWeekly([]Row{{"week": "2026-10-05", "rig": "gastown", "attempts": "not a number"}}, analyseNow,
		func(format string, args ...any) { reported = append(reported, fmt.Sprintf(format, args...)) })
	if len(got) != 0 {
		t.Errorf("panelWeekly = %+v, want no trend from a row it cannot read", got)
	}
	if len(reported) == 0 || !strings.Contains(reported[0], "weekly") {
		t.Errorf("panelWeekly reported %v, want one line naming the weekly trend's failure", reported)
	}
}

// panelWeekLandings is n landings in one rig's week, enough for the weekly
// builder to call the week thick.
func panelWeekLandings(week string, n int) []Row {
	rows := make([]Row, 0, n)
	for i := 0; i < n; i++ {
		rows = append(rows, Row{
			"bead":                    fmt.Sprintf("gt-w%02d", i),
			"rig":                     "gastown",
			"week":                    week,
			"attempts":                "1",
			"rejected_before_landing": "0",
			"manual_rescue":           "0",
			"unreadable":              "0",
		})
	}
	return rows
}

// TestPanelWeeklyMarksTheWeekInProgress marks a week whose seventh day has not
// ended at now, and only that week: a week ending exactly at now is complete,
// and so is an older one. A six-day span would leave the Sunday row unmarked.
func TestPanelWeeklyMarksTheWeekInProgress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		week string
		now  time.Time
		want bool
	}{
		{"a week whose last day is today is partial", "2026-11-23", time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC), true},
		{"a week ending after now is partial", "2026-11-23", time.Date(2026, 11, 29, 23, 59, 0, 0, time.UTC), true},
		{"a week ending exactly at now is complete", "2026-11-23", time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), false},
		{"an older week is complete", "2026-11-16", time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := panelWeekly(panelWeekLandings(tc.week, 10), tc.now, func(string, ...any) {})
			want := PanelWeek{Week: tc.week, Landings: 10, Partial: tc.want}
			if len(got) != 1 || got[0] != want {
				t.Errorf("panelWeekly = %+v, want one thick week %+v", got, want)
			}
		})
	}
}

// TestPanelWeeklyLeavesOutAWeekItCannotDate refuses a week label that is no
// calendar day: it can neither be placed against now nor called complete, so
// the panel drops it and the report line names it rather than drawing it as
// finished.
func TestPanelWeeklyLeavesOutAWeekItCannotDate(t *testing.T) {
	t.Parallel()

	var reported []string
	got := panelWeekly(panelWeekLandings("not-a-date", 10), analyseNow,
		func(format string, args ...any) { reported = append(reported, fmt.Sprintf(format, args...)) })
	if len(got) != 0 {
		t.Errorf("panelWeekly = %+v, want no row from a week it cannot date", got)
	}
	if len(reported) == 0 || !strings.Contains(reported[0], "not-a-date") {
		t.Errorf("panelWeekly reported %v, want one line naming the undatable week", reported)
	}
}

// TestAnalysePublishesThePanelWhenTheTrendCannotBeBuilt is the weekly twin of
// the unreadable events file: a landings row the weekly builder cannot read
// leaves weekly [] on the published panel, names the row on the report line, and
// does not fail the run.
func TestAnalysePublishesThePanelWhenTheTrendCannotBeBuilt(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	header, rows := analysisLandings()
	rows[3]["attempts"] = "not a number"
	var csv bytes.Buffer
	if err := WriteLandings(&csv, header, rows); err != nil {
		t.Fatal(err)
	}
	writeTownFile(t, filepath.Join(dayDir, landingsName), csv.String())
	env, _ := analysisEnv(t, town, dayDir, nil)
	opts := analysisOptions(town)
	var reported []string
	opts.Reportf = func(format string, args ...any) { reported = append(reported, fmt.Sprintf(format, args...)) }

	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(res.Dir, panelName))
	if err != nil {
		t.Fatalf("panel.json: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"weekly": []`)) {
		t.Errorf("panel.json = %s, want it written with an empty weekly series", raw)
	}
	named := false
	for _, line := range reported {
		if strings.Contains(line, "landings row") {
			named = true
		}
	}
	if !named {
		t.Errorf("the run reported %v, want a line naming the landings row", reported)
	}
}

// archiveDirWith writes files into a fresh history archive directory and returns
// its path.
func archiveDirWith(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// archiveResolver is the ArchiveDir seam over one directory; "" is an archive
// that is off.
func archiveResolver(dir string) func() (string, error) {
	return func() (string, error) { return dir, nil }
}

// countingFS counts an archive filesystem's directory listings and file opens.
type countingFS struct {
	fs.FS
	list, open int
}

func (c *countingFS) Open(name string) (fs.File, error) { c.open++; return c.FS.Open(name) }

func (c *countingFS) ReadDir(name string) ([]fs.DirEntry, error) {
	c.list++
	return fs.ReadDir(c.FS, name)
}

// TestRunAnalysisJoinsTheShapeColumnsFromOneArchiveRead drives the archive's one
// read: the joined landings carry the six shape columns from the first filed
// text, and the archive is listed and opened once for the join and the table. An
// archive with no rows, or one it cannot read, leaves the columns empty, not
// absent, so the schema does not follow the archive.
func TestRunAnalysisJoinsTheShapeColumnsFromOneArchiveRead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		files map[string][]byte
		boxes string
	}{
		{"a change row", map[string][]byte{
			"events-gastown-20261102.csv.gz": eventsArchive(t, [][]string{
				archiveRowWithID("1", "gt-a000", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
				archiveRowWithID("2", "gt-a000", "updated", "alice",
					`{"description":"## Acceptance\n- [ ] one"}`, `{"description":"revised"}`, "2026-10-01T00:01:00Z"),
			}),
		}, "1"},
		{"no change rows", nil, ""},
		{"unreadable archive", map[string][]byte{"events-gastown-20261102.csv.gz": []byte("not gzip")}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, dayDir := analysisTown(t)
			archive := archiveDirWith(t, tc.files)
			reads := &countingFS{FS: os.DirFS(archive)}
			opts := analysisOptions(town)
			opts.ArchiveDir, opts.ArchiveFS = archiveResolver(archive), func(string) fs.FS { return reads }
			env, _ := analysisEnv(t, town, dayDir, nil)
			res, err := RunAnalysis(context.Background(), env, opts)
			if err != nil || !res.Ran {
				t.Fatalf("RunAnalysis = %+v, %v; want a run", res, err)
			}
			f, err := os.Open(filepath.Join(res.Dir, joinedName))
			if err != nil {
				t.Fatalf("joined landings: %v", err)
			}
			defer f.Close()
			header, rows, err := ReadLandings(f)
			if err != nil {
				t.Fatalf("joined landings: %v", err)
			}
			if err := headerNamesOnceInOrder(header, shapeColumns); err != nil {
				t.Errorf("joined header shape columns: %v", err)
			}
			if got := rows[0]["shape_boxes"]; got != tc.boxes {
				t.Errorf("gt-a000 shape_boxes = %q, want %q", got, tc.boxes)
			}
			if reads.list != 1 || reads.open != len(tc.files) {
				t.Errorf("archive reads = %d listings and %d opens, want 1 and %d", reads.list, reads.open, len(tc.files))
			}
		})
	}
}

// TestRunAnalysisJoinsCIFailureCounts checks a named landing's gate-failure counts join, unlisted landings get zeros, and a ledger read error fails the run.
func TestRunAnalysisJoinsCIFailureCounts(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	writeTownFile(t, filepath.Join(town, ".runtime", "ci-failures.jsonl"), `{"bead":"gt-a000","package":"internal/x","test":"TestOne"}`+"\n"+`{"bead":"gt-a000","unparsed":true}`+"\n")
	env, _ := analysisEnv(t, town, dayDir, nil)
	res, err := RunAnalysis(context.Background(), env, analysisOptions(town))
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want a run", res, err)
	}
	header, rows, err := ReadLandings(strings.NewReader(readFile(t, filepath.Join(res.Dir, joinedName))))
	if err != nil {
		t.Fatal(err)
	}
	if err := headerNamesOnceInOrder(header, ciFailExplainOnly); err != nil {
		t.Errorf("joined header ci_fail columns: %v", err)
	}
	if got := []string{rows[0]["ci_fail_lines"], rows[0]["ci_fail_tests"], rows[0]["ci_fail_packages"], rows[0]["ci_fail_unparsed"], rows[1]["ci_fail_lines"], rows[1]["ci_fail_tests"], rows[1]["ci_fail_packages"], rows[1]["ci_fail_unparsed"]}; !reflect.DeepEqual(got, []string{"2", "1", "1", "1", "0", "0", "0", "0"}) {
		t.Errorf("gt-a000 and gt-a001 ci_fail counts = %v, want 2 1 1 1 0 0 0 0", got)
	}
	env.Now = func() time.Time { return analyseNow.Add(2 * DailyDueAfter) }
	env.ReadFile = func(path string) ([]byte, error) {
		if path == filepath.Join(town, ".runtime", "ci-failures.jsonl") {
			return nil, fs.ErrPermission
		}
		return os.ReadFile(path)
	}
	if _, err := RunAnalysis(context.Background(), env, analysisOptions(town)); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("RunAnalysis ledger read error = %v, want permission denied", err)
	}
}

// TestRunAnalysisJoinsRespawnCounts checks a named landing's respawn count joins, an unlisted landing gets zero, and a respawn-count read error fails the run.
func TestRunAnalysisJoinsRespawnCounts(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	respawnFile := filepath.Join(town, ".runtime", "bead-respawn-counts.json")
	writeTownFile(t, respawnFile, `{"beads":{"gt-a000":{"count":3}}}`)
	env, _ := analysisEnv(t, town, dayDir, nil)
	res, err := RunAnalysis(context.Background(), env, analysisOptions(town))
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want a run", res, err)
	}
	header, rows, err := ReadLandings(strings.NewReader(readFile(t, filepath.Join(res.Dir, joinedName))))
	if err != nil {
		t.Fatal(err)
	}
	if err := headerNamesOnceInOrder(header, respawnExplainOnly); err != nil {
		t.Errorf("joined header respawn_count: %v", err)
	}
	if got := []string{rows[0]["respawn_count"], rows[1]["respawn_count"]}; !reflect.DeepEqual(got, []string{"3", "0"}) {
		t.Errorf("gt-a000 and gt-a001 respawn_count = %v, want [3 0]", got)
	}
	env.Now = func() time.Time { return analyseNow.Add(2 * DailyDueAfter) }
	env.ReadFile = func(path string) ([]byte, error) {
		if path == respawnFile {
			return nil, fs.ErrPermission
		}
		return os.ReadFile(path)
	}
	if _, err := RunAnalysis(context.Background(), env, analysisOptions(town)); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("RunAnalysis respawn read error = %v, want permission denied", err)
	}
}

// TestRunAnalysisJoinsHelpCounts checks a named landing's HELP count joins, an unlisted landing gets zero, and an attention log that cannot be read fails the run.
func TestRunAnalysisJoinsHelpCounts(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	attentionLog := filepath.Join(town, ".runtime", "attention", "events.jsonl")
	writeTownFile(t, attentionLog, `{"class":"escalation","state":"new","text":"HELP: gt-a000: stuck"}`+"\n")
	env, _ := analysisEnv(t, town, dayDir, nil)
	res, err := RunAnalysis(context.Background(), env, analysisOptions(town))
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want a run", res, err)
	}
	_, rows, err := ReadLandings(strings.NewReader(readFile(t, filepath.Join(res.Dir, joinedName))))
	if err != nil {
		t.Fatal(err)
	}
	if err := headerNamesOnceInOrder(joinExplainOnlyColumns(), helpExplainOnly); err != nil {
		t.Errorf("join explain-only columns help_count: %v", err)
	}
	if got := []string{rows[0]["help_count"], rows[1]["help_count"]}; !reflect.DeepEqual(got, []string{"1", "0"}) {
		t.Errorf("gt-a000 and gt-a001 help_count = %v, want [1 0]", got)
	}
	env.Now = func() time.Time { return analyseNow.Add(2 * DailyDueAfter) }
	env.ReadFile = func(path string) ([]byte, error) {
		if path == attentionLog {
			return nil, fs.ErrPermission
		}
		return os.ReadFile(path)
	}
	if _, err := RunAnalysis(context.Background(), env, analysisOptions(town)); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("RunAnalysis attention read error = %v, want permission denied", err)
	}
}

// TestRunAnalysisJoinsWorkUsage checks a usage record fills its landing's seven work cells, a landing without one keeps them empty, and an unreadable record is reported while the run publishes.
func TestRunAnalysisJoinsWorkUsage(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	usageFile := filepath.Join(town, ".runtime", "usage", "beads", "gt-a000.work.json")
	writeTownFile(t, usageFile, `{"est_cost_usd":1.23,"wall_s":90.4,"activity":{"tool_calls":7,"edits":3,"test_runs":2,"failed_test_runs":1},"sessions":[{},{}]}`)
	env, _ := analysisEnv(t, town, dayDir, nil)
	opts := analysisOptions(town)
	var reported []string
	opts.Reportf = func(format string, args ...any) { reported = append(reported, fmt.Sprintf(format, args...)) }
	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want a run", res, err)
	}
	header, rows, err := ReadLandings(strings.NewReader(readFile(t, filepath.Join(res.Dir, joinedName))))
	if err != nil {
		t.Fatal(err)
	}
	if err := headerNamesOnceInOrder(header, workUsageExplainOnly); err != nil {
		t.Errorf("published header work_ columns: %v", err)
	}
	want := map[string]string{"work_cost_usd": "1.2300", "work_wall_s": "90", "work_tool_calls": "7", "work_edits": "3", "work_test_runs": "2", "work_failed_test_runs": "1", "work_sessions": "2"}
	for column, value := range want {
		if slices.Index(header, column) < 0 {
			t.Errorf("published header has no %s column", column)
		}
		if rows[0][column] != value || rows[1][column] != "" {
			t.Errorf("%s = (%q, %q) for gt-a000 and gt-a001, want (%q, \"\")", column, rows[0][column], rows[1][column], value)
		}
	}
	env.Now = func() time.Time { return analyseNow.Add(2 * DailyDueAfter) }
	env.ReadFile = func(path string) ([]byte, error) {
		if path == usageFile {
			return nil, fs.ErrPermission
		}
		return os.ReadFile(path)
	}
	reported = nil
	res, err = RunAnalysis(context.Background(), env, opts)
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis with an unreadable usage record = %+v, %v; want the run to publish", res, err)
	}
	if !slices.ContainsFunc(reported, func(line string) bool { return strings.Contains(line, "work usage not joined") }) {
		t.Errorf("reported = %q, want a note that the work usage was not joined", reported)
	}
}

// TestRunAnalysisJoinsTheGateVerdictAndSeconds checks the header carries the
// shape columns and the join explain-only columns once in order; gate cells are
// empty for unparseable text.
func TestRunAnalysisJoinsTheGateVerdictAndSeconds(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	header, rows := analysisLandings()
	rows[0]["gate_result"] = "pass (ci exit 0 1m30s)"
	rows[1]["gate_result"] = "gate did not run: boom"
	var csv bytes.Buffer
	if err := WriteLandings(&csv, header, rows); err != nil {
		t.Fatal(err)
	}
	writeTownFile(t, filepath.Join(dayDir, landingsName), csv.String())
	env, _ := analysisEnv(t, town, dayDir, nil)
	res, err := RunAnalysis(context.Background(), env, analysisOptions(town))
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want a run", res, err)
	}
	f, err := os.Open(filepath.Join(res.Dir, joinedName))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	joinedHeader, joinedRows, err := ReadLandings(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := headerNamesOnceInOrder(joinedHeader, slices.Concat(shapeColumns, joinExplainOnlyColumns())); err != nil {
		t.Errorf("joined header shape and join columns: %v", err)
	}
	for i, want := range []struct{ verdict, seconds string }{{"pass", "90"}, {"", ""}} {
		if row := joinedRows[i]; row["gate_verdict"] != want.verdict || row["gate_s"] != want.seconds {
			t.Errorf("row %d gate = (%q, %q), want (%q, %q)", i, row["gate_verdict"], row["gate_s"], want.verdict, want.seconds)
		}
	}
}

// The daily run publishes the bead-change table from the dated archive files
// beside the landings. The event in both day files is counted once.
func TestRunAnalysisPublishesTheBeadChangesTable(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	opts := analysisOptions(town)
	opts.ArchiveDir = archiveResolver(archiveDirWith(t, map[string][]byte{
		"events-gastown-20261102.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("1", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
			archiveRowWithID("2", "gt-1", "label_added", "alice", "", "", "2026-10-02T00:00:00Z"),
		}),
		"events-gastown-20261103.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("2", "gt-1", "label_added", "alice", "", "", "2026-10-02T00:00:00Z"),
		}),
	}))
	env, _ := analysisEnv(t, town, dayDir, nil)

	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want a run", res, err)
	}
	raw, err := os.ReadFile(filepath.Join(res.Dir, beadChangesName))
	if err != nil {
		t.Fatalf("bead-changes.csv: %v", err)
	}
	records, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatalf("bead-changes.csv does not parse: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %v, want the header and one row for gt-1", records)
	}
	cell := func(name string) string {
		for i, h := range records[0] {
			if h == name {
				return records[1][i]
			}
		}
		t.Fatalf("header %v has no %s column", records[0], name)
		return ""
	}
	if got := cell("issue_id"); got != "gt-1" {
		t.Errorf("issue_id = %q, want gt-1", got)
	}
	if got := cell("label_added_count"); got != "1" {
		t.Errorf("label_added_count = %q, want 1: event 2 is in both day files", got)
	}
}

// One landed bead and one respawned stub: landed is 1 then 0, no gate_result column.
func TestRunAnalysisPublishesTheBeadTable(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	header, rows := analysisLandings()
	var landings bytes.Buffer
	if err := WriteLandings(&landings, header, rows[:1]); err != nil {
		t.Fatal(err)
	}
	writeTownFile(t, filepath.Join(dayDir, landingsName), landings.String())
	writeTownFile(t, filepath.Join(town, ".runtime", "bead-respawn-counts.json"), `{"beads":{"gt-r":{"count":2}}}`)
	env, _ := analysisEnv(t, town, dayDir, nil)
	res, err := RunAnalysis(context.Background(), env, analysisOptions(town))
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want a run", res, err)
	}
	header, got, err := ReadLandings(strings.NewReader(readFile(t, filepath.Join(res.Dir, beadTableName))))
	if err != nil || slices.Contains(header, "gate_result") || len(got) != 2 || got[0]["bead"] != "gt-a000" || got[0]["landed"] != "1" || got[1]["bead"] != "gt-r" || got[1]["landed"] != "0" {
		t.Fatalf("bead-table.csv = %v, %v; want gt-a000 landed 1 then gt-r landed 0, no gate_result column", got, err)
	}
}

// A bead table that cannot be published is one report line, the stamp still
// publishes, and the table a previous run left is removed.
func TestRunAnalysisReportsABeadTableThatCannotBePublished(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	var reported []string
	opts := analysisOptions(town)
	opts.Reportf = func(format string, args ...any) { reported = append(reported, fmt.Sprintf(format, args...)) }
	dir := filepath.Join(town, ".runtime", "metrics", analysisDirName)
	// An empty directory in the table's place: the rename cannot replace it, and the removal takes it away as it would a stale table.
	if err := os.MkdirAll(filepath.Join(dir, beadTableName), 0o755); err != nil {
		t.Fatal(err)
	}
	env, _ := analysisEnv(t, town, dayDir, nil)
	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want the run to publish", res, err)
	}
	if _, err := os.Stat(filepath.Join(dir, stampName)); err != nil {
		t.Errorf("stamp: %v; a bead-table failure must not cost it", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, beadTableName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("bead-table.csv: %v; want the stale entry removed so a reader finds no table", err)
	}
	if report := strings.Join(reported, "\n"); !strings.Contains(report, "bead-table.csv not published") {
		t.Errorf("report = %q, want one line naming the bead-table failure", report)
	}
}

// A bead table that cannot be published and cannot be removed reports both causes.
func TestRunAnalysisReportsABeadTableThatCannotBeRemoved(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	var reported []string
	opts := analysisOptions(town)
	opts.Reportf = func(format string, args ...any) { reported = append(reported, fmt.Sprintf(format, args...)) }
	dir := filepath.Join(town, ".runtime", "metrics", analysisDirName)
	writeTownFile(t, filepath.Join(dir, beadTableName, "held"), "x\n") // a non-empty directory: neither the rename nor the removal can take it
	env, _ := analysisEnv(t, town, dayDir, nil)
	if _, err := RunAnalysis(context.Background(), env, opts); err != nil {
		t.Fatalf("RunAnalysis: %v; want the run to publish", err)
	}
	if report := strings.Join(reported, "\n"); !strings.Contains(report, "bead-table.csv not published") || !strings.Contains(report, "could not be removed") {
		t.Errorf("report = %q, want the publish failure and the removal failure", report)
	}
}

// A run publishes the scrubbed landings without the snapshot config and host-name
// columns, while landings.joined.csv in the same run keeps them.
func TestRunAnalysisPublishesTheScrubbedLandings(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	writeTownFile(t, filepath.Join(town, ".runtime", "metrics", "snapshots.jsonl"),
		`{"v":1,"ts":"2026-10-24T10:00:00Z","placement":null,"errors":[],"config":{"seat_models":"opus"},"host":{"cpu_other_1_name":"node","cpu_idle_pct":41.5}}
`)
	env, _ := analysisEnv(t, town, dayDir, nil)
	res, err := RunAnalysis(context.Background(), env, analysisOptions(town))
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want a run", res, err)
	}
	scrubbed, _, err := ReadLandings(strings.NewReader(readFile(t, filepath.Join(res.Dir, landingsScrubbedName))))
	if err != nil {
		t.Fatalf("%s: %v", landingsScrubbedName, err)
	}
	joined, _, err := ReadLandings(strings.NewReader(readFile(t, filepath.Join(res.Dir, joinedName))))
	if err != nil {
		t.Fatalf("%s: %v", joinedName, err)
	}
	if slices.Contains(scrubbed, "snap_config_seat_models") || slices.Contains(scrubbed, "snap_host_cpu_other_1_name") {
		t.Errorf("%s header = %v, want no snap_config_ or snap_host_*_name column", landingsScrubbedName, scrubbed)
	}
	if !slices.Contains(joined, "snap_config_seat_models") || !slices.Contains(joined, "snap_host_cpu_other_1_name") {
		t.Errorf("%s header = %v, want the snapshot config and host-name columns kept", joinedName, joined)
	}
}

// One run publishes the bead table and the scrubbed landings with no ScrubbedColumn
// name, both keep snap_host_cpu_idle_pct, and landings.joined.csv in the same run keeps the scrubbed names too.
func TestRunAnalysisScrubbedTablesHaveNoScrubbedColumns(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	writeTownFile(t, filepath.Join(town, ".runtime", "metrics", "snapshots.jsonl"),
		`{"v":1,"ts":"2026-10-24T10:00:00Z","placement":null,"errors":[],"config":{"seat_models":"opus"},"host":{"cpu_other_1_name":"node","cpu_idle_pct":41.5}}
`)
	env, _ := analysisEnv(t, town, dayDir, nil)
	res, err := RunAnalysis(context.Background(), env, analysisOptions(town))
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want a run", res, err)
	}
	for _, name := range []string{beadTableName, landingsScrubbedName} {
		header, _, err := ReadLandings(strings.NewReader(readFile(t, filepath.Join(res.Dir, name))))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		scrubbed := 0
		for _, column := range header {
			if ScrubbedColumn(column) {
				scrubbed++
			}
		}
		if scrubbed != 0 || !slices.Contains(header, "snap_host_cpu_idle_pct") {
			t.Errorf("%s: %d scrubbed column(s) in header %v, want 0 and snap_host_cpu_idle_pct kept", name, scrubbed, header)
		}
	}
	joined, _, err := ReadLandings(strings.NewReader(readFile(t, filepath.Join(res.Dir, joinedName))))
	if err != nil {
		t.Fatalf("%s: %v", joinedName, err)
	}
	if !slices.Contains(joined, "snap_config_seat_models") || !slices.Contains(joined, "snap_host_cpu_other_1_name") || !slices.Contains(joined, "snap_host_cpu_idle_pct") {
		t.Errorf("%s header = %v, want the scrubbed and kept snapshot columns all present", joinedName, joined)
	}
}

// A scrubbed landings table that cannot be published is one report line naming
// it, and the stamp still publishes.
func TestRunAnalysisReportsALandingsScrubbedThatCannotBePublished(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	var reported []string
	opts := analysisOptions(town)
	opts.Reportf = func(format string, args ...any) { reported = append(reported, fmt.Sprintf(format, args...)) }
	dir := filepath.Join(town, ".runtime", "metrics", analysisDirName)
	// An empty directory in the scrubbed table's place: the rename cannot replace it, and the removal takes it away as it would a stale table.
	if err := os.MkdirAll(filepath.Join(dir, landingsScrubbedName), 0o755); err != nil {
		t.Fatal(err)
	}
	env, _ := analysisEnv(t, town, dayDir, nil)
	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want the run to publish", res, err)
	}
	if _, err := os.Stat(filepath.Join(dir, stampName)); err != nil {
		t.Errorf("stamp: %v; a scrubbed landings failure must not cost it", err)
	}
	if report := strings.Join(reported, "\n"); !strings.Contains(report, landingsScrubbedName+" not published") {
		t.Errorf("report = %q, want one line naming the scrubbed landings failure", report)
	}
}

// The scrubbed table keeps the columns ScrubbedColumn does not name, in order.
func TestPublishLandingsScrubbedKeepsTheUnscrubbedColumns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	header := []string{"snap_config_x", "bead", "snap_host_cpu_other_1_name", "snap_host_cpu_idle_pct"}
	rows := []Row{{"snap_config_x": "c", "bead": "gt-1", "snap_host_cpu_other_1_name": "p", "snap_host_cpu_idle_pct": "0.5"}, {"bead": "gt-2"}}
	if err := publishLandingsScrubbed(dir, header, rows); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, landingsScrubbedName))
	if want := "bead,snap_host_cpu_idle_pct\r\ngt-1,0.5\r\ngt-2,\r\n"; err != nil || string(got) != want {
		t.Errorf("%s = %q, %v; want %q", landingsScrubbedName, got, err, want)
	}
}

// A publish that cannot land returns its error: a file in the directory's place fails
// with ENOTDIR, and a missing directory has no stale entry, so no removal error is joined.
func TestPublishLandingsScrubbedReturnsThePublishError(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	header, rows := []string{"bead"}, []Row{{"bead": "gt-1"}}
	if err := publishLandingsScrubbed(file, header, rows); !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("publish into a file = %v, want ENOTDIR", err)
	}
	if err := publishLandingsScrubbed(missing, header, rows); err == nil || strings.Contains(err.Error(), "could not be removed") {
		t.Errorf("publish into a missing directory = %v, want the publish error alone", err)
	}
}

// A failed publish removes the stale entry a previous run left. A regular file would be
// replaced by the rename, so the stale entry is an empty directory: rename refuses it, removal takes it.
func TestPublishLandingsScrubbedRemovesAPreviousRunsEntry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stale := filepath.Join(dir, landingsScrubbedName)
	if err := os.Mkdir(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := publishLandingsScrubbed(dir, []string{"bead"}, []Row{{"bead": "gt-1"}}); err == nil {
		t.Fatal("publishLandingsScrubbed = nil, want the publish error")
	}
	if _, err := os.Lstat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s: %v; want the stale entry removed", landingsScrubbedName, err)
	}
}

// A failed publish whose removal also fails returns both causes: a non-empty directory
// at the target can be neither replaced nor removed.
func TestPublishLandingsScrubbedJoinsARemovalError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, landingsScrubbedName, "held"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := publishLandingsScrubbed(dir, []string{"bead"}, []Row{{"bead": "gt-1"}}); err == nil || !strings.Contains(err.Error(), "could not be removed") {
		t.Errorf("publishLandingsScrubbed = %v, want the publish error and the removal error", err)
	}
}

// runWideSnapshotAnalysis runs the analysis over a snapshot log with wide-family cells.
func runWideSnapshotAnalysis(t *testing.T) string {
	t.Helper()
	town, dayDir := analysisTown(t)
	writeTownFile(t, filepath.Join(town, ".runtime", "metrics", "snapshots.jsonl"),
		`{"v":1,"ts":"2026-10-24T10:00:00Z","placement":null,"errors":[],"config":{"seat_models":"opus"},"host":{"cpu_idle_pct":41.5},"queue":{"open":3},"resources":{"res_ci_ci-engine_cpu_max":1.5},"attention":{"open_bd_slow":2}}
`)
	env, _ := analysisEnv(t, town, dayDir, nil)
	res, err := RunAnalysis(context.Background(), env, analysisOptions(town))
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want a run", res, err)
	}
	return res.Dir
}

// NarrowColumns drops the wide-family columns and leaves its inputs unchanged.
func TestNarrowColumnsDropsTheWideSnapshotFamilies(t *testing.T) {
	t.Parallel()
	header := []string{"bead", "snap_resources_res_ci_ci-engine_cpu_max", "snap_queue_ready", "snap_attention_open_bd_slow"}
	row := Row{"bead": "gt-1", "snap_resources_res_ci_ci-engine_cpu_max": "0.5", "snap_queue_ready": "3", "snap_attention_open_bd_slow": "2"}
	kept, clean := NarrowColumns(header, []Row{row})
	want := Row{"bead": "gt-1", "snap_queue_ready": "3"}
	if !slices.Equal(kept, []string{"bead", "snap_queue_ready"}) || !reflect.DeepEqual(clean[0], want) || len(header) != 4 || len(row) != 4 {
		t.Errorf("NarrowColumns = %v, %v, inputs %v, %v; want the bead and snap_queue_ready kept, inputs unchanged", kept, clean, header, row)
	}
}

// The bead table and the scrubbed landings hold neither wide family.
func TestNarrowPublishedTablesHoldNeitherWideFamily(t *testing.T) {
	t.Parallel()
	dir := runWideSnapshotAnalysis(t)
	for _, name := range []string{beadTableName, landingsScrubbedName} {
		header, _, err := ReadLandings(strings.NewReader(readFile(t, filepath.Join(dir, name))))
		if err != nil || !slices.Contains(header, "snap_queue_open") || !slices.Contains(header, "snap_host_cpu_idle_pct") || slices.ContainsFunc(header, WideSnapshotColumn) {
			t.Errorf("%s header = %v, %v; want snap_queue_open and snap_host_cpu_idle_pct, no wide snapshot column", name, header, err)
		}
	}
}

// landings.joined.csv from the same run keeps both wide families whole.
func TestNarrowJoinedLandingsKeepBothWideFamilies(t *testing.T) {
	t.Parallel()
	dir := runWideSnapshotAnalysis(t)
	header, _, err := ReadLandings(strings.NewReader(readFile(t, filepath.Join(dir, joinedName))))
	if err != nil || !slices.Contains(header, "snap_resources_res_ci_ci-engine_cpu_max") || !slices.Contains(header, "snap_attention_open_bd_slow") {
		t.Errorf("%s header = %v, %v; want both wide families kept", joinedName, header, err)
	}
}

// Both tables blocked: each is one report line naming it, and the stamp still publishes.
func TestNarrowFailedPublishIsOneReportLineAndKeepsTheStamp(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	var reported []string
	opts := analysisOptions(town)
	opts.Reportf = func(format string, args ...any) { reported = append(reported, fmt.Sprintf(format, args...)) }
	dir := filepath.Join(town, ".runtime", "metrics", analysisDirName)
	for _, name := range []string{beadTableName, landingsScrubbedName} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env, _ := analysisEnv(t, town, dayDir, nil)
	if res, err := RunAnalysis(context.Background(), env, opts); err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v; want the run to publish", res, err)
	}
	if _, err := os.Stat(filepath.Join(dir, stampName)); err != nil {
		t.Errorf("stamp: %v; a failed table must not cost it", err)
	}
	for _, name := range []string{beadTableName, landingsScrubbedName} {
		if n := strings.Count(strings.Join(reported, "\n"), name+" not published"); n != 1 {
			t.Errorf("report = %q, want one line naming %s", reported, name)
		}
	}
}

// A failed bead-change table costs that file and nothing else: the panel, the
// landings and the stamp still publish, a stale table is removed, and the run
// reports one line that names the failure.
func TestRunAnalysisLoaderFailureKeepsTheOtherOutputs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		archive func(t *testing.T) func() (string, error)
		want    string
	}{
		{
			name: "unreadable config",
			archive: func(*testing.T) func() (string, error) {
				return func() (string, error) { return "", errors.New("daemon config unreadable") }
			},
			want: "daemon config unreadable",
		},
		{
			name: "archive off",
			archive: func(*testing.T) func() (string, error) {
				return archiveResolver("")
			},
			want: "history archive is off",
		},
		{
			name: "unwired resolver",
			archive: func(*testing.T) func() (string, error) {
				return nil
			},
			want: "ArchiveDir is unset",
		},
		{
			name: "unreadable archive file",
			archive: func(t *testing.T) func() (string, error) {
				return archiveResolver(archiveDirWith(t, map[string][]byte{
					"events-gastown-20261102.csv.gz": []byte("not gzip"),
				}))
			},
			want: "not read in full",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, dayDir := analysisTown(t)
			opts := analysisOptions(town)
			opts.ArchiveDir = tc.archive(t)
			var reported []string
			opts.Reportf = func(format string, args ...any) {
				reported = append(reported, fmt.Sprintf(format, args...))
			}
			dir := filepath.Join(town, ".runtime", "metrics", analysisDirName)
			writeTownFile(t, filepath.Join(dir, beadChangesName), "stale\n")
			env, _ := analysisEnv(t, town, dayDir, nil)

			res, err := RunAnalysis(context.Background(), env, opts)
			if err != nil || !res.Ran {
				t.Fatalf("RunAnalysis = %+v, %v; want the run to publish", res, err)
			}
			for _, name := range []string{panelName, joinedName, stampName} {
				if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
					t.Errorf("%s: %v; a bead-change failure must not cost it", name, err)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, beadChangesName)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("bead-changes.csv: %v, want the stale table removed", err)
			}
			report := strings.Join(reported, "\n")
			if !strings.Contains(report, "bead-changes.csv not published") || !strings.Contains(report, tc.want) {
				t.Errorf("report = %q, want one line naming the bead-change failure %q", report, tc.want)
			}
		})
	}
}

// A table the run cannot publish, because its directory does not exist, is an
// error from the publish step, not a table that reads as written.
func TestRunAnalysisPublishBeadChangesReportsATableThatCannotBePublished(t *testing.T) {
	t.Parallel()
	archive := archiveDirWith(t, map[string][]byte{
		"events-gastown-20261102.csv.gz": eventsArchive(t, [][]string{
			archiveRowWithID("1", "gt-1", "created", "alice", "", `{"title":"t"}`, "2026-10-01T00:00:00Z"),
		}),
	})
	missing := filepath.Join(t.TempDir(), analysisDirName)
	rows, dropped, loadErr := loadBeadChanges(AnalysisOptions{ArchiveDir: archiveResolver(archive)}.withDefaults())
	if _, err := publishBeadChanges(missing, rows, &dropped, loadErr); err == nil {
		t.Fatal("a table published into a directory that does not exist, want the publish failure")
	}
}

// A stale table that cannot be removed is named in the error with the reason the
// table was not written, so neither failure hides the other. A non-empty
// directory in the table's place cannot be removed.
func TestRunAnalysisPublishBeadChangesNamesAStaleTableItCannotRemove(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, beadChangesName, "held"), 0o755); err != nil {
		t.Fatal(err)
	}
	rows, dropped, loadErr := loadBeadChanges(AnalysisOptions{ArchiveDir: archiveResolver("")}.withDefaults())
	_, err := publishBeadChanges(dir, rows, &dropped, loadErr)
	if err == nil || !strings.Contains(err.Error(), "history archive is off") || !strings.Contains(err.Error(), "could not be removed") {
		t.Fatalf("err = %v, want the archive-off reason and the removal failure", err)
	}
}

// callWith is the first recorded call whose argv[0] is name.
func callWith(calls []recordedCall, name string) *recordedCall {
	for i, call := range calls {
		if call.argv[0] == name {
			return &calls[i]
		}
	}
	return nil
}

// indexOf is the index of the first call whose argv names arg, or -1.
func indexOf(calls []recordedCall, arg string) int {
	for i, call := range calls {
		if hasArg(call.argv, arg) {
			return i
		}
	}
	return -1
}

func TestAnalyseFailedStepKeepsTheOldPanelAndStamp(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		fail        string // the argv[0] or argv[1] the fake host refuses
		failExtract bool   // the extract seam refuses
		boxSearch   bool   // the row expects the mango build, so the box search is on
		detail      string
	}{
		{"a mango build that cannot find go", "go", false, true, "mango build"},
		{"a mango build that fails", "build-fails", false, true, "mango build"},
		{"an extract that fails", "", true, false, "extract"},
		{"an archive that fails", "archive-fails", false, true, "mango archive"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, dayDir := analysisTown(t)
			dir := filepath.Join(town, ".runtime", "metrics", analysisDirName)
			writeTownFile(t, filepath.Join(dir, panelName), "old panel")
			oldStamp := analyseNow.Add(-25 * time.Hour).Format(time.RFC3339)
			writeTownFile(t, filepath.Join(dir, stampName), oldStamp+"\n")
			answer := analysisAnswer(t, dayDir)
			env, _ := analysisEnv(t, town, dayDir, func(c recordedCall) ([]byte, error) {
				switch {
				case tc.fail == c.argv[0]:
					return nil, errors.New("no such command")
				case tc.fail == "build-fails" && c.argv[0] == "go":
					return nil, errors.New("compile error")
				case tc.fail == "archive-fails" && hasArg(c.argv, "archive"):
					return nil, errors.New("bad object")
				}
				return answer(c)
			})

			opts := analysisOptions(town)
			opts.BoxSearch = tc.boxSearch
			if tc.failExtract {
				opts.Extract = func(context.Context, string, string) (string, error) {
					return "", errors.New("no such extract")
				}
			}
			_, err := RunAnalysis(context.Background(), env, opts)
			if err == nil {
				t.Fatal("RunAnalysis returned no error for a step that failed")
			}
			if !strings.Contains(err.Error(), tc.detail) {
				t.Errorf("error = %q, want it to name %q", err, tc.detail)
			}
			if got, err := os.ReadFile(filepath.Join(dir, panelName)); err != nil || string(got) != "old panel" {
				t.Errorf("panel.json = %q, %v, want the old panel untouched", got, err)
			}
			if got, err := os.ReadFile(filepath.Join(dir, stampName)); err != nil || strings.TrimSpace(string(got)) != oldStamp {
				t.Errorf("stamp = %q, %v, want the old stamp %s, so the next run retries", got, err, oldStamp)
			}
			if tc.detail == "mango build" || tc.detail == "mango archive" {
				shaPath := filepath.Join(filepath.Dir(analysisOptions(town).MangoBin), mangoShaName)
				if _, err := os.Stat(shaPath); err == nil {
					t.Errorf("mango.sha was written by a run whose build did not finish, so the next run would skip the rebuild")
				}
			}
		})
	}
}

// TestAnalyseWithoutRunEnvIsAnError pins the seam the extract depends on: a
// run with no way to pass TOWN_METRICS_TOWN must stop, not run the extract in
// whatever environment it happens to inherit and read another town.
func TestAnalyseWithoutRunEnvIsAnError(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	env, calls := analysisEnv(t, town, dayDir, nil)
	env.RunEnv = nil

	_, err := RunAnalysis(context.Background(), env, analysisOptions(town))
	if err == nil {
		t.Fatal("RunAnalysis ran with no environment seam for the extract")
	}
	if !strings.Contains(err.Error(), "RunEnv") {
		t.Errorf("error = %q, want it to name the missing seam", err)
	}
	if len(*calls) != 0 {
		t.Errorf("the run gave %d commands no environment rather than stopping: %v", len(*calls), *calls)
	}
}

// TestRunEnvNeedsItsSeam is the guard on the helper itself: a nil RunEnv is an
// error that names the seam and the command, not a command that silently did
// not run.
func TestRunEnvNeedsItsSeam(t *testing.T) {
	t.Parallel()
	_, err := runEnv(context.Background(), Env{}, []string{"git", "rev-parse", "origin/main"})
	if err == nil {
		t.Fatal("runEnv returned no error with no RunEnv seam")
	}
	for _, name := range []string{"RunEnv", "git"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error = %q, want it to name %s", err, name)
		}
	}
}

func TestAnalyseRebuildsMangoOnlyWhenItsHeadMoved(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		recorded  string
		binary    bool
		wantBuild bool
	}{
		{"the recorded head is current", analysisHead, true, false},
		{"the head moved", "fedcba9876543210fedcba9876543210fedcba98", true, true},
		{"no build was recorded", "", true, true},
		{"the sha names a binary that is gone", analysisHead, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, dayDir := analysisTown(t)
			opts := analysisOptions(town)
			// Every row expects the rebuild decision, so the box search is on.
			opts.BoxSearch = true
			writeTownFile(t, filepath.Join(filepath.Dir(opts.MangoBin), mangoShaName), tc.recorded+"\n")
			writeTownFile(t, opts.MangoBin, "binary\n")
			if !tc.binary {
				if err := os.Remove(opts.MangoBin); err != nil {
					t.Fatal(err)
				}
			}
			env, calls := analysisEnv(t, town, dayDir, nil)

			if _, err := RunAnalysis(context.Background(), env, opts); err != nil {
				t.Fatalf("RunAnalysis: %v", err)
			}
			if got := indexOf(*calls, "archive") >= 0; got != tc.wantBuild {
				t.Fatalf("archive ran = %v, want %v (calls: %v)", got, tc.wantBuild, *calls)
			}
			sha, err := os.ReadFile(filepath.Join(filepath.Dir(opts.MangoBin), mangoShaName))
			if err != nil {
				t.Fatalf("mango.sha: %v", err)
			}
			if got := strings.TrimSpace(string(sha)); got != analysisHead {
				t.Errorf("mango.sha = %q, want the head %s the analysis ran against", got, analysisHead)
			}
		})
	}
}

// TestAnalysisBoxSearchBuild holds the box search option to the work it gates:
// with it off the run records no git archive and no go build, and with it on it
// records both.
func TestAnalysisBoxSearchBuild(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		boxSearch bool
		wantBuild bool
	}{
		{"the box search off: no archive and no go build", false, false},
		{"the box search on: the archive and the go build", true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, dayDir := analysisTown(t)
			opts := analysisOptions(town)
			opts.BoxSearch = tc.boxSearch
			env, calls := analysisEnv(t, town, dayDir, nil)

			res, err := RunAnalysis(context.Background(), env, opts)
			if err != nil {
				t.Fatalf("RunAnalysis: %v", err)
			}
			if !res.Ran {
				t.Fatal("RunAnalysis was not due on a town with no stamp")
			}
			archived := indexOf(*calls, "archive") >= 0
			built := callWith(*calls, "go") != nil
			if archived != tc.wantBuild || built != tc.wantBuild {
				t.Fatalf("git archive ran = %v, go build ran = %v, want both %v (calls: %v)", archived, built, tc.wantBuild, *calls)
			}
			if !tc.wantBuild {
				return
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(opts.MangoBin), mangoShaName)); err != nil {
				t.Errorf("mango.sha after the build: %v", err)
			}
		})
	}
}

// TestAnalysisBoxSearchTargets holds the box search option to the mango stage:
// with it off the run records no ingest or explore command and the published
// panel's targets is an empty list, and with it on the stage runs both over the
// targets.
func TestAnalysisBoxSearchTargets(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		boxSearch bool
		wantRun   bool
	}{
		{"the box search off: no ingest or explore, and no targets", false, false},
		{"the box search on: the ingest and explore commands run", true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, dayDir := analysisTown(t)
			opts := analysisOptions(town)
			opts.BoxSearch = tc.boxSearch
			env, calls := analysisEnv(t, town, dayDir, nil)

			res, err := RunAnalysis(context.Background(), env, opts)
			if err != nil {
				t.Fatalf("RunAnalysis: %v", err)
			}
			if !res.Ran {
				t.Fatal("RunAnalysis was not due on a town with no stamp")
			}
			ingested := indexOf(*calls, "ingest") >= 0
			explored := indexOf(*calls, "explore") >= 0
			if ingested != tc.wantRun || explored != tc.wantRun {
				t.Fatalf("mango ingest ran = %v, explore ran = %v, want both %v (calls: %v)", ingested, explored, tc.wantRun, *calls)
			}
			raw, err := os.ReadFile(filepath.Join(res.Dir, panelName))
			if err != nil {
				t.Fatalf("panel.json: %v", err)
			}
			var published Panel
			if err := json.Unmarshal(raw, &published); err != nil {
				t.Fatalf("panel.json does not parse: %v", err)
			}
			if tc.wantRun {
				if len(published.Targets) != len(mangoTargets) {
					t.Errorf("panel.json targets = %d rows, want every target: %d", len(published.Targets), len(mangoTargets))
				}
				return
			}
			if !bytes.Contains(raw, []byte(`"targets": []`)) {
				t.Errorf("panel.json = %s, want targets written as an empty list", raw)
			}
			if published.Targets == nil || len(published.Targets) != 0 {
				t.Errorf("panel.json targets = %+v, want an empty list", published.Targets)
			}
		})
	}
}

// analysisPartialWeekStart is the Monday of the week analyseNow is inside: its
// seventh day is 2026-10-26, past the clock, so a landing in it makes the week
// partial.
var analysisPartialWeekStart = time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC)

// analysisPartialWeekLandings is how many landings the partial week holds: above
// the weekly thin cut of ten, so the trend keeps the week rather than dropping
// it.
const analysisPartialWeekLandings = 12

// analysisTownWithPartialWeek is analysisTown whose extract also holds the week
// analyseNow is inside, so the trend panelWeekly builds has a week still being
// counted beside the fixture's complete ones.
func analysisTownWithPartialWeek(t *testing.T) (town, dayDir string) {
	t.Helper()
	town, dayDir = analysisTown(t)
	header, rows := analysisLandings()
	for n := 0; n < analysisPartialWeekLandings; n++ {
		row := make(Row, len(landingColumns))
		for _, name := range landingColumns {
			row[name] = ""
		}
		i := len(rows)
		row["bead"] = fmt.Sprintf("gt-p%03d", i)
		row["rig"] = "gastown"
		row["landed_at"] = analysisPartialWeekStart.Add(time.Duration(n) * time.Hour).Format(time.RFC3339)
		row["week"] = analysisPartialWeekStart.Format(time.DateOnly)
		row["route"] = "om"
		row["om_verdict"] = "approve"
		row["gate_result"] = "pass"
		row["model"] = "opus"
		row["dominant_model"] = "opus"
		row["type"] = "task"
		row["priority"] = "2"
		row["lines_total"] = "100"
		row["attempts"] = "1"
		row["unreadable"] = "0"
		row["rejected_before_landing"] = "0"
		row["manual_rescue"] = "0"
		row["reached_overrun_stop"] = "0"
		if n%2 == 0 {
			row["rejected_before_landing"] = "1"
		}
		rows = append(rows, row)
	}
	var csv bytes.Buffer
	if err := WriteLandings(&csv, header, rows); err != nil {
		t.Fatal(err)
	}
	writeTownFile(t, filepath.Join(dayDir, landingsName), csv.String())
	return town, dayDir
}

// TestAnalysisBoxSearchOffPublishesThePanel holds the panel's own contents to
// the box search being off: with no mango command running, the published panel
// still carries the weekly trend with its partial flag, the five estimate bands
// and the two runtime-era marks, because those come from the join and the cuts
// rather than from the box search.
func TestAnalysisBoxSearchOffPublishesThePanel(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTownWithPartialWeek(t)
	opts := analysisOptions(town)
	opts.BoxSearch = false
	env, calls := analysisEnv(t, town, dayDir, nil)

	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	if !res.Ran {
		t.Fatal("RunAnalysis was not due on a town with no stamp")
	}
	for _, call := range *calls {
		if call.argv[0] == opts.MangoBin {
			t.Errorf("mango ran with the box search off: %v", call.argv)
		}
	}
	raw, err := os.ReadFile(filepath.Join(res.Dir, panelName))
	if err != nil {
		t.Fatalf("panel.json: %v", err)
	}
	var published Panel
	if err := json.Unmarshal(raw, &published); err != nil {
		t.Fatalf("panel.json does not parse: %v", err)
	}
	// The trend holds the fixture's three complete weeks and the week the clock
	// is still inside, which is the only one marked partial.
	wantWeeks := []string{
		"2026-09-14", "2026-09-21", "2026-09-28", analysisPartialWeekStart.Format(time.DateOnly),
	}
	var weeks []string
	for _, week := range published.Weekly {
		weeks = append(weeks, week.Week)
		wantPartial := week.Week == analysisPartialWeekStart.Format(time.DateOnly)
		if week.Partial != wantPartial {
			t.Errorf("week %q partial = %v, want %v", week.Week, week.Partial, wantPartial)
		}
		if wantPartial && week.Landings != analysisPartialWeekLandings {
			t.Errorf("partial week landings = %d, want the %d the extract wrote", week.Landings, analysisPartialWeekLandings)
		}
	}
	if !reflect.DeepEqual(weeks, wantWeeks) {
		t.Errorf("panel.json weekly = %v, want the complete weeks and the partial one, oldest first: %v", weeks, wantWeeks)
	}
	// The five bands publish narrowest first. The fixture's landings carry no
	// sp_minutes, so each band holds no landings and the list is still five long.
	var bandNames []string
	for _, band := range published.EstimateBands {
		bandNames = append(bandNames, band.Band)
	}
	if !reflect.DeepEqual(bandNames, estimateBandNames) {
		t.Errorf("panel.json estimate_bands = %v, want the five bands %v", bandNames, estimateBandNames)
	}
	// The marks come from the era cuts, not the join, so they publish with the
	// box search off. The fixture town has no regime log, so the backfill
	// constants name both cuts.
	wantMarks := []PanelEvent{
		{Date: regimeSandboxMoveAt.Format(regimeEventsDateLayout), What: "runtime era: sandbox"},
		{Date: regimePodMoveAt.Format(regimeEventsDateLayout), What: "runtime era: pod"},
	}
	if !reflect.DeepEqual(published.EraMarks, wantMarks) {
		t.Errorf("panel.json era_marks = %+v, want the two cuts as marks: %+v", published.EraMarks, wantMarks)
	}
}

// TestAnalysisBoxSearchOffPublishesTheCSV holds the joined landings table to
// the box search being off: the run publishes landings.joined.csv with one row
// per fixture landing, in the extract's order and carrying the extract's cells,
// because the join is not part of the mango stage. The stamp-written-last rule
// is held by TestAnalyseFailedStepKeepsTheOldPanelAndStamp.
func TestAnalysisBoxSearchOffPublishesTheCSV(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTownWithPartialWeek(t)
	opts := analysisOptions(town)
	opts.BoxSearch = false
	env, _ := analysisEnv(t, town, dayDir, nil)

	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	if !res.Ran {
		t.Fatal("RunAnalysis was not due on a town with no stamp")
	}
	extract, err := os.Open(filepath.Join(dayDir, landingsName))
	if err != nil {
		t.Fatalf("the extract's landings: %v", err)
	}
	defer extract.Close()
	extractHeader, extractRows, err := ReadLandings(extract)
	if err != nil {
		t.Fatalf("the extract's landings: %v", err)
	}
	joinedFile, err := os.Open(filepath.Join(res.Dir, joinedName))
	if err != nil {
		t.Fatalf("the joined landings: %v", err)
	}
	defer joinedFile.Close()
	_, joinedRows, err := ReadLandings(joinedFile)
	if err != nil {
		t.Fatalf("the joined landings: %v", err)
	}
	if len(joinedRows) != len(extractRows) {
		t.Fatalf("the joined landings hold %d rows, want the extract's %d", len(joinedRows), len(extractRows))
	}
	for i, want := range extractRows {
		for _, column := range extractHeader {
			if got := joinedRows[i][column]; got != want[column] {
				t.Errorf("joined row %d (%s) %s = %q, want the extract's %q", i, want["bead"], column, got, want[column])
			}
		}
	}
}

// TestEnsureMango holds the build to a host with go on PATH. Without go the
// binary at MangoBin is used as it is, and a missing one is an error naming
// its platform path; with go the build writes into that path.
func TestEnsureMango(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		lookPath  func(string) (string, error)
		binary    bool
		wantBuild bool
		wantErr   []string
	}{
		{"no go and the platform binary is present: no build, nil error", noGoOnPath, true, false, nil},
		{"no go and no binary: an error naming the platform path and the daemon image", noGoOnPath, false, false,
			[]string{"linux-arm64/mango", "daemon image"}},
		{"go on PATH and no binary: builds into the platform path", goOnPath, false, true, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, dayDir := analysisTown(t)
			bin := filepath.Join(town, ".runtime", "metrics", "bin", "linux-arm64", "mango")
			opts := analysisOptions(town)
			opts.MangoBin = bin
			opts.LookPath = tc.lookPath
			if tc.binary {
				writeTownFile(t, bin, "binary\n")
			}
			env, calls := analysisEnv(t, town, dayDir, nil)

			err := ensureMango(context.Background(), env, opts.withDefaults())
			if len(tc.wantErr) == 0 && err != nil {
				t.Fatalf("ensureMango: %v", err)
			}
			for _, want := range tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("ensureMango error = %v, want it to name %q", err, want)
				}
			}
			build := callWith(*calls, "go")
			if got := build != nil; got != tc.wantBuild {
				t.Fatalf("go build ran = %v, want %v (calls: %v)", got, tc.wantBuild, *calls)
			}
			if !tc.wantBuild {
				return
			}
			if got := build.argv; len(got) < 6 || got[4] != "-o" || got[5] != bin {
				t.Fatalf("go build argv = %v, want -o %s", got, bin)
			}
			sha, err := os.ReadFile(filepath.Join(filepath.Dir(bin), mangoShaName))
			if err != nil {
				t.Fatalf("mango.sha in the platform directory: %v", err)
			}
			if got := strings.TrimSpace(string(sha)); got != analysisHead {
				t.Errorf("mango.sha = %q, want the head %s", got, analysisHead)
			}
		})
	}
}

// TestEnsureMangoReturnsAStatThatFailsForAnotherReason holds the no-go branch
// to a missing binary: a path that cannot be stat'ed is an error that is not
// the daemon image's, and nothing runs.
func TestEnsureMangoReturnsAStatThatFailsForAnotherReason(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	blocker := filepath.Join(town, "blocker")
	writeTownFile(t, blocker, "not a directory\n")
	opts := analysisOptions(town)
	opts.MangoBin = filepath.Join(blocker, "mango")
	opts.LookPath = noGoOnPath
	env, calls := analysisEnv(t, town, dayDir, nil)

	err := ensureMango(context.Background(), env, opts.withDefaults())
	if err == nil {
		t.Fatal("ensureMango = nil, want the stat error")
	}
	if strings.Contains(err.Error(), "daemon image") {
		t.Errorf("ensureMango error = %v, want the stat error, not the missing-binary one", err)
	}
	if len(*calls) != 0 {
		t.Errorf("ensureMango ran %v, want no command with no go on PATH", *calls)
	}
}

// TestAnalyseBuildsMangoInItsModuleDirectory pins the build's working directory
// and package: mango's go.mod and CLI live under go-api/, so a build at the
// archive root finds no module (gt-m2im9).
func TestAnalyseBuildsMangoInItsModuleDirectory(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		tweak  func(*AnalysisOptions)
		dir    string
		target string
	}{
		{"the defaults", nil, "go-api", "./cmd/mango"},
		{"a set module directory", func(o *AnalysisOptions) { o.BuildModuleDir = "src" }, "src", "./cmd/mango"},
		{"a set target", func(o *AnalysisOptions) { o.BuildTarget = "./cmd/other" }, "go-api", "./cmd/other"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, dayDir := analysisTown(t)
			opts := analysisOptions(town)
			// The test reads the build's argv, so the box search is on.
			opts.BoxSearch = true
			if tc.tweak != nil {
				tc.tweak(&opts)
			}
			env, calls := analysisEnv(t, town, dayDir, nil)

			if _, err := RunAnalysis(context.Background(), env, opts); err != nil {
				t.Fatalf("RunAnalysis: %v", err)
			}
			build := callWith(*calls, "go")
			if build == nil {
				t.Fatalf("the analysis never built mango: %v", *calls)
			}
			got := build.argv
			if len(got) != 7 || got[1] != "build" || got[2] != "-C" || got[4] != "-o" {
				t.Fatalf("mango build argv = %v, want go build -C <dir> -o <bin> <target>", got)
			}
			if dir := filepath.Base(got[3]); dir != tc.dir {
				t.Errorf("go build ran in %q, want the %q module directory below the archive", got[3], tc.dir)
			}
			if got[6] != tc.target {
				t.Errorf("go build target = %q, want %q", got[6], tc.target)
			}
		})
	}
}

func TestAnalyseSkipsTargetsUnderMinimumSupport(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	env, calls := analysisEnv(t, town, dayDir, nil)
	opts := analysisOptions(town)
	// This test expects the mango stage over the targets, so it opts the box
	// search in.
	opts.BoxSearch = true

	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil {
		t.Fatalf("RunAnalysis: %v", err)
	}
	mangoTargetsRun := map[string]bool{}
	for _, call := range *calls {
		if i := indexOfCallArg(call, "--target"); i >= 0 {
			mangoTargetsRun[call.argv[i+1]] = true
		}
	}
	if !mangoTargetsRun["rejected_before_landing"] {
		t.Errorf("mango did not run for the target with 30 training positives: %v", *calls)
	}
	for _, target := range []string{"manual_rescue", "reached_overrun_stop"} {
		if mangoTargetsRun[target] {
			t.Errorf("mango ran for %s, which the training split has too few positives for", target)
		}
	}
	if len(res.Panel.Targets) != len(mangoTargets) {
		t.Errorf("the panel lists %d targets, want every target, run or skipped", len(res.Panel.Targets))
	}
}

// indexOfCallArg is the index of arg in call.argv, or -1.
func indexOfCallArg(call recordedCall, arg string) int {
	for i, a := range call.argv {
		if a == arg {
			return i
		}
	}
	return -1
}

func TestReadSnapshotsSkipsOnlyAnUnfinishedLastLine(t *testing.T) {
	t.Parallel()
	record := `{"v":1,"ts":"2026-10-24T10:00:00Z","placement":null,"errors":[],"queue":{"open":3}}`
	tests := []struct {
		name    string
		log     string
		want    int
		wantErr bool
	}{
		{"two records and a final newline", record + "\n" + record + "\n", 2, false},
		{"a last line an append is still writing", record + "\n" + `{"v":1,"ts":"20`, 1, false},
		{"no trailing newline, whole record", record, 1, false},
		{"a blank line names no record", "\n" + record + "\n\n", 1, false},
		{"an empty log", "", 0, false},
		{"a broken line before the end is an error", record + "\nnot json\n" + record + "\n", 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ReadSnapshots(strings.NewReader(tc.log))
			if (err != nil) != tc.wantErr {
				t.Fatalf("ReadSnapshots error = %v, want error = %v", err, tc.wantErr)
			}
			if len(got) != tc.want {
				t.Fatalf("ReadSnapshots read %d records, want %d", len(got), tc.want)
			}
		})
	}
}

func TestExtractTarRefusesAnEntryOutsideItsDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	data := tarOf(t, map[string]string{"../escaped.go": "package main\n"})
	if err := extractTar(dir, data); err == nil {
		t.Fatal("extractTar wrote an entry outside its directory")
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "escaped.go")); err == nil {
		t.Fatal("the escaping file was written")
	}
}

// reusableNow is a fixed local time, so its day is 2026-11-24 on any host zone.
var reusableNow = time.Date(2026, 11, 24, 18, 55, 0, 0, time.Local)

// TestReusableExtract holds which day directories reusableExtract accepts. The
// day is the local date of now, named the way the in-process extract names it.
func TestReusableExtract(t *testing.T) {
	t.Parallel()
	today := reusableNow.Format(time.DateOnly)
	yesterday := reusableNow.AddDate(0, 0, -1).Format(time.DateOnly)
	weekly := reusableWeeklyCSV(t)
	complete := map[string]string{footerName: `{"rows_read":{"ledger":2}}`, weeklyName: weekly}
	cases := []struct {
		name string
		// dated is the day directory the case writes, and files what it writes
		// there. A nil files map writes nothing, so the day has no directory.
		dated  string
		files  map[string]string
		wantOK bool
	}{
		{name: "a day's complete extract is reused", dated: today, files: complete, wantOK: true},
		{name: "no directory for the day", dated: today},
		{
			name:  "data files without a footer",
			dated: today,
			files: map[string]string{weeklyName: weekly, landingsName: "week\n"},
		},
		{
			name:  "a footer that does not parse",
			dated: today,
			files: map[string]string{footerName: `{"rows_read":`, weeklyName: weekly},
		},
		{
			name:  "a readable footer with no weekly.csv",
			dated: today,
			files: map[string]string{footerName: `{"rows_read":{"ledger":2}}`},
		},
		{name: "yesterday's extract is not today's", dated: yesterday, files: complete},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			metricsDir := t.TempDir()
			for name, body := range tc.files {
				writeTownFile(t, filepath.Join(metricsDir, tc.dated, name), body)
			}
			got, ok := reusableExtract(Env{ReadFile: os.ReadFile}, metricsDir, reusableNow)
			if ok != tc.wantOK {
				t.Fatalf("reusableExtract ok = %v, want %v", ok, tc.wantOK)
			}
			want := ""
			if tc.wantOK {
				want = filepath.Join(metricsDir, today)
			}
			if got != want {
				t.Errorf("reusableExtract dir = %q, want %q", got, want)
			}
		})
	}
}

// reusableWeeklyCSV is a weekly.csv that LoadResult reads, so the cases differ
// only in their footer and their other files.
func reusableWeeklyCSV(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	if err := WriteCSV(&buf, []Row{loadResultRow(t, loadResultWeekly())}, WeeklyColumns); err != nil {
		t.Fatalf("WriteCSV: %v", err)
	}
	return buf.String()
}

// TestAnalysisReusesTheDaysExtract holds that RunAnalysis reuses the local day's
// complete extract and calls the extract seam only when the day has none. An hour
// that timed out after the extract finished costs the next hour the analysis
// steps alone.
func TestAnalysisReusesTheDaysExtract(t *testing.T) {
	t.Parallel()
	today := analyseNow.Local().Format(time.DateOnly)
	cases := []struct {
		name string
		// dirExists writes the day's landings and sidecar into the day's directory,
		// as an extract that timed out leaves them. footer adds the footer and
		// weekly.csv that mark the extract complete.
		dirExists bool
		footer    bool
		// reuse is whether the run reports reusing the day's directory, and so
		// whether the extract seam is not called.
		reuse bool
	}{
		{name: "a complete day's extract is reused", dirExists: true, footer: true, reuse: true},
		{name: "no directory for the day"},
		{name: "a day's directory with no footer", dirExists: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			town, dayDir := analysisTown(t)
			todayDir := filepath.Join(town, ".runtime", "metrics", today)
			if tc.dirExists {
				for _, name := range []string{landingsName, sidecarName} {
					body, err := os.ReadFile(filepath.Join(dayDir, name))
					if err != nil {
						t.Fatal(err)
					}
					writeTownFile(t, filepath.Join(todayDir, name), string(body))
				}
			}
			if tc.footer {
				writeTownFile(t, filepath.Join(todayDir, footerName), `{"rows_read":{"ledger":2}}`)
				writeTownFile(t, filepath.Join(todayDir, weeklyName), reusableWeeklyCSV(t))
			}
			opts := analysisOptions(town)
			var extracts []extractCall
			opts.Extract = analysisExtract(dayDir, &extracts)
			var reported []string
			opts.Reportf = func(format string, args ...any) {
				reported = append(reported, fmt.Sprintf(format, args...))
			}
			env, _ := analysisEnv(t, town, dayDir, nil)

			res, err := RunAnalysis(context.Background(), env, opts)
			if err != nil {
				t.Fatalf("RunAnalysis: %v", err)
			}
			if !res.Ran {
				t.Fatal("RunAnalysis was not due on a town with no stamp")
			}
			wantCalls, wantDir := 1, dayDir
			if tc.reuse {
				wantCalls, wantDir = 0, todayDir
			}
			if len(extracts) != wantCalls {
				t.Errorf("extract seam called %d times, want %d", len(extracts), wantCalls)
			}
			if res.DayDir != wantDir {
				t.Errorf("DayDir = %q, want %q", res.DayDir, wantDir)
			}
			wantLine := "analyse: reusing today's extract in " + todayDir
			reusedLine := false
			for _, line := range reported {
				reusedLine = reusedLine || line == wantLine
			}
			if reusedLine != tc.reuse {
				t.Errorf("report names the reused extract = %v, want %v (report: %q)", reusedLine, tc.reuse, reported)
			}
			if _, err := os.Stat(filepath.Join(res.Dir, panelName)); err != nil {
				t.Errorf("panel.json was not published: %v", err)
			}
			stamp, err := os.ReadFile(filepath.Join(res.Dir, stampName))
			if err != nil {
				t.Fatalf("stamp: %v", err)
			}
			if got, want := string(stamp), analyseNow.UTC().Format(time.RFC3339)+"\n"; got != want {
				t.Errorf("stamp = %q, want %q", got, want)
			}
		})
	}
}

// analysisAdvancingClock is the analysis's injected clock for a phase-timing
// test: each read returns the clock and moves it on by step, so a phase's two
// reads differ by step and every phase reports step. A phase that reads the
// clock once more than the design does reports a different duration, so the
// test pins the boundaries and not only the presence of a line.
func analysisAdvancingClock(start time.Time, step time.Duration) func() time.Time {
	at := start
	return func() time.Time {
		read := at
		at = at.Add(step)
		return read
	}
}

// Each phase of the daily analysis reports how long it took on the injected
// clock, in the order the phases run, so a slow hour names the phase that spent
// its time (gt-a8jgci).
func TestAnalysisPhaseTimes(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	env, _ := analysisEnv(t, town, dayDir, nil)
	const step = 90 * time.Second
	env.Now = analysisAdvancingClock(analyseNow, step)
	opts := analysisOptions(town)
	// An empty archive keeps the bead-change table a silent success, and an
	// empty corpus list leaves the corpus tables out, so the reports are the
	// phases' own lines and nothing else.
	opts.ArchiveDir = archiveResolver(archiveDirWith(t, nil))
	opts.CorpusPublishers = func() []corpusPublisher { return nil }
	var reports []string
	opts.Reportf = func(format string, args ...any) {
		reports = append(reports, fmt.Sprintf(format, args...))
	}

	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil || !res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v, want a due run", res, err)
	}
	want := []string{
		"analyse: extract took 1m30s",
		"analyse: join took 1m30s",
		"analyse: targets took 1m30s",
		"analyse: publish took 1m30s",
	}
	if !reflect.DeepEqual(reports, want) {
		t.Fatalf("report lines = %q, want the four phases in order, each the clock's step: %q", reports, want)
	}
}

// A phase that fails still reports its own duration, and the phases after it
// report nothing because the run stops there (gt-a8jgci).
func TestAnalysisPhaseTimesAFailedPhaseStillReports(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	env, _ := analysisEnv(t, town, dayDir, nil)
	const step = 90 * time.Second
	env.Now = analysisAdvancingClock(analyseNow, step)
	opts := analysisOptions(town)
	opts.Extract = func(context.Context, string, string) (string, error) {
		return "", errors.New("extract broke")
	}
	var reports []string
	opts.Reportf = func(format string, args ...any) {
		reports = append(reports, fmt.Sprintf(format, args...))
	}

	if _, err := RunAnalysis(context.Background(), env, opts); err == nil {
		t.Fatal("RunAnalysis with a failing extract returned no error")
	}
	want := []string{"analyse: extract took 1m30s"}
	if !reflect.DeepEqual(reports, want) {
		t.Fatalf("report lines = %q, want the failed extract's own line and no later phase: %q", reports, want)
	}
}

// A run that is not due runs no phase, so it reports no phase line (gt-a8jgci).
func TestAnalysisPhaseTimesNotDueReportsNone(t *testing.T) {
	t.Parallel()
	town, dayDir := analysisTown(t)
	writeTownFile(t, filepath.Join(town, ".runtime", "metrics", analysisDirName, stampName), analyseNow.Add(-time.Minute).Format(time.RFC3339)+"\n")
	env, _ := analysisEnv(t, town, dayDir, nil)
	opts := analysisOptions(town)
	var reports []string
	opts.Reportf = func(format string, args ...any) {
		reports = append(reports, fmt.Sprintf(format, args...))
	}

	res, err := RunAnalysis(context.Background(), env, opts)
	if err != nil || res.Ran {
		t.Fatalf("RunAnalysis = %+v, %v, want a run that is not due", res, err)
	}
	if len(reports) != 0 {
		t.Fatalf("report lines = %q, want none on a run that is not due", reports)
	}
}
