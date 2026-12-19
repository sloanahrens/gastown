package cmd

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// recordIdentity is a create func that records the bead step in the event slice.
func recordIdentity(events *[]string, err error) func() (*beads.Issue, error) {
	return func() (*beads.Issue, error) { *events = append(*events, "create"); return nil, err }
}

func TestRigAddIdentityOrder(t *testing.T) {
	t.Parallel()
	cause := errors.New("bead write refused")
	t.Run("gateway: bead after push", func(t *testing.T) {
		t.Parallel()
		w, events, _ := fakeRigAddWorkspace(t, "http://gateway.test:7440")
		gatewayErr, identityErr := w.runWithIdentity(context.Background(), "/town", "gastown", "gt", recordIdentity(events, cause))
		if gatewayErr != nil || !errors.Is(identityErr, cause) {
			t.Fatalf("gatewayErr = %v, identityErr = %v, want nil and the create failure", gatewayErr, identityErr)
		}
		if push, bead := slices.Index(*events, "push /town"), slices.Index(*events, "create"); push < 0 || bead < push {
			t.Errorf("events = %q, want the bead create after the push", *events)
		}
	})
	t.Run("no gateway: bead only", func(t *testing.T) {
		t.Parallel()
		w, events, _ := fakeRigAddWorkspace(t, "")
		gatewayErr, identityErr := w.runWithIdentity(context.Background(), "/town", "gastown", "gt", recordIdentity(events, nil))
		if gatewayErr != nil || identityErr != nil || !slices.Equal(*events, []string{"create"}) {
			t.Errorf("gatewayErr = %v, identityErr = %v, events = %q, want nil, nil, [create]: no temp workspace, bd.real or push", gatewayErr, identityErr, *events)
		}
	})
}

func TestRigAddIdentityAfterGatewayFailure(t *testing.T) {
	t.Parallel()
	cause := errors.New("gateway answered 503")
	t.Run("failed push and failed bead are separate", func(t *testing.T) {
		t.Parallel()
		w, events, _ := fakeRigAddWorkspace(t, "http://gateway.test:7440")
		w.push = func(context.Context, string) (string, error) {
			*events = append(*events, "push")
			return "", cause
		}
		identityCause := errors.New("bead write refused")
		gatewayErr, identityErr := w.runWithIdentity(context.Background(), "/town", "gastown", "gt", recordIdentity(events, identityCause))
		if !errors.Is(gatewayErr, cause) || !errors.Is(identityErr, identityCause) {
			t.Errorf("gatewayErr = %v, identityErr = %v, want the two failures returned separately", gatewayErr, identityErr)
		}
		if push, bead := slices.Index(*events, "push"), slices.Index(*events, "create"); push < 0 || bead < push {
			t.Errorf("events = %q, want the bead create after the failed push", *events)
		}
	})
	t.Run("failed workspace step still runs the bead", func(t *testing.T) {
		t.Parallel()
		w, events, _ := fakeRigAddWorkspace(t, "http://gateway.test:7440")
		w.bdReal = func(context.Context, string, []string, []string) error { return cause }
		gatewayErr, identityErr := w.runWithIdentity(context.Background(), "/town", "gastown", "gt", recordIdentity(events, nil))
		if !errors.Is(gatewayErr, cause) || identityErr != nil || !slices.Contains(*events, "create") {
			t.Errorf("gatewayErr = %v, identityErr = %v, events = %q, want the bd.real failure, nil, and a bead create", gatewayErr, identityErr, *events)
		}
	})
	t.Run("no bead step for a rig with no prefix", func(t *testing.T) {
		t.Parallel()
		w, events, _ := fakeRigAddWorkspace(t, "")
		gatewayErr, identityErr := w.runWithIdentity(context.Background(), "/town", "gastown", "", nil)
		if gatewayErr != nil || identityErr != nil || len(*events) != 0 {
			t.Errorf("gatewayErr = %v, identityErr = %v, events = %q, want all empty", gatewayErr, identityErr, *events)
		}
	})
}
