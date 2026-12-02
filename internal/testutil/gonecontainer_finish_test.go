package testutil

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestReportContainerAtFinish: a failing run names its exit code, the shared
// container's end and its log tail; a passing run writes nothing (gt-5bbmmm).
func TestReportContainerAtFinish(t *testing.T) {
	t.Parallel()
	finished := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	state := func(context.Context) (string, int, bool, time.Time, error) {
		return "exited", 137, true, finished, nil
	}
	logTail := func(context.Context) (string, error) { return "Server ready.", nil }
	for _, tc := range []struct {
		name string
		code int
		want []string
	}{
		{"passing run", 0, nil},
		{"failing run", 3, []string{"shared test Dolt container at exit (test binary exit code 3): ",
			"status exited, exit code 137, OOM-killed", "finished " + finished.UTC().Format(time.RFC3339), "Server ready."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			reportContainerAtFinish(&out, tc.code, state, logTail)
			if tc.want == nil && out.Len() != 0 {
				t.Errorf("reportContainerAtFinish(code 0) wrote %q, want nothing", out.String())
			}
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("reportContainerAtFinish() = %q, want it to name %q", out.String(), want)
				}
			}
		})
	}
}

// TestReportContainerAtFinishNoContainerAndReadFailure: a nil state names no
// container, and a failed state read is text inside the report, not a skip.
func TestReportContainerAtFinishNoContainerAndReadFailure(t *testing.T) {
	t.Parallel()
	t.Run("no container", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		reportContainerAtFinish(&out, 1, nil, nil)
		want := "shared test Dolt container at exit (test binary exit code 1): no shared Dolt container was started"
		if got := strings.TrimSpace(out.String()); got != want {
			t.Errorf("reportContainerAtFinish() = %q, want %q", got, want)
		}
	})
	t.Run("state read fails", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		reportContainerAtFinish(&out, 1, func(context.Context) (string, int, bool, time.Time, error) {
			return "", 0, false, time.Time{}, errors.New("no such container")
		}, nil)
		for _, want := range []string{"exit code 1): ", "container state unavailable: no such container"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("reportContainerAtFinish() = %q, want it to name %q", out.String(), want)
			}
		}
	})
}

// exitedContainer is a shared container that exited with code 137 and was
// OOM-killed, with a log tail of its last line (gt-5bbmmm).
func exitedContainer() (containerState, containerLog) {
	finished := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	state := func(context.Context) (string, int, bool, time.Time, error) {
		return "exited", 137, true, finished, nil
	}
	logTail := func(context.Context) (string, error) { return "Server ready.", nil }
	return state, logTail
}

// exitedDetail is the state line exitedContainer reports.
const exitedDetail = "status exited, exit code 137, OOM-killed, finished 2026-12-01T12:00:00Z"

// TestFinishReportsTheContainerEnd: Finish takes the shared container's reads
// through the host seam and writes the end it names, after the exit code is
// final (gt-5bbmmm). Without a container the report names none.
func TestFinishReportsTheContainerEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reads func() (containerState, containerLog)
		want  []string
	}{
		{"exited container", func() (containerState, containerLog) { return exitedContainer() },
			[]string{"shared test Dolt container at exit (test binary exit code 3): " + exitedDetail, "Server ready."}},
		{"no container", func() (containerState, containerLog) { return nil, nil },
			[]string{"shared test Dolt container at exit (test binary exit code 3): no shared Dolt container was started"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeHarness(t)
			f.containerReads = tc.reads
			if code := (&Hermetic{host: f.harnessHost}).Finish(3); code != 3 {
				t.Errorf("Finish(3) = %d, want the exit code unchanged at 3", code)
			}
			for _, want := range tc.want {
				if !strings.Contains(f.stderr.String(), want) {
					t.Errorf("stderr = %q, want it to contain %q", f.stderr.String(), want)
				}
			}
		})
	}
}

// TestFinishReadsTheContainerBeforeTerminating: the container's state is read
// while it still exists, so the report names its end after terminateDolt has
// removed it (gt-5bbmmm).
func TestFinishReadsTheContainerBeforeTerminating(t *testing.T) {
	t.Parallel()
	f := newFakeHarness(t)
	terminated := false
	var readOnce, readAfterTerminate bool
	f.terminateDolt = func() error {
		terminated = true
		return nil
	}
	f.containerReads = func() (containerState, containerLog) {
		state := func(context.Context) (string, int, bool, time.Time, error) {
			readOnce = true
			readAfterTerminate = terminated
			return "exited", 137, true, time.Time{}, nil
		}
		return state, nil
	}
	(&Hermetic{host: f.harnessHost}).Finish(1)
	if !readOnce {
		t.Fatal("Finish never read the container's state")
	}
	if readAfterTerminate {
		t.Error("the container's state was read after terminateDolt, want it read before")
	}
}

// TestFinishReportsWhenTerminationTurnsTheCodeNonZero: a passing run whose
// container fails to terminate exits 1, and the report still names that
// exit code and the container's end (gt-5bbmmm).
func TestFinishReportsWhenTerminationTurnsTheCodeNonZero(t *testing.T) {
	t.Parallel()
	f := newFakeHarness(t)
	f.terminateDolt = func() error { return errors.New("container stuck") }
	f.containerReads = func() (containerState, containerLog) { return exitedContainer() }
	if code := (&Hermetic{host: f.harnessHost}).Finish(0); code != 1 {
		t.Errorf("Finish(0) = %d, want 1 when the container fails to terminate", code)
	}
	if want := "shared test Dolt container at exit (test binary exit code 1): " + exitedDetail; !strings.Contains(f.stderr.String(), want) {
		t.Errorf("stderr = %q, want it to contain %q", f.stderr.String(), want)
	}
}
