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
		{"PV read from the PVC", "PV=$($KC -n openshell get pvc openshell-data-openshell-0 -o jsonpath='{.spec.volumeName}')", true},
		{"empty PV stops", `: "${PV:?`, true},
		{"D built from PV", "D=/var/local-path-provisioner/${PV}_openshell_openshell-data-openshell-0", true},
		{"old literal path absent", "/var/local-path-provisioner/pvc-49defbc2-a3f2-415c-8042-55697f1c40d7_openshell", false},
		{"old step 1 STOP absent", "or a CR, PVC or pod for `gt-dag`, is a STOP.", false},
		{"step 1 sends a CR to the branch", "A CR for `gt-dag` is not a STOP", true},
		{"branch heading", "### When the Sandbox CR still exists", true},
		{"delete command", "$KC -n openshell delete sandbox default--<name>", true},
		{"precondition PVC", "PVC is Pending and unbound", true},
		{"precondition pod", "no pod holds the name", true},
		{"precondition PV", "no PV names it", true},
		{"untested note", "Not tested: what a restarted gateway does with a CR", true},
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
