package forgejoprov

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestGitExtraHeaderEnvAddsTheHeader(t *testing.T) {
	t.Parallel()
	const remote, token = "https://forgejo.example/town/repo.git", "gt-forgejo-header-token"
	header := func(n int) []string {
		return []string{"GIT_CONFIG_COUNT=" + strconv.Itoa(n+1), "GIT_CONFIG_KEY_" + strconv.Itoa(n) + "=http." + remote + ".extraheader", "GIT_CONFIG_VALUE_" + strconv.Itoa(n) + "=Authorization: token " + token}
	}
	pairs := []string{"GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=gt git-credential-forgejo", "GIT_CONFIG_KEY_1=core.sshCommand", "GIT_CONFIG_VALUE_1=ssh -F none"}
	for _, tc := range []struct{ in, want []string }{
		{[]string{"PATH=/bin", "HOME=/home/gt"}, append([]string{"PATH=/bin", "HOME=/home/gt"}, header(0)...)},
		{append([]string{"PATH=/bin", "GIT_CONFIG_COUNT=2"}, pairs...), append(append([]string{"PATH=/bin"}, pairs...), header(2)...)},
	} {
		before := append([]string(nil), tc.in...)
		got, err := GitExtraHeaderEnv(tc.in, remote, newSecret(token))
		if err != nil {
			t.Fatalf("GitExtraHeaderEnv() error = %v", err)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("GitExtraHeaderEnv() = %q, want %q", got, tc.want)
		}
		if !slices.Equal(tc.in, before) {
			t.Error("GitExtraHeaderEnv modified its input")
		}
	}
}

func TestGitExtraHeaderEnvRefuses(t *testing.T) {
	t.Parallel()
	const remote = "http://forgejo.example/town/repo.git"
	token := newSecret("gt-forgejo-header-token")
	for _, tc := range []struct {
		name, url, want string
		environ         []string
		token           Secret
	}{
		{"empty token", remote, "token is empty", nil, Secret{}},
		{"unsafe token", remote, "git credential token holds whitespace", nil, newSecret("bad token")},
		{"unparseable URL", "http://exa mple.com/repo", "does not parse", nil, token},
		{"scheme", "ssh://forgejo.example/town/repo.git", "scheme is not http or https", nil, token},
		{"empty host", "http:///town/repo.git", "no host", nil, token},
		{"user info", "https://user:pw@forgejo.example/town/repo.git", "user info", nil, token},
		{"query", remote + "?x=1", "query", nil, token},
		{"fragment", remote + "#main", "fragment", nil, token},
		{"count with no value", remote, "not a non-negative decimal integer", []string{"GIT_CONFIG_COUNT"}, token},
		{"count not a number", remote, "not a non-negative decimal integer", []string{"GIT_CONFIG_COUNT=two"}, token},
		{"negative count", remote, "not a non-negative decimal integer", []string{"GIT_CONFIG_COUNT=-1"}, token},
		{"count overflows", remote, "too large", []string{"GIT_CONFIG_COUNT=999999999999999999999999999999"}, token},
		{"count too large", remote, "too large", []string{"GIT_CONFIG_COUNT=" + strconv.Itoa(math.MaxInt)}, token},
	} {
		out, err := GitExtraHeaderEnv(tc.environ, tc.url, tc.token)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want one naming %q", tc.name, err, tc.want)
		} else if out != nil {
			t.Errorf("%s: got %d entries on a refusal", tc.name, len(out))
		}
	}
}

func TestGitExtraHeaderEnvNeverLeaksTheToken(t *testing.T) {
	t.Parallel()
	const token, password = "gt-forgejo-header-token", "url-password-7f3a"
	secret := newSecret(token)
	for _, r := range []struct {
		name, url string
		token     Secret
	}{
		{"unsafe token", "http://forgejo.example/repo.git", newSecret(token + " bad")},
		{"user info", "https://user:" + password + "@forgejo.example/repo.git", secret},
		{"query", "http://forgejo.example/repo.git?" + password + "=1", secret},
	} {
		_, err := GitExtraHeaderEnv(nil, r.url, r.token)
		if err == nil {
			t.Fatalf("%s: got no error", r.name)
		}
		for _, leak := range []string{token, password} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("%s: the refusal error contains a secret", r.name)
			}
		}
	}
	out, err := GitExtraHeaderEnv(nil, "http://forgejo.example/repo.git", secret)
	if err != nil {
		t.Fatalf("GitExtraHeaderEnv() error = %v", err)
	}
	found := 0
	for _, kv := range out {
		if strings.Contains(kv, token) {
			found++
		}
	}
	if found != 1 {
		t.Errorf("the token appears in %d entries, want 1", found)
	}
	if secret.String() != redacted {
		t.Errorf("printing the Secret = %q, want %q", secret.String(), redacted)
	}
}
