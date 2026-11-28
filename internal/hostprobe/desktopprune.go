package hostprobe

import "time"

// DesktopPrune is when this host last completed the Docker Desktop cleanup,
// published in the desktop_prune field of probes.json.
type DesktopPrune struct {
	// LastGood is the last successful cleanup; zero is not a cleanup at the epoch.
	LastGood time.Time `json:"last_good"`
}
