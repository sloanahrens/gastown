package forgejoprov

import (
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"
)

// GitExtraHeaderEnv returns a copy of environ with git's GIT_CONFIG_COUNT,
// GIT_CONFIG_KEY_n and GIT_CONFIG_VALUE_n entries appended that set
// http.<remoteURL>.extraheader to one token's Authorization header. The input is
// never modified and no error echoes the token or any part of remoteURL.
func GitExtraHeaderEnv(environ []string, remoteURL string, token Secret) ([]string, error) {
	value := token.Reveal()
	if value == "" {
		return nil, errors.New("the git credential token is empty")
	}
	if err := refuseUnsafeToken(value); err != nil {
		return nil, errors.New("the git credential token holds whitespace, a quote or a backslash; refusing to use it")
	}
	u, err := url.Parse(remoteURL)
	if err != nil {
		return nil, errors.New("the remote URL does not parse")
	}
	for _, r := range []struct {
		bad bool
		msg string
	}{
		{u.Scheme != "http" && u.Scheme != "https", "the remote URL scheme is not http or https"},
		{u.Hostname() == "", "the remote URL has no host"},
		{u.User != nil, "the remote URL carries user info"},
		{u.RawQuery != "" || u.ForceQuery, "the remote URL carries a query"},
		{strings.Contains(remoteURL, "#"), "the remote URL carries a fragment"},
	} {
		if r.bad {
			return nil, errors.New(r.msg)
		}
	}
	count, err := gitConfigCount(environ)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(environ)+3)
	for _, kv := range environ {
		if key, _, _ := strings.Cut(kv, "="); key != "GIT_CONFIG_COUNT" {
			out = append(out, kv)
		}
	}
	return append(out,
		"GIT_CONFIG_COUNT="+strconv.Itoa(count+1),
		"GIT_CONFIG_KEY_"+strconv.Itoa(count)+"=http."+remoteURL+".extraheader",
		"GIT_CONFIG_VALUE_"+strconv.Itoa(count)+"=Authorization: token "+value,
	), nil
}

// gitConfigCount returns the last GIT_CONFIG_COUNT value in environ, 0 when it
// has none; a value that is not a non-negative decimal integer, or is too large
// to extend by one, is refused.
func gitConfigCount(environ []string) (int, error) {
	count := 0
	for _, kv := range environ {
		key, value, _ := strings.Cut(kv, "=")
		if key != "GIT_CONFIG_COUNT" {
			continue
		}
		if value == "" || strings.Trim(value, "0123456789") != "" {
			return 0, errors.New("GIT_CONFIG_COUNT is not a non-negative decimal integer")
		}
		n, err := strconv.Atoi(value)
		if err != nil || n == math.MaxInt {
			return 0, errors.New("GIT_CONFIG_COUNT is too large to extend by one")
		}
		count = n
	}
	return count, nil
}
