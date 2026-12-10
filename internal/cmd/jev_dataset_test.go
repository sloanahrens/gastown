package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/jev/dataset"
	"github.com/steveyegge/gastown/internal/jev/scorecard"
)

// The command writes the CSV and the dict over a fixture town, one row per
// labeled answer to the question and nothing for the unlabeled item or the
// line that did not parse.
func TestJevDatasetCommand(t *testing.T) {
	t.Parallel()
	if found, _, err := jevCmd.Find([]string{"dataset"}); err != nil || found.Name() != "dataset" {
		t.Fatalf("gt jev does not offer dataset: %v", err)
	}
	town := t.TempDir()
	writeScorecardFixture(t, town)
	out := filepath.Join(town, "dataset")
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)

	var stdout bytes.Buffer
	if err := jevDatasetWithFlags(context.Background(), &stdout, town, scorecard.FixtureBattery, "needs", "", out, now); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(out, "fixture.needs.csv"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	wantHeader := "row_id,day,hour,dow,model,answer,answer_band,confidence,label,label_rule,label_source,ans_route,ans_urgency"
	if lines[0] != wantHeader {
		t.Errorf("header = %q, want %q", lines[0], wantHeader)
	}
	if len(lines) != 4 {
		t.Fatalf("file has %d lines, want a header and 3 labeled rows:\n%s", len(lines), data)
	}
	for _, line := range lines[1:] {
		cells := strings.Split(line, ",")
		if label := cells[8]; label != "true" && label != "false" {
			t.Errorf("row %q has label %q, want true or false", line, label)
		}
	}
	if !strings.Contains(stdout.String(), filepath.Join(out, "fixture.needs.csv")) {
		t.Errorf("output %q does not name the CSV it wrote", stdout.String())
	}

	dict, err := os.ReadFile(filepath.Join(out, "fixture.needs.dict.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# fixture.needs\n", "Rows: 3\n", "Date range: 2026-10-18\n"} {
		if !strings.Contains(string(dict), want) {
			t.Errorf("dict does not hold %q:\n%s", want, dict)
		}
	}
}

// Without --out the files land in the town's jev-dataset runtime directory.
func TestJevDatasetCommandDefaultDir(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeScorecardFixture(t, town)

	var stdout bytes.Buffer
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	if err := jevDatasetWithFlags(context.Background(), &stdout, town, scorecard.FixtureBattery, "route", "", "", now); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fixture.route.csv", "fixture.route.dict.md"} {
		if _, err := os.Stat(filepath.Join(town, ".runtime", "jev-dataset", name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A question with no labeled answer is an error that names the questions the
// log does answer, and nothing is written.
func TestJevDatasetCommandUnknownQuestion(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeScorecardFixture(t, town)
	out := filepath.Join(town, "dataset")
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)

	var stdout bytes.Buffer
	err := jevDatasetWithFlags(context.Background(), &stdout, town, scorecard.FixtureBattery, "nope", "", out, now)
	if err == nil {
		t.Fatal("a question with no rows exported cleanly")
	}
	if !strings.Contains(err.Error(), "needs, route, urgency") {
		t.Errorf("error %q does not name the questions the log answers", err)
	}
	if _, statErr := os.Stat(filepath.Join(out, "fixture.nope.csv")); statErr == nil {
		t.Error("the refused export wrote a file")
	}
}

// The all-questions export writes every question the fixture battery answers,
// and a battery that is not registered is one failure that names it, while the
// fixture battery still exports.
func TestExportAllJevDatasetsContinuesPastAFailedBattery(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeScorecardFixture(t, town)
	out := filepath.Join(town, "dataset")

	written, failures := exportAllJevDatasets(context.Background(), town, out, []string{scorecard.FixtureBattery, "no-such-battery"}, time.Time{})
	if written == 0 {
		t.Fatal("no dataset was written for the fixture battery")
	}
	if _, err := os.Stat(filepath.Join(out, "fixture.needs.csv")); err != nil {
		t.Errorf("fixture.needs.csv was not written beside the failure: %v", err)
	}
	var named bool
	for _, err := range failures {
		if strings.Contains(err.Error(), "no-such-battery") {
			named = true
		}
		if strings.Contains(err.Error(), "fixture.needs") {
			t.Errorf("fixture.needs failed: %v", err)
		}
	}
	if !named {
		t.Errorf("failures %v do not name no-such-battery", failures)
	}
}

// A question with no labeled rows fails its own pair, and the questions after it
// in name order still export: route has no labels here and sorts between needs
// and urgency, which both have them.
func TestExportAllJevDatasetsGoesPastAFailedQuestion(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	labels := map[string]map[scorecard.QuestionID]bool{
		"fx-1": {"needs": true, "urgency": true},
		"fx-2": {"needs": false, "urgency": false},
		"fx-3": {"needs": false, "urgency": false},
	}
	if err := scorecard.WriteFixture(town, scorecard.FixtureLines, labels); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(town, "dataset")

	written, failures := exportAllJevDatasets(context.Background(), town, out, []string{scorecard.FixtureBattery}, time.Time{})
	if _, err := os.Stat(filepath.Join(out, "fixture.urgency.csv")); err != nil {
		t.Errorf("fixture.urgency.csv was not written after the failed route question: %v", err)
	}
	if written != 2 {
		t.Errorf("written = %d, want 2 (needs and urgency)", written)
	}
	if len(failures) != 1 || !strings.HasPrefix(failures[0].Error(), "fixture.route: ") {
		t.Errorf("failures = %v, want exactly one naming fixture.route", failures)
	}
}

// A battery whose log cannot be read is one failure that names the read, and
// the battery writes nothing: a directory where the log should be fails the
// scan, which is not the same as an empty log.
func TestExportAllJevDatasetsNamesAnUnreadableLog(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.MkdirAll(scorecard.FixtureLogPath(town), 0o700); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(town, "dataset")

	written, failures := exportAllJevDatasets(context.Background(), town, out, []string{scorecard.FixtureBattery}, time.Time{})
	if written != 0 {
		t.Errorf("written = %d for an unreadable log, want 0", written)
	}
	if len(failures) != 1 || !strings.Contains(failures[0].Error(), "reading its log") {
		t.Errorf("failures = %v, want one naming the unreadable log", failures)
	}
}

// A battery whose log is missing has no questions to export, so it is named as
// a failure rather than read as a battery with nothing to write.
func TestExportAllJevDatasetsNamesAMissingLog(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	out := filepath.Join(town, "dataset")

	written, failures := exportAllJevDatasets(context.Background(), town, out, []string{scorecard.FixtureBattery}, time.Time{})
	if written != 0 {
		t.Errorf("written = %d for a battery with no log, want 0", written)
	}
	if len(failures) != 1 || !strings.Contains(failures[0].Error(), "log is missing") {
		t.Errorf("failures = %v, want one naming the missing log", failures)
	}
}

// An unreadable patrol config refuses the hour's refresh with one failure that
// names the config, and writes nothing: it is not read as "no batteries on".
func TestJevDatasetHourRefusesAnUnreadablePatrolConfig(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	cfgPath := daemon.PatrolConfigFile(town)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	written, failures := jevDatasetHour(context.Background(), town)
	if written != 0 {
		t.Errorf("written = %d with an unreadable patrol config, want 0", written)
	}
	if len(failures) != 1 || !strings.Contains(failures[0].Error(), "reading the patrol config") {
		t.Errorf("failures = %v, want one naming the patrol config", failures)
	}
}

// The hour picks its window from the age of the last all-time export: a marker
// younger than a week reads the last 30 days, one older than a week or absent
// reads all time. The log has one answer an hour inside 30 days and one an hour
// past it, so the 30-day read exports the first and the all-time read exports
// both, which pins the window's start. A marker that cannot be read is the zero
// time, so it too reads all time and names itself in the failures rather than
// being skipped silently.
func TestJevDatasetHourWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	lines := []string{
		`{"ts":"` + now.Add(-(30*24*time.Hour - time.Hour)).Format(time.RFC3339) + `","id":"fresh","answers":{"needs":{"noul":0.9}}}`,
		`{"ts":"` + now.Add(-(30*24*time.Hour + time.Hour)).Format(time.RFC3339) + `","id":"stale","answers":{"needs":{"noul":0.2}}}`,
	}
	labels := map[string]map[scorecard.QuestionID]bool{
		"fresh": {"needs": true},
		"stale": {"needs": false},
	}
	tests := []struct {
		name           string
		marker         string // the marker's line; "" writes no marker
		wantRows       int
		wantFailures   int
		wantMarkerPath bool
	}{
		{
			name:     "a marker 2 days old reads the last 30 days",
			marker:   now.Add(-2 * 24 * time.Hour).Format(time.RFC3339),
			wantRows: 1,
		},
		{
			name:     "a marker 8 days old reads all time",
			marker:   now.Add(-8 * 24 * time.Hour).Format(time.RFC3339),
			wantRows: 2,
		},
		{
			name:     "no marker reads all time",
			wantRows: 2,
		},
		{
			name:           "a corrupt marker reads all time and names itself in the failures",
			marker:         "not a time",
			wantRows:       2,
			wantFailures:   1,
			wantMarkerPath: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if err := scorecard.WriteFixture(town, lines, labels); err != nil {
				t.Fatal(err)
			}
			dir := dataset.Dir(town)
			if tt.marker != "" {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatalf("make the dataset directory: %v", err)
				}
				writeJevAllTimeMarkerFile(t, dir, tt.marker+"\n")
			}

			written, failures := jevDatasetHourFor(context.Background(), town, []string{scorecard.FixtureBattery}, func() time.Time { return now })

			if written != 1 {
				t.Errorf("written = %d, want 1 (the needs dataset)", written)
			}
			if len(failures) != tt.wantFailures {
				t.Errorf("failures = %v, want %d", failures, tt.wantFailures)
			}
			markerPath := filepath.Join(dir, jevAllTimeMarkerName)
			var named bool
			for _, err := range failures {
				if strings.Contains(err.Error(), markerPath) {
					named = true
				}
			}
			if named != tt.wantMarkerPath {
				t.Errorf("failures %v name the marker path %s: got %t, want %t", failures, markerPath, named, tt.wantMarkerPath)
			}
			data, err := os.ReadFile(filepath.Join(dir, "fixture.needs.csv"))
			if err != nil {
				t.Fatalf("read the exported CSV: %v", err)
			}
			if rows := strings.Split(strings.TrimSpace(string(data)), "\n")[1:]; len(rows) != tt.wantRows {
				t.Errorf("CSV has %d rows, want %d: the 30-day read keeps only the answer an hour inside the window, all time keeps both:\n%s", len(rows), tt.wantRows, data)
			}
		})
	}
}

// hourMarkerLines and hourMarkerLabels are the fixture log for the marker tests:
// one answer 28 days and 12 hours back, which every window the tests read keeps,
// and one 29 days and 12 hours back, which a window starting 29 days back leaves out.
func hourMarkerLines(now time.Time) []string {
	return []string{
		`{"ts":"` + now.Add(-(28*24+12)*time.Hour).Format(time.RFC3339) + `","id":"recent","answers":{"needs":{"noul":0.9}}}`,
		`{"ts":"` + now.Add(-(29*24+12)*time.Hour).Format(time.RFC3339) + `","id":"old","answers":{"needs":{"noul":0.2}}}`,
	}
}

func hourMarkerLabels() map[string]map[scorecard.QuestionID]bool {
	return map[string]map[scorecard.QuestionID]bool{
		"recent": {"needs": true},
		"old":    {"needs": false},
	}
}

// anyErrContains reports whether one of errs has sub in its message.
func anyErrContains(errs []error, sub string) bool {
	for _, err := range errs {
		if strings.Contains(err.Error(), sub) {
			return true
		}
	}
	return false
}

// The hour records its time as the all-time marker only when the export read
// all time and returned no failures. A clean all-time hour writes now; a hour
// that reads a window, or had a failed battery, leaves the marker as it was; a
// marker that cannot be written is named in the failures. A corrupt marker that
// a clean all-time hour rewrites is still named, since it was read as corrupt.
func TestJevDatasetHourMarker(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	stale := now.Add(-8 * 24 * time.Hour)
	tests := []struct {
		name         string
		marker       string // the marker's line before the hour; "" writes none
		markerIsDir  bool   // the marker path is a directory, so it cannot be read or written
		batteries    []string
		wantMarker   time.Time // the marker's time after the hour, unless markerIsDir
		wantFailures []string  // a substring each failure must name, one failure each
	}{
		{
			name:       "a clean all-time export writes the marker at now",
			wantMarker: now,
		},
		{
			name:       "a clean all-time export over a week-old marker writes now",
			marker:     stale.Format(time.RFC3339),
			wantMarker: now,
		},
		{
			name:       "a windowed hour leaves a two-day-old marker as it was",
			marker:     now.Add(-2 * 24 * time.Hour).Format(time.RFC3339),
			wantMarker: now.Add(-2 * 24 * time.Hour),
		},
		{
			name:         "an all-time hour with a failed battery leaves a week-old marker as it was",
			marker:       stale.Format(time.RFC3339),
			batteries:    []string{scorecard.FixtureBattery, "nosuch"},
			wantMarker:   stale,
			wantFailures: []string{"unknown battery"},
		},
		{
			name:         "a corrupt marker is repaired by a clean all-time export and still named",
			marker:       "not a time",
			wantMarker:   now,
			wantFailures: []string{"parsing the all-time marker"},
		},
		{
			name:         "a marker that cannot be written names the write as a failure",
			markerIsDir:  true,
			wantFailures: []string{"reading the all-time marker", "writing the all-time marker"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if err := scorecard.WriteFixture(town, hourMarkerLines(now), hourMarkerLabels()); err != nil {
				t.Fatal(err)
			}
			dir := dataset.Dir(town)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatalf("make the dataset directory: %v", err)
			}
			switch {
			case tt.markerIsDir:
				if err := os.Mkdir(filepath.Join(dir, jevAllTimeMarkerName), 0o700); err != nil {
					t.Fatalf("make the marker a directory: %v", err)
				}
			case tt.marker != "":
				writeJevAllTimeMarkerFile(t, dir, tt.marker+"\n")
			}
			batteries := tt.batteries
			if batteries == nil {
				batteries = []string{scorecard.FixtureBattery}
			}

			_, failures := jevDatasetHourFor(context.Background(), town, batteries, func() time.Time { return now })

			if len(failures) != len(tt.wantFailures) {
				t.Errorf("failures = %v, want %d naming %q", failures, len(tt.wantFailures), tt.wantFailures)
			}
			for _, sub := range tt.wantFailures {
				if !anyErrContains(failures, sub) {
					t.Errorf("failures = %v, want one naming %q", failures, sub)
				}
			}
			if tt.markerIsDir {
				return
			}
			got, err := readJevAllTimeMarker(dir)
			if err != nil {
				t.Fatalf("readJevAllTimeMarker(%s): %v", dir, err)
			}
			if !got.Equal(tt.wantMarker) {
				t.Errorf("marker after the hour = %v, want %v", got, tt.wantMarker)
			}
		})
	}
}

// The hour after a clean all-time export, one day on, reads the 30-day window
// from the marker that export wrote: the answer 29 days and 12 hours back, which
// the all-time hour kept, is left out, and the windowed hour leaves the marker at
// the export's time. Without the marker write the second hour would read all time
// and keep both answers.
func TestJevDatasetHourMarkerNextHourWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	town := t.TempDir()
	if err := scorecard.WriteFixture(town, hourMarkerLines(now), hourMarkerLabels()); err != nil {
		t.Fatal(err)
	}
	batteries := []string{scorecard.FixtureBattery}
	dir := dataset.Dir(town)
	csvPath := filepath.Join(dir, "fixture.needs.csv")

	_, failures := jevDatasetHourFor(context.Background(), town, batteries, func() time.Time { return now })
	if len(failures) != 0 {
		t.Fatalf("first hour failures = %v, want none", failures)
	}
	if got, err := readJevAllTimeMarker(dir); err != nil || !got.Equal(now) {
		t.Fatalf("marker after the all-time hour = %v, %v, want %v", got, err, now)
	}
	data, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatalf("read the first hour's CSV: %v", err)
	}
	if rows := strings.Split(strings.TrimSpace(string(data)), "\n")[1:]; len(rows) != 2 {
		t.Fatalf("all-time hour CSV has %d rows, want 2 (both answers):\n%s", len(rows), data)
	}

	next := now.Add(24 * time.Hour)
	_, failures = jevDatasetHourFor(context.Background(), town, batteries, func() time.Time { return next })
	if len(failures) != 0 {
		t.Fatalf("next hour failures = %v, want none", failures)
	}
	data, err = os.ReadFile(csvPath)
	if err != nil {
		t.Fatalf("read the next hour's CSV: %v", err)
	}
	if rows := strings.Split(strings.TrimSpace(string(data)), "\n")[1:]; len(rows) != 1 {
		t.Errorf("next hour CSV has %d rows, want 1 (the 30-day window keeps only the recent answer):\n%s", len(rows), data)
	}
	if got, err := readJevAllTimeMarker(dir); err != nil || !got.Equal(now) {
		t.Errorf("marker after the windowed hour = %v, %v, want it unchanged at %v", got, err, now)
	}
}

// The enabled batteries are the ones whose patrol the town turned on, in
// health's table order, so the refresh covers what health reports as running.
func TestEnabledJevBatteriesFollowsThePatrolConfig(t *testing.T) {
	t.Parallel()
	if got := enabledJevBatteries(nil); len(got) != 0 {
		t.Errorf("enabledJevBatteries(nil) = %v, want none: every jev patrol is opt-in", got)
	}
	cfg := &daemon.DaemonPatrolConfig{Patrols: &daemon.PatrolsConfig{
		JevAttention: &daemon.JevAttentionConfig{Enabled: true},
		JevLanding:   &daemon.JevLandingConfig{Enabled: true},
	}}
	got := enabledJevBatteries(cfg)
	want := []string{"attention", "landing"}
	if !slices.Equal(got, want) {
		t.Errorf("enabledJevBatteries = %v, want %v", got, want)
	}
}

// --all takes the town and the whole battery set, so --battery and --question
// beside it are refused rather than one of the two silently winning.
func TestJevDatasetAllRefusesABatteryFlag(t *testing.T) {
	t.Parallel()
	d := jevDatasetDeps{findTownRoot: func() (string, error) { return t.TempDir(), nil }}
	f := jevDatasetFlags{all: true, battery: scorecard.FixtureBattery}
	err := runJevDatasetAll(context.Background(), io.Discard, d, f, time.Now())
	if err == nil || !strings.Contains(err.Error(), "drop --battery and --question") {
		t.Errorf("runJevDatasetAll with --battery = %v, want a refusal naming the flags", err)
	}
}

// --all needs a town to name, so a town that cannot be found is refused before
// any battery is read.
func TestJevDatasetAllRefusesAnUnfoundTown(t *testing.T) {
	t.Parallel()
	d := jevDatasetDeps{findTownRoot: func() (string, error) { return "", errors.New("no town here") }}
	err := runJevDatasetAll(context.Background(), io.Discard, d, jevDatasetFlags{all: true}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "finding the town root") {
		t.Errorf("runJevDatasetAll with no town = %v, want a refusal naming the town root", err)
	}
}

// --since is parsed before anything is read, so a window it cannot read is
// refused.
func TestJevDatasetAllRefusesABadWindow(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d := jevDatasetDeps{findTownRoot: func() (string, error) { return town, nil }}
	err := runJevDatasetAll(context.Background(), io.Discard, d, jevDatasetFlags{all: true, since: "soon"}, time.Now())
	if err == nil {
		t.Error("runJevDatasetAll with --since soon returned no error")
	}
}

// An unreadable patrol config refuses --all rather than exporting as though no
// battery were on.
func TestJevDatasetAllRefusesAnUnreadablePatrolConfig(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	cfgPath := daemon.PatrolConfigFile(town)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := jevDatasetDeps{findTownRoot: func() (string, error) { return town, nil }}
	err := runJevDatasetAll(context.Background(), io.Discard, d, jevDatasetFlags{all: true}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "reading the patrol config") {
		t.Errorf("runJevDatasetAll with an unreadable patrol config = %v, want a refusal naming it", err)
	}
}

// An enabled battery with no log fails the command: the receipt still prints,
// and the error names the battery and its missing log.
func TestJevDatasetAllExitsWithTheFailuresItNamed(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	cfg := &daemon.DaemonPatrolConfig{Patrols: &daemon.PatrolsConfig{
		JevAttention: &daemon.JevAttentionConfig{Enabled: true},
	}}
	if err := daemon.SavePatrolConfig(town, cfg); err != nil {
		t.Fatal(err)
	}
	d := jevDatasetDeps{findTownRoot: func() (string, error) { return town, nil }}
	var out bytes.Buffer
	err := runJevDatasetAll(context.Background(), &out, d, jevDatasetFlags{all: true}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "attention") || !strings.Contains(err.Error(), "log is missing") {
		t.Errorf("runJevDatasetAll = %v, want the attention battery's missing log named", err)
	}
	if !strings.Contains(out.String(), "wrote 0 dataset(s)") {
		t.Errorf("output %q does not print the receipt", out.String())
	}
}

// closedSink is a receipt sink that cannot be written to.
type closedSink struct{}

func (closedSink) Write([]byte) (int, error) { return 0, errors.New("stdout closed") }

// A receipt that cannot be written fails the command rather than being dropped.
func TestJevDatasetAllReportsAReceiptWriteFailure(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d := jevDatasetDeps{findTownRoot: func() (string, error) { return town, nil }}
	err := runJevDatasetAll(context.Background(), closedSink{}, d, jevDatasetFlags{all: true}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "stdout closed") {
		t.Errorf("runJevDatasetAll with a failing receipt = %v, want the write error", err)
	}
}

// Without --all the command still needs the battery and the question.
func TestJevDatasetCommandRequiresBatteryAndQuestionWithoutAll(t *testing.T) {
	t.Parallel()
	cmd := newJevDatasetCmd(jevDatasetDeps{findTownRoot: func() (string, error) { return t.TempDir(), nil }, getenv: inPodEnv()})
	cmd.SetArgs([]string{"--battery", scorecard.FixtureBattery})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SilenceUsage = true
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "required unless --all") {
		t.Errorf("Execute with only --battery = %v, want a refusal naming --all", err)
	}
}

// A bad window, an unknown battery, an unreadable log and a refusing output
// all fail the command rather than writing a partial export.
func TestJevDatasetCommandErrors(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)

	t.Run("a bad window", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		writeScorecardFixture(t, town)
		err := jevDatasetWithFlags(context.Background(), io.Discard, town, scorecard.FixtureBattery, "needs", "nope", filepath.Join(town, "dataset"), now)
		if err == nil || !strings.Contains(err.Error(), "--since") {
			t.Errorf("err = %v, want the window refused", err)
		}
	})

	t.Run("an unknown battery", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		err := jevDatasetWithFlags(context.Background(), io.Discard, town, "no-such-battery", "needs", "", filepath.Join(town, "dataset"), now)
		if err == nil || !strings.Contains(err.Error(), "no-such-battery") {
			t.Errorf("err = %v, want the battery refused", err)
		}
	})

	t.Run("an unreadable log", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		writeScorecardFixture(t, town)
		if err := os.Remove(scorecard.FixtureLogPath(town)); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(scorecard.FixtureLogPath(town), 0o700); err != nil {
			t.Fatal(err)
		}
		err := jevDatasetWithFlags(context.Background(), io.Discard, town, scorecard.FixtureBattery, "needs", "", filepath.Join(town, "dataset"), now)
		if err == nil || !strings.Contains(err.Error(), "reading the log") {
			t.Errorf("err = %v, want the log refused", err)
		}
	})

	t.Run("a refusing output", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		writeScorecardFixture(t, town)
		err := jevDatasetWithFlags(context.Background(), failingWriter{}, town, scorecard.FixtureBattery, "needs", "", filepath.Join(town, "dataset"), now)
		if err == nil {
			t.Error("a refused write reported success")
		}
	})
}

// The command needs a town to find the battery in, and reports the lookup's
// failure without writing anything.
func TestJevDatasetCommandNeedsTown(t *testing.T) {
	t.Parallel()
	cmd := newJevDatasetCmd(jevDatasetDeps{findTownRoot: func() (string, error) { return "", errors.New("no town here") }, getenv: inPodEnv()})
	cmd.SilenceUsage = true
	cmd.SetArgs([]string{"--battery", "fixture", "--question", "needs"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)

	err := cmd.Execute()

	if err == nil || !strings.Contains(err.Error(), "finding the town root") {
		t.Errorf("err = %v, want the missing town refused", err)
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want nothing", out.String())
	}
}

// stepClock is a clock that moves step forward on each call.
func stepClock(step time.Duration) func() time.Time {
	at := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	return func() time.Time { at = at.Add(step); return at }
}

// With a timing each battery prints its read time, and its export time when the
// export ran. A failed read prints no export time, and a battery that does not
// open prints nothing. The clock steps 250ms per call.
func TestExportAllJevDatasetsPrintsEachBatterysTimes(t *testing.T) {
	t.Parallel()
	const read = "[town-metrics] jev dataset fixture read took 250ms\n"
	const export = "[town-metrics] jev dataset fixture export took 250ms\n"
	for _, tt := range []struct {
		name       string
		unreadable bool
		missing    bool
		batteries  []string
		want       string
	}{
		{"both times for a readable battery, none for one that does not open", false, false, []string{scorecard.FixtureBattery, "no-such-battery"}, read + export},
		{"a failed read prints its read time and no export time", true, false, []string{scorecard.FixtureBattery}, read},
		{"a missing log prints its read time and no export time", false, true, []string{scorecard.FixtureBattery}, read},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			switch {
			case tt.unreadable:
				if err := os.MkdirAll(scorecard.FixtureLogPath(town), 0o700); err != nil {
					t.Fatal(err)
				}
			case !tt.missing:
				writeScorecardFixture(t, town)
			}
			var buf bytes.Buffer
			ctx := withDatasetTiming(context.Background(), &buf, stepClock(250*time.Millisecond))
			exportAllJevDatasets(ctx, town, filepath.Join(town, "dataset"), tt.batteries, time.Time{})
			if got := buf.String(); got != tt.want {
				t.Errorf("timing lines = %q, want %q", got, tt.want)
			}
		})
	}
}

// Without a timing exportAllJevDatasets returns the same written count and
// failures as a timed run over the same town: the timing changes only what
// prints.
func TestExportAllJevDatasetsWithoutTimingReturnsTheSame(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeScorecardFixture(t, town)
	batteries := []string{scorecard.FixtureBattery}
	plainWritten, plainFailures := exportAllJevDatasets(context.Background(), town, filepath.Join(town, "plain"), batteries, time.Time{})
	var buf bytes.Buffer
	ctx := withDatasetTiming(context.Background(), &buf, stepClock(time.Millisecond))
	timedWritten, timedFailures := exportAllJevDatasets(ctx, town, filepath.Join(town, "timed"), batteries, time.Time{})
	if plainWritten == 0 || plainWritten != timedWritten || len(plainFailures) != 0 || len(timedFailures) != 0 {
		t.Errorf("plain run wrote %d and failed %v; timed run wrote %d and failed %v; want the same, with none failed",
			plainWritten, plainFailures, timedWritten, timedFailures)
	}
	if buf.Len() == 0 {
		t.Error("the timed run printed no timing, so the comparison proves nothing")
	}
}

// A nil writer or a nil clock carries no timing, so the export prints nothing
// and does not panic.
func TestWithDatasetTimingDropsANilWriterOrClock(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		nilOut bool
		nilNow bool
	}{
		{"a nil clock", false, true},
		{"a nil writer", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeScorecardFixture(t, town)
			var buf bytes.Buffer
			var out io.Writer = &buf
			if tt.nilOut {
				out = nil
			}
			now := stepClock(time.Millisecond)
			if tt.nilNow {
				now = nil
			}
			ctx := withDatasetTiming(context.Background(), out, now)
			if _, ok := datasetTimingFrom(ctx); ok {
				t.Fatal("a timing was carried for a nil writer or clock")
			}
			exportAllJevDatasets(ctx, town, filepath.Join(town, "dataset"), []string{scorecard.FixtureBattery}, time.Time{})
			if buf.Len() != 0 {
				t.Errorf("printed %q through a nil timing, want nothing", buf.String())
			}
		})
	}
}

// A timing line that cannot print is a failure naming its battery and phase,
// wrapping the write error, and the battery's datasets still write.
func TestExportAllJevDatasetsReportsALineThatFailedToPrint(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeScorecardFixture(t, town)
	batteries := []string{scorecard.FixtureBattery}
	plainWritten, _ := exportAllJevDatasets(context.Background(), town, filepath.Join(town, "plain"), batteries, time.Time{})
	ctx := withDatasetTiming(context.Background(), failingWriter{}, stepClock(time.Millisecond))
	written, failures := exportAllJevDatasets(ctx, town, filepath.Join(town, "dataset"), batteries, time.Time{})
	if plainWritten == 0 || written != plainWritten {
		t.Errorf("written = %d with a failing writer, want the plain run's %d", written, plainWritten)
	}
	for _, phase := range []string{"read", "export"} {
		if !anyErrContains(failures, "printing its "+phase+" time") {
			t.Errorf("failures = %v, want one naming the %s time", failures, phase)
		}
	}
	for _, err := range failures {
		if !strings.Contains(err.Error(), scorecard.FixtureBattery) || errors.Unwrap(err) == nil {
			t.Errorf("failure %v does not name the battery or wrap the write error", err)
		}
	}
}

// A ReadDetailer's detail prints right after its read time; the plain fixture prints none.
func TestExportAllJevDatasetsPrintsTheReadDetail(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeScorecardFixture(t, town)
	var buf bytes.Buffer
	ctx := withDatasetTiming(context.Background(), &buf, stepClock(250*time.Millisecond))
	exportAllJevDatasets(ctx, town, filepath.Join(town, "dataset"), []string{scorecard.FixtureBattery, scorecard.FixtureDetailBattery}, time.Time{})
	want := "[town-metrics] jev dataset fixture read took 250ms\n" +
		"[town-metrics] jev dataset fixture export took 250ms\n" +
		"[town-metrics] jev dataset fixture-detail read took 250ms\n" +
		"[town-metrics] jev dataset fixture-detail read detail: sync 1 in 250ms, diff 2 in 500ms, cache hit 3\n" +
		"[town-metrics] jev dataset fixture-detail export took 250ms\n"
	if got := buf.String(); got != want {
		t.Errorf("timing lines = %q, want %q", got, want)
	}
}

// Without a timing no detail prints, and the run writes and fails as the timed one does.
func TestExportAllJevDatasetsReadDetailNeedsATiming(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeScorecardFixture(t, town)
	batteries := []string{scorecard.FixtureBattery, scorecard.FixtureDetailBattery}
	plainWritten, plainFailures := exportAllJevDatasets(context.Background(), town, filepath.Join(town, "plain"), batteries, time.Time{})
	var buf bytes.Buffer
	ctx := withDatasetTiming(context.Background(), &buf, stepClock(250*time.Millisecond))
	timedWritten, timedFailures := exportAllJevDatasets(ctx, town, filepath.Join(town, "timed"), batteries, time.Time{})
	if plainWritten == 0 || plainWritten != timedWritten || len(plainFailures) != 0 || len(timedFailures) != 0 {
		t.Errorf("plain wrote %d and failed %v; timed wrote %d and failed %v; want the same and none failed",
			plainWritten, plainFailures, timedWritten, timedFailures)
	}
	if !strings.Contains(buf.String(), "fixture-detail read detail:") {
		t.Errorf("the timed run printed %q, want the read detail", buf.String())
	}
}

// A detail line that fails to print is a failure naming the battery and read detail.
func TestExportAllJevDatasetsReportsAReadDetailThatFailedToPrint(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeScorecardFixture(t, town)
	batteries := []string{scorecard.FixtureDetailBattery}
	plainWritten, _ := exportAllJevDatasets(context.Background(), town, filepath.Join(town, "plain"), batteries, time.Time{})
	ctx := withDatasetTiming(context.Background(), failingWriter{}, stepClock(time.Millisecond))
	written, failures := exportAllJevDatasets(ctx, town, filepath.Join(town, "dataset"), batteries, time.Time{})
	if written == 0 || written != plainWritten {
		t.Errorf("written = %d with a failing writer, want the plain run's %d", written, plainWritten)
	}
	if !anyErrContains(failures, "printing its read detail") {
		t.Fatalf("failures = %v, want one naming the read detail", failures)
	}
	for _, err := range failures {
		if strings.Contains(err.Error(), "read detail") &&
			(!strings.Contains(err.Error(), scorecard.FixtureDetailBattery) || errors.Unwrap(err) == nil) {
			t.Errorf("failure %v does not name the battery or wrap the write error", err)
		}
	}
}

// A failed read still prints its read detail, since the time before the failure is the point.
func TestExportAllJevDatasetsPrintsTheDetailOfAFailedRead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.MkdirAll(scorecard.FixtureLogPath(town), 0o700); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	ctx := withDatasetTiming(context.Background(), &buf, stepClock(250*time.Millisecond))
	written, failures := exportAllJevDatasets(ctx, town, filepath.Join(town, "dataset"), []string{scorecard.FixtureDetailBattery}, time.Time{})
	want := "[town-metrics] jev dataset fixture-detail read took 250ms\n" +
		"[town-metrics] jev dataset fixture-detail read detail: sync 1 in 250ms, diff 2 in 500ms, cache hit 3\n"
	if got := buf.String(); got != want || written != 0 || len(failures) != 1 {
		t.Errorf("lines = %q, written = %d, failures = %v; want %q, 0 and one failure", got, written, failures, want)
	}
}
