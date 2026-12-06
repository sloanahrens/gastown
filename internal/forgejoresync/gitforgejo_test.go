package forgejoresync

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/forgejoprov"
	"github.com/steveyegge/gastown/internal/forgejotest"
)

func TestForgejoGitCommandRefuses(t *testing.T) {
	t.Parallel()
	const remote = "http://forgejo:3000/acme/gastown.git"
	const withUserInfo = "http://gt:hunter2@forgejo:3000/acme/gastown.git"
	token, err := forgejoprov.ResolveAdminToken(
		func(string) string { return forgejotest.AdminToken },
		func(string) ([]byte, error) { return nil, fs.ErrNotExist },
		"")
	if err != nil {
		t.Fatalf("resolve admin token: %v", err)
	}
	parent := []string{"PATH=/usr/bin"}
	tests := []struct {
		name, remote string
		token        forgejoprov.Secret
	}{
		{"empty token", remote, forgejoprov.Secret{}},
		{"url with user info", withUserInfo, token},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, want := forgejoprov.GitExtraHeaderEnv(parent, tc.remote, tc.token)
			if want == nil {
				t.Fatal("GitExtraHeaderEnv accepted the row; the row does not exercise a refusal")
			}
			cmd, err := forgejoGitCommand(context.Background(), parent, tc.remote, tc.token, "git", "ls-remote", tc.remote)
			if cmd != nil {
				t.Error("forgejoGitCommand returned a command on refusal, want nil")
			}
			if err == nil {
				t.Fatal("forgejoGitCommand returned no error, want GitExtraHeaderEnv's refusal")
			}
			if err.Error() != want.Error() {
				t.Errorf("forgejoGitCommand error = %q, want GitExtraHeaderEnv's %q", err, want)
			}
			for _, secret := range []string{forgejotest.AdminToken, "hunter2"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("forgejoGitCommand error holds a secret (%d bytes of it), want none", len(secret))
				}
			}
		})
	}
}

// TestForgejoGitCommandCarriesTheTokenOnlyAsTheHeader: on success the token is one
// header triple in the environment and in no other entry; the token names are
// dropped, HOME, PATH and GIT_TERMINAL_PROMPT=0 are kept, and Args are the name and
// args given. Mutation: lay no header, or keep a token name, and it goes red. The
// messages name a key or a count, never the token value.
func TestForgejoGitCommandCarriesTheTokenOnlyAsTheHeader(t *testing.T) {
	t.Parallel()
	const remote = "https://forgejo:3000/acme/gastown.git"
	token, err := forgejoprov.ResolveAdminToken(
		func(string) string { return forgejotest.AdminToken },
		func(string) ([]byte, error) { return nil, fs.ErrNotExist },
		"")
	if err != nil {
		t.Fatalf("resolve admin token: %v", err)
	}
	environ := []string{
		forgejoprov.BrokerTokenEnv + "=" + forgejotest.AdminToken,
		"FORGEJO_ADMIN_TOKEN=" + forgejotest.AdminToken,
		"GITHUB_TOKEN=" + forgejotest.AdminToken,
		"HOME=/home/test",
		"PATH=/usr/bin",
	}
	cmd, err := forgejoGitCommand(context.Background(), environ, remote, token, "git", "ls-remote", remote)
	if err != nil {
		t.Fatalf("forgejoGitCommand refused a valid remote and token: %v", err)
	}
	wants := []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http." + remote + ".extraheader",
		"GIT_CONFIG_VALUE_0=Authorization: token " + token.Reveal(),
		"HOME=/home/test",
		"PATH=/usr/bin",
		"GIT_TERMINAL_PROMPT=0",
	}
	for _, want := range wants {
		if !slices.Contains(cmd.Env, want) {
			key, _, _ := strings.Cut(want, "=")
			t.Errorf("the command's environment lacks the %s entry", key)
		}
	}
	for _, name := range []string{forgejoprov.BrokerTokenEnv, "FORGEJO_ADMIN_TOKEN", "GITHUB_TOKEN"} {
		if slices.ContainsFunc(cmd.Env, func(kv string) bool { return strings.HasPrefix(kv, name+"=") }) {
			t.Errorf("the command's environment still holds %s", name)
		}
	}
	holding := 0
	for _, kv := range cmd.Env {
		if strings.Contains(kv, token.Reveal()) {
			holding++
		}
	}
	if holding != 1 {
		t.Errorf("the token is in %d environment entries, want exactly 1", holding)
	}
	if want := []string{"git", "ls-remote", remote}; !slices.Equal(cmd.Args, want) {
		t.Errorf("the command's Args = %q, want %q", cmd.Args, want)
	}
}
