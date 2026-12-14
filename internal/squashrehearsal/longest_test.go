package squashrehearsal

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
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
