package presubmit

import (
	"errors"
	"fmt"
	"go/token"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// landedMarker starts each outcome line of a landing's integration run.
const landedMarker = "landed-test:"

// LandedOutcome is one test's result: Result is PASS, FAIL or SKIP (gt-jcfpgh).
type LandedOutcome struct{ Result, Package, Test string }

// FormatLandedOutcome returns the line "landed-test: <Result> <Package> <Test>".
func FormatLandedOutcome(o LandedOutcome) string {
	return strings.Join([]string{landedMarker, o.Result, o.Package, o.Test}, " ")
}

// ParseLandedOutcomes returns log's outcome lines in order. A marker counts only
// at the line start or after one timestamp field; elsewhere it is test output.
// A malformed marker line is an error naming its line number, without echoing it.
func ParseLandedOutcomes(log string) ([]LandedOutcome, error) {
	var outcomes []LandedOutcome
	for i, line := range strings.Split(log, "\n") {
		head, rest, _ := strings.Cut(line, " ")
		if _, err := time.Parse(time.RFC3339Nano, head); err == nil {
			head, rest, _ = strings.Cut(rest, " ")
		}
		if head != landedMarker {
			continue
		}
		o, err := parseLandedFields(strings.Fields(rest))
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		outcomes = append(outcomes, o)
	}
	return outcomes, nil
}

// parseLandedFields checks the three fields of a marker line. Errors do not echo them.
func parseLandedFields(f []string) (LandedOutcome, error) {
	switch {
	case len(f) != 3:
		return LandedOutcome{}, errors.New("want exactly 3 fields after the marker")
	case !slices.Contains([]string{"PASS", "FAIL", "SKIP"}, f[0]):
		return LandedOutcome{}, errors.New("outcome is not PASS, FAIL or SKIP")
	case strings.HasPrefix(f[1], "/") || slices.Contains(strings.Split(f[1], "/"), ".."):
		return LandedOutcome{}, errors.New("package dir is absolute or has a .. element")
	case !isLandedTest(f[2]):
		return LandedOutcome{}, errors.New("test name is not a Go Test identifier")
	}
	return LandedOutcome{f[0], f[1], f[2]}, nil
}

// isLandedTest reports whether name is a Go Test identifier, as go test reads one.
func isLandedTest(name string) bool {
	rest, ok := strings.CutPrefix(name, "Test")
	r, _ := utf8.DecodeRuneInString(rest)
	return ok && token.IsIdentifier(name) && !unicode.IsLower(r)
}
