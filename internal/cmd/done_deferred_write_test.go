package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/outbox"
)

// TestNoBeadAccessDeferredOutboxWrite drives the deferred write: a failed push
// leaves a result.json that validates as deferred, with no submission and an
// escalation naming the failure; an invalid earlier result or a failed outbox
// write is refused and leaves result.json as it was.
func TestNoBeadAccessDeferredOutboxWrite(t *testing.T) {
	t.Parallel()
	const bead = "gt-own1"
	pushErr := errors.New("connection reset by peer")
	check := func(name, earlier string, fsys outboxFS, wantErr string) {
		t.Helper()
		seat := &seatOutbox{beadID: bead, dir: filepath.Join(t.TempDir(), outbox.Dir)}
		resultPath := filepath.Join(seat.dir, outbox.ResultFile)
		if earlier != "" {
			if err := os.MkdirAll(seat.dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(resultPath, []byte(earlier), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		err := (&beadVerbs{outboxFS: fsys}).writeDeferredOutboxResult(seat, pushErr)
		raw, rerr := os.ReadFile(resultPath)
		if wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), wantErr) || string(raw) != earlier {
				t.Fatalf("%s: writeDeferredOutboxResult = %v, want an error naming %q and result.json still %q", name, err, wantErr, earlier)
			}
			return
		}
		if err != nil || rerr != nil {
			t.Fatalf("%s: writeDeferredOutboxResult = %v, reading result.json = %v", name, err, rerr)
		}
		got, verr := outbox.Validate(raw, nil, bead)
		if verr != nil {
			t.Fatalf("%s: the written result does not validate: %v", name, verr)
		}
		if got.Status != outbox.StatusDeferred || got.Submission != nil || got.Escalation == nil || !strings.Contains(got.Escalation.Text, pushErr.Error()) {
			t.Errorf("%s: the written result = %+v, want deferred with no submission and an escalation naming %q", name, got, pushErr.Error())
		}
	}
	check("a failed push writes the deferred result", "", nil, "")
	check("an earlier result that does not validate is refused and kept", "{", nil, "does not validate")
	check("a failed outbox write is returned", "", failingOutboxFS{writeErr: errors.New("no space left on device")}, "outbox write failed")
}
