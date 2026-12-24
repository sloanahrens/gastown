package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDoltRestoreDocFollowable: docs/dolt-restore.md can be followed on the
// served town, whose Dolt server runs in the gt-dolt container with a password
// on root (gt-0n056j).
func TestDoltRestoreDocFollowable(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile(filepath.Join("..", "..", "docs", "dolt-restore.md"))
	if err != nil {
		t.Fatalf("reading docs/dolt-restore.md: %v", err)
	}
	doc := string(body)
	cut := func(from, to string) string {
		a, b := strings.Index(doc, from), strings.Index(doc, to)
		if a < 0 || b < a {
			t.Fatalf("docs/dolt-restore.md has no %q before %q", from, to)
		}
		return doc[a:b]
	}

	sec2 := cut("## 2. Restore into a scratch directory and check it", "## 3. Replace a live database (operator only)")
	flat2 := strings.Join(strings.Fields(sec2), " ")
	for _, want := range []string{
		"not be older than the server", "\ndolt version\n", "docker exec gt-dolt dolt version",
		"~/gt/.runtime/dolt-restore", `DOLT_ROOT_PATH="$SCRATCH/doltroot"`,
		"dolt config --global --add user.name", "dolt config --global --add user.email",
	} {
		if !strings.Contains(flat2, want) && !strings.Contains(sec2, want) {
			t.Errorf("section 2 does not carry %q:\n%s", want, sec2)
		}
	}
	if strings.Contains(sec2, "mktemp -d -t") {
		t.Errorf("section 2 still creates its scratch directory with mktemp -d -t:\n%s", sec2)
	}
	at := -1
	for _, want := range []string{
		"docker exec gt-dolt dolt version", `export DOLT_ROOT_PATH="$SCRATCH/doltroot"`,
		"dolt config --global --add user.name", "dolt config --global --add user.email",
		"dolt backup restore", `kill "$SERVER_PID"`,
	} {
		next := strings.Index(sec2, want)
		if next < 0 || next <= at {
			t.Errorf("section 2 does not carry %q in order:\n%s", want, sec2)
			continue
		}
		at = next
	}
	if rm := strings.LastIndex(sec2, `rm -rf "$SCRATCH"`); rm < at {
		t.Errorf("section 2 does not remove its scratch directory after stopping the server:\n%s", sec2)
	}

	sec3 := cut("## 3. Replace a live database (operator only)", "## What the backup does not cover")
	flat3 := strings.Join(strings.Fields(sec3), " ")
	if strings.Contains(flat3, `--user root --password ""`) || strings.Contains(flat3, `--user root --password ''`) {
		t.Errorf("section 3 still connects to port 3307 as root with an empty password:\n%s", sec3)
	}
	for _, want := range []string{"gt dolt status", "bd list --limit 1"} {
		if !strings.Contains(flat3, want) {
			t.Errorf("section 3 does not carry %q:\n%s", want, sec3)
		}
	}
	notCovered := cut("## What the backup does not cover", "## Rehearsal")
	if !strings.Contains(notCovered, ".runtime/dolt-container/config.yaml") {
		t.Errorf("the not-covered list does not name .runtime/dolt-container/config.yaml:\n%s", notCovered)
	}
}
