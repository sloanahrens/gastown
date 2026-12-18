package deployerreissue

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// valid returns a valid signing request for id, its matching certificate and org.
func valid(t *testing.T, id deployercred.Identity) (csr, cert []byte, org string) {
	t.Helper()
	if org = "gt-deployers"; id == deployercred.IdentityBirdRead {
		org = "gt-birds"
	}
	subject := pkix.Name{CommonName: string(id), Organization: []string{org}}
	csr = doc{name: string(id), request: signed(t, subject, nil, false, false), signer: "kubernetes.io/kube-apiserver-client", usages: "[client auth]", apiVersion: "certificates.k8s.io/v1", kind: "CertificateSigningRequest", seconds: 30 * 24 * 3600}.yaml()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{Subject: subject}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	return csr, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), org
}

func TestIssue(t *testing.T) {
	t.Parallel()
	apply, ops, bird := deployercred.IdentityApply, deployercred.IdentityOps, deployercred.IdentityBirdRead
	_, otherCert, _ := valid(t, ops)
	errWait := errors.New("wait boom")
	rows := []struct {
		name, fail, wantErr string
		id                  deployercred.Identity
		csr, get            []byte
		emptyGets, waits    int
		isErr               error
		calls               int
	}{
		{name: "good apply", id: apply, calls: 5},
		{name: "good ops", id: ops, calls: 5},
		{name: "good bird-read", id: bird, calls: 5},
		{name: "invalid request", id: apply, csr: []byte("not a request"), wantErr: "validate csr"},
		{name: "delete error", id: apply, fail: "delete", wantErr: "delete csr", calls: 1},
		{name: "apply error", id: apply, fail: "apply", wantErr: "apply csr", calls: 2},
		{name: "confirm error", id: apply, fail: "confirm", wantErr: "confirm csr", calls: 3},
		{name: "no answer", id: apply, fail: "no", wantErr: "was not confirmed", calls: 3},
		{name: "approve error", id: apply, fail: "certificate", wantErr: "approve csr", calls: 4},
		{name: "get error", id: apply, fail: "get", wantErr: "get csr", calls: 5},
		{name: "never issued", id: apply, get: []byte{}, wantErr: "csr apply: the certificate was not issued within 20 attempts", calls: 24, waits: 19},
		{name: "late certificate", id: apply, emptyGets: 1, calls: 6, waits: 1},
		{name: "get error on second attempt", id: apply, fail: "get", emptyGets: 1, wantErr: "get csr", calls: 6, waits: 1},
		{name: "wait error", id: apply, fail: "wait", emptyGets: 1, wantErr: "wait for the certificate", calls: 5, waits: 1, isErr: errWait},
		{name: "bad base64 certificate", id: apply, get: []byte("!!!"), wantErr: "empty or not PEM", calls: 5},
		{name: "garbage DER certificate", id: apply, get: []byte(base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("x")}))), wantErr: "parse the certificate", calls: 5},
		{name: "subject mismatch", id: apply, get: []byte(base64.StdEncoding.EncodeToString(otherCert)), wantErr: "subject is not", calls: 5},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			csr, cert, org := valid(t, tc.id)
			if tc.csr != nil {
				csr = tc.csr
			}
			calls, summary, gets, waits := []string{}, "", 0, 0
			kube := func(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
				calls = append(calls, strings.Join(args, " "))
				if args[0] == "apply" && string(stdin) != string(csr) {
					t.Errorf("apply stdin = %q", stdin)
				}
				if args[0] == tc.fail && (args[0] != "get" || gets >= tc.emptyGets) {
					return nil, errors.New("boom")
				}
				if args[0] == "get" {
					gets++
					if gets <= tc.emptyGets {
						return []byte{}, nil
					}
					if tc.get != nil {
						return tc.get, nil
					}
					return []byte(base64.StdEncoding.EncodeToString(cert)), nil
				}
				return nil, nil
			}
			confirm := func(s string) (bool, error) {
				calls, summary = append(calls, "confirm"), s
				if tc.fail == "confirm" {
					return false, errors.New("operator away")
				}
				return tc.fail != "no", nil
			}
			wait := func(_ context.Context, d time.Duration) error {
				waits++
				if d != time.Second {
					t.Errorf("wait = %v", d)
				}
				if tc.fail == "wait" {
					return errWait
				}
				return nil
			}
			got, err := IssueWith(t.Context(), kube, confirm, wait, tc.id, csr)
			if tc.wantErr != "" && (got != nil || err == nil || !strings.Contains(err.Error(), tc.wantErr) || tc.isErr != nil && !errors.Is(err, tc.isErr)) || tc.wantErr == "" && (err != nil || string(got) != string(cert)) {
				t.Fatalf("IssueWith() = %q, %v; wantErr %q", got, err, tc.wantErr)
			}
			full := []string{"delete csr " + string(tc.id) + " --ignore-not-found", "apply -f -", "confirm", "certificate approve " + string(tc.id), "get csr " + string(tc.id) + " -o jsonpath={.status.certificate}"}
			// Exact order: confirm precedes approve, so approving before the answer fails.
			wantCalls := append([]string{}, full[:min(tc.calls, len(full))]...)
			for len(wantCalls) < tc.calls {
				wantCalls = append(wantCalls, full[len(full)-1])
			}
			if strings.Join(calls, ";") != strings.Join(wantCalls, ";") {
				t.Errorf("calls = %q, want %q", calls, wantCalls)
			}
			if waits != tc.waits {
				t.Errorf("waits = %d, want %d", waits, tc.waits)
			}
			if tc.wantErr == "" && !strings.Contains(summary, string(tc.id)+", O="+org+", lifetime 30 days") {
				t.Errorf("summary = %q", summary)
			}
		})
	}
}
