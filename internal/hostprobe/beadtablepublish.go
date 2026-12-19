package hostprobe

import "time"

// BeadTablePublish is when this host last completed the publish of the daily
// bead-table.csv to the object store, published in the bead_table_publish field
// of probes.json.
type BeadTablePublish struct {
	// LastGood is the last successful publish; zero is not a publish at the epoch.
	LastGood time.Time `json:"last_good"`
}
