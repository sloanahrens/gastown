package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The guard's messages point operators at this section, so its wording is the contract.
func TestRescueRunbookPendingDeleteBranch(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "sandbox-rescue-runbook.md"))
	if err != nil {
		t.Fatalf("read sandbox rescue runbook: %v", err)
	}
	const heading = "## A delete refused as pending\n"
	start := strings.Index(string(raw), heading)
	if start < 0 {
		t.Fatalf("runbook has no %q heading", heading)
	}
	section := string(raw)[start:]
	if end := strings.Index(section[len(heading):], "\n## "); end >= 0 {
		section = section[:len(heading)+end]
	}
	rows := []struct {
		name, phrase string
		present      bool
	}{
		{"heading kept", heading, true},
		{"PV read by spec.volumeName", "spec.volumeName", true},
		{"empty PV stops", "an empty PV is a STOP", true},
		{"D built from PV", "_openshell_openshell-data-openshell-0", true},
		{"D refuses an empty PV", "${PV:?STOP", true},
		{"old literal path absent", "/var/local-path-provisioner/pvc-", false},
		{"old step 1 STOP absent", "a CR, PVC or pod", false},
		{"branch heading", "### When the Sandbox CR still exists", true},
		{"delete command", "delete sandbox default--", true},
		{"precondition", "Pending and unbound", true},
		{"precondition checks the PVC phase", "{.status.phase}|{.spec.volumeName}", true},
		{"precondition checks the PV", "get pv | grep -c workspace-default--", true},
		{"untested note", "Not tested", true},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := strings.Contains(section, tc.phrase); got != tc.present {
				t.Errorf("section contains %q = %v, want %v", tc.phrase, got, tc.present)
			}
		})
	}
}
