package daemon

import (
	"bytes"
	"errors"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/session"
)

// TestPatrolScanPodOOM holds recordPodOOM to the pod it reads and the row it
// writes: a killed pod writes one row naming the kubeconfig, namespace and pod
// with --ignore-not-found; a gone pod writes and logs nothing; a refusal logs once.
func TestPatrolScanPodOOM(t *testing.T) {
	t.Parallel()
	oom := []byte(`{"spec":{"containers":[{"name":"agent","resources":{"limits":{"memory":"4Gi"}}}]},"status":{"containerStatuses":[{"name":"agent","state":{"terminated":{"reason":"OOMKilled","finishedAt":"2026-12-07T10:00:00Z"}}}]}}`)
	podOOMCase(t, "oomkilled pod", oom, nil, true, "")
	podOOMCase(t, "pod gone", nil, nil, false, "")
	podOOMCase(t, "command error", nil, errors.New("kubectl failed"), false, "kubectl failed")
	podOOMCase(t, "bad JSON", []byte("not json"), nil, false, "decode pod")
}

func podOOMCase(t *testing.T, name string, out []byte, runErr error, wantWrote bool, wantLog string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		var logs bytes.Buffer
		var argv []string
		h := &patrolScanHost{d: &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0)}, podOOMRun: func(got []string) ([]byte, error) { argv = got; return out, runErr }}
		wrote := h.recordPodOOM("gt-sbx-nux", session.SandboxRecord{Session: "gt-sbx-nux"})
		want := []string{"--kubeconfig", diskMaintKubeconfig(town, os.Getenv), "-n", "openshell", "get", "pod", "default--gt-sbx-nux", "-o", "json", "--ignore-not-found"}
		if got, want := strings.Join(argv, " "), strings.Join(want, " "); got != want {
			t.Fatalf("argv = %q, want %q", got, want)
		}
		rows, err := os.ReadFile(town + "/.runtime/metrics/resources/bead-peaks.jsonl")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("reading the peaks file: %v", err)
		}
		logOK := wantLog == "" && logs.Len() == 0 || wantLog != "" && strings.Count(logs.String(), "\n") == 1 && strings.Contains(logs.String(), "gt-sbx-nux") && strings.Contains(logs.String(), wantLog)
		if wrote != wantWrote || (len(rows) > 0) != wantWrote || !logOK {
			t.Fatalf("wrote = %v, rows = %q, logs = %q; want a row: %v, log %q", wrote, rows, logs.String(), wantWrote, wantLog)
		}
	})
}
