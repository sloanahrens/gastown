package tiersweep

import (
	"regexp"
	"strings"
	"time"
)

// BudgetOver is one over-budget line of a budget run's log. Kind is "cpu",
// "unmeasured" or "wall"; Firm is true only for an enforced CPU overrun;
// Seconds is the user CPU or wall time named. ParseBudgetOvers leaves Confirmed
// false, reading one log.
type BudgetOver struct {
	Package   string  `json:"package"`
	Kind      string  `json:"kind"`
	Firm      bool    `json:"firm"`
	Confirmed bool    `json:"confirmed"`
	Seconds   float64 `json:"seconds"`
}

// BudgetRecord is a budget run's log read: when and what it tested, its
// over-budget lines, and the text of any part that could not be read.
type BudgetRecord struct {
	At         time.Time    `json:"at"`
	SHA        string       `json:"sha"`
	Over       []BudgetOver `json:"over"`
	Unreadable string       `json:"unreadable"`
}

// budgetLines are the over-budget line shapes internal/testpolicy/cmd/budget
// prints: reportOver's enforced and reported-only CPU lines and unmeasured
// line, and checkFastTier's wall line. Each is anchored at column 0, so an
// indented line under an "over budget (tracked" header is not read.
var budgetLines = []struct {
	re   *regexp.Regexp
	kind string
	firm bool
}{
	{regexp.MustCompile(`^BUDGET: (\S+) used (\S+) user CPU`), "cpu", true},
	{regexp.MustCompile(`^BUDGET \(reported only, .*\): (\S+) used (\S+) user CPU`), "cpu", false},
	{regexp.MustCompile(`^BUDGET: (\S+) passed but its CPU time was not recorded \(wall (\S+)\)`), "unmeasured", false},
	{regexp.MustCompile(`^TIER: (\S+) took (\S+) of wall time`), "wall", false},
}

// ParseBudgetOvers reads the over-budget lines of a budget run's log. A line
// whose duration does not parse is skipped: the signature has no error return.
func ParseBudgetOvers(log string) []BudgetOver {
	var out []BudgetOver
	for _, line := range strings.Split(log, "\n") {
		for _, p := range budgetLines {
			m := p.re.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			if d, err := time.ParseDuration(m[2]); err == nil {
				out = append(out, BudgetOver{Package: m[1], Kind: p.kind, Firm: p.firm, Seconds: d.Seconds()})
			}
			break
		}
	}
	return out
}
