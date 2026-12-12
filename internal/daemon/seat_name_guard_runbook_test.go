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
		name    string
		phrases []string // the row holds when any one of these is in the section
		present bool
	}{
		{"heading kept", []string{heading}, true},
		{"PV read by spec.volumeName", []string{"spec.volumeName"}, true},
		{"empty PV stops", []string{`[ -n "$PV" ]`}, true},
		{"D built from PV", []string{"${PV}_openshell_openshell-data-openshell-0"}, true},
		{"old literal path absent", []string{"/var/local-path-provisioner/pvc-"}, false},
		{"first check accepts the CR", []string{"NotFound, or the CR that branch describes"}, true},
		{"old step 1 STOP absent", []string{"a CR, PVC or pod"}, false},
		{"step 1 STOP names pod and bound PVC", []string{"a pod or a bound PVC"}, true},
		{"branch heading", []string{"### When the Sandbox CR still exists"}, true},
		{"delete command", []string{"delete sandbox default--"}, true},
		{"PVC wait mode", []string{"WaitForFirstConsumer"}, true},
		{"precondition Pending and unbound", []string{"Pending and unbound"}, true},
		{"precondition no PV", []string{"no PV names it"}, true},
		{"untested note", []string{"Not tested", "untested"}, true},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := false
			for _, p := range tc.phrases {
				got = got || strings.Contains(section, p)
			}
			if got != tc.present {
				t.Errorf("section has any of %q = %v, want %v", tc.phrases, got, tc.present)
			}
		})
	}
}
