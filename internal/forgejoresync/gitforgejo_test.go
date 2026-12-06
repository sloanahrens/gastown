package forgejoresync

import (
	"context"
	"errors"
	"io/fs"
	"os/exec"
	"reflect"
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
// header triple and in no other entry; the token names are dropped, HOME, PATH and
// GIT_TERMINAL_PROMPT=0 are kept, and Args are the name and args given. Mutation: lay
// no header, or keep a token name, and it goes red. Messages name a key or count only.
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
	parent := []string{
		forgejoprov.BrokerTokenEnv + "=" + forgejotest.AdminToken,
		"FORGEJO_ADMIN_TOKEN=" + forgejotest.AdminToken,
		"GITHUB_TOKEN=" + forgejotest.AdminToken,
		"HOME=/home/test", "PATH=/usr/bin",
	}
	cmd, err := forgejoGitCommand(context.Background(), parent, remote, token, "git", "ls-remote", remote)
	if err != nil {
		t.Fatalf("forgejoGitCommand refused a valid remote and token: %v", err)
	}
	for _, want := range []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http." + remote + ".extraheader",
		"GIT_CONFIG_VALUE_0=Authorization: token " + token.Reveal(),
		"HOME=/home/test", "PATH=/usr/bin", "GIT_TERMINAL_PROMPT=0",
	} {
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
	holding := slices.DeleteFunc(slices.Clone(cmd.Env), func(kv string) bool { return !strings.Contains(kv, token.Reveal()) })
	if len(holding) != 1 {
		t.Errorf("the token is in %d environment entries, want exactly 1", len(holding))
	}
	if want := []string{"git", "ls-remote", remote}; !slices.Equal(cmd.Args, want) {
		t.Errorf("the command's Args = %q, want %q", cmd.Args, want)
	}
}

// TestForgejoGitRunnerRefusalNeverRuns: a token or url forgejoGitCommand refuses makes
// the Runner return that refusal, wrapped as "git ls-remote: ...", and never call run.
// Mutation: call run on a refusal too, and the run count goes non-zero.
func TestForgejoGitRunnerRefusalNeverRuns(t *testing.T) {
	t.Parallel()
	const remote = "http://forgejo:3000/acme/gastown.git"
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
		{"url with user info", "http://gt:hunter2@forgejo:3000/acme/gastown.git", token},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, refusal := forgejoprov.GitExtraHeaderEnv(parent, tc.remote, tc.token)
			if refusal == nil {
				t.Fatal("GitExtraHeaderEnv accepted the row; the row does not exercise a refusal")
			}
			runs := 0
			runner := forgejoGitRunnerWith(gitTimeout, func() []string { return parent }, tc.remote, tc.token,
				func(*exec.Cmd) ([]byte, error) {
					runs++
					return nil, nil
				})
			_, err := runner(context.Background(), []string{"git", "ls-remote", tc.remote})
			if runs != 0 {
				t.Errorf("run was called %d times on a refusal, want 0", runs)
			}
			if want := "git ls-remote: " + refusal.Error(); err == nil || err.Error() != want {
				t.Errorf("Runner error = %v, want %q", err, want)
			}
		})
	}
}

// TestForgejoGitRunnerRunsTheCommandWithTheHeader: on success run gets a command whose
// environment holds the header triple after environ's GIT_CONFIG_COUNT=2. Mutation: lay
// no header, or ignore environ, and it goes red.
func TestForgejoGitRunnerRunsTheCommandWithTheHeader(t *testing.T) {
	t.Parallel()
	const remote = "https://forgejo:3000/acme/gastown.git"
	token, err := forgejoprov.ResolveAdminToken(
		func(string) string { return forgejotest.AdminToken },
		func(string) ([]byte, error) { return nil, fs.ErrNotExist },
		"")
	if err != nil {
		t.Fatalf("resolve admin token: %v", err)
	}
	environ := []string{"GIT_CONFIG_COUNT=2", "HOME=/home/test", "PATH=/usr/bin"}
	var got *exec.Cmd
	runs := 0
	runner := forgejoGitRunnerWith(gitTimeout, func() []string { return environ }, remote, token,
		func(cmd *exec.Cmd) ([]byte, error) {
			runs++
			got = cmd
			return []byte("refs"), nil
		})
	out, err := runner(context.Background(), []string{"git", "ls-remote", remote})
	if err != nil {
		t.Fatalf("Runner returned an error on success: %v", err)
	}
	if runs != 1 {
		t.Fatalf("run was called %d times, want 1", runs)
	}
	if string(out) != "refs" {
		t.Errorf("Runner output = %q, want run's output %q", out, "refs")
	}
	for _, want := range []string{
		"GIT_CONFIG_COUNT=3",
		"GIT_CONFIG_KEY_2=http." + remote + ".extraheader",
		"GIT_CONFIG_VALUE_2=Authorization: token " + token.Reveal(),
		"HOME=/home/test", "PATH=/usr/bin", "GIT_TERMINAL_PROMPT=0",
	} {
		if !slices.Contains(got.Env, want) {
			key, _, _ := strings.Cut(want, "=")
			t.Errorf("the command's environment lacks the %s entry", key)
		}
	}
}

// TestNewExecGitForForgejoSetsBothRunners: the result keeps RunExec on Run, the url given
// on ForgejoURL, and a ForgejoRun; dropping either runner or the url goes red.
func TestNewExecGitForForgejoSetsBothRunners(t *testing.T) {
	t.Parallel()
	const remote = "https://forgejo:3000/acme/gastown.git"
	got := NewExecGitForForgejo(context.Background(), remote, forgejoprov.Secret{})
	if got.Run == nil {
		t.Fatal("Run is nil, want RunExec")
	}
	if reflect.ValueOf(got.Run).Pointer() != reflect.ValueOf(RunExec).Pointer() {
		t.Error("Run is not RunExec")
	}
	if got.ForgejoURL != remote {
		t.Errorf("ForgejoURL = %q, want the url given", got.ForgejoURL)
	}
	if got.ForgejoRun == nil {
		t.Error("ForgejoRun is nil, want the Forgejo runner")
	}
}

// TestNewExecGitForForgejoRefusesAnEmptyToken: a ForgejoRun call under an empty token
// returns the header builder's refusal, holds none of the url's user info, and starts
// no process: the exact refusal text is not an exec error. Mutation: start the command
// on refusal, and the error is exec's.
func TestNewExecGitForForgejoRefusesAnEmptyToken(t *testing.T) {
	t.Parallel()
	const remote = "http://gt:hunter2@forgejo:3000/acme/gastown.git"
	got := NewExecGitForForgejo(context.Background(), remote, forgejoprov.Secret{})
	_, err := got.ForgejoRun(context.Background(), []string{"no-such-git-binary", "ls-remote", remote})
	if err == nil {
		t.Fatal("ForgejoRun returned no error for an empty token")
	}
	const want = "no-such-git-binary ls-remote: the git credential token is empty"
	if err.Error() != want {
		t.Errorf("ForgejoRun error = %q, want the refusal %q", err, want)
	}
	for _, userInfo := range []string{"gt:hunter2", "hunter2"} {
		if strings.Contains(err.Error(), userInfo) {
			t.Errorf("ForgejoRun error holds the url's user info (%d bytes), want none", len(userInfo))
		}
	}
}

// TestMaskRunnerErrorsMasksTheToken: an inner error that echoes the token, and an
// Authorization line carrying it, comes back masked as [redacted] with no wrapped
// cause, since a cause would carry the token. Mutation: drop the Scrub call.
func TestMaskRunnerErrorsMasksTheToken(t *testing.T) {
	t.Parallel()
	token, err := forgejoprov.ResolveAdminToken(func(string) string { return forgejotest.AdminToken }, func(string) ([]byte, error) { return nil, fs.ErrNotExist }, "")
	if err != nil {
		t.Fatalf("resolve admin token: %v", err)
	}
	echoed := "fatal: unable to access the remote echoed " + token.Reveal() + "\nAuthorization: token " + token.Reveal() + "\n"
	const want = "fatal: unable to access the remote echoed [redacted]\nAuthorization: [redacted]\n"
	inner := func(context.Context, []string) ([]byte, error) { return nil, errors.New(echoed) }
	_, got := maskRunnerErrors(token, inner)(context.Background(), []string{"git", "ls-remote"})
	if got == nil {
		t.Fatal("maskRunnerErrors returned no error, want the masked inner error")
	}
	if got.Error() != want {
		t.Errorf("masked error = %d bytes, want the scrubbed %d-byte text", len(got.Error()), len(want))
	}
	if errors.Unwrap(got) != nil {
		t.Error("masked error wraps a cause, which holds the token; want none")
	}
}

// TestMaskRunnerErrorsKeepsACleanErrorAndASuccess: a clean inner error wraps the original,
// so errors.Is and errors.As find it; a success returns the output untouched.
// Mutation: drop the %w wrap and errors.Is goes false.
func TestMaskRunnerErrorsKeepsACleanErrorAndASuccess(t *testing.T) {
	t.Parallel()
	token, err := forgejoprov.ResolveAdminToken(func(string) string { return forgejotest.AdminToken }, func(string) ([]byte, error) { return nil, fs.ErrNotExist }, "")
	if err != nil {
		t.Fatalf("resolve admin token: %v", err)
	}
	t.Run("clean error wraps the original", func(t *testing.T) {
		t.Parallel()
		cause := &fs.PathError{Op: "exec", Path: "git", Err: fs.ErrNotExist}
		inner := func(context.Context, []string) ([]byte, error) { return nil, cause }
		_, got := maskRunnerErrors(token, inner)(context.Background(), []string{"git", "ls-remote"})
		var pathErr *fs.PathError
		if !errors.Is(got, fs.ErrNotExist) || !errors.As(got, &pathErr) {
			t.Errorf("masked error %v does not wrap the inner *fs.PathError", got)
		}
	})
	t.Run("success returns the output untouched", func(t *testing.T) {
		t.Parallel()
		inner := func(context.Context, []string) ([]byte, error) { return []byte("refs"), nil }
		out, got := maskRunnerErrors(token, inner)(context.Background(), []string{"git", "ls-remote"})
		if got != nil || string(out) != "refs" {
			t.Errorf("success = (%q, %v), want (%q, nil)", out, got, "refs")
		}
	})
}
