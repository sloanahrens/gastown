package daemon

import (
	"context"
	"os"
	"os/exec"
	"time"

	"github.com/steveyegge/gastown/internal/resourcesampler"
	"github.com/steveyegge/gastown/internal/session"
)

// podOOMKey names a kill by its session and the created_at of its record (gt-locdrl).
type podOOMKey struct {
	session   string
	createdAt int64
}

// podOOMReadsPerHost bounds the seat pod reads one patrol host allows; a host is
// built per tick, so this bounds one tick (gt-bn9vu8).
const podOOMReadsPerHost = 3

// allowPodOOMRead reports whether this host may read one more seat pod (gt-bn9vu8).
func (h *patrolScanHost) allowPodOOMRead() bool {
	h.podOOMReads++
	return h.podOOMReads <= podOOMReadsPerHost
}

// recordPodOOM writes the seat's end row when session's sandbox pod was
// OOM-killed, and reports whether it wrote one. A gone pod writes and logs
// nothing; a failed read or refused row logs once with the sandbox name (gt-g6dpyl).
// A written row is logged and remembered by kill, so a later call reads no pod (gt-locdrl).
func (h *patrolScanHost) recordPodOOM(sessionName string, rec session.SandboxRecord) bool {
	key := podOOMKey{session: sessionName, createdAt: rec.CreatedAt.UnixNano()}
	if h.d.podOOMRead[key] {
		return false
	}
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
			if wrote {
				if h.d.podOOMRead == nil {
					h.d.podOOMRead = map[podOOMKey]bool{}
				}
				h.d.podOOMRead[key] = true
				h.d.logger.Printf("patrol_scan: sandbox %s: pod OOM row written for rig %s, polecat %s, bead %s", sessionName, rec.Rig, rec.Polecat, rec.WorkBead)
			}
			return wrote
		}
		err = werr
	}
	if err != nil {
		h.d.logger.Printf("patrol_scan: sandbox %s: pod OOM read: %v", sessionName, err)
	}
	return false
}
