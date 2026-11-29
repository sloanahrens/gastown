package vetsummary

import (
	"testing"
	"time"
)

// TestLine pins the exact wording internal/land's reader matches, so a change
// to the writer that the reader does not follow fails here.
func TestLine(t *testing.T) {
	t.Parallel()
	const want = "integration vet: 79 packages in 2 modules type-check with -tags integration in 1m5.8s"
	if got := Line(79, 2, 65800*time.Millisecond); got != want {
		t.Errorf("Line(79, 2, 65800ms) = %q, want %q", got, want)
	}
}
