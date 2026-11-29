package squashrehearsal

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// TestSquashRehearseSquashSteps: the squash step returns the run result or
// fails on an engine error or judged failure; after-swap records main into kept.
func TestSquashRehearseSquashSteps(t *testing.T) {
	t.Parallel()
	run := doltsquash.RunResult{Before: doltsquash.Before{Tip: "before"}, Verified: doltsquash.Before{Tip: "verified"}}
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
		{"squash engine error", 0, Engine{Squash: func(context.Context) (doltsquash.RunResult, error) { return doltsquash.RunResult{}, squashErr }}, nil, "squash refused"},
		{"squash judged failure", 0, Engine{Squash: func(context.Context) (doltsquash.RunResult, error) { return doltsquash.RunResult{Held: true}, nil }}, nil, "the run held"},
		{"after-swap returns the record", 1, Engine{Record: func(context.Context) (doltsquash.Before, error) { return after, nil }}, after, ""},
		{"after-swap record error", 1, Engine{Record: func(context.Context) (doltsquash.Before, error) { return doltsquash.Before{}, recordErr }}, nil, "record refused"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			kept := doltsquash.Before{Tip: "untouched"}
			steps := SquashSteps(tc.engine, &kept)
			got, err := steps[tc.step].Do(t.Context())
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("step %d Do() = %v, %v, want a %q error", tc.step, got, err, tc.wantErr)
				}
			} else if err != nil || !reflect.DeepEqual(got, tc.result) {
				t.Fatalf("step %d Do() = %v, %v, want %v, nil", tc.step, got, err, tc.result)
			}
			wantKept := doltsquash.Before{Tip: "untouched"}
			if tc.step == 1 && tc.wantErr == "" {
				wantKept = after
			}
			if !reflect.DeepEqual(kept, wantKept) {
				t.Fatalf("kept = %v, want %v", kept, wantKept)
			}
		})
	}
	steps := SquashSteps(Engine{}, nil)
	if steps[0].Name != "squash" || steps[1].Name != "after-swap" {
		t.Fatalf("step names = %q, %q, want squash, after-swap", steps[0].Name, steps[1].Name)
	}
}
