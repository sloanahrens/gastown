package cmd

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/csrapprove"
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
	flags, err := townDeployerApproveFlagsOf(townDeployerApproveCmd)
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
