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
	"time"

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
			wrote := h.recordPodOOM(sandbox, session.SandboxRecord{Session: sandbox, Rig: "gastown", Polecat: "slit", WorkBead: "gt-locdrl"})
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
			logOK := logged == "" && !tc.wantLog && !tc.wantRow ||
				tc.wantLog && strings.Count(logged, "\n") == 1 && strings.Contains(logged, "pod OOM read") && strings.Contains(logged, sandbox) ||
				tc.wantRow && strings.Count(logged, "\n") == 1 && strings.Contains(logged, "rig gastown") && strings.Contains(logged, "polecat slit") && strings.Contains(logged, "bead gt-locdrl")
			if wrote != tc.wantRow || rowOK != tc.wantRow || !logOK {
				t.Fatalf("wrote = %v, row = %v, log = %q; want row %v, log %v", wrote, rowOK, logged, tc.wantRow, tc.wantLog)
			}
		})
	}
}

// TestPatrolScanPodOOMReadBudget: one host allows three pod reads and then refuses; a new host allows again (gt-bn9vu8).
func TestPatrolScanPodOOMReadBudget(t *testing.T) {
	t.Parallel()
	first, next := &patrolScanHost{}, &patrolScanHost{}
	for i, want := range []bool{true, true, true, false, false} {
		if got := first.allowPodOOMRead(); got != want {
			t.Fatalf("read %d on one host: allowPodOOMRead() = %v, want %v", i+1, got, want)
		}
	}
	if !next.allowPodOOMRead() {
		t.Fatal("a new host refused its first read")
	}
}

// TestPatrolScanPodOOMReadsOncePerKill: one pod read per recorded kill (gt-locdrl).
func TestPatrolScanPodOOMReadsOncePerKill(t *testing.T) {
	t.Parallel()
	oom := []byte(`{"spec":{"containers":[{"name":"agent","resources":{"limits":{"memory":"4Gi"}}}]},"status":{"containerStatuses":[{"name":"agent","state":{"terminated":{"reason":"OOMKilled","finishedAt":"2026-12-07T10:00:00Z"}}}]}}`)
	town := t.TempDir()
	var out []byte
	runs := 0
	h := &patrolScanHost{d: &Daemon{config: &Config{TownRoot: town}, logger: log.New(&bytes.Buffer{}, "", 0)},
		podOOMGetenv: func(string) string { return "" },
		podOOMRun:    func([]string) ([]byte, error) { runs++; return out, nil }}
	step := func(what string, seat session.SandboxRecord, wantWrote bool, wantRuns, wantRows int) {
		t.Helper()
		got := h.recordPodOOM(seat.Session, seat)
		rows, err := os.ReadFile(filepath.Join(town, ".runtime", "metrics", "resources", "bead-peaks.jsonl"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("reading the peaks file: %v", err)
		}
		if n := strings.Count(string(rows), "\n"); got != wantWrote || runs != wantRuns || n != wantRows {
			t.Fatalf("%s: wrote = %v, runs = %d, rows = %d; want wrote %v, runs %d, rows %d", what, got, runs, n, wantWrote, wantRuns, wantRows)
		}
	}
	created := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	seat := session.SandboxRecord{Session: "gt-sbx-nux", Rig: "gastown", Polecat: "slit", WorkBead: "gt-locdrl", CreatedAt: created}
	out = oom
	step("the first read of a kill writes its row", seat, true, 1, 1)
	step("a second call for the kill runs no command and writes no row", seat, false, 1, 1)
	seat.CreatedAt = created.Add(time.Hour)
	step("a new created_at is read again", seat, true, 2, 2)
	seat.CreatedAt = created.Add(2 * time.Hour)
	out = nil
	step("a pod gone writes no row and remembers nothing", seat, false, 3, 2)
	out = oom
	step("a call that wrote no row is read again on the next call", seat, true, 4, 3)
}
