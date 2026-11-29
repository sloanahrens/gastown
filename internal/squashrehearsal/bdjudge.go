package squashrehearsal

import (
	"context"
	"errors"
	"fmt"
)

// CheckTraffic judges a traffic result: lost names each write verify rejects,
// and err joins every failed call, a run nothing happened during, a run with no
// writes and every lost write.
func CheckTraffic(ctx context.Context, tr TrafficResult, verify func(context.Context, BDWrite) error) (lost []string, err error) {
	var problems []error
	for _, failure := range tr.Failures {
		problems = append(problems, errors.New(failure))
	}
	if tr.During == 0 {
		problems = append(problems, errors.New("no bd round ran during the squash, so nothing was checked"))
	}
	if len(tr.Writes) == 0 {
		problems = append(problems, errors.New("no bd write survived the run to be verified"))
	}
	for _, write := range tr.Writes {
		if verr := verify(ctx, write); verr != nil {
			lost = append(lost, fmt.Sprintf("%s: %v", write.ID, verr))
			problems = append(problems, fmt.Errorf("lost write %s: %w", write.ID, verr))
		}
	}
	return lost, errors.Join(problems...)
}
