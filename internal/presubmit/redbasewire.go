package presubmit

import (
	"errors"
	"fmt"
	"io"
)

// RedBaseAdapters holds the operations the red-on-base check runs, so a caller supplies the real ones and a test fakes them.
type RedBaseAdapters struct {
	Git    Runner
	Read   FileReader
	Mkdir  RedBaseMkdir
	Write  RedBaseWriter
	GoTest func(dir string, args []string) ([]byte, error)
}

// RedBaseRunCheck runs the red-on-base check over the adapters: the plan from RedBasePlan under base, the tree from RedBaseTree under base and dir, the judge from JudgeRedBaseRuns, and the report and removal from RedBaseCheck, whose result and error it returns unchanged. A nil adapter field is an error naming the field, returned before any adapter is called, so a check wired with a missing operation never runs half a pass.
func RedBaseRunCheck(a RedBaseAdapters, base, dir string, out io.Writer) (bool, error) {
	if err := a.checkWired(); err != nil {
		return false, err
	}
	return RedBaseCheck(
		func() (RedBasePlanResult, error) { return RedBasePlan(a.Git, a.Read, base) },
		func(files []string) (string, func() error, error) {
			return RedBaseTree(a.Git, a.Read, a.Mkdir, a.Write, base, dir, files)
		},
		func(plan RedBasePlanResult, tree string) ([]RedBaseFinding, int, error) {
			return JudgeRedBaseRuns(plan, tree, logHangs(a.GoTest, out))
		},
		out,
	)
}

// logHangs wraps goTest so that a run whose output says the test binary timed out writes one "hung on base" line to w, naming the package from the last go test argument. The output and error come back unchanged: a hang on base is red, and the judge reads it as red from the failed package. A failed write is returned as the run's error, so a log that cannot be written is not read as a clean run (gt-8clymx).
func logHangs(goTest func(dir string, args []string) ([]byte, error), w io.Writer) func(dir string, args []string) ([]byte, error) {
	return func(dir string, args []string) ([]byte, error) {
		out, err := goTest(dir, args)
		if !RedBaseRan(out).TimedOut {
			return out, err
		}
		if _, werr := fmt.Fprintf(w, "redbase: package %s hung on base: go test timed out after %s; its new tests count as red\n", args[len(args)-1], redBaseTestTimeout); werr != nil {
			return nil, werr
		}
		return out, err
	}
}

// checkWired returns an error naming the first nil adapter field, so RedBaseRunCheck refuses an unwired RedBaseAdapters rather than call a nil function.
func (a RedBaseAdapters) checkWired() error {
	switch {
	case a.Git == nil:
		return errors.New("red-base adapters: nil Git")
	case a.Read == nil:
		return errors.New("red-base adapters: nil Read")
	case a.Mkdir == nil:
		return errors.New("red-base adapters: nil Mkdir")
	case a.Write == nil:
		return errors.New("red-base adapters: nil Write")
	case a.GoTest == nil:
		return errors.New("red-base adapters: nil GoTest")
	}
	return nil
}
