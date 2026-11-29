package imagelog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/imagevalues"
)

// collectSource is a CollectReader over runs; jobErr[id] fails the job list of run id.
type collectSource struct {
	runs    []forgejo.ActionRun
	listErr error
	jobErr  map[int64]error
}

func (s *collectSource) ListRuns(context.Context, string, string, forgejo.RunFilter) (*forgejo.RunList, error) {
	return &forgejo.RunList{Runs: s.runs}, s.listErr
}

func (s *collectSource) ListRunJobs(_ context.Context, _, _ string, runID int64) ([]forgejo.ActionRunJob, error) {
	if err := s.jobErr[runID]; err != nil {
		return nil, err
	}
	return []forgejo.ActionRunJob{{ID: runID, RunID: runID}}, nil
}

func (s *collectSource) JobLogs(context.Context, string, string, int64) (string, error) {
	return "", nil
}

// sizedSource is a CollectReader whose runs and jobs are collectSource's, and whose job logs are logs[jobID].
type sizedSource struct {
	collectSource
	logs map[int64]string
}

func (s *sizedSource) JobLogs(_ context.Context, _, _ string, jobID int64) (string, error) {
	return s.logs[jobID], nil
}

// collectRun is a finished images run whose commit names its ID.
func collectRun(id int64) forgejo.ActionRun {
	return forgejo.ActionRun{ID: id, Status: "success", WorkflowID: ".forgejo/workflows/images.yml", CommitSHA: fmt.Sprintf("sha-%d", id), Started: "2026-11-27T18:00:00Z"}
}

// ledgerRecords returns the records in l's live file, in file order.
func ledgerRecords(t *testing.T, l *Ledger) []Record {
	t.Helper()
	data, err := os.ReadFile(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var recs []Record
	for dec := json.NewDecoder(bytes.NewReader(data)); dec.More(); {
		var rec Record
		if err := dec.Decode(&rec); err != nil {
			t.Fatal(err)
		}
		recs = append(recs, rec)
	}
	return recs
}

func recordIDs(recs []Record) []int64 {
	var ids []int64
	for _, r := range recs {
		ids = append(ids, r.RunID)
	}
	return ids
}

// TestCollect: each picked run is recorded once, and a second pass records only the runs the first left.
func TestCollect(t *testing.T) {
	t.Parallel()
	var runs []forgejo.ActionRun
	for id := int64(1); id <= 7; id++ {
		runs = append(runs, collectRun(id))
	}
	l, _ := newTestLedger(t)
	src := &collectSource{runs: runs}
	for pass, want := range [][]int64{{7, 6, 5, 4, 3}, {7, 6, 5, 4, 3, 2, 1}} {
		if err := Collect(context.Background(), src, l, "gastownhall", "gastown"); err != nil {
			t.Fatalf("Collect pass %d: %v", pass+1, err)
		}
		recs := ledgerRecords(t, l)
		if got := recordIDs(recs); !slices.Equal(got, want) {
			t.Fatalf("pass %d ledger holds runs %v, want %v", pass+1, got, want)
		}
		for _, r := range recs {
			if r.Commit != fmt.Sprintf("sha-%d", r.RunID) || !r.Started.Equal(time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)) {
				t.Errorf("run %d recorded as commit %q started %v", r.RunID, r.Commit, r.Started)
			}
		}
	}
}

// TestCollectSizesPushedImages: a successful run's record holds the size of each image its log pushed, with the bytes
// new against the newest earlier record of that image. Run 1 is in the ledger already, so it is the earlier record:
// run 3's daemon layers lb and lc, of which lb was in run 1, leave lc (30) new of 80 bytes. The polecat image has no
// earlier record, so all of its 40 bytes are new.
func TestCollectSizesPushedImages(t *testing.T) {
	t.Parallel()
	dD, dP := testDigest("1"), testDigest("2")
	la, lb, lc, ld := testDigest("a"), testDigest("b"), testDigest("c"), testDigest("d")
	images := pushedReader{
		layers: map[string][]string{dD: {lb, lc}, dP: {ld}},
		bytes:  map[string]int64{la: 100, lb: 50, lc: 30, ld: 40},
	}
	l, _ := newTestLedger(t)
	if err := l.Append(Record{RunID: 1, Images: []PushedImage{{Name: imagevalues.DaemonImage, Layers: []string{la, lb}}}}); err != nil {
		t.Fatal(err)
	}
	src := &sizedSource{
		collectSource: collectSource{runs: []forgejo.ActionRun{collectRun(3), collectRun(1)}},
		logs:          map[int64]string{3: "IMAGE daemon green " + dD + "\nIMAGE polecat green " + dP + "\n"},
	}
	if err := CollectSized(context.Background(), src, l, "gastownhall", "gastown", images); err != nil {
		t.Fatalf("CollectSized: %v", err)
	}
	recs := ledgerRecords(t, l)
	if got := recordIDs(recs); !slices.Equal(got, []int64{1, 3}) {
		t.Fatalf("ledger holds runs %v, want [1 3]", got)
	}
	want := []PushedImage{
		{Name: imagevalues.DaemonImage, Size: int64p(80), NewBytes: int64p(30), Layers: []string{lb, lc}},
		{Name: imagevalues.PolecatImage, Size: int64p(40), NewBytes: int64p(40), Layers: []string{ld}},
	}
	if got := recs[1].Images; !reflect.DeepEqual(got, want) {
		t.Errorf("run 3 images = %+v, want %+v", got, want)
	}
}

// neverImages is an ImageReader that fails the test if it is asked to size an image.
type neverImages struct{ t *testing.T }

func (n neverImages) Sizes(_ context.Context, image, digest string, _ []string) (Sizes, error) {
	n.t.Errorf("sized %s at %s, want no manifest read for a failed run", image, digest)
	return Sizes{}, nil
}

// TestCollectRecordsAnUnreadableImage: an image whose manifest the reader refuses is recorded with that error and no
// figures, while the run's other image keeps its figures; a failed run's log names an image, but the reader is not
// asked to size it.
func TestCollectRecordsAnUnreadableImage(t *testing.T) {
	t.Parallel()
	dD, dP := testDigest("1"), testDigest("2")
	ld := testDigest("d")
	refusal := errors.New("the registry answered HTTP 500")
	images := pushedReader{
		layers: map[string][]string{dP: {ld}},
		bytes:  map[string]int64{ld: 40},
		errs:   map[string]error{dD: refusal},
	}
	l, _ := newTestLedger(t)
	src := &sizedSource{
		collectSource: collectSource{runs: []forgejo.ActionRun{collectRun(7)}},
		logs:          map[int64]string{7: "IMAGE daemon green " + dD + "\nIMAGE polecat green " + dP + "\n"},
	}
	if err := CollectSized(context.Background(), src, l, "gastownhall", "gastown", images); err != nil {
		t.Fatalf("CollectSized run 7: %v", err)
	}
	recs := ledgerRecords(t, l)
	if got := recordIDs(recs); !slices.Equal(got, []int64{7}) {
		t.Fatalf("ledger holds runs %v, want [7]: a refused manifest still records its run", got)
	}
	want := []PushedImage{
		{Name: imagevalues.DaemonImage, Error: refusal.Error()},
		{Name: imagevalues.PolecatImage, Size: int64p(40), NewBytes: int64p(40), Layers: []string{ld}},
	}
	if got := recs[0].Images; !reflect.DeepEqual(got, want) {
		t.Errorf("run 7 images = %+v, want %+v", got, want)
	}

	t.Run("a failed run reads no manifest", func(t *testing.T) {
		t.Parallel()
		failed := collectRun(7)
		failed.Status = "failure"
		src := &sizedSource{
			collectSource: collectSource{runs: []forgejo.ActionRun{failed}},
			logs:          map[int64]string{7: "IMAGE daemon green " + dD + "\n"},
		}
		l, _ := newTestLedger(t)
		if err := CollectSized(context.Background(), src, l, "gastownhall", "gastown", neverImages{t}); err != nil {
			t.Fatalf("CollectSized: %v", err)
		}
		recs := ledgerRecords(t, l)
		if len(recs) != 1 || recs[0].Images != nil {
			t.Fatalf("ledger = %+v, want the failed run recorded with no image figures", recs)
		}
	})
}

// TestCollectErrors: a failed read or record is returned, and a failed run does not stop the others.
func TestCollectErrors(t *testing.T) {
	t.Parallel()
	base := errors.New("refused")
	t.Run("a failed list read returns its error and records nothing", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		err := Collect(context.Background(), &collectSource{runs: []forgejo.ActionRun{collectRun(1)}, listErr: base}, l, "gastownhall", "gastown")
		if !errors.Is(err, base) || len(ledgerRecords(t, l)) != 0 {
			t.Errorf("Collect = %v with ledger %v, want %v and no record", err, recordIDs(ledgerRecords(t, l)), base)
		}
	})
	t.Run("an unreadable ledger returns its error and records nothing", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		if err := os.MkdirAll(l.path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := Collect(context.Background(), &collectSource{runs: []forgejo.ActionRun{collectRun(1)}}, l, "gastownhall", "gastown"); err == nil {
			t.Error("Collect returned no error for an unreadable ledger")
		}
	})
	t.Run("a failed run's error is returned after the other runs are recorded", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		src := &collectSource{runs: []forgejo.ActionRun{collectRun(3), collectRun(2), collectRun(1)}, jobErr: map[int64]error{2: base}}
		if err := Collect(context.Background(), src, l, "gastownhall", "gastown"); !errors.Is(err, base) {
			t.Errorf("Collect error = %v, want one wrapping %v", err, base)
		}
		if got := recordIDs(ledgerRecords(t, l)); !slices.Equal(got, []int64{3, 1}) {
			t.Errorf("ledger holds runs %v, want [3 1]", got)
		}
	})
	t.Run("a refused append on every run returns every run's error", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		l.write = func(*os.File, []byte) (int, error) { return 0, base }
		err := Collect(context.Background(), &collectSource{runs: []forgejo.ActionRun{collectRun(2), collectRun(1)}}, l, "gastownhall", "gastown")
		if err == nil || !errors.Is(err, base) || strings.Count(err.Error(), "append run") != 2 {
			t.Errorf("Collect error = %v, want both runs' append errors wrapping %v", err, base)
		}
	})
	t.Run("a started time that is not RFC3339 leaves that run unrecorded", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		bad := collectRun(2)
		bad.Started = "yesterday"
		err := Collect(context.Background(), &collectSource{runs: []forgejo.ActionRun{bad, collectRun(1)}}, l, "gastownhall", "gastown")
		if err == nil || !strings.Contains(err.Error(), "run 2 started time") || !slices.Equal(recordIDs(ledgerRecords(t, l)), []int64{1}) {
			t.Errorf("Collect error = %v, want run 2's started error with only run 1 recorded", err)
		}
	})
	t.Run("an unset started time is recorded as the zero time", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		unstarted := collectRun(1)
		unstarted.Started = ""
		if err := Collect(context.Background(), &collectSource{runs: []forgejo.ActionRun{unstarted}}, l, "gastownhall", "gastown"); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if recs := ledgerRecords(t, l); len(recs) != 1 || !recs[0].Started.IsZero() {
			t.Errorf("ledger = %+v, want run 1 with the zero started time", recs)
		}
	})
	t.Run("a sized pass with no image reader returns an error and records nothing", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		err := CollectSized(context.Background(), &collectSource{runs: []forgejo.ActionRun{collectRun(1)}}, l, "gastownhall", "gastown", nil)
		if err == nil || len(ledgerRecords(t, l)) != 0 {
			t.Errorf("CollectSized with no image reader = %v with ledger %v, want an error and no record", err, recordIDs(ledgerRecords(t, l)))
		}
	})
	t.Run("a sized pass with a torn ledger line returns an error and leaves the ledger as it was", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		// Append makes the ledger's directory; the torn bytes then replace its file.
		if err := l.Append(Record{RunID: 2}); err != nil {
			t.Fatal(err)
		}
		torn := []byte("{\"run_id\":2,\"commit\":\n")
		if err := os.WriteFile(l.path, torn, 0o644); err != nil {
			t.Fatal(err)
		}
		err := CollectSized(context.Background(), &collectSource{runs: []forgejo.ActionRun{collectRun(1)}}, l, "gastownhall", "gastown", pushedReader{})
		got, readErr := os.ReadFile(l.path)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if err == nil || !bytes.Equal(got, torn) {
			t.Errorf("CollectSized = %v with ledger %q, want an error and the torn line unchanged", err, got)
		}
	})
	t.Run("a sized pass whose job cannot be read returns the error and records nothing", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		src := &collectSource{runs: []forgejo.ActionRun{collectRun(1)}, jobErr: map[int64]error{1: base}}
		err := CollectSized(context.Background(), src, l, "gastownhall", "gastown", pushedReader{})
		if !errors.Is(err, base) || len(ledgerRecords(t, l)) != 0 {
			t.Errorf("CollectSized = %v with ledger %v, want %v and no record", err, recordIDs(ledgerRecords(t, l)), base)
		}
	})
	t.Run("a sized pass with a refused append on every run returns every run's error", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		l.write = func(*os.File, []byte) (int, error) { return 0, base }
		err := CollectSized(context.Background(), &collectSource{runs: []forgejo.ActionRun{collectRun(2), collectRun(1)}}, l, "gastownhall", "gastown", pushedReader{})
		if err == nil || !errors.Is(err, base) || strings.Count(err.Error(), "append run") != 2 {
			t.Errorf("CollectSized error = %v, want both runs' append errors wrapping %v", err, base)
		}
	})
	t.Run("a sized pass leaves a run with a started time that is not RFC3339 unrecorded", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		bad := collectRun(2)
		bad.Started = "yesterday"
		err := CollectSized(context.Background(), &collectSource{runs: []forgejo.ActionRun{bad}}, l, "gastownhall", "gastown", pushedReader{})
		if err == nil || !strings.Contains(err.Error(), "run 2 started time") || len(ledgerRecords(t, l)) != 0 {
			t.Errorf("CollectSized error = %v, want run 2's started error and no record", err)
		}
	})
}
