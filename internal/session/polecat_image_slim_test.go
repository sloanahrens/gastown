package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// goInstallInstruction returns the Dockerfile's one RUN that unpacks Go from the
// official tarball.
func goInstallInstruction(t *testing.T) string {
	t.Helper()
	var found []string
	for _, in := range dockerfileInstructions(t) {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "https://go.dev/dl/go${GO_VERSION}.linux-${ARCH}.tar.gz") {
			found = append(found, in)
		}
	}
	if len(found) != 1 {
		t.Fatalf("deploy/polecat/Dockerfile has %d RUN instructions that unpack the Go tarball, want 1: %q", len(found), found)
	}
	return found[0]
}

// nodeInstallInstruction returns the Dockerfile's one RUN that installs Node.js
// and the Claude Code CLI.
func nodeInstallInstruction(t *testing.T) string {
	t.Helper()
	var found []string
	for _, in := range dockerfileInstructions(t) {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, `npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}"`) {
			found = append(found, in)
		}
	}
	if len(found) != 1 {
		t.Fatalf("deploy/polecat/Dockerfile has %d RUN instructions that install the Claude Code CLI, want 1: %q", len(found), found)
	}
	return found[0]
}

// lintInstallInstruction returns the Dockerfile's one RUN that installs
// golangci-lint.
func lintInstallInstruction(t *testing.T) string {
	t.Helper()
	var found []string
	for _, in := range dockerfileInstructions(t) {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "go install") && strings.Contains(in, "golangci-lint") {
			found = append(found, in)
		}
	}
	if len(found) != 1 {
		t.Fatalf("deploy/polecat/Dockerfile has %d RUN instructions that install golangci-lint, want 1: %q", len(found), found)
	}
	return found[0]
}

// TestPolecatImageSlimGoTree pins that the Go tarball RUN deletes the trees no
// build or `go vet` reads, and keeps src and pkg, which the toolchain and the
// standard library need. The deletion is in the RUN that unpacks the tarball: a
// later RUN would add a layer that still holds them (gt-grcdef).
// Mutation: drop a directory from the rm, add src or pkg, or move the rm into
// its own RUN, and this goes red.
func TestPolecatImageSlimGoTree(t *testing.T) {
	t.Parallel()
	install := goInstallInstruction(t)
	for _, dir := range []string{"test", "api", "misc", "doc"} {
		target := "/usr/local/go/" + dir
		if !recursiveRemoval(install, target) {
			t.Errorf("the Go install RUN does not remove %s, so the layer keeps it: %q", target, install)
		}
		for _, in := range dockerfileInstructions(t) {
			if in == install {
				continue
			}
			if recursiveRemoval(in, target) {
				t.Errorf("RUN %q removes %s outside the Go install RUN, which adds a layer that still holds it", in, target)
			}
		}
	}
	for _, keep := range []string{"/usr/local/go/src", "/usr/local/go/pkg"} {
		if recursiveRemoval(install, keep) {
			t.Errorf("the Go install RUN removes %s; the toolchain and the standard library need it: %q", keep, install)
		}
	}
}

// TestPolecatImageSlimNodeHeaders pins that the Node install RUN deletes the
// Node headers, which only a native addon build reads. The deletion is in the
// RUN that installs the package: a later RUN would add a layer that still holds
// them (gt-grcdef).
// Mutation: drop the rm or move it into its own RUN, and this goes red.
func TestPolecatImageSlimNodeHeaders(t *testing.T) {
	t.Parallel()
	install := nodeInstallInstruction(t)
	const headers = "/usr/include/node"
	if !recursiveRemoval(install, headers) {
		t.Errorf("the Node install RUN does not remove %s: %q", headers, install)
	}
	for _, in := range dockerfileInstructions(t) {
		if in == install {
			continue
		}
		if recursiveRemoval(in, headers) {
			t.Errorf("RUN %q removes %s outside the Node install RUN, which adds a layer that still holds it", in, headers)
		}
	}
}

// ldflagsValue returns the value of the first -ldflags= in instr with any
// surrounding shell quotes stripped.
func ldflagsValue(t *testing.T, instr string) string {
	t.Helper()
	const key = "-ldflags="
	i := strings.Index(instr, key)
	if i < 0 {
		return ""
	}
	rest := instr[i+len(key):]
	if len(rest) > 0 && (rest[0] == '\'' || rest[0] == '"') {
		end := strings.IndexByte(rest[1:], rest[0])
		if end < 0 {
			t.Fatalf("the golangci-lint install RUN has an unterminated -ldflags quote: %q", instr)
		}
		return rest[1 : 1+end]
	}
	if end := strings.IndexAny(rest, " \t"); end >= 0 {
		return rest[:end]
	}
	return rest
}

// makefileGoLintPin returns the golangci-lint version the gastown Makefile
// pins, the source the image's ARG must match.
func makefileGoLintPin(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(modroot.Root(t), "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		rest, ok := strings.CutPrefix(line, "GOLANGCI_LINT_VERSION ?= ")
		if ok {
			return strings.TrimSpace(rest)
		}
	}
	t.Fatal("the gastown Makefile assigns no GOLANGCI_LINT_VERSION")
	return ""
}

// TestPolecatImageSlimLintStrip pins that the golangci-lint install links with
// -s -w, dropping debug sections no linter run reads, and that the version pin
// the gastown Makefile depends on is unchanged (gt-grcdef). go install takes
// build flags before the package argument; a -ldflags after it is parsed as
// another package and the build RUN fails.
// Mutation: drop -s or -w from -ldflags, move -ldflags after the package
// argument, or change GOLANGCI_LINT_VERSION, and this goes red.
func TestPolecatImageSlimLintStrip(t *testing.T) {
	t.Parallel()
	install := lintInstallInstruction(t)
	value := ldflagsValue(t, install)
	if value == "" {
		t.Fatalf("the golangci-lint install RUN carries no -ldflags, so the binary keeps its debug sections: %q", install)
	}
	have := map[string]bool{}
	for _, f := range strings.Fields(value) {
		have[f] = true
	}
	for _, flag := range []string{"-s", "-w"} {
		if !have[flag] {
			t.Errorf("the golangci-lint install -ldflags %q lacks %s", value, flag)
		}
	}

	const pkgRef = "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@"
	flagAt := strings.Index(install, "-ldflags=")
	pkgAt := strings.Index(install, pkgRef)
	if pkgAt < 0 {
		t.Fatalf("the golangci-lint install RUN names no package at %q: %q", pkgRef, install)
	}
	if flagAt > pkgAt {
		t.Errorf("the golangci-lint install puts -ldflags after the package argument, where go install reads it as a package: %q", install)
	}

	// The install command must take the version from the ARG, not repeat a
	// literal that can drift from the Makefile's pin.
	const ref = "@${GOLANGCI_LINT_VERSION}"
	if !strings.Contains(install, ref) {
		t.Errorf("the golangci-lint install command does not reference %s: %q", ref, install)
	}

	var pinned string
	for _, in := range dockerfileInstructions(t) {
		rest, ok := strings.CutPrefix(in, "ARG GOLANGCI_LINT_VERSION=")
		if ok {
			pinned = strings.Trim(rest, `"`)
		}
	}
	if want := makefileGoLintPin(t); pinned != want {
		t.Errorf("GOLANGCI_LINT_VERSION is %q, want the Makefile's %q: the strip left the pin alone", pinned, want)
	}
}
