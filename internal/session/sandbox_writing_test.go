package session

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/liveness"
	"github.com/steveyegge/gastown/internal/sandbox"
)

// TestNoSessionButWriting keeps a seat with no tmux session from reading dead while its agent still writes the transcript (gt-9rbwt1, gt-iav3yi).
func TestNoSessionButWriting(t *testing.T) {
	t.Parallel()
	const path = sandboxProjectsDir + "/-sandbox-gt-gastown/9f2.jsonl"
	base := time.Unix(1760000200, 0)
	prev := &intent.Progress{SampledAt: base.Add(-time.Minute), DeadSamples: 3}
	stat := func(mtime time.Time) *sandbox.Fake {
		return &sandbox.Fake{Reply: map[string]string{"exec": fmt.Sprintf("%d 40960 %s\n", mtime.Unix(), path)}}
	}
	noSession := liveness.Result{Verdict: liveness.Dead, Reason: liveness.ReasonNoSession}
	dead := func(reason string) liveness.Result { return liveness.Result{Verdict: liveness.Dead, Reason: reason} }
	unknown := func(age time.Duration) liveness.Result {
		return liveness.Result{Verdict: liveness.Unknown, Reason: fmt.Sprintf("no tmux session but the transcript was written %s ago", age.Round(time.Second)), Sample: prev}
	}
	tests := []struct {
		name      string
		fake      *sandbox.Fake
		now       time.Time
		res, want liveness.Result
	}{
		{name: "a transcript written inside the window is not dead", fake: stat(base.Add(-30 * time.Second)), now: base, res: noSession, want: unknown(30 * time.Second)},
		{name: "a transcript older than the window stays dead", fake: stat(base.Add(-sandboxWritingWindow - time.Second)), now: base, res: noSession, want: noSession},
		{name: "a transcript written exactly a window ago counts", fake: stat(base.Add(-sandboxWritingWindow)), now: base, res: noSession, want: unknown(sandboxWritingWindow)},
		{name: "a transcript written one nanosecond over the window does not", fake: stat(base.Add(-sandboxWritingWindow)), now: base.Add(time.Nanosecond), res: noSession, want: noSession},
		{name: "a transcript written now counts", fake: stat(base), now: base, res: noSession, want: unknown(0)},
		{name: "a transcript dated after the sample is clock skew and stays dead", fake: stat(base.Add(time.Second)), now: base, res: noSession, want: noSession},
		{name: "a failed read with fresh stdout stays dead", fake: &sandbox.Fake{Reply: stat(base).Reply, Err: map[string]error{"exec": errors.New("exit status 1")}}, now: base, res: noSession, want: noSession},
		{name: "no transcript stays dead", fake: &sandbox.Fake{}, now: base, res: noSession, want: noSession},
		{name: "a dead agent with a fresh transcript stays dead", fake: stat(base.Add(-30 * time.Second)), now: base, res: dead(liveness.ReasonAgentGone), want: dead(liveness.ReasonAgentGone)},
		{name: "an alive sample is untouched", fake: stat(base.Add(-30 * time.Second)), now: base, res: liveness.Result{Verdict: liveness.Alive, Reason: "quiet"}, want: liveness.Result{Verdict: liveness.Alive, Reason: "quiet"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, _ := openshellTestBackend(t.TempDir(), openshellTestProfile, tt.fake)
			if got := b.noSessionButWriting(openshellTestSession, liveness.Input{Now: tt.now, Prev: prev}, tt.res); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("result = %+v, want %+v", got, tt.want)
			}
		})
	}
}
