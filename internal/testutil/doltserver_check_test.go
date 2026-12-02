package testutil

import (
	"fmt"
	"testing"
)

// TestRequireDoltContainerWith: the opt-in skips before any seam runs, a
// missing engine fails without a start, a failed start fails, and a successful
// start returns without a failure.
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
			func() bool { calls++; return true }, func() bool { calls++; return true })
	})

	startFailed := fmt.Sprintf("Dolt container setup failed (%s=1 opted in, so a missing container fails)", DockerTestsEnv)
	for _, tt := range []struct {
		name, want          string
		docker, start, runs bool
	}{
		{"the container engine is unavailable", dockerMissingMsg, false, true, false},
		{"the start fails", startFailed, true, false, true},
		{"the start succeeds", "", true, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := &doltFatalRecorder{TB: t}
			started := false
			requireDoltContainerWith(rec, newMapEnv(DockerTestsEnv+"=1"),
				func() bool { return tt.docker },
				func() bool { started = true; return tt.start })
			if started != tt.runs {
				t.Errorf("start ran: %v, want %v", started, tt.runs)
			}
			if rec.msg != tt.want {
				t.Errorf("failure = %q, want %q", rec.msg, tt.want)
			}
		})
	}
}
