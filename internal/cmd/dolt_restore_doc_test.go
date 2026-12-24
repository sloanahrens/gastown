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

// TestDoltRestoreDocActsOnABadCopy: section 2 says what a restored count outside
// its backup.json bounds means, section 3 replaces a database only with a night
// that passed section 2, and section 3 stops and starts the gt-dolt container
// with docker, since gt dolt stop and start cannot reach it from the pod (gt-rbvr9v).
func TestDoltRestoreDocActsOnABadCopy(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile(filepath.Join("..", "..", "docs", "dolt-restore.md"))
	if err != nil {
		t.Fatalf("reading docs/dolt-restore.md: %v", err)
	}
	_, rest, _ := strings.Cut(string(body), "## 2. Restore into a scratch directory and check it")
	sec2, rest, _ := strings.Cut(rest, "## 3. Replace a live database (operator only)")
	sec3, _, _ := strings.Cut(rest, "## What the backup does not cover")

	flat2 := strings.Join(strings.Fields(sec2), " ")
	_, afterCounts, ok := strings.Cut(flat2, "lie between the two, inclusive.")
	if !ok {
		t.Fatalf("section 2 has no counts paragraph to follow:\n%s", sec2)
	}
	badCopy, _, _ := strings.Cut(afterCounts, "Check the rows you care about")
	for _, want := range []string{
		"differs from an equal before and after, or falls outside the two, the copy is not good.",
		"Do not use that night in section 3.",
		`gt escalate -s high "Dolt restore check failed: $DB $NIGHT"`,
		"check an older night",
	} {
		if !strings.Contains(badCopy, want) {
			t.Errorf("section 2 has no bad-copy rule after its counts paragraph carrying %q:\n%s", want, sec2)
		}
	}

	_, afterHeading, _ := strings.Cut(sec3, "\n\n")
	firstPara, _, _ := strings.Cut(afterHeading, "\n\n")
	if want := "Replace a database only with a night that passed section 2."; !strings.Contains(strings.Join(strings.Fields(firstPara), " "), want) {
		t.Errorf("section 3's first paragraph does not carry %q:\n%s", want, firstPara)
	}

	stopped, started := false, false
	for _, line := range strings.Split(sec3, "\n") {
		switch line = strings.TrimSpace(line); {
		case strings.HasPrefix(line, "gt dolt stop"), strings.HasPrefix(line, "gt dolt start"):
			t.Errorf("section 3 still runs %q; the server is stopped and started with docker:\n%s", line, sec3)
		case line == "docker stop gt-dolt":
			stopped = true
		case line == "docker start gt-dolt":
			started = true
		}
	}
	if !stopped || !started {
		t.Errorf("section 3 does not run docker stop gt-dolt and docker start gt-dolt:\n%s", sec3)
	}
	flat3 := strings.Join(strings.Fields(sec3), " ")
	for _, want := range []string{
		"`gt dolt stop` and `gt dolt start` are not used", "Mac terminal", "daemon pod",
		"`gt dolt dump`, `docker logs gt-dolt --since 1h`", "gt dolt pause", "gt dolt unpause",
	} {
		if !strings.Contains(flat3, want) {
			t.Errorf("section 3 does not carry %q:\n%s", want, sec3)
		}
	}
}
