package deployerreissue

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

func TestRenewWith(t *testing.T) {
	t.Parallel()
	apply, ops, policy, hook, bird := deployercred.IdentityApply, deployercred.IdentityOps, deployercred.IdentityPolicy, deployercred.IdentityHook, deployercred.IdentityBirdRead
	_, otherCert, _ := valid(t, ops)
	writes := func(id deployercred.Identity) []string {
		return []string{"delete csr " + string(id) + " --ignore-not-found", "apply -f -"}
	}
	read := func(id deployercred.Identity) string {
		return "get csr " + string(id) + " -o jsonpath={.status.certificate}"
	}
	cond := func(id deployercred.Identity) string {
		return "get csr " + string(id) + " -o jsonpath={.status.conditions[*].type}"
	}
	rows := []struct {
		name, failStep, wantErr string
		id                      deployercred.Identity
		csr, get                []byte
		emptyGets, wantWaits    int
		denied                  bool
		want                    []string
	}{
		{name: "good ops", id: ops, want: append(writes(ops), read(ops))},
		{name: "good apply", id: apply, want: append(writes(apply), read(apply))},
		{name: "policy", id: policy, wantErr: "gt-deployer-policy does not renew itself"},
		{name: "hook", id: hook, wantErr: "gt-deployer-hook does not renew itself"},
		{name: "bird-read", id: bird, wantErr: "gt-bird-read does not renew itself"},
		{name: "invalid request", id: apply, csr: []byte("not a request"), wantErr: "validate csr"},
		{name: "delete error", id: apply, failStep: "delete", wantErr: "delete csr", want: writes(apply)[:1]},
		{name: "apply error", id: apply, failStep: "apply", wantErr: "apply csr", want: writes(apply)},
		{name: "denied", id: ops, emptyGets: 1, denied: true, wantErr: "denied or failed: Denied", want: append(writes(ops), read(ops), cond(ops))},
		{name: "never issued", id: apply, emptyGets: 45, wantErr: "within 45 attempts", wantWaits: 44, want: append(writes(apply), slices.Repeat([]string{read(apply), cond(apply)}, 45)...)},
		{name: "wrong subject", id: apply, get: []byte(base64.StdEncoding.EncodeToString(otherCert)), wantErr: "subject is not", want: append(writes(apply), read(apply))},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			csr, cert, _ := valid(t, tc.id)
			if tc.csr != nil {
				csr = tc.csr
			}
			calls, gets, waits, last := []string{}, 0, 0, time.Duration(0)
			kube := func(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
				line := strings.Join(args, " ")
				calls = append(calls, line)
				switch {
				case args[0] == tc.failStep:
					return nil, errors.New("boom")
				case args[0] == "apply" && string(stdin) != string(csr):
					t.Errorf("apply stdin = %q", stdin)
				case strings.Contains(line, "conditions"):
					if tc.denied {
						return []byte("Denied"), nil
					}
				case args[0] == "get":
					gets++
					if gets <= tc.emptyGets {
						return nil, nil
					}
					if tc.get != nil {
						return tc.get, nil
					}
					return []byte(base64.StdEncoding.EncodeToString(cert)), nil
				}
				return nil, nil
			}
			wait := func(_ context.Context, d time.Duration) error {
				waits++
				last = d
				return nil
			}
			got, err := RenewWith(t.Context(), kube, wait, tc.id, csr, 45, 10*time.Second)
			if tc.wantErr != "" && (got != nil || err == nil || !strings.Contains(err.Error(), tc.wantErr)) || tc.wantErr == "" && (err != nil || string(got) != string(cert)) {
				t.Fatalf("RenewWith() = %q, %v; wantErr %q", got, err, tc.wantErr)
			}
			// Equal lists also rule out any approve call: no expected list names one.
			if strings.Join(calls, ";") != strings.Join(tc.want, ";") {
				t.Errorf("calls = %q, want %q", calls, tc.want)
			}
			if waits != tc.wantWaits || waits > 0 && last != 10*time.Second {
				t.Errorf("waits = %d, last %v; want %d of 10s", waits, last, tc.wantWaits)
			}
		})
	}
}

func TestRenewIgnoresConfirm(t *testing.T) {
	t.Parallel()
	csr, cert, _ := valid(t, deployercred.IdentityOps)
	kube := func(context.Context, []byte, ...string) ([]byte, error) {
		return []byte(base64.StdEncoding.EncodeToString(cert)), nil
	}
	confirm := func(string) (bool, error) { return false, errors.New("confirm asked") }
	if got, err := Renew(t.Context(), kube, confirm, deployercred.IdentityOps, csr); err != nil || string(got) != string(cert) {
		t.Fatalf("Renew() = %q, %v", got, err)
	}
}
