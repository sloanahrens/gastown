package testutil

import (
	"errors"
	"fmt"
	"testing"
)

// TestRequireDoltContainerWith: the opt-in skips before any seam runs, a
// missing engine fails without a start, a failed start fails with its error,
// and a successful start runs once and returns without a failure.
func TestRequireDoltContainerWith(t *testing.T) {
	t.Parallel()

	t.Run("the opt-in is unset", func(t *testing.T) {
		t.Parallel()
		calls := 0
		t.Cleanup(func() {
			if !t.Skipped() {
				t.Error("requireDoltContainerWith returned without skipping")
			}
			if calls != 0 {
				t.Errorf("a seam ran %d times with the opt-in unset, want none", calls)
			}
		})
		requireDoltContainerWith(&doltFatalRecorder{TB: t}, newMapEnv(),
			func() bool { calls++; return true }, func() error { calls++; return nil },
			func(testing.TB) { calls++ })
	})

	startErr := errors.New("container port not mapped")
	startFailed := fmt.Sprintf("Dolt container setup failed (%s=1 opted in, so a missing container fails): %v", DockerTestsEnv, startErr)
	for _, tt := range []struct {
		name, want string
		docker     bool
		start      error
		starts     int
	}{
		{"the container engine is unavailable", dockerMissingMsg, false, nil, 0},
		{"the start returns an error", startFailed, true, startErr, 1},
		{"the start succeeds", "", true, nil, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := &doltFatalRecorder{TB: t}
			starts := 0
			requireDoltContainerWith(rec, newMapEnv(DockerTestsEnv+"=1"),
				func() bool { return tt.docker },
				func() error { starts++; return tt.start },
				func(testing.TB) {})
			if starts != tt.starts {
				t.Errorf("start ran %d times, want %d", starts, tt.starts)
			}
			if rec.msg != tt.want {
				t.Errorf("failure = %q, want %q", rec.msg, tt.want)
			}
		})
	}
}

// TestRequireDoltContainerWithCallsTheCheck: the check runs once, with the test
// it was given, only after a start that succeeded; an opt-out, a missing engine
// and a failed start never reach it.
func TestRequireDoltContainerWithCallsTheCheck(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		opts   []string
		docker bool
		start  error
		want   int
	}{
		{"the opt-in is unset", nil, false, nil, 0},
		{"the container engine is unavailable", []string{DockerTestsEnv + "=1"}, false, nil, 0},
		{"the start fails", []string{DockerTestsEnv + "=1"}, true, errors.New("container port not mapped"), 0},
		{"the start succeeds", []string{DockerTestsEnv + "=1"}, true, nil, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := &doltFatalRecorder{TB: t}
			calls, withRec := 0, true
			t.Cleanup(func() {
				if calls != tt.want || !withRec {
					t.Errorf("check ran %d times with the recorder (%t), want %d", calls, withRec, tt.want)
				}
			})
			requireDoltContainerWith(rec, newMapEnv(tt.opts...),
				func() bool { return tt.docker },
				func() error { return tt.start },
				func(tb testing.TB) { calls++; withRec = withRec && tb == rec })
		})
	}
}
