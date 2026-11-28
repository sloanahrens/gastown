package tiersweep

import (
	"os"
	"time"
)

// peakInterval is how often a running watch re-reads the container's memory:
// often enough that a package's short spike still shows up in the peak.
const peakInterval = 500 * time.Millisecond

// peakSampler is where a sweep starts a memory-peak watch: nil for a host that
// names no CgroupDir or no Tick, as cgroupSampler is nil without a CgroupDir.
// Each watch it starts has its own ticker, and its stop stops that ticker.
func peakSampler(host Host) func() (stop func() (int64, error)) {
	if host.CgroupDir == "" || host.Tick == nil {
		return nil
	}
	read := host.ReadFile
	if read == nil {
		read = os.ReadFile
	}
	return func() func() (int64, error) {
		tick, stopTick := host.Tick(peakInterval)
		stop := watchPeak(func() (int64, error) { return ReadMemoryUse(read, host.CgroupDir) }, tick)
		return func() (int64, error) { defer stopTick(); return stop() }
	}
}
