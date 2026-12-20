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
)

type renewFailingWriter struct{ writes int }

func (w *renewFailingWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, errors.New("pipe closed")
}
func TestTownDeployerServeReportApplyRenewal(t *testing.T) {
	t.Parallel()
	names := []string{"an error prints one line", "a multi-line error is folded onto one line", "a nil error prints nothing"}
	errs := []error{errors.New("renew failed"), errors.New("renew failed:\n  token expired"), nil}
	wants := []string{"deployer: apply certificate renewal failed: renew failed\n", "deployer: apply certificate renewal failed: renew failed: token expired\n", ""}
	for i, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			reportApplyRenewal(&out, errs[i])
			if out.String() != wants[i] {
				t.Errorf("reportApplyRenewal = %q, want %q", out.String(), wants[i])
			}
		})
	}
}
func TestTownDeployerServeReportApplyRenewalFailedWriter(t *testing.T) {
	t.Parallel()
	out := &renewFailingWriter{}
	reportApplyRenewal(out, errors.New("renew failed"))
	if out.writes != 1 {
		t.Errorf("writes = %d, want 1", out.writes)
	}
}

// renewSeamLog records, in call order, the renewal seam and the request read a run makes; renewErr is
// what the seam returns. read is the run's readFile seam, so the request read is the inbox read.
type renewSeamLog struct {
	order    []string
	renewErr error
}

func (l *renewSeamLog) renew(context.Context, io.Writer) error {
	l.order = append(l.order, "renew")
	return l.renewErr
}

func (l *renewSeamLog) read(path string) ([]byte, error) {
	l.order = append(l.order, "read")
	return os.ReadFile(path)
}

func TestTownDeployerServeRenewBeforeInbox(t *testing.T) {
	t.Parallel()

	t.Run("renews once, before the inbox is read, then answers the request", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		writeServeRequest(t, inbox, serveOlderID)
		seam := &renewSeamLog{}
		var out bytes.Buffer
		env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: &serveFakeSteps{}, now: serveClock, out: &out, readFile: seam.read, renew: seam.renew}

		if err := runTownDeployerServeIn(context.Background(), env); err != nil {
			t.Fatalf("runTownDeployerServeIn = %v", err)
		}
		if !slices.Equal(seam.order, []string{"renew", "read"}) {
			t.Errorf("the run called %v, want the renewal once, then the inbox read", seam.order)
		}
	})

	t.Run("a refused run without --once makes no renewal call", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		writeServeRequest(t, inbox, serveOlderID)
		seam := &renewSeamLog{}
		var out bytes.Buffer
		env := townDeployerServeEnv{inbox: inbox, answers: answers, state: state, steps: &serveFakeSteps{}, now: serveClock, out: &out, readFile: seam.read, renew: seam.renew}

		if err := runTownDeployerServeIn(context.Background(), env); err == nil {
			t.Fatal("runTownDeployerServeIn = nil, want the refusal without --once")
		}
		if len(seam.order) != 0 {
			t.Errorf("the refused run called %v, want no call", seam.order)
		}
	})

	t.Run("a nil renew prints only the request's own lines", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		writeServeRequest(t, inbox, serveOlderID)
		var out bytes.Buffer
		env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: &serveFakeSteps{}, now: serveClock, out: &out}

		if err := runTownDeployerServeIn(context.Background(), env); err != nil {
			t.Fatalf("runTownDeployerServeIn = %v", err)
		}
		wantOut := "id: " + serveOlderID + "\nstatus: proposed\nanswer: " + filepath.Join(answers, serveOlderID+".json") + "\n"
		if out.String() != wantOut {
			t.Errorf("the command printed %q, want %q", out.String(), wantOut)
		}
	})

	t.Run("a renewal error prints its line and the request is still answered", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		writeServeRequest(t, inbox, serveOlderID)
		seam := &renewSeamLog{renewErr: errors.New("renew failed:\n  token expired")}
		var out bytes.Buffer
		env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: &serveFakeSteps{}, now: serveClock, out: &out, readFile: seam.read, renew: seam.renew}

		if err := runTownDeployerServeIn(context.Background(), env); err != nil {
			t.Fatalf("runTownDeployerServeIn = %v", err)
		}
		wantOut := "deployer: apply certificate renewal failed: renew failed: token expired\n" + "id: " + serveOlderID + "\nstatus: proposed\nanswer: " + filepath.Join(answers, serveOlderID+".json") + "\n"
		if out.String() != wantOut {
			t.Errorf("the command printed %q, want %q", out.String(), wantOut)
		}
	})

	t.Run("a renewal error whose line cannot be written still answers the request", func(t *testing.T) {
		t.Parallel()
		inbox, answers, state := newServeTestDirs(t)
		writeServeRequest(t, inbox, serveOlderID)
		seam := &renewSeamLog{renewErr: errors.New("renew failed")}
		env := townDeployerServeEnv{once: true, inbox: inbox, answers: answers, state: state, steps: &serveFakeSteps{}, now: serveClock, out: serveFailingWriter{}, readFile: seam.read, renew: seam.renew}

		// The run's own status line cannot be written either, so that write error is the run's error.
		err := runTownDeployerServeIn(context.Background(), env)
		if err == nil || !strings.Contains(err.Error(), "printing its status failed") {
			t.Errorf("runTownDeployerServeIn = %v, want the status line's write error", err)
		}
		if _, statErr := os.Stat(filepath.Join(answers, serveOlderID+".json")); statErr != nil {
			t.Errorf("the answer was not written: %v", statErr)
		}
		if got := serveNames(t, filepath.Join(state, "done")); !slices.Equal(got, []string{serveOlderID + ".json"}) {
			t.Errorf("done holds %v, want the request's record", got)
		}
	})
}

func TestTownDeployerServeRenew(t *testing.T) {
	t.Parallel()
	t.Run("the gt-sbx cluster gets no renewal", func(t *testing.T) {
		t.Parallel()
		if f := serveRenew(clusterSbx, func(context.Context, townDeployerRenewEnv) error { return nil }); f != nil {
			t.Error("serveRenew(gt-sbx) = non-nil, want no renewal")
		}
	})
	t.Run("the control cluster renews apply when due in a 480-hour window and returns the run's error", func(t *testing.T) {
		t.Parallel()
		wantErr := errors.New("renew failed")
		calls := 0
		var got townDeployerRenewEnv
		var out bytes.Buffer
		renew := serveRenew(clusterControl, func(_ context.Context, s townDeployerRenewEnv) error { calls++; got = s; return wantErr })
		if renew == nil {
			t.Fatal("serveRenew(gt-control) = nil, want the apply renewal")
		}
		err := renew(t.Context(), &out)
		if calls != 1 || got.identity != "apply" || !got.ifDue || got.window != 480*time.Hour || got.out != &out || !errors.Is(err, wantErr) {
			t.Errorf("calls=%d identity=%q ifDue=%v window=%s outGiven=%v err=%v; want one apply renewal, --if-due, 480h, the given output, and the run's error", calls, got.identity, got.ifDue, got.window, got.out == &out, err)
		}
	})
	t.Run("an unknown cluster refuses to renew", func(t *testing.T) {
		t.Parallel()
		calls := 0
		renew := serveRenew("gt-prod", func(context.Context, townDeployerRenewEnv) error { calls++; return nil })
		if renew == nil {
			t.Fatal("serveRenew(gt-prod) = nil, want a refusal")
		}
		if err := renew(t.Context(), &bytes.Buffer{}); err == nil || calls != 0 {
			t.Errorf("serveRenew(gt-prod) = %v after %d calls, want a refusal and no renewal", err, calls)
		}
	})
}
