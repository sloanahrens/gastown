package daemon

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads/beadsfake"
)

// TestClearStaleHookLeaves pins two records the stale-hook clear leaves alone:
// a record holding no hook, which has nothing to clear, and a seat whose
// gateway still has the sandbox. Both answer false with the hook untouched, and
// only the record naming a hook reaches the gateway.
func TestClearStaleHookLeaves(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		opts      staleHookOpts
		wantHook  string
		wantAsked bool // the gateway is asked about the sandbox
	}{
		{
			name:      "record_holds_no_hook",
			opts:      staleHookOpts{agent: "deepseek-flash-sandbox", workStatus: "closed"},
			wantHook:  "",
			wantAsked: false,
		},
		{
			name:      "gateway_still_has_the_sandbox",
			opts:      staleHookOpts{agent: "deepseek-flash-sandbox", hook: staleHookWork, workStatus: "closed", exists: true},
			wantHook:  staleHookWork,
			wantAsked: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newClearStaleHook(t, tt.opts, beadsfake.Epoch.Add(time.Hour))
			cleared, err := s.host.ClearStaleHook(staleHookRig, staleHookPolecat)
			if err != nil {
				t.Fatalf("ClearStaleHook: %v", err)
			}
			if cleared {
				t.Error("ClearStaleHook = true, want the record left alone")
			}
			if hook := s.agentBeadHook(); hook != tt.wantHook {
				t.Errorf("agent bead hook = %q, want %q untouched", hook, tt.wantHook)
			}
			if asked := len(s.gateway) > 0; asked != tt.wantAsked {
				t.Errorf("gateway asked = %v (%v), want %v", asked, s.gateway, tt.wantAsked)
			}
		})
	}
}
