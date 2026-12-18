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
		name, kubeErr, wantErr, steps       string
		id                                  deployercred.Identity
		csr, get                            []byte
		emptyGets, wantGets, waits          int
		confirmErr, decline, waitErr, exact bool
		isErr                               error
	}{
		{name: "good apply", id: apply, steps: "delete apply confirm approve", wantGets: 1},
		{name: "good ops", id: ops, steps: "delete apply confirm approve", wantGets: 1},
		{name: "good bird-read", id: bird, steps: "delete apply confirm approve", wantGets: 1},
		{name: "invalid request", id: apply, csr: []byte("not a request"), wantErr: "validate csr"},
		{name: "delete error", id: apply, kubeErr: "delete", wantErr: "delete csr", steps: "delete"},
		{name: "apply error", id: apply, kubeErr: "apply", wantErr: "apply csr", steps: "delete apply"},
		{name: "confirm error", id: apply, confirmErr: true, wantErr: "confirm csr", steps: "delete apply confirm"},
		{name: "no answer", id: apply, decline: true, wantErr: "was not confirmed", steps: "delete apply confirm"},
		{name: "approve error", id: apply, kubeErr: "certificate", wantErr: "approve csr", steps: "delete apply confirm approve"},
		{name: "get error", id: apply, kubeErr: "get", wantErr: "get csr", steps: "delete apply confirm approve", wantGets: 1},
		{name: "never issued", id: apply, emptyGets: 20, wantErr: "get csr " + string(apply) + ": the certificate was not issued within 20 attempts", exact: true, steps: "delete apply confirm approve", wantGets: 20, waits: 19},
		{name: "late certificate", id: apply, emptyGets: 1, steps: "delete apply confirm approve", wantGets: 2, waits: 1},
		{name: "get error on second attempt", id: apply, kubeErr: "get", emptyGets: 1, wantErr: "get csr", steps: "delete apply confirm approve", wantGets: 2, waits: 1},
		{name: "wait error", id: apply, waitErr: true, emptyGets: 1, wantErr: "wait for the certificate", isErr: errWait, steps: "delete apply confirm approve", wantGets: 1, waits: 1},
		{name: "bad base64 certificate", id: apply, get: []byte("!!!"), wantErr: "empty or not PEM", steps: "delete apply confirm approve", wantGets: 1},
		{name: "garbage DER certificate", id: apply, get: []byte(base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("x")}))), wantErr: "parse the certificate", steps: "delete apply confirm approve", wantGets: 1},
		{name: "subject mismatch", id: apply, get: []byte(base64.StdEncoding.EncodeToString(otherCert)), wantErr: "subject is not", steps: "delete apply confirm approve", wantGets: 1},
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
				if args[0] == "get" {
					gets++
					if gets <= tc.emptyGets {
						return []byte{}, nil
					}
				}
				if args[0] == tc.kubeErr {
					return nil, errors.New("boom")
				}
				if args[0] == "get" {
					if tc.get != nil {
						return tc.get, nil
					}
					return []byte(base64.StdEncoding.EncodeToString(cert)), nil
				}
				return nil, nil
			}
			confirm := func(s string) (bool, error) {
				calls, summary = append(calls, "confirm"), s
				if tc.confirmErr {
					return false, errors.New("operator away")
				}
				return !tc.decline, nil
			}
			wait := func(_ context.Context, d time.Duration) error {
				waits++
				if d != time.Second {
					t.Errorf("wait = %v", d)
				}
				if tc.waitErr {
					return errWait
				}
				return nil
			}
			got, err := IssueWith(t.Context(), kube, confirm, wait, tc.id, csr)
			if tc.wantErr != "" && (got != nil || err == nil || !strings.Contains(err.Error(), tc.wantErr) || tc.exact && err.Error() != tc.wantErr || tc.isErr != nil && !errors.Is(err, tc.isErr)) || tc.wantErr == "" && (err != nil || string(got) != string(cert)) {
				t.Fatalf("IssueWith() = %q, %v; wantErr %q", got, err, tc.wantErr)
			}
			full := []string{"delete csr " + string(tc.id) + " --ignore-not-found", "apply -f -", "confirm", "certificate approve " + string(tc.id), "get csr " + string(tc.id) + " -o jsonpath={.status.certificate}"}
			// Exact order: confirm precedes approve, so approving before the answer fails.
			order := map[string]string{"delete": full[0], "apply": full[1], "confirm": full[2], "approve": full[3]}
			wantCalls := []string{}
			for _, step := range strings.Fields(tc.steps) {
				wantCalls = append(wantCalls, order[step])
			}
			for i := 0; i < tc.wantGets; i++ {
				wantCalls = append(wantCalls, full[4])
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
