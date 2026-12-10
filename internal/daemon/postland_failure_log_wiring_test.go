package daemon

import (
	"context"
	"testing"

	"github.com/steveyegge/gastown/internal/landworker"
)

// TestNewPostLandRunnerCarriesFailureLog: the runner keeps its wiring's
// failure-log read, and has none when the wiring has none (gt-kvztwr).
func TestNewPostLandRunnerCarriesFailureLog(t *testing.T) {
	t.Parallel()
	t.Run("set", func(t *testing.T) {
		t.Parallel()
		w := newPostLandWiringFixture(t, 0)
		w.wiring.FailureLog = func(context.Context, landworker.PostLand) (string, error) { return "LOG", nil }
		runner := w.f.d.newPostLandRunner(attentionRig, t.TempDir(), w.wiring)
		if runner.FailureLog == nil {
			t.Fatal("a runner has no failure log though its wiring sets one, so a red status names no failing package")
		}
		if got, err := runner.FailureLog(context.Background(), landworker.PostLand{}); got != "LOG" || err != nil {
			t.Fatalf("runner.FailureLog = %q, %v; want the wiring's LOG and no error", got, err)
		}
	})
	t.Run("unset", func(t *testing.T) {
		t.Parallel()
		w := newPostLandWiringFixture(t, 0)
		if w.runner.FailureLog != nil {
			t.Fatal("a runner has a failure log its wiring left unset, want nil")
		}
	})
}
