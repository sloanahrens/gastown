package session

import (
	"strings"
	"testing"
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

// TestPolecatImageSlimLintStrip pins that the golangci-lint install links with
// -s -w, dropping debug sections no linter run reads, and that the version pin
// the gastown Makefile depends on is unchanged (gt-grcdef).
// Mutation: drop -s or -w from -ldflags, or change GOLANGCI_LINT_VERSION, and
// this goes red.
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

	var pinned string
	for _, in := range dockerfileInstructions(t) {
		rest, ok := strings.CutPrefix(in, "ARG GOLANGCI_LINT_VERSION=")
		if ok {
			pinned = strings.Trim(rest, `"`)
		}
	}
	if pinned != "v2.13.2" {
		t.Errorf("GOLANGCI_LINT_VERSION is %q, want v2.13.2: the strip left the pin alone", pinned)
	}
}
