package session

import (
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/liveness"
)

// sandboxWritingWindow is how recently the transcript must have been written to prove the agent still runs when tmux cannot find its session.
const sandboxWritingWindow = 2 * time.Minute

// noSessionButWriting answers whether a seat with no tmux session is still writing its transcript. A transcript mtime after the sample time is clock skew and is unreadable, so only an age from zero through the window counts.
func (b *openshellBackend) noSessionButWriting(session string, in liveness.Input, res liveness.Result) liveness.Result {
	if res.Verdict != liveness.Dead || res.Reason != liveness.ReasonNoSession {
		return res
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	path, mtime, _, err := b.transcript(session)
	if err != nil || path == "" {
		return res
	}
	age := now.Sub(mtime)
	if age < 0 || age > sandboxWritingWindow {
		return res
	}
	return liveness.Result{
		Verdict: liveness.Unknown,
		Reason:  fmt.Sprintf("no tmux session but the transcript was written %s ago", age.Round(time.Second)),
		Sample:  in.Prev,
	}
}
