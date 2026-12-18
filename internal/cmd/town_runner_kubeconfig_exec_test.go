package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// kubeconfigExecChildEnv marks the child that TestKubeconfigPodExecHelper is.
const kubeconfigExecChildEnv = "KUBECONFIG_EXEC_CHILD"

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
func TestKubeconfigPodExecRuns(t *testing.T) {
	t.Parallel()
	const kubeconfig = "/home/ops/.kube/gt"
	var args []string
	if _, _, err := kubeconfigPodExecWith(kubeconfig, func(cmd *exec.Cmd) error { args = cmd.Args; return nil })(t.Context(), []string{"kubectl", "get", "pods"}, nil); err != nil {
		t.Fatalf("a kubectl argv was refused: %v", err)
	}
	if !slices.Equal(args, []string{"kubectl", "--kubeconfig", kubeconfig, "get", "pods"}) {
		t.Errorf("started argv = %q, want --kubeconfig after kubectl and no --context", args)
	}
}

// TestKubeconfigPodExecExitStatus: a child that exits 3 returns status 3, no reply, and an error holding
// the exit status and the stderr tail with its credential replaced.
func TestKubeconfigPodExecExitStatus(t *testing.T) {
	t.Parallel()
	out, status, err := kubeconfigPodExecWith("/home/ops/.kube/gt", func(cmd *exec.Cmd) error {
		//testpolicy:allow no-subprocess — exec.ExitError has no public constructor, so the exit-status branch of podExecOutcome can only be driven by a real child; the child is this test binary re-run under an environment flag, starts no external program, does not sleep, and exits 3 at once
		helper := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestKubeconfigPodExecHelper$", "-test.count=1")
		helper.Env = append(os.Environ(), kubeconfigExecChildEnv+"=1")
		helper.Stdout = cmd.Stdout
		helper.Stderr = cmd.Stderr
		return helper.Run()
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
	if !strings.Contains(err.Error(), "forbidden [redacted] now") {
		t.Errorf("error = %v, want the stderr tail with the credential replaced", err)
	}
	if strings.Contains(err.Error(), "abc123") {
		t.Errorf("error carries the credential: %v", err)
	}
	if len(out) != 0 {
		t.Errorf("reply = %q; want no reply from a child that printed none", out)
	}
}

// TestKubeconfigPodExecHelper is the child of TestKubeconfigPodExecExitStatus: it writes a
// credential-shaped line to stderr and exits 3. It does nothing unless the environment flag is set.
func TestKubeconfigPodExecHelper(t *testing.T) {
	t.Parallel()
	if os.Getenv(kubeconfigExecChildEnv) == "" {
		return
	}
	fmt.Fprint(os.Stderr, "forbidden\ntoken=abc123 now\n")
	os.Exit(3)
}
