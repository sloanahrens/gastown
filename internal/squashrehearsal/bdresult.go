package squashrehearsal

import "fmt"

// TrafficResult is the outcome of the bd rounds: writes, during count, failures.
type TrafficResult struct {
	Writes   []BDWrite
	During   int
	Failures []string
}

// add records round n's write or its number and error text, counting it in
// During when it ran during the run.
func (r *TrafficResult) add(n int, w BDWrite, err error, during bool) {
	if during {
		r.During++
	}
	if err != nil {
		r.Failures = append(r.Failures, fmt.Sprintf("round %d: %v", n, err))
		return
	}
	r.Writes = append(r.Writes, w)
}
