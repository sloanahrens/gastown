package squashrehearsal

import (
	"context"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

type longestStatement struct {
	Statement string `json:"statement"`
	Millis    int64  `json:"millis"`
}
type statementTimer struct {
	clock   doltsquash.Clock
	longest *longestStatement
}

type wrappedExec struct {
	timer *statementTimer
	inner doltsquash.Exec
}

func newStatementTimer(clock doltsquash.Clock) *statementTimer { return &statementTimer{clock: clock} }
func (t *statementTimer) wrap(exec doltsquash.Exec) doltsquash.Exec {
	return &wrappedExec{timer: t, inner: exec}
}

func (w *wrappedExec) Exec(ctx context.Context, s string) (doltsquash.Rows, error) {
	start := w.timer.clock.Now()
	rows, err := w.inner.Exec(ctx, s)
	millis := w.timer.clock.Now().Sub(start).Milliseconds()
	if w.timer.longest == nil || millis > w.timer.longest.Millis {
		rs := []rune(s)
		w.timer.longest = &longestStatement{string(rs[:min(len(rs), 120)]), millis}
	}
	return rows, err
}

// take returns the longest statement since the last take and resets.
func (t *statementTimer) take() (out *longestStatement) {
	if t != nil {
		out, t.longest = t.longest, nil
	}
	return out
}
