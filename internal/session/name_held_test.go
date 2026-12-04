package session

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/sandbox"
)

// TestMarkNameHeld: only a create the gateway refused while still holding the
// seat's name carries ErrSandboxNameHeld; every other answer leaves it alone.
func TestMarkNameHeld(t *testing.T) {
	t.Parallel()
	createErr := errors.New("creating sandbox: sandbox already exists")
	tests := []struct {
		name      string
		held      bool
		fake      *sandbox.Fake
		createErr error
	}{
		{"the gateway still holds the name", true, &sandbox.Fake{Reply: map[string]string{"get": openshellReadyReply}}, createErr},
		{"sandbox not found", false, &sandbox.Fake{Stderr: map[string]string{"get": notFoundReplyText}, Err: map[string]error{"get": errors.New("exit status 1")}}, createErr},
		{"the get fails", false, &sandbox.Fake{Err: map[string]error{"get": errors.New("gateway unreachable")}}, createErr},
		{"nil create error", false, &sandbox.Fake{}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, _ := openshellTestBackend(t.TempDir(), openshellTestProfile, tt.fake)
			got := b.markNameHeld(context.Background(), openshellTestSession, tt.createErr)
			switch {
			case tt.createErr == nil:
				if got != nil {
					t.Fatalf("got = %v, want nil", got)
				}
			case tt.held:
				if !errors.Is(got, ErrSandboxNameHeld) || !errors.Is(got, tt.createErr) {
					t.Fatalf("got = %v, want ErrSandboxNameHeld and the create error", got)
				}
				if !strings.Contains(got.Error(), tt.createErr.Error()) {
					t.Errorf("got = %v, want the create text kept", got)
				}
			default:
				if got != tt.createErr {
					t.Errorf("got = %v, want the create error unchanged", got)
				}
				if errors.Is(got, ErrSandboxNameHeld) {
					t.Errorf("got = %v, want no ErrSandboxNameHeld", got)
				}
			}
		})
	}
}
