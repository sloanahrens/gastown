package cmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/internal/csrapprove"
	"github.com/steveyegge/gastown/internal/deployercred"
)

// approveEnv is the environment of a pod when inPod, and of the host otherwise.
func approveEnv(inPod bool) func(string) string {
	return func(key string) string {
		if inPod && key == podEnv {
			return "10.0.0.1"
		}
		return ""
	}
}

// TestTownDeployerApproveRefusesOutsidePod: outside a pod the refusal comes before any read.
func TestTownDeployerApproveRefusesOutsidePod(t *testing.T) {
	t.Parallel()
	const refusal = "gt town deployer approve runs only inside a pod, where the ServiceAccount token is mounted"
	host := townDeployerApproveHost{
		getenv:   approveEnv(false),
		readFile: func(p string) ([]byte, error) { t.Errorf("read %s outside a pod", p); return nil, nil },
		newAPI: func(string, []byte, func() (string, error)) (csrapprove.API, error) {
			t.Error("newAPI called outside a pod")
			return nil, nil
		},
	}
	flags := townDeployerApproveFlags{api: defaultApproveAPI, tokenFile: defaultApproveToken, caFile: defaultApproveCAFile}
	if err := runTownDeployerApproveIn(context.Background(), host, flags, io.Discard); err == nil || err.Error() != refusal {
		t.Fatalf("outside a pod: err = %v, want %q", err, refusal)
	}
}

// TestTownDeployerApproveCanceledBeforeRead: a canceled context is returned before the CA is read.
func TestTownDeployerApproveCanceledBeforeRead(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	host := townDeployerApproveHost{getenv: approveEnv(true), readFile: func(p string) ([]byte, error) { t.Errorf("read %s after cancel", p); return nil, nil }}
	flags := townDeployerApproveFlags{api: defaultApproveAPI, tokenFile: defaultApproveToken, caFile: defaultApproveCAFile}
	if err := runTownDeployerApproveIn(ctx, host, flags, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context: err = %v, want context.Canceled", err)
	}
}

// TestTownDeployerApproveAPIScheme: an --api that is not an https address is refused before any read,
// since the ServiceAccount token would be sent to it.
func TestTownDeployerApproveAPIScheme(t *testing.T) {
	t.Parallel()
	for _, api := range []string{"http://10.0.0.1:6443", "https://", "10.0.0.1:6443"} {
		t.Run(api, func(t *testing.T) {
			t.Parallel()
			host := townDeployerApproveHost{getenv: approveEnv(true), readFile: func(p string) ([]byte, error) { t.Errorf("read %s for --api %q", p, api); return nil, nil }}
			flags := townDeployerApproveFlags{api: api, tokenFile: defaultApproveToken, caFile: defaultApproveCAFile}
			if err := runTownDeployerApproveIn(context.Background(), host, flags, io.Discard); err == nil || !strings.Contains(err.Error(), "is not an https address") {
				t.Fatalf("--api %q: err = %v, want the not-https refusal", api, err)
			}
		})
	}
}

// TestTownDeployerApproveFlagsMissing: a command without the approve flags returns the read error naming --api,
// from the flag reader and from the command handler, which stops there before reading the host.
func TestTownDeployerApproveFlagsMissing(t *testing.T) {
	t.Parallel()
	if _, err := townDeployerApproveFlagsOf(&cobra.Command{}); err == nil || !strings.Contains(err.Error(), "--api") {
		t.Fatalf("flags: err = %v, want the flag read error naming --api", err)
	}
	if err := runTownDeployerApprove(&cobra.Command{}, nil); err == nil || !strings.Contains(err.Error(), "--api") {
		t.Fatalf("handler: err = %v, want the flag read error naming --api", err)
	}
}

// TestTownDeployerApproveCAReadError: an unreadable CA file is returned naming the file.
func TestTownDeployerApproveCAReadError(t *testing.T) {
	t.Parallel()
	missing := errors.New("no such file")
	host := townDeployerApproveHost{getenv: approveEnv(true), readFile: func(string) ([]byte, error) { return nil, missing }}
	flags := townDeployerApproveFlags{api: defaultApproveAPI, tokenFile: defaultApproveToken, caFile: "/etc/gt/ca.crt"}
	if err := runTownDeployerApproveIn(context.Background(), host, flags, io.Discard); !errors.Is(err, missing) || !strings.Contains(err.Error(), "/etc/gt/ca.crt") {
		t.Fatalf("CA read error: err = %v, want the error naming /etc/gt/ca.crt", err)
	}
}

// TestTownDeployerApproveDefaults: with no flags the seam gets the default base, the CA and a token reader
// of the default token file. The seam's error, a token read error and both unwired cases are returned.
func TestTownDeployerApproveDefaults(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := map[string][]byte{defaultApproveCAFile: []byte("CA-PEM"), defaultApproveToken: []byte("tok\n")}
	host := townDeployerApproveHost{getenv: approveEnv(true), readFile: func(p string) ([]byte, error) {
		if data, ok := files[p]; ok {
			return data, nil
		}
		return nil, errors.New("no file " + p)
	}}
	fresh := &cobra.Command{}
	addTownDeployerApproveFlags(fresh)
	flags, err := townDeployerApproveFlagsOf(fresh)
	if err != nil {
		t.Fatal(err)
	}
	seamErr := errors.New("seam refused")
	var base string
	var ca []byte
	var token func() (string, error)
	host.newAPI = func(b string, c []byte, tok func() (string, error)) (csrapprove.API, error) {
		base, ca, token = b, c, tok
		return nil, seamErr
	}
	if err := runTownDeployerApproveIn(ctx, host, flags, io.Discard); !errors.Is(err, seamErr) {
		t.Fatalf("err = %v, want the seam's error", err)
	}
	if got, err := token(); base != defaultApproveAPI || string(ca) != "CA-PEM" || err != nil || got != "tok" {
		t.Fatalf("seam got base %q, CA %q, token %q, %v; want the defaults and tok", base, ca, got, err)
	}
	delete(files, defaultApproveToken)
	if _, err := token(); err == nil {
		t.Fatal("token() with no token file = nil error, want the read error")
	}
	host.newAPI = nil
	if err := runTownDeployerApproveIn(ctx, host, flags, io.Discard); err == nil || !strings.Contains(err.Error(), "no cluster client is wired") {
		t.Fatalf("unwired seam: err = %v, want the not-wired error", err)
	}
	host.newAPI = func(string, []byte, func() (string, error)) (csrapprove.API, error) { return nil, nil }
	if err := runTownDeployerApproveIn(ctx, host, flags, io.Discard); err == nil || !strings.Contains(err.Error(), "not wired yet") {
		t.Fatalf("seam with no pass: err = %v, want the not-wired-pass error", err)
	}
}

// approveFake is the cluster seam the pass drives: it lists reqs and fails approve with approveErr.
type approveFake struct {
	reqs       []csrapprove.Request
	approveErr error
}

func (f *approveFake) List(context.Context) ([]csrapprove.Request, error) { return f.reqs, nil }
func (f *approveFake) Approve(context.Context, string, string) error      { return f.approveErr }
func (f *approveFake) Deny(context.Context, string, string) error         { return nil }

// approvableRequest returns the request the apply identity makes, as the API returns it, which the approver approves.
func approvableRequest(t *testing.T) csrapprove.Request {
	t.Helper()
	_, raw, err := deployercred.NewRequest(deployercred.IdentityApply, 24*time.Hour, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Spec struct {
			Request           string   `yaml:"request"`
			SignerName        string   `yaml:"signerName"`
			Usages            []string `yaml:"usages"`
			ExpirationSeconds int64    `yaml:"expirationSeconds"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	id := string(deployercred.IdentityApply)
	return csrapprove.Request{Name: id, Username: id, SignerName: doc.Spec.SignerName, Usages: doc.Spec.Usages, ExpirationSeconds: doc.Spec.ExpirationSeconds, Request: doc.Spec.Request}
}

// approveFailWriter fails every write with err, so the print paths' error comes back.
type approveFailWriter struct{ err error }

func (w approveFailWriter) Write([]byte) (int, error) { return 0, w.err }

// TestTownDeployerApprovePrintWriteError: a write failure while printing an outcome is returned.
func TestTownDeployerApprovePrintWriteError(t *testing.T) {
	t.Parallel()
	writeErr := errors.New("write failed")
	outcomes := []csrapprove.Outcome{{Name: "deployer", Action: csrapprove.ActionApprove}}
	if err := printApproveOutcomes(approveFailWriter{err: writeErr}, outcomes); !errors.Is(err, writeErr) {
		t.Fatalf("printApproveOutcomes err = %v, want the write error", err)
	}
}

// TestTownDeployerApproveRunWriteError: a write failure during the pass is returned by the command.
func TestTownDeployerApproveRunWriteError(t *testing.T) {
	t.Parallel()
	writeErr := errors.New("write failed")
	ops := string(deployercred.IdentityOps)
	api := &approveFake{reqs: []csrapprove.Request{{Name: ops, Username: "someone-else"}}}
	host := townDeployerApproveHost{
		getenv:   approveEnv(true),
		readFile: func(string) ([]byte, error) { return []byte("CA-PEM"), nil },
		newAPI:   func(string, []byte, func() (string, error)) (csrapprove.API, error) { return api, nil },
	}
	flags := townDeployerApproveFlags{api: defaultApproveAPI, tokenFile: defaultApproveToken, caFile: defaultApproveCAFile}
	if err := runTownDeployerApproveIn(context.Background(), host, flags, approveFailWriter{err: writeErr}); !errors.Is(err, writeErr) {
		t.Fatalf("runTownDeployerApproveIn err = %v, want the write error", err)
	}
}

// TestTownDeployerApprovePrintsEachAction: the pass prints one line per approve, deny or failed call, prints
// nothing when it makes no call, and returns the failed call's error so the Job fails.
func TestTownDeployerApprovePrintsEachAction(t *testing.T) {
	t.Parallel()
	apply, ops := string(deployercred.IdentityApply), string(deployercred.IdentityOps)
	approvable := approvableRequest(t)
	failure := errors.New("boom")
	rows := []struct {
		name       string
		reqs       []csrapprove.Request
		approveErr error
		want       string
		wantErr    error
	}{
		{"approve", []csrapprove.Request{approvable}, nil, "approved " + apply + "\n", nil},
		{"deny", []csrapprove.Request{{Name: ops, Username: "someone-else"}}, nil, "denied " + ops + ": the requester is not the identity\n", nil},
		{"nothing to do", []csrapprove.Request{{Name: apply, Username: apply, Approved: true}}, nil, "", nil},
		{"failed approve", []csrapprove.Request{approvable}, failure, "failed " + apply + ": boom\n", failure},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			api := &approveFake{reqs: row.reqs, approveErr: row.approveErr}
			host := townDeployerApproveHost{
				getenv:   approveEnv(true),
				readFile: func(string) ([]byte, error) { return []byte("CA-PEM"), nil },
				newAPI:   func(string, []byte, func() (string, error)) (csrapprove.API, error) { return api, nil },
			}
			flags := townDeployerApproveFlags{api: defaultApproveAPI, tokenFile: defaultApproveToken, caFile: defaultApproveCAFile}
			err := runTownDeployerApproveIn(context.Background(), host, flags, &out)
			if out.String() != row.want {
				t.Fatalf("output = %q, want %q", out.String(), row.want)
			}
			if !errors.Is(err, row.wantErr) {
				t.Fatalf("err = %v, want %v", err, row.wantErr)
			}
		})
	}
}
