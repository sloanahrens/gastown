package polecat

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/rig"
)

// TestBrokenIdleReclaimSessionBlocker pins each refusal the session blocker
// answers: unverified when there is no probe, lookup_error when the probe
// fails, running when the session is up, and the empty answer when it is gone.
func TestBrokenIdleReclaimSessionBlocker(t *testing.T) {
	t.Parallel()

	lookupErr := errors.New("tmux server unreachable")
	tests := []struct {
		name string
		tm   sessionProbe
		want string
	}{
		{name: "no probe is unverified", tm: nil, want: "session_state=unverified"},
		{
			name: "probe error is lookup_error",
			tm:   erroringProbe{fakeSessionTmux: newFakeSessionTmux(), err: lookupErr},
			want: "session_state=lookup_error: tmux server unreachable",
		},
		{name: "running session is running", tm: &probeTmux{}, want: "session_state=running"},
		{name: "no session is empty", tm: newFakeProbe(), want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &rig.Rig{Name: "myrig", Path: t.TempDir()}
			m := newTestManager(r, nil, tt.tm, nil)

			if got := m.brokenIdleReclaimSessionBlocker("furiosa"); got != tt.want {
				t.Errorf("brokenIdleReclaimSessionBlocker() = %q, want %q", got, tt.want)
			}
		})
	}
}
