package squashrehearsal

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// TestSquashRehearseEngine holds NewEngine to each binding: the squash run's Exec
// over db, retain's two times, and the fresh handles record and gc open.
func TestSquashRehearseEngine(t *testing.T) {
	t.Parallel()
	ctx, now := t.Context(), time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cfg := Config{KeepDays: 3, Target: Target{Addr: "127.0.0.1:3308", Database: "rehearsal_1", Token: proveOrCloseToken}}
	probe := errors.New("gc probe refused")
	db, fake, opens := sql.OpenDB(handleConnector{&handleFake{proven: true, gcErr: probe}}), &handleFake{proveFake: proveFake{marked: true}}, 0
	defer db.Close()
	in, swap, retain := doltsquash.RunInput{}, time.Time{}, time.Time{}
	var execErr error
	env := Env{Clock: fixedClock{now: now}, Sleeper: &quietSleeper{},
		Open: func(string) (*sql.DB, error) { opens++; return sql.OpenDB(handleConnector{fake}), nil },
		Run: func(runCtx context.Context, got doltsquash.RunInput) (doltsquash.RunResult, error) {
			in = got
			_, execErr = got.Exec.Exec(runCtx, doltsquash.GCFullStatement)
			return doltsquash.RunResult{}, nil
		},
		Retain: func(_ context.Context, _ doltsquash.Exec, n, s time.Time) (doltsquash.RetainResult, error) {
			retain, swap = n, s
			return doltsquash.RetainResult{}, nil
		},
		Record: func(context.Context, doltsquash.Exec) (doltsquash.Before, error) { return doltsquash.Before{}, nil }}
	e := NewEngine(cfg, db, env)
	_, runErr := e.Squash(ctx)
	_, retainErr := e.Retain(ctx)
	_, recordErr := e.Record(ctx)
	gcErr := e.GC(ctx)
	if runErr != nil || retainErr != nil || recordErr != nil || gcErr != nil {
		t.Fatalf("errors = %v, %v, %v, %v", runErr, retainErr, recordErr, gcErr)
	}
	if in.Clock != env.Clock || in.Sleeper != env.Sleeper || !in.Cut.Equal(now.Add(-3*24*time.Hour)) {
		t.Fatalf("Squash input = %#v, want env's clock and sleeper, and a 3-day cut", in)
	}
	if !errors.Is(execErr, probe) {
		t.Fatalf("statement on the run's Exec = %v, want the handle's probe error", execErr)
	}
	if !retain.Equal(now.Add(doltsquash.RetainPeriod)) || !swap.Equal(now) {
		t.Fatalf("Retain times = %v, %v, want now+retain period then now", retain, swap)
	}
	if opens != 2 {
		t.Fatalf("record and gc opened %d handles, want 2, one fresh handle each", opens)
	}
}
