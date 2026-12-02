package tiersweep

import (
	"io"
	"strconv"
	"time"
)

// readDockerEvents writes the container engine's events from since to until to
// w and returns the command's exit code. The sweep keeps this record so a test
// container that vanished mid-run can be told from one that only stopped
// answering (gt-5bbmmm).
func readDockerEvents(exec Exec, w io.Writer, since, until time.Time) int {
	argv := []string{
		"docker", "events",
		"--since", strconv.FormatInt(since.Unix(), 10),
		"--until", strconv.FormatInt(until.Unix(), 10),
		"--format", "{{json .}}",
	}
	return exec(".", nil, argv, w)
}
