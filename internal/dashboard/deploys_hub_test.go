package dashboard

import (
	"testing"
	"time"
)

// TestDeploysReadIsStamped: a good read stamps SourceDeploys; a nil read is a
// failure that keeps the last good block, and no reader records no source (gt-ve899w).
func TestDeploysReadIsStamped(t *testing.T) {
	t.Parallel()
	t.Run("a good read stamps and a nil read keeps the last block", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
		good := &Deploys{Runs: []DeployRun{{Repo: "steveyegge/gastown"}}}
		read := good
		h := NewHub(Config{Now: func() time.Time { return now }, Deploys: func() *Deploys { return read }})
		h.pollDeploys()
		st := h.State()
		if r := st.Reads[SourceDeploys]; st.Deploys != good || r.Error || !r.At.Equal(now) {
			t.Fatalf("a good read left deploys %+v, reads %+v", st.Deploys, r)
		}
		read = nil
		h.pollDeploys()
		st = h.State()
		if st.Deploys != good {
			t.Errorf("a nil read replaced the last good block with %+v", st.Deploys)
		}
		if r := st.Reads[SourceDeploys]; !r.Error || !r.Stale || !r.At.Equal(now) {
			t.Errorf("a nil deploys read is not marked failed and stale: %+v", r)
		}
	})

	t.Run("a hub with no reader records nothing", func(t *testing.T) {
		t.Parallel()
		h := NewHub(Config{})
		h.pollDeploys()
		st := h.State()
		if st.Deploys != nil {
			t.Errorf("a hub with no deploys reader carries %+v", st.Deploys)
		}
		if r, ok := st.Reads[SourceDeploys]; ok {
			t.Errorf("a hub with no deploys reader recorded a read: %+v", r)
		}
	})
}
