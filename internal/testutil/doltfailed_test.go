package testutil

import (
	"errors"
	"fmt"
	"testing"
)

type doltFatalRecorder struct {
	testing.TB
	msg string
}

func (r *doltFatalRecorder) Helper() {}

func (r *doltFatalRecorder) Fatalf(format string, args ...any) { r.msg = fmt.Sprintf(format, args...) }

// TestFailIfDoltServerFailed: a recorded verdict fails with its cause; no verdict does not fail (gt-qnze8r).
func TestFailIfDoltServerFailed(t *testing.T) {
	t.Parallel()
	cause := errors.New("dolt server stopped")
	for _, tt := range []struct {
		name, want string
		record     bool
	}{
		{"verdict recorded fails with the cause", "shared test Dolt server failed earlier: dolt server stopped", true},
		{"no verdict does not fail", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var v doltVerdict
			if tt.record {
				v.record(cause)
			}
			rec := &doltFatalRecorder{TB: t}
			failIfDoltServerFailed(rec, &v)
			if rec.msg != tt.want {
				t.Errorf("message = %q, want %q", rec.msg, tt.want)
			}
		})
	}
}
