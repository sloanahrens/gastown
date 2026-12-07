package forgejoprov

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/forgejotest"
)

// registryBot and registryTokenName are the account and token minted.
const (
	registryBot       = DefaultBotPrefix + "registry"
	registryTokenName = "registry-token-test"
)

// registryWire sends requests to the fake except as its faults say; it counts DELETEs.
type registryWire struct {
	fake                         *forgejotest.Fake
	dropPost, loseReply, failDel bool
	deletes                      int
}

func (w *registryWire) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodDelete {
		w.deletes++
	}
	if (req.Method == http.MethodDelete && w.failDel) || (req.Method == http.MethodPost && w.dropPost) {
		return failingTransport{}.RoundTrip(req)
	}
	resp, err := w.fake.RoundTrip(req)
	if err == nil && w.loseReply && req.Method == http.MethodPost {
		_ = resp.Body.Close()
		return nil, errors.New("connection reset by peer")
	}
	return resp, err
}

// registryRow is one way StoreRegistryToken can end. A failed revoke leaves the token live
// and names it in the error, so the error names the token when wantRevoke && wantLive.
type registryRow struct {
	name                                      string
	setup                                     func(f *forgejotest.Fake)
	wire                                      registryWire
	wantErr, wantStored, wantLive, wantRevoke bool
}

// TestStoreRegistryTokenRows runs each row against a fake holding the bot and repository.
func TestStoreRegistryTokenRows(t *testing.T) {
	t.Parallel()
	refuseStore := func(f *forgejotest.Fake) { f.SecretRefusal = http.StatusInternalServerError }
	rows := []registryRow{
		{name: "stored", wantStored: true, wantLive: true},
		{name: "store", setup: refuseStore, wantErr: true, wantRevoke: true},
		{name: "noreply", wire: registryWire{loseReply: true}, wantErr: true, wantRevoke: true},
		{name: "noreply unmade", wire: registryWire{dropPost: true}, wantErr: true, wantRevoke: true},
		{name: "refused", setup: func(f *forgejotest.Fake) { f.Adminless = true }, wantErr: true},
		{name: "revoke", setup: refuseStore, wire: registryWire{failDel: true}, wantErr: true, wantLive: true, wantRevoke: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := forgejotest.New()
			f.AddRepo(secretRepoPath)
			f.SeedUser(registryBot, "registry@"+DefaultBotEmailDomain)
			f.NewToken = func() string { return leakyValue }
			if row.setup != nil {
				row.setup(f)
			}
			w := row.wire
			w.fake = f
			err := scopedClient(&w).StoreRegistryToken(context.Background(), secretOwner, secretRepoName, registryTokenName)
			if (err != nil) != row.wantErr {
				t.Fatalf("StoreRegistryToken returned %v, want an error: %t", err, row.wantErr)
			}
			msg := fmt.Sprint(err)
			if named := row.wantRevoke && row.wantLive; strings.Contains(msg, registryTokenName) != named {
				t.Fatalf("the error %q names the token %t, want %t", msg, !named, named)
			}
			for _, leak := range leakedForms(t, leakyValue) {
				if strings.Contains(msg, leak) {
					t.Fatal("the error carries the token value")
				}
			}
			stored, _ := f.Secret(secretRepoPath, "REGISTRY_TOKEN")
			if (stored == leakyValue) != row.wantStored {
				t.Fatalf("REGISTRY_TOKEN holds the minted value %t, want %t", stored == leakyValue, row.wantStored)
			}
			scopes, live := f.TokenScopes(registryBot, registryTokenName)
			if live != row.wantLive || (live && !slices.Equal(scopes, []string{"write:package"})) {
				t.Fatalf("the minted token is held %t with scopes %v, want held %t with write:package", live, scopes, row.wantLive)
			}
			if (w.deletes > 0) != row.wantRevoke {
				t.Fatalf("the run sent %d revokes, want a revoke: %t", w.deletes, row.wantRevoke)
			}
		})
	}
}
