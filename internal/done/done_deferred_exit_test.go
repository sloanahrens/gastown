package done

import (
	"errors"
	"io/fs"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/outbox"
)

// TestWriteDeferredExitResult: an absent result.json is an empty deferred result, and a full one keeps its boxes, findings and escalation.
func TestWriteDeferredExitResult(t *testing.T) {
	t.Parallel()
	bead := "gt-aaw71l"
	full := outbox.Result{Status: outbox.StatusDone, Ticked: []int{0, 2}, Findings: []string{"a defect"}, Escalation: &outbox.Escalation{Text: "HELP: a missing file"}}
	for name, tc := range map[string]struct {
		file resultFileIO
		want outbox.Result
	}{
		"absent": {resultFileIO{err: fs.ErrNotExist}, outbox.Result{Status: outbox.StatusDeferred}},
		"full":   {resultFileIO{raw: outbox.Encode(bead, full)}, outbox.Result{Status: outbox.StatusDeferred, Ticked: full.Ticked, Findings: full.Findings, Escalation: full.Escalation}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := WriteDeferredExitResult(tc.file.read, tc.file.write, bead); err != nil {
				t.Fatalf("WriteDeferredExitResult = %v, want nil", err)
			}
			got, err := outbox.Validate(tc.file.written, nil, bead)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("written result = %+v (err %v), want %+v", got, err, tc.want)
			}
		})
	}
}

// TestWriteDeferredExitResultRefusals: a submitted result is refused by bead name, and an unreadable, invalid or unwritable one is an error.
func TestWriteDeferredExitResultRefusals(t *testing.T) {
	t.Parallel()
	bead := "gt-aaw71l"
	sub := outbox.Submission{Branch: "polecat/slit/gt-aaw71l", Head: "0123abcd", Target: "main"}
	for name, tc := range map[string]struct {
		file resultFileIO
		want string
		bead string
	}{
		"submitted":   {resultFileIO{raw: outbox.Encode(bead, outbox.Result{Status: outbox.StatusDone, Submission: &sub})}, "already submitted", bead},
		"unreadable":  {resultFileIO{err: errors.New("input/output error")}, "cannot be read", bead},
		"invalid":     {resultFileIO{raw: []byte("{")}, "does not validate", bead},
		"no bead id":  {resultFileIO{err: fs.ErrNotExist}, "does not validate", ""},
		"write fails": {resultFileIO{err: fs.ErrNotExist, writeErr: errors.New("no space left on device")}, "cannot be written", bead},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := WriteDeferredExitResult(tc.file.read, tc.file.write, tc.bead)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("WriteDeferredExitResult = %v, want an error naming %q", err, tc.want)
			}
			if name == "submitted" && !strings.Contains(err.Error(), bead) {
				t.Errorf("the error %v does not name the bead %s", err, bead)
			}
			if tc.file.written != nil {
				t.Errorf("wrote %q, want nothing", tc.file.written)
			}
		})
	}
}
