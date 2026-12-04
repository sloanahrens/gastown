package session

import (
	"context"
	"errors"
	"fmt"
)

// ErrSandboxNameHeld marks a create the gateway refused because a sandbox of
// the seat's name still exists (gt-kv0axf).
var ErrSandboxNameHeld = errors.New("the gateway still holds a sandbox of the seat's name")

// markNameHeld wraps createErr with ErrSandboxNameHeld when the gateway still
// holds a sandbox of the seat's name; every other answer leaves it unchanged.
func (b *openshellBackend) markNameHeld(ctx context.Context, name string, createErr error) error {
	if createErr == nil {
		return nil
	}
	if exists, err := b.cli.Exists(ctx, name); err == nil && exists {
		return fmt.Errorf("%w: %w", ErrSandboxNameHeld, createErr)
	}
	return createErr
}
