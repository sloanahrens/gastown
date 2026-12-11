package daemon

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

// TestLibrarySeedPublished pins the registry read: the listing of a claim's
// modules keyed by VersionsKey, and no listing with a named module and proxy
// host from the empty module list or the first module the proxy fails to list.
func TestLibrarySeedPublished(t *testing.T) {
	t.Parallel()
	libs := &agentconfig.SandboxCacheLibraries{Proxy: "https://proxy.example", Modules: []string{"gt.local/a", "gt.local/b"}}

	t.Run("lists and keys the listing", func(t *testing.T) {
		t.Parallel()
		d := &Daemon{diskMaint: diskMaintSeams{libraryVersions: func(_ context.Context, proxy, module string) ([]string, error) {
			if proxy != libs.Proxy {
				t.Fatalf("libraryVersions got proxy %q, want %q", proxy, libs.Proxy)
			}
			return []string{module + "-v1"}, nil
		}}}
		got, key, err := d.librarySeedPublished(t.Context(), libs)
		want := map[string][]string{"gt.local/a": {"gt.local/a-v1"}, "gt.local/b": {"gt.local/b-v1"}}
		equal := func(a, b []string) bool { return slices.Equal(a, b) }
		if err != nil || key != cachevol.VersionsKey(want) || !maps.EqualFunc(got, want, equal) {
			t.Fatalf("librarySeedPublished = (%v, %q, %v), want %v keyed by VersionsKey", got, key, err, want)
		}
	})

	t.Run("lists against the list address and names its host on failure", func(t *testing.T) {
		t.Parallel()
		listLibs := &agentconfig.SandboxCacheLibraries{Proxy: "http://in-cluster.invalid/go", ListProxy: "http://reachable.example/go", Modules: []string{"gt.local/a"}}
		d := &Daemon{diskMaint: diskMaintSeams{libraryVersions: func(_ context.Context, proxy, _ string) ([]string, error) {
			if proxy != listLibs.ListingProxy() {
				t.Fatalf("libraryVersions got proxy %q, want the list address %q", proxy, listLibs.ListingProxy())
			}
			return nil, errors.New("no such host")
		}}}
		got, key, err := d.librarySeedPublished(t.Context(), listLibs)
		if err == nil || got != nil || key != "" || !strings.Contains(err.Error(), "reachable.example") || strings.Contains(err.Error(), "in-cluster.invalid") {
			t.Fatalf("librarySeedPublished = (%v, %q, %v), want no listing and an error naming reachable.example alone", got, key, err)
		}
	})

	t.Run("first failure names module and proxy host", func(t *testing.T) {
		t.Parallel()
		d := &Daemon{diskMaint: diskMaintSeams{libraryVersions: func(_ context.Context, _, module string) ([]string, error) {
			if module == libs.Modules[1] {
				return nil, errors.New("proxy failed")
			}
			return []string{"v1.0.0"}, nil
		}}}
		got, key, err := d.librarySeedPublished(t.Context(), libs)
		if err == nil || got != nil || key != "" ||
			!strings.Contains(err.Error(), libs.Modules[1]) || !strings.Contains(err.Error(), "proxy.example") {
			t.Fatalf("librarySeedPublished = (%v, %q, %v), want no listing and an error naming %s on proxy.example", got, key, err, libs.Modules[1])
		}
	})

	t.Run("no module is refused", func(t *testing.T) {
		t.Parallel()
		d := &Daemon{diskMaint: diskMaintSeams{libraryVersions: func(context.Context, string, string) ([]string, error) {
			t.Fatal("libraryVersions called for a claim that names no module")
			return nil, nil
		}}}
		got, key, err := d.librarySeedPublished(t.Context(), &agentconfig.SandboxCacheLibraries{Proxy: "https://proxy.example"})
		if err == nil || got != nil || key != "" {
			t.Fatalf("librarySeedPublished = (%v, %q, %v), want no listing and an error", got, key, err)
		}
	})
}
