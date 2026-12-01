package presubmit

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
)

// RunLandedIntegration runs the landed change's integration tests and prints each selected test's
// outcome, returning 0 only when none failed (gt-d4usdc, gt-f8m9jr). Bad flags are 2, a list error is 1.
func RunLandedIntegration(args []string, stdout, stderr io.Writer, list func(base string) ([]RedBasePackage, []string, error), goTest func(args []string, stdout io.Writer) error) int {
	return runLandedRun(args, stdout, stderr, list, goTest, LandedOutput, LandedEvents)
}

// runLandedRun is RunLandedIntegration with the stream readers injected, so a failed read is testable.
func runLandedRun(args []string, stdout, stderr io.Writer, list func(base string) ([]RedBasePackage, []string, error), goTest func(args []string, stdout io.Writer) error, output func(io.Reader) (string, error), events func(io.Reader, string, []string) ([]LandedOutcome, error)) int {
	fs := flag.NewFlagSet("landed", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := fs.String("base", "HEAD^1", "the git ref the landed change is checked against")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *base == "" {
		fmt.Fprintln(stderr, "landed: -base must not be empty")
		return 2
	}
	packages, notRun, err := list(*base)
	if err != nil {
		fmt.Fprintf(stderr, "landed: %v\n", err)
		return 1
	}
	return RunLandedPackages(packages, notRun, stdout, stderr, landedOutcomes(packages, goTest, output, events))
}

// landedOutcomes returns the goTest seam: it prints each package's output, then one outcome line per
// selected test, and errors on a FAIL, a go test, read or write error, or a package not selected (gt-f8m9jr).
func landedOutcomes(packages []RedBasePackage, goTest func([]string, io.Writer) error, output func(io.Reader) (string, error), events func(io.Reader, string, []string) ([]LandedOutcome, error)) func([]string, io.Writer) error {
	byDir := make(map[string]RedBasePackage, len(packages))
	for _, p := range packages {
		args := landedArgs(p)
		byDir[args[len(args)-1]] = p
	}
	return func(args []string, w io.Writer) error {
		dir := args[len(args)-1]
		pkg, ok := byDir[dir]
		if !ok {
			return fmt.Errorf("package %s was not selected by the run", dir)
		}
		var names []string
		for _, t := range pkg.Tests {
			names = append(names, t.Name)
		}
		var capture bytes.Buffer
		runErr := goTest(append([]string{args[0], "-json"}, args[1:]...), &capture)
		text, outErr := output(bytes.NewReader(capture.Bytes()))
		var writeErr error
		emit := func(s string) {
			if s != "" {
				if _, err := io.WriteString(w, s); err != nil && writeErr == nil {
					writeErr = err
				}
			}
		}
		emit(text)
		if runErr != nil && capture.Len() == 0 {
			emit(fmt.Sprintf("landed: go test wrote no output for %s\n", pkg.Dir))
		}
		outcomes, evErr := events(bytes.NewReader(capture.Bytes()), pkg.Dir, names)
		for _, o := range outcomes {
			emit(FormatLandedOutcome(o) + "\n")
		}
		var failErr error
		if slices.ContainsFunc(outcomes, func(o LandedOutcome) bool { return o.Result == "FAIL" }) {
			failErr = errors.New("a selected test FAIL")
		}
		return errors.Join(runErr, outErr, evErr, writeErr, failErr)
	}
}
