package taskmap

import (
	"strings"
	"testing"
)

// TestTownDeployerServeRecordsInDone pins the serve entry (gt-sasreo): a
// handled request is recorded in <state>/done and the inbox file stays where
// the operator wrote it, so the entry names the record and not an inbox move.
func TestTownDeployerServeRecordsInDone(t *testing.T) {
	t.Parallel()
	var e Entry
	var ok bool
	for _, entry := range ByGroup("host") {
		if entry.Path == "town deployer serve" {
			e, ok = entry, true
			break
		}
	}
	if !ok {
		t.Fatal(`ByGroup("host") holds no "town deployer serve" entry`)
	}
	for _, want := range []string{"<state>/done", "inbox file"} {
		if !strings.Contains(e.Use, want) || !strings.Contains(e.Check, want) {
			t.Errorf("Use = %q, Check = %q; want both to name %q", e.Use, e.Check, want)
		}
	}
	for _, want := range []string{"<state>/done/<id>.json", "<answers>/<id>.json", "status line", "without --once or wired steps"} {
		if !strings.Contains(e.Check, want) {
			t.Errorf("Check = %q; want it to name %q", e.Check, want)
		}
	}
	if strings.Contains(e.Check, "leaves --inbox") {
		t.Errorf("Check = %q; it says the request leaves --inbox, but the inbox file stays", e.Check)
	}
}
