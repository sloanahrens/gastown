package cmd

import (
	"bytes"
	"strings"
	"testing"
)

// TestDryRunHookWiring drives the listing's Hook line: with a stale result and
// an open hooked bead it says stale, not has work, because the line comes from
// the safety check rather than its own bead read (gt-d6tvve).
func TestDryRunHookWiring(t *testing.T) {
	t.Parallel()
	target := dryRunVerdictTarget(t)
	reads, hookedBeadID := dryRunHookReads(t, target)
	result := &SafetyCheckResult{HookBead: hookedBeadID, HookStale: true}

	var out bytes.Buffer
	displayDryRunSafetyCheckTo(&out, target, result, reads)
	text := out.String()
	for _, want := range []string{"    - Hook: ", "stale", hookedBeadID} {
		if !strings.Contains(text, want) {
			t.Errorf("dry-run safety listing lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "has work") {
		t.Errorf("dry-run safety listing prints has work for a stale hook:\n%s", text)
	}
}
