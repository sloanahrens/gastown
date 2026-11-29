package imagelog

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/forgejo"
)

type jobLister struct {
	jobs []forgejo.ActionRunJob
	err  error
}

func (l jobLister) ListRunJobs(context.Context, string, string, int64) ([]forgejo.ActionRunJob, error) {
	return l.jobs, l.err
}

func TestRunJob(t *testing.T) {
	t.Parallel()
	t.Run("the run's job comes back", func(t *testing.T) {
		t.Parallel()
		got, err := RunJob(context.Background(), jobLister{jobs: []forgejo.ActionRunJob{{ID: 311, RunID: 91, Name: "images"}}}, "gastownhall", "gastown", 91)
		if err != nil || got.ID != 311 {
			t.Fatalf("RunJob = %+v, %v; want job 311, nil", got, err)
		}
	})
	t.Run("a failed list is an error naming the run", func(t *testing.T) {
		t.Parallel()
		base := errors.New("server refused")
		_, err := RunJob(context.Background(), jobLister{err: base}, "gastownhall", "gastown", 91)
		if !errors.Is(err, base) || !strings.Contains(err.Error(), "run 91") {
			t.Fatalf("RunJob error = %v; want one wrapping %v and naming run 91", err, base)
		}
	})
	t.Run("a run with no job is an error naming the run", func(t *testing.T) {
		t.Parallel()
		_, err := RunJob(context.Background(), jobLister{}, "gastownhall", "gastown", 91)
		if err == nil || !strings.Contains(err.Error(), "run 91 has no job") {
			t.Fatalf("RunJob error = %v; want an error naming run 91 with no job", err)
		}
	})
}
