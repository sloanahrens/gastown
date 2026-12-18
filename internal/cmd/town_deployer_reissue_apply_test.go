package cmd

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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

// newTestApply builds the apply seam with the server, a CA reader that returns "CA", and a CA parent under t.TempDir().
func newTestApply(t *testing.T, run func(*exec.Cmd) error) reissueApply {
	return reissueApply{run: run, server: "https://127.0.0.1:64459", readCA: func() ([]byte, error) { return []byte("CA"), nil }, caParent: t.TempDir()}
}

func TestTownDeployerReissueApplyMakeArgv(t *testing.T) {
	t.Parallel()
	run, calls := fakeDeployerRun("")
	csr, newDir, err := newTestApply(t, run).Make(context.Background(), deployercred.IdentityApply, 30, "20261218T131500Z")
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

func TestTownDeployerReissueApplyPolicyArgv(t *testing.T) {
	t.Parallel()
	const stamp = "20261218T131500Z"
	kc := reissueDeployerHome + "/gt-deployer-policy.kubeconfig"
	dir := reissueDeployerHome + "/.gt/deployer-policy-" + stamp
	t.Run("make", func(t *testing.T) {
		t.Parallel()
		run, calls := fakeDeployerRun("")
		csr, newDir, err := newTestApply(t, run).Make(context.Background(), deployercred.IdentityPolicy, 1, stamp)
		if err != nil {
			t.Fatalf("Make: %v", err)
		}
		want := [][]string{
			{"sudo", "-u", "gt-deployer", "/bin/cp", "-p", kc, kc + ".before-" + stamp},
			{"sudo", "-u", "gt-deployer", "/usr/local/libexec/gt-deployer/gt", "town", "deployer", "csr", "--as-user", "gt-deployer", "--name", "gt-deployer-policy", "--days", "1", "--dir", dir},
		}
		if !reflect.DeepEqual(*calls, want) {
			t.Errorf("Make ran %q, want the policy before-copy then csr %q", *calls, want)
		}
		if string(csr) != "CSR" || newDir != dir {
			t.Errorf("Make returned csr %q and dir %q, want dir %q", csr, newDir, dir)
		}
	})
	t.Run("write", func(t *testing.T) {
		t.Parallel()
		run, calls := fakeDeployerRun("")
		a := newTestApply(t, run)
		kubeconfig, err := a.Write(context.Background(), deployercred.IdentityPolicy, dir, []byte("CERT"))
		if err != nil {
			t.Fatalf("Write: %v", err)
		}
		ca := filepath.Join(a.caParent, "gt-reissue-ca-deployer-policy-"+stamp, "ca.crt")
		want := [][]string{{"sudo", "-u", "gt-deployer", "/usr/local/libexec/gt-deployer/gt", "town", "deployer", "kubeconfig", "--as-user", "gt-deployer", "--name", "gt-deployer-policy", "--dir", dir, "--server", "https://127.0.0.1:64459", "--ca", ca, "--cert", "/dev/stdin"}}
		if !reflect.DeepEqual(*calls, want) {
			t.Errorf("Write ran %q, want %q", *calls, want)
		}
		if kubeconfig != dir+"/gt-deployer-policy.kubeconfig" {
			t.Errorf("Write returned %q, want the policy kubeconfig in the new directory", kubeconfig)
		}
		gone(t, filepath.Dir(ca))
	})
}

func TestTownDeployerReissueApplyWriteArgv(t *testing.T) {
	t.Parallel()
	run, calls := fakeDeployerRun("")
	var stdin []byte
	a := newTestApply(t, func(cmd *exec.Cmd) error {
		stdin, _ = io.ReadAll(cmd.Stdin)
		return run(cmd)
	})
	newDir := reissueDeployerHome + "/.gt/deployer-20261218T131500Z"
	kubeconfig, err := a.Write(context.Background(), deployercred.IdentityApply, newDir, []byte("CERT"))
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	// Dropping --dir from the argv, or the certificate from stdin, fails this row.
	ca := filepath.Join(a.caParent, "gt-reissue-ca-deployer-20261218T131500Z", "ca.crt")
	want := [][]string{{"sudo", "-u", "gt-deployer", "/usr/local/libexec/gt-deployer/gt", "town", "deployer", "kubeconfig", "--as-user", "gt-deployer", "--name", "gt-deployer-apply", "--dir", newDir, "--server", "https://127.0.0.1:64459", "--ca", ca, "--cert", "/dev/stdin"}}
	if !reflect.DeepEqual(*calls, want) || string(stdin) != "CERT" {
		t.Errorf("Write ran %q with stdin %q, want %q with CERT", *calls, stdin, want)
	}
	if kubeconfig != newDir+"/gt-deployer-apply.kubeconfig" {
		t.Errorf("Write returned %q", kubeconfig)
	}
	// The production constructor must wire the exec step; a nil run would panic in Make.
	if newReissueApply("", nil, "").run == nil {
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
		{name: "make: a non-apply identity is refused before any command", id: ops, want: "is not the apply or policy identity"},
		{name: "write: the kubeconfig verb fails", id: apply, write: true, failOn: "kubeconfig", want: "write the kubeconfig", calls: 1},
		{name: "write: a non-apply identity is refused before any command", id: ops, write: true, want: "is not the apply or policy identity"},
	}
	for _, tt := range tests {
		run, calls := fakeDeployerRun(tt.failOn)
		a := newTestApply(t, run)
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

// TestTownDeployerReissueApplyCAFile: --ca names a file holding readCA's bytes while the verb runs; the file and its directory are gone after Write, on success or failure.
func TestTownDeployerReissueApplyCAFile(t *testing.T) {
	t.Parallel()
	newDir := reissueDeployerHome + "/.gt/deployer-20261218T131500Z"
	for _, failOn := range []string{"", "kubeconfig"} {
		var caPath string
		var during []byte
		a := newTestApply(t, func(cmd *exec.Cmd) error {
			caPath = cmd.Args[slices.Index(cmd.Args, "--ca")+1]
			during, _ = os.ReadFile(caPath)
			if failOn != "" && slices.Contains(cmd.Args, failOn) {
				return errors.New("boom")
			}
			return nil
		})
		_, err := a.Write(context.Background(), deployercred.IdentityApply, newDir, []byte("CERT"))
		if (err != nil) != (failOn != "") {
			t.Fatalf("Write (failOn %q) err = %v", failOn, err)
		}
		if string(during) != "CA" {
			t.Errorf("CA file held %q while the verb ran, want readCA's bytes", during)
		}
		gone(t, caPath)
		gone(t, filepath.Dir(caPath))
	}
}

// TestTownDeployerReissueApplyCAErrors: a readCA error and a placement error each stop before the verb and name their step.
func TestTownDeployerReissueApplyCAErrors(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, want string }{{"readCA", "read the cluster CA"}, {"placement", "place the cluster CA"}} {
		run, calls := fakeDeployerRun("")
		a := newTestApply(t, run)
		if tt.name == "readCA" {
			a.readCA = func() ([]byte, error) { return nil, errors.New("no CA") }
		} else {
			a.caParent = filepath.Join(t.TempDir(), "missing")
		}
		_, err := a.Write(context.Background(), deployercred.IdentityApply, reissueDeployerHome+"/.gt/deployer-20261218T131500Z", []byte("CERT"))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want it to name %q", tt.name, err, tt.want)
		}
		if len(*calls) != 0 {
			t.Errorf("%s: ran %d commands, want none", tt.name, len(*calls))
		}
	}
}
