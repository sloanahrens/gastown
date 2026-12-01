package presubmit

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// LandedOutput returns the readable text of a `go test -json` stream: each
// event's Output and each line that is not an event, in order, every line
// behind "  | " so ParseLandedOutcomes reads none of it as an outcome;
// an unreadable stream is an error (gt-vyaa6v).
func LandedOutput(stream io.Reader) (string, error) {
	data, err := io.ReadAll(stream)
	if err != nil {
		return "", fmt.Errorf("read go test -json stream: %w", err)
	}
	var lines []string
	if len(data) > 0 {
		lines = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	var b strings.Builder
	for _, line := range lines {
		var ev struct{ Action, Output string }
		if json.Unmarshal([]byte(line), &ev) == nil && ev.Action != "" {
			if ev.Output == "" {
				continue
			}
			line = strings.TrimSuffix(ev.Output, "\n")
		}
		for _, out := range strings.Split(line, "\n") {
			b.WriteString("  | " + out + "\n")
		}
	}
	return b.String(), nil
}
