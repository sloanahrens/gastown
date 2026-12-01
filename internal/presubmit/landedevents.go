package presubmit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// landedActionResult maps the go test -json action of a test event to its outcome.
var landedActionResult = map[string]string{"pass": "PASS", "skip": "SKIP", "fail": "FAIL"}

// LandedEvents returns each selected top-level test's outcome from one package's
// go test -json stream, in the selected order (gt-ru4pkn). A test with no pass, skip
// or fail event, or with a fail event anywhere, is FAIL. An unreadable stream is an
// error, and every selected test is FAIL beside it.
func LandedEvents(stream io.Reader, pkgDir string, selected []string) ([]LandedOutcome, error) {
	data, err := io.ReadAll(stream)
	if err != nil {
		data = nil
	}
	results := map[string]string{}
	for _, line := range bytes.Split(data, []byte("\n")) {
		var ev testEvent
		if json.Unmarshal(line, &ev) != nil || ev.Test == "" || strings.Contains(ev.Test, "/") {
			continue
		}
		result, ok := landedActionResult[ev.Action]
		if !ok || results[ev.Test] == "FAIL" {
			continue
		}
		results[ev.Test] = result
	}
	outcomes := make([]LandedOutcome, 0, len(selected))
	for _, name := range selected {
		result, ok := results[name]
		if !ok {
			result = "FAIL"
		}
		outcomes = append(outcomes, LandedOutcome{result, pkgDir, name})
	}
	if err != nil {
		return outcomes, fmt.Errorf("read go test -json stream: %w", err)
	}
	return outcomes, nil
}
