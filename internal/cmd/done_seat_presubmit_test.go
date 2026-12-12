package cmd

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

type fakeSeatGate struct{ res land.GateResult }

func (f fakeSeatGate) Run(context.Context, string) land.GateResult { return f.res }

// TestSeatPresubmitRun: a green gate returns its note (verdict and wall); a
// red one refuses with the step, tail and fix; an unrunnable one its error.
func TestSeatPresubmitRun(t *testing.T) {
	t.Parallel()
	const tail = "--- FAIL: TestThing (0.00s)"
	broken := errors.New("no make on this host")
	cases := []struct {
		name   string
		res    land.GateResult
		prefix string
		wants  []string
		ends   string
		wraps  error
	}{
		{"green", land.GateResult{Passed: true, Steps: []land.StepResult{{Name: "test", Elapsed: 3 * time.Second}}}, "pass", []string{"test 3s"}, "", nil},
		{"red", land.GateResult{Steps: []land.StepResult{{Name: "lint", ExitCode: 1, Tail: tail}}}, "", []string{"lint", tail}, "fix what it names and run gt done again", nil},
		{"could not run", land.GateResult{Err: broken}, "", nil, "", broken},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			note, err := runSeatPresubmit(context.Background(), t.TempDir(), fakeSeatGate{res: tc.res}, io.Discard)
			answer := note
			if err != nil {
				answer = err.Error()
			}
			if tc.wraps != nil && !errors.Is(err, tc.wraps) {
				t.Errorf("err = %v, want %v wrapped", err, tc.wraps)
			}
			if !strings.HasPrefix(answer, tc.prefix) || !strings.HasSuffix(answer, tc.ends) {
				t.Errorf("answer = %q, want prefix %q and suffix %q", answer, tc.prefix, tc.ends)
			}
			for _, want := range tc.wants {
				if !strings.Contains(answer, want) {
					t.Errorf("answer = %q does not hold %q", answer, want)
				}
			}
		})
	}
}
