package land

import (
	"regexp"
	"strings"
)

// pytestSummaryRE matches pytest's final summary line, with or without the
// leading "=== " and trailing " ===": a count and failed/error/errors, any
// other counts after a comma, then "in <seconds>s".
var pytestSummaryRE = regexp.MustCompile(`^[= ]*[0-9]+ (?:failed|errors?)(?:,[^=]*)? in [0-9]+(?:\.[0-9]+)?s(?:\s|$)`)

// LogNamesFailedTest reports whether a post-land job log names a failing test:
// a Go "FAIL: " line, pytest's "FAILED <path>::<test>" short-summary line, or
// pytest's final summary line. A line that only mentions the word "failed" in
// test output does not match (gt-xquntg).
func LogNamesFailedTest(log string) bool {
	for _, line := range strings.Split(log, "\n") {
		_, text, found := strings.Cut(line, " ")
		if !found {
			continue
		}
		if strings.Contains(text, "FAIL: ") {
			return true
		}
		if rest, ok := strings.CutPrefix(text, "FAILED "); ok {
			if path, _, cut := strings.Cut(rest, "::"); cut && path != "" && !strings.ContainsAny(path, " \t") {
				return true
			}
		}
		if pytestSummaryRE.MatchString(text) {
			return true
		}
	}
	return false
}

// PostLandInfraSignature reports whether a post-land job log carries the
// runner's own lines for a lost docker daemon: a line whose text after the
// first space (the leading timestamp) begins with a runner lifecycle prefix
// and names the daemon. Test output that only prints the phrase still means a
// check failed, so it does not match (gt-kmwa72).
func PostLandInfraSignature(log string) (reason string, ok bool) {
	const (
		lostReason = "the runner lost its docker daemon (the job log's runner lines say it cannot connect)"
		fetchLogs  = "unable to fetch container logs: "
		runFinally = "Error occurred running finally: "
		noDaemon   = "Cannot connect to the Docker daemon"
	)
	for _, line := range strings.Split(log, "\n") {
		_, text, found := strings.Cut(line, " ")
		if !found || !strings.Contains(text, noDaemon) {
			continue
		}
		if strings.HasPrefix(text, fetchLogs) || strings.HasPrefix(text, runFinally) {
			return lostReason, true
		}
	}
	return "", false
}
