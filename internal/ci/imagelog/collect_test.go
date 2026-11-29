package imagelog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/forgejo"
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
}
