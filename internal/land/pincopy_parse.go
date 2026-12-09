package land

import (
	"fmt"
	"regexp"
	"strings"
)

// PinDigests are the two gt-apply build digests a candidate gate prints for the
// landing to copy into a stale pin (gt-3ct2pz).
type PinDigests struct {
	AMD64 string
	ARM64 string
}

// pinDigestsRE is the gate's PIN-DIGESTS line and nothing else: the marker at
// the first character, then each digest as 64 lowercase hex characters (dv-5ca9x).
var pinDigestsRE = regexp.MustCompile(`^PIN-DIGESTS sha256-amd64=([0-9a-f]{64}) sha256-arm64=([0-9a-f]{64})$`)

// ParsePinDigests returns the digests from the gate log's one PIN-DIGESTS line
// and refuses every other log: no such line, more than one, or a line holding
// the marker in any other shape. It ignores the STALE prose lines; the gate's
// own PIN-DIGESTS line is the candidate's statement of the digests to copy.
func ParsePinDigests(log string) (PinDigests, error) {
	var digests PinDigests
	var found int
	for _, line := range strings.Split(log, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if !strings.Contains(line, "PIN-DIGESTS") {
			continue
		}
		if m := pinDigestsRE.FindStringSubmatch(line); m != nil {
			digests = PinDigests{AMD64: m[1], ARM64: m[2]}
			found++
			continue
		}
		return PinDigests{}, fmt.Errorf("malformed PIN-DIGESTS line: %q", line[:min(len(line), 80)])
	}
	switch {
	case found == 0:
		return PinDigests{}, fmt.Errorf("no PIN-DIGESTS line in the gate log")
	case found > 1:
		return PinDigests{}, fmt.Errorf("%d PIN-DIGESTS lines in the gate log; want exactly one", found)
	}
	return digests, nil
}
