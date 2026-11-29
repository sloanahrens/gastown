package squashrehearsal

import (
	"context"
	"errors"
	"time"
)

// startRecord is the run record's start line: address, database, keep days and
// the bd program and workspace the steps run against, no token.
type startRecord struct {
	Address     string `json:"address"`
	Database    string `json:"database"`
	KeepDays    int    `json:"keep_days"`
	BD          string `json:"bd"`
	BDWorkspace string `json:"bd_workspace"`
}

// recordOpener is OpenRecord's signature, so a test can replace the record's
// write or close with one that fails.
type recordOpener func(path string, now func() time.Time) (write func(kind string, data any) error, close func() error, err error)

// Execute rehearses c over env bound to c.MaxRuntime: it connects, writes the
// record's start line, wraps Plan's steps in proven bd traffic and runs them
// with the end line, and joins every error. A refused connect creates no
// record; an existing one runs no step; a refused bd prepare ends the run with
// an error end line and no step.
func Execute(ctx context.Context, c Config, env Env) error {
	return execute(ctx, c, env, OpenRecord)
}

// execute is Execute with the record opener supplied, so a test passes an
// opener whose start write or close fails to drive those error returns.
func execute(ctx context.Context, c Config, env Env, openRecord recordOpener) error {
	ctx, cancel := context.WithTimeout(ctx, c.MaxRuntime)
	defer cancel()
	db, err := Connect(ctx, c, env.Open)
	if err != nil {
		return err
	}
	now := func() time.Time { return env.Clock.Now() }
	write, closeRecord, err := openRecord(c.RecordPath, now)
	if err != nil {
		return errors.Join(err, db.Close())
	}
	startErr := write("start", startRecord{Address: c.Target.Addr, Database: c.Target.Database, KeepDays: c.KeepDays, BD: c.BD, BDWorkspace: c.BDWorkspace})
	steps, bdErr := withBD(ctx, c, env, Plan(NewEngine(c, db, env)))
	if bdErr != nil {
		return errors.Join(startErr, bdErr, write("end", endRecord{Error: bdErr.Error()}), closeRecord(), db.Close())
	}
	return errors.Join(startErr, RunSteps(ctx, steps, now, write), closeRecord(), db.Close())
}
