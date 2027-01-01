package tiersweep

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// TierBudget names the unit tier's fast-tier wall time-budget check.
const TierBudget = "budget"

// BudgetLogName is the file the budget check's output is kept in, in the log
// directory beside the run's other logs.
const BudgetLogName = "budget.log"

// budgetArgv is the command Budget runs. -count=1 is passed to go test because
// a cached package runs no binary and has no wall time to judge.
var budgetArgv = []string{"go", "run", "./internal/testpolicy/cmd/budget", "-fast-tier", "-strict-wall", "-cpu-lines", "--", "-count=1", "-timeout", "20m", "./..."}

// Budget runs the unit tier's time-budget check and returns its summary line
// and whether the tier is RED. Every line the command prints reaches the
// sweep's stderr and BudgetLogName in the log directory, since the daemon reads
// its BUDGET and TIER: lines from the job log. GT_TEST_DOCKER=0 is appended
// last so the child sees it.
func (s *Sweep) Budget() (line string, red bool) {
	start := s.Now()
	out := s.Stderr
	logPath := filepath.Join(s.Opts.LogDir, BudgetLogName)
	if err := os.MkdirAll(s.Opts.LogDir, 0o755); err != nil {
		fmt.Fprintf(s.Stderr, "%s: budget: create log directory for %s: %v; writing to stderr only\n", Name, logPath, err)
	} else if f, err := os.Create(logPath); err != nil {
		fmt.Fprintf(s.Stderr, "%s: budget: create log %s: %v; writing to stderr only\n", Name, logPath, err)
	} else {
		defer f.Close()
		out = io.MultiWriter(s.Stderr, f)
	}
	env := append(s.exportEnv(s.Opts.Tested, s.Opts.SkipList), "GT_TEST_DOCKER=0")
	code := s.Exec(".", env, budgetArgv, out)
	passed, failed := 1, 0
	if code != 0 {
		passed, failed = 0, 1
	}
	return Summary(TierBudget, s.Opts.LogDir, passed, failed, 0, "", int(s.Now().Sub(start)/time.Second))
}
