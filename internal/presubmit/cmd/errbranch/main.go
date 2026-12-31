// Command errbranch fails a branch that adds an error return no unit test
// drives, one of `make presubmit`'s checks. The Makefile hands it
// the branch's own diff against PRESUBMIT_BASE and the cover profile `go test`
// wrote for the packages the branch changed; internal/presubmit judges them,
// so a polecat learns of the untested failure path in its own presubmit rather
// than from om at landing.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/build"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/presubmit"
)

func main() {
	base := flag.String("base", "origin/main", "ref the branch is compared against")
	cover := flag.String("cover", "", "go test cover profile of the changed packages")
	stream := flag.String("stream", "", "go test -json stream: judge only the packages that passed in it")
	flag.Parse()
	if *cover == "" {
		failf("errbranch: -cover names the profile of the changed packages' tests")
	}
	profile, err := os.Open(*cover)
	if err != nil {
		failf("errbranch: %v", err)
	}
	defer profile.Close()

	// The prefixes are pinned: diff.noprefix or diff.mnemonicPrefix in the operator's config would
	// otherwise change the paths the check reads.
	diff := exec.Command("git", "-c", "core.quotePath=false",
		"diff", "--no-color", "--no-ext-diff", "--unified=0", "--src-prefix=a/", "--dst-prefix=b/", "--end-of-options", *base+"...HEAD")
	diff.Stderr = os.Stderr
	out, err := diff.Output()
	if err != nil {
		failf("errbranch: git diff %s...HEAD failed: %v", *base, err)
	}

	module, err := modulePath(goListModule)
	if err != nil {
		failf("errbranch: %v", err)
	}
	nested, excluded := nestedModuleIn("."), buildExcludedIn(".", &build.Default)
	res, err := judge(bytes.NewReader(out), profile, module, *stream, nested, excluded)
	if err != nil {
		failf("errbranch: %v", err)
	}
	repErr := report(os.Stderr, res)
	if *stream == "" {
		printCoverAgain(os.Stderr, *cover, out, module, os.ReadFile, nested, excluded)
	}
	if repErr != nil {
		failf("%v", repErr)
	}
}

// printCoverAgain reopens the cover profile and writes the would-judge sites to w; print only.
func printCoverAgain(w io.Writer, coverPath string, diff []byte, module string, read func(path string) ([]byte, error), nested, excluded func(path string) bool) {
	profile, err := os.Open(coverPath)
	if err != nil {
		fmt.Fprintf(w, "errbranch: return call(...) sites not listed: %v\n", err)
		return
	}
	defer profile.Close()
	printCallSites(w, bytes.NewReader(diff), profile, module, read, nested, excluded)
}

// printCallSites writes the added return call(...) sites CallReturns would judge to w; print only.
func printCallSites(w io.Writer, diff, cover io.Reader, module string, read func(path string) ([]byte, error), nested, excluded func(path string) bool) {
	sites, err := presubmit.CallReturns(diff, cover, module, read, nested, excluded)
	if err != nil {
		fmt.Fprintf(w, "errbranch: return call(...) sites not listed: %v\n", err)
		return
	}
	notDriven := 0
	for _, site := range sites {
		if !site.Driven {
			notDriven++
		}
	}
	fmt.Fprintf(w, "errbranch: would judge %d added return call(...) site(s), %d not driven (print only)\n", len(sites), notDriven)
	for _, site := range sites {
		state := "not driven"
		if site.Driven {
			state = "driven"
		}
		fmt.Fprintf(w, "%s:%d: would judge %s: %s\n", site.Path, site.Line, state, site.Text)
	}
}

// judge runs the check. With streamPath set, only the packages with a package-level pass in that
// go test -json stream are judged: a package without a pass has its returns filed in NotPassed.
func judge(diff, profile io.Reader, module, streamPath string, nested, excluded func(path string) bool) (presubmit.Result, error) {
	notPassed := func(string) bool { return false }
	if streamPath != "" {
		f, err := os.Open(streamPath)
		if err != nil {
			return presubmit.Result{}, err
		}
		defer f.Close()
		passed, err := passedPackages(f)
		if err == nil {
			profile, notPassed, err = keepPassed(profile, passed, module)
		}
		if err != nil {
			return presubmit.Result{}, err
		}
	}
	res, err := presubmit.UntestedErrorBranches(diff, profile, module, nested, excluded)
	if err != nil {
		return res, err
	}
	return fileNotPassed(res, notPassed), nil
}

// fileNotPassed moves each unjudged return in a package that did not pass into NotPassed, keeping order.
// A file the build constraints exclude never reaches here: it is already in Excluded.
func fileNotPassed(res presubmit.Result, notPassed func(path string) bool) presubmit.Result {
	var unjudged []presubmit.Finding
	for _, f := range res.Unjudged {
		if notPassed(f.Path) {
			res.NotPassed = append(res.NotPassed, f)
		} else {
			unjudged = append(unjudged, f)
		}
	}
	res.Unjudged = unjudged
	return res
}

// passedPackages returns the packages with a package-level pass: a cached pass counts, and a test
// that passed under a failed package does not. A line that is not JSON, or no events, is an error.
func passedPackages(r io.Reader) (map[string]bool, error) {
	passed, dec, events := map[string]bool{}, json.NewDecoder(r), 0
	for {
		var ev struct{ Action, Package, Test string }
		err := dec.Decode(&ev)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("go test -json stream: %w", err)
		}
		events++
		if ev.Action == "pass" && ev.Test == "" {
			passed[ev.Package] = true
		}
	}
	if events == 0 {
		return nil, fmt.Errorf("go test -json stream holds no events")
	}
	return passed, nil
}

// keepPassed drops the cover blocks of the packages that did not pass, and returns the rest with the
// predicate that names their files. A profile names a file by its import path.
func keepPassed(profile io.Reader, passed map[string]bool, module string) (io.Reader, func(string) bool, error) {
	data, err := io.ReadAll(profile)
	if err != nil {
		return nil, nil, err
	}
	var kept strings.Builder
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if name, _, ok := strings.Cut(line, ":"); ok && name != "mode" && !passed[pathDir(name)] {
			continue
		}
		kept.WriteString(line)
	}
	return strings.NewReader(kept.String()), func(p string) bool { return !passed[pathDir(module+"/"+p)] }, nil
}

// report writes what the check judged, on every run, so a check that could see nothing reads as
// that and not as a clean branch, then each finding. It returns an error when there is a finding.
func report(w io.Writer, res presubmit.Result) error {
	fmt.Fprintf(w, "errbranch: judged %d of %d added error returns in Go sources (%d unjudged, %d in quoted paths, not read)\n",
		res.Judged, res.Added, len(res.Unjudged), res.Quoted)
	for _, f := range res.Excluded {
		fmt.Fprintf(w, "%s:%d: excluded by build constraints on this platform, not judged: %s\n", f.Path, f.Line, f.Text)
	}
	for _, f := range res.Unjudged {
		fmt.Fprintf(w, "%s:%d: added error return in a file the cover profile does not name: %s\n", f.Path, f.Line, f.Text)
	}
	for _, f := range res.NotPassed {
		fmt.Fprintf(w, "%s:%d: package did not pass, not judged: %s\n", f.Path, f.Line, f.Text)
	}
	for _, f := range res.Findings {
		fmt.Fprintf(w, "%s:%d: added error branch no test drives: %s\n", f.Path, f.Line, f.Text)
	}
	if len(res.Unjudged) > 0 {
		return fmt.Errorf("errbranch: %d added error return(s) in files the cover profile does not name; they were not checked", len(res.Unjudged))
	}
	if res.Added > 0 && res.Judged == 0 && len(res.NotPassed) > 0 {
		return fmt.Errorf("errbranch: judged none of the %d added error returns: %d are in packages that did not pass their tests", res.Added, len(res.NotPassed))
	}
	if res.Added > 0 && res.Judged == 0 {
		return fmt.Errorf("errbranch: judged none of the %d added error returns: the cover profile names none of their files, so nothing was checked", res.Added)
	}
	if len(res.Findings) > 0 {
		return fmt.Errorf("errbranch: %d added error branch no test drives; add a unit test that takes the failure path", len(res.Findings))
	}
	return nil
}

// nestedModuleIn returns the predicate that reports whether a path lies under a directory of its own
// module (a go.mod below root). The root cover profile does not name those files, so the check leaves
// them to their module's own test step (ACCEPTED-RISK (a) on gt-b9j3o.5).
func nestedModuleIn(root string) func(path string) bool {
	return func(path string) bool {
		for dir := pathDir(path); dir != "." && dir != "/" && dir != ""; dir = pathDir(dir) {
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(dir), "go.mod")); err == nil {
				return true
			}
		}
		return false
	}
}

// buildExcludedIn returns the predicate that reports whether the build constraints of ctx (GOOS,
// GOARCH, build tags, //go:build lines) exclude a file of root: a file no build on this platform
// compiles can never be in the profile, so it is reported rather than failed.
func buildExcludedIn(root string, ctx *build.Context) func(path string) bool {
	return func(p string) bool {
		dir := filepath.Join(root, filepath.FromSlash(pathDir(p)))
		ok, err := ctx.MatchFile(dir, filepath.Base(filepath.FromSlash(p)))
		return err == nil && !ok
	}
}

func pathDir(p string) string { return filepath.ToSlash(filepath.Dir(filepath.FromSlash(p))) }

// modulePath is the module the profile names files by, read from the module itself. run is the
// go list call; main passes the real one, and a test passes its own.
func modulePath(run func() ([]byte, error)) (string, error) {
	out, err := run()
	if err != nil {
		return "", fmt.Errorf("go list -m: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// goListModule runs go list -m in the working directory.
func goListModule() ([]byte, error) {
	return exec.Command("go", "list", "-m").Output()
}

func failf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
