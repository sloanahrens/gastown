package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestTierSweepRunnerSidecarStoresOrFails: one parsed read stores one line in
// the run directory through the file function, and every refusal returns an
// error and stores nothing (gt-ios201).
func TestTierSweepRunnerSidecarStoresOrFails(t *testing.T) {
	t.Parallel()
	const good = "usage_usec 100\nthrottled_usec 10\nnr_throttled 1\n4096\n"
	for _, tc := range []struct {
		name       string
		noRunner   bool
		badBackend bool
		badSpec    bool
		noSidecar  bool
		missingDir bool
		runStderr  string
		stdout     string
		wantErr    string
		wantStored bool
	}{
		{name: "a parsed read stores one line", stdout: good, wantStored: true},
		{name: "a plan with no Sidecar step stores nothing", noSidecar: true},
		{name: "a missing runner block is refused", noRunner: true, wantErr: "no runner is configured"},
		{name: "an unknown backend is refused", badBackend: true, wantErr: "podman"},
		{name: "a spec no backend renders is refused", badSpec: true, wantErr: "cpus"},
		{name: "a failed run stores nothing and quotes its stderr", runStderr: "error: the sidecar is gone", wantErr: "the sidecar is gone"},
		{name: "a pod with no host yet is early", runStderr: "error: unable to upgrade connection: pod p does not have a host assigned"},
		{name: "a dind container not started is early", runStderr: `error: unable to upgrade connection: container not found ("dind")`},
		{name: "a pod that already succeeded is done", runStderr: "error: cannot exec into a container in a completed pod; current phase is Succeeded"},
		{name: "a missing runner container is still a failure", runStderr: `error: unable to upgrade connection: container not found ("runner")`, wantErr: "runner"},
		{name: "a runner container that has stopped is early", runStderr: "error: unable to upgrade connection: rpc error: code = Unknown desc = container not running (6f4c9a)"},
		{name: "a dind exec ended with its pod is early", runStderr: "command terminated with exit code 128"},
		{name: "exit code 1 is still a failure", runStderr: "command terminated with exit code 1", wantErr: "exit code 1"},
		{name: "exit 128 beside another error line is still a failure", runStderr: "error: Internal error occurred: boom\ncommand terminated with exit code 128", wantErr: "boom"},
		{name: "an unparsable read stores nothing", stdout: "usage_usec nope\n", wantErr: "usage_usec is not an integer"},
		{name: "an unwritable run directory stores nothing", stdout: good, missingDir: true, wantErr: "no such file or directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, spec, _ := runnerKubernetesDaemon(t, atHour(time.Now(), 15))
			spec.Dind = !tc.noSidecar
			switch {
			case tc.noRunner:
				d.patrolConfig.Patrols.TierSweep.Runner = nil
			case tc.badBackend:
				d.patrolConfig.Patrols.TierSweep.Runner.Backend = "podman"
			case tc.badSpec:
				spec.CPUs = 0
			}
			dir := spec.OutDir
			if tc.missingDir {
				dir = filepath.Join(t.TempDir(), "missing")
				spec.OutDir = dir
			} else if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			d.execCmd = func(*exec.Cmd) ([]byte, []byte, error) {
				if tc.runStderr != "" {
					return []byte(tc.stdout), []byte(tc.runStderr + "\n"), errors.New("exit status 1")
				}
				return []byte(tc.stdout), nil, nil
			}
			err := d.tierSweepRunnerSidecar(context.Background(), spec)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
			}
			data, readErr := os.ReadFile(filepath.Join(dir, "dind-cgroup.jsonl"))
			if !tc.wantStored {
				if readErr == nil {
					t.Fatalf("stored %q, want nothing", data)
				}
				return
			}
			if readErr != nil {
				t.Fatal(readErr)
			}
			for _, want := range []string{`"usage_usec":100`, `"nr_throttled":1`, `"delta_usage_usec":0`, `"memory_peak":4096`} {
				if !strings.Contains(string(data), want) {
					t.Errorf("stored %q, want it to contain %s", data, want)
				}
			}
		})
	}
}

// TestTierSweepSidecarEarly: a failed dind cgroup read is early or done for the
// four shapes the progress read also treats that way, and for an exec the
// runtime tore down with its container (gt-ynojt0). It is a failure for the
// runner container's own missing-container message, a refused connection, the
// upgrade phrase alone, and the teardown report beside another line (gt-vg7y6r,
// gt-tujo6s).
func TestTierSweepSidecarEarly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stderr string
		want   bool
	}{
		{name: "a pod with no host yet is early", stderr: "error: unable to upgrade connection: pod p does not have a host assigned", want: true},
		{name: "a dind container not started is early", stderr: `error: unable to upgrade connection: container not found ("dind")`, want: true},
		{name: "a pod that already succeeded is done", stderr: "error: cannot exec into a container in a completed pod; current phase is Succeeded", want: true},
		{name: "a runner container that has stopped is early", stderr: "error: unable to upgrade connection: rpc error: code = Unknown desc = container not running (6f4c9a)", want: true},
		{name: "a runner container's missing container is a failure", stderr: `error: unable to upgrade connection: container not found ("runner")`},
		{name: "the container-not-running phrase alone is a failure", stderr: "error: container not running (6f4c9a)"},
		{name: "the two container-not-running phrases on separate lines are a failure", stderr: "error: unable to upgrade connection\nerror: container not running (6f4c9a)"},
		{name: "a refused connection is a failure", stderr: "error: dial tcp 10.0.0.1:10250: connect: connection refused"},
		{name: "the upgrade phrase alone is a failure", stderr: "error: unable to upgrade connection: forbidden"},
		{name: "a torn-down exec's bare report is early", stderr: "command terminated with exit code 128", want: true},
		{name: "a torn-down exec's report with a blank line around it is early", stderr: "\ncommand terminated with exit code 128\n", want: true},
		{name: "exit code 1 is a failure", stderr: "command terminated with exit code 1"},
		{name: "exit code 12 is a failure", stderr: "command terminated with exit code 12"},
		{name: "exit code 1280 is a failure", stderr: "command terminated with exit code 1280"},
		{name: "exit code 137 is a failure", stderr: "command terminated with exit code 137"},
		{name: "the report after an error prefix is a failure", stderr: "error: command terminated with exit code 128"},
		{name: "the report beside another error line is a failure", stderr: "error: Internal error occurred: boom\ncommand terminated with exit code 128"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tierSweepSidecarEarly([]byte(tc.stderr)); got != tc.want {
				t.Errorf("tierSweepSidecarEarly(%q) = %t, want %t", tc.stderr, got, tc.want)
			}
		})
	}
}
