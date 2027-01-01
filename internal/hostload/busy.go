package hostload

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// busyCount is how many of the largest commands BusyLine names.
const busyCount = 15

// BusyLine renders `ps -axo pcpu=,comm=` output as now's time, the cores all
// processes used, then the busiest commands, each summed by base name.
func BusyLine(now time.Time, text string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", errors.New("ps busy text is empty")
	}
	var total float64
	sums := map[string]float64{}
	for i, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		pct, name, err := parseBusy(line)
		if err != nil {
			return "", fmt.Errorf("ps busy line %d: %w", i+1, err)
		}
		total += pct
		sums[name] += pct
	}
	if math.IsInf(total, 0) {
		return "", errors.New("ps busy: cpu sum is not finite")
	}
	names := make([]string, 0, len(sums))
	for name := range sums {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if sums[names[i]] != sums[names[j]] {
			return sums[names[i]] > sums[names[j]]
		}
		return names[i] < names[j]
	})
	parts := []string{now.Format(time.RFC3339), "cores=" + coreText(total)}
	for _, name := range names[:min(len(names), busyCount)] {
		if sec := coreText(sums[name]); sec != "0.00" {
			parts = append(parts, name+"="+sec)
		}
	}
	return strings.Join(parts, " "), nil
}

// parseBusy reads one ps line's percentage and command, keeping the command's
// inner spaces, and returns the percentage with the command's base name.
func parseBusy(line string) (float64, string, error) {
	t := strings.TrimLeft(line, " \t")
	i := strings.IndexAny(t, " \t")
	if i < 0 || strings.TrimSpace(t[i:]) == "" {
		return 0, "", errors.New("line has no command")
	}
	pct, err := strconv.ParseFloat(t[:i], 64)
	if err != nil || math.IsNaN(pct) || math.IsInf(pct, 0) || pct < 0 {
		return 0, "", errors.New("percentage is not a finite number of at least 0")
	}
	return pct, strings.ReplaceAll(filepath.Base(strings.TrimSpace(t[i:])), " ", "_"), nil
}

// coreText renders a percentage sum as cores with two decimals.
func coreText(pct float64) string {
	return strconv.FormatFloat(pct/100, 'f', 2, 64)
}
