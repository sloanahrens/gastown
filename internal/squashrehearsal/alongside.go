package squashrehearsal

import "context"

// alongside starts loop in the background, calls run, then closes stop and
// waits for the loop, returning run's error. stop closes even if run panics.
func alongside(ctx context.Context, run func(context.Context) error, loop func(stop <-chan struct{})) error {
	stop, returned := make(chan struct{}), make(chan struct{})
	go func() { defer close(returned); loop(stop) }()
	defer func() { close(stop); <-returned }()
	return run(ctx)
}
