package daemon

import (
	"strings"

	"github.com/steveyegge/gastown/internal/session"
)

// rejectedBranchEnd returns the end deleteHeldSandbox runs for a rejected
// seat's held sandbox: the sandbox goes only while its record still names the
// rejected branch. An empty branch and a record naming another branch both keep
// the sandbox, with a reason naming both branches: a pool seat reuses the
// polecat's name, so the record may be a later seat's whose sandbox is not the
// rejected seat's. Every other answer is endHeldSandboxCopyingOutbox, whose
// refusals stand (gt-5fld0g).
func (h *patrolScanHost) rejectedBranchEnd(branch string) func(caller, name string, rec session.SandboxRecord) string {
	want := strings.TrimSpace(branch)
	return func(caller, name string, rec session.SandboxRecord) string {
		have := strings.TrimSpace(rec.Branch)
		if want == "" || have != want {
			return "branch=" + orMissingText(have) + " rejected_branch=" + orMissingText(want) + ": the sandbox record does not name the rejected branch"
		}
		return h.endHeldSandboxCopyingOutbox(caller, name, rec)
	}
}
