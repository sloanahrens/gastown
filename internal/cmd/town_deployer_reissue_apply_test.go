package cmd

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// fakeDeployerRun starts no process: it records each argv, fails any command naming failOn, and writes "CSR".
func fakeDeployerRun(failOn string) (func(*exec.Cmd) error, *[][]string) {
	var calls [][]string
	return func(cmd *exec.Cmd) error {
		calls = append(calls, cmd.Args)
		if failOn != "" && slices.Contains(cmd.Args, failOn) {
			return errors.New("boom")
		}
		_, _ = cmd.Stdout.Write([]byte("CSR"))
		return nil
	}, &calls
}

// newTestApply builds the apply seam with the server and CA the Write rows use.
func newTestApply(run func(*exec.Cmd) error) reissueApply {
	return reissueApply{run: run, server: "https://127.0.0.1:64459", caFile: reissueDeployerHome + "/ca.crt"}
}

func TestTownDeployerReissueApplyMakeArgv(t *testing.T) {
	t.Parallel()
	run, calls := fakeDeployerRun("")
	csr, newDir, err := newTestApply(run).Make(context.Background(), deployercred.IdentityApply, 30, "20261218T131500Z")
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	apply := reissueDeployerHome + "/gt-deployer-apply.kubeconfig"
	// The before-copy is the first call; removing it makes csr the first call and this fails.
	want := [][]string{
		{"sudo", "-u", "gt-deployer", "/bin/cp", "-p", apply, apply + ".before-20261218T131500Z"},
		{"sudo", "-u", "gt-deployer", "/usr/local/libexec/gt-deployer/gt", "town", "deployer", "csr", "--as-user", "gt-deployer", "--name", "gt-deployer-apply", "--days", "30", "--dir", reissueDeployerHome + "/.gt/deployer-20261218T131500Z"},
	}
	if !reflect.DeepEqual(*calls, want) {
		t.Errorf("Make ran %q, want the before-copy then csr %q", *calls, want)
	}
	if string(csr) != "CSR" || newDir != reissueDeployerHome+"/.gt/deployer-20261218T131500Z" {
		t.Errorf("Make returned csr %q and dir %q", csr, newDir)
	}
}

func TestTownDeployerReissueApplyWriteArgv(t *testing.T) {
	t.Parallel()
	run, calls := fakeDeployerRun("")
	var stdin []byte
	a := newTestApply(func(cmd *exec.Cmd) error {
		stdin, _ = io.ReadAll(cmd.Stdin)
		return run(cmd)
	})
	newDir := reissueDeployerHome + "/.gt/deployer-20261218T131500Z"
	kubeconfig, err := a.Write(context.Background(), deployercred.IdentityApply, newDir, []byte("CERT"))
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	// Dropping --dir from the argv, or the certificate from stdin, fails this row.
	want := [][]string{{"sudo", "-u", "gt-deployer", "/usr/local/libexec/gt-deployer/gt", "town", "deployer", "kubeconfig", "--as-user", "gt-deployer", "--name", "gt-deployer-apply", "--dir", newDir, "--server", "https://127.0.0.1:64459", "--ca", reissueDeployerHome + "/ca.crt", "--cert", "/dev/stdin"}}
	if !reflect.DeepEqual(*calls, want) || string(stdin) != "CERT" {
		t.Errorf("Write ran %q with stdin %q, want %q with CERT", *calls, stdin, want)
	}
	if kubeconfig != newDir+"/gt-deployer-apply.kubeconfig" {
		t.Errorf("Write returned %q", kubeconfig)
	}
	// The production constructor must wire the exec step; a nil run would panic in Make.
	if newReissueApply("", "").run == nil {
		t.Error("newReissueApply leaves the exec step unset")
	}
}

func TestTownDeployerReissueApplyErrors(t *testing.T) {
	t.Parallel()
	apply, ops := deployercred.IdentityApply, deployercred.IdentityOps
	newDir := reissueDeployerHome + "/.gt/deployer-20261218T131500Z"
	tests := []struct {
		name, failOn, want string
		id                 deployercred.Identity
		write              bool
		calls              int
	}{
		{name: "make: the before-copy fails, so csr never runs", id: apply, failOn: "/bin/cp", want: "back up the kubeconfig", calls: 1},
		{name: "make: csr fails", id: apply, failOn: "csr", want: "make the signing request", calls: 2},
		{name: "make: a non-apply identity is refused before any command", id: ops, want: "is not the apply identity"},
		{name: "write: the kubeconfig verb fails", id: apply, write: true, failOn: "kubeconfig", want: "write the kubeconfig", calls: 1},
		{name: "write: a non-apply identity is refused before any command", id: ops, write: true, want: "is not the apply identity"},
	}
	for _, tt := range tests {
		run, calls := fakeDeployerRun(tt.failOn)
		a := newTestApply(run)
		var err error
		if tt.write {
			_, err = a.Write(context.Background(), tt.id, newDir, []byte("CERT"))
		} else {
			_, _, err = a.Make(context.Background(), tt.id, 30, "20261218T131500Z")
		}
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want it to name %q", tt.name, err, tt.want)
		}
		if len(*calls) != tt.calls {
			t.Errorf("%s: ran %d commands, want %d", tt.name, len(*calls), tt.calls)
		}
	}
}
