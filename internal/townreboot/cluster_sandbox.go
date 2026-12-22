package townreboot

import "strings"

// sandboxGatewayHealthy reports whether `openshell gateway info` output holds a
// line that reads exactly `Status: healthy` once its spaces are trimmed. Each
// line is compared whole: a substring match would also pass `Status: healthy-ish`
// and `xStatus: healthy`, which a gateway in trouble can print (gt-wnqu38).
func sandboxGatewayHealthy(out []byte) bool {
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == "Status: healthy" {
			return true
		}
	}
	return false
}
