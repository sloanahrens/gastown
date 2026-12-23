package metrics

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/polecat/spans"
)

// spanClock is a spans clock held at one time, so a start is stamped as the test chose.
type spanClock struct{ at time.Time }

func (c spanClock) Now() time.Time { return c.at }

// recordAttempt writes an attempt through the real store: a start at start, and an
// end at end unless end is zero, which leaves the attempt open.
func recordAttempt(t *testing.T, dir, bead, seat string, start, end time.Time) {
	t.Helper()
	if err := spans.New(dir, spanClock{start}).Start(bead, seat); err != nil {
		t.Fatal(err)
	}
	if !end.IsZero() {
		if err := spans.New(dir, nil).End(bead, seat, spans.ReasonDone, end); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCorpusSpansTableOneRowPerAttemptInBeadThenAttemptOrder(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	dir := spans.DefaultDir(town)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 23, h, m, 0, 0, time.UTC) }
	recordAttempt(t, dir, "gt-aaa", "keeper", at(10, 0), at(10, 1))
	recordAttempt(t, dir, "gt-aaa", "keeper", at(11, 0), at(11, 2).Add(30*time.Second))
	recordAttempt(t, dir, "gt-bbb", "keeper", at(12, 0), time.Time{})

	header, rows, err := buildSpansTable(Env{Town: town, ReadDir: hostDir})
	wantHeader := []string{"bead", "attempt", "seat", "started_at", "secs", "open", "lower_bound"}
	want := []Row{
		{"bead": "gt-aaa", "attempt": "1", "seat": "keeper", "started_at": "2026-12-23T10:00:00Z", "secs": "60", "open": "false", "lower_bound": "false"},
		{"bead": "gt-aaa", "attempt": "2", "seat": "keeper", "started_at": "2026-12-23T11:00:00Z", "secs": "150", "open": "false", "lower_bound": "false"},
		{"bead": "gt-bbb", "attempt": "1", "seat": "keeper", "started_at": "2026-12-23T12:00:00Z", "secs": "0", "open": "true", "lower_bound": "true"},
	}
	if err != nil || !reflect.DeepEqual(header, wantHeader) || !reflect.DeepEqual(rows, want) {
		t.Fatalf("header %v, rows %v, err %v; want %v and %v", header, rows, err, wantHeader, want)
	}
}

func TestCorpusSpansTableSkipsSpacedLogsAndBlanksASentenceSeat(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	dir := spans.DefaultDir(town)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 23, h, m, 0, 0, time.UTC) }
	recordAttempt(t, dir, "gt-good", "keeper", at(10, 0), at(10, 5))
	// The space makes the name an unplain bead, so its readable log is left out.
	recordAttempt(t, dir, "my bead", "keeper", at(10, 0), at(10, 5))
	// The store refuses a seat with a space, so an older writer's log is written by hand.
	legacy := `{"bead":"gt-words","seat":"a sentence with spaces","event":"start","at":"2026-12-23T13:00:00Z"}
{"bead":"gt-words","seat":"a sentence with spaces","event":"end","at":"2026-12-23T13:00:30Z"}
`
	if err := os.WriteFile(filepath.Join(dir, "gt-words.jsonl"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}

	_, rows, err := buildSpansTable(Env{Town: town, ReadDir: hostDir})
	want := []Row{
		{"bead": "gt-good", "attempt": "1", "seat": "keeper", "started_at": "2026-12-23T10:00:00Z", "secs": "300", "open": "false", "lower_bound": "false"},
		{"bead": "gt-words", "attempt": "1", "seat": "", "started_at": "2026-12-23T13:00:00Z", "secs": "30", "open": "false", "lower_bound": "false"},
	}
	if err != nil || !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows %v, err %v; want %v", rows, err, want)
	}
}

func TestCorpusSpansTableUnreadableLogFailsNamingTheBead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	dir := spans.DefaultDir(town)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 23, h, m, 0, 0, time.UTC) }
	recordAttempt(t, dir, "gt-good", "keeper", at(10, 0), at(10, 5))
	// A directory named as a log cannot be summarized, so the table fails naming its bead.
	if err := os.Mkdir(filepath.Join(dir, "gt-dir.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, rows, err := buildSpansTable(Env{Town: town, ReadDir: hostDir})
	if err == nil || !strings.HasPrefix(err.Error(), "spans table: summarize gt-dir: ") || rows != nil {
		t.Fatalf("rows %v, err %v; want no rows and an error naming gt-dir", rows, err)
	}
}

func TestCorpusSpansTableMissingDirectoryIsAnErrorNamingIt(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	dir := spans.DefaultDir(town)
	if _, _, err := buildSpansTable(Env{Town: town, ReadDir: hostDir}); err == nil || !strings.Contains(err.Error(), dir) {
		t.Fatalf("err = %v; want an error naming %s", err, dir)
	}
}

func TestCorpusSpansTableUnsetReadDirNamesTheSeam(t *testing.T) {
	t.Parallel()
	header, rows, err := buildSpansTable(Env{Town: t.TempDir()})
	if header != nil || rows != nil || err == nil || err.Error() != "spans table: Env.ReadDir is unset" {
		t.Fatalf("header %v, rows %v, err %v; want no header, no rows and the error naming Env.ReadDir as unset", header, rows, err)
	}
}

func TestCorpusSpansPublishWritesTheBuiltTable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	spanDir := spans.DefaultDir(town)
	dir := t.TempDir()
	at := func(h, m int) time.Time { return time.Date(2026, 12, 23, h, m, 0, 0, time.UTC) }
	recordAttempt(t, spanDir, "gt-aaa", "keeper", at(10, 0), at(10, 1))

	if err := publishCorpusSpans(Env{Town: town, ReadDir: hostDir}, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "spans.csv"))
	want := "bead,attempt,seat,started_at,secs,open,lower_bound\r\ngt-aaa,1,keeper,2026-12-23T10:00:00Z,60,false,false\r\n"
	if err != nil || string(got) != want {
		t.Errorf("spans.csv = %q, %v; want %q", got, err, want)
	}
}

func TestCorpusSpansPublishRemovesAStaleFileWhenTheSpansDirIsMissing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "spans.csv"), []byte("bead\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publishCorpusSpans(Env{Town: t.TempDir(), ReadDir: hostDir}, dir); err == nil {
		t.Fatal("publishCorpusSpans = nil, want an error for the missing spans directory")
	}
	if _, err := os.Lstat(filepath.Join(dir, "spans.csv")); !os.IsNotExist(err) {
		t.Errorf("spans.csv: %v; want the stale file removed", err)
	}
}

func TestCorpusSpansPublishIsOneCorpusPublisherEntry(t *testing.T) {
	t.Parallel()
	n := 0
	for _, p := range corpusPublishers() {
		if p.Name == "spans.csv" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("corpusPublishers() has %d spans.csv entries, want 1", n)
	}
}
