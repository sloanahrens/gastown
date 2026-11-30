package done

import (
	"errors"
	"io/fs"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/outbox"
)

// submissionCalls records each call in order: the push, then the write or defer.
type submissionCalls struct {
	steps       []string
	pushErr     error
	writeErr    error
	deferredErr error
}

func (c *submissionCalls) push() error  { c.steps = append(c.steps, "push"); return c.pushErr }
func (c *submissionCalls) write() error { c.steps = append(c.steps, "write"); return c.writeErr }
func (c *submissionCalls) deferred(error) error {
	c.steps = append(c.steps, "deferred")
	return c.deferredErr
}

// TestNoBeadAccessSubmitAfterPush: a failed push writes the deferred result
// instead of the submission and returns its error, or both errors when the
// deferred write fails.
func TestNoBeadAccessSubmitAfterPush(t *testing.T) {
	t.Parallel()
	pushErr, writeErr, deferredErr := errors.New("the push was refused"), errors.New("no space left on device"), errors.New("the deferred result could not be written")
	for name, tc := range map[string]struct {
		pushErr, writeErr, deferredErr error
		noDeferred                     bool
		wantSteps                      []string
		wantErrs                       []error
	}{
		"one push then one write on success":                 {wantSteps: []string{"push", "write"}},
		"no submission written after a failed push":          {pushErr: pushErr, wantSteps: []string{"push", "deferred"}, wantErrs: []error{pushErr}},
		"a failed deferred write carries the push error too": {pushErr: pushErr, deferredErr: deferredErr, wantSteps: []string{"push", "deferred"}, wantErrs: []error{pushErr, deferredErr}},
		"no deferred writer returns the push error alone":    {pushErr: pushErr, noDeferred: true, wantSteps: []string{"push"}, wantErrs: []error{pushErr}},
		"a write error on a successful push is returned":     {writeErr: writeErr, wantSteps: []string{"push", "write"}, wantErrs: []error{writeErr}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			calls := &submissionCalls{pushErr: tc.pushErr, writeErr: tc.writeErr, deferredErr: tc.deferredErr}
			var err error
			if tc.noDeferred {
				err = SubmitAfterPush(calls.push, calls.write)
			} else {
				err = SubmitAfterPush(calls.push, calls.write, calls.deferred)
			}
			for _, want := range tc.wantErrs {
				if !errors.Is(err, want) {
					t.Fatalf("SubmitAfterPush = %v, want an error carrying %v", err, want)
				}
			}
			if len(tc.wantErrs) == 0 && err != nil {
				t.Fatalf("SubmitAfterPush = %v, want nil", err)
			}
			if !reflect.DeepEqual(calls.steps, tc.wantSteps) {
				t.Errorf("calls = %v, want %v", calls.steps, tc.wantSteps)
			}
		})
	}
}

// TestNoBeadAccessPushFailed: a failed push writes one deferred result, keeping
// the seat's fields, and returns the push error; a refused result writes none.
func TestNoBeadAccessPushFailed(t *testing.T) {
	t.Parallel()
	bead, pushErr := "gt-lkyqtu", errors.New("connection reset by peer")
	title, acceptance := "the task", "- [x] one\n- [ ] two"
	earlier := outbox.Result{Status: outbox.StatusDeferred, Title: &title, Acceptance: &acceptance, Ticked: []int{0}, Findings: []string{"a defect"}}
	for name, tc := range map[string]struct {
		file    resultFileIO
		want    *outbox.Result
		wantMsg string
	}{
		"an earlier result keeps its fields": {file: resultFileIO{raw: outbox.Encode(bead, earlier)},
			want: &outbox.Result{Status: outbox.StatusDeferred, Title: &title, Acceptance: &acceptance, Ticked: []int{0}, Findings: []string{"a defect"},
				Escalation: &outbox.Escalation{Text: "the push of the branch failed: connection reset by peer"}}},
		"no result.json is an empty result":                   {file: resultFileIO{err: fs.ErrNotExist}, want: &outbox.Result{Status: outbox.StatusDeferred, Escalation: &outbox.Escalation{Text: "the push of the branch failed: connection reset by peer"}}},
		"an unreadable result is carried with the push error": {file: resultFileIO{err: errors.New("input/output error")}, wantMsg: "cannot be read"},
		"an invalid result is carried with the push error":    {file: resultFileIO{raw: []byte("{")}, wantMsg: "outbox result does not validate"},
		"an oversized deferred result is refused":             {file: resultFileIO{raw: outbox.Encode(bead, outbox.Result{Status: outbox.StatusDeferred, Escalation: &outbox.Escalation{Text: strings.Repeat("x", 65300)}})}, wantMsg: "deferred result does not validate"},
		"an unwritable result is carried with the push error": {file: resultFileIO{err: fs.ErrNotExist, writeErr: errors.New("no space left on device")}, wantMsg: "cannot be written"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			write := func() error { t.Error("the submission writer ran after a failed push"); return nil }
			deferred := func(pushErr error) error { return WriteDeferredResult(tc.file.read, tc.file.write, bead, pushErr) }
			err := SubmitAfterPush(func() error { return pushErr }, write, deferred)
			if !errors.Is(err, pushErr) || (tc.wantMsg != "" && (err == nil || !strings.Contains(err.Error(), tc.wantMsg))) {
				t.Fatalf("SubmitAfterPush = %v, want the push error naming %q", err, tc.wantMsg)
			}
			if tc.want == nil {
				if tc.file.written != nil {
					t.Fatalf("wrote %q, want nothing", tc.file.written)
				}
				return
			}
			got, verr := outbox.Validate(tc.file.written, nil, bead)
			if verr != nil {
				t.Fatalf("the written deferred result does not validate: %v", verr)
			}
			if !reflect.DeepEqual(got, *tc.want) {
				t.Errorf("the written result = %+v, want %+v", got, *tc.want)
			}
		})
	}
}
