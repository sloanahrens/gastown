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

// TestFinishReportsTheContainerBeforeTerminating: Finish reports the shared
// container's end before terminating it, which discards that state (gt-5bbmmm).
func TestFinishReportsTheContainerBeforeTerminating(t *testing.T) {
	t.Parallel()
	f := newFakeHarness(t)
	var atTerminate string
	f.terminateDolt = func() error {
		atTerminate = f.stderr.String()
		return nil
	}
	if code := (&Hermetic{host: f.harnessHost}).Finish(1); code != 1 {
		t.Errorf("Finish(1) = %d, want the exit code unchanged at 1", code)
	}
	if want := "shared test Dolt container at exit (test binary exit code 1)"; !strings.Contains(atTerminate, want) {
		t.Errorf("stderr at terminateDolt = %q, want the container report written first", atTerminate)
	}
}
