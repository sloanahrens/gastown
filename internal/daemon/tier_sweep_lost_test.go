package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

func TestTierSweepRunLost(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		adopted bool
		readErr error
		want    bool
	}{
		{"row 1: an adopted run whose result file is missing is lost", true, fmt.Errorf("read result: %w", fs.ErrNotExist), true},
		{"row 2: a run this stage launched is not lost", false, fmt.Errorf("read result: %w", fs.ErrNotExist), false},
		{"row 3: no read error is not lost", true, nil, false},
		{"row 4: another read error is not lost", true, errors.New("permission denied"), false},
	}
	for _, tc := range tests {
		if got := tierSweepRunLost(tc.adopted, tc.readErr); got != tc.want {
			t.Errorf("%s: tierSweepRunLost(%v, %v) = %t, want %t", tc.name, tc.adopted, tc.readErr, got, tc.want)
		}
	}
}

// TestTierSweepDropLostRun pins the clearing a lost run gets before its
// relaunch (gt-dmd79u). Row 1 runs stop before the reset and logs one line
// naming the rig and run id. Row 2 fails the reset: the error comes back and
// no line says the run is launched again.
func TestTierSweepDropLostRun(t *testing.T) {
	t.Parallel()
	spec := sweeprunner.Spec{Rig: "gastown", RunID: "gt-run-7", OutDir: "/runs/gt-run-7"}
	t.Run("row 1: the stop runs before the reset and the line names the rig and run id", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		var order []string
		d := &Daemon{logger: log.New(&logs, "", 0)}
		d.tierSweepSeams.resetRunDir = func(dir string) error { order = append(order, "reset:"+dir); return nil }
		if err := d.tierSweepDropLostRun(spec, func() { order = append(order, "stop") }); err != nil {
			t.Fatalf("tierSweepDropLostRun = %v, want nil", err)
		}
		if want := []string{"stop", "reset:" + spec.OutDir}; !slices.Equal(order, want) {
			t.Errorf("calls = %v, want %v", order, want)
		}
		line := logs.String()
		if !strings.Contains(line, spec.Rig) || !strings.Contains(line, spec.RunID) || !strings.Contains(line, "launching it again") {
			t.Errorf("log line = %q, want rig %q, run %q and the relaunch", line, spec.Rig, spec.RunID)
		}
	})
	t.Run("row 2: a failed reset returns its error and logs no relaunch line", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		errBoom := errors.New("boom")
		d := &Daemon{logger: log.New(&logs, "", 0)}
		d.tierSweepSeams.resetRunDir = func(string) error { return errBoom }
		if err := d.tierSweepDropLostRun(spec, func() {}); !errors.Is(err, errBoom) {
			t.Errorf("error = %v, want it to wrap %v", err, errBoom)
		}
		if got := logs.String(); strings.Contains(got, "launching it again") {
			t.Errorf("log = %q, want no line saying the run is launched again", got)
		}
	})
}
