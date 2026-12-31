package main

import (
	"bytes"
	"errors"
	"go/build"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/steveyegge/gastown/internal/presubmit"
	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) {
	os.Exit(unittier.Main(m))
}

// TestReportNamesEachFindingAndFailsOnIt: a run with findings prints each one and returns an error;
// a run with none returns nil. Either way the counts of what was judged are printed.
func TestReportNamesEachFindingAndFailsOnIt(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	res := presubmit.Result{Added: 2, Judged: 1, Quoted: 0, Findings: []presubmit.Finding{{Path: "a/x.go", Line: 9, Text: "return err"}}}
	if err := report(&out, res); err == nil {
		t.Error("a finding returned nil, so the presubmit would pass")
	}
	for _, want := range []string{"judged 1 of 2", "a/x.go:9: added error branch no test drives: return err"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report = %q, want it to contain %q", out.String(), want)
		}
	}

	out.Reset()
	if err := report(&out, presubmit.Result{Added: 0}); err != nil {
		t.Errorf("a clean branch returned %v", err)
	}
	if !strings.Contains(out.String(), "judged 0 of 0") {
		t.Errorf("a clean branch printed %q, want the judged count", out.String())
	}
}

// TestModulePathRefusesAFailedListing: when go list -m fails, the check refuses rather than
// judging against an empty module path.
func TestModulePathRefusesAFailedListing(t *testing.T) {
	t.Parallel()
	boom := errors.New("no go.mod")
	if got, err := modulePath(func() ([]byte, error) { return nil, boom }); !errors.Is(err, boom) || got != "" {
		t.Errorf("modulePath = %q, %v; want the listing's error and no module", got, err)
	}
	if got, err := modulePath(func() ([]byte, error) { return []byte("github.com/x/y\n"), nil }); err != nil || got != "github.com/x/y" {
		t.Errorf("modulePath = %q, %v; want github.com/x/y", got, err)
	}
}

// TestReportFailsWhenNothingWasJudged: added error returns the profile names no file of are a
// check that judged nothing, which must fail, not read as a clean branch.
func TestReportFailsWhenNothingWasJudged(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	if err := report(&out, presubmit.Result{Added: 3, Judged: 0}); err == nil {
		t.Error("three added error returns with none judged passed the check")
	}
	if err := report(&out, presubmit.Result{Added: 0, Judged: 0}); err != nil {
		t.Errorf("a branch with no added error returns failed: %v", err)
	}
}

// TestReportFailsAnUnjudgedReturn: an added error return the profile does not name fails the report
// and is printed by name, even beside judged returns (gt-b9j3o.5, overseer ruling).
func TestReportFailsAnUnjudgedReturn(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	res := presubmit.Result{Added: 2, Judged: 1, Unjudged: []presubmit.Finding{{Path: "root.go", Line: 3, Text: "return err"}}}
	if err := report(&out, res); err == nil {
		t.Error("an unjudged return passed the report")
	}
	if !strings.Contains(out.String(), "root.go:3:") {
		t.Errorf("report = %q, want the unjudged return named", out.String())
	}
}

// TestNestedModuleIn: a file under a directory with its own go.mod is nested; a file in the root
// module is not (ACCEPTED-RISK (a) on gt-b9j3o.5). The check reads a temp tree, no process.
func TestNestedModuleIn(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "tracker"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tracker", "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	nested := nestedModuleIn(root)
	if !nested("tracker/store/a.go") {
		t.Error("a file under a nested module was not nested")
	}
	if nested("internal/a.go") {
		t.Error("a root-module file was called nested")
	}
}

// TestBuildExcludedInFollowsTheTargetPlatform: a file the target platform's constraints exclude is
// reported as excluded, a file it builds is not, and the host's own GOOS does not matter: the
// context is given.
func TestBuildExcludedInFollowsTheTargetPlatform(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for name, body := range map[string]string{
		"a_darwin.go": "package a\n",
		"b_linux.go":  "package a\n",
		"c.go":        "//go:build ignore\n\npackage a\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	linux := &build.Context{GOOS: "linux", GOARCH: "amd64", Compiler: "gc"}
	excluded := buildExcludedIn(root, linux)
	if !excluded("a_darwin.go") {
		t.Error("a darwin-only file was not excluded on linux")
	}
	if excluded("b_linux.go") {
		t.Error("a linux file was excluded on linux")
	}
	if !excluded("c.go") {
		t.Error("a file behind //go:build ignore was not excluded")
	}
}

// TestReportDoesNotFailExcluded: excluded returns are printed as excluded and do not fail the report.
func TestReportDoesNotFailExcluded(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	res := presubmit.Result{Added: 1, Judged: 1, Excluded: []presubmit.Finding{{Path: "a_darwin.go", Line: 3, Text: "return err"}}}
	if err := report(&out, res); err != nil {
		t.Errorf("an excluded return failed the report: %v", err)
	}
	if !strings.Contains(out.String(), "excluded by build constraints") {
		t.Errorf("report = %q, want the excluded return named as excluded", out.String())
	}
}

// TestBuildExcludedInFailsClosedOnAnUnreadableFile: a file the build-constraint match cannot read is
// not treated as excluded, so an added error return in it stays a failure: the error branch fails
// closed (gt-b9j3o.5; the survivor the overseer accepted, closed here).
func TestBuildExcludedInFailsClosedOnAnUnreadableFile(t *testing.T) {
	t.Parallel()
	linux := &build.Context{GOOS: "linux", GOARCH: "amd64", Compiler: "gc"}
	if buildExcludedIn(t.TempDir(), linux)("missing.go") {
		t.Error("an unreadable file was treated as excluded: it must fail closed")
	}
}

// streamDiff adds an error return to a/x.go and to b/y.go; streamCover executes neither.
const streamDiff = "diff --git a/a/x.go b/a/x.go\n--- a/a/x.go\n+++ b/a/x.go\n@@ -0,0 +4 @@\n+\treturn err\n" +
	"diff --git a/b/y.go b/b/y.go\n--- a/b/y.go\n+++ b/b/y.go\n@@ -0,0 +6 @@\n+\treturn err\n"
const streamCover = "mode: set\nm/a/x.go:4.2,4.11 1 0\nm/b/y.go:6.2,6.11 1 0\n"

// judgeStream judges streamDiff against profile, with stream written to the file judge reads.
func judgeStream(t *testing.T, stream string, profile io.Reader, excluded func(string) bool) (presubmit.Result, error) {
	path := filepath.Join(t.TempDir(), "unit.json")
	if err := os.WriteFile(path, []byte(stream), 0o644); err != nil {
		t.Fatal(err)
	}
	return judge(strings.NewReader(streamDiff), profile, "m", path, nil, excluded)
}

// TestStreamJudgesOnlyPassedPackages: a return in a package that passed is judged; one in a failed
// package is filed in NotPassed, not judged, and not excluded, since its build constraints did not drop
// it. A cached pass counts; a test-level pass under a failed package does not.
func TestStreamJudgesOnlyPassedPackages(t *testing.T) {
	t.Parallel()
	a := presubmit.Finding{Path: "a/x.go", Line: 4, Text: "return err"}
	b := presubmit.Finding{Path: "b/y.go", Line: 6, Text: "return err"}
	for _, tc := range []struct {
		name, stream        string
		findings, notPassed []presubmit.Finding
		judged              int
	}{
		{"one package passed and one failed", "{\"Action\":\"pass\",\"Package\":\"m/a\"}\n{\"Action\":\"fail\",\"Package\":\"m/b\"}\n", []presubmit.Finding{a}, []presubmit.Finding{b}, 1},
		{"a cached pass counts", "{\"Action\":\"pass\",\"Package\":\"m/a\"}\n{\"Action\":\"pass\",\"Package\":\"m/b\"}\n", []presubmit.Finding{a, b}, nil, 2},
		{"a test-level pass under a failed package does not", "{\"Action\":\"pass\",\"Package\":\"m/a\"}\n{\"Action\":\"pass\",\"Package\":\"m/b\",\"Test\":\"TestY\"}\n{\"Action\":\"fail\",\"Package\":\"m/b\"}\n", []presubmit.Finding{a}, []presubmit.Finding{b}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, err := judgeStream(t, tc.stream, strings.NewReader(streamCover), func(string) bool { return false })
			if err != nil {
				t.Fatalf("judge: %v", err)
			}
			if !reflect.DeepEqual(res.Findings, tc.findings) || !reflect.DeepEqual(res.NotPassed, tc.notPassed) || res.Excluded != nil || res.Judged != tc.judged {
				t.Errorf("findings %+v NotPassed %+v Excluded %+v judged %d; want %+v, %+v, nil, %d", res.Findings, res.NotPassed, res.Excluded, res.Judged, tc.findings, tc.notPassed, tc.judged)
			}
		})
	}
}

// TestJudgeNamesWhyAReturnWasNotJudged: a return in a failed package is NotPassed, not excluded by build
// constraints, unless its file is excluded there.
func TestJudgeNamesWhyAReturnWasNotJudged(t *testing.T) {
	t.Parallel()
	a := presubmit.Finding{Path: "a/x.go", Line: 4, Text: "return err"}
	b := presubmit.Finding{Path: "b/y.go", Line: 6, Text: "return err"}
	none := func(string) bool { return false }
	boom := errors.New("diff")
	passA := "{\"Action\":\"pass\",\"Package\":\"m/a\"}\n"
	passB := "{\"Action\":\"pass\",\"Package\":\"m/b\"}\n"
	failA := "{\"Action\":\"fail\",\"Package\":\"m/a\"}\n"
	failB := "{\"Action\":\"fail\",\"Package\":\"m/b\"}\n"
	for _, tc := range []struct {
		name, stream string
		excluded     func(string) bool
		want         presubmit.Result // Judged, NotPassed and Excluded are compared
		wantLine     string           // a line the report prints; "" for none
		wantErr      string           // a substring of the report's error; "" for none
	}{
		{"a passed and b failed", passA + failB, none,
			presubmit.Result{Judged: 1, NotPassed: []presubmit.Finding{b}},
			"b/y.go:6: package did not pass, not judged: return err", ""},
		{"b failed and excluded by build constraints", passA + failB, func(p string) bool { return p == "b/y.go" },
			presubmit.Result{Judged: 1, Excluded: []presubmit.Finding{b}},
			"b/y.go:6: excluded by build constraints on this platform, not judged: return err", ""},
		{"both passed", passA + passB, none,
			presubmit.Result{Judged: 2}, "", ""},
		{"both failed", failA + failB, none,
			presubmit.Result{Judged: 0, NotPassed: []presubmit.Finding{a, b}}, "", "did not pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, err := judgeStream(t, tc.stream, strings.NewReader(streamCover), tc.excluded)
			if err != nil {
				t.Fatalf("judge: %v", err)
			}
			if res.Judged != tc.want.Judged || !reflect.DeepEqual(res.NotPassed, tc.want.NotPassed) || !reflect.DeepEqual(res.Excluded, tc.want.Excluded) {
				t.Errorf("judged %d, NotPassed %+v, Excluded %+v; want %+v", res.Judged, res.NotPassed, res.Excluded, tc.want)
			}
			var out bytes.Buffer
			rerr := report(&out, res)
			if rerr == nil || !strings.Contains(rerr.Error(), tc.wantErr) || strings.Contains(rerr.Error(), "names none") {
				t.Errorf("report error = %v, want one containing %q and not \"names none\"", rerr, tc.wantErr)
			}
			if tc.wantLine != "" && !strings.Contains(out.String(), tc.wantLine+"\n") {
				t.Errorf("report = %q, want the line %q", out.String(), tc.wantLine)
			}
			if got := strings.Contains(out.String(), "excluded by build constraints"); got != (len(tc.want.Excluded) > 0) {
				t.Errorf("report = %q: excluded wording present %v, want %v", out.String(), got, len(tc.want.Excluded) > 0)
			}
		})
	}

	// A diff that cannot be read is an error from judge, with no result: the check refuses rather than
	// judging a branch it could not read.
	res, err := judge(iotest.ErrReader(boom), strings.NewReader(streamCover), "m", "", nil, none)
	if !errors.Is(err, boom) || !reflect.DeepEqual(res, presubmit.Result{}) {
		t.Errorf("judge over an unreadable diff = %+v, %v; want the zero result and the reader's error", res, err)
	}
}

// TestStreamRefusesWhatItCannotRead: a missing stream, one that is not JSON or holds no events, and a
// profile that cannot be read are errors, never a branch judged as all passed or none passed.
func TestStreamRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	none := func(string) bool { return false }
	missing := filepath.Join(t.TempDir(), "missing.json")
	if _, err := judge(strings.NewReader(streamDiff), strings.NewReader(streamCover), "m", missing, nil, none); err == nil {
		t.Error("a missing stream judged the branch")
	}
	for _, tc := range []struct {
		name, stream string
		profile      io.Reader
	}{
		{"a line that is not JSON", "=== RUN TestA\n", strings.NewReader(streamCover)},
		{"a stream with no events", "", strings.NewReader(streamCover)},
		{"a profile that cannot be read", "{\"Action\":\"pass\",\"Package\":\"m/a\"}\n", iotest.ErrReader(errors.New("profile"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := judgeStream(t, tc.stream, tc.profile, none); err == nil {
				t.Error("judged the branch, want an error")
			}
		})
	}
}

// callDiff adds return call(...) lines at a/x.go:8 (driven) and a/x.go:16 (undriven).
const (
	callDiff  = "diff --git a/a/x.go b/a/x.go\n--- a/a/x.go\n+++ b/a/x.go\n@@ -7,0 +8 @@\n+\treturn f.Close()\n@@ -15,0 +16 @@\n+\treturn f.Write()\n"
	callSrc   = "package a\n\nfunc A() error {\n\tf, err := Open()\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn f.Close()\n}\n\nfunc B() error {\n\tf, err := Open()\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn f.Write()\n}\n"
	callCover = "mode: set\nm/a/x.go:8.2,8.18 1 1\nm/a/x.go:16.2,16.18 1 0\n"
)

// TestPrintCallSitesListsDrivenAndUndrivenSites: the print writes the count and one line per site.
func TestPrintCallSitesListsDrivenAndUndrivenSites(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	read := func(string) ([]byte, error) { return []byte(callSrc), nil }
	printCallSites(&out, strings.NewReader(callDiff), strings.NewReader(callCover), "m", read, nil, nil)
	want := "errbranch: would judge 2 added return call(...) site(s), 1 not driven (print only)\n" +
		"a/x.go:8: would judge driven: return f.Close()\n" +
		"a/x.go:16: would judge not driven: return f.Write()\n"
	if out.String() != want {
		t.Errorf("printCallSites wrote %q, want %q", out.String(), want)
	}
}

// TestPrintCallSitesNotListedOnReadFailure: a read failure writes the not listed line and no sites.
func TestPrintCallSitesNotListedOnReadFailure(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	read := func(string) ([]byte, error) { return nil, errors.New("read failed") }
	printCallSites(&out, strings.NewReader(callDiff), strings.NewReader(callCover), "m", read, nil, nil)
	want := "errbranch: return call(...) sites not listed: read a/x.go: read failed\n"
	if out.String() != want {
		t.Errorf("printCallSites wrote %q, want %q", out.String(), want)
	}
}

// TestPrintCoverAgainReportsAMissingProfile: a profile that cannot be reopened writes the not listed line.
func TestPrintCoverAgainReportsAMissingProfile(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	missing := filepath.Join(t.TempDir(), "missing.cov")
	printCoverAgain(&out, missing, []byte(callDiff), "m", nil, nil, nil)
	want := "errbranch: return call(...) sites not listed: open " + missing + ": no such file or directory\n"
	if out.String() != want {
		t.Errorf("printCoverAgain wrote %q, want %q", out.String(), want)
	}
}
