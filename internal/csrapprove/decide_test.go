package csrapprove_test

import (
	"testing"

	"github.com/steveyegge/gastown/internal/csrapprove"
	"github.com/steveyegge/gastown/internal/deployercred"
)

func TestDecide(t *testing.T) {
	t.Parallel()
	const (
		notOwned = "not a renewable identity name"
		settled  = "already settled"
		notSelf  = "the requester is not the identity"
		own      = "the requester is the identity"
	)
	apply, ops := string(deployercred.IdentityApply), string(deployercred.IdentityOps)
	req := func(name, user string) csrapprove.Request { return csrapprove.Request{Name: name, Username: user} }
	for _, tc := range []struct {
		name   string
		req    csrapprove.Request
		action csrapprove.Action
		reason string
	}{
		{"approve apply", signedRequest(t, apply, nil, nil), csrapprove.ActionApprove, own},
		{"approve ops", signedRequest(t, ops, nil, nil), csrapprove.ActionApprove, own},
		{"skip policy", req("gt-deployer-policy", "gt-deployer-policy"), csrapprove.ActionSkip, notOwned},
		{"skip hook", req("gt-deployer-hook", "gt-deployer-hook"), csrapprove.ActionSkip, notOwned},
		{"skip bird-read", req("gt-bird-read", "gt-bird-read"), csrapprove.ActionSkip, notOwned},
		{"skip near-miss ops-2", req("gt-deployer-ops-2", "gt-deployer-ops-2"), csrapprove.ActionSkip, notOwned},
		{"skip case variant", req("GT-DEPLOYER-OPS", "GT-DEPLOYER-OPS"), csrapprove.ActionSkip, notOwned},
		{"skip padded", req(" gt-deployer-ops", " gt-deployer-ops"), csrapprove.ActionSkip, notOwned},
		{"skip empty name", req("", ""), csrapprove.ActionSkip, notOwned},
		{"skip system masters", req("system:masters", "system:masters"), csrapprove.ActionSkip, notOwned},
		{"skip approved", csrapprove.Request{Name: ops, Username: ops, Approved: true}, csrapprove.ActionSkip, settled},
		{"skip denied", csrapprove.Request{Name: ops, Username: ops, Denied: true}, csrapprove.ActionSkip, settled},
		{"skip failed", csrapprove.Request{Name: ops, Username: ops, Failed: true}, csrapprove.ActionSkip, settled},
		{"skip issued", csrapprove.Request{Name: ops, Username: ops, Issued: true}, csrapprove.ActionSkip, settled},
		{"deny other identity", req(ops, apply), csrapprove.ActionDeny, notSelf},
		{"deny empty requester", req(ops, ""), csrapprove.ActionDeny, notSelf},
		{"deny service account", req(ops, "system:serviceaccount:gt:daemon"), csrapprove.ActionDeny, notSelf},
		{"deny admin user", req(ops, "admin"), csrapprove.ActionDeny, notSelf},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := csrapprove.Decide(tc.req); got != (csrapprove.Decision{Action: tc.action, Reason: tc.reason}) {
				t.Fatalf("Decide(%+v) = %+v, want %s %q", tc.req, got, tc.action, tc.reason)
			}
		})
	}
}
