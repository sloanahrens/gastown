package land

import (
	"slices"
	"strings"
)

// gateNoiseLog drops redbase's "passes without the change" rows from the gate
// log the note's excerpt reads, so they neither pick the tail as its source
// nor fill the excerpt; they stay when the gate failed at redbase (gt-ojcu5z).
func gateNoiseLog(log string) string {
	lines := strings.Split(log, "\n")
	for _, line := range lines {
		if strings.HasPrefix(gateLineBody(line), "gate: FAILED at redbase") {
			return log
		}
	}
	kept := lines[:0]
	for _, line := range lines {
		if !strings.HasSuffix(gateLineBody(line), " passes without the change") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// gateNoiseExcerpt drops go test's block header lines from the finished
// excerpt, after failureSpan has used them as block boundaries (gt-ojcu5z).
func gateNoiseExcerpt(excerpt string) string {
	lines := strings.Split(excerpt, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if !slices.ContainsFunc(gateBlockHeaders, func(h string) bool { return strings.HasPrefix(line, h) }) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

var gateBlockHeaders = []string{"=== RUN", "=== PAUSE", "=== CONT", "=== NAME"}

func gateLineBody(line string) string {
	return strings.TrimSuffix(forgejoTimestampRE.ReplaceAllString(line, ""), "\r")
}
