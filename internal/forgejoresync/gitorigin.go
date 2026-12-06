package forgejoresync

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

var (
	errRemoteNotURL       = errors.New("--forgejo-url: git remote does not parse as a URL")
	errRemoteNoHost       = errors.New("--forgejo-url: git remote names no host")
	errNoAPIOrigin        = errors.New("--forgejo-url: no allowed Forgejo API URL with a host to check the remote against")
	errRemoteNotAPIOrigin = errors.New("--forgejo-url: git remote is not the Forgejo API origin the broker token may go to")
)

// checkForgejoRemoteOrigin accepts remoteURL only on an allowed URL's exact scheme, host and port.
func checkForgejoRemoteOrigin(remoteURL string, allowed ...string) error {
	remote, err := url.Parse(remoteURL)
	if err != nil {
		return errRemoteNotURL // the parse error would echo the URL, password included
	}
	if remote.Hostname() == "" {
		return errRemoteNoHost
	}
	usable := false
	for _, a := range allowed {
		origin, err := url.Parse(a)
		if err != nil || origin.Hostname() == "" {
			continue
		}
		usable = true
		if remote.Scheme == origin.Scheme && strings.EqualFold(remote.Hostname(), origin.Hostname()) && remote.Port() == origin.Port() {
			return nil
		}
	}
	if !usable {
		return errNoAPIOrigin
	}
	return fmt.Errorf("%w (remote is %s://%s)", errRemoteNotAPIOrigin, remote.Scheme, remote.Host)
}
