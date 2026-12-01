package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// TestNoBeadAccessDeferredOutboxWrite drives the deferred write: a failed push
// leaves a result.json that validates as deferred, with no submission and an
// escalation naming the failure; an invalid earlier result or a failed outbox
// write is refused and leaves result.json as it was, and no temporary file
// behind.
func TestNoBeadAccessDeferredOutboxWrite(t *testing.T) {
	t.Parallel()
	const bead = doneFileSeatBead
	pushErr := errors.New("connection reset by peer")
	cases := []struct {
		name string
		// earlier is the result.json the seat already had; empty means none.
		earlier string
		fsys    outboxFS
		// wantErr is the text the refusal must name; empty means the write
		// succeeds.
		wantErr string
	}{
		{name: "a failed push writes the deferred result"},
		{name: "an earlier result that does not validate is refused and kept", earlier: "{", wantErr: "does not validate"},
		{name: "a failed outbox write is returned", fsys: failingOutboxFS{writeErr: errors.New("no space left on device")}, wantErr: "outbox write failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// newDoneFileSeat stages .gt/task the way the runtime archive does at
			// spawn, so .gt exists before gt done takes the outbox lock; the
			// writer creates only .gt/outbox, after the lock.
			root, _ := newDoneFileSeat(t, taskfile.ModeFiles)
			seat := &seatOutbox{beadID: bead, dir: filepath.Join(root, outbox.Dir)}
			resultPath := filepath.Join(seat.dir, outbox.ResultFile)
			if tc.earlier != "" {
				if err := os.MkdirAll(seat.dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(resultPath, []byte(tc.earlier), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			err := (&beadVerbs{outboxFS: tc.fsys}).writeDeferredOutboxResult(seat, pushErr)
			raw, rerr := os.ReadFile(resultPath)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || string(raw) != tc.earlier {
					t.Fatalf("writeDeferredOutboxResult = %v, want an error naming %q and result.json still %q", err, tc.wantErr, tc.earlier)
				}
			} else {
				if err != nil || rerr != nil {
					t.Fatalf("writeDeferredOutboxResult = %v, reading result.json = %v", err, rerr)
				}
				got, verr := outbox.Validate(raw, nil, bead)
				if verr != nil {
					t.Fatalf("the written result does not validate: %v", verr)
				}
				if got.Status != outbox.StatusDeferred || got.Submission != nil || got.Escalation == nil || !strings.Contains(got.Escalation.Text, pushErr.Error()) {
					t.Errorf("the written result = %+v, want deferred with no submission and an escalation naming %q", got, pushErr.Error())
				}
			}
			// The temporary file sits beside the outbox, outside it; a refused
			// write must not leave one there.
			tmp, gerr := filepath.Glob(filepath.Join(filepath.Dir(seat.dir), ".*.tmp"))
			if gerr != nil {
				t.Fatal(gerr)
			}
			if len(tmp) != 0 {
				t.Errorf("the write left temporary files behind: %v", tmp)
			}
		})
	}
}
