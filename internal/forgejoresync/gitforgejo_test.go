package forgejoresync

import (
	"context"
	"io/fs"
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
