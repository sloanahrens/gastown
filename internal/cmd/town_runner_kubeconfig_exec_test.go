package cmd

import (
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/report"
)

// TestKubeconfigPodExecRefuses: each refusal errors before the run step, and its error never repeats the planted marker.
func TestKubeconfigPodExecRefuses(t *testing.T) {
	t.Parallel()
	type refusal struct {
		name, kubeconfig string
		argv             []string
	}
	tests := []refusal{
		{"an empty kubeconfig", "", []string{"kubectl", "s3cret"}},
		{"a relative kubeconfig", "s3cret", []string{"kubectl"}},
		{"a control character", "/home/ops/\ns3cret", []string{"kubectl"}},
		{"an empty argv", "/home/ops/s3cret", nil},
		{"a non-kubectl argv", "/home/ops/s3cret", []string{"helm", "s3cret"}},
		{"-s with its value attached", "/home/ops/s3cret", []string{"kubectl", "-shttps://s3cret:6443"}},
		{"-s after boolean shorthands", "/home/ops/s3cret", []string{"kubectl", "-itshttps://s3cret:6443"}},
	}
	for _, flag := range []string{"--kubeconfig", "--context", "--server", "-s", "--user", "--cluster", "--token", "--as", "--as-group"} {
		tests = append(tests,
			refusal{flag + " value", "/home/ops/s3cret", []string{"kubectl", flag, "s3cret"}},
			refusal{flag + "=value", "/home/ops/s3cret", []string{"kubectl", flag + "=s3cret"}},
		)
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ran := false
			_, _, err := kubeconfigPodExecWith(tc.kubeconfig, func(*exec.Cmd) error { ran = true; return nil })(t.Context(), tc.argv, nil)
			if err == nil {
				t.Fatal("the refusal returned no error")
			}
			if ran {
				t.Error("the run step was called after a refusal")
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Errorf("error repeats the marker: %v", err)
			}
		})
	}
}

// TestKubeconfigPodExecRuns: the exec site starts kubectl with --kubeconfig after it and no --context.
// A one-dash cluster whose value shorthand comes before any s (-nkube-system, -ojsonpath=...) is not a server pin.
func TestKubeconfigPodExecRuns(t *testing.T) {
	t.Parallel()
	const kubeconfig = "/home/ops/.kube/gt"
	for _, argv := range [][]string{
		{"kubectl", "get", "pods"},
		{"kubectl", "get", "pods", "-nkube-system", "-ojsonpath={.items[*].status}"},
	} {
		var args []string
		if _, _, err := kubeconfigPodExecWith(kubeconfig, func(cmd *exec.Cmd) error { args = cmd.Args; return nil })(t.Context(), argv, nil); err != nil {
			t.Fatalf("kubectl argv %q was refused: %v", argv, err)
		}
		want := append([]string{"kubectl", "--kubeconfig", kubeconfig}, argv[1:]...)
		if !slices.Equal(args, want) {
			t.Errorf("started argv = %q, want %q: --kubeconfig after kubectl and no --context", args, want)
		}
	}
}

// exitStatusErr stands in for the *exec.ExitError of a child that exited with code: collectPodExec
// reads the status through ExitCode, so the exit branch is driven without starting a process.
type exitStatusErr struct{ code int }

func (e exitStatusErr) Error() string { return "exit status" }
func (e exitStatusErr) ExitCode() int { return e.code }

// TestKubeconfigPodExecExitStatus: a child that exits 3 returns status 3, no reply, and an error holding
// the exit status and the stderr tail with its credential replaced.
func TestKubeconfigPodExecExitStatus(t *testing.T) {
	t.Parallel()
	const childStderr = "forbidden\ntoken=abc123 now\n"
	out, status, err := kubeconfigPodExecWith("/home/ops/.kube/gt", func(cmd *exec.Cmd) error {
		if _, err := io.WriteString(cmd.Stderr, childStderr); err != nil {
			t.Fatalf("writing the child's stderr: %v", err)
		}
		return exitStatusErr{code: 3}
	})(t.Context(), []string{"kubectl", "get", "pods"}, nil)
	if err == nil {
		t.Fatal("a child that exits 3 returned no error")
	}
	if status != 3 {
		t.Errorf("status = %d, want the child's exit status 3", status)
	}
	if !strings.Contains(err.Error(), "exited 3") {
		t.Errorf("error = %v, want the exit status 3 named", err)
	}
	if tail := report.Scrub(childStderr); !strings.Contains(err.Error(), tail) {
		t.Errorf("error = %v, want the scrubbed stderr tail %q", err, tail)
	}
	if strings.Contains(err.Error(), "abc123") {
		t.Errorf("error carries the credential: %v", err)
	}
	if len(out) != 0 {
		t.Errorf("reply = %q; want no reply from a child that printed none", out)
	}
}
