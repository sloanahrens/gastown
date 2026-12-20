package deployerreissue

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

func TestAwaitCertificate(t *testing.T) {
	t.Parallel()
	id := deployercred.IdentityApply
	_, cert, org := valid(t, id)
	_, otherCert, _ := valid(t, deployercred.IdentityOps)
	const certPath = "jsonpath={.status.certificate}"
	const condPath = "jsonpath={.status.conditions[*].type}"
	rows := []struct {
		name      string
		plan      awaitPlan
		emptyGets int
		cond      string
		condErr   bool
		get       []byte
		wrongCert bool
		wantErr   string
		wantGets  int
		wantConds int
		wantWaits int
		wantCert  bool
	}{
		{name: "certificate on third attempt", plan: awaitPlan{attempts: 5, interval: 7 * time.Second}, emptyGets: 2, wantGets: 3, wantWaits: 2, wantCert: true},
		{name: "denied stops wait", plan: awaitPlan{attempts: 20, interval: time.Second, checkDenied: true}, emptyGets: 1, cond: "Pending Denied", wantErr: "the signing request was denied or failed: Denied", wantGets: 1, wantConds: 1},
		{name: "failed stops wait", plan: awaitPlan{attempts: 20, interval: time.Second, checkDenied: true}, emptyGets: 1, cond: "Failed", wantErr: "the signing request was denied or failed: Failed", wantGets: 1, wantConds: 1},
		{name: "denied check off reads no conditions", plan: awaitPlan{attempts: 1, interval: time.Second}, emptyGets: 1, cond: "Denied", wantErr: "get csr " + string(id) + ": the certificate was not issued within 1 attempts", wantGets: 1},
		{name: "attempts run out", plan: awaitPlan{attempts: 3, interval: 2 * time.Second}, emptyGets: 3, wantErr: "get csr " + string(id) + ": the certificate was not issued within 3 attempts", wantGets: 3, wantWaits: 2},
		{name: "conditions read error", plan: awaitPlan{attempts: 3, interval: time.Second, checkDenied: true}, emptyGets: 1, condErr: true, wantErr: "conditions boom", wantGets: 1, wantConds: 1},
		{name: "empty or non-PEM answer", plan: awaitPlan{attempts: 3, interval: time.Second}, get: []byte(base64.StdEncoding.EncodeToString([]byte(" "))), wantErr: "get csr " + string(id) + ": the certificate is empty or not PEM", wantGets: 1},
		{name: "wrong subject", plan: awaitPlan{attempts: 3, interval: time.Second}, wrongCert: true, wantErr: "get csr " + string(id) + ": the certificate subject is not CN=" + string(id) + ", O=" + org, wantGets: 1},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls []string
			var waitArgs []time.Duration
			gets := 0
			run := func(step string, stdin []byte, args ...string) ([]byte, error) {
				call := strings.Join(args, " ")
				calls = append(calls, call)
				if args[len(args)-1] == condPath {
					if tc.condErr {
						return nil, errors.New("conditions boom")
					}
					return []byte(tc.cond), nil
				}
				gets++
				if gets <= tc.emptyGets {
					return []byte{}, nil
				}
				if tc.get != nil {
					return tc.get, nil
				}
				if tc.wrongCert {
					return []byte(base64.StdEncoding.EncodeToString(otherCert)), nil
				}
				return []byte(base64.StdEncoding.EncodeToString(cert)), nil
			}
			wait := func(_ context.Context, d time.Duration) error {
				waitArgs = append(waitArgs, d)
				return nil
			}
			got, err := awaitCertificate(t.Context(), run, wait, id, Request{Name: id, Organization: org}, tc.plan)
			if tc.wantErr != "" {
				if got != nil || err == nil || err.Error() != tc.wantErr {
					t.Fatalf("awaitCertificate() = %q, %v; want error %q", got, err, tc.wantErr)
				}
			} else if err != nil || !tc.wantCert || string(got) != string(cert) {
				t.Fatalf("awaitCertificate() = %q, %v; want certificate", got, err)
			}
			wantCalls := []string{}
			for i := 0; i < tc.wantGets; i++ {
				wantCalls = append(wantCalls, "get csr "+string(id)+" -o "+certPath)
				if i < tc.wantConds {
					wantCalls = append(wantCalls, "get csr "+string(id)+" -o "+condPath)
				}
			}
			if strings.Join(calls, ";") != strings.Join(wantCalls, ";") {
				t.Errorf("calls = %q, want %q", calls, wantCalls)
			}
			if len(waitArgs) != tc.wantWaits {
				t.Errorf("waits = %v, want %d of %v", waitArgs, tc.wantWaits, tc.plan.interval)
			}
			for _, d := range waitArgs {
				if d != tc.plan.interval {
					t.Errorf("wait = %v, want %v", d, tc.plan.interval)
				}
			}
		})
	}
}
