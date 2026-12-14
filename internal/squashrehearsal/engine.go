package squashrehearsal

import (
	"context"
	"database/sql"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// NewEngine binds a rehearsal to db and env: Squash runs over db, Retain verifies at once, and Record and GC open fresh handles.
func NewEngine(c Config, db *sql.DB, env Env) Engine {
	timer := newStatementTimer(env.Clock)
	env.Wrap = timer.wrap
	return Engine{
		Squash: func(ctx context.Context) (doltsquash.RunResult, error) {
			in := squashInput(ctx, c, db, env.Clock, env.Sleeper)
			in.Exec = timer.wrap(in.Exec)
			return env.Run(ctx, in)
		},
		Retain: func(ctx context.Context) (doltsquash.RetainResult, error) {
			now := env.Clock.Now()
			return env.Retain(ctx, timer.wrap(doltsquash.SQLExec{Conn: db}), now.Add(doltsquash.RetainPeriod), now)
		},
		Record:  func(ctx context.Context) (doltsquash.Before, error) { return recordFresh(ctx, c, env) },
		GC:      func(ctx context.Context) error { return gcFresh(ctx, c, env) },
		Longest: timer.take,
	}
}
