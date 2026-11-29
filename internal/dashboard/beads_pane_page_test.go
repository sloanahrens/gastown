package dashboard

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var pageColumnSectionRE = regexp.MustCompile(`<section\b[^>]*\bdata-fold="([^"]+)"`)

// pageColumnKeys is the fold key of every section in each column of the grid,
// in the order index.html declares them. The read stops at the comment above
// the full-width Landings block, so the Landings and Polecats sections are not
// in either column.
func pageColumnKeys(t *testing.T) (left, right []string) {
	t.Helper()

	page := string(indexHTML)
	end := strings.Index(page, "<!-- Below the grid")
	if end < 0 {
		t.Fatal("index.html has no comment marking the end of the grid")
	}
	cols := strings.Split(page[:end], `<div class="col">`)
	if len(cols) != 3 {
		t.Fatalf("index.html has %d columns, want 2", len(cols)-1)
	}
	keys := func(col string) []string {
		var out []string
		for _, m := range pageColumnSectionRE.FindAllStringSubmatch(col, -1) {
			out = append(out, m[1])
		}
		return out
	}
	return keys(cols[1]), keys(cols[2])
}

// beadsPageColumns is the grid's column order as the operator laid it out
// (gt-70ortp, gt-z8ko31). It is the one place this file pins where a pane sits:
// the Beads tests take the pane above Beads from it instead of restating that
// pair.
func beadsPageColumns() (left, right []string) {
	return []string{"birds", "attention", "events", "activity", "rigs", "jobs", "systemupdates", "beads", "cost"},
		[]string{"news", "machine", "cloud", "forgejo", "om", "jev", "dolt", "mango"}
}

// paneAbove is the key directly before key in panes. It fails the test when
// key is absent or first, so a missing pane cannot pass as a match.
func paneAbove(t *testing.T, panes []string, key string) string {
	t.Helper()

	at := slices.Index(panes, key)
	if at < 1 {
		t.Fatalf("%v has no %s pane after another pane", panes, key)
	}
	return panes[at-1]
}

// The Beads pane sits in the left column directly under System updates, the
// pane that replaced Tier sweeps (gt-70ortp, gt-gfglv0). The check reads the
// embedded markup's column order, not the source text around one id.
func TestBeadsPaneSitsDirectlyUnderSystemUpdates(t *testing.T) {
	t.Parallel()

	left, right := pageColumnKeys(t)
	wantLeft, _ := beadsPageColumns()
	if got, want := paneAbove(t, left, "beads"), paneAbove(t, wantLeft, "beads"); got != want {
		t.Errorf("the pane above beads in the left column is %q, want %s", got, want)
	}
	if slices.Contains(right, "beads") {
		t.Error("the beads pane is also in the right column")
	}
}

// Moving the Beads pane leaves the other panes in their columns and in their
// order: the left column ends with Beads after System updates, and the right
// column holds the same panes it did, without Beads.
func TestOtherPanesKeepTheirColumnsAndOrder(t *testing.T) {
	t.Parallel()

	left, right := pageColumnKeys(t)
	wantLeft, wantRight := beadsPageColumns()
	if !reflect.DeepEqual(left, wantLeft) {
		t.Errorf("the left column holds %v, want %v", left, wantLeft)
	}
	if !reflect.DeepEqual(right, wantRight) {
		t.Errorf("the right column holds %v, want %v", right, wantRight)
	}
}

// The page's sections, as the fake DOM folds them, list Beads directly after
// System updates. The fake DOM lays sections out flat, so this reads document
// order only; TestBeadsPaneSitsDirectlyUnderSystemUpdates checks the column.
func TestBeadsFoldFollowsSystemUpdatesOnThePage(t *testing.T) {
	t.Parallel()

	dom := newPageDOM(t)
	keys := dom.foldKeys(t)
	wantLeft, _ := beadsPageColumns()
	if got, want := paneAbove(t, keys, "beads"), paneAbove(t, wantLeft, "beads"); got != want {
		t.Errorf("the page folds %q directly before beads, want %s", got, want)
	}
}
