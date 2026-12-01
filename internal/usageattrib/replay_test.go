package usageattrib

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/dashboard"
)

// replayBase is the End of the first record a replay test writes.
var replayBase = time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)

// replayRec is a record for bead, kind and workspace, ending at end.
func replayRec(bead, kind, ws string, end time.Time) dashboard.UsageRecord {
	return dashboard.UsageRecord{Bead: bead, Kind: kind, Class: "polecat", Rig: "gastown", Workspace: ws, Start: end.Add(-time.Minute), End: end}
}

// putFile writes rec as the record file at path, without the writer's checks.
func putFile(t *testing.T, path string, rec dashboard.UsageRecord) {
	t.Helper()
	data, err := json.Marshal(storedRecord{UsageRecord: rec, Sessions: []string{"s-" + rec.Bead}})
	if err != nil {
		t.Fatal(err)
	}
	putRaw(t, path, string(data))
}

// putRaw writes data as the file at path, for a file the writer would not produce.
func putRaw(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readRows(t *testing.T, store *beadsfake.Fake) []beads.UsageRecordRow {
	t.Helper()
	rows, err := store.ReadUsageRecords(context.Background(), time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestReplayWritesTheRowsOfFilesWithNoneOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	want := map[[2]string]time.Time{}
	for i, k := range [][2]string{{"gt-a", dashboard.UsageKindWork}, {"gt-a", dashboard.UsageKindOM}, {"gt-b", dashboard.UsageKindWork}} {
		end := replayBase.Add(time.Duration(i) * time.Minute)
		putFile(t, recordPath(dir, k[0], k[1]), replayRec(k[0], k[1], "ws-a", end))
		want[k] = end
	}
	store := beadsfake.New()
	res, err := Replay(context.Background(), dir, store, false)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if res.Files != 3 || res.Written != 3 || res.Skipped() != 0 || len(res.Failed) != 0 {
		t.Fatalf("Replay = %+v, want 3 files, 3 written", res)
	}
	rows := readRows(t, store)
	if len(rows) != 3 {
		t.Fatalf("store holds %d rows, want 3", len(rows))
	}
	for _, row := range rows {
		if end := want[[2]string{row.Record.Bead, row.Record.Kind}]; !row.BuiltAt.Equal(end) {
			t.Errorf("%s/%s row BuiltAt = %v, want its End %v", row.Record.Bead, row.Record.Kind, row.BuiltAt, end)
		}
	}
	again, err := Replay(context.Background(), dir, store, false)
	if err != nil {
		t.Fatalf("second Replay: %v", err)
	}
	rows = readRows(t, store)
	if again.Written != 0 || again.Existing != 3 || len(again.Failed) != 0 || len(rows) != 3 {
		t.Errorf("second Replay = %+v over %d rows, want none written, 3 skipped as existing, 3 rows", again, len(rows))
	}
}

func TestReplaySkipsExistingRowsAndADryRunCountsWhatAnApplyWould(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	putFile(t, recordPath(dir, "gt-a", dashboard.UsageKindWork), replayRec("gt-a", dashboard.UsageKindWork, "ws-a", replayBase))
	putFile(t, recordPath(dir, "gt-a", dashboard.UsageKindOM), replayRec("gt-a", dashboard.UsageKindOM, "ws-a", replayBase.Add(time.Minute)))
	putFile(t, recordPath(dir, "gt-b", dashboard.UsageKindWork), replayRec("gt-b", dashboard.UsageKindWork, "ws-a", replayBase.Add(2*time.Minute)))
	putRaw(t, recordPath(dir, "gt-bad", dashboard.UsageKindWork), "{not a record")
	store, other := beadsfake.New(), beadsfake.New()
	seed := replayRec("gt-a", dashboard.UsageKindWork, "ws-a", replayBase.Add(-time.Hour))
	if err := store.WriteUsageRecord(context.Background(), beads.UsageRecordRow{BuiltAt: seed.End, Record: seed}); err != nil {
		t.Fatal(err)
	}
	// The other store's gt-b work row must not count: the check reads the store it writes to.
	foreign := replayRec("gt-b", dashboard.UsageKindWork, "ws-a", seed.End)
	if err := other.WriteUsageRecord(context.Background(), beads.UsageRecordRow{BuiltAt: foreign.End, Record: foreign}); err != nil {
		t.Fatal(err)
	}
	dry, err := Replay(context.Background(), dir, store, true)
	if err != nil {
		t.Fatalf("dry Replay: %v", err)
	}
	if rows := readRows(t, store); len(rows) != 1 {
		t.Fatalf("the dry run wrote a row: store holds %d", len(rows))
	}
	apply, err := Replay(context.Background(), dir, store, false)
	if err != nil {
		t.Fatalf("apply Replay: %v", err)
	}
	if dry.Files != apply.Files || dry.Written != apply.Written || dry.Skipped() != apply.Skipped() || len(dry.Failed) != len(apply.Failed) {
		t.Errorf("dry run = %+v, apply = %+v; want the same counts", dry, apply)
	}
	if apply.Written != 2 || apply.Existing != 1 || len(apply.Failed) != 1 {
		t.Fatalf("apply = %+v, want 2 written, 1 skipped as existing, 1 failed", apply)
	}
	if rows := readRows(t, store); len(rows) != 3 {
		t.Fatalf("store holds %d rows, want the seed and the 2 written", len(rows))
	}
}

// An old-format file, whose sessions are objects, is skipped under its own
// reason, even when another of its fields is faulty too; a file that parses but
// names no record still fails.
func TestReplaySkipsOldFormatFilesByReason(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	putFile(t, recordPath(dir, "gt-a", dashboard.UsageKindWork), replayRec("gt-a", dashboard.UsageKindWork, "ws-a", replayBase))
	putRaw(t, recordPath(dir, "gt-old", dashboard.UsageKindWork),
		`{"bead":"gt-old","kind":"work","workspace":"ws-a","end":"2026-11-02T10:00:00Z","sessions":[{"id":"s-1","input":5}],"tool_version":"2"}`)
	putRaw(t, recordPath(dir, "gt-oldtypo", dashboard.UsageKindWork),
		`{"bead":"gt-oldtypo","kind":"work","workspace":5,"end":"2026-11-02T10:00:00Z","sessions":[{"id":"s-2"}]}`)
	nameless := recordPath(dir, "gt-bad", dashboard.UsageKindWork)
	putRaw(t, nameless, "null")
	store := beadsfake.New()
	res, err := Replay(context.Background(), dir, store, false)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if res.Files != 4 || res.Written != 1 || res.OldFormat != 2 || res.NoSampleTime != 0 || len(res.Failed) != 1 {
		t.Fatalf("Replay = %+v, want 4 files, 1 written, 2 old format, 1 failed", res)
	}
	if msg := res.Failed[0].Error(); !strings.Contains(msg, nameless) {
		t.Errorf("the failed file = %q, want it to name %s", msg, nameless)
	}
	if rows := readRows(t, store); len(rows) != 1 || rows[0].Record.Bead != "gt-a" {
		t.Fatalf("store holds %d rows, want only gt-a's", len(rows))
	}
}

// A "sessions" that is not an array of objects is not the retired shape: the file
// fails, named, and is never skipped as old format.
func TestReplayFailsSessionsThatAreNotObjectArrays(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	str := recordPath(dir, "gt-str", dashboard.UsageKindWork)
	putRaw(t, str, `{"bead":"gt-str","kind":"work","workspace":"ws-a","end":"2026-11-02T10:00:00Z","sessions":"s-1"}`)
	mixed := recordPath(dir, "gt-mixed", dashboard.UsageKindWork)
	putRaw(t, mixed, `{"bead":"gt-mixed","kind":"work","workspace":"ws-a","end":"2026-11-02T10:00:00Z","sessions":["s-1",{"id":"s-2"}]}`)
	res, err := Replay(context.Background(), dir, beadsfake.New(), false)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if res.Files != 2 || res.Written != 0 || res.OldFormat != 0 || len(res.Failed) != 2 {
		t.Fatalf("Replay = %+v, want 2 files, none written or old format, 2 failed", res)
	}
	for _, path := range []string{str, mixed} {
		named := false
		for _, got := range res.Failed {
			if strings.Contains(got.Error(), path) {
				named = true
				break
			}
		}
		if !named {
			t.Errorf("Failed = %v, want it to name %s", res.Failed, path)
		}
	}
}

// A "sessions" that is a number or a string is not the retired shape: each file
// fails, named, and is never skipped as old format.
func TestReplayFailsSessionsThatAreNotAList(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	num := recordPath(dir, "gt-num", dashboard.UsageKindWork)
	putRaw(t, num, `{"bead":"gt-num","kind":"work","workspace":"ws-a","end":"2026-11-02T10:00:00Z","sessions":5}`)
	str := recordPath(dir, "gt-strval", dashboard.UsageKindWork)
	putRaw(t, str, `{"bead":"gt-strval","kind":"work","workspace":"ws-a","end":"2026-11-02T10:00:00Z","sessions":"s-1"}`)
	res, err := Replay(context.Background(), dir, beadsfake.New(), false)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if res.Files != 2 || res.Written != 0 || res.OldFormat != 0 || len(res.Failed) != 2 {
		t.Fatalf("Replay = %+v, want 2 files, none written or old format, 2 failed", res)
	}
	for _, path := range []string{num, str} {
		named := false
		for _, got := range res.Failed {
			if strings.Contains(got.Error(), path) {
				named = true
				break
			}
		}
		if !named {
			t.Errorf("Failed = %v, want it to name %s", res.Failed, path)
		}
	}
}

// A record with no end time is skipped as having no sample time: the store is
// never asked to write a row for it, and the pass goes on.
func TestReplaySkipsRecordsWithNoEndByReason(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	putFile(t, recordPath(dir, "gt-a", dashboard.UsageKindWork), replayRec("gt-a", dashboard.UsageKindWork, "ws-a", replayBase))
	putRaw(t, recordPath(dir, "gt-noend", dashboard.UsageKindWork),
		`{"bead":"gt-noend","kind":"work","workspace":"ws-a","end":null,"sessions":["s-noend"]}`)
	store := beadsfake.New()
	res, err := Replay(context.Background(), dir, store, false)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if res.Files != 2 || res.Written != 1 || res.NoSampleTime != 1 || res.OldFormat != 0 || len(res.Failed) != 0 {
		t.Fatalf("Replay = %+v, want 2 files, 1 written, 1 no sample time, none failed", res)
	}
	if rows := readRows(t, store); len(rows) != 1 || rows[0].Record.Bead != "gt-a" {
		t.Fatalf("store holds %d rows, want only gt-a's", len(rows))
	}
}

// The pass's three upfront refusals: no record listing, a failed rows read,
// and a rows read that fills its cap all stop it before any write.
func TestReplayReturnsBeforeAnyWriteWhenItCannotListItsInput(t *testing.T) {
	t.Parallel()
	if _, err := Replay(context.Background(), filepath.Join(t.TempDir(), "missing"), beadsfake.New(), false); err == nil {
		t.Error("Replay over a directory with no records succeeded, want its error")
	}
}

func TestReplayRefusesAFailedRowsRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	putFile(t, recordPath(dir, "gt-a", dashboard.UsageKindWork), replayRec("gt-a", dashboard.UsageKindWork, "ws-a", replayBase))
	store := beadsfake.New()
	readErr := errors.New("the sample list did not answer")
	store.FailWith("sample list", readErr)
	res, err := Replay(context.Background(), dir, store, false)
	if !errors.Is(err, readErr) || res.Written != 0 {
		t.Fatalf("Replay with a failed rows read = %+v, %v; want its error and no write", res, err)
	}
	store.FailWith("sample list", nil)
	if rows := readRows(t, store); len(rows) != 0 {
		t.Errorf("store holds %d rows after the failed read, want none", len(rows))
	}
}

// A store holding the cap's worth of rows may hold more, so the duplicate
// check cannot see every row and the pass writes nothing.
func TestReplayRefusesARowsReadThatFillsItsCap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, recordsSubdir), 0o755); err != nil {
		t.Fatal(err)
	}
	store := beadsfake.New()
	row := beads.UsageRecordRow{BuiltAt: replayBase, Record: replayRec("gt-seed", dashboard.UsageKindWork, "ws-a", replayBase)}
	for i := 0; i < replayRowsLimit; i++ {
		if err := store.WriteUsageRecord(context.Background(), row); err != nil {
			t.Fatal(err)
		}
	}
	res, err := Replay(context.Background(), dir, store, false)
	if err == nil || res.Written != 0 {
		t.Fatalf("Replay over %d rows = %+v, %v; want its cap refusal and no write", replayRowsLimit, res, err)
	}
}

// refusingStore is a replay store that refuses every row it is asked to check
// or write, whichever bd op a real store would fail under.
type refusingStore struct {
	*beadsfake.Fake
	refuse error
}

func (s refusingStore) CheckUsageRecordRow(context.Context, beads.UsageRecordRow) error {
	return s.refuse
}

func (s refusingStore) WriteUsageRecord(context.Context, beads.UsageRecordRow) error {
	return s.refuse
}

// A row the store refuses counts failed rather than written, and no row is
// written: a dry run asks the store's own precheck and never its write, and an
// apply is refused by the write.
func TestReplayCountsARefusedRowAsFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		dryRun bool
	}{{"dry run", true}, {"apply", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			refused := recordPath(dir, "gt-a", dashboard.UsageKindWork)
			putFile(t, refused, replayRec("gt-a", dashboard.UsageKindWork, "ws-a", replayBase))
			store := refusingStore{Fake: beadsfake.New(), refuse: errors.New("the store refuses this row")}
			res, err := Replay(context.Background(), dir, store, tc.dryRun)
			if err != nil {
				t.Fatalf("Replay: %v", err)
			}
			if res.Files != 1 || res.Written != 0 || res.Skipped() != 0 || len(res.Failed) != 1 {
				t.Fatalf("Replay = %+v, want 1 file, none written, 1 failed", res)
			}
			if msg := res.Failed[0].Error(); !strings.Contains(msg, refused) || !strings.Contains(msg, store.refuse.Error()) {
				t.Errorf("the failed file = %q, want it to name %s and the store's refusal", msg, refused)
			}
			if rows := readRows(t, store.Fake); len(rows) != 0 {
				t.Errorf("the pass wrote %d rows, want none", len(rows))
			}
		})
	}
}

// A file that cannot be read, does not parse or whose record cannot be filed is counted failed,
// and the pass writes the rows of the rest.
func TestReplayCountsFailedFilesAndWritesTheRest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	putFile(t, recordPath(dir, "gt-a", dashboard.UsageKindWork), replayRec("gt-a", dashboard.UsageKindWork, "ws-a", replayBase))
	unreadable := recordPath(dir, "gt-bad", dashboard.UsageKindWork)
	putRaw(t, unreadable, "{not a record")
	badEnd := recordPath(dir, "gt-badend", dashboard.UsageKindWork)
	putRaw(t, badEnd, `{"bead":"gt-badend","kind":"work","workspace":"ws-a","end":"yesterday","sessions":["s-1"]}`)
	// A record the pass cannot file is a failure too, not a skip.
	refused := recordPath(dir, "gt-empty", dashboard.UsageKindWork)
	putFile(t, refused, replayRec("gt-empty", dashboard.UsageKindWork, "", replayBase))
	// A file that cannot be read is a failure too: a dangling link names no file.
	dangling := recordPath(dir, "gt-gone", dashboard.UsageKindWork)
	if err := os.Symlink(filepath.Join(dir, "no-such-record.json"), dangling); err != nil {
		t.Fatal(err)
	}
	store := beadsfake.New()
	res, err := Replay(context.Background(), dir, store, false)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if res.Files != 5 || res.Written != 1 || res.Skipped() != 0 || len(res.Failed) != 4 {
		t.Fatalf("Replay = %+v, want 5 files, 1 written, 4 failed", res)
	}
	for _, path := range []string{unreadable, badEnd, refused, dangling} {
		named := false
		for _, got := range res.Failed {
			if strings.Contains(got.Error(), path) {
				named = true
				break
			}
		}
		if !named {
			t.Errorf("Failed = %v, want it to name %s", res.Failed, path)
		}
	}
	rows := readRows(t, store)
	if len(rows) != 1 || rows[0].Record.Bead != "gt-a" {
		t.Fatalf("store holds %d rows, want only gt-a's", len(rows))
	}
}
