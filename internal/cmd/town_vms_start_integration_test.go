//go:build integration

package cmd

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// execRunner returns a command's standard output when the command succeeds
// (gt-gr4dmu): the child is a real sh process, so the bytes come from the OS.
func TestIntegrationExecRunnerReturnsStdout(t *testing.T) {
	t.Parallel()
	out, err := execRunner(context.Background(), "sh", "-c", "printf ready")
	if err != nil {
		t.Fatalf("execRunner(printf ready) err = %v, want nil", err)
	}
	if got := string(out); got != "ready" {
		t.Errorf("execRunner(printf ready) stdout = %q, want %q", got, "ready")
	}
}

// A failing exit is an *exec.ExitError carrying the exit status, and the child's
// stdout is neither returned nor part of the error text (gt-gr4dmu).
func TestIntegrationExecRunnerFailingExitCarriesNoOutput(t *testing.T) {
	t.Parallel()
	out, err := execRunner(context.Background(), "sh", "-c", "printf secret-stdout; exit 3")
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("execRunner(exit 3) err = %v (%T), want *exec.ExitError", err, err)
	}
	if got := exitErr.ExitCode(); got != 3 {
		t.Errorf("execRunner(exit 3) exit code = %d, want 3", got)
	}
	if len(out) != 0 {
		t.Errorf("execRunner(exit 3) stdout = %q, want none on a failing exit", out)
	}
	if strings.Contains(err.Error(), "secret-stdout") {
		t.Errorf("execRunner(exit 3) error %q carries the child's stdout", err)
	}
}
