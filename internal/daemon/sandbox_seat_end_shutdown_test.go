package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
)

// TestSeatEndShutdownSaysSo: a gateway ask the daemon's shutdown cancelled says
// so in its keep reason, apart from a gateway that cannot be asked; both keep
// the seat and record the gateway keep (gt-ad1uh5).
func TestSeatEndShutdownSaysSo(t *testing.T) {
	t.Parallel()
	const askErr = "openshell sandbox get: signal: killed"
	tests := []struct {
		name      string
		cancelled bool
		want      string
	}{
		{"a cancelled daemon says the gateway was not asked", true,
			"the daemon is shutting down, so the gateway was not asked: " + askErr},
		{"a live daemon says the gateway cannot be asked", false,
			`cannot ask gateway "gw1" whether the sandbox is gone: ` + askErr},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			f.seedAgent()
			f.retire(intent.DesiredStop)
			f.seedSandboxBranch()
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			if tt.cancelled {
				cancel()
			}
			f.host.d.ctx = ctx
			f.host.sandboxExists = func(string, string) (bool, error) { return false, errors.New(askErr) }

			_, reason := f.host.measureSandboxSeatEnd(endRig, endPolecat, keptSeatLanding())

			if reason != tt.want {
				t.Fatalf("keep reason = %q, want %q", reason, tt.want)
			}
			kept, ok, err := f.host.readKeptSeatFor(endRig, endPolecat)
			if err != nil || !ok || !isGatewayNoAnswerKeep(kept.Reason) || kept.Landing == nil {
				t.Fatalf("gateway keep = %+v (%v, recorded %v), want it recorded with its landing facts", kept, err, ok)
			}
		})
	}
}
