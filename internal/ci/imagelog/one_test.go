package imagelog_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/ci/imagelog"
	"github.com/steveyegge/gastown/internal/forgejo"
)

// TestRecordRun: a run's log is read into the run's record; a failed log read is that error and no record.
func TestRecordRun(t *testing.T) {
	t.Parallel()
	const log = `2026-11-27T18:00:00Z #0 building with "default" instance
2026-11-27T18:00:02Z #1 [1/1] RUN go build ./cmd/mango
2026-11-27T18:00:04Z #1 DONE 2s
2026-11-27T18:00:06Z #2 naming to forgejo:3000/bot-registry/mango:green-abc 0.0s done`
	jobs := []forgejo.ActionRunJob{{ID: 311, RunID: 91, Name: "images"}}
	run := imagelog.Record{RunID: 91, Commit: "4ea73ad4", Status: "success", Started: time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)}

	t.Run("the run's log is read and its record returned", func(t *testing.T) {
		t.Parallel()
		src := &jobLogSource{jobs: jobs, log: log}
		got, err := imagelog.RecordRun(context.Background(), src, "gastownhall", "gastown", run)
		want := run
		want.Layers = []imagelog.Image{{Name: "mango", Layers: []imagelog.Layer{{Step: imagelog.Step{Key: "#1", Instruction: "RUN go build ./cmd/mango", Seconds: 2}, Rebuilt: imagelog.RebuiltFirst}}}}
		want.Times = imagelog.Times{Total: 6 * time.Second}
		want.BuildTimes = []imagelog.BuildTime{{Image: "mango", Time: 4 * time.Second}}
		if err != nil || !reflect.DeepEqual(got, want) || src.logJobID != 311 {
			t.Fatalf("RecordRun = %+v, %v read from job %d; want %+v, nil from job 311", got, err, src.logJobID, want)
		}
	})

	t.Run("a failed log read returns the error and no record", func(t *testing.T) {
		t.Parallel()
		base := errors.New("log expired")
		got, err := imagelog.RecordRun(context.Background(), &jobLogSource{jobs: jobs, logErr: base}, "gastownhall", "gastown", run)
		if !errors.Is(err, base) || !reflect.DeepEqual(got, imagelog.Record{}) {
			t.Fatalf("RecordRun = %+v, %v; want no record and an error wrapping %v", got, err, base)
		}
	})
}
