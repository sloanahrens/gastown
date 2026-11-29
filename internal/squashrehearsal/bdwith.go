package squashrehearsal

import "context"

// withBD wraps the plan's squash step in proven bd traffic; refusals pass through.
func withBD(ctx context.Context, c Config, env Env, steps []Step) ([]Step, error) {
	tr, err := prepareBD(ctx, c, env)
	if err != nil {
		return nil, err
	}
	return wrapSquash(steps, tr)
}
