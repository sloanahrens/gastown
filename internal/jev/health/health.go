// Package health holds the table of Jev batteries and the patrol config that
// turns them on.
//
// Batteries names each battery, the daemon.patrols key that enables it, the
// caller it spends under and the log file it writes. The gt jev commands build
// Config from the patrol config to tell which batteries are on.
package health

import "github.com/steveyegge/gastown/internal/jev/progress"

// Cadence is how often a battery is expected to write a line.
type Cadence string

const (
	// OnEvent is a battery that writes only when an event it watches happens.
	OnEvent Cadence = "event"
)

// Battery is one battery's identity and expected cadence.
type Battery struct {
	// Name is the battery's name.
	Name string
	// ConfigKey is the daemon.patrols key that turns the battery on.
	ConfigKey string
	// Cadence is how often the battery is expected to write.
	Cadence Cadence
	// Caller is the name the battery spends under in the usage ledger.
	Caller string
	// LogPath is the battery's own log file function, so the reader opens the
	// file the battery writes.
	LogPath func(townRoot string) string
	// CursorPath is the battery's own cursor file function, nil for a battery
	// that keeps no cursor.
	CursorPath func(townRoot string) string
	// IdleReason is why a battery that writes only on an event is expected to
	// stay quiet, "" for a battery expected on a schedule.
	IdleReason string
}

// Batteries is every Jev battery, in name order.
var Batteries = []Battery{
	{
		Name: "progress", ConfigKey: "jev_progress", Cadence: OnEvent,
		Caller: progress.Caller, LogPath: progress.LogPath,
		IdleReason: "only the overrun guard nudging a polecat writes this",
	},
}

// Config is the patrol configuration: which daemon.patrols keys the town
// turned on.
type Config struct {
	// Enabled maps a daemon.patrols key to whether the town turned it on.
	Enabled map[string]bool
}
