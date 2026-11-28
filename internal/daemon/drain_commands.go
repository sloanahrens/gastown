package daemon

import "github.com/steveyegge/gastown/internal/townflight"

// awaitCommands asks townflight for the listed commands still running in the
// town. It returns their labels and a channel closed once every one of them has
// ended, and logs one line naming each command it will wait for. With none
// running it returns a nil channel and logs nothing, so a drain that selects on
// it never waits. A listing or probe error is logged with its text and also
// gives a nil channel: a shutdown is never blocked by the list. The caller owns
// the time bound.
func (d *Daemon) awaitCommands() (labels []string, done <-chan struct{}) {
	labels, done, err := townflight.Wait(d.config.TownRoot)
	if err != nil {
		d.logger.Printf("draining for shutdown: could not list the commands in flight, so the drain does not wait for them: %v", err)
		return nil, nil
	}
	if len(labels) == 0 {
		return nil, nil
	}
	for _, label := range labels {
		d.logger.Printf("draining for shutdown: waiting for the command %q to end", label)
	}
	return labels, done
}
