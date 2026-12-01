package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/landworker"
)

// TestPostLandIntegrationRunnerEmptyContextRecordsNoVerdict: with no status
// context configured, the assembled runner decides nothing. The nil API and
// beads are never read; a read would panic, which is also a failure.
func TestPostLandIntegrationRunnerEmptyContextRecordsNoVerdict(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	r := newPostLandIntegrationRunner("gastown", t.TempDir(), townRoot, nil, "gt", "gastown", nil, time.Minute, func(string, ...any) {})
	r.Trigger(context.Background(), landworker.PostLand{BeadID: "gt-abc", Commit: "c0ffee"})
	r.PollPending(context.Background())
	state, err := fileMainState{path: PostLandIntegrationStatePath(townRoot, "gastown")}.Load()
	if err != nil {
		t.Fatalf("loading the integration state: %v", err)
	}
	if len(state.PostLandPending) != 0 || state.LastRun != "" || state.LastGreen != "" {
		t.Fatalf("the runner recorded a verdict with no context set: pending %d, last run %q, last green %q",
			len(state.PostLandPending), state.LastRun, state.LastGreen)
	}
}
