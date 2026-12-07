package forgejoprov

import (
	"context"
	"errors"
	"fmt"
)

// StoreRegistryToken mints a write:package token named tokenName for the registry bot
// and stores it as the REGISTRY_TOKEN secret of owner/repo, so no person sees the value.
// A mint that got no reply revokes the token by name, a refused mint revokes nothing, and
// a store error revokes the minted token. A failed revoke is named in the error.
func (c *Client) StoreRegistryToken(ctx context.Context, owner, repo, tokenName string) error {
	user := DefaultBotPrefix + "registry"
	value, err := c.MintToken(user, tokenName, []string{"write:package"})
	if err != nil {
		if !errors.Is(err, ErrNotDone) {
			return err
		}
		return c.revokeAfter(user, tokenName, err)
	}
	if err := c.SetRepoSecret(ctx, owner, repo, "REGISTRY_TOKEN", value); err != nil {
		return c.revokeAfter(user, tokenName, err)
	}
	return nil
}

// revokeAfter revokes the token named name and returns cause. A token that is not there
// needs no revoke; a failed revoke is joined to cause and names the token.
func (c *Client) revokeAfter(user, name string, cause error) error {
	err := c.RevokeToken(user, name)
	if err == nil || errors.Is(err, ErrNoToken) {
		return cause
	}
	return fmt.Errorf("%w; the token %s of %s could not be revoked, so it is still live: %w", cause, name, user, err)
}
