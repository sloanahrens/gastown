package cmd

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// deferredExitSeat stages a file-mode seat whose result.json holds earlier.
func deferredExitSeat(t *testing.T, earlier string) (*seatOutbox, string) {
	t.Helper()
	root, _ := newDoneFileSeat(t, taskfile.ModeFiles)
	seat := &seatOutbox{beadID: doneFileSeatBead, dir: filepath.Join(root, outbox.Dir)}
	path := filepath.Join(seat.dir, outbox.ResultFile)
	if err := os.MkdirAll(seat.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if earlier != "" {
		if err := os.WriteFile(path, []byte(earlier), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return seat, path
}

// TestWriteDeferredExitOutboxResult: no result.json becomes an empty deferred
// one; a full one keeps its boxes and findings, changing only the status.
func TestWriteDeferredExitOutboxResult(t *testing.T) {
	t.Parallel()
	full := outbox.Result{Status: outbox.StatusDone, Ticked: []int{0, 2}, Findings: []string{"a defect"}}
	for _, tc := range []struct {
		name, earlier string
		want          outbox.Result
	}{
		{"no result", "", outbox.Result{Status: outbox.StatusDeferred}},
		{"a full result", string(outbox.Encode(doneFileSeatBead, full)), outbox.Result{Status: outbox.StatusDeferred, Ticked: full.Ticked, Findings: full.Findings}},
	} {
		seat, path := deferredExitSeat(t, tc.earlier)
		if err := (&beadVerbs{}).writeDeferredExitOutboxResult(seat); err != nil {
			t.Fatalf("%s: writeDeferredExitOutboxResult = %v", tc.name, err)
		}
		raw, err := os.ReadFile(path)
		got, verr := outbox.Validate(raw, nil, doneFileSeatBead)
		if err != nil || verr != nil || !reflect.DeepEqual(got, tc.want) || got.Submission != nil || got.Escalation != nil {
			t.Fatalf("%s: read error %v, written result %+v (error %v), want %+v", tc.name, err, got, verr, tc.want)
		}
	}
}

// TestWriteDeferredExitOutboxResultRefusesASubmitted: a result carrying a
// submission is refused and left byte for byte.
func TestWriteDeferredExitOutboxResultRefusesASubmitted(t *testing.T) {
	t.Parallel()
	earlier := outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDone, Submission: &outbox.Submission{Branch: "polecat/furiosa/gt-seat2", Head: "0123abcd", Target: "main"}})
	seat, path := deferredExitSeat(t, string(earlier))
	if err := (&beadVerbs{}).writeDeferredExitOutboxResult(seat); err == nil || !strings.Contains(err.Error(), "already submitted") {
		t.Fatalf("writeDeferredExitOutboxResult = %v, want the composer's refusal", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != string(earlier) {
		t.Fatalf("result.json = %q (read error %v), want it unchanged %q", raw, err, earlier)
	}
}
