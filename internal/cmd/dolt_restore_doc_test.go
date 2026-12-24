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

// TestDoltRestoreDocStopsAnOlderClient: the guide warns before section 1, stops
// section 2 after its version checks, and puts the Mac's dolt above section 3's
// restore (gt-3f31e8).
func TestDoltRestoreDocStopsAnOlderClient(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile(filepath.Join("..", "..", "docs", "dolt-restore.md"))
	if err != nil {
		t.Fatalf("reading docs/dolt-restore.md: %v", err)
	}
	head, rest, _ := strings.Cut(string(body), "## 1. Pick a night")
	sec2, rest, _ := strings.Cut(rest, "## 3. Replace a live database (operator only)")
	sec3, _, _ := strings.Cut(rest, "## What the backup does not cover")

	flatHead := strings.Join(strings.Fields(head), " ")
	for _, want := range []string{"STOP", "older than the server", "Q83"} {
		if !strings.Contains(flatHead, want) {
			t.Errorf("the warning before section 1 does not carry %q:\n%s", want, head)
		}
	}
	flat2 := strings.Join(strings.Fields(sec2), " ")
	v, stop, next := strings.Index(flat2, "docker exec gt-dolt dolt version"), strings.Index(flat2, "STOP"), strings.Index(flat2, "Restore under")
	if v < 0 || stop < v || next < stop {
		t.Fatalf("section 2 does not say STOP after its version checks and before the restore:\n%s", sec2)
	}
	for _, want := range []string{"older than the server", "Restore nothing", "section 3", "Q83"} {
		if !strings.Contains(flat2[v:next], want) {
			t.Errorf("section 2's STOP does not carry %q:\n%s", want, sec2)
		}
	}

	flat3 := strings.Join(strings.Fields(sec3), " ")
	if !strings.Contains(flat3, "the Mac's own `dolt` writing into `~/gt/.dolt-data`") {
		t.Errorf("section 3 does not say its dolt backup restore is the Mac's own dolt writing into ~/gt/.dolt-data:\n%s", sec3)
	}
	above, _, found := strings.Cut(sec3, "\ndolt backup restore")
	lines := strings.Split(strings.TrimRight(above, " \t\n"), "\n")
	if n := len(lines); !found || n < 2 || strings.TrimSpace(lines[n-2]) != "command -v dolt" || strings.TrimSpace(lines[n-1]) != "dolt version" {
		t.Errorf("section 3 does not put command -v dolt and dolt version directly above its dolt backup restore:\n%s", sec3)
	}
}
