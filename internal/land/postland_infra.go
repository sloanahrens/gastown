package land

import "strings"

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
