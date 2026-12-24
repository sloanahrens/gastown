package daemon

// hm_sync holds the run seam the hm sync health check reads `hm status` through
// (hm_sync_alert.go). The hm-sync plugin runs the sync itself.

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
)

// hmSyncSeams are the health check's run seam, replaceable in tests through
// Daemon.hmSync.
type hmSyncSeams struct {
	// run runs the program; nil is hmSyncRun.
	run func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// hmSyncSeamsOf returns d's run seam with its production behavior when unset.
func (d *Daemon) hmSyncSeamsOf() hmSyncSeams {
	s := d.hmSync
	if s.run == nil {
		s.run = d.hmSyncRun
	}
	return s
}

// hmSyncRun runs one hm command through the daemon's exec seam, so the unit
// tier never launches the program. It returns the program's stdout even when
// the run fails: `hm status --json` prints its report and then exits 1 while a
// source is unhealthy, and the caller reads that report. A failure's error
// carries the program's exit status, never its output: hm prints the repository
// it indexed, which an error line has no use for.
func (d *Daemon) hmSyncRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: the program is hm, the fixed command from hmSyncCommand, never a shell
	stdout, _, err := d.runCmd(cmd)
	if err != nil {
		return stdout, fmt.Errorf("%s: %w", name, err)
	}
	return stdout, nil
}

// hmSyncCommand returns the program the health check runs: hm.
func hmSyncCommand() string {
	return "hm"
}

// runExitStatus names the exit status of a patrol's child process, which is
// what its summary line reports alongside the duration. ExitCode reports -1 for
// a command that never exited on its own — one the run timeout killed, or one a
// shutdown stopped — and that is a killed run, not a status of -1.
func runExitStatus(err error) string {
	if err == nil {
		return "exit 0"
	}
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) {
		if code := exit.ExitCode(); code >= 0 {
			return fmt.Sprintf("exit %d", code)
		}
		return "killed"
	}
	return "no exit status"
}
