package squashrehearsal

import "fmt"

// wrapSquash replaces the step named "squash" with its traffic-wrapped form,
// keeps every other step in order, and refuses a plan with no such step.
func wrapSquash(steps []Step, tr Traffic) ([]Step, error) {
	out, found := make([]Step, 0, len(steps)), false
	for _, s := range steps {
		if s.Name == "squash" {
			s, found = WithTraffic(s, tr), true
		}
		out = append(out, s)
	}
	if !found {
		return nil, fmt.Errorf("squashrehearsal: the plan has no step named %q to wrap with bd traffic", "squash")
	}
	return out, nil
}
