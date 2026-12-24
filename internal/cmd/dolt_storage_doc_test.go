package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDoltStorageDocMatchesServedTown pins docs/design/dolt-storage.md to the served town (gt-uwt4jq).
func TestDoltStorageDocMatchesServedTown(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "design", "dolt-storage.md"))
	if err != nil {
		t.Fatalf("read dolt-storage.md: %v", err)
	}
	doc := string(data)
	lower := strings.ToLower(doc)
	t.Run("no retired database names", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"wyvern", "sky"} {
			if strings.Contains(lower, name) {
				t.Errorf("doc names the retired %s database", name)
			}
		}
	})
	t.Run("passwordless connection and Accounts link", func(t *testing.T) {
		t.Parallel()
		if strings.Contains(lower, "no password") {
			t.Error("doc says the connection has no password")
		}
		if !strings.Contains(doc, "(../guides/dolt-container.md#accounts)") {
			t.Error("doc does not link the Accounts section of docs/guides/dolt-container.md")
		}
	})
	t.Run("no nudge advice or mail budget table", func(t *testing.T) {
		t.Parallel()
		if strings.Contains(doc, "Default to `gt nudge`") {
			t.Error("doc says to default to gt nudge")
		}
		if strings.Contains(doc, "Mail budget") {
			t.Error("doc has a mail budget table")
		}
		for _, want := range []string{"gt escalate", "gt ask", "bead comment"} {
			if !strings.Contains(doc, want) {
				t.Errorf("doc does not name %q for reaching the overseer", want)
			}
		}
	})
	t.Run("File Layout marks pid and log local-server only", func(t *testing.T) {
		t.Parallel()
		start := strings.Index(doc, "## File Layout")
		if start < 0 {
			t.Fatal("doc has no File Layout section")
		}
		for _, name := range []string{"dolt.pid", "dolt.log"} {
			line := ""
			for _, candidate := range strings.Split(doc[start:], "\n") {
				if strings.Contains(candidate, name) {
					line = candidate
					break
				}
			}
			if line == "" {
				t.Errorf("File Layout does not list %s", name)
			} else if !strings.Contains(strings.ToLower(line), "local") {
				t.Errorf("File Layout %s line does not say local-server mode only: %q", name, line)
			}
		}
	})
}
