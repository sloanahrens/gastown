package done

import (
	"errors"
	"reflect"
	"testing"
)

// submissionCalls records the submission's calls in order, so a row asserts
// that push runs before write and that a failed push runs write not at all.
type submissionCalls struct {
	steps    []string
	pushErr  error
	writeErr error
}

func (c *submissionCalls) push() error {
	c.steps = append(c.steps, "push")
	return c.pushErr
}

func (c *submissionCalls) write() error {
	c.steps = append(c.steps, "write")
	return c.writeErr
}

// TestNoBeadAccessSubmitAfterPush: a successful push is followed by one write;
// a failed push returns its error with no write; a failed write is returned.
func TestNoBeadAccessSubmitAfterPush(t *testing.T) {
	t.Parallel()
	pushErr, writeErr := errors.New("the push was refused"), errors.New("no space left on device")
	for name, tc := range map[string]struct {
		pushErr, writeErr error
		wantSteps         []string
		wantErr           error
	}{
		"one push then one write on success": {wantSteps: []string{"push", "write"}},
		"no write after a failed push":       {pushErr: pushErr, wantSteps: []string{"push"}, wantErr: pushErr},
		"a write error is returned":          {writeErr: writeErr, wantSteps: []string{"push", "write"}, wantErr: writeErr},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			calls := &submissionCalls{pushErr: tc.pushErr, writeErr: tc.writeErr}
			err := SubmitAfterPush(calls.push, calls.write)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("SubmitAfterPush = %v, want %v", err, tc.wantErr)
			}
			if !reflect.DeepEqual(calls.steps, tc.wantSteps) {
				t.Errorf("calls = %v, want %v", calls.steps, tc.wantSteps)
			}
		})
	}
}
