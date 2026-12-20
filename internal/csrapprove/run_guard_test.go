package csrapprove_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/csrapprove"
	"github.com/steveyegge/gastown/internal/deployercred"
)

// cancelAPI calls cancel when the approve for cancelAfter returns, as a deadline would.
type cancelAPI struct {
	*runAPI
	cancelAfter string
	cancel      context.CancelFunc
}

func (f *cancelAPI) Approve(ctx context.Context, name, reason string) error {
	err := f.runAPI.Approve(ctx, name, reason)
	if name == f.cancelAfter {
		f.cancel()
	}
	return err
}

func TestRunStopsWhenContextEnds(t *testing.T) {
	t.Parallel()
	apply, ops := string(deployercred.IdentityApply), string(deployercred.IdentityOps)
	approveErr := errors.New("approve refused")
	applyReq, opsReq := signedRequest(t, apply, nil, nil), signedRequest(t, ops, nil, nil)
	applyCall := "approve " + apply + ": gt automatic renewal: requester, subject, signer, usages and lifetime verified"
	for _, tc := range []struct {
		name         string
		preCancel    bool
		fail         map[string]error
		wantOutcomes []string
		wantErrs     []error
		wantCalls    []string
	}{
		{"canceled before the first request makes no approve", true, nil, nil, []error{context.Canceled}, []string{"list"}},
		{"canceled after the first approve leaves the second untouched", false, nil, []string{"approve " + apply}, []error{context.Canceled}, []string{"list", applyCall}},
		{"failed approve and later cancel are both returned", false, map[string]error{"approve " + apply: approveErr}, []string{"approve " + apply}, []error{approveErr, context.Canceled}, []string{"list", applyCall}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.preCancel {
				cancel()
			}
			api := &cancelAPI{runAPI: &runAPI{reqs: []csrapprove.Request{applyReq, opsReq}, fail: tc.fail}, cancelAfter: apply, cancel: cancel}
			outcomes, err := csrapprove.Run(ctx, api)
			var got []string
			for _, o := range outcomes {
				got = append(got, string(o.Action)+" "+o.Name)
			}
			if !slices.Equal(got, tc.wantOutcomes) {
				t.Fatalf("Run(%s) outcomes = %v, want %v", tc.name, got, tc.wantOutcomes)
			}
			for _, want := range tc.wantErrs {
				if !errors.Is(err, want) {
					t.Fatalf("Run(%s) err = %v, want it to wrap %v", tc.name, err, want)
				}
			}
			if !slices.Equal(api.calls, tc.wantCalls) {
				t.Fatalf("Run(%s) calls = %v, want %v", tc.name, api.calls, tc.wantCalls)
			}
		})
	}
}

func TestRunWrapsListError(t *testing.T) {
	t.Parallel()
	listErr := errors.New("list refused")
	_, err := csrapprove.Run(t.Context(), &runAPI{listErr: listErr})
	if !errors.Is(err, listErr) || err.Error() != "list signing requests: list refused" {
		t.Fatalf("Run err = %v, want %v wrapped as %q", err, listErr, "list signing requests: list refused")
	}
}
