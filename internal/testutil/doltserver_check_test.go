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
			func() bool { calls++; return true }, func() error { calls++; return nil })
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
				func() error { starts++; return tt.start })
			if starts != tt.starts {
				t.Errorf("start ran %d times, want %d", starts, tt.starts)
			}
			if rec.msg != tt.want {
				t.Errorf("failure = %q, want %q", rec.msg, tt.want)
			}
		})
	}
}
