package main

import (
	"bytes"
	"context"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/forgejoprov"
	"github.com/steveyegge/gastown/internal/forgejotest"
	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) { os.Exit(unittier.Main(m)) }

const (
	adminFile = "/etc/gt/admin.env"
	testRepo  = "app"
	testName  = "registry-secret-app-20261106-203500"
	// leakyValue holds a quote, a backslash, a control character and non-ASCII runes, which
	// a JSON encoder escapes: an echo of it would differ from the raw form.
	leakyValue = "q\"uote\\back<tag>&amp\x07noéπ"
)

// newFake returns a fake holding the registry bot and owner/app; it mints leakyValue.
func newFake(owner string) *forgejotest.Fake {
	f := forgejotest.New()
	f.NewToken = func() string { return leakyValue }
	f.SeedUser(registryAccount, "registry@"+forgejoprov.DefaultBotEmailDomain)
	f.AddRepo(owner + "/" + testRepo)
	f.ClearCalls()
	return f
}

// fileTokenEnv is the default env seam: the test clock, no environment token, the admin
// token in adminFile, and the fake's transport.
func fileTokenEnv(f *forgejotest.Fake) env {
	return env{
		Now:    func() time.Time { return time.Date(2026, 11, 6, 20, 35, 0, 0, time.UTC) },
		Getenv: func(string) string { return "" },
		ReadFile: func(path string) ([]byte, error) {
			if path != adminFile {
				return nil, fs.ErrNotExist
			}
			return []byte("FORGEJO_ADMIN_TOKEN=" + forgejotest.AdminToken + "\n"), nil
		},
		HTTP: &http.Client{Transport: f},
	}
}

// fileArgs puts the fake's API root ahead of args, and the admin token file when withFile.
func fileArgs(withFile bool, args ...string) []string {
	args = append([]string{"--api-url", forgejotest.APIRoot + forgejotest.APIPath}, args...)
	if withFile {
		args = append([]string{"--admin-token-file", adminFile}, args...)
	}
	return args
}

// runIn runs the command on the env seam and complete argument list a row builds.
func runIn(e env, args []string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), args, e, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// TestRegistrySecretRows runs each way the command can end against the fake.
func TestRegistrySecretRows(t *testing.T) {
	t.Parallel()
	owner := config.DefaultForgeOwner
	rows := []struct {
		name string
		args []string
		// setup replaces the env seam and args for a row that needs a file tree or another source.
		setup      func(*testing.T, *forgejotest.Fake) (env, []string)
		refuse     int
		wantCode   int
		wantOut    string
		wantCalls  bool
		wantStored bool
	}{
		{name: "stored", args: fileArgs(true, "--repo", testRepo), wantCode: forgejoprov.ExitOK, wantOut: "RESULT: stored REGISTRY_TOKEN on " + owner + "/app\n", wantCalls: true, wantStored: true},
		{name: "usage", wantCode: forgejoprov.ExitUsage},
		{name: "usage dotdot", args: fileArgs(true, "--repo", ".."), wantCode: forgejoprov.ExitUsage},
		{name: "usage no town.json", args: fileArgs(true, "--repo", testRepo, "--town-root", t.TempDir()), wantCode: forgejoprov.ExitUsage},
		{name: "failure", args: fileArgs(true, "--repo", testRepo), refuse: http.StatusInternalServerError, wantCode: forgejoprov.ExitFailure, wantCalls: true},
		{name: "dry", args: fileArgs(true, "--repo", testRepo, "--dry-run"), wantCode: forgejoprov.ExitOK, wantOut: "target: " + owner + "/app secret REGISTRY_TOKEN\n"},
		{name: "flag", args: fileArgs(true, "--repo", testRepo, "--no-such-flag"), wantCode: forgejoprov.ExitUsage},
		{name: "extra", args: fileArgs(true, "--repo", testRepo, "stray"), wantCode: forgejoprov.ExitUsage},
		{name: "badrepo", args: fileArgs(true, "--repo", "app/service"), wantCode: forgejoprov.ExitUsage},
		{name: "town", wantCode: forgejoprov.ExitUsage, setup: func(t *testing.T, f *forgejotest.Fake) (env, []string) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "mayor"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "mayor", "town.json"), []byte(`{"type":`), 0o600); err != nil {
				t.Fatal(err)
			}
			return fileTokenEnv(f), fileArgs(true, "--repo", testRepo, "--town-root", root)
		}},
		{name: "notoken", args: fileArgs(false, "--repo", testRepo), wantCode: forgejoprov.ExitUsage},
		{name: "tokenfile", wantCode: forgejoprov.ExitFailure, setup: func(_ *testing.T, f *forgejotest.Fake) (env, []string) {
			e := fileTokenEnv(f)
			e.ReadFile = func(string) ([]byte, error) { return nil, fs.ErrPermission }
			return e, fileArgs(false, "--repo", testRepo, "--admin-token-file", "/etc/gt/unreadable.env")
		}},
		{name: "broker", wantCode: forgejoprov.ExitOK, wantOut: "RESULT: stored REGISTRY_TOKEN on " + owner + "/app\n", wantCalls: true, wantStored: true, setup: func(_ *testing.T, f *forgejotest.Fake) (env, []string) {
			e := fileTokenEnv(f)
			broker := map[string]string{forgejoprov.BrokerTokenEnv: forgejotest.AdminToken}
			e.Getenv = func(key string) string { return broker[key] }
			return e, fileArgs(false, "--repo", testRepo)
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(owner)
			f.SecretRefusal = row.refuse
			e, args := fileTokenEnv(f), row.args
			if row.setup != nil {
				e, args = row.setup(t, f)
			}
			code, stdout, stderr := runIn(e, args)
			if code != row.wantCode {
				t.Fatalf("exit %d, want %d; stderr: %s", code, row.wantCode, stderr)
			}
			if !strings.Contains(stdout, row.wantOut) {
				t.Fatalf("stdout lacks %q:\n%s", row.wantOut, stdout)
			}
			if strings.Contains(stdout+stderr, leakyValue) {
				t.Fatal("the output carries the token value")
			}
			stored, ok := f.Secret(owner+"/"+testRepo, secretName)
			if ok != row.wantStored || (ok && stored != leakyValue) {
				t.Fatalf("secret stored %t, want %t", ok, row.wantStored)
			}
			if row.wantStored {
				if scopes, live := f.TokenScopes(registryAccount, testName); !live || !slices.Equal(scopes, []string{"write:package"}) {
					t.Fatalf("the minted token is live %t with scopes %v, want live with write:package", live, scopes)
				}
			}
			if sent := len(f.CallLog()) > 0; sent != row.wantCalls {
				t.Fatalf("the run sent requests %t, want %t", sent, row.wantCalls)
			}
		})
	}
}

// TestRegistrySecretStoresOnTheTownsOwner: with --town-root, the secret lands on the
// town's forge.owner, not the setting's default.
func TestRegistrySecretStoresOnTheTownsOwner(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	town := `{"type":"town","version":2,"name":"t","created_at":"2026-01-01T00:00:00Z","forge":{"owner":"gastown"}}`
	if err := os.WriteFile(filepath.Join(root, "mayor", "town.json"), []byte(town), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFake("gastown")
	code, stdout, stderr := runIn(fileTokenEnv(f), fileArgs(true, "--repo", testRepo, "--town-root", root))
	if code != forgejoprov.ExitOK || !strings.Contains(stdout, "RESULT: stored REGISTRY_TOKEN on gastown/app\n") {
		t.Fatalf("exit %d, want %d; stdout %q stderr %q", code, forgejoprov.ExitOK, stdout, stderr)
	}
	if _, ok := f.Secret("gastown/app", secretName); !ok {
		t.Fatal("the fake holds no REGISTRY_TOKEN on the town's owner")
	}
}
