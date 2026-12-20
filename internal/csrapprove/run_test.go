package csrapprove_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/csrapprove"
	"github.com/steveyegge/gastown/internal/deployercred"
)

// runAPI lists reqs or listErr and records calls; fail maps "approve <name>" or "deny <name>" to that call's error.
type runAPI struct {
	reqs    []csrapprove.Request
	listErr error
	fail    map[string]error
	calls   []string
}

func (f *runAPI) List(context.Context) ([]csrapprove.Request, error) {
	f.calls = append(f.calls, "list")
	return f.reqs, f.listErr
}
func (f *runAPI) Approve(_ context.Context, name, reason string) error {
	return f.record("approve", name, reason)
}
func (f *runAPI) Deny(_ context.Context, name, reason string) error {
	return f.record("deny", name, reason)
}
func (f *runAPI) record(verb, name, reason string) error {
	f.calls = append(f.calls, verb+" "+name+": "+reason)
	return f.fail[verb+" "+name]
}

func TestRun(t *testing.T) {
	t.Parallel()
	const wantReason = "gt automatic renewal: requester, subject, signer, usages and lifetime verified"
	apply, ops := string(deployercred.IdentityApply), string(deployercred.IdentityOps)
	approveErr, listErr := errors.New("approve refused"), errors.New("list refused")
	applyReq, opsReq := signedRequest(t, apply, nil, nil), signedRequest(t, ops, nil, nil)
	for _, tc := range []struct {
		name         string
		reqs         []csrapprove.Request
		listErr      error
		fail         map[string]error
		wantOutcomes []string
		wantErr      error
		wantCalls    []string
	}{
		{"approve apply then ops in list order", []csrapprove.Request{applyReq, opsReq}, nil, nil, []string{"approve " + apply, "approve " + ops}, nil, []string{"list", "approve " + apply + ": " + wantReason, "approve " + ops + ": " + wantReason}},
		{"skip policy with no outcome and no call", []csrapprove.Request{{Name: "gt-deployer-policy", Username: "gt-deployer-policy"}}, nil, nil, nil, nil, []string{"list"}},
		{"failed approve kept and next still approved", []csrapprove.Request{applyReq, opsReq}, nil, map[string]error{"approve " + apply: approveErr}, []string{"approve " + apply, "approve " + ops}, approveErr, []string{"list", "approve " + apply + ": " + wantReason, "approve " + ops + ": " + wantReason}},
		{"list error returns no outcomes and no call", nil, listErr, nil, nil, listErr, []string{"list"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api := &runAPI{reqs: tc.reqs, listErr: tc.listErr, fail: tc.fail}
			outcomes, err := csrapprove.Run(t.Context(), api)
			var got []string
			for _, o := range outcomes {
				got = append(got, string(o.Action)+" "+o.Name)
			}
			if !slices.Equal(got, tc.wantOutcomes) {
				t.Fatalf("Run(%s) outcomes = %v, want %v", tc.name, got, tc.wantOutcomes)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Run(%s) err = %v, want %v", tc.name, err, tc.wantErr)
			}
			if !slices.Equal(api.calls, tc.wantCalls) {
				t.Fatalf("Run(%s) calls = %v, want %v", tc.name, api.calls, tc.wantCalls)
			}
		})
	}
}
