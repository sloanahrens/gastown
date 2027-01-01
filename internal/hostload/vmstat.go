package hostload

import (
	"fmt"
	"strconv"
	"strings"
)

// ParseVMStat reads the Mac's cumulative compressions and decompressions from
// `vm_stat`, refusing a missing line or a count that is not a non-negative integer.
func ParseVMStat(text string) (int64, int64, error) {
	counts := map[string]int64{}
	for _, line := range strings.Split(text, "\n") {
		name, raw, ok := strings.Cut(line, ":")
		name = strings.TrimSpace(name)
		if !ok || (name != "Compressions" && name != "Decompressions") {
			continue
		}
		digits := strings.TrimSuffix(strings.TrimSpace(raw), ".")
		n, err := strconv.ParseInt(digits, 10, 64)
		if digits == "" || strings.Trim(digits, "0123456789") != "" || err != nil {
			return 0, 0, fmt.Errorf("vm_stat %s count is not a non-negative integer", name)
		}
		counts[name] = n
	}
	for _, name := range []string{"Compressions", "Decompressions"} {
		if _, ok := counts[name]; !ok {
			return 0, 0, fmt.Errorf("vm_stat text has no %s line", name)
		}
	}
	return counts["Compressions"], counts["Decompressions"], nil
}
