package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// poolTestShowLineAfter is the page line after the one whose first word is
// first, with its runs of spaces folded to one, and "" when no line starts so.
// A count's held line prints under the count's own line, so a test reads the
// pair rather than any held line on the page.
func poolTestShowLineAfter(page, first string) string {
	lines := strings.Split(page, "\n")
	for i, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != first {
			continue
		}
		if i+1 == len(lines) {
			return ""
		}
		return strings.Join(strings.Fields(lines[i+1]), " ")
	}
	return ""
}

// TestPoolShowOverCapNoHeldEntries is gt-kzkixc's page-level half: a count
// reading above its cap while its held list is empty prints
// "held (<scope>): list unavailable" under that count's line, for a seat and
// for the town's total, through the same writeHeldSeats call the page makes for
// each. A seat at its cap keeps its line bare, so the note marks a reading that
// disagrees with itself and not every count on the page. The scope is the
// count's own name: a seat's agent, or "total" (gt-e6i442).
func TestPoolShowOverCapNoHeldEntries(t *testing.T) {
	t.Parallel()
	root := poolTestTown(t, `{"type":"town-settings","version":1,"agents":{"claude-sonnet":{"command":"claude"},"deepseek-flash":{"command":"claude"}},`+
		`"polecat_pool":{"seats":{"claude-sonnet":{"cap":2},"deepseek-flash":{"cap":2}},"max_total":4}}`, "")
	writeTestRigsConfig(t, root, "gastown")
	ts, err := config.LoadOrCreateTownSettings(config.TownSettingsPath(root))
	if err != nil {
		t.Fatal(err)
	}
	// The disagreeing picture the finding names: the counts read above their
	// caps while the held list is empty. specRosterFrom cannot produce it (every
	// counted seat also lands in held), so the page is handed the two reads
	// disagreeing, the way a partial read would leave them, and what the page
	// prints is the only thing measured.
	live := poolShowLive{
		live:  map[string]int{"claude-sonnet": 2, "deepseek-flash": 3},
		total: 5,
		ok:    true,
	}

	var out bytes.Buffer
	if err := runPoolSeatMapShow(&out, root, ts, poolTestNow, live); err != nil {
		t.Fatal(err)
	}
	page := out.String()
	for _, c := range []struct {
		count    string
		wantLine string
		held     bool
	}{
		{"deepseek-flash", "deepseek-flash 3/2 open", true}, // above its cap, no held entries
		{"claude-sonnet", "claude-sonnet 2/2 open", false},  // at its cap, no held line
		{"total", "total 5/4", true},                        // above the total's cap, no held entries
	} {
		if got := poolTestShowLine(page, c.count); got != c.wantLine {
			t.Errorf("%s line = %q, want %q:\n%s", c.count, got, c.wantLine, page)
			continue
		}
		next := poolTestShowLineAfter(page, c.count)
		wantHeld := "held (" + c.count + "): list unavailable"
		if got := next == wantHeld; got != c.held {
			t.Errorf("line after %q = %q; want %q = %v, want %v:\n%s", c.wantLine, next, wantHeld, got, c.held, page)
		}
	}
}
