package squashrehearsal

import (
	"context"
	"errors"
	"time"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// Env is a rehearsal's seams: the opener, clock and sleeper, the traffic
// ticker, the bd runner, Run, Retain and Record with the signatures of
// doltsquash's Run, Retain and RecordBefore, and Wrap over fresh handles' Execs.
type Env struct {
	Open    Opener
	Clock   doltsquash.Clock
	Sleeper doltsquash.Sleeper
	// BDTicks returns the channel of ticks that drive traffic at main, and the
	// stop that ends them.
	BDTicks func() (<-chan time.Time, func())
	// BDProgram returns the runner for the bd program at path.
	BDProgram func(path string) BDRunner
	Run       func(context.Context, doltsquash.RunInput) (doltsquash.RunResult, error)
	Retain    func(context.Context, doltsquash.Exec, time.Time, time.Time) (doltsquash.RetainResult, error)
	Record    func(context.Context, doltsquash.Exec) (doltsquash.Before, error)
	// Wrap wraps each fresh handle's SQLExec before Record or gc; nil means none.
	Wrap func(doltsquash.Exec) doltsquash.Exec
}

func wrapExec(env Env, exec doltsquash.Exec) doltsquash.Exec {
	if env.Wrap != nil {
		return env.Wrap(exec)
	}
	return exec
}

// recordFresh reads main's BEFORE record over a new proven handle: a read must
// not share a handle with a statement that changes main.
func recordFresh(ctx context.Context, c Config, env Env) (doltsquash.Before, error) {
	db, err := Connect(ctx, c, env.Open)
	if err != nil {
		return doltsquash.Before{}, err
	}
	before, err := env.Record(ctx, wrapExec(env, doltsquash.SQLExec{Conn: db}))
	return before, errors.Join(err, db.Close())
}

// gcFresh runs the full gc over a new proven handle: a gc ends older sessions,
// so it must not share a handle with a read.
func gcFresh(ctx context.Context, c Config, env Env) error {
	db, err := Connect(ctx, c, env.Open)
	if err != nil {
		return err
	}
	_, err = wrapExec(env, doltsquash.SQLExec{Conn: db}).Exec(ctx, doltsquash.GCFullStatement)
	return errors.Join(err, db.Close())
}
