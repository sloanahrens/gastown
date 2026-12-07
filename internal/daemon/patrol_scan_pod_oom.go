package daemon

import (
	"context"
	"os"
	"os/exec"
	"time"

	"github.com/steveyegge/gastown/internal/resourcesampler"
	"github.com/steveyegge/gastown/internal/session"
)

// recordPodOOM writes the seat's end row when session's sandbox pod was
// OOM-killed, and reports whether it wrote one. A gone pod writes and logs
// nothing; a failed read or refused row logs once with the sandbox name (gt-g6dpyl).
func (h *patrolScanHost) recordPodOOM(sessionName string, rec session.SandboxRecord) bool {
	getenv := h.podOOMGetenv
	if getenv == nil {
		getenv = os.Getenv
	}
	argv := []string{"--kubeconfig", diskMaintKubeconfig(h.town(), getenv), "-n", "openshell",
		"get", "pod", "default--" + sessionName, "-o", "json", "--ignore-not-found"}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	run := h.podOOMRun
	if run == nil {
		run = func(args []string) ([]byte, error) {
			return exec.CommandContext(ctx, "kubectl", args...).Output() //nolint:gosec // G204: fixed program and verbs
		}
	}
	out, err := run(argv)
	if err == nil && len(out) > 0 {
		wrote, werr := resourcesampler.RecordPodOOM(h.town(), rec, out)
		if werr == nil {
			return wrote
		}
		err = werr
	}
	if err != nil {
		h.d.logger.Printf("patrol_scan: sandbox %s: pod OOM read: %v", sessionName, err)
	}
	return false
}
