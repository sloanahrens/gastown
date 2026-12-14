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
// It also requires the server Dolt layer checkServerDoltLayer accepts, so a
// Dockerfile without that layer is refused here too.
// Mutation: drop the sha256sum check, a digest ARG, or the DOLT_VERSION ARG, or
// move DOLT_VERSION off templates.DoltVersion, or drop the server Dolt layer,
// and this goes red.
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
	if err := checkServerDoltLayer(ins); err != nil {
		t.Error(err)
	}
}

// serverDoltPath is the path the town server's Dolt is installed at, off PATH.
const serverDoltPath = "/usr/local/lib/dolt-server/dolt"

// serverDoltSteps are the && parts of the server Dolt RUN, in the order the
// Dockerfile runs them, each written out whole.
var serverDoltSteps = []string{
	`ARCH=$(dpkg --print-architecture)`,
	`case "$ARCH" in arm64) SHA="$SERVER_DOLT_SHA256_ARM64" ;; amd64) SHA="$SERVER_DOLT_SHA256_AMD64" ;; *) echo "unsupported arch $ARCH" >&2; exit 1 ;; esac`,
	`curl -fsSL -o /tmp/dolt-server.tgz "https://github.com/dolthub/dolt/releases/download/v${SERVER_DOLT_VERSION}/dolt-linux-${ARCH}.tar.gz"`,
	`echo "${SHA}  /tmp/dolt-server.tgz" | sha256sum -c -`,
	`vdir=$(mktemp -d)`,
	`tar -C "$vdir" -xzf /tmp/dolt-server.tgz "dolt-linux-${ARCH}/bin/dolt"`,
	`install -d -m 0755 /usr/local/lib/dolt-server`,
	`install -m 0755 "$vdir/dolt-linux-${ARCH}/bin/dolt" /usr/local/lib/dolt-server/dolt`,
	`test "$(DOLT_ROOT_PATH="$vdir" /usr/local/lib/dolt-server/dolt version | head -n 1)" = "dolt version ${SERVER_DOLT_VERSION}"`,
	`rm -rf "$vdir" /tmp/dolt-server.tgz`,
}

// checkServerDoltLayer reports why the Dockerfile does not pin the town's server
// Dolt version or install it at /usr/local/lib/dolt-server/dolt from one RUN that
// checks the tarball first. The RUN must be exactly serverDoltSteps, so a
// non-fatal join such as `;` or `|| true` fails it.
func checkServerDoltLayer(ins []string) error {
	if !slices.Contains(ins, "ARG SERVER_DOLT_VERSION="+templates.TownDoltServerVersion) {
		return fmt.Errorf("the Dockerfile does not pin ARG SERVER_DOLT_VERSION to %s", templates.TownDoltServerVersion)
	}
	var runs []string
	for _, in := range ins {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, serverDoltPath) {
			runs = append(runs, in)
		}
	}
	if len(runs) != 1 {
		return fmt.Errorf("the Dockerfile has %d RUN instructions that name %s, want one: the digest check and the install must share a RUN", len(runs), serverDoltPath)
	}
	steps := strings.Split(strings.TrimPrefix(runs[0], "RUN "), "&&")
	for i := range steps {
		steps[i] = strings.TrimSpace(steps[i])
	}
	if !slices.Equal(steps, serverDoltSteps) {
		return fmt.Errorf("the server Dolt RUN's && steps are %q, want %q", steps, serverDoltSteps)
	}
	return nil
}

// TestPolecatImageServerDoltLayer checks each row's edit breaks one thing the server
// Dolt layer must keep, and checkServerDoltLayer must refuse it.
// An edit that matches no instruction fails its row, so a stale fragment cannot pass as a refusal.
func TestPolecatImageServerDoltLayer(t *testing.T) {
	t.Parallel()
	shipped := dockerfileInstructions(t)
	// dockerfileInstructions keeps the continuation indentation, so each
	// joiner may hold a run of spaces. Normalize the joiners once; other spaces
	// (the two in the sha256 echo string) matter and stay as shipped.
	joiners := regexp.MustCompile(`\s*&&\s*`)
	for i, in := range shipped {
		shipped[i] = joiners.ReplaceAllString(in, " && ")
	}
	type row struct {
		name    string
		edits   [][2]string
		refused bool
	}
	tests := []row{
		{"shipped file", nil, false},
		{"version ARG differs", [][2]string{{"ARG SERVER_DOLT_VERSION=" + templates.TownDoltServerVersion, "ARG SERVER_DOLT_VERSION=2.7.1"}}, true},
		{"sha256sum check removed", [][2]string{{`echo "${SHA}  /tmp/dolt-server.tgz" | sha256sum -c - && `, ""}}, true},
		{"check's && written as ;", [][2]string{{`sha256sum -c - && vdir=$(mktemp -d)`, `sha256sum -c - ; vdir=$(mktemp -d)`}}, true},
		{"check moved after the install", [][2]string{
			{`echo "${SHA}  /tmp/dolt-server.tgz" | sha256sum -c - && `, ""},
			{`&& rm -rf "$vdir" /tmp/dolt-server.tgz`, `&& echo "${SHA}  /tmp/dolt-server.tgz" | sha256sum -c - && rm -rf "$vdir" /tmp/dolt-server.tgz`},
		}, true},
		{"install onto PATH", [][2]string{{`dolt-linux-${ARCH}/bin/dolt" /usr/local/lib/dolt-server/dolt`, `dolt-linux-${ARCH}/bin/dolt" /usr/local/bin/dolt`}}, true},
		{"version test names another version", [][2]string{{`= "dolt version ${SERVER_DOLT_VERSION}"`, `= "dolt version 2.7.1"`}}, true},
		{"arm64 checked against the amd64 digest", [][2]string{{`arm64) SHA="$SERVER_DOLT_SHA256_ARM64"`, `arm64) SHA="$SERVER_DOLT_SHA256_AMD64"`}}, true},
	}
	// serverDoltSteps[3:9] are the digest check through the version test. Each one,
	// followed by `;` or by `|| true &&`, must be refused.
	for _, step := range serverDoltSteps[3:9] {
		tests = append(tests,
			row{step + " joined to the next with ;", [][2]string{{step + " && ", step + " ; "}}, true},
			row{step + " followed by || true &&", [][2]string{{step + " && ", step + " || true && "}}, true},
		)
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

// TestPolecatImageServerDoltRunOnce refuses a Dockerfile that names the server
// Dolt path in no RUN or in two, since the digest check and the install must share one RUN.
func TestPolecatImageServerDoltRunOnce(t *testing.T) {
	t.Parallel()
	shipped := dockerfileInstructions(t)
	run := slices.IndexFunc(shipped, func(in string) bool {
		return strings.HasPrefix(in, "RUN ") && strings.Contains(in, serverDoltPath)
	})
	if run < 0 {
		t.Fatalf("the Dockerfile has no RUN that names %s", serverDoltPath)
	}
	tests := []struct {
		name    string
		ins     []string
		refused bool
	}{
		{"shipped file", shipped, false},
		{"no RUN names the install path", slices.Delete(slices.Clone(shipped), run, run+1), true},
		{"a second RUN names the install path", slices.Insert(slices.Clone(shipped), run+1, shipped[run]), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := checkServerDoltLayer(tc.ins); (err != nil) != tc.refused {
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
