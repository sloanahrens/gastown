package config

import (
	"strings"
	"testing"
)

// libsProfile is a kubernetes profile naming claim with cache_libraries proxy and modules.
func libsProfile(claim, proxy string, modules ...string) SandboxProfile {
	return SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", Driver: SandboxDriverKubernetes, KubernetesCacheClaim: claim, CacheLibraries: &SandboxCacheLibraries{Proxy: proxy, Modules: modules}}
}

func listProxyProfile(list string) SandboxProfile {
	return SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", Driver: SandboxDriverKubernetes, KubernetesCacheClaim: "gt-shared-cache", CacheLibraries: &SandboxCacheLibraries{Proxy: "https://goproxy.example.com", ListProxy: list, Modules: []string{"gt.local/tools"}}}
}

// cache_libraries needs a claim, gt.local/ modules and a credential-free http or
// https proxy; a profile without it validates as before (gt-rms7ma).
func TestSandboxProfileCacheLibraries(t *testing.T) {
	t.Parallel()
	const claim, proxy, mod = "gt-shared-cache", "https://goproxy.example.com", "gt.local/tools"
	const badURL = "sandboxes.gastown.cache_libraries.proxy: want an http or https URL"
	const badCred = "sandboxes.gastown.cache_libraries.proxy: want a URL with no user or password"
	tests := []struct {
		name    string
		profile SandboxProfile
		wantErr string // a substring the error must carry; "" means valid
	}{
		{"a claim, a proxy and a gt.local module validate", libsProfile(claim, proxy, mod), ""},
		{"an http proxy with a port validates", libsProfile(claim, "http://proxy.internal:8081", mod), ""},
		{"no cache_libraries is unchanged", SandboxProfile{Image: "img", Policy: "p.yaml", Gateway: "k8s", Driver: SandboxDriverKubernetes, KubernetesCacheClaim: claim}, ""},
		{"no claim is refused", libsProfile("", proxy, mod), "sandboxes.gastown.cache_libraries: requires kubernetes_cache_claim"},
		{"an empty modules list is refused", libsProfile(claim, proxy), "sandboxes.gastown.cache_libraries.modules: required"},
		{"a module outside gt.local/ is refused", libsProfile(claim, proxy, "github.com/x/y"), `sandboxes.gastown.cache_libraries.modules[0] "github.com/x/y"`},
		{"a gt.local/ prefix with no module is refused", libsProfile(claim, proxy, "gt.local/"), `modules[0] "gt.local/"`},
		{"a bare gt.local is refused", libsProfile(claim, proxy, "gt.local"), `modules[0] "gt.local"`},
		{"a traversal out of gt.local/ is refused", libsProfile(claim, proxy, "gt.local/../x"), `modules[0] "gt.local/../x"`},
		{"a double slash is refused", libsProfile(claim, proxy, "gt.local//x"), `modules[0] "gt.local//x"`},
		{"a gt.localx prefix is refused", libsProfile(claim, proxy, "gt.localx/a"), `modules[0] "gt.localx/a"`},
		{"a trailing slash is refused", libsProfile(claim, proxy, "gt.local/a/"), `modules[0] "gt.local/a/"`},
		{"a dot segment is refused", libsProfile(claim, proxy, "gt.local/./a"), `modules[0] "gt.local/./a"`},
		{"a leading slash is refused", libsProfile(claim, proxy, "/gt.local/a"), `modules[0] "/gt.local/a"`},
		{"a module with whitespace is refused", libsProfile(claim, proxy, "gt.local/a b"), `modules[0] "gt.local/a b"`},
		{"a module with an @ is refused", libsProfile(claim, proxy, "gt.local/a@v1"), `modules[0] "gt.local/a@v1"`},
		{"an empty proxy is refused", libsProfile(claim, "", mod), badURL},
		{"a proxy with no scheme is refused", libsProfile(claim, "goproxy.example.com", mod), badURL},
		{"a proxy with an ftp scheme is refused", libsProfile(claim, "ftp://goproxy.example.com", mod), badURL},
		{"a proxy with no host is refused", libsProfile(claim, "https://", mod), badURL},
		{"a proxy that does not parse is refused", libsProfile(claim, "https://[::1", mod), badURL},
		{"a proxy with a user is refused", libsProfile(claim, "https://ci@goproxy.example.com", mod), badCred},
		{"a proxy with a user and password is refused", libsProfile(claim, "https://ci:pw-fixture@goproxy.example.com", mod), badCred},
		{"an empty list_proxy is accepted", listProxyProfile(""), ""},
		{"an https list_proxy with a host is accepted", listProxyProfile("https://forgejo.example.com"), ""},
		{"a list_proxy with no scheme is refused", listProxyProfile("forgejo.example.com"), "sandboxes.gastown.cache_libraries.list_proxy: want an http or https URL"},
		{"a list_proxy with a user and password is refused", listProxyProfile("https://ci:pw-fixture@forgejo.example.com"), "sandboxes.gastown.cache_libraries.list_proxy: want a URL with no user or password"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.profile.Validate("gastown")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate = %v, want an error naming %q", err, tc.wantErr)
			}
		})
	}
}

// A refused proxy must not echo its password into the error (gt-rms7ma).
func TestSandboxProfileCacheLibrariesProxyErrorOmitsPassword(t *testing.T) {
	t.Parallel()
	err := libsProfile("gt-shared-cache", "https://ci:pw-fixture@goproxy.example.com", "gt.local/tools").Validate("gastown")
	if err == nil || strings.Contains(err.Error(), "pw-fixture") {
		t.Fatal("Validate accepted the proxy or echoed its password")
	}
}

// ListingProxy is the list_proxy when set, else the proxy (gt-c5qgr6).
func TestSandboxCacheLibrariesListingProxy(t *testing.T) {
	t.Parallel()
	libs := SandboxCacheLibraries{Proxy: "https://goproxy.example.com"}
	if got := libs.ListingProxy(); got != libs.Proxy {
		t.Fatalf("ListingProxy = %q with no list_proxy, want the proxy", got)
	}
	libs.ListProxy = "https://forgejo.example.com"
	if got := libs.ListingProxy(); got != libs.ListProxy {
		t.Fatalf("ListingProxy = %q, want the list_proxy", got)
	}
}
