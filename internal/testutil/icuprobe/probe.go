package icuprobe

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// ErrNotProbed reports that Verify could not run its include-path probe — the
// go tool is not on PATH or no C++ compiler is reachable — so the cgo flags
// were not checked. A caller may report it and continue instead of treating
// the build as blocked.
var ErrNotProbed = errors.New("icu4c include-path probe not run")

// probeEnv is the seam Verify and probeCompiler run through: PATH lookups, the
// go tool's env query, and the compiler probe that compiles the header.
// Verify wires the host's; unit tests wire fakes so each failure path is
// driven without starting a process.
type probeEnv struct {
	lookPath func(file string) (string, error)
	goEnv    func(args ...string) ([]byte, error)
	compile  func(program, stdin string, args ...string) ([]byte, error)
}

// hostProbeEnv wires probeEnv to the host: the go tool and C++ compiler are
// resolved on PATH, and the compile runs the compiler it is given.
func hostProbeEnv() probeEnv {
	return probeEnv{
		lookPath: exec.LookPath,
		goEnv: func(args ...string) ([]byte, error) {
			return exec.Command("go", append([]string{"env"}, args...)...).Output()
		},
		compile: compileProbe,
	}
}

// compileProbe runs program with args, feeds stdin to its standard input, and
// returns its combined output.
func compileProbe(program, stdin string, args ...string) ([]byte, error) {
	cmd := exec.Command(program, args...)
	cmd.Stdin = strings.NewReader(stdin)
	return cmd.CombinedOutput()
}

// Verify fails loud when the cgo include flags that would reach a gt build
// cannot resolve icu4c's unicode/regex.h.
//
// It reads CGO_CPPFLAGS and CGO_CXXFLAGS from the go tool (covering a value
// carried only through a pinned GOENV file), then applies overrides:
// internal/cmd's buildEnv passes buildflags.ICUCgoEnv's brew-discovered flags
// here, matching the precedence cmd/go gives a process-env value over the go
// env file. It then asks the C++ compiler whether the header resolves under
// the result, reporting the flags and a repair when it does not.
//
// It returns nil when no include directory is configured: CGO_CFLAGS defaults
// to "-O2 -g" on every host, so gating on any cgo flag would fire everywhere.
// When the probe cannot run — the go tool is not on PATH or no C++ compiler is
// reachable — it returns an error wrapping ErrNotProbed, so a caller can tell
// an unrun probe from a passed one and choose to report it and go on. A
// compiler failure that is not a missing-header diagnosis is returned as an
// error — it is not evidence the header resolves, and the build a moment later
// would hit the same failure with a worse message.
func Verify(overrides ...string) error {
	return verify(hostProbeEnv(), overrides...)
}

// verify is Verify with its seams supplied.
func verify(env probeEnv, overrides ...string) error {
	if _, err := env.lookPath("go"); err != nil {
		return fmt.Errorf("%w: no go tool on PATH: %v", ErrNotProbed, err)
	}
	out, err := env.goEnv("-json", "CGO_CPPFLAGS", "CGO_CXXFLAGS")
	if err != nil {
		return fmt.Errorf("asking the go tool for the effective cgo flags: %w", err)
	}
	values := map[string]string{}
	if err := json.Unmarshal(out, &values); err != nil {
		return fmt.Errorf("parsing `go env -json CGO_CPPFLAGS CGO_CXXFLAGS`: %w", err)
	}
	for _, kv := range overrides {
		if name, val, ok := strings.Cut(kv, "="); ok {
			values[name] = val
		}
	}

	cgoFlags := shellSplit(values["CGO_CPPFLAGS"] + " " + values["CGO_CXXFLAGS"])
	if !hasIncludeDir(cgoFlags) {
		return nil
	}

	cxxParts, err := probeCompiler(env)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNotProbed, err)
	}

	// -x c++ -std=c++17: go-icu-regex's own #cgo CXXFLAGS pragma (internal/icu/icu.go)
	// requires C++17, and CGO_CXXFLAGS may carry other C++-only flags a C
	// compile would reject before it even looked for the header. Without
	// -std=c++17 here, a keg-only-icu4c host whose clang defaults to an
	// older standard fails this probe on valid, buildable flags: ICU's
	// headers use C++17 features (uversion.h, char16ptr.h) that only parse
	// under that standard or newer.
	args := append(append([]string{"-std=c++17"}, cgoFlags...), "-fsyntax-only", "-x", "c++", "-")
	probeOut, err := env.compile(cxxParts[0], "#include "+header+"\n", args...)
	if err == nil {
		return nil
	}
	msg := string(probeOut)
	if strings.Contains(msg, "file not found") || strings.Contains(msg, "No such file or directory") {
		return fmt.Errorf(`buildGT: cgo include path cannot resolve icu4c's %s, so Dolt's go-icu-regex dependency will not compile:
  CGO_CPPFLAGS=%s
  CGO_CXXFLAGS=%s
  %s: %s
icu4c installs keg-only or into a prefix the compiler does not search, and
upgrading or reinstalling moves the prefix without updating $GOENV. Repair it
with:
  go env -w CGO_CPPFLAGS="-I<icu4c-prefix>/include" CGO_LDFLAGS="-L<icu4c-prefix>/lib"`,
			header, values["CGO_CPPFLAGS"], values["CGO_CXXFLAGS"],
			strings.Join(cxxParts, " "), firstLine(probeOut))
	}
	return fmt.Errorf("buildGT: %s failed the icu4c include-path probe with an error it does not recognize, so the cgo flags cannot be verified:\n%s",
		strings.Join(cxxParts, " "), strings.TrimSpace(msg))
}

// probeCompiler resolves the C++ compiler Verify's probe uses — go env CXX
// (process env, then the go env file, then a "c++" default), quote-split the
// way cmd/go splits CC/CXX ("ccache clang++" is one field) — and confirms it is
// on PATH. A CXX that splits to an empty program name (CXX='""') is refused
// as naming no compiler rather than reported as a missing program at "".
// Factored out so the probe and its tests (cgoCompilerPresent,
// systemIcu4cResolvable in cgo_probe_integration_test.go) agree on which
// compiler is being exercised.
func probeCompiler(env probeEnv) ([]string, error) {
	cxx := ""
	if _, err := env.lookPath("go"); err == nil {
		if out, err := env.goEnv("CXX"); err == nil {
			cxx = strings.TrimSpace(string(out))
		}
	}
	if cxx == "" {
		cxx = "c++"
	}
	parts := shellSplit(cxx)
	if len(parts) == 0 || parts[0] == "" {
		return nil, fmt.Errorf("CXX=%q does not name a compiler", cxx)
	}
	if _, err := env.lookPath(parts[0]); err != nil {
		return nil, fmt.Errorf("no C++ compiler at %q", parts[0])
	}
	return parts, nil
}
