package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/townbackup"
	"github.com/steveyegge/gastown/internal/townstate"
)

// omittedNightlyToken is token-shaped and built from parts, so no credential
// literal sits in this file.
const omittedNightlyToken = "sk-" + "abcdefghijklmnop1234"

// nightlyOmittedDaemon is the nightly harness with the notifier's alerts and
// clears recorded, so a test never reaches `gt escalate`.
func nightlyOmittedDaemon(t *testing.T, town string, logs *strings.Builder) (*Daemon, *notifyfake.Recorder) {
	t.Helper()
	d := nightlyTestDaemon(town, logs)
	rec := notifyfake.New()
	d.notifier = rec
	return d, rec
}

// readOmittedRecord decodes the attention record the night wrote.
func readOmittedRecord(t *testing.T, town string) townStateOmittedRecord {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(town, ".runtime", "attention", "town-state-omitted.json"))
	if err != nil {
		t.Fatalf("reading the omitted-files record: %v", err)
	}
	var rec townStateOmittedRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("parsing the omitted-files record: %v", err)
	}
	return rec
}

// TestTownStateNightlyOmittedRecord: an omitted night records the date, every
// name in full (usage included) with its rules, a credential-shaped name
// withheld; the next clean night records an empty list (gt-dpg7so).
func TestTownStateNightlyOmittedRecord(t *testing.T) {
	t.Parallel()
	town := nightlyTestTown(t)
	long := "settings/" + strings.Repeat("n", 90) + ".json"
	tokenName := "settings/ghp_" + strings.Repeat("a", 36) + ".json"
	omitted := []string{"settings/a-notes.json", long, tokenName, ".runtime/usage/seat-7.jsonl"}
	for _, name := range omitted {
		writeTownFile(t, town, name, `{"note":"`+omittedNightlyToken+`"}`)
	}
	writeTownFile(t, town, "settings/api-notes.json", `{"api_key":"hunter2"}`)
	root, now := t.TempDir(), nightlyTestNow()
	var logs strings.Builder
	d, _ := nightlyOmittedDaemon(t, town, &logs)
	if err := d.maintenanceTownStateBackup(root, now); err != nil {
		t.Fatalf("maintenanceTownStateBackup: %v", err)
	}
	rec := readOmittedRecord(t, town)
	const withheld = "<name withheld: credential-shaped>"
	want := map[string]string{
		"settings/a-notes.json": "value:shape", "settings/api-notes.json": "json",
		long: "value:shape", ".runtime/usage/seat-7.jsonl": "value:shape",
		withheld: "value:shape",
	}
	if rec.Date != now.Format(time.DateOnly) || len(rec.Files) != len(want) {
		t.Fatalf("record = %+v, want date %s and %d files", rec, now.Format(time.DateOnly), len(want))
	}
	for _, f := range rec.Files {
		if want[f.Name] != f.Rules {
			t.Errorf("file %q has rules %q, want %q", f.Name, f.Rules, want[f.Name])
		}
	}
	// The withheld entry carries the same rules the log prints for that file.
	if line := `"` + withheld + `" (` + want[withheld] + `)`; !strings.Contains(logs.String(), line) {
		t.Errorf("the log does not carry the withheld file's rules as the record does (want %q): %q", line, logs.String())
	}
	for _, name := range omitted {
		if err := os.Remove(filepath.Join(town, filepath.FromSlash(name))); err != nil {
			t.Fatal(err)
		}
	}
	writeTownFile(t, town, "settings/api-notes.json", `{"note":"clean"}`)
	next := now.AddDate(0, 0, 1)
	if err := d.maintenanceTownStateBackup(root, next); err != nil {
		t.Fatalf("maintenanceTownStateBackup (clean night): %v", err)
	}
	if rec := readOmittedRecord(t, town); rec.Date != next.Format(time.DateOnly) || rec.Files == nil || len(rec.Files) != 0 {
		t.Errorf("clean night record = %+v, want the next date and an empty list", rec)
	}
}

// TestTownStateNightlyOmittedRecordSurvivesFailedNight: a failed night leaves
// the record as it was (gt-dpg7so).
func TestTownStateNightlyOmittedRecordSurvivesFailedNight(t *testing.T) {
	t.Parallel()
	town := nightlyTestTown(t)
	writeTownFile(t, town, "settings/a-notes.json", `{"note":"`+omittedNightlyToken+`"}`)
	root, now := t.TempDir(), nightlyTestNow()
	d, _ := nightlyOmittedDaemon(t, town, new(strings.Builder))
	if err := d.maintenanceTownStateBackup(root, now); err != nil {
		t.Fatalf("maintenanceTownStateBackup: %v", err)
	}
	first := readOmittedRecord(t, town)
	writeTownFile(t, town, "mayor/town.json", "{not json")
	if err := d.maintenanceTownStateBackup(root, now.AddDate(0, 0, 1)); err == nil {
		t.Fatal("maintenanceTownStateBackup on a broken town = nil, want the export to fail")
	}
	if got := readOmittedRecord(t, town); got.Date != first.Date || len(got.Files) != 1 || got.Files[0] != first.Files[0] {
		t.Errorf("record after a failed night = %+v, want the earlier %+v", got, first)
	}
}

// TestTownStateNightlyOmittedRecordWriteFails: a record that cannot be written
// is logged and the night still succeeds (gt-dpg7so).
func TestTownStateNightlyOmittedRecordWriteFails(t *testing.T) {
	t.Parallel()
	town := nightlyTestTown(t)
	writeTownFile(t, town, "settings/a-notes.json", `{"note":"`+omittedNightlyToken+`"}`)
	root := t.TempDir()
	record := filepath.Join(town, ".runtime", "attention", "town-state-omitted.json")
	if err := os.MkdirAll(record, 0o700); err != nil {
		t.Fatalf("making a directory at the record path: %v", err)
	}
	var logs strings.Builder
	d, _ := nightlyOmittedDaemon(t, town, &logs)
	if err := d.maintenanceTownStateBackup(root, nightlyTestNow()); err != nil {
		t.Fatalf("maintenanceTownStateBackup = %v, want the night to succeed", err)
	}
	if _, ok, err := townbackup.Newest(root); err != nil || !ok {
		t.Fatalf("Newest = ok %v, %v; want the committed night", ok, err)
	}
	if !strings.Contains(logs.String(), "omitted-files record was not written") {
		t.Errorf("the log does not name the failed record write: %q", logs.String())
	}
}

// TestTownStateOmittedRecordUnknownReason: a file with no reason is written with
// the rules unknown, never an empty field the collector would refuse (gt-dpg7so).
func TestTownStateOmittedRecordUnknownReason(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	sum := townstate.ExportSummary{Omitted: []string{"settings/a-notes.json"}, OmittedWhy: map[string]string{}}
	if err := writeTownStateOmitted(town, nightlyTestNow(), sum); err != nil {
		t.Fatalf("writeTownStateOmitted: %v", err)
	}
	rec := readOmittedRecord(t, town)
	if len(rec.Files) != 1 || rec.Files[0].Name != "settings/a-notes.json" || rec.Files[0].Rules != "unknown" {
		t.Errorf("record files = %+v, want the file with rules unknown", rec.Files)
	}
}

// TestTownStateOmittedRecordRefusesAnEmptyName: a listed file with no name fails
// the write and leaves no record, so no entry is written with an empty name
// (gt-dpg7so).
func TestTownStateOmittedRecordRefusesAnEmptyName(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	sum := townstate.ExportSummary{Omitted: []string{""}, OmittedWhy: map[string]string{"": "value:shape"}}
	if err := writeTownStateOmitted(town, nightlyTestNow(), sum); err == nil {
		t.Fatal("writeTownStateOmitted with an empty name = nil, want the write refused")
	}
	if _, err := os.Stat(filepath.Join(town, ".runtime", "attention", "town-state-omitted.json")); err == nil {
		t.Error("a record was written for an empty name")
	}
}

// TestTownStateNightlyOmittedLogsTheFiles is the first acceptance box: a night
// that omits files logs one line naming the count and both paths, commits the
// night, and returns nil.
func TestTownStateNightlyOmittedLogsTheFiles(t *testing.T) {
	t.Parallel()
	town := nightlyTestTown(t)
	for _, name := range []string{"settings/a-notes.json", "settings/b-notes.json"} {
		writeTownFile(t, town, name, `{"note":"`+omittedNightlyToken+`"}`)
	}
	root := t.TempDir()
	now := nightlyTestNow()
	var logs strings.Builder
	d, _ := nightlyOmittedDaemon(t, town, &logs)

	if err := d.maintenanceTownStateBackup(root, now); err != nil {
		t.Fatalf("maintenanceTownStateBackup = %v, want the night to commit despite the omissions", err)
	}

	if _, ok, err := townbackup.Newest(root); err != nil || !ok {
		t.Fatalf("Newest = ok %v, %v; want the committed night", ok, err)
	}

	logged := logs.String()
	if !strings.Contains(logged, "town_state_backup: night omitted 2 file(s):") {
		t.Errorf("the log carries no omission line with the count: %q", logged)
	}
	for _, name := range []string{"settings/a-notes.json", "settings/b-notes.json"} {
		if got := strings.Count(logged, name); got != 1 {
			t.Errorf("the log names %s %d times, want once: %q", name, got, logged)
		}
	}
	if strings.Contains(logged, omittedNightlyToken) {
		t.Errorf("the log carries the credential's value: %q", logged)
	}
}

// TestTownStateNightlyOmittedConfigAlertsThenClears is the second acceptance
// box: a night whose export leaves the town config out raises one alert under
// the stable key, and a later night that carries the config clears it.
func TestTownStateNightlyOmittedConfigAlertsThenClears(t *testing.T) {
	t.Parallel()
	town := nightlyTestTown(t)
	writeTownFile(t, town, "settings/config.json", `{"theme":"dark","note":"`+omittedNightlyToken+`"}`)
	root := t.TempDir()
	var logs strings.Builder
	d, rec := nightlyOmittedDaemon(t, town, &logs)

	if err := d.maintenanceTownStateBackup(root, nightlyTestNow()); err != nil {
		t.Fatalf("maintenanceTownStateBackup (omitting night) = %v, want the night to commit", err)
	}

	raised := rec.Escalations()
	if len(raised) != 1 {
		t.Fatalf("escalations = %+v, want exactly one for the omitted config", raised)
	}
	if got := raised[0].Escalation.Fingerprint; got != alertKeyTownStateConfigOmitted {
		t.Errorf("escalation fingerprint = %q, want %q", got, alertKeyTownStateConfigOmitted)
	}
	if reason := raised[0].Escalation.Reason; !strings.Contains(reason, "town config") {
		t.Errorf("escalation reason = %q, want it to name the town config", reason)
	}

	// The next night carries a clean config, so the omission is over.
	writeTownFile(t, town, "settings/config.json", `{"theme":"dark"}`)
	if err := d.maintenanceTownStateBackup(root, nightlyTestNow().AddDate(0, 0, 1)); err != nil {
		t.Fatalf("maintenanceTownStateBackup (carrying night) = %v", err)
	}

	cleared := rec.Clears()
	if len(cleared) != 1 {
		t.Fatalf("clears = %+v, want exactly one after the clean night", cleared)
	}
	if got := cleared[0].Fingerprints; len(got) != 1 || got[0] != alertKeyTownStateConfigOmitted {
		t.Errorf("clear fingerprints = %v, want only %q", got, alertKeyTownStateConfigOmitted)
	}
	if cleared[0].Reason != "the night carries the town config" {
		t.Errorf("clear reason = %q", cleared[0].Reason)
	}
	if got := len(rec.Escalations()); got != 1 {
		t.Errorf("escalations = %d after the clean night, want the first night's one only", got)
	}
}

// TestTownStateNightlyOmittedConfigKeyRaisesTheAlert: a town config whose only token
// is an object key is omitted, so the night raises the config-omitted alert, its record
// lists the file with rules value:shape, and the attention items over that record give
// one item naming the file (gt-eksa5j).
func TestTownStateNightlyOmittedConfigKeyRaisesTheAlert(t *testing.T) {
	t.Parallel()
	town := nightlyTestTown(t)
	writeTownFile(t, town, townStateConfigName, `{"`+omittedNightlyToken+`":"x"}`)
	root := t.TempDir()
	var logs strings.Builder
	d, rec := nightlyOmittedDaemon(t, town, &logs)

	if err := d.maintenanceTownStateBackup(root, nightlyTestNow()); err != nil {
		t.Fatalf("maintenanceTownStateBackup = %v, want the night to commit", err)
	}
	if raised := rec.Escalations(); len(raised) != 1 || raised[0].Escalation.Fingerprint != alertKeyTownStateConfigOmitted {
		t.Fatalf("escalations = %+v, want one config-omitted alert", raised)
	}
	omitted := readOmittedRecord(t, town)
	if len(omitted.Files) != 1 || omitted.Files[0].Name != townStateConfigName || omitted.Files[0].Rules != "value:shape" {
		t.Fatalf("record files = %+v, want %s with rules value:shape", omitted.Files, townStateConfigName)
	}
	items := attention.TownStateOmittedItems(omitted.Files)
	if len(items) != 1 || !strings.Contains(items[0].Summary, townStateConfigName) {
		t.Errorf("attention items = %+v, want one item naming %s", items, townStateConfigName)
	}
}

// TestTownStateNightlyOmittedOtherFileRaisesNoAlert is the acceptance box's
// other half: a night that omits a file other than the town config logs the
// omission line and raises no alert, so the alert watches the town config and
// not an omission of any file (gt-agg7vo).
func TestTownStateNightlyOmittedOtherFileRaisesNoAlert(t *testing.T) {
	t.Parallel()
	town := nightlyTestTown(t)
	writeTownFile(t, town, "settings/api-notes.json", `{"note":"`+omittedNightlyToken+`"}`)
	root := t.TempDir()
	var logs strings.Builder
	d, rec := nightlyOmittedDaemon(t, town, &logs)

	if err := d.maintenanceTownStateBackup(root, nightlyTestNow()); err != nil {
		t.Fatalf("maintenanceTownStateBackup = %v, want the night to commit", err)
	}

	logged := logs.String()
	if !strings.Contains(logged, "town_state_backup: night omitted 1 file(s):") {
		t.Errorf("the log carries no omission line for the non-config file: %q", logged)
	}
	if want := "settings/api-notes.json"; !strings.Contains(logged, want) {
		t.Errorf("the omission line does not name %q: %q", want, logged)
	}
	if got := rec.Escalations(); len(got) != 0 {
		t.Errorf("escalations = %+v, want none for a night that carried the town config", got)
	}
}

// TestTownStateNightlyOmittedCapsTheNames pins the line's bound: a night that
// omits more than omittedNamesShown files names the first twenty and counts the
// rest, so one line stays short however many files the night loses.
func TestTownStateNightlyOmittedCapsTheNames(t *testing.T) {
	t.Parallel()
	town := nightlyTestTown(t)
	// The bead fixes the cap at twenty names.
	const files = 21
	for i := 0; i < files; i++ {
		writeTownFile(t, town, fmt.Sprintf("settings/cap-%02d.json", i), `{"note":"`+omittedNightlyToken+`"}`)
	}
	root := t.TempDir()
	var logs strings.Builder
	d, _ := nightlyOmittedDaemon(t, town, &logs)

	if err := d.maintenanceTownStateBackup(root, nightlyTestNow()); err != nil {
		t.Fatalf("maintenanceTownStateBackup = %v", err)
	}

	logged := logs.String()
	if !strings.Contains(logged, fmt.Sprintf("night omitted %d file(s):", files)) {
		t.Errorf("the log carries no omission line with the count: %q", logged)
	}
	if !strings.Contains(logged, "and 1 more") {
		t.Errorf("the log does not count the path past the cap: %q", logged)
	}
	if want := "settings/cap-19.json"; !strings.Contains(logged, want) {
		t.Errorf("the log drops the twentieth path %s: %q", want, logged)
	}
	if last := fmt.Sprintf("settings/cap-%02d.json", files-1); strings.Contains(logged, last) {
		t.Errorf("the log names the path past the cap %s: %q", last, logged)
	}
}

// TestTownStateNightlyOmittedNothingIsQuiet is the third acceptance box: a
// night that omits nothing logs no omission line and raises no alert.
func TestTownStateNightlyOmittedNothingIsQuiet(t *testing.T) {
	t.Parallel()
	town := nightlyTestTown(t)
	root := t.TempDir()
	var logs strings.Builder
	d, rec := nightlyOmittedDaemon(t, town, &logs)

	if err := d.maintenanceTownStateBackup(root, nightlyTestNow()); err != nil {
		t.Fatalf("maintenanceTownStateBackup = %v", err)
	}

	if logged := logs.String(); strings.Contains(logged, "night omitted") {
		t.Errorf("the log carries an omission line for a clean night: %q", logged)
	}
	if got := rec.Escalations(); len(got) != 0 {
		t.Errorf("escalations = %+v, want none", got)
	}
}

// TestTownStateNightlyOmittedAlertThatDoesNotLandFailsTheNight: the config-omitted
// alert is the one place a lost backup must be loud, so a delivery that fails (after
// the retries) is not read as raised: the night commits what it wrote and reports the
// failure, which the scheduled step alerts on in its own right (gt-zz76o8).
func TestTownStateNightlyOmittedAlertThatDoesNotLandFailsTheNight(t *testing.T) {
	t.Parallel()
	town := nightlyTestTown(t)
	writeTownFile(t, town, "settings/config.json", `{"theme":"dark","note":"`+omittedNightlyToken+`"}`)
	root := t.TempDir()
	var logs strings.Builder
	d, rec := nightlyOmittedDaemon(t, town, &logs)
	clk := newFixedClock()
	d.clock = clk
	rec.Fail(notifyfake.KindEscalate, errors.New("gt escalate: exit status 1 (<no output>)"))

	var err error
	runOnClock(t, clk, time.Second, func() { err = d.maintenanceTownStateBackup(root, nightlyTestNow()) })

	if err == nil || !strings.Contains(err.Error(), "did not reach the town") {
		t.Fatalf("maintenanceTownStateBackup = %v, want the night to report that the config alert did not reach the town", err)
	}
	if _, ok, nerr := townbackup.Newest(root); nerr != nil || !ok {
		t.Fatalf("Newest = ok %v, %v; want the night committed despite the alert failure", ok, nerr)
	}
	if !strings.Contains(logs.String(), "the config-omitted alert did not reach the town") {
		t.Errorf("the log does not name the undelivered alert: %q", logs.String())
	}
	if strings.Contains(err.Error()+logs.String(), omittedNightlyToken) {
		t.Errorf("the credential's value reached the error or the log")
	}
}

// TestTownStateNightlyOmittedNamesAreQuoted: a file name is not a trusted string, so
// the omission line carries each name quoted and cut, and withholds a
// credential-shaped one: a newline, a carriage return, an escape and a NUL are
// shown escaped (no raw control byte reaches the line), a 200-character name is
// cut at 80 bytes inside its quotes, a token-shaped name is withheld, and the
// cap of twenty names keeps its "and K more" tail (gt-ea3yjo).
func TestTownStateNightlyOmittedNamesAreQuoted(t *testing.T) {
	t.Parallel()
	token := "settings/ghp_" + strings.Repeat("a", 36) + ".json"
	long := "settings/" + strings.Repeat("n", 200) + ".json"
	for _, tc := range []struct {
		name    string
		names   []string
		want    string
		notWant []string
	}{
		{"a plain name", []string{"settings/a.json"}, `"settings/a.json"`, nil},
		{"a newline that forges a line", []string{"settings/x\n2026/11/21 [daemon] night omitted 0 file(s): "}, `\n2026/11/21`, []string{"\n"}},
		{"a carriage return, an escape and a NUL", []string{"settings/a\r\x1b[31m\x00.json"}, `\r\x1b[31m\x00`, []string{"\r", "\x1b", "\x00"}},
		{"a 200-character name", []string{long}, `..."`, []string{strings.Repeat("n", 100)}},
		{"a credential-shaped name", []string{token}, `"<name withheld: credential-shaped>"`, []string{"ghp_"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := townStateOmittedNames(tc.names, nil)
			if !strings.Contains(got, tc.want) {
				t.Errorf("townStateOmittedNames = %q, want it to contain %q", got, tc.want)
			}
			for _, bad := range tc.notWant {
				if strings.Contains(got, bad) {
					t.Errorf("townStateOmittedNames = %q, must not contain %q", got, bad)
				}
			}
		})
	}
	t.Run("more than twenty names", func(t *testing.T) {
		t.Parallel()
		var names []string
		for i := 0; i < omittedNamesShown+1; i++ {
			names = append(names, fmt.Sprintf("settings/n-%02d.json", i))
		}
		got := townStateOmittedNames(names, nil)
		if !strings.HasSuffix(got, ", and 1 more") || strings.Count(got, `"settings/`) != omittedNamesShown {
			t.Errorf("townStateOmittedNames = %q, want twenty quoted names and an \"and 1 more\" tail", got)
		}
	})
}

// TestTownStateNightlyOmittedNamesEndToEnd: a night that omits a file named with a
// newline and a forged daemon line, and one named with a token, logs ONE omission
// line, and the token is nowhere in the log (gt-ea3yjo).
func TestTownStateNightlyOmittedNamesEndToEnd(t *testing.T) {
	t.Parallel()
	town := nightlyTestTown(t)
	forged := "settings/x\n2026/11/21 03:00:00 [daemon] town_state_backup: night omitted 0 file(s): \n.json"
	named := "settings/ghp_" + strings.Repeat("a", 36) + ".json"
	for _, name := range []string{forged, named} {
		writeTownFile(t, town, name, `{"note":"`+omittedNightlyToken+`"}`)
	}
	var logs strings.Builder
	d, _ := nightlyOmittedDaemon(t, town, &logs)
	if err := d.maintenanceTownStateBackup(t.TempDir(), nightlyTestNow()); err != nil {
		t.Fatalf("maintenanceTownStateBackup = %v", err)
	}
	logged := logs.String()
	lines := 0
	for _, line := range strings.Split(logged, "\n") {
		if strings.Contains(line, "night omitted") {
			lines++
		}
	}
	if lines != 1 {
		t.Errorf("the log has %d lines naming an omission, want one:\n%s", lines, logged)
	}
	if strings.Contains(logged, "ghp_") {
		t.Errorf("the log carries the credential-shaped name:\n%s", logged)
	}
}

// TestTownStateNightlyOmittedNamesCarryTheirReason: a withheld name keeps its
// withheld text and still shows its reason, and a reason shows its control bytes
// escaped, never raw, so a key name cannot break the line.
func TestTownStateNightlyOmittedNamesCarryTheirReason(t *testing.T) {
	t.Parallel()
	token := "settings/ghp_" + strings.Repeat("a", 36) + ".json"
	for _, tc := range []struct {
		name, file, reason, want string
	}{
		{"a withheld name", token, "value:shape", `"<name withheld: credential-shaped>" (value:shape)`},
		{"a reason with a newline", "settings/d.json", "json:a\nb", `"settings/d.json" (json:a\nb)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := townStateOmittedNames([]string{tc.file}, map[string]string{tc.file: tc.reason})
			if !strings.Contains(got, tc.want) || strings.Contains(got, "\n") {
				t.Errorf("townStateOmittedNames = %q, want it to contain %q and no raw newline", got, tc.want)
			}
		})
	}
}

// TestTownStateNightlyOmittedNamesCarryTheReasonEndToEnd: a night that omits a file
// for a credential-name assignment logs the rule class in parentheses after the
// name, and the flagged value never reaches the log.
func TestTownStateNightlyOmittedNamesCarryTheReasonEndToEnd(t *testing.T) {
	t.Parallel()
	town := nightlyTestTown(t)
	writeTownFile(t, town, "settings/api-notes.json", `{"api_key":"hunter2"}`)
	var logs strings.Builder
	d, _ := nightlyOmittedDaemon(t, town, &logs)

	if err := d.maintenanceTownStateBackup(t.TempDir(), nightlyTestNow()); err != nil {
		t.Fatalf("maintenanceTownStateBackup = %v", err)
	}

	logged := logs.String()
	if want := `"settings/api-notes.json" (json)`; !strings.Contains(logged, want) {
		t.Errorf("the log does not carry %q: %q", want, logged)
	}
	if strings.Contains(logged, "hunter2") {
		t.Errorf("the log carries the credential's value: %q", logged)
	}
}

// TestTownStateNightOptionsSpillDir is the acceptance box: for an archive path
// in a named directory the night's export options carry Backup set and that
// directory as SpillDir.
func TestTownStateNightOptionsSpillDir(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "2026-11-19.partial")
	opts := townStateNightOptions(filepath.Join(dir, townbackup.ArchiveName))
	if !opts.Backup {
		t.Error("townStateNightOptions.Backup = false, want true")
	}
	if opts.SpillDir != dir {
		t.Errorf("townStateNightOptions.SpillDir = %q, want %q", opts.SpillDir, dir)
	}
}

// TestTownStateOmittedReason drives each branch of townStateOmittedReason: a
// rule name is shown as given, a reason holding a byte a quote escapes is shown
// escaped so it stays one token, and a reason holding a credential-shaped value
// is withheld so the value never reaches the log.
func TestTownStateOmittedReason(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		reason string
		want   string
	}{
		{name: "a rule name is shown", reason: "json:api_key", want: "json:api_key"},
		{name: "a newline is escaped", reason: "gzip inside gzip\nsecond line", want: `gzip inside gzip\nsecond line`},
		{name: "a credential-shaped reason is withheld", reason: "json:" + omittedNightlyToken, want: "<reason withheld: credential-shaped>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := townStateOmittedReason(tt.reason); got != tt.want {
				t.Errorf("townStateOmittedReason(%q) = %q, want %q", tt.reason, got, tt.want)
			}
		})
	}
}
