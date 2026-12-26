package tiersweep

import "time"

// TierBudget names the unit tier's fast-tier wall time-budget check.
const TierBudget = "budget"

// budgetArgv is the command Budget runs. -count=1 is passed to go test because
// a cached package runs no binary and has no wall time to judge.
var budgetArgv = []string{"go", "run", "./internal/testpolicy/cmd/budget", "-fast-tier", "-strict-wall", "--", "-count=1", "-timeout", "20m", "./..."}

// Budget runs the unit tier's time-budget check and returns its summary line
// and whether the tier is RED. Every line the command prints reaches the
// sweep's stderr unchanged, since the daemon reads its BUDGET and TIER: lines
// from the job log. GT_TEST_DOCKER=0 is appended last so the child sees it.
func (s *Sweep) Budget() (line string, red bool) {
	start := s.Now()
	env := append(s.exportEnv(s.Opts.Tested, s.Opts.SkipList), "GT_TEST_DOCKER=0")
	code := s.Exec(".", env, budgetArgv, s.Stderr)
	passed, failed := 1, 0
	if code != 0 {
		passed, failed = 0, 1
	}
	return Summary(TierBudget, s.Opts.LogDir, passed, failed, 0, "", int(s.Now().Sub(start)/time.Second))
}
