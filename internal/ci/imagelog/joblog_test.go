package imagelog

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/forgejo"
)

type jobLogSource struct {
	jobs      []forgejo.ActionRunJob
	listErr   error
	log       string
	logErr    error
	logCalled bool
	logJobID  int64
}

func (s *jobLogSource) ListRunJobs(context.Context, string, string, int64) ([]forgejo.ActionRunJob, error) {
	return s.jobs, s.listErr
}

func (s *jobLogSource) JobLogs(_ context.Context, _, _ string, jobID int64) (string, error) {
	s.logCalled = true
	s.logJobID = jobID
	return s.log, s.logErr
}

func TestJobLog(t *testing.T) {
	t.Parallel()
	jobs := []forgejo.ActionRunJob{{ID: 311, RunID: 91, Name: "images"}}
	t.Run("the run's job's log comes back", func(t *testing.T) {
		t.Parallel()
		src := &jobLogSource{jobs: jobs, log: "layer cached"}
		got, err := RunJobLog(context.Background(), src, "gastownhall", "gastown", 91)
		if err != nil || got != "layer cached" || src.logJobID != 311 {
			t.Fatalf("RunJobLog = %q, %v read from job %d; want the log of job 311, nil", got, err, src.logJobID)
		}
	})
	t.Run("a failed log read is an error naming the run", func(t *testing.T) {
		t.Parallel()
		base := errors.New("log expired")
		_, err := RunJobLog(context.Background(), &jobLogSource{jobs: jobs, logErr: base}, "gastownhall", "gastown", 91)
		if !errors.Is(err, base) || !strings.Contains(err.Error(), "run 91") {
			t.Fatalf("RunJobLog error = %v; want one wrapping %v and naming run 91", err, base)
		}
	})
	t.Run("a failed job list is passed on without a log read", func(t *testing.T) {
		t.Parallel()
		base := errors.New("server refused")
		src := &jobLogSource{listErr: base}
		_, err := RunJobLog(context.Background(), src, "gastownhall", "gastown", 91)
		if !errors.Is(err, base) || src.logCalled {
			t.Fatalf("RunJobLog error = %v, log read %t; want %v passed on and no log read", err, src.logCalled, base)
		}
	})
	t.Run("a run with no job is passed on without a log read", func(t *testing.T) {
		t.Parallel()
		src := &jobLogSource{}
		_, err := RunJobLog(context.Background(), src, "gastownhall", "gastown", 91)
		if err == nil || !strings.Contains(err.Error(), "run 91 has no job") || src.logCalled {
			t.Fatalf("RunJobLog error = %v, log read %t; want an error naming run 91 with no job and no log read", err, src.logCalled)
		}
	})
}
