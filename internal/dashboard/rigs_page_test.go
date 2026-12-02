package dashboard

import (
	"strings"
	"testing"
)

// The Rigs table says what each rig is doing now: how many of its polecats are
// working, then the work ready and waiting to land. The Seats and the name
// theme columns are gone (gt-3vzrtu).
func TestRigsPaneShowsWorking(t *testing.T) {
	t.Parallel()

	draw := func(t *testing.T, rigs ...any) *pageDOM {
		t.Helper()

		dom := newPageDOM(t)
		dom.call(t, "renderRigs", map[string]any{"rigs": rigs})
		return dom
	}

	t.Run("the five columns and each rig's working count", func(t *testing.T) {
		t.Parallel()

		dom := draw(t,
			map[string]any{"name": "gastown", "working": 2, "ready": 1, "landing": 0},
			map[string]any{"name": "mango", "working": 0, "ready": 0, "landing": 0})

		head := []string{"Rig", "State", "Working", "Ready", "Landing"}
		if got := dom.descend(t, "rigs", 0, 0).Kids; got != len(head) {
			t.Errorf("the table has %d columns, want the five Rig, State, Working, Ready, Landing", got)
		}
		for i, want := range head {
			if got := dom.descend(t, "rigs", 0, 0, i).Text; got != want {
				t.Errorf("column %d reads %q, want %q", i+1, got, want)
			}
		}
		if got, want := dom.descend(t, "rigs", 0, 0, 2).Title, "polecats working in this rig now"; got != want {
			t.Errorf("the Working column's tooltip reads %q, want %q", got, want)
		}

		// Working sits third, between State and Ready: gastown's two working
		// polecats are drawn there, and mango's none as the zero it was read as.
		if got := dom.descend(t, "rigs", 0, 1, 2).Text; got != "2" {
			t.Errorf("gastown's Working cell reads %q, want its two working polecats", got)
		}
		if got := dom.descend(t, "rigs", 0, 2, 2).Text; got != "0" {
			t.Errorf("mango's Working cell reads %q, want the zero it was read as", got)
		}
	})

	t.Run("a missing count is a dash, not zero", func(t *testing.T) {
		t.Parallel()

		// The seat read failed, so this rig carries no working count while the
		// queue read still gave it its ready and landing numbers.
		dom := draw(t, map[string]any{"name": "gastown", "ready": 0, "landing": 0})
		if got := dom.descend(t, "rigs", 0, 1, 2).Text; got != "–" {
			t.Errorf("a missing working count reads %q, want the dash an unread count draws, not a zero", got)
		}
	})
}

// Polecats are shown by their short name, because each rig names its polecats
// from its own theme — except a short name that more than one rig in view
// uses, which without its rig names none of them (gt-yieek).
func TestPolecatNamesAreShortUnlessTwoRigsShareOne(t *testing.T) {
	t.Parallel()

	page := string(indexHTML)
	helper := pageFunc(t, "polecatNames")
	for _, want := range []string{
		"const rigs = new Map();", // short name -> the rigs using it
		`return name && s && s.size > 1 && rig ? rig + "/" + name : (name || "");`,
		`rigOf: name => {`,
	} {
		if !strings.Contains(helper, want) {
			t.Errorf("polecatNames has no %q", want)
		}
	}

	// The whole page names polecats through it: the Work panel's seat rows, and
	// the Landings pane, which hands the table its names.
	for _, pane := range []string{"workSeats", "renderTrend"} {
		if body := pageFunc(t, pane); !strings.Contains(body, "polecatNames(") {
			t.Errorf("%s does not name its polecats through the shared helper", pane)
		}
	}

	// The rig is no longer decided by name one rig at a time: gastown used to
	// go unqualified while every other rig was prefixed.
	if strings.Contains(page, `p.rig === "gastown" ? p.name : p.rig + "/" + p.name`) {
		t.Error("a pane still special-cases one rig when naming a polecat")
	}

	// The short name is what shows; the rig the polecat is in stays on the cell.
	row := pageFunc(t, "workRow")
	if want := `cell("wname", names.label(p.rig, p.name), p.rig + "/" + p.name + landed);`; !strings.Contains(row, want) {
		t.Errorf("a polecat's cell does not carry the full rig/name: %s", want)
	}

	// A queued bead's holder reads in the Landings table's Polecat cell by the
	// same rule: the short name, with the rig only where two rigs in view use
	// that name. Read back as drawn, so the cell is what decides (gt-duuq1).
	dom := newPageDOM(t)
	dom.call(t, "renderTrend", map[string]any{
		"polecats": []any{
			map[string]any{"rig": "gastown", "name": "dag"},
			map[string]any{"rig": "beads", "name": "dag"},
			map[string]any{"rig": "gastown", "name": "nux"},
		},
		"queue": map[string]any{"landing": []any{
			map[string]any{"id": "gt-shared", "rig": "gastown", "assignee": "gastown/polecats/dag"},
			map[string]any{"id": "gt-alone", "rig": "gastown", "assignee": "gastown/polecats/nux"},
		}},
	})

	rows := landingsRows(t, dom)
	if len(rows) != 2 {
		t.Fatalf("the table drew %d rows, want the two queued beads", len(rows))
	}
	if got, title := rows[0].Cells[1].Text, rows[0].Cells[1].Title; got != "gastown/dag" || title != "gastown/dag" {
		t.Errorf("the shared name's Polecat cell reads %q (%q), want the rig named: two rigs use dag", got, title)
	}
	if got, title := rows[1].Cells[1].Text, rows[1].Cells[1].Title; got != "nux" || title != "gastown/nux" {
		t.Errorf("the unshared name's Polecat cell reads %q (%q), want the bare name with the rig in its hover", got, title)
	}
}
