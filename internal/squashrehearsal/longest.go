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
	exec    doltsquash.Exec
	longest *longestStatement
}

func newStatementTimer(clock doltsquash.Clock) *statementTimer { return &statementTimer{clock: clock} }
func (t *statementTimer) wrap(exec doltsquash.Exec) doltsquash.Exec {
	t.exec = exec
	return t
}

func (t *statementTimer) Exec(ctx context.Context, s string) (doltsquash.Rows, error) {
	start := t.clock.Now()
	rows, err := t.exec.Exec(ctx, s)
	millis := t.clock.Now().Sub(start).Milliseconds()
	if t.longest == nil || millis > t.longest.Millis {
		rs := []rune(s)
		t.longest = &longestStatement{string(rs[:min(len(rs), 120)]), millis}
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
