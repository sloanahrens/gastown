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

type fakeSeatGate struct {
	res   land.GateResult
	ctx   context.Context
	calls int
}

func (f *fakeSeatGate) Run(ctx context.Context, _ string) land.GateResult {
	f.ctx = ctx
	f.calls++
	return f.res
}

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
		budget bool
	}{
		{"green", land.GateResult{Passed: true, Steps: []land.StepResult{{Name: "test", Elapsed: 3 * time.Second}}}, "pass", []string{"test 3s"}, "", nil, false},
		{"red", land.GateResult{Steps: []land.StepResult{{Name: "lint", ExitCode: 1, Tail: tail}}}, "", []string{"lint", tail}, "fix what it names and run gt done again", nil, false},
		{"could not run", land.GateResult{Err: broken}, "the seat presubmit gate could not run", []string{"not a verdict on the change", "gt escalate -s medium"}, "", broken, false},
		{"budget", land.GateResult{Passed: true}, "pass", nil, "", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gate := &fakeSeatGate{res: tc.res}
			note, err := runSeatPresubmit(context.Background(), t.TempDir(), gate, io.Discard)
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
			if gate.calls != 1 {
				t.Errorf("gate ran %d times, want once: the run never retries", gate.calls)
			}
			if tc.budget {
				deadline, ok := gate.ctx.Deadline()
				if remaining := time.Until(deadline); !ok || remaining <= 0 || remaining > seatPresubmitBudget {
					t.Errorf("gate deadline ok = %v, remaining = %s, want within %s", ok, remaining, seatPresubmitBudget)
				}
			}
		})
	}
}

// TestSeatPresubmitFor: no command runs nothing; a green run builds exactly the
// named command and stores the note; red, read and build errors refuse.
func TestSeatPresubmitFor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, command, wantErr, wantNote string
		readErr, buildErr                error
		res                              land.GateResult
		nilNote, wantBuild               bool
	}{
		{"no command", "", "", "previous", nil, nil, land.GateResult{Passed: true}, false, false},
		{"command and green", "make presubmit", "", "pass", nil, nil, land.GateResult{Passed: true, Steps: []land.StepResult{{Name: "test", Elapsed: time.Second}}}, false, true},
		{"command and red", "make presubmit", "lint", "previous", nil, nil, land.GateResult{Steps: []land.StepResult{{Name: "lint", ExitCode: 1, Tail: "--- FAIL"}}}, false, true},
		{"read error", "", "settings could not be read", "previous", errors.New("gone"), nil, land.GateResult{Passed: true}, false, false},
		{"build error", "make presubmit", "no lander", "previous", nil, errors.New("no lander"), land.GateResult{Passed: true}, false, true},
		{"nil note pointer", "make presubmit", "", "", nil, nil, land.GateResult{Passed: true}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gate := &fakeSeatGate{res: tc.res}
			var calls int
			var command string
			build := func(_ string, cmd string) (land.Gate, error) {
				calls++
				command = cmd
				return gate, tc.buildErr
			}
			note := "previous"
			notePtr := &note
			if tc.nilNote {
				notePtr = nil
			}
			err := seatPresubmitFor("seat", func(string) (string, error) { return tc.command, tc.readErr }, build, io.Discard, notePtr)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if tc.wantErr == "" && err != nil || !strings.Contains(got, tc.wantErr) {
				t.Errorf("error = %q, want containing %q", got, tc.wantErr)
			}
			if (calls > 0) != tc.wantBuild || tc.wantBuild && command != tc.command {
				t.Errorf("build calls = %d, command = %q, want built %v from %q", calls, command, tc.wantBuild, tc.command)
			}
			if !tc.nilNote && !strings.Contains(note, tc.wantNote) {
				t.Errorf("note = %q, want containing %q", note, tc.wantNote)
			}
		})
	}
}
