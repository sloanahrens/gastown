package squashrehearsal

import "context"

// prepareBD proves bd reaches the scratch server, then returns its traffic.
func prepareBD(ctx context.Context, c Config, env Env) (Traffic, error) {
	bd, err := openBD(c, env)
	if err != nil {
		return Traffic{}, err
	}
	if err := bd.Prove(ctx, c.Target.Token); err != nil {
		return Traffic{}, err
	}
	return Traffic{Round: bd.Round, Ticks: env.BDTicks, Verify: bd.Verify}, nil
}
