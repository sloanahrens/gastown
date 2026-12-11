package cachevol

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"golang.org/x/mod/semver"
)

// ListVersions returns the versions the proxy publishes for module, sorted and without duplicates.
// It refuses with an error naming the module, never the reply body: a proxy that is not http or
// https or carries credentials, a module that is not a clean path under gt.local/ or holds
// whitespace or "@", a non-200 status, a transport or read failure, a bad version line, or an empty listing.
func ListVersions(ctx context.Context, client *http.Client, proxy, module string) ([]string, error) {
	u, err := url.Parse(proxy)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return nil, fmt.Errorf("the module %q: the proxy is not an http or https URL, or carries credentials", module)
	}
	if err := checkLibraryModules([]string{module}); err != nil {
		return nil, err
	}
	u.Path, u.RawPath, u.RawQuery, u.Fragment = strings.TrimSuffix(u.Path, "/")+"/"+module+"/@v/list", "", "", ""
	resp, err := client.Do((&http.Request{Method: http.MethodGet, URL: u}).WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("the module %q: the version list request failed: %w", module, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the module %q: the proxy answered status %d", module, resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("the module %q: the version list could not be read", module)
	}
	seen := make(map[string]bool)
	var versions []string
	for _, line := range strings.Split(string(body), "\n") {
		if line = strings.TrimSuffix(line, "\r"); line == "" {
			continue
		}
		if !semver.IsValid(line) {
			return nil, fmt.Errorf("the module %q: the proxy listed a line that is not a version with a leading v", module)
		}
		if !seen[line] {
			seen[line] = true
			versions = append(versions, line)
		}
	}
	if len(versions) == 0 {
		return nil, fmt.Errorf("the module %q: the proxy lists no published version", module)
	}
	sort.Strings(versions)
	return versions, nil
}

// VersionsKey returns the lowercase hex sha256 of the sorted module@version lines, so any map order shares the key.
func VersionsKey(published map[string][]string) string {
	lines := make([]string, 0, len(published))
	for module, versions := range published {
		for _, version := range versions {
			lines = append(lines, module+"@"+version)
		}
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}
