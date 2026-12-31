package icuprobe

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// fakeProbe wires probeEnv to canned answers: programs in found resolve on
// PATH, goEnv returns the value keyed by its arguments (or goEnvErr), compile
// returns compileOut and compileErr, and stderr records skip notices.
type fakeProbe struct {
	found      map[string]bool
	goEnvOut   map[string]string
	goEnvErr   error
	compileOut string
	compileErr error
	stderr     bytes.Buffer
}

func (f *fakeProbe) seams() probeEnv {
	return probeEnv{
		lookPath: func(file string) (string, error) {
			if f.found[file] {
				return "/fake/" + file, nil
			}
			return "", errors.New("not on PATH: " + file)
		},
		goEnv: func(_ string, args ...string) ([]byte, error) {
			if f.goEnvErr != nil {
				return nil, f.goEnvErr
			}
			return []byte(f.goEnvOut[strings.Join(args, " ")]), nil
		},
		compile: func(string, string, ...string) ([]byte, error) {
			return []byte(f.compileOut), f.compileErr
		},
		stderr: &f.stderr,
	}
}

// TestVerify_ReportsGoEnvError drives the branch where the go tool's env
// query fails; it must surface, not read as "no flags configured".
func TestVerify_ReportsGoEnvError(t *testing.T) {
	t.Parallel()
	f := &fakeProbe{found: map[string]bool{"go": true}, goEnvErr: errors.New("go env failed")}
	err := verify(f.seams())
	if err == nil || !strings.Contains(err.Error(), "asking the go tool for the effective cgo flags") {
		t.Errorf("verify error = %v, want the go env failure reported", err)
	}
}

// TestVerify_ReportsGoEnvJSONError drives the branch where the go tool's env
// output is not the JSON object the probe parses.
func TestVerify_ReportsGoEnvJSONError(t *testing.T) {
	t.Parallel()
	f := &fakeProbe{
		found:    map[string]bool{"go": true},
		goEnvOut: map[string]string{"-json CGO_CPPFLAGS CGO_CXXFLAGS": "not json"},
	}
	err := verify(f.seams())
	if err == nil || !strings.Contains(err.Error(), "parsing `go env -json CGO_CPPFLAGS CGO_CXXFLAGS`") {
		t.Errorf("verify error = %v, want the unparseable go env output reported", err)
	}
}

// TestVerify_ReportsMissingHeader drives the missing-header diagnosis: the
// error names the header, the configured flags and a repair.
func TestVerify_ReportsMissingHeader(t *testing.T) {
	t.Parallel()
	f := &fakeProbe{
		found: map[string]bool{"go": true, "c++": true},
		goEnvOut: map[string]string{
			"-json CGO_CPPFLAGS CGO_CXXFLAGS": `{"CGO_CPPFLAGS":"-I/missing/icu","CGO_CXXFLAGS":""}`,
			"CXX":                             "c++",
		},
		compileOut: "fatal error: 'unicode/regex.h' file not found\n",
		compileErr: errors.New("exit status 1"),
	}
	err := verify(f.seams())
	if err == nil {
		t.Fatal("verify = nil, want the missing-header diagnosis")
	}
	for _, want := range []string{header, "/missing/icu", "go-icu-regex"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("verify error = %v, want it to mention %q", err, want)
		}
	}
}

// TestVerify_ReportsUnrecognizedCompilerError drives the branch where the
// compiler fails for a reason other than the header: the probe must fail
// loud and not report it as a missing header.
func TestVerify_ReportsUnrecognizedCompilerError(t *testing.T) {
	t.Parallel()
	f := &fakeProbe{
		found: map[string]bool{"go": true, "c++": true},
		goEnvOut: map[string]string{
			"-json CGO_CPPFLAGS CGO_CXXFLAGS": `{"CGO_CPPFLAGS":"-I/somewhere","CGO_CXXFLAGS":""}`,
			"CXX":                             "c++",
		},
		compileOut: "c++: error: unrecognized command-line option\n",
		compileErr: errors.New("exit status 1"),
	}
	err := verify(f.seams())
	if err == nil {
		t.Fatal("verify = nil, want a loud failure")
	}
	if !strings.Contains(err.Error(), "does not recognize") {
		t.Errorf("verify error = %v, want the unrecognized-error message", err)
	}
	if strings.Contains(err.Error(), "go-icu-regex") {
		t.Errorf("verify error = %v, want the unrecognized-error message, not the missing-header one", err)
	}
}

// TestVerify_SkipsWithNoticeWithoutGo drives the no-tool skip: it returns nil
// and announces the skip on stderr, so it is distinguishable from a pass.
func TestVerify_SkipsWithNoticeWithoutGo(t *testing.T) {
	t.Parallel()
	f := &fakeProbe{found: map[string]bool{}}
	if err := verify(f.seams()); err != nil {
		t.Fatalf("verify without the go tool = %v, want nil", err)
	}
	if !strings.Contains(f.stderr.String(), "skipping the icu4c include-path probe") {
		t.Errorf("stderr = %q, want the skip notice so a missing go tool is not a silent pass", f.stderr.String())
	}
}

// TestVerify_SkipsWithNoticeWithoutCompiler drives the no-compiler skip: it
// returns nil and announces the skip on stderr, so a missing compiler is not a
// silent pass.
func TestVerify_SkipsWithNoticeWithoutCompiler(t *testing.T) {
	t.Parallel()
	f := &fakeProbe{
		found: map[string]bool{"go": true},
		goEnvOut: map[string]string{
			"-json CGO_CPPFLAGS CGO_CXXFLAGS": `{"CGO_CPPFLAGS":"-I/somewhere","CGO_CXXFLAGS":""}`,
			"CXX":                             "missing-cxx",
		},
	}
	if err := verify(f.seams()); err != nil {
		t.Fatalf("verify without a C++ compiler = %v, want nil", err)
	}
	notice := f.stderr.String()
	for _, want := range []string{"no C++ compiler at", "skipping the icu4c include-path probe"} {
		if !strings.Contains(notice, want) {
			t.Errorf("stderr = %q, want it to mention %q so a missing compiler is not a silent pass", notice, want)
		}
	}
}

// TestProbeCompiler_RejectsEmptyCompilerName drives the refusal of a CXX
// value that names no compiler.
func TestProbeCompiler_RejectsEmptyCompilerName(t *testing.T) {
	t.Parallel()
	f := &fakeProbe{
		found:    map[string]bool{"go": true},
		goEnvOut: map[string]string{"CXX": `""`},
	}
	_, err := probeCompiler(f.seams())
	if err == nil || !strings.Contains(err.Error(), "does not name a compiler") {
		t.Errorf("probeCompiler error = %v, want the empty compiler name refused", err)
	}
}

// TestProbeCompiler_ReportsMissingCompiler drives the refusal of a CXX
// program that is not on PATH.
func TestProbeCompiler_ReportsMissingCompiler(t *testing.T) {
	t.Parallel()
	f := &fakeProbe{
		found:    map[string]bool{"go": true},
		goEnvOut: map[string]string{"CXX": "missing-cxx"},
	}
	_, err := probeCompiler(f.seams())
	if err == nil || !strings.Contains(err.Error(), "no C++ compiler at") {
		t.Errorf("probeCompiler error = %v, want the missing compiler reported", err)
	}
}
