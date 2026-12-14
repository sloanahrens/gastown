package session

import (
	"errors"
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
// The digest check is not listed: checkServerDoltLayer reads it from its own && step.
var serverDoltSteps = []string{
	`arm64) SHA="$SERVER_DOLT_SHA256_ARM64"`,
	`amd64) SHA="$SERVER_DOLT_SHA256_AMD64"`,
	`https://github.com/dolthub/dolt/releases/download/v${SERVER_DOLT_VERSION}/dolt-linux-${ARCH}.tar.gz`,
	`install -m 0755 "$vdir/dolt-linux-${ARCH}/bin/dolt" /usr/local/lib/dolt-server/dolt`,
	`= "dolt version ${SERVER_DOLT_VERSION}"`,
	`rm -rf "$vdir" /tmp/dolt-server.tgz`,
}

// serverDoltCheck is the digest check as its own && step of the server Dolt RUN.
const serverDoltCheck = `echo "${SHA}  /tmp/dolt-server.tgz" | sha256sum -c -`

// checkServerDoltLayer reports why the Dockerfile does not pin the town's server
// Dolt version or install it at /usr/local/lib/dolt-server/dolt after a sha256 check.
func checkServerDoltLayer(ins []string) error {
	if !slices.Contains(ins, "ARG SERVER_DOLT_VERSION="+templates.TownDoltServerVersion) {
		return fmt.Errorf("the Dockerfile does not pin ARG SERVER_DOLT_VERSION to %s", templates.TownDoltServerVersion)
	}
	run := ""
	for _, in := range ins {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "/tmp/dolt-server.tgz") {
			run = in
			break
		}
	}
	if run == "" {
		return errors.New("the Dockerfile has no RUN that downloads the server Dolt to /tmp/dolt-server.tgz")
	}
	steps := strings.Split(run, "&&")
	for i := range steps {
		steps[i] = strings.TrimSpace(steps[i])
	}
	checked := slices.Index(steps, serverDoltCheck)
	if checked < 0 {
		return fmt.Errorf("the server Dolt RUN lacks %q as its own && step, so nothing checks the tarball's digest", serverDoltCheck)
	}
	placed := slices.IndexFunc(steps, func(s string) bool {
		return strings.HasPrefix(s, "install -m 0755 ") && strings.HasSuffix(s, " /usr/local/lib/dolt-server/dolt")
	})
	if placed < 0 {
		return errors.New("the server Dolt RUN never installs the binary at /usr/local/lib/dolt-server/dolt")
	}
	if checked > placed {
		return errors.New("the server Dolt RUN installs the binary before its digest check, so an unverified download reaches the install")
	}
	for _, s := range steps[checked : placed+1] {
		if strings.Contains(s, "||") || strings.Contains(s, ";") {
			return fmt.Errorf("the server Dolt RUN joins the digest check to the install with a || or ; step %q, so a failed check does not fail the build", s)
		}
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

// TestPolecatImageServerDoltLayer gives each row edits that break one thing the
// server Dolt layer must keep, and checkServerDoltLayer must refuse it (gt-vlmhim).
// An edit that matches no instruction fails its row, so a stale fragment cannot pass as a refusal.
func TestPolecatImageServerDoltLayer(t *testing.T) {
	t.Parallel()
	shipped := dockerfileInstructions(t)
	tests := []struct {
		name    string
		edits   [][2]string
		refused bool
	}{
		{"shipped file", nil, false},
		{"version ARG differs", [][2]string{{"ARG SERVER_DOLT_VERSION=" + templates.TownDoltServerVersion, "ARG SERVER_DOLT_VERSION=2.7.1"}}, true},
		{"sha256sum check removed", [][2]string{{`echo "${SHA}  /tmp/dolt-server.tgz" | sha256sum -c - && `, ""}}, true},
		{"check followed by || true", [][2]string{{`echo "${SHA}  /tmp/dolt-server.tgz" | sha256sum -c - && `, `echo "${SHA}  /tmp/dolt-server.tgz" | sha256sum -c - || true && `}}, true},
		{"check's && written as ;", [][2]string{{`sha256sum -c - && vdir=$(mktemp -d)`, `sha256sum -c - ; vdir=$(mktemp -d)`}}, true},
		{"check moved after the install", [][2]string{
			{`echo "${SHA}  /tmp/dolt-server.tgz" | sha256sum -c - && `, ""},
			{`&& rm -rf "$vdir" /tmp/dolt-server.tgz`, `&& echo "${SHA}  /tmp/dolt-server.tgz" | sha256sum -c - && rm -rf "$vdir" /tmp/dolt-server.tgz`},
		}, true},
		{"install onto PATH", [][2]string{{`dolt-linux-${ARCH}/bin/dolt" /usr/local/lib/dolt-server/dolt`, `dolt-linux-${ARCH}/bin/dolt" /usr/local/bin/dolt`}}, true},
		{"version test names another version", [][2]string{{`= "dolt version ${SERVER_DOLT_VERSION}"`, `= "dolt version 2.7.1"`}}, true},
		{"arm64 checked against the amd64 digest", [][2]string{{`arm64) SHA="$SERVER_DOLT_SHA256_ARM64"`, `arm64) SHA="$SERVER_DOLT_SHA256_AMD64"`}}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ins := applyEdits(t, shipped, tc.edits)
			if err := checkServerDoltLayer(ins); (err != nil) != tc.refused {
				t.Fatalf("checkServerDoltLayer on %s = %v, want a refusal: %t", tc.name, err, tc.refused)
			}
		})
	}
}

// applyEdits replaces each edit's old text, once, in the first instruction that holds it.
func applyEdits(t *testing.T, ins []string, edits [][2]string) []string {
	t.Helper()
	out := slices.Clone(ins)
	for _, e := range edits {
		i := slices.IndexFunc(out, func(in string) bool { return strings.Contains(in, e[0]) })
		if i < 0 {
			t.Fatalf("no instruction holds %q, so the edit changes nothing", e[0])
		}
		out[i] = strings.Replace(out[i], e[0], e[1], 1)
	}
	return out
}
