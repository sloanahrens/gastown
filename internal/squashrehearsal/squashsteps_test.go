package squashrehearsal

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// TestSquashRehearseSquashSteps: the squash step returns the run result, and
// returns it beside an engine error or a judged failure so the record keeps the
// before-state; after-swap records main into kept.
func TestSquashRehearseSquashSteps(t *testing.T) {
	t.Parallel()
	run := doltsquash.RunResult{Before: doltsquash.Before{Tip: "before"}, Verified: doltsquash.Before{Tip: "verified"}}
	held := doltsquash.RunResult{Held: true, Before: doltsquash.Before{Tip: "held-before"}}
	after := doltsquash.Before{Tip: "after", Commits: 3}
	squashErr, recordErr := errors.New("squash refused"), errors.New("record refused")
	cases := []struct {
		name    string
		step    int
		engine  Engine
		result  any
		wantErr string
	}{
		{"squash returns the result", 0, Engine{Squash: func(context.Context) (doltsquash.RunResult, error) { return run, nil }}, run, ""},
		{"squash engine error keeps the result", 0, Engine{Squash: func(context.Context) (doltsquash.RunResult, error) { return run, squashErr }}, run, "squash refused"},
		{"squash judged failure keeps the result", 0, Engine{Squash: func(context.Context) (doltsquash.RunResult, error) { return held, nil }}, held, "the run held"},
		{"after-swap returns the record", 1, Engine{Record: func(context.Context) (doltsquash.Before, error) { return after, nil }}, after, ""},
		{"after-swap record error", 1, Engine{Record: func(context.Context) (doltsquash.Before, error) { return doltsquash.Before{}, recordErr }}, nil, "record refused"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			kept := doltsquash.Before{Tip: "untouched"}
			steps := SquashSteps(tc.engine, &kept)
			got, err := steps[tc.step].Do(t.Context())
			assert.Equal(t, tc.result, got)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			wantKept := doltsquash.Before{Tip: "untouched"}
			if tc.step == 1 && tc.wantErr == "" {
				wantKept = after
			}
			assert.Equal(t, wantKept, kept)
		})
	}
	steps := SquashSteps(Engine{}, nil)
	assert.Equal(t, "squash", steps[0].Name)
	assert.Equal(t, "after-swap", steps[1].Name)
}
