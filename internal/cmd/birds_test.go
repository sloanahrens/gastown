package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/birdreports"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/reportdir"
)

// birdsNow is the clock the birds tests inject.
var birdsNow = time.Date(2026, 11, 1, 14, 0, 0, 0, time.UTC)

// writeBirdReport writes daily.json for reporter under the runtime dir, as the
// bird would, written_at aged before birdsNow.
func writeBirdReport(t *testing.T, runtimeDir, reporter string, age time.Duration) {
	t.Helper()
	reports := filepath.Join(runtimeDir, reporter, reportdir.ReportsSubdir)
	if err := os.MkdirAll(reports, 0o755); err != nil {
		t.Fatalf("making %s: %v", reports, err)
	}
	body := fmt.Sprintf(`{"bird":%q,"written_at":%q,"title":"t","summary":"s"}`,
		reporter, birdsNow.Add(-age).Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(reports, reportdir.SidecarName), []byte(body), 0o644); err != nil {
		t.Fatalf("writing the sidecar: %v", err)
	}
}

func TestBirdsDuePrintsTheLateReportItsAgeAndTheRequest(t *testing.T) {
	t.Parallel()
	runtimeDir := t.TempDir()
	writeBirdReport(t, runtimeDir, "dunlin", 2*time.Hour)
	writeBirdReport(t, runtimeDir, "eagle", 31*time.Hour+5*time.Minute)

	var out bytes.Buffer
	err := runBirdsDue(&out, runtimeDir, birdsNow, birdreports.MaxAge, []string{"dunlin", "eagle", "owl"})
	if code, ok := IsSilentExit(err); !ok || code != 1 {
		t.Fatalf("runBirdsDue = %v (exit %d, coded %v), want a silent exit 1", err, exitCodeForError(err), ok)
	}

	got := out.String()
	for _, want := range []string{
		"eagle: stale, 31h05m old",
		"owl: missing (no daily.json)",
		birdreports.Request("eagle", runtimeDir),
		birdreports.Request("owl", runtimeDir),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output does not hold %q:\n%s", want, got)
		}
	}
	if !strings.Contains(got, runtimeDir) {
		t.Errorf("the request does not name the runtime dir %q the command read:\n%s", runtimeDir, got)
	}
	if strings.Contains(got, "~/gt/.runtime") {
		t.Errorf("a request carries the hard-coded ~/gt/.runtime path:\n%s", got)
	}
	if strings.Contains(got, "dunlin") {
		t.Errorf("a fresh report is in the output:\n%s", got)
	}
	if strings.Contains(got, "<NAME>") {
		t.Errorf("a request went out with <NAME> unfilled:\n%s", got)
	}
	if n := strings.Count(got, "it is time for your daily report"); n != 2 {
		t.Errorf("output holds %d requests, want 2 for the two due reporters", n)
	}
}

func TestBirdsDueExitsZeroWhenEveryReportIsFresh(t *testing.T) {
	t.Parallel()
	runtimeDir := t.TempDir()
	writeBirdReport(t, runtimeDir, "dunlin", time.Hour)
	writeBirdReport(t, runtimeDir, "owl", 25*time.Hour)

	var out bytes.Buffer
	if err := runBirdsDue(&out, runtimeDir, birdsNow, birdreports.MaxAge, []string{"dunlin", "owl"}); err != nil {
		t.Fatalf("runBirdsDue with fresh reports = %v, want nil", err)
	}
	if got, want := out.String(), "all 2 daily reports are fresh\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

func TestBirdsDueCommandRefusesArguments(t *testing.T) {
	t.Parallel()
	looked := false
	err := runBirdsDueCommand(&cobra.Command{}, []string{"extra"},
		func() (string, error) { looked = true; return "", nil },
		func() time.Time { return birdsNow })
	if code := exitCodeForError(err); code != 2 {
		t.Fatalf("gt birds due with an argument exits %d (%v), want 2", code, err)
	}
	if looked {
		t.Error("a refused invocation looked up the town")
	}
}

func TestBirdsDueCommandReturnsAFailedTownLookup(t *testing.T) {
	t.Parallel()
	want := errors.New("not in a town")
	err := runBirdsDueCommand(&cobra.Command{}, nil,
		func() (string, error) { return "", want },
		func() time.Time { return birdsNow })
	if !errors.Is(err, want) {
		t.Fatalf("runBirdsDueCommand = %v, want the lookup's error", err)
	}
}

func TestBirdsDueCommandPassesAWriteFailureThrough(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{}
	cmd.SetOut(failingWriter{})

	// A town with no reports: every reporter is due, so the first request is
	// written, and that write fails.
	err := runBirdsDueCommand(cmd, nil,
		func() (string, error) { return t.TempDir(), nil },
		func() time.Time { return birdsNow })
	if err == nil {
		t.Fatal("a failed write did not fail the command")
	}
	if _, silent := IsSilentExit(err); silent {
		t.Errorf("a failed write exited silently as %v", err)
	}
	if cmd.SilenceErrors {
		t.Error("a failed write was silenced as if the exit status were the answer")
	}
}

func TestBirdsDueCommandSilencesTheExitStatus(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})

	// A town with no reports is due, and the status is the answer: cobra must
	// not print "Error: exit 1" over it.
	err := runBirdsDueCommand(cmd, nil,
		func() (string, error) { return t.TempDir(), nil },
		func() time.Time { return birdsNow })
	if code, silent := IsSilentExit(err); !silent || code != 1 {
		t.Fatalf("runBirdsDueCommand = %v, want a silent exit 1", err)
	}
	if !cmd.SilenceErrors || !cmd.SilenceUsage {
		t.Error("the silent exit would be printed as a cobra error")
	}
}

// writeBirdsSettings writes body as the settings file gt birds due reads in town.
func writeBirdsSettings(t *testing.T, town, body string) {
	t.Helper()
	dir := filepath.Join(town, "settings")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("making %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(body), 0o644); err != nil {
		t.Fatalf("writing the settings: %v", err)
	}
}

// runBirdsDueIn runs gt birds due against a town with its settings file body
// and no reports, so every reporter the config names is due.
func runBirdsDueIn(t *testing.T, body string, out *bytes.Buffer) error {
	t.Helper()
	town := t.TempDir()
	writeBirdsSettings(t, town, body)
	cmd := &cobra.Command{}
	cmd.SetOut(out)
	return runBirdsDueCommand(cmd, nil,
		func() (string, error) { return town, nil },
		func() time.Time { return birdsNow })
}

func TestBirdsDuePrintsExactlyTheConfiguredReporters(t *testing.T) {
	t.Parallel()
	// robin and crow are not in the default list; owl, which the default names,
	// is left out. The block differs from the default both ways.
	var out bytes.Buffer
	err := runBirdsDueIn(t, `{"type":"town-settings","version":1,"daemon":{"type":"daemon-patrol-config","version":1,"patrols":{"bird_reports":{"reporters":["robin","crow","dunlin"]}}}}`, &out)
	if code, ok := IsSilentExit(err); !ok || code != 1 {
		t.Fatalf("gt birds due = %v, want a silent exit 1: every configured reporter is due", err)
	}
	var due []string
	for _, line := range strings.Split(out.String(), "\n") {
		if name, ok := strings.CutSuffix(line, ": missing (no daily.json)"); ok {
			due = append(due, name)
		}
	}
	slices.Sort(due)
	if want := []string{"crow", "dunlin", "robin"}; !slices.Equal(due, want) {
		t.Errorf("due reporters = %q, want the configured %q:\n%s", due, want, out.String())
	}
}

func TestBirdsDueJudgesAgeByTheConfiguredMaxAge(t *testing.T) {
	t.Parallel()
	// max_age 10h makes a 12h-old report late; the 26h default would call it fresh.
	town := t.TempDir()
	writeBirdsSettings(t, town, `{"type":"town-settings","version":1,"daemon":{"type":"daemon-patrol-config","version":1,"patrols":{"bird_reports":{"max_age":"10h","reporters":["dunlin"]}}}}`)
	writeBirdReport(t, filepath.Join(town, ".runtime"), "dunlin", 12*time.Hour)

	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	err := runBirdsDueCommand(cmd, nil,
		func() (string, error) { return town, nil },
		func() time.Time { return birdsNow })
	if code, ok := IsSilentExit(err); !ok || code != 1 {
		t.Fatalf("gt birds due = %v, want a silent exit 1: dunlin's report is older than max_age", err)
	}
	if want := "dunlin: stale, 12h00m old"; !strings.Contains(out.String(), want) {
		t.Errorf("output does not hold %q:\n%s", want, out.String())
	}
}

func TestBirdsDueRefusesAMaxAgeItCannotUse(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	err := runBirdsDueFor(&out, t.TempDir(), birdsNow, &daemon.BirdReportsConfig{MaxAgeStr: "soon"})
	if err == nil {
		t.Fatal("runBirdsDueFor accepted max_age \"soon\"; want its error")
	}
	if !strings.Contains(err.Error(), "max_age") {
		t.Errorf("error = %q, want it to name max_age", err)
	}
	if out.Len() != 0 {
		t.Errorf("a refused max_age printed output:\n%s", out.String())
	}
}

func TestBirdsDueRefusesAConfigItCannotRead(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	err := runBirdsDueIn(t, `{"type":"town-settings","version":1,"daemon":{`, &out)
	if err == nil {
		t.Fatal("gt birds due ran on an unreadable config; want its read error")
	}
	if _, silent := IsSilentExit(err); silent {
		t.Errorf("an unreadable config exited silently as %v, not as an error", err)
	}
	if out.Len() != 0 {
		t.Errorf("an unreadable config printed a list:\n%s", out.String())
	}
}

// failOnPayload passes every write but the nth whose payload is exactly want,
// which it fails. A test drives one output line's failure with it: which line
// the writer is asked for is the command's own output, not a call count.
type failOnPayload struct {
	want   string
	nth    int // the matching write to fail, counted from 1; 0 fails the first
	seen   int
	failed bool
}

func (w *failOnPayload) Write(p []byte) (int, error) {
	if string(p) != w.want {
		return len(p), nil
	}
	w.seen++
	if w.seen == max(w.nth, 1) {
		w.failed = true
		return 0, errors.New("broken pipe")
	}
	return len(p), nil
}

// assertWriteFailure fails the test unless the write of what failed in w
// surfaced as runBirdsDue's error, unsilenced: a failed line is a failed run,
// never the exit status the caller reads as the answer.
func assertWriteFailure(t *testing.T, w *failOnPayload, err error, what string) {
	t.Helper()
	if !w.failed {
		t.Fatalf("the command never wrote %s, so no write failed", what)
	}
	if err == nil {
		t.Fatalf("a failed write of %s did not fail the command", what)
	}
	if _, silent := IsSilentExit(err); silent {
		t.Errorf("a failed write of %s exited silently as %v", what, err)
	}
}

func TestBirdsDueReportsAFailedWriteOnEachLine(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		reporters []string
		payload   string
		nth       int
	}{
		{
			name:      "the reporter's line",
			reporters: []string{"owl"},
			payload:   "owl: missing (no daily.json)\n",
			nth:       1,
		},
		{
			name:      "the blank line after a reporter's line",
			reporters: []string{"owl"},
			payload:   "\n",
			nth:       1,
		},
		{
			name:      "the blank line between two reporters",
			reporters: []string{"eagle", "owl"},
			payload:   "\n",
			nth:       2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A town with no reports: every named reporter is due.
			w := &failOnPayload{want: tt.payload, nth: tt.nth}
			assertWriteFailure(t, w, runBirdsDue(w, t.TempDir(), birdsNow, birdreports.MaxAge, tt.reporters), tt.name)
		})
	}
}

func TestBirdsDueReportsAFailedRequestWrite(t *testing.T) {
	t.Parallel()
	// A town with no reports: the reporter is due, so its request is written.
	runtimeDir := t.TempDir()
	w := &failOnPayload{want: birdreports.Request("owl", runtimeDir)}
	assertWriteFailure(t, w, runBirdsDue(w, runtimeDir, birdsNow, birdreports.MaxAge, []string{"owl"}), "the request")
}

func TestBirdsDueReportsAFailedAllFreshWrite(t *testing.T) {
	t.Parallel()
	runtimeDir := t.TempDir()
	writeBirdReport(t, runtimeDir, "dunlin", time.Hour)
	writeBirdReport(t, runtimeDir, "owl", 25*time.Hour)

	w := &failOnPayload{want: "all 2 daily reports are fresh\n"}
	assertWriteFailure(t, w, runBirdsDue(w, runtimeDir, birdsNow, birdreports.MaxAge, []string{"dunlin", "owl"}), "the all-fresh line")
}

func TestBirdsDueNamesAReportItCannotRead(t *testing.T) {
	t.Parallel()
	runtimeDir := t.TempDir()
	reports := filepath.Join(runtimeDir, "eagle", reportdir.ReportsSubdir)
	if err := os.MkdirAll(reports, 0o755); err != nil {
		t.Fatalf("making %s: %v", reports, err)
	}
	if err := os.WriteFile(filepath.Join(reports, reportdir.SidecarName), []byte("{"), 0o644); err != nil {
		t.Fatalf("writing the sidecar: %v", err)
	}

	var out bytes.Buffer
	err := runBirdsDue(&out, runtimeDir, birdsNow, birdreports.MaxAge, []string{"eagle"})
	if code, ok := IsSilentExit(err); !ok || code != 1 {
		t.Fatalf("runBirdsDue = %v, want a silent exit 1 for an unreadable report", err)
	}
	if want := "eagle: unreadable (daily.json is not valid JSON)"; !strings.Contains(out.String(), want) {
		t.Errorf("output does not hold %q:\n%s", want, out.String())
	}
	if !strings.Contains(out.String(), birdreports.Request("eagle", runtimeDir)) {
		t.Error("a reporter with an unreadable report got no request")
	}
}
