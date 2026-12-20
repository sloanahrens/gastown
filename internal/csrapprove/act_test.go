package csrapprove_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/csrapprove"
	"github.com/steveyegge/gastown/internal/deployercred"
)

type recordingAPI struct {
	calls []string
	err   error
}

func (f *recordingAPI) List(context.Context) ([]csrapprove.Request, error) { return nil, nil }
func (f *recordingAPI) Approve(_ context.Context, name, reason string) error {
	f.calls = append(f.calls, "approve "+name+": "+reason)
	return f.err
}
func (f *recordingAPI) Deny(_ context.Context, name, reason string) error {
	f.calls = append(f.calls, "deny "+name+": "+reason)
	return f.err
}

func TestAct(t *testing.T) {
	t.Parallel()
	const wantReason = "gt automatic renewal: requester, subject, signer, usages and lifetime verified"
	const notSelf = "the requester is not the identity"
	apply, ops := string(deployercred.IdentityApply), string(deployercred.IdentityOps)
	approveErr, denyErr := errors.New("approve refused"), errors.New("deny refused")
	for _, tc := range []struct {
		name      string
		req       csrapprove.Request
		err       error
		wantOK    bool
		want      csrapprove.Outcome
		wantCalls []string
	}{
		{"approve ops", signedRequest(t, ops, nil, nil), nil, true, csrapprove.Outcome{Name: ops, Action: csrapprove.ActionApprove, Reason: wantReason}, []string{"approve " + ops + ": " + wantReason}},
		{"approve apply", signedRequest(t, apply, nil, nil), nil, true, csrapprove.Outcome{Name: apply, Action: csrapprove.ActionApprove, Reason: wantReason}, []string{"approve " + apply + ": " + wantReason}},
		{"skip policy", csrapprove.Request{Name: "gt-deployer-policy", Username: "gt-deployer-policy"}, nil, false, csrapprove.Outcome{}, nil},
		{"skip settled", csrapprove.Request{Name: ops, Username: ops, Approved: true}, nil, false, csrapprove.Outcome{}, nil},
		{"deny wrong requester", csrapprove.Request{Name: ops, Username: apply}, nil, true, csrapprove.Outcome{Name: ops, Action: csrapprove.ActionDeny, Reason: notSelf}, []string{"deny " + ops + ": " + notSelf}},
		{"approve error kept", signedRequest(t, ops, nil, nil), approveErr, true, csrapprove.Outcome{Name: ops, Action: csrapprove.ActionApprove, Reason: wantReason, Err: approveErr}, []string{"approve " + ops + ": " + wantReason}},
		{"deny error kept", csrapprove.Request{Name: ops, Username: apply}, denyErr, true, csrapprove.Outcome{Name: ops, Action: csrapprove.ActionDeny, Reason: notSelf, Err: denyErr}, []string{"deny " + ops + ": " + notSelf}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api := &recordingAPI{err: tc.err}
			got, ok := csrapprove.Act(t.Context(), api, tc.req)
			if ok != tc.wantOK {
				t.Fatalf("Act(%s) ok = %v, want %v", tc.name, ok, tc.wantOK)
			}
			if got.Name != tc.want.Name || got.Action != tc.want.Action || got.Reason != tc.want.Reason || !errors.Is(got.Err, tc.want.Err) {
				t.Fatalf("Act(%s) = %+v, want %+v", tc.name, got, tc.want)
			}
			if !slices.Equal(api.calls, tc.wantCalls) {
				t.Fatalf("Act(%s) calls = %v, want %v", tc.name, api.calls, tc.wantCalls)
			}
		})
	}
}
