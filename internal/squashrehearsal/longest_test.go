package squashrehearsal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

type execFunc func(context.Context, string) (doltsquash.Rows, error)

func (f execFunc) Exec(ctx context.Context, s string) (doltsquash.Rows, error) { return f(ctx, s) }
func must(t *testing.T, ok bool, msg string, args ...any) {
	if !ok {
		t.Fatalf(msg, args...)
	}
}
func TestStatementTimerTake(t *testing.T) {
	t.Parallel()
	fail := map[string]error{"fail": errors.New("boom")}
	clk := &fixedClock{now: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)}
	dur := map[string]time.Duration{"a": 40 * time.Millisecond, "fail": 900 * time.Millisecond, "c": 100 * time.Millisecond, "zero": 0, "tie": 0, strings.Repeat("é", 130): 3 * time.Millisecond}
	timer := newStatementTimer(clk)
	wrapped := timer.wrap(execFunc(func(_ context.Context, s string) (doltsquash.Rows, error) {
		clk.now = clk.now.Add(dur[s])
		return doltsquash.Rows{Columns: []string{"x"}, Data: [][]string{{"1"}}}, fail[s]
	}))
	for _, s := range []string{"a", "fail", "c"} {
		got, err := wrapped.Exec(t.Context(), s)
		must(t, len(got.Data) == 1 && got.Data[0][0] == "1" && err == fail[s], "Exec(%q) = %v, %v, want rows and error unchanged", s, got, err)
	}
	got := timer.take()
	must(t, got != nil && *got == (longestStatement{"fail", 900}), "take() = %+v, want fail at 900 ms", got)
	must(t, timer.take() == nil && (*statementTimer)(nil).take() == nil && newStatementTimer(clk).take() == nil, "take() on repeat, nil timer or empty timer should be nil")
	for _, s := range []string{"zero", "tie"} {
		_, err := wrapped.Exec(t.Context(), s)
		must(t, err == nil, "Exec(%q) = %v, want nil", s, err)
	}
	got = timer.take()
	must(t, got != nil && *got == (longestStatement{"zero", 0}), "take() = %+v, want zero at 0 ms kept on a tie", got)
	_, err := wrapped.Exec(t.Context(), strings.Repeat("é", 130))
	must(t, err == nil, "Exec(long) = %v, want nil", err)
	got = timer.take()
	must(t, got != nil && got.Statement == strings.Repeat("é", 120) && got.Millis == 3, "take() = %+v, want 120 runes at 3 ms", got)
}
func TestRunStepRecordsLongest(t *testing.T) {
	t.Parallel()
	stepErr := errors.New("step failed")
	run := func(l *longestStatement, doErr error) string {
		var rec stepRecord
		write := func(_ string, d any) error { rec = d.(stepRecord); return nil }
		s := Step{Name: "squash", Do: func(context.Context) (any, error) { return "partial", doErr }}
		if l != nil {
			s.Longest = func() *longestStatement { return l }
		}
		err := RunStep(t.Context(), s, func() time.Time { return time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC) }, write)
		must(t, errors.Is(err, doErr), "RunStep() = %v, want %v", err, doErr)
		raw, merr := json.Marshal(rec)
		must(t, merr == nil, "json.Marshal(record) = %v", merr)
		return string(raw)
	}
	okRaw := run(&longestStatement{"SELECT 1", 12}, nil)
	failRaw := run(&longestStatement{"SELECT fail", 900}, stepErr)
	must(t, strings.Contains(okRaw, `"longest":{"statement":"SELECT 1","millis":12}`) && strings.Contains(failRaw, `"longest":{"statement":"SELECT fail","millis":900}`), "JSON = %s / %s, want longest on success and failure", okRaw, failRaw)
	noRaw := run(nil, nil)
	must(t, !strings.Contains(noRaw, `"longest"`), "JSON = %s, want no longest key", noRaw)
}

type stepClock struct{ now time.Time }

func (c *stepClock) Now() time.Time { at := c.now; c.now = c.now.Add(time.Millisecond); return at }

func planEnv(clk doltsquash.Clock, runErr error) Env {
	return Env{
		Clock: clk, Sleeper: &quietSleeper{},
		Open: func(string) (*sql.DB, error) {
			return sql.OpenDB(handleConnector{&handleFake{proven: true, proveFake: proveFake{marked: true}}}), nil
		},
		Run: func(ctx context.Context, in doltsquash.RunInput) (doltsquash.RunResult, error) {
			_, err := in.Exec.Exec(ctx, "squash-statement")
			if runErr != nil {
				return doltsquash.RunResult{}, runErr
			}
			return doltsquash.RunResult{}, err
		},
		Retain: func(ctx context.Context, ex doltsquash.Exec, _, _ time.Time) (doltsquash.RetainResult, error) {
			_, err := ex.Exec(ctx, "retain-statement")
			return doltsquash.RetainResult{Dropped: true}, err
		},
		Record: func(ctx context.Context, ex doltsquash.Exec) (doltsquash.Before, error) {
			_, err := ex.Exec(ctx, "record-statement")
			return doltsquash.Before{Tip: "tip"}, err
		},
	}
}

func TestStatementTimerTwoWraps(t *testing.T) {
	t.Parallel()
	clk := &fixedClock{now: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)}
	refused := errors.New("two refused")
	var reached []string
	mk := func(name string, d time.Duration, err error) doltsquash.Exec {
		return execFunc(func(_ context.Context, s string) (doltsquash.Rows, error) {
			reached = append(reached, name+":"+s)
			clk.now = clk.now.Add(d)
			return doltsquash.Rows{}, err
		})
	}
	timer := newStatementTimer(clk)
	w1, w2 := timer.wrap(mk("one", 20*time.Millisecond, nil)), timer.wrap(mk("two", 80*time.Millisecond, refused))
	_, err1 := w1.Exec(t.Context(), "a")
	_, err2 := w2.Exec(t.Context(), "b")
	_, err3 := w1.Exec(t.Context(), "c")
	must(t, err1 == nil && err2 == refused && err3 == nil && strings.Join(reached, ",") == "one:a,two:b,one:c", "errors %v, %v, %v, reached %v, want each wrapper to reach its own Exec", err1, err2, err3, reached)
	got := timer.take()
	must(t, got != nil && *got == (longestStatement{"b", 80}), "take() = %+v, want the longer of the two", got)
}

func TestRehearsalStepsRecordLongest(t *testing.T) {
	t.Parallel()
	cfg := Config{KeepDays: 3, Target: Target{Addr: "127.0.0.1:3308", Database: "rehearsal_1", Token: proveOrCloseToken}}
	db := sql.OpenDB(handleConnector{&handleFake{proven: true, proveFake: proveFake{marked: true}}})
	defer db.Close()
	clk := &stepClock{now: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)}
	now := func() time.Time { return time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC) }
	records := map[string]stepRecord{}
	record := func(name string) func(string, any) error {
		return func(_ string, d any) error { records[name] = d.(stepRecord); return nil }
	}
	for _, s := range Plan(NewEngine(cfg, db, planEnv(clk, nil))) {
		err := RunStep(t.Context(), s, now, record(s.Name))
		must(t, err == nil, "RunStep(%s) = %v, want nil", s.Name, err)
	}
	for name, want := range map[string]string{"squash": "squash-statement", "after-swap": "record-statement", "retain": "retain-statement", "gc": doltsquash.GCFullStatement} {
		got := records[name].Longest
		must(t, got != nil && got.Statement == want && got.Millis == 1, "%s longest = %+v, want %q at 1 ms", name, got, want)
	}
	fail := errors.New("squash failed")
	err := RunStep(t.Context(), Plan(NewEngine(cfg, db, planEnv(clk, fail)))[0], now, record("squash"))
	must(t, errors.Is(err, fail) && records["squash"].Error == fail.Error() && records["squash"].Longest != nil && records["squash"].Longest.Statement == "squash-statement" && records["squash"].Longest.Millis == 1, "failed squash record = %+v, %v, want error and longest at 1 ms", records["squash"], err)
	synctest.Test(t, func(t *testing.T) {
		var ticks chan time.Time
		env := planEnv(clk, nil)
		run := env.Run
		env.Run = func(ctx context.Context, in doltsquash.RunInput) (doltsquash.RunResult, error) {
			ticks <- time.Time{}
			synctest.Wait()
			return run(ctx, in)
		}
		tr := Traffic{
			Round:  func(_ context.Context, n int) (BDWrite, error) { return BDWrite{Round: n, ID: "gt-1"}, nil },
			Ticks:  func() (<-chan time.Time, func()) { ticks = make(chan time.Time, 1); return ticks, func() {} },
			Verify: func(context.Context, BDWrite) error { return nil },
		}
		step := WithTraffic(Plan(NewEngine(cfg, db, env))[0], tr)
		err := RunStep(t.Context(), step, now, record("squash"))
		got := records["squash"].Longest
		must(t, err == nil && got != nil && got.Statement == "squash-statement" && got.Millis == 1, "WithTraffic squash record = %+v, %v, want longest squash-statement at 1 ms", records["squash"], err)
	})
}
