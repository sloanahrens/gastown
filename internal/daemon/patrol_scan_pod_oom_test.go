package daemon

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/session"
)

// TestPatrolScanPodOOM holds recordPodOOM to the pod it reads and the row it
// writes: a killed pod writes one row whose argv names the injected kubeconfig,
// namespace, pod and --ignore-not-found; a gone pod writes and logs nothing; a
// refusal logs once with the sandbox name.
func TestPatrolScanPodOOM(t *testing.T) {
	t.Parallel()
	oom := []byte(`{"spec":{"containers":[{"name":"agent","resources":{"limits":{"memory":"4Gi"}}}]},"status":{"containerStatuses":[{"name":"agent","state":{"terminated":{"reason":"OOMKilled","finishedAt":"2026-12-07T10:00:00Z"}}}]}}`)
	host := filepath.Join(".runtime", "sbx-k8s", "kubeconfig")
	inContainer := map[string]string{config.ContainerModeEnv: config.SupervisorContainer}
	cases := []struct {
		name, kubeconfig string
		vars             map[string]string
		out              []byte
		runErr           error
		wantRow, wantLog bool
	}{
		{name: "oomkilled pod", kubeconfig: host, out: oom, wantRow: true},
		{name: "oomkilled pod in the container", kubeconfig: filepath.Join(".runtime", "container", "kubeconfig.yaml"), vars: inContainer, out: oom, wantRow: true},
		{name: "pod gone", kubeconfig: host},
		{name: "command error", kubeconfig: host, runErr: errors.New("exit status 1"), wantLog: true},
		{name: "bad JSON", kubeconfig: host, out: []byte("not json"), wantLog: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const sandbox = "gt-sbx-nux"
			town := t.TempDir()
			var logs bytes.Buffer
			var argv []string
			h := &patrolScanHost{d: &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0)},
				podOOMGetenv: func(key string) string { return tc.vars[key] },
				podOOMRun:    func(got []string) ([]byte, error) { argv = got; return tc.out, tc.runErr }}
			wrote := h.recordPodOOM(sandbox, session.SandboxRecord{Session: sandbox})
			want := []string{"--kubeconfig", filepath.Join(town, tc.kubeconfig), "-n", "openshell", "get", "pod", "default--" + sandbox, "-o", "json", "--ignore-not-found"}
			if !slices.Equal(argv, want) {
				t.Fatalf("argv = %q, want %q", argv, want)
			}
			rows, err := os.ReadFile(filepath.Join(town, ".runtime", "metrics", "resources", "bead-peaks.jsonl"))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("reading the peaks file: %v", err)
			}
			rowOK := strings.Contains(string(rows), `"sandbox":"`+sandbox+`"`)
			logged := logs.String()
			logOK := logged == "" && !tc.wantLog ||
				tc.wantLog && strings.Count(logged, "\n") == 1 && strings.Contains(logged, "pod OOM read") && strings.Contains(logged, sandbox)
			if wrote != tc.wantRow || rowOK != tc.wantRow || !logOK {
				t.Fatalf("wrote = %v, row = %v, log = %q; want row %v, log %v", wrote, rowOK, logged, tc.wantRow, tc.wantLog)
			}
		})
	}
}
