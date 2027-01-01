//go:build !integration

package makegate

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/templates"
)

// dockerInstruction is one instruction of a Dockerfile: its keyword in upper
// case, its argument text with continuation lines joined, and the line it
// starts on.
type dockerInstruction struct {
	line    int
	keyword string
	args    string
}

// parseDockerfile splits a Dockerfile into its instructions the way the builder
// reads them: comment and blank lines are dropped, even inside a continued
// instruction, and a trailing backslash joins the next line.
func parseDockerfile(text string) []dockerInstruction {
	var out []dockerInstruction
	var joined strings.Builder
	start := 0
	for i, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if joined.Len() == 0 {
			start = i + 1
		}
		if rest, ok := strings.CutSuffix(line, "\\"); ok {
			joined.WriteString(strings.TrimSpace(rest) + " ")
			continue
		}
		joined.WriteString(line)
		keyword, args, _ := strings.Cut(strings.TrimSpace(joined.String()), " ")
		out = append(out, dockerInstruction{line: start, keyword: strings.ToUpper(keyword), args: strings.TrimSpace(args)})
		joined.Reset()
	}
	return out
}

// checkCIBaseUsers reports why a ci-base Dockerfile does not default BASE_USER
// to ci, run every install step into /usr/local/bin as root, and end as the
// BASE_USER argument. It returns nil when all three hold.
func checkCIBaseUsers(text string) error {
	ins := parseDockerfile(text)
	if !hasDockerInstruction(ins, "ARG", "BASE_USER=ci") {
		return errors.New("no ARG BASE_USER=ci: the base user must default to ci")
	}
	user := ""
	installs := 0
	for _, in := range ins {
		switch in.keyword {
		case "USER":
			user = in.args
		case "RUN":
			if !strings.Contains(in.args, "/usr/local/bin") {
				continue
			}
			installs++
			if user != "root" {
				return fmt.Errorf("the install step at line %d has USER %q before it, want USER root", in.line, user)
			}
		}
	}
	if installs == 0 {
		return errors.New("no RUN installs into /usr/local/bin, so the root check has no install step to guard")
	}
	final := ""
	for _, in := range ins {
		if in.keyword == "USER" {
			final = in.args
		}
	}
	if final != "${BASE_USER}" {
		return fmt.Errorf("the last USER is %q, want ${BASE_USER} to restore the base user", final)
	}
	return nil
}

func hasDockerInstruction(ins []dockerInstruction, keyword, args string) bool {
	for _, in := range ins {
		if in.keyword == keyword && in.args == args {
			return true
		}
	}
	return false
}

// shippedJQSHA256 is the digest JQ_SHA256 pins in the shipped Dockerfile. The
// mutations below edit it, and the synthetic Dockerfiles reuse it.
const shippedJQSHA256 = "4dd2d8a0661df0b22f1bb9a1f9830f06b6f3b8f7d91211a1ef5d7c4f06a8b4a5"

// dockerArgDefault returns the default of the first ARG name=value instruction,
// or "" when there is none.
func dockerArgDefault(ins []dockerInstruction, name string) string {
	for _, in := range ins {
		if in.keyword != "ARG" {
			continue
		}
		if value, ok := strings.CutPrefix(in.args, name+"="); ok {
			return value
		}
	}
	return ""
}

// The four steps of the jq layer, each one `&&` segment of its RUN as the
// shipped Dockerfile writes it.
const (
	jqDownloadStep = `curl -fsSL -o /usr/local/bin/jq "https://github.com/jqlang/jq/releases/download/jq-${JQ_VERSION}/jq-linux-arm64"`
	jqDigestStep   = `echo "${JQ_SHA256}  /usr/local/bin/jq" | sha256sum -c -`
	jqChmodStep    = `chmod 0755 /usr/local/bin/jq`
	jqVersionStep  = `test "$(jq --version)" = "jq-${JQ_VERSION}"`
)

// checkCIBaseJQ reports why the jq layer of a ci-base Dockerfile does not keep
// its integrity control. The layer is the one RUN that writes
// /usr/local/bin/jq: it downloads jq, runs sha256sum -c against JQ_SHA256,
// chmods the binary 0755 and runs the version test, in that order. The RUN must
// be exactly those four `&&` segments, each the line the Dockerfile ships, so
// an extra segment or a `|| true` fallback anywhere in the layer fails the
// match. It returns nil when all of that holds and JQ_SHA256 is a 64-character
// hex digest.
func checkCIBaseJQ(text string) error {
	ins := parseDockerfile(text)
	digest := dockerArgDefault(ins, "JQ_SHA256")
	if len(digest) != 64 {
		return fmt.Errorf("ARG JQ_SHA256 must be a 64-character sha256, has %d characters", len(digest))
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return errors.New("ARG JQ_SHA256 is not hex")
	}
	var layer string
	writers := 0
	for _, in := range ins {
		if in.keyword == "RUN" && strings.Contains(in.args, "/usr/local/bin/jq") {
			layer = in.args
			writers++
		}
	}
	if writers != 1 {
		return fmt.Errorf("%d RUN steps write /usr/local/bin/jq, want exactly one jq layer", writers)
	}
	steps := strings.Split(layer, "&&")
	want := []struct{ name, line string }{
		{"download", jqDownloadStep},
		{"sha256sum check", jqDigestStep},
		{"chmod", jqChmodStep},
		{"version test", jqVersionStep},
	}
	if len(steps) != len(want) {
		return fmt.Errorf("the jq layer has %d && steps, want the %d it ships: download, sha256sum check, chmod, version test; an extra step or a || fallback is refused", len(steps), len(want))
	}
	for i, w := range want {
		if got := strings.TrimSpace(steps[i]); got != w.line {
			return fmt.Errorf("the jq layer step %d is %q, want the %s step %q; a || fallback or a reordered step is refused", i+1, got, w.name, w.line)
		}
	}
	return nil
}

// golangciLintModule marks the RUN that installs golangci-lint, and goCacheClean
// names the segment of that RUN that empties the Go caches the install wrote.
const (
	golangciLintModule = "cmd/golangci-lint@"
	goCacheClean       = "go clean -cache -modcache"
)

// isGoCacheClean reports whether one && segment of a RUN is a go clean of both
// the build cache and the module cache. The two flags may come in either order
// and with any spacing. Any other word refuses it, so a dry run (-n) or a
// fallback (|| true) is not a clean.
func isGoCacheClean(step string) bool {
	fields := strings.Fields(step)
	if len(fields) < 2 || fields[0] != "go" || fields[1] != "clean" {
		return false
	}
	cache, modcache := false, false
	for _, word := range fields[2:] {
		switch word {
		case "-cache":
			cache = true
		case "-modcache":
			modcache = true
		default:
			return false
		}
	}
	return cache && modcache
}

// checkCIBaseGoCaches reports why the golangci-lint layer of a ci-base
// Dockerfile leaves the Go module and build caches in the image. The layer is
// the one RUN that installs golangci-lint. Its && steps must include a go clean
// of both caches (goCacheClean, in any flag order) after the install step, so
// the caches the install writes under GOPATH and GOCACHE are removed in the
// same layer, before it closes. It returns nil when that holds.
func checkCIBaseGoCaches(text string) error {
	ins := parseDockerfile(text)
	var layer string
	installers := 0
	for _, in := range ins {
		if in.keyword == "RUN" && strings.Contains(in.args, golangciLintModule) {
			layer = in.args
			installers++
		}
	}
	if installers != 1 {
		return fmt.Errorf("%d RUN steps install golangci-lint, want exactly one lint layer", installers)
	}
	install, clean := -1, -1
	for i, step := range strings.Split(layer, "&&") {
		step = strings.TrimSpace(step)
		if strings.Contains(step, golangciLintModule) {
			install = i
		}
		if isGoCacheClean(step) {
			clean = i
		}
	}
	if clean < 0 {
		return fmt.Errorf("the lint layer has no %q step, so the Go module and build caches the install wrote stay in the image", goCacheClean)
	}
	if clean < install {
		return fmt.Errorf("the lint layer runs %q before the install, so the install writes its caches after the clean; the clean must come after it", goCacheClean)
	}
	return nil
}

// readCIBaseDockerfile reads deploy/ci-base/Dockerfile from the checkout. This
// package sits two directories below the repo root.
func readCIBaseDockerfile(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "deploy", "ci-base", "Dockerfile"))
	if err != nil {
		t.Fatalf("read the ci-base Dockerfile: %v", err)
	}
	return string(b)
}

// mutate replaces old with new in text, and fails the test unless old occurs
// exactly once, so a mutation that matches nothing cannot pass for a check.
func mutate(t *testing.T, text, old, new string) string {
	t.Helper()
	if n := strings.Count(text, old); n != 1 {
		t.Fatalf("%q occurs %d times in the shipped file, want once", old, n)
	}
	return strings.Replace(text, old, new, 1)
}

// TestCIBaseDockerfileUsers checks the user steps the image build depends on:
// every install step runs as root, and the image ends as BASE_USER, which
// defaults to ci. Each mutation removes or breaks one of them, and the check
// must refuse it. Mutation: drop the USER root line and the installs run as ci,
// the permission-denied failure the image build hit; put a USER back before the
// second install and only that one runs unprivileged; drop the restoring line
// and the image ends as root.
func TestCIBaseDockerfileUsers(t *testing.T) {
	t.Parallel()
	shipped := readCIBaseDockerfile(t)
	tests := []struct {
		name     string
		old, new string // a line of the shipped file to replace; empty keeps the file
		text     string // a whole Dockerfile to check instead
		wantErr  bool
	}{
		{name: "shipped file"},
		{name: "USER root line removed", old: "USER root\n", wantErr: true},
		{name: "second install runs as another user", old: "ARG JQ_VERSION=1.7.1\n", new: "ARG JQ_VERSION=1.7.1\nUSER ${BASE_USER}\n", wantErr: true},
		{name: "second install as another user", text: "FROM base\nARG BASE_USER=ci\nUSER root\nRUN install -o /usr/local/bin/a\nUSER ci\nRUN install -o /usr/local/bin/b\nUSER ${BASE_USER}\n", wantErr: true},
		{name: "restoring USER line removed", old: "USER ${BASE_USER}\n", wantErr: true},
		{name: "restore names ci, not the argument", old: "USER ${BASE_USER}\n", new: "USER ci\n", wantErr: true},
		{name: "BASE_USER argument removed", old: "ARG BASE_USER=ci\n", wantErr: true},
		{name: "no install step", text: "FROM base\nARG BASE_USER=ci\nUSER root\nUSER ${BASE_USER}\n", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			text := tc.text
			switch {
			case tc.old != "":
				text = mutate(t, shipped, tc.old, tc.new)
			case tc.text == "":
				text = shipped
			}
			err := checkCIBaseUsers(text)
			if tc.wantErr && err == nil {
				t.Fatalf("checkCIBaseUsers accepted the Dockerfile, want a refusal")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("checkCIBaseUsers refused the Dockerfile: %v", err)
			}
		})
	}
}

// TestParseDockerfileJoinsContinuations pins how a continued instruction is
// joined, since the jq layer is matched one `&&` segment at a time on that join.
func TestParseDockerfileJoinsContinuations(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, text, wantArgs string
	}{
		{name: "space before the backslash joins to one space", text: "RUN a \\\n  && b\n", wantArgs: "a && b"},
		{name: "comment line inside a continuation is dropped", text: "RUN a \\\n# note\n  && b\n", wantArgs: "a && b"},
		{name: "blank line inside a continuation is dropped", text: "RUN a \\\n\n  && b\n", wantArgs: "a && b"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ins := parseDockerfile(tc.text)
			if len(ins) != 1 {
				t.Fatalf("parseDockerfile found %d instructions, want 1", len(ins))
			}
			if ins[0].args != tc.wantArgs {
				t.Fatalf("parseDockerfile args = %q, want %q", ins[0].args, tc.wantArgs)
			}
		})
	}
}

// jqLayerDockerfile wraps one RUN of the jq layer in the ARGs the layer reads,
// so a row can reorder or drop its steps.
func jqLayerDockerfile(run string) string {
	return "FROM base\nARG JQ_VERSION=1.7.1\nARG JQ_SHA256=" + shippedJQSHA256 + "\nRUN " + run + "\n"
}

// TestCIBaseDockerfileJQDigest checks the jq layer, which installs the binary
// every landing gate runs. Its sha256 check is the only integrity control on
// that binary, so each mutation drops or weakens the download, the check, the
// chmod, the version test or the pinned digest, and the check must refuse it.
func TestCIBaseDockerfileJQDigest(t *testing.T) {
	t.Parallel()
	shipped := readCIBaseDockerfile(t)
	tests := []struct {
		name     string
		old, new string // a line of the shipped file to replace; empty keeps the file
		text     string // a whole Dockerfile to check instead
		wantErr  bool
	}{
		{name: "shipped file"},
		{name: "sha256sum line removed", old: " && echo \"${JQ_SHA256}  /usr/local/bin/jq\" | sha256sum -c - \\\n", wantErr: true},
		{name: "sha256sum line ends in || true", old: "\"${JQ_SHA256}  /usr/local/bin/jq\" | sha256sum -c - \\\n", new: "\"${JQ_SHA256}  /usr/local/bin/jq\" | sha256sum -c - || true \\\n", wantErr: true},
		{name: "sha256sum checks JQ_VERSION, not JQ_SHA256", old: "\"${JQ_SHA256}  /usr/local/bin/jq\"", new: "\"${JQ_VERSION}  /usr/local/bin/jq\"", wantErr: true},
		{name: "sha256sum checks a literal digest", old: "\"${JQ_SHA256}  /usr/local/bin/jq\"", new: "\"" + strings.Repeat("0", 64) + "  /usr/local/bin/jq\"", wantErr: true},
		{name: "chmod removed", old: " && chmod 0755 /usr/local/bin/jq \\\n", wantErr: true},
		{name: "chmod leaves jq non-executable", old: "chmod 0755 /usr/local/bin/jq", new: "chmod 0644 /usr/local/bin/jq", wantErr: true},
		{name: "version test removed", old: " \\\n && test \"$(jq --version)\" = \"jq-${JQ_VERSION}\"", wantErr: true},
		{name: "download dropped", text: jqLayerDockerfile(jqDigestStep + " && " + jqChmodStep + " && " + jqVersionStep), wantErr: true},
		{name: "chmod runs before the digest check", text: jqLayerDockerfile(jqDownloadStep + " && " + jqChmodStep + " && " + jqDigestStep + " && " + jqVersionStep), wantErr: true},
		{name: "extra || true segment between sha256sum and chmod", text: jqLayerDockerfile(jqDownloadStep + " && " + jqDigestStep + " && true || true && " + jqChmodStep + " && " + jqVersionStep), wantErr: true},
		{name: "extra segment between download and sha256sum", text: jqLayerDockerfile(jqDownloadStep + " && true && " + jqDigestStep + " && " + jqChmodStep + " && " + jqVersionStep), wantErr: true},
		{name: "extra segment after the version test", text: jqLayerDockerfile(jqDownloadStep + " && " + jqDigestStep + " && " + jqChmodStep + " && " + jqVersionStep + " && true"), wantErr: true},
		{name: "four steps in order, no extra segment", text: jqLayerDockerfile(jqDownloadStep + " && " + jqDigestStep + " && " + jqChmodStep + " && " + jqVersionStep)},
		{name: "no jq layer", text: "FROM base\nARG JQ_SHA256=" + shippedJQSHA256 + "\nRUN true\n", wantErr: true},
		{name: "unchecked RUN writes jq before the layer", old: "ARG JQ_VERSION=1.7.1\n", new: "ARG JQ_VERSION=1.7.1\nRUN curl -fsSL -o /usr/local/bin/jq https://example.com/jq\n", wantErr: true},
		{name: "JQ_SHA256 ARG removed", old: "ARG JQ_SHA256=" + shippedJQSHA256 + "\n", wantErr: true},
		{name: "JQ_SHA256 has 62 hex digits", old: "JQ_SHA256=" + shippedJQSHA256, new: "JQ_SHA256=" + shippedJQSHA256[:62], wantErr: true},
		{name: "JQ_SHA256 has a non-hex character", old: "JQ_SHA256=" + shippedJQSHA256, new: "JQ_SHA256=" + shippedJQSHA256[:63] + "z", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			text := tc.text
			switch {
			case tc.old != "":
				text = mutate(t, shipped, tc.old, tc.new)
			case tc.text == "":
				text = shipped
			}
			err := checkCIBaseJQ(text)
			if tc.wantErr && err == nil {
				t.Fatalf("checkCIBaseJQ accepted the Dockerfile, want a refusal")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("checkCIBaseJQ refused the Dockerfile: %v", err)
			}
		})
	}
}

// uvLayerSteps are the && steps of the uv layer, as the shipped Dockerfile writes them.
var uvLayerSteps = []string{
	`curl -fsSL -o /tmp/uv.tar.gz "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-aarch64-unknown-linux-gnu.tar.gz"`,
	`echo "${UV_SHA256}  /tmp/uv.tar.gz" | sha256sum -c -`,
	`uvdir=$(mktemp -d)`,
	`tar -xzf /tmp/uv.tar.gz -C "$uvdir" --strip-components=1`,
	`install -m 0755 "$uvdir/uv" /usr/local/bin/uv`,
	`install -m 0755 "$uvdir/uvx" /usr/local/bin/uvx`,
	`rm -rf "$uvdir" /tmp/uv.tar.gz`,
	`test "$(uv --version | cut -d' ' -f2)" = "${UV_VERSION}"`,
}

// checkCIBaseUV reports why the uv layer of a ci-base Dockerfile does not keep
// its integrity control: UV_SHA256 must be 64 lower-case hex characters, exactly
// one RUN may write /usr/local/bin/uv, and that RUN's && steps must be
// uvLayerSteps in order, so a dropped check, a || fallback or a second layer is refused.
func checkCIBaseUV(text string) error {
	ins := parseDockerfile(text)
	digest := dockerArgDefault(ins, "UV_SHA256")
	if _, err := hex.DecodeString(digest); err != nil || len(digest) != 64 || digest != strings.ToLower(digest) {
		return fmt.Errorf("ARG UV_SHA256 must be 64 lower-case hex characters (the value has %d)", len(digest))
	}
	var layers []string
	for _, in := range ins {
		if in.keyword == "RUN" && strings.Contains(in.args, "/usr/local/bin/uv") {
			layers = append(layers, in.args)
		}
	}
	if len(layers) != 1 {
		return fmt.Errorf("%d RUN steps write /usr/local/bin/uv, want exactly one uv layer", len(layers))
	}
	got := strings.Split(layers[0], "&&")
	for i, want := range uvLayerSteps {
		if i >= len(got) || strings.TrimSpace(got[i]) != want {
			return fmt.Errorf("the uv layer has no step %q at position %d; a dropped, reordered or || step is refused", want, i+1)
		}
	}
	if len(got) != len(uvLayerSteps) {
		return fmt.Errorf("the uv layer has %d && steps, want the %d it ships; an extra step is refused", len(got), len(uvLayerSteps))
	}
	return nil
}

// TestCIBaseDockerfileUV checks the uv layer, which puts the uv and uvx the
// openexec gate runs into the image. Each row mutates one part of it, or adds a
// second uv RUN, and the check must refuse it naming the cause.
func TestCIBaseDockerfileUV(t *testing.T) {
	t.Parallel()
	shipped := readCIBaseDockerfile(t)
	tests := []struct {
		name, old, new, text, wantErr string
	}{
		{name: "shipped file", text: shipped},
		{name: "digest step dropped", old: `echo "${UV_SHA256}  /tmp/uv.tar.gz" | sha256sum -c - && `, wantErr: "sha256sum -c -"},
		{name: "digest step ends in || true", old: "sha256sum -c - && uvdir", new: "sha256sum -c - || true && uvdir", wantErr: "sha256sum -c -"},
		{name: "digest has 61 characters", old: "7a88fef\n", new: "7a88\n", wantErr: "64 lower-case hex"},
		{name: "digest is upper-case", old: "UV_SHA256=8c02faed", new: "UV_SHA256=8C02FAED", wantErr: "64 lower-case hex"},
		{name: "version test dropped", old: " \\\n && test \"$(uv --version | cut -d' ' -f2)\" = \"${UV_VERSION}\"", wantErr: "uv --version"},
		{name: "second RUN writes uv", text: shipped + "RUN install -m 0755 /dev/null /usr/local/bin/uv\n", wantErr: "2 RUN steps write"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text := tc.text
			if tc.old != "" {
				text = mutate(t, shipped, tc.old, tc.new)
			}
			err := checkCIBaseUV(text)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("checkCIBaseUV refused the Dockerfile: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("checkCIBaseUV: got %v, want a refusal naming %q", err, tc.wantErr)
			}
		})
	}
}

// lintInstallStep is the install segment of the lint RUN as the shipped
// Dockerfile writes it, so the synthetic rows match the real step.
const lintInstallStep = `GOBIN=/usr/local/bin GOFLAGS= go install "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${GOLANGCI_LINT_VERSION}"`

// TestCIBaseDockerfileCleansGoCaches checks that the golangci-lint install
// leaves no Go module or build cache in the image. The install writes both under
// GOPATH and GOCACHE, which the base sets to /home/ci, so a cleanup of /root
// removes nothing. The clean must be a step of the same RUN, after the install.
func TestCIBaseDockerfileCleansGoCaches(t *testing.T) {
	t.Parallel()
	shipped := readCIBaseDockerfile(t)
	tests := []struct {
		name     string
		old, new string // a fragment of the shipped file to replace; empty keeps the file
		text     string // a whole Dockerfile to check instead
		wantErr  bool
	}{
		{name: "shipped file"},
		{name: "clean removed from the lint layer", old: " && " + goCacheClean, wantErr: true},
		{name: "build cache only, module cache kept", old: goCacheClean, new: "go clean -cache", wantErr: true},
		{name: "module cache only, build cache kept", old: goCacheClean, new: "go clean -modcache", wantErr: true},
		{name: "not a go clean", old: goCacheClean, new: "rm -rf /home/ci/go -cache -modcache", wantErr: true},
		{name: "clean may fail silently", old: goCacheClean, new: goCacheClean + " || true", wantErr: true},
		{name: "clean with the flags in the other order", old: goCacheClean, new: "go clean -modcache -cache"},
		{name: "clean with extra spacing between words", old: goCacheClean, new: "go  clean\t-cache   -modcache"},
		{name: "clean is a dry run", old: goCacheClean, new: "go clean -n -cache -modcache", wantErr: true},
		{name: "clean in the install layer", text: "FROM base\nRUN " + lintInstallStep + " && " + goCacheClean + "\n"},
		{name: "clean in a separate RUN after the layer closed", text: "FROM base\nRUN " + lintInstallStep + "\nRUN " + goCacheClean + "\n", wantErr: true},
		{name: "clean before the install", text: "FROM base\nRUN " + goCacheClean + " && " + lintInstallStep + "\n", wantErr: true},
		{name: "no lint layer", text: "FROM base\nRUN true\n", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			text := tc.text
			switch {
			case tc.old != "":
				text = mutate(t, shipped, tc.old, tc.new)
			case tc.text == "":
				text = shipped
			}
			err := checkCIBaseGoCaches(text)
			if tc.wantErr && err == nil {
				t.Fatalf("checkCIBaseGoCaches accepted the Dockerfile, want a refusal")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("checkCIBaseGoCaches refused the Dockerfile: %v", err)
			}
		})
	}
}

// cacheProgramDir is the program's store: a named volume first mounted at a
// path the image lacks is created root-owned. cacheImageCompile
// stages the binary for the runner's Linux arm64 host, and cacheImageRemove
// takes it out after the image build, keeping the build's exit status.
const (
	cacheProgramPath   = "/usr/local/bin/gt-gocacheprog"
	cacheProgramDir    = "/home/ci/.cache/gt-gocacheprog"
	cacheProgramStaged = "bin/gt-gocacheprog"
	cacheImageCompile  = `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o "$(CI_BASE_CONTEXT)/bin/gt-gocacheprog" ./cmd/gt-gocacheprog || { rm -rf "$(CI_BASE_CONTEXT)/bin"; exit 1; }`
	cacheImageRemove   = `rc=$$?; rm -rf "$(CI_BASE_CONTEXT)/bin"; exit $$rc`
)

// checkCIBaseCacheProgram reports why the ci-base build does not carry the Go
// cache program: the Dockerfile copies and checks the binary and
// creates its store for BASE_USER; the recipe refuses an empty CI_BASE_IMAGE
// first, then compiles, builds and removes; .gitignore names the staging dir.
func checkCIBaseCacheProgram(dockerfile, recipe, gitignore string) error {
	layer, copied, runs := "", false, 0
	for _, in := range parseDockerfile(dockerfile) {
		if in.keyword == "COPY" && in.args == cacheProgramStaged+" "+cacheProgramPath {
			copied = true
		}
		if (in.keyword == "ENV" || in.keyword == "ARG") && strings.Contains(in.args, "GOCACHEPROG") {
			return errors.New("an ENV or ARG sets GOCACHEPROG")
		}
		if in.keyword == "RUN" && strings.Contains(in.args, cacheProgramPath) {
			layer, runs = strings.Join(strings.Fields(in.args), " "), runs+1
		}
	}
	for _, want := range []string{"chmod 0755 " + cacheProgramPath, "test -x " + cacheProgramPath, `install -d -o "${BASE_USER}" ` + cacheProgramDir} {
		if !copied || runs != 1 || !strings.Contains(layer, want) {
			return fmt.Errorf("the Dockerfile does not hold one COPY and one RUN with %q", want)
		}
	}
	flat := strings.Join(strings.Fields(recipe), " ")
	if !strings.HasPrefix(flat, `test -n "$(CI_BASE_IMAGE)"`) || !strings.Contains(strings.Split(recipe, "\n")[0], "exit 2") {
		return errors.New("the recipe does not refuse an empty CI_BASE_IMAGE first")
	}
	compile, image := strings.Index(flat, cacheImageCompile), strings.Index(flat, "docker build")
	switch {
	case compile < 0:
		return errors.New("the recipe does not run the cache program compile")
	case image < 0 || image < compile:
		return errors.New("the image build is missing or runs before the compile")
	case !strings.Contains(flat[image:], "; "+cacheImageRemove):
		return errors.New("the staged binary is not removed on every path out")
	case !strings.Contains(gitignore, "/deploy/ci-base/bin/"):
		return errors.New("the .gitignore does not name /deploy/ci-base/bin/")
	}
	return nil
}

// TestCIBaseImageCarriesTheCacheProgram checks the program's image layer and
// the recipe that stages it. Each row breaks one requirement, and
// the check must refuse it.
func TestCIBaseImageCarriesTheCacheProgram(t *testing.T) {
	t.Parallel()
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return string(b)
	}
	dockerfile, gitignore := read("deploy/ci-base/Dockerfile"), read(".gitignore")
	recipe := strings.Join(strings.Fields(strings.Join(recipeLines(read("Makefile"), "ci-base-image"), "\n")), " ")
	if err := checkCIBaseCacheProgram(dockerfile, recipe, gitignore); err != nil {
		t.Fatalf("the shipped files do not carry the cache program: %v", err)
	}
	rows := []struct {
		file     int // 0 Dockerfile, 1 recipe, 2 .gitignore
		old, new string
	}{
		{0, "COPY " + cacheProgramStaged + " " + cacheProgramPath + "\n", ""},
		{0, "chmod 0755 " + cacheProgramPath, ""},
		{0, "test -x " + cacheProgramPath, ""},
		{0, `install -d -o "${BASE_USER}" ` + cacheProgramDir, ""},
		{0, "ARG BASE_USER=ci\n", "ARG BASE_USER=ci\nENV GOCACHEPROG=" + cacheProgramPath + "\n"},
		{1, `test -n "$(CI_BASE_IMAGE)"`, "true"},
		{1, "exit 2", "exit 0"},
		{1, "./cmd/gt-gocacheprog", "./cmd/gt"},
		{1, "GOARCH=arm64", "GOARCH=amd64"},
		{1, `mkdir -p "$(CI_BASE_CONTEXT)/bin";`, `docker build; mkdir -p "$(CI_BASE_CONTEXT)/bin";`},
		{1, "; " + cacheImageRemove, " && " + cacheImageRemove},
		{2, "/deploy/ci-base/bin/\n", ""},
	}
	for _, r := range rows {
		texts := []string{dockerfile, recipe, gitignore}
		texts[r.file] = mutate(t, texts[r.file], r.old, r.new)
		if err := checkCIBaseCacheProgram(texts[0], texts[1], texts[2]); err == nil {
			t.Errorf("the check accepted the mutation %q in %s", r.old, []string{"Dockerfile", "recipe", ".gitignore"}[r.file])
		}
	}
}

const bdRun = `test -x /usr/local/bin/bd && commit=$(bd version --json | jq -r '.commit // .data.commit') && test -n "$commit" && test "$commit" = "$(cat /tmp/bd.commit)" && rm -f /tmp/bd.commit`
const bdStage = `go run ./internal/polecat/imagectx/cmd/build -bd-only -out "$(abspath $(CI_BASE_CONTEXT))"`
const bdGuard = `|| { rm -rf "$(CI_BASE_CONTEXT)/bin"; exit 1; }`
const bdTrap = `trap 'rm -f "$(CI_BASE_CONTEXT)/bd.commit"' EXIT`

// checkCIBaseBD checks the pinned bd layer, recipe staging and .gitignore entry.
func checkCIBaseBD(dockerfile, recipe, gitignore string) error {
	run := ""
	for _, in := range parseDockerfile(dockerfile) {
		if in.keyword == "RUN" && strings.Contains(in.args, "bd version --json") {
			run = strings.Join(strings.Fields(in.args), " ")
		}
	}
	if !hasDockerInstruction(parseDockerfile(dockerfile), "COPY", "--chmod=0755 bin/bd /usr/local/bin/bd") ||
		!hasDockerInstruction(parseDockerfile(dockerfile), "COPY", "bd.commit /tmp/bd.commit") || run != bdRun {
		return errors.New("the Dockerfile does not copy bin/bd (mode 0755), copy bd.commit, or run the exact bd.commit check")
	}
	stage, build := strings.Index(recipe, bdStage), strings.Index(recipe, "docker build")
	if stage < 0 || build < stage || !strings.Contains(recipe[stage:build], bdGuard) ||
		!strings.Contains(recipe[:stage], bdTrap) || !strings.Contains(recipe[build:], "; "+cacheImageRemove) ||
		!strings.Contains(gitignore, "/deploy/ci-base/bd.commit") {
		return errors.New("the recipe does not stage bd with -bd-only before the image build, fail before it, or remove bin and bd.commit on every path out; .gitignore must name /deploy/ci-base/bd.commit")
	}
	return nil
}
func readRepoFile(t *testing.T, name string) string {
	b, err := os.ReadFile(filepath.Join("..", "..", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

// TestCIBaseImageCarriesBD checks the bd layer and recipe; each row breaks one requirement.
func TestCIBaseImageCarriesBD(t *testing.T) {
	t.Parallel()
	dockerfile, gitignore := readCIBaseDockerfile(t), readRepoFile(t, ".gitignore")
	recipe := strings.Join(strings.Fields(strings.Join(recipeLines(readRepoFile(t, "Makefile"), "ci-base-image"), "\n")), " ")
	if err := checkCIBaseBD(dockerfile, recipe, gitignore); err != nil {
		t.Fatalf("the shipped files do not carry bd: %v", err)
	}
	rows := []struct {
		file     int
		old, new string
	}{
		{0, "COPY --chmod=0755 bin/bd /usr/local/bin/bd\n", ""},
		{0, "COPY bd.commit /tmp/bd.commit\n", ""},
		{0, `test "$commit" = "$(cat /tmp/bd.commit)"`, ""},
		{0, `test "$commit" = "$(cat /tmp/bd.commit)"`, `test "$commit" = "$(cat /tmp/bd.commit)" || true`},
		{0, ".commit // .data.commit", ".commit"},
		{1, bdStage, "true"},
		{1, bdStage + " " + bdGuard, bdStage + " || true"},
		{1, bdTrap, ""},
		{2, "/deploy/ci-base/bd.commit\n", ""},
	}
	for _, r := range rows {
		texts := []string{dockerfile, recipe, gitignore}
		texts[r.file] = mutate(t, texts[r.file], r.old, r.new)
		if checkCIBaseBD(texts[0], texts[1], texts[2]) == nil {
			t.Errorf("the check accepted the mutation %q in %s", r.old, []string{"Dockerfile", "recipe", ".gitignore"}[r.file])
		}
	}
}

// serverDoltPath is the town server's Dolt, off PATH; serverDoltSHA256 pins it.
const (
	serverDoltPath   = "/usr/local/lib/dolt-server/dolt"
	serverDoltSHA256 = "56d1fbf89f173ba386421f13d401efce1dc1bd50f7f981ce37479b6aaa548d69"
)

// serverDoltSteps are the && steps of the server Dolt layer, as shipped.
var serverDoltSteps = []string{
	`curl -fsSL -o /tmp/dolt-server.tar.gz "https://github.com/dolthub/dolt/releases/download/v${SERVER_DOLT_VERSION}/dolt-linux-arm64.tar.gz"`,
	`echo "${SERVER_DOLT_SHA256}  /tmp/dolt-server.tar.gz" | sha256sum -c -`,
	`vdir=$(mktemp -d)`,
	`tar -xzf /tmp/dolt-server.tar.gz -C "$vdir" dolt-linux-arm64/bin/dolt`,
	`install -d -m 0755 /usr/local/lib/dolt-server`,
	`install -m 0755 "$vdir/dolt-linux-arm64/bin/dolt" /usr/local/lib/dolt-server/dolt`,
	`test "$(DOLT_ROOT_PATH="$vdir" /usr/local/lib/dolt-server/dolt version | head -n 1)" = "dolt version ${SERVER_DOLT_VERSION}"`,
	`rm -rf "$vdir" /tmp/dolt-server.tar.gz`,
}

// checkCIBaseServerDolt reports why a ci-base Dockerfile does not carry the town
// server's Dolt: it rebuilds the text the layer must have (the pinned ARGs, then
// the root RUN with its steps) and compares it with the file.
func checkCIBaseServerDolt(text string) error {
	var got strings.Builder
	user := ""
	for _, in := range parseDockerfile(text) {
		switch {
		case in.keyword == "USER":
			user = in.args
		case in.keyword == "ARG" && strings.HasPrefix(in.args, "SERVER_DOLT_"):
			got.WriteString("ARG " + in.args + "\n")
		case in.keyword == "RUN" && strings.Contains(in.args, serverDoltPath):
			got.WriteString("USER " + user + "\nRUN " + in.args + "\n")
		}
	}
	want := "ARG SERVER_DOLT_VERSION=" + templates.TownDoltServerVersion + "\nARG SERVER_DOLT_SHA256=" + serverDoltSHA256 + "\nUSER root\nRUN " + strings.Join(serverDoltSteps, " && ") + "\n"
	if got.String() != want {
		return fmt.Errorf("the server Dolt layer is not the one the Dockerfile ships\n--- got\n%s--- want\n%s", got.String(), want)
	}
	return nil
}

// TestCIBaseDockerfileServerDolt checks the town server's Dolt layer.
// Each broken row drops the sha256 check or the version test, or installs onto PATH.
func TestCIBaseDockerfileServerDolt(t *testing.T) {
	t.Parallel()
	shipped := readCIBaseDockerfile(t)
	tests := []struct {
		name     string
		old, new string // a fragment of the shipped file to replace; empty keeps the file
		wantErr  bool
	}{
		{name: "shipped file"},
		{name: "sha256sum check removed", old: `echo "${SERVER_DOLT_SHA256}  /tmp/dolt-server.tar.gz" | sha256sum -c - && `, wantErr: true},
		{name: "version test removed", old: ` && test "$(DOLT_ROOT_PATH="$vdir" /usr/local/lib/dolt-server/dolt version | head -n 1)" = "dolt version ${SERVER_DOLT_VERSION}" \` + "\n", wantErr: true},
		{name: "install onto PATH", old: `dolt-linux-arm64/bin/dolt" /usr/local/lib/dolt-server/dolt`, new: `dolt-linux-arm64/bin/dolt" /usr/local/bin/dolt`, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			text := shipped
			if tc.old != "" {
				text = mutate(t, shipped, tc.old, tc.new)
			}
			err := checkCIBaseServerDolt(text)
			if tc.wantErr && err == nil {
				t.Fatalf("checkCIBaseServerDolt accepted the Dockerfile, want a refusal")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("checkCIBaseServerDolt refused the Dockerfile: %v", err)
			}
		})
	}
}

// checkCIBaseServerDoltVersion reports why the ci-base Dockerfile's
// SERVER_DOLT_VERSION is not templates.TownDoltServerVersion.
func checkCIBaseServerDoltVersion(text string) error {
	if got := dockerArgDefault(parseDockerfile(text), "SERVER_DOLT_VERSION"); got != templates.TownDoltServerVersion {
		return fmt.Errorf("ARG SERVER_DOLT_VERSION is %q, want %q", got, templates.TownDoltServerVersion)
	}
	return nil
}

// TestCIBaseDockerfileServerDoltVersionMatchesTemplates pins the Dockerfile's version to templates.TownDoltServerVersion.
func TestCIBaseDockerfileServerDoltVersionMatchesTemplates(t *testing.T) {
	t.Parallel()
	shipped := readCIBaseDockerfile(t)
	other := mutate(t, shipped, "ARG SERVER_DOLT_VERSION="+templates.TownDoltServerVersion+"\n",
		"ARG SERVER_DOLT_VERSION="+templates.TownDoltServerVersion+"-other\n")
	if err := checkCIBaseServerDoltVersion(shipped); err != nil {
		t.Fatalf("the shipped Dockerfile does not name templates.TownDoltServerVersion: %v", err)
	}
	if err := checkCIBaseServerDoltVersion(other); err == nil {
		t.Fatalf("checkCIBaseServerDoltVersion accepted a Dockerfile naming another version, want a refusal")
	}
}

// postgresSteps are the && steps of the PostgreSQL layer, as the shipped
// Dockerfile writes them.
var postgresSteps = []string{
	`pgdir=$(mktemp -d)`,
	`curl -fsSL -o "$pgdir/pgdg.asc" https://www.postgresql.org/media/keys/ACCC4CF8.asc`,
	`echo "${PGDG_KEY_SHA256}  $pgdir/pgdg.asc" | sha256sum -c -`,
	`install -D -m 0644 "$pgdir/pgdg.asc" /etc/apt/keyrings/pgdg.asc`,
	`echo "deb [signed-by=/etc/apt/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt bookworm-pgdg main" > /etc/apt/sources.list.d/pgdg.list`,
	`apt-get update`,
	`apt-get install -y --no-install-recommends postgresql-common`,
	`sed -ri 's/^#?create_main_cluster.*/create_main_cluster = false/' /etc/postgresql-common/createcluster.conf`,
	`grep -qx 'create_main_cluster = false' /etc/postgresql-common/createcluster.conf`,
	`apt-get install -y --no-install-recommends postgresql-16`,
	`rm -rf "$pgdir" /etc/apt/keyrings/pgdg.asc /etc/apt/sources.list.d/pgdg.list`,
	`rm -rf /var/lib/apt/lists/*`,
	`test "$(/usr/lib/postgresql/16/bin/initdb --version | cut -d' ' -f3 | cut -d. -f1)" = 16`,
}

// checkCIBasePostgres reports why a ci-base Dockerfile does not carry the
// PostgreSQL 16 server layer: PGDG_KEY_SHA256 must be 64 lower-case hex
// characters, one RUN containing postgresql-16 must run as root, and its &&
// steps must be postgresSteps in order, so a dropped digest check, a ||
// fallback, a default cluster, a missing cleanup or a missing version test is
// refused.
func checkCIBasePostgres(text string) error {
	ins := parseDockerfile(text)
	digest := dockerArgDefault(ins, "PGDG_KEY_SHA256")
	if _, err := hex.DecodeString(digest); err != nil || len(digest) != 64 || digest != strings.ToLower(digest) {
		return fmt.Errorf("ARG PGDG_KEY_SHA256 must be 64 lower-case hex characters (the value has %d)", len(digest))
	}
	var layers []string
	user := ""
	for _, in := range ins {
		switch in.keyword {
		case "USER":
			user = in.args
		case "RUN":
			if strings.Contains(in.args, "postgresql-16") {
				if user != "root" {
					return fmt.Errorf("the PostgreSQL layer at line %d has USER %q before it, want USER root", in.line, user)
				}
				layers = append(layers, in.args)
			}
		}
	}
	if len(layers) != 1 {
		return fmt.Errorf("%d RUN steps install postgresql-16, want exactly one PostgreSQL layer", len(layers))
	}
	got := strings.Split(layers[0], "&&")
	for i, want := range postgresSteps {
		if i >= len(got) || strings.TrimSpace(got[i]) != want {
			return fmt.Errorf("the PostgreSQL layer has no step %q at position %d; a dropped, reordered or || step is refused", want, i+1)
		}
	}
	if len(got) != len(postgresSteps) {
		return fmt.Errorf("the PostgreSQL layer has %d && steps, want the %d it ships; an extra step is refused", len(got), len(postgresSteps))
	}
	return nil
}

// TestCIBaseDockerfilePostgres checks the PostgreSQL 16 server layer the mango
// integration test starts a throwaway cluster from. Each row mutates the shipped
// file to drop or weaken one control, and the check must refuse it naming the
// cause.
func TestCIBaseDockerfilePostgres(t *testing.T) {
	t.Parallel()
	shipped := readCIBaseDockerfile(t)
	tests := []struct {
		name, old, new, wantErr string
	}{
		{name: "shipped file"},
		{name: "digest check dropped", old: " && echo \"${PGDG_KEY_SHA256}  $pgdir/pgdg.asc\" | sha256sum -c - \\\n", wantErr: "sha256sum -c -"},
		{name: "digest check ends in || true", old: "$pgdir/pgdg.asc\" | sha256sum -c - \\\n", new: "$pgdir/pgdg.asc\" | sha256sum -c - || true \\\n", wantErr: "sha256sum -c -"},
		{name: "createcluster line dropped", old: " && sed -ri 's/^#?create_main_cluster.*/create_main_cluster = false/' /etc/postgresql-common/createcluster.conf \\\n", wantErr: "create_main_cluster = false"},
		{name: "grep step dropped", old: " && grep -qx 'create_main_cluster = false' /etc/postgresql-common/createcluster.conf \\\n", wantErr: "grep -qx"},
		{name: "grep step ends in || true", old: "grep -qx 'create_main_cluster = false' /etc/postgresql-common/createcluster.conf \\\n", new: "grep -qx 'create_main_cluster = false' /etc/postgresql-common/createcluster.conf || true \\\n", wantErr: "grep -qx"},
		{name: "version test dropped", old: " \\\n && test \"$(/usr/lib/postgresql/16/bin/initdb --version | cut -d' ' -f3 | cut -d. -f1)\" = 16", wantErr: "initdb --version"},
		{name: "extra step after the version test", old: "test \"$(/usr/lib/postgresql/16/bin/initdb --version | cut -d' ' -f3 | cut -d. -f1)\" = 16", new: "test \"$(/usr/lib/postgresql/16/bin/initdb --version | cut -d' ' -f3 | cut -d. -f1)\" = 16 && true", wantErr: "extra step"},
		{name: "temp key directory not removed", old: "rm -rf \"$pgdir\" /etc/apt/keyrings/pgdg.asc", new: "rm -rf /etc/apt/keyrings/pgdg.asc", wantErr: "$pgdir"},
		{name: "pgdg source not removed", old: "/etc/apt/keyrings/pgdg.asc /etc/apt/sources.list.d/pgdg.list \\\n", new: "/etc/apt/keyrings/pgdg.asc \\\n", wantErr: "pgdg.list"},
		{name: "apt lists not removed", old: " && rm -rf /var/lib/apt/lists/* \\\n", wantErr: "var/lib/apt/lists"},
		{name: "layer not as root", old: "USER root\n", wantErr: "want USER root"},
		{name: "no PostgreSQL layer", old: "apt-get install -y --no-install-recommends postgresql-16", new: "apt-get install -y --no-install-recommends postgresql-15", wantErr: "want exactly one PostgreSQL layer"},
		{name: "PGDG_KEY_SHA256 removed", old: "ARG PGDG_KEY_SHA256=0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76\n", wantErr: "64 lower-case hex"},
		{name: "PGDG_KEY_SHA256 has a non-hex character", old: "PGDG_KEY_SHA256=0144068502a1eddd", new: "PGDG_KEY_SHA256=0144068502a1ezdd", wantErr: "64 lower-case hex"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text := shipped
			if tc.old != "" {
				text = mutate(t, shipped, tc.old, tc.new)
			}
			err := checkCIBasePostgres(text)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("checkCIBasePostgres refused the Dockerfile: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("checkCIBasePostgres: got %v, want a refusal naming %q", err, tc.wantErr)
			}
		})
	}
}

const ciBaseCredentialSection = "## Checking the job image before a push"

var credentialARGName = regexp.MustCompile(`(?i)token|secret|password|key`)

// checkCIBaseCredentialArgs reports why the runner guide's check section does
// not name every ARG in the ci-base Dockerfile whose name holds token, secret,
// password or key. An unreadable guide or a missing section is an error.
func checkCIBaseCredentialArgs(dockerfile, guidePath string) error {
	guide, err := os.ReadFile(guidePath)
	if err != nil {
		return fmt.Errorf("read the runner guide: %w", err)
	}
	_, section, ok := strings.Cut("\n"+string(guide), "\n"+ciBaseCredentialSection+"\n")
	if !ok {
		return fmt.Errorf("the runner guide has no %q section", ciBaseCredentialSection)
	}
	if i := strings.Index(section, "\n## "); i >= 0 {
		section = section[:i]
	}
	for _, in := range parseDockerfile(dockerfile) {
		if in.keyword != "ARG" {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimSpace(in.args), "=")
		if name == "" {
			return fmt.Errorf("ARG at line %d has no name", in.line)
		}
		if !credentialARGName.MatchString(name) {
			continue
		}
		ref := regexp.MustCompile(`(^|[^A-Za-z0-9_])` + regexp.QuoteMeta(name) + `([^A-Za-z0-9_]|$)`)
		if !ref.MatchString(section) {
			return fmt.Errorf("ARG %s holds a credential word and %q does not name it", name, ciBaseCredentialSection)
		}
	}
	return nil
}

// TestCIBaseCredentialArgsDocumented checks the runner guide's job-image check
// names every credential-word ARG of the ci-base Dockerfile, and that an
// unreadable guide or a document without the section fails.
func TestCIBaseCredentialArgsDocumented(t *testing.T) {
	t.Parallel()
	const guidePath = "../../docs/guides/forgejo-runners.md"
	dockerfile := readCIBaseDockerfile(t)
	guide := readRepoFile(t, "docs/guides/forgejo-runners.md")
	noSection := filepath.Join(t.TempDir(), "forgejo-runners.md")
	if err := os.WriteFile(noSection, []byte(strings.Replace(guide, ciBaseCredentialSection, "## Something else", 1)), 0o600); err != nil {
		t.Fatalf("write the guide without the section: %v", err)
	}
	tests := []struct {
		name, dockerfile, guidePath, wantErr string
	}{
		{name: "shipped pair", dockerfile: dockerfile, guidePath: guidePath},
		{name: "added ARG FOO_TOKEN not in the section", dockerfile: mutate(t, dockerfile, "ARG PGDG_KEY_SHA256=", "ARG FOO_TOKEN=1\nARG PGDG_KEY_SHA256="), guidePath: guidePath, wantErr: "FOO_TOKEN"},
		{name: "added lower-case credential ARG", dockerfile: mutate(t, dockerfile, "ARG PGDG_KEY_SHA256=", "ARG foo_password=1\nARG PGDG_KEY_SHA256="), guidePath: guidePath, wantErr: "foo_password"},
		{name: "document without the section", dockerfile: dockerfile, guidePath: noSection, wantErr: ciBaseCredentialSection},
		{name: "unreadable guide", dockerfile: dockerfile, guidePath: filepath.Join(t.TempDir(), "absent"), wantErr: "read the runner guide"},
		{name: "ARG without a name", dockerfile: dockerfile + "ARG\n", guidePath: guidePath, wantErr: "ARG at line"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkCIBaseCredentialArgs(tc.dockerfile, tc.guidePath)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("checkCIBaseCredentialArgs refused the shipped pair: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("checkCIBaseCredentialArgs: got %v, want a refusal naming %q", err, tc.wantErr)
			}
		})
	}
}
