package templates_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/templates"
)

// The pins are distinct 64-hex sha256 values: two tools sharing a value is the
// swap that the first real image build found (gt-qmd68). The values themselves
// are checked against the publishers' files by hand, because no unit test
// downloads.
func TestDaemonClientToolPinsAreDistinctAndWellFormed(t *testing.T) {
	t.Parallel()
	hex64 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	seen := map[string]string{}
	for _, p := range templates.DaemonClientTools {
		if !hex64.MatchString(p.SHA256) {
			t.Errorf("%s pin %q is not 64 lower-case hex digits", p.Name, p.SHA256)
		}
		if other, dup := seen[p.SHA256]; dup {
			t.Errorf("%s and %s share the pin %s", p.Name, other, p.SHA256)
		}
		seen[p.SHA256] = p.Name
	}
	if len(seen) != 3 {
		t.Errorf("%d distinct pins, want 3 (openshell, docker, kubectl)", len(seen))
	}
}

// Distinctness cannot see a swap: the table before gt-qmd68 was distinct too,
// with docker and kubectl exchanged. Each named pin is therefore checked
// against the digest its tool was verified with. A tool missing from the table
// reads as "" and fails here.
func TestDaemonClientToolPinsMatchTheirTool(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"docker":  "76a624e4a8e5da654d1150e808175125efb5a6f1b6aa1cbd9caee18f51047a50",
		"kubectl": "922df28df248cc00a9e025f947704f1d1482de64ece54cfe57e61f19eaf1eef3",
	}
	got := map[string]string{}
	for _, p := range templates.DaemonClientTools {
		got[p.Name] = p.SHA256
	}
	for name, sha := range want {
		if got[name] != sha {
			t.Errorf("%s pin = %q, want %q", name, got[name], sha)
		}
	}
}

// Each pin downloads from the town's Forgejo copy, not its publisher (gt-s5xi2s).
func TestDaemonClientToolURLsAreTownCopies(t *testing.T) {
	t.Parallel()
	want := []struct{ name, url string }{
		{"openshell", "http://forgejo:3000/api/packages/bot-registry/generic/openshell/v0.1.12/openshell-aarch64-unknown-linux-musl.tar.gz"},
		{"docker", "http://forgejo:3000/api/packages/bot-registry/generic/docker/29.8.2/docker-29.8.2.tgz"},
		{"kubectl", "http://forgejo:3000/api/packages/bot-registry/generic/kubectl/v1.37.0/kubectl"},
		{"claude", "http://forgejo:3000/api/packages/bot-registry/generic/claude-cli/%s/claude"},
	}
	got := map[string]string{}
	for _, p := range templates.DaemonClientTools {
		got[p.Name] = p.URL
	}
	// The claude CLI is not a client tool, so its URL is read from the format
	// the build fills in with the pinned version.
	got["claude"] = templates.ClaudeCLIURLFormat
	for _, tc := range want {
		name, wantURL := tc.name, tc.url
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got[name] != wantURL {
				t.Errorf("%s URL = %q, want the town copy %q", name, got[name], wantURL)
			}
		})
	}
}

// Every client tool pin's UpstreamURL is an https publisher URL naming no
// forgejo host, and so is ClaudeCLIUpstreamURLFormat.
func TestDaemonClientToolUpstreamURLsArePublishers(t *testing.T) {
	t.Parallel()
	for _, p := range append([]templates.ClientToolPin{{Name: "claude", UpstreamURL: templates.ClaudeCLIUpstreamURLFormat}}, templates.DaemonClientTools...) {
		if !strings.HasPrefix(p.UpstreamURL, "https://") || strings.Contains(p.UpstreamURL, "forgejo") {
			t.Errorf("%s UpstreamURL = %q, want an https URL naming no forgejo host", p.Name, p.UpstreamURL)
		}
	}
}
