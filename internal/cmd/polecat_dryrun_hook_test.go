package cmd

import (
	"bytes"
	"strings"
	"testing"
)

// TestDryRunHookLine pins the Hook line written from the safety check result.
func TestDryRunHookLine(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		result        *SafetyCheckResult
		want, notWant string
	}{
		{"stale hook", &SafetyCheckResult{HookBead: "gt-abc", HookStale: true}, "stale", "has work"},
		{"hook with work", &SafetyCheckResult{HookBead: "gt-xyz"}, "has work", "stale"},
		{"no hook", &SafetyCheckResult{}, "empty", "has work"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			writeDryRunHookLine(&out, tt.result)
			text := out.String()
			for _, want := range []string{"    - Hook: ", tt.want} {
				if !strings.Contains(text, want) {
					t.Errorf("Hook line lacks %q: %q", want, text)
				}
			}
			if strings.Contains(text, tt.notWant) {
				t.Errorf("Hook line prints %q: %q", tt.notWant, text)
			}
			if tt.result.HookBead != "" && !strings.Contains(text, tt.result.HookBead) {
				t.Errorf("Hook line does not name bead %q: %q", tt.result.HookBead, text)
			}
		})
	}
}
