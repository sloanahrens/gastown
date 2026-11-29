package hostload

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ParseHalfOpen counts each SYN_SENT tcp row of `netstat -an -p tcp` text by
// its foreign address, as written (gt-rde21e). Text with no line starting
// Proto is refused; other rows, short rows included, are skipped.
func ParseHalfOpen(text string) (map[string]int, error) {
	counts, header := map[string]int{}, false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "Proto") {
			header = true
		}
		f := strings.Fields(line)
		if len(f) >= 6 && strings.HasPrefix(f[0], "tcp") && f[5] == "SYN_SENT" {
			counts[f[4]]++
		}
	}
	if !header {
		return nil, errors.New("netstat text has no Proto header line")
	}
	return counts, nil
}

// HalfOpenLine renders now as RFC3339, the total of counts, then each
// destination as addr*count in address order, or dests=- when there are none.
func HalfOpenLine(now time.Time, counts map[string]int) string {
	total := 0
	var parts []string
	for _, addr := range slices.Sorted(maps.Keys(counts)) {
		total += counts[addr]
		parts = append(parts, addr+"*"+strconv.Itoa(counts[addr]))
	}
	if len(parts) == 0 {
		parts = []string{"-"}
	}
	return fmt.Sprintf("%s half_open=%d dests=%s", now.Format(time.RFC3339), total, strings.Join(parts, ","))
}
