package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"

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
	if err := runTownDeployerApproveIn(context.Background(), host, flags); err == nil || err.Error() != refusal {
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
	if err := runTownDeployerApproveIn(ctx, host, flags); !errors.Is(err, context.Canceled) {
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
			if err := runTownDeployerApproveIn(context.Background(), host, flags); err == nil || !strings.Contains(err.Error(), "is not an https address") {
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
	if err := runTownDeployerApproveIn(context.Background(), host, flags); !errors.Is(err, missing) || !strings.Contains(err.Error(), "/etc/gt/ca.crt") {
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
	if err := runTownDeployerApproveIn(ctx, host, flags); !errors.Is(err, seamErr) {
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
	if err := runTownDeployerApproveIn(ctx, host, flags); err == nil || !strings.Contains(err.Error(), "no cluster client is wired") {
		t.Fatalf("unwired seam: err = %v, want the not-wired error", err)
	}
	host.newAPI = func(string, []byte, func() (string, error)) (csrapprove.API, error) { return nil, nil }
	if err := runTownDeployerApproveIn(ctx, host, flags); err == nil || !strings.Contains(err.Error(), "not wired yet") {
		t.Fatalf("seam with no pass: err = %v, want the not-wired-pass error", err)
	}
}
