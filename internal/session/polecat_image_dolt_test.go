package session

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/templates"
)

// TestPolecatImageInstallsDoltPinned pins how the image installs Dolt: the
// town's version in an ARG, one digest ARG per architecture the Dockerfile
// installs for, and a download that checks the digest before the binary reaches
// /usr/local/bin. The tier-sweep runner's doltserver, deps and cmd tests start
// a server or check its version on PATH, and an unchecked download would let a
// rebuild ship a different server than the town runs (gt-q7wkn).
// Mutation: drop the sha256sum check, a digest ARG, or the DOLT_VERSION ARG, or
// move DOLT_VERSION off templates.DoltVersion, and this goes red.
func TestPolecatImageInstallsDoltPinned(t *testing.T) {
	t.Parallel()
	ins := dockerfileInstructions(t)

	version, digests := "", map[string]string{}
	for _, in := range ins {
		rest, ok := strings.CutPrefix(in, "ARG ")
		if !ok {
			continue
		}
		key, value, ok := strings.Cut(rest, "=")
		if !ok {
			continue
		}
		switch {
		case key == "DOLT_VERSION":
			version = value
		case strings.HasPrefix(key, "DOLT_SHA256_"):
			digests[strings.TrimPrefix(key, "DOLT_SHA256_")] = value
		}
	}
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(version) {
		t.Errorf("the Dockerfile's DOLT_VERSION is %q, want a pinned x.y.z version so a rebuild keeps the town's server version", version)
	}
	if version != templates.DoltVersion {
		t.Errorf("the Dockerfile's DOLT_VERSION is %q, want %q (templates.DoltVersion): the image's client and the town's server are one version", version, templates.DoltVersion)
	}
	sha := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, arch := range []string{"ARM64", "AMD64"} {
		digest, ok := digests[arch]
		if !ok {
			t.Errorf("the Dockerfile pins no DOLT_SHA256_%s, so an image for %s would install an unverified binary", arch, strings.ToLower(arch))
			continue
		}
		if !sha.MatchString(digest) {
			t.Errorf("DOLT_SHA256_%s is %q, want 64 lowercase hex digits", arch, digest)
		}
	}
	for arch := range digests {
		if arch != "ARM64" && arch != "AMD64" {
			t.Errorf("the Dockerfile pins a dolt digest for %q; the release ships arm64 and amd64 only", arch)
		}
	}

	var install string
	for _, in := range ins {
		// SERVER_DOLT_VERSION contains DOLT_VERSION, so select on the braced name.
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "${DOLT_VERSION}") {
			install = in
		}
	}
	if install == "" {
		t.Fatal("no RUN installs dolt from the version ARG")
	}
	for _, want := range []string{
		`https://github.com/dolthub/dolt/releases/download/v${DOLT_VERSION}/dolt-linux-${ARCH}.tar.gz`,
		"dpkg --print-architecture",
		"DOLT_SHA256_ARM64",
		"DOLT_SHA256_AMD64",
		"sha256sum -c -",
		"/usr/local/bin/dolt",
	} {
		if !strings.Contains(install, want) {
			t.Errorf("the dolt RUN lacks %q:\n%s", want, install)
		}
	}
	checked, placed := strings.Index(install, "sha256sum -c -"), strings.Index(install, "/usr/local/bin/dolt")
	if checked >= 0 && placed >= 0 && checked > placed {
		t.Errorf("the dolt RUN installs the binary before its digest check, so an unverified download reaches PATH:\n%s", install)
	}
	// An architecture with no digest in the case must stop the build, not fall
	// through to a download nothing verifies.
	fallback := strings.Index(install, "*)")
	if fallback < 0 || !strings.Contains(install[fallback:], "exit 1") {
		t.Errorf("the dolt RUN's architecture case has no arm that exits non-zero, so an unknown arch builds an unchecked binary:\n%s", install)
	}
}

// serverDoltSteps are the town server's Dolt steps, in the order the Dockerfile runs them.
var serverDoltSteps = []string{
	`arm64) SHA="$SERVER_DOLT_SHA256_ARM64"`,
	`amd64) SHA="$SERVER_DOLT_SHA256_AMD64"`,
	`https://github.com/dolthub/dolt/releases/download/v${SERVER_DOLT_VERSION}/dolt-linux-${ARCH}.tar.gz`,
	`echo "${SHA}  /tmp/dolt-server.tgz" | sha256sum -c -`,
	`install -m 0755 "$vdir/dolt-linux-${ARCH}/bin/dolt" /usr/local/lib/dolt-server/dolt`,
	`= "dolt version ${SERVER_DOLT_VERSION}"`,
	`rm -rf "$vdir" /tmp/dolt-server.tgz`,
}

// checkServerDoltLayer reports why the Dockerfile does not pin the town's server
// Dolt version or install it at /usr/local/lib/dolt-server/dolt after a sha256 check.
func checkServerDoltLayer(ins []string) error {
	if !slices.Contains(ins, "ARG SERVER_DOLT_VERSION="+templates.TownDoltServerVersion) {
		return fmt.Errorf("the Dockerfile does not pin ARG SERVER_DOLT_VERSION to %s", templates.TownDoltServerVersion)
	}
	text, at := strings.Join(ins, "\n"), 0
	for _, s := range serverDoltSteps {
		i := strings.Index(text[at:], s)
		if i < 0 {
			return fmt.Errorf("the Dockerfile lacks the server Dolt step %q, in order", s)
		}
		at += i + len(s)
	}
	return nil
}

// TestPolecatImageServerDoltLayer breaks one thing the server Dolt layer must keep
// per row, and the check must refuse it (gt-vlmhim). A fragment that matches no
// instruction leaves the file shipped, so that row fails too.
func TestPolecatImageServerDoltLayer(t *testing.T) {
	t.Parallel()
	shipped := dockerfileInstructions(t)
	tests := []struct{ name, old, new string }{
		{"shipped file", "", ""},
		{"version ARG differs", "ARG SERVER_DOLT_VERSION=" + templates.TownDoltServerVersion, "ARG SERVER_DOLT_VERSION=2.7.1"},
		{"sha256sum check removed", `echo "${SHA}  /tmp/dolt-server.tgz" | sha256sum -c -`, ""},
		{"install onto PATH", `dolt-linux-${ARCH}/bin/dolt" /usr/local/lib/dolt-server/dolt`, `dolt-linux-${ARCH}/bin/dolt" /usr/local/bin/dolt`},
		{"version test names another version", `= "dolt version ${SERVER_DOLT_VERSION}"`, `= "dolt version 2.7.1"`},
		{"arm64 checked against the amd64 digest", `arm64) SHA="$SERVER_DOLT_SHA256_ARM64"`, `arm64) SHA="$SERVER_DOLT_SHA256_AMD64"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ins := slices.Clone(shipped)
			for i := range ins {
				if tc.old != "" && strings.Contains(ins[i], tc.old) {
					ins[i] = strings.Replace(ins[i], tc.old, tc.new, 1)
				}
			}
			if err := checkServerDoltLayer(ins); (err != nil) != (tc.old != "") {
				t.Fatalf("checkServerDoltLayer on %s = %v, want a refusal: %t", tc.name, err, tc.old != "")
			}
		})
	}
}
