package hostprobe

import "time"

// MacTests is the Mac's last test run, published in the mac_tests field of
// probes.json. An empty Commit means no run is recorded.
type MacTests struct {
	Commit   string    `json:"commit"`
	Finished time.Time `json:"finished"`
	Failed   []string  `json:"failed"`
	Skipped  []string  `json:"skipped"`
	Missing  []string  `json:"missing"`
}
