//go:build unix

package cmd

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestTownDeployerReissueColimaFetcher(t *testing.T) {
	t.Parallel()
	const token = "token=credential-shaped-value"
	t.Run("argv", func(t *testing.T) {
		t.Parallel()
		var got []string
		_, err := colimaFetcher(func(c *exec.Cmd) error { got = c.Args; return nil })(t.Context())
		want := []string{"colima", "ssh", "-p", "gt-control", "--", "cat", "/etc/rancher/k3s/k3s.yaml"}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("colimaFetcher argv = %q, err %v; want %q", got, err, want)
		}
	})
	t.Run("stdout returned", func(t *testing.T) {
		t.Parallel()
		got, err := colimaFetcher(func(c *exec.Cmd) error { _, _ = c.Stdout.Write([]byte("apiVersion: v1\n")); return nil })(t.Context())
		if err != nil || string(got) != "apiVersion: v1\n" {
			t.Errorf("colimaFetcher = %q, %v; want the control kubeconfig", got, err)
		}
	})
	t.Run("exit names only the status", func(t *testing.T) {
		t.Parallel()
		out, err := colimaFetcher(func(c *exec.Cmd) error {
			_, _ = c.Stdout.Write([]byte(token))
			_, _ = c.Stderr.Write([]byte(token))
			return exitStatusErr{code: 3}
		})(t.Context())
		if len(out) != 0 || err == nil || !strings.Contains(err.Error(), "exited 3") || strings.Contains(err.Error(), token) {
			t.Fatalf("error = %v, want exited 3 and none of the child's output", err)
		}
	})
}
