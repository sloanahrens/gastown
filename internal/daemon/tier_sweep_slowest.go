package daemon

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// tierSweepSlowestPackages is how many slowest packages a tier's line names.
const tierSweepSlowestPackages = 5

// tierSweepSlowestLines names each tier's slowest packages from walls keyed
// "<tier> <package>". It returns one line per tier, in tier-name order: the
// slowest packages first, equal walls in package-name order, walls rounded to
// the second. A key with no space is dropped.
func tierSweepSlowestLines(rig string, walls map[string]int64) []string {
	byTier := make(map[string][]string)
	for key := range walls {
		if tier, _, ok := strings.Cut(key, " "); ok {
			byTier[tier] = append(byTier[tier], key)
		}
	}
	var lines []string
	for _, tier := range slices.Sorted(maps.Keys(byTier)) {
		keys := byTier[tier]
		slices.SortFunc(keys, func(a, b string) int {
			return cmp.Or(cmp.Compare(walls[b], walls[a]), cmp.Compare(a, b))
		})
		var parts []string
		for _, key := range keys[:min(len(keys), tierSweepSlowestPackages)] {
			_, pkg, _ := strings.Cut(key, " ")
			wall := (time.Duration(walls[key]) * time.Millisecond).Round(time.Second)
			parts = append(parts, pkg+" "+wall.String())
		}
		lines = append(lines, fmt.Sprintf("tier_sweep: %s: %s slowest packages: %s", rig, tier, strings.Join(parts, ", ")))
	}
	return lines
}

// tierSweepLogSlowestPackages logs each tier's slowest packages from a run's timings.
// A failed read logs that they are unavailable, unless the file is absent; the file is an instrument, so no verdict changes.
func (d *Daemon) tierSweepLogSlowestPackages(spec sweeprunner.Spec) {
	root := filepath.Dir(filepath.Dir(spec.OutDir))
	data, err := sweeprunner.ReadRunTimings(root, spec.Rig, spec.RunID)
	if err != nil {
		// A run with no timings file, or no run or logs directory, has nothing to report, as an absent stats file is silent in the cache stats (gt-hvs5gd).
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		d.logger.Printf("tier_sweep: %s: slowest packages unavailable: %v", spec.Rig, err)
		return
	}
	for _, line := range tierSweepSlowestLines(spec.Rig, tiersweep.ParseWalls(data)) {
		d.logger.Print(line)
	}
}
