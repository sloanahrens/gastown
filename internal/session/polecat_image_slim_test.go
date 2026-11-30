package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// goInstallInstr returns the one RUN in instructions that unpacks Go from the
// official tarball.
func goInstallInstr(instructions []string) (string, bool) {
	var found []string
	for _, in := range instructions {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "https://go.dev/dl/go${GO_VERSION}.linux-${ARCH}.tar.gz") {
			found = append(found, in)
		}
	}
	if len(found) != 1 {
		return "", false
	}
	return found[0], true
}

// nodeInstallInstr returns the one RUN in instructions that installs Node.js
// and the Claude Code CLI.
func nodeInstallInstr(instructions []string) (string, bool) {
	var found []string
	for _, in := range instructions {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, `npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}"`) {
			found = append(found, in)
		}
	}
	if len(found) != 1 {
		return "", false
	}
	return found[0], true
}

// lintInstallInstr returns the one RUN in instructions that installs
// golangci-lint.
func lintInstallInstr(instructions []string) (string, bool) {
	var found []string
	for _, in := range instructions {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "go install") && strings.Contains(in, "golangci-lint") {
			found = append(found, in)
		}
	}
	if len(found) != 1 {
		return "", false
	}
	return found[0], true
}

// goSlimProblems returns one message for each way instructions depart from the
// Go tree removal in gt-grcdef: a tree test, api, misc or doc is not removed,
// a tree is removed outside the unpack RUN (that RUN's layer keeps it), src or
// pkg is removed, or no single RUN unpacks the tarball.
func goSlimProblems(instructions []string) []string {
	install, ok := goInstallInstr(instructions)
	if !ok {
		return []string{"no single RUN unpacks the Go tarball from go.dev/dl"}
	}
	var problems []string
	for _, dir := range []string{"test", "api", "misc", "doc"} {
		target := "/usr/local/go/" + dir
		if !recursiveRemoval(install, target) {
			problems = append(problems, fmt.Sprintf("the Go install RUN does not remove %s, so the layer keeps it", target))
		}
		for _, in := range instructions {
			if in != install && recursiveRemoval(in, target) {
				problems = append(problems, fmt.Sprintf("RUN %q removes %s outside the Go install RUN, which adds a layer that still holds it", in, target))
			}
		}
	}
	for _, keep := range []string{"/usr/local/go/src", "/usr/local/go/pkg"} {
		if recursiveRemoval(install, keep) {
			problems = append(problems, fmt.Sprintf("the Go install RUN removes %s, which the toolchain and the standard library need", keep))
		}
	}
	return problems
}

// nodeHeadersProblems returns one message for each way instructions depart from
// the Node header removal in gt-grcdef: /usr/include/node is not removed, it is
// removed outside the install RUN (that RUN's layer keeps it), or no single RUN
// installs the Claude Code CLI.
func nodeHeadersProblems(instructions []string) []string {
	install, ok := nodeInstallInstr(instructions)
	if !ok {
		return []string{"no single RUN installs the Claude Code CLI"}
	}
	const headers = "/usr/include/node"
	var problems []string
	if !recursiveRemoval(install, headers) {
		problems = append(problems, "the Node install RUN does not remove "+headers)
	}
	for _, in := range instructions {
		if in != install && recursiveRemoval(in, headers) {
			problems = append(problems, fmt.Sprintf("RUN %q removes %s outside the Node install RUN, which adds a layer that still holds it", in, headers))
		}
	}
	return problems
}

// ldflagsValue returns the value of the first -ldflags= in instr with any
// surrounding shell quotes stripped, and whether the option is closed.
func ldflagsValue(instr string) (string, bool) {
	const key = "-ldflags="
	i := strings.Index(instr, key)
	if i < 0 {
		return "", false
	}
	rest := instr[i+len(key):]
	if len(rest) > 0 && (rest[0] == '\'' || rest[0] == '"') {
		end := strings.IndexByte(rest[1:], rest[0])
		if end < 0 {
			return "", false
		}
		return rest[1 : 1+end], true
	}
	if end := strings.IndexAny(rest, " \t"); end >= 0 {
		return rest[:end], true
	}
	return rest, true
}

// lintStripProblems returns one message for each way instructions depart from
// the golangci-lint strip in gt-grcdef: no closed -ldflags=-s -w, -ldflags
// after the package argument (go install reads it as a package), the package
// not named, a version literal instead of ${GOLANGCI_LINT_VERSION} (it can
// drift from the gastown Makefile's pin), the ARG pin differing from
// makefilePin, or no single install RUN.
func lintStripProblems(instructions []string, makefilePin string) []string {
	install, ok := lintInstallInstr(instructions)
	if !ok {
		return []string{"no single RUN installs golangci-lint"}
	}
	var problems []string
	value, ok := ldflagsValue(install)
	if !ok || value == "" {
		problems = append(problems, "the golangci-lint install carries no closed -ldflags, so the binary keeps its debug sections")
	} else {
		have := map[string]bool{}
		for _, f := range strings.Fields(value) {
			have[f] = true
		}
		for _, flag := range []string{"-s", "-w"} {
			if !have[flag] {
				problems = append(problems, fmt.Sprintf("the golangci-lint install -ldflags %q lacks %s", value, flag))
			}
		}
	}

	const pkgRef = "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@"
	flagAt := strings.Index(install, "-ldflags=")
	pkgAt := strings.Index(install, pkgRef)
	switch {
	case pkgAt < 0:
		problems = append(problems, "the golangci-lint install names no package at "+pkgRef)
	case flagAt > pkgAt:
		problems = append(problems, "the golangci-lint install puts -ldflags after the package argument, where go install reads it as a package")
	}

	const ref = "@${GOLANGCI_LINT_VERSION}"
	if !strings.Contains(install, ref) {
		problems = append(problems, "the golangci-lint install does not take its version from "+ref)
	}

	var pinned string
	for _, in := range instructions {
		rest, ok := strings.CutPrefix(in, "ARG GOLANGCI_LINT_VERSION=")
		if ok {
			pinned = strings.Trim(rest, `"`)
		}
	}
	if pinned != makefilePin {
		problems = append(problems, fmt.Sprintf("GOLANGCI_LINT_VERSION is %q, want the gastown Makefile's %q", pinned, makefilePin))
	}
	return problems
}

// makefileGoLintPin reads the golangci-lint version the given Makefile text
// pins, in any of the ?=, := and = assignment forms.
func makefileGoLintPin(text string) (string, bool) {
	for _, line := range strings.Split(text, "\n") {
		rest, ok := strings.CutPrefix(line, "GOLANGCI_LINT_VERSION")
		if !ok {
			continue
		}
		rest = strings.TrimSpace(rest)
		rest = strings.TrimPrefix(rest, "?")
		rest = strings.TrimPrefix(rest, ":")
		rest, ok = strings.CutPrefix(rest, "=")
		if !ok {
			continue
		}
		return strings.TrimSpace(rest), true
	}
	return "", false
}

// liveMakefileGoLintPin returns the golangci-lint version the gastown Makefile
// pins, the source the image's ARG must match.
func liveMakefileGoLintPin(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(modroot.Root(t), "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	pin, ok := makefileGoLintPin(string(data))
	if !ok {
		t.Fatal("the gastown Makefile assigns no GOLANGCI_LINT_VERSION")
	}
	return pin
}

// requireProblems fails unless problems is non-empty and names want.
func requireProblems(t *testing.T, problems []string, want string) {
	t.Helper()
	if len(problems) == 0 {
		t.Fatalf("the check accepted a Dockerfile that %s", want)
	}
	joined := strings.Join(problems, "\n")
	if !strings.Contains(joined, want) {
		t.Fatalf("the check did not report %q; it reported:\n%s", want, joined)
	}
}

// goSlimFixture builds a one-RUN instruction list that unpacks the Go tarball
// and removes remove.
func goSlimFixture(remove string) []string {
	return []string{
		`RUN ARCH=$(dpkg --print-architecture) && curl -fsSL -o /root/go.tgz "https://go.dev/dl/go${GO_VERSION}.linux-${ARCH}.tar.gz" && tar -C /usr/local -xzf /root/go.tgz && rm -rf ` + remove,
	}
}

const goSlimGoodRemoval = "/usr/local/go/test /usr/local/go/api /usr/local/go/misc /usr/local/go/doc"

// nodeHeadersFixture builds a one-RUN instruction list that installs the Claude
// Code CLI and removes remove.
func nodeHeadersFixture(remove string) []string {
	return []string{
		`RUN apt-get install -y --no-install-recommends "nodejs=${NODE_VERSION}" && npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" && rm -rf ` + remove,
	}
}

// lintArg is the ARG a good golangci-lint fixture declares; lintPin is the
// Makefile pin it must match.
const (
	lintArg = "ARG GOLANGCI_LINT_VERSION=v2.13.2"
	lintPin = "v2.13.2"
	lintPkg = `"github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${GOLANGCI_LINT_VERSION}"`
)

// lintStripFixture builds an instruction list whose golangci-lint install runs
// the given go install arguments.
func lintStripFixture(installArgs string) []string {
	return lintStripFixtureWithArg(lintArg, installArgs)
}

// lintStripFixtureWithArg is lintStripFixture with the ARG line given, or no
// ARG line when arg is empty.
func lintStripFixtureWithArg(arg, installArgs string) []string {
	var instructions []string
	if arg != "" {
		instructions = append(instructions, arg)
	}
	return append(instructions, "RUN GOBIN=/usr/local/bin GOFLAGS= /usr/local/go/bin/go install "+installArgs+" && rm -rf /root/go /root/.cache")
}

// TestPolecatImageSlimGoTree drives each refusal of goSlimProblems with a
// fixture: one kept tree, src or pkg removed, a removal moved to a later RUN,
// and no single unpack RUN. A clean fixture must yield no problem, so the
// checker is not trivially red.
func TestPolecatImageSlimGoTree(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		instructions []string
		want         string
	}{
		{
			name:         "clean",
			instructions: goSlimFixture(goSlimGoodRemoval),
		},
		{
			name:         "test kept",
			instructions: goSlimFixture("/usr/local/go/api /usr/local/go/misc /usr/local/go/doc"),
			want:         "/usr/local/go/test",
		},
		{
			name:         "api kept",
			instructions: goSlimFixture("/usr/local/go/test /usr/local/go/misc /usr/local/go/doc"),
			want:         "/usr/local/go/api",
		},
		{
			name:         "misc kept",
			instructions: goSlimFixture("/usr/local/go/test /usr/local/go/api /usr/local/go/doc"),
			want:         "/usr/local/go/misc",
		},
		{
			name:         "doc kept",
			instructions: goSlimFixture("/usr/local/go/test /usr/local/go/api /usr/local/go/misc"),
			want:         "/usr/local/go/doc",
		},
		{
			name:         "src removed",
			instructions: goSlimFixture(goSlimGoodRemoval + " /usr/local/go/src"),
			want:         "removes /usr/local/go/src",
		},
		{
			name:         "pkg removed",
			instructions: goSlimFixture(goSlimGoodRemoval + " /usr/local/go/pkg"),
			want:         "removes /usr/local/go/pkg",
		},
		{
			name: "removal in a later RUN",
			instructions: append(
				goSlimFixture("/usr/local/go/test /usr/local/go/api /usr/local/go/misc"),
				"RUN true && rm -rf /usr/local/go/doc",
			),
			want: "outside the Go install RUN",
		},
		{
			name:         "src only named after a separator",
			instructions: goSlimFixture(goSlimGoodRemoval + "; echo /usr/local/go/src"),
		},
		{
			name:         "no unpack RUN",
			instructions: []string{"RUN true"},
			want:         "no single RUN unpacks the Go tarball",
		},
		{
			name:         "two unpack RUNs",
			instructions: append(goSlimFixture(goSlimGoodRemoval), goSlimFixture(goSlimGoodRemoval)...),
			want:         "no single RUN unpacks the Go tarball",
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			problems := goSlimProblems(tt.instructions)
			if tt.want == "" {
				if len(problems) != 0 {
					t.Fatalf("the check rejected a clean fixture:\n%s", strings.Join(problems, "\n"))
				}
				return
			}
			requireProblems(t, problems, tt.want)
		})
	}
}

// TestPolecatImageSlimGoTreeLive pins the live Dockerfile's Go tarball RUN
// against the same checks (gt-grcdef).
// Mutation: drop a directory from the rm, add src or pkg, or move the rm into
// its own RUN, and this goes red.
func TestPolecatImageSlimGoTreeLive(t *testing.T) {
	t.Parallel()
	for _, p := range goSlimProblems(dockerfileInstructions(t)) {
		t.Error(p)
	}
}

// TestPolecatImageSlimNodeHeaders drives each refusal of nodeHeadersProblems
// with a fixture: the headers kept, the removal moved to a later RUN, and no
// Claude Code install RUN. A clean fixture must yield no problem.
func TestPolecatImageSlimNodeHeaders(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		instructions []string
		want         string
	}{
		{
			name:         "clean",
			instructions: nodeHeadersFixture("/usr/include/node"),
		},
		{
			name:         "headers kept",
			instructions: nodeHeadersFixture("/root/no-headers"),
			want:         "does not remove /usr/include/node",
		},
		{
			name: "removal in a later RUN",
			instructions: append(
				nodeHeadersFixture("/root/no-headers"),
				"RUN true && rm -rf /usr/include/node",
			),
			want: "outside the Node install RUN",
		},
		{
			name:         "target only named after a separator",
			instructions: nodeHeadersFixture("/root/no-headers; echo /usr/include/node"),
			want:         "does not remove /usr/include/node",
		},
		{
			name:         "no install RUN",
			instructions: []string{"RUN true"},
			want:         "no single RUN installs the Claude Code CLI",
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			problems := nodeHeadersProblems(tt.instructions)
			if tt.want == "" {
				if len(problems) != 0 {
					t.Fatalf("the check rejected a clean fixture:\n%s", strings.Join(problems, "\n"))
				}
				return
			}
			requireProblems(t, problems, tt.want)
		})
	}
}

// TestPolecatImageSlimNodeHeadersLive pins the live Dockerfile's Node install
// RUN against the same checks (gt-grcdef).
// Mutation: drop the rm or move it into its own RUN, and this goes red.
func TestPolecatImageSlimNodeHeadersLive(t *testing.T) {
	t.Parallel()
	for _, p := range nodeHeadersProblems(dockerfileInstructions(t)) {
		t.Error(p)
	}
}

// TestPolecatImageSlimLintStrip drives each refusal of lintStripProblems with a
// fixture: no -ldflags, an unclosed quote, -s or -w missing, -ldflags after the
// package argument, the package not named, a version literal, no ARG pin, an
// ARG pin that differs from the Makefile pin, and no install RUN. A clean
// fixture must yield no problem.
func TestPolecatImageSlimLintStrip(t *testing.T) {
	t.Parallel()
	const flags = "-ldflags='-s -w' "
	tests := []struct {
		name         string
		instructions []string
		pin          string
		want         string
	}{
		{
			name:         "clean",
			instructions: lintStripFixture(flags + lintPkg),
			pin:          lintPin,
		},
		{
			name:         "no ldflags",
			instructions: lintStripFixture(lintPkg),
			pin:          lintPin,
			want:         "no closed -ldflags",
		},
		{
			name:         "unclosed quote",
			instructions: lintStripFixture("-ldflags='-s -w " + lintPkg),
			pin:          lintPin,
			want:         "no closed -ldflags",
		},
		{
			name:         "missing -s",
			instructions: lintStripFixture("-ldflags='-w' " + lintPkg),
			pin:          lintPin,
			want:         "lacks -s",
		},
		{
			name:         "missing -w",
			instructions: lintStripFixture("-ldflags='-s' " + lintPkg),
			pin:          lintPin,
			want:         "lacks -w",
		},
		{
			name:         "ldflags after the package",
			instructions: lintStripFixture(lintPkg + " " + flags),
			pin:          lintPin,
			want:         "after the package argument",
		},
		{
			name:         "package not named",
			instructions: lintStripFixture(flags + `"example.com/golangci-lint@${GOLANGCI_LINT_VERSION}"`),
			pin:          lintPin,
			want:         "names no package at",
		},
		{
			name:         "version literal",
			instructions: lintStripFixture(flags + `"github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.13.2"`),
			pin:          lintPin,
			want:         "does not take its version from",
		},
		{
			name:         "no ARG pin",
			instructions: lintStripFixtureWithArg("", flags+lintPkg),
			pin:          lintPin,
			want:         `GOLANGCI_LINT_VERSION is ""`,
		},
		{
			name:         "ARG differs from the Makefile pin",
			instructions: lintStripFixtureWithArg("ARG GOLANGCI_LINT_VERSION=v2.12.0", flags+lintPkg),
			pin:          lintPin,
			want:         `want the gastown Makefile's "v2.13.2"`,
		},
		{
			name:         "no install RUN",
			instructions: []string{lintArg},
			pin:          lintPin,
			want:         "no single RUN installs golangci-lint",
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			problems := lintStripProblems(tt.instructions, tt.pin)
			if tt.want == "" {
				if len(problems) != 0 {
					t.Fatalf("the check rejected a clean fixture:\n%s", strings.Join(problems, "\n"))
				}
				return
			}
			requireProblems(t, problems, tt.want)
		})
	}
}

// TestPolecatImageSlimLintStripLive pins the live Dockerfile's golangci-lint
// install against the same checks and the real Makefile pin (gt-grcdef). go
// install takes build flags before the package argument; a -ldflags after it is
// parsed as another package and the build RUN fails.
// Mutation: drop -s or -w from -ldflags, move -ldflags after the package
// argument, or change GOLANGCI_LINT_VERSION, and this goes red.
func TestPolecatImageSlimLintStripLive(t *testing.T) {
	t.Parallel()
	for _, p := range lintStripProblems(dockerfileInstructions(t), liveMakefileGoLintPin(t)) {
		t.Error(p)
	}
}

// TestPolecatImageMakefileGoLintPin drives every assignment form the pin lookup
// accepts and the shapes it must not read as the pin.
func TestPolecatImageMakefileGoLintPin(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		text string
		pin  string
		ok   bool
	}{
		{"conditional assignment", "GOLANGCI_LINT_VERSION ?= v2.13.2\n", "v2.13.2", true},
		{"immediate assignment", "GOLANGCI_LINT_VERSION := v2.13.2\n", "v2.13.2", true},
		{"recursive assignment", "GOLANGCI_LINT_VERSION = v2.13.2\n", "v2.13.2", true},
		{"first assignment wins", "GOLANGCI_LINT_VERSION ?= v2.12.0\nGOLANGCI_LINT_VERSION ?= v2.13.2\n", "v2.12.0", true},
		{"absent", "OTHER_VERSION ?= v1\n", "", false},
		{"longer name", "GOLANGCI_LINT_VERSION_TAG ?= v2.13.2\n", "", false},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pin, ok := makefileGoLintPin(tt.text)
			if ok != tt.ok || pin != tt.pin {
				t.Fatalf("makefileGoLintPin(%q) = %q, %v; want %q, %v", tt.text, pin, ok, tt.pin, tt.ok)
			}
		})
	}
}
