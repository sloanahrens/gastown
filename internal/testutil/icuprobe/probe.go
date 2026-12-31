package icuprobe

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Verify fails loud when the cgo include flags that would reach a gt build
// cannot resolve icu4c's unicode/regex.h; it returns nil when there is no
// include directory to check or no tool can probe one.
//
// It reads CGO_CPPFLAGS/CGO_CXXFLAGS from the go tool (covering a value carried
// only through a pinned GOENV file), applies overrides — buildGTBinary passes
// buildflags.ICUCgoEnv's brew-discovered flags here, matching the precedence
// cmd/go itself gives a process-env value over the go env file — then asks the
// C++ compiler
// whether the header resolves under the result, reporting the flags and a
// repair when it does not.
//
// It returns nil when no include directory is configured, the go tool is not
// on PATH, or no compiler is reachable (the last with a stderr notice):
// CGO_CFLAGS defaults to "-O2 -g" on every host, so gating on any cgo flag
// would fire everywhere. A compiler failure that is not a missing-header
// diagnosis is returned as an error — it is not evidence the header resolves,
// and the build a moment later would hit the same failure with a worse message.
func Verify(overrides ...string) error {
	goBin, err := exec.LookPath("go")
	if err != nil {
		return nil
	}
	out, err := exec.Command(goBin, "env", "-json", "CGO_CPPFLAGS", "CGO_CXXFLAGS").Output()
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

	cxxParts, err := probeCompiler()
	if err != nil {
		fmt.Fprintf(os.Stderr, "buildGT: %v; skipping the icu4c include-path probe\n", err)
		return nil
	}

	// -x c++ -std=c++17: go-icu-regex's own #cgo CXXFLAGS pragma (internal/icu/icu.go)
	// requires C++17, and CGO_CXXFLAGS may carry other C++-only flags a C
	// compile would reject before it even looked for the header. Without
	// -std=c++17 here, a keg-only-icu4c host whose clang defaults to an
	// older standard fails this probe on valid, buildable flags: ICU's
	// headers use C++17 features (uversion.h, char16ptr.h) that only parse
	// under that standard or newer.
	args := append(append([]string{"-std=c++17"}, cgoFlags...), "-fsyntax-only", "-x", "c++", "-")
	probe := exec.Command(cxxParts[0], args...)
	probe.Stdin = strings.NewReader("#include " + header + "\n")
	probeOut, err := probe.CombinedOutput()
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
// on PATH. Factored out so the probe and its tests (cgoCompilerPresent,
// systemIcu4cResolvable in cgo_probe_integration_test.go) agree on which
// compiler is being exercised.
func probeCompiler() ([]string, error) {
	cxx := ""
	if goBin, err := exec.LookPath("go"); err == nil {
		if out, err := exec.Command(goBin, "env", "CXX").Output(); err == nil {
			cxx = strings.TrimSpace(string(out))
		}
	}
	if cxx == "" {
		cxx = "c++"
	}
	parts := shellSplit(cxx)
	if len(parts) == 0 {
		return nil, fmt.Errorf("CXX=%q does not name a compiler", cxx)
	}
	if _, err := exec.LookPath(parts[0]); err != nil {
		return nil, fmt.Errorf("no C++ compiler at %q", parts[0])
	}
	return parts, nil
}
