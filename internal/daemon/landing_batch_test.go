package daemon

import (
	"bytes"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/landworker"
)

// batchMaxWorker builds the gastown rig's landing worker over a settings file
// ("" leaves it absent) and captures the daemon log.
func batchMaxWorker(t *testing.T, settings string) (*landworker.Worker, string, *bytes.Buffer) {
	t.Helper()
	townRoot := t.TempDir()
	promoteRigConfig(t, townRoot, "gastown", filepath.Join(t.TempDir(), "promote-gastown.key"))
	writeRigsJSON(t, townRoot, []string{"gastown"})
	if settings != "" {
		writeRigSettingsFile(t, townRoot, "gastown", settings)
	}
	d := newForgejoPromoteDaemon(t, townRoot, "")
	var logs bytes.Buffer
	d.logger = log.New(&logs, "", 0)
	w, err := d.newRigLandingWorker("gastown")
	if err != nil {
		t.Fatalf("newRigLandingWorker: %v", err)
	}
	if w.BatchMax == nil {
		t.Fatal("worker BatchMax is nil; the daemon does not hand the rig's merge_queue.batch_max to the worker")
	}
	return w, townRoot, &logs
}

// TestBatchMaxIsReadEachPass: a changed merge_queue.batch_max is seen by the
// next call without rebuilding the worker.
func TestBatchMaxIsReadEachPass(t *testing.T) {
	t.Parallel()
	w, townRoot, _ := batchMaxWorker(t, "")
	if got := w.BatchMax(); got != 1 {
		t.Fatalf("BatchMax() = %d with no settings file, want 1", got)
	}
	for _, tc := range []struct {
		settings string
		want     int
	}{
		{`{"type":"rig-settings","version":1,"merge_queue":{"batch_max":2}}`, 2},
		{`{"type":"rig-settings","version":1,"merge_queue":{"batch_max":3}}`, 3},
		{`{"type":"rig-settings","version":1,"merge_queue":{"batch_max":9}}`, 4},
		{`{"type":"rig-settings","version":1,"merge_queue":{}}`, 1},
	} {
		writeRigSettingsFile(t, townRoot, "gastown", tc.settings)
		if got := w.BatchMax(); got != tc.want {
			t.Errorf("BatchMax() = %d after settings %s, want %d without rebuilding the worker", got, tc.settings, tc.want)
		}
	}
}

// TestBatchMaxReadErrorGivesOneAndLogsOnce: an unreadable settings file makes
// the batch one and logs once, however often a pass reads it.
func TestBatchMaxReadErrorGivesOneAndLogsOnce(t *testing.T) {
	t.Parallel()
	w, _, logs := batchMaxWorker(t, `{not json`)
	for i := 0; i < 3; i++ {
		if got := w.BatchMax(); got != 1 {
			t.Errorf("call %d: BatchMax() = %d with an unreadable settings file, want 1", i+1, got)
		}
	}
	if n := strings.Count(logs.String(), "merge_queue.batch_max"); n != 1 {
		t.Errorf("batch_max error logged %d times, want once: %q", n, logs.String())
	}
}
