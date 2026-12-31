package cmd

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/tmux"
)

// sessionBackendForAgent picks the session backend for a polecat slung on
// agent: the openshell backend of the seat named agent in polecat_pool.seats,
// with its sandbox profile. A polecat session starts only on an openshell
// seat, so no settings, an empty agent, an agent no seat carries, and a seat
// on tmux or an empty backend are errors. host is the process's tmux client.
func sessionBackendForAgent(ts *config.TownSettings, townRoot, agent string, host *tmux.Tmux) (session.Backend, error) {
	return sessionBackendForAgentWith(session.Resolve, ts, townRoot, agent, host)
}

// backendResolver is session.Resolve's shape, injected by tests.
type backendResolver func(seat, backend string, p session.Profile, townRoot string, host *tmux.Tmux) (session.Backend, error)

func sessionBackendForAgentWith(resolve backendResolver, ts *config.TownSettings, townRoot, agent string, host *tmux.Tmux) (session.Backend, error) {
	seat, err := openShellSeat(ts, agent)
	if err != nil {
		return nil, err
	}
	cp := ts.Sandboxes[seat.Sandbox].WithDefaults()
	p := session.Profile{
		Name:                 seat.Sandbox,
		Gateway:              cp.Gateway,
		Image:                cp.Image,
		Policy:               cp.Policy,
		Providers:            append([]string(nil), cp.Providers...),
		CPU:                  cp.CPU,
		Memory:               cp.Memory,
		ControlPlaneHost:     cp.ControlPlaneHost,
		ForgejoHost:          cp.ForgejoHost,
		ForgejoPerSeat:       cp.ForgejoPerSeat,
		CacheVolume:          cp.CacheVolume,
		Driver:               cp.Driver,
		KubernetesCacheClaim: cp.KubernetesCacheClaim,
		EndedHoldSeconds:     cp.EndedHold(),
		NodeSelector:         cp.NodeSelector,
		Tolerations:          cp.Tolerations,
		PriorityClass:        cp.PriorityClass,
		RuntimeClass:         cp.RuntimeClass,
		Requests:             cp.Requests,
		Limits:               cp.Limits,
	}
	return resolve(seat.Agent, seat.Backend, p, townRoot, host)
}

// openShellSeat is the seat agent runs on, which must be an openshell seat: no
// settings, an empty agent, no seat for agent or a seat on another backend is refused.
func openShellSeat(ts *config.TownSettings, agent string) (config.Seat, error) {
	if ts == nil || agent == "" {
		return config.Seat{}, noOpenShellSeatError(agent)
	}
	seats, err := config.Seats(ts, nil)
	if err != nil {
		return config.Seat{}, fmt.Errorf("reading polecat_pool.seats: %w", err)
	}
	for _, seat := range seats {
		if seat.Agent != agent {
			continue
		}
		if seat.Backend != config.BackendOpenShell {
			return config.Seat{}, noOpenShellSeatError(agent)
		}
		return seat, nil
	}
	return config.Seat{}, noOpenShellSeatError(agent)
}

// admitSpawnAgent refuses a spawn for agent with no openshell seat, before anything is created.
func admitSpawnAgent(townRoot, agent string) error {
	ts, err := config.LoadOrCreateTownSettings(config.TownSettingsPath(townRoot))
	if err != nil {
		return fmt.Errorf("loading town settings to admit agent %q: %w", agent, err)
	}
	_, err = openShellSeat(ts, agent)
	return err
}

// noOpenShellSeatError refuses agent; an empty agent reads as "".
func noOpenShellSeatError(agent string) error {
	return fmt.Errorf("agent %q has no openshell seat in polecat_pool.seats: a polecat session starts only on one", agent)
}
