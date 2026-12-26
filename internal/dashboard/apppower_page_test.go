package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
)

// The app power line is drawn inside the Cloud panel, above the patrol's
// findings and whatever the patrol's own state is: an app that is off is news
// even when the patrol has written no report. Off takes the amber and unknown the
// red, so neither reads as on, and the state's words come from the reader's.
func TestCloudPanelDrawsTheAppPowerLine(t *testing.T) {
	t.Parallel()

	draw := pageFunc(t, "renderCloud")
	checks := strings.Index(draw, "drawCloudChecks(box, checks);")
	apps := strings.Index(draw, "drawAppPower(box, c.apps);")
	state := strings.Index(draw, `if (c.state === "missing" || c.state === "error")`)
	if checks < 0 || apps < checks || state < apps {
		t.Errorf("renderCloud draws the app power line out of place (checks %d, apps %d, state return %d)", checks, apps, state)
	}

	power := pageFunc(t, "drawAppPower")
	for _, want := range []string{
		`if (!p) return;`,
		`p.note ? "app power: unknown (" + p.note + ")" : "app power: no apps"`,
		`a.state === "on" ? "" : a.state === "off" ? "warnc" : "badc"`,
		`"since " + age(a.since) + " ago"`,
		`"by " + a.by`,
		`"last: " + [rel.at ? age(rel.at) + " ago" : "", rel.action || "", rel.reason || ""]`,
		`"ledger: " + a.release_note`,
		`"and " + p.more + " more apps"`,
	} {
		if !strings.Contains(power, want) {
			t.Errorf("drawAppPower has no %q", want)
		}
	}

	// The state's words: on, off in the marker's environment (or why it has none),
	// and unknown with its reason, never a bare on for an app the reader could not
	// place.
	state2 := pageFunc(t, "appPowerState")
	for _, want := range []string{
		`if (a.state === "on") return "on";`,
		`"off (" + (a.env || a.note || "unreadable marker") + ")"`,
		`"unknown (" + (a.note || "unreadable") + ")"`,
	} {
		if !strings.Contains(state2, want) {
			t.Errorf("appPowerState has no %q", want)
		}
	}
}

// The markers and ledgers are other accounts' files, so the line writes every
// cell with el() and parses no markup.
func TestAppPowerLineWritesTextNeverMarkup(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"drawAppPower", "appPowerState"} {
		if body := pageFunc(t, name); strings.Contains(body, "innerHTML") {
			t.Errorf("%s sets markup from a marker or ledger", name)
		}
	}
	power := pageFunc(t, "drawAppPower")
	for _, want := range []string{
		`el("span", "apname title", a.app)`,
		`el("span", "aptext", who.join(" · "))`,
		`el("span", "aprel", "last: "`,
	} {
		if !strings.Contains(power, want) {
			t.Errorf("drawAppPower no longer writes a field with el(): %q", want)
		}
	}
	for _, want := range []string{
		`.apow{display:flex;gap:8px;align-items:baseline;flex-wrap:wrap;margin-bottom:2px}`,
		`.aprel{margin-left:auto;color:var(--dim);overflow-wrap:anywhere}`,
	} {
		if !strings.Contains(string(indexHTML), want) {
			t.Errorf("index.html has no %q", want)
		}
	}
}

// Where the off markers are not on this machine, the page names that once,
// dim, above the rows and drops the state cell each row would repeat; a row
// with its own note, and every other case, keeps its state cell.
func TestAppPowerAbsentOffDirDrawsOneLineAndNoRepeatedState(t *testing.T) {
	t.Parallel()

	type cell struct{ Class, Text string }
	type row struct {
		Class, Text string
		Kids        []cell
	}
	draw := func(t *testing.T, p map[string]any) []row {
		t.Helper()
		dom := newPageDOM(t)
		js, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		v, err := dom.vm.RunString(`JSON.stringify((function () {
			var box = document.createElement("div"); drawAppPower(box, ` + string(js) + `);
			return box.children.__arr.map(function (r) { return {Class: r.className, Text: r.textContent, Kids: r.children.__arr.map(function (c) { return {Class: c.className, Text: c.textContent}; })}; });
		})())`)
		if err != nil {
			t.Fatalf("drawAppPower: %v", err)
		}
		var out []row
		if err := json.Unmarshal([]byte(v.String()), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	state := func(r row) string {
		for _, k := range r.Kids {
			if strings.Contains(k.Class, "apstate") {
				return k.Text
			}
		}
		return ""
	}

	rows := draw(t, map[string]any{
		"note": appOffDirNotOnMachine,
		"apps": []map[string]any{
			{"app": "abc", "state": "unknown", "note": appOffDirNotOnMachine},
			{"app": "def", "state": "unknown", "note": appMarkerUnreadable},
		},
	})
	if len(rows) != 3 || rows[0].Class != "empty" || rows[0].Text != "app power: not read ("+appOffDirNotOnMachine+")" {
		t.Fatalf("drawn %+v, want the dim not-read line and two rows", rows)
	}
	if state(rows[1]) != "" || rows[1].Text != "abc" {
		t.Errorf("shared-note row %+v, want the app name and no repeated state cell", rows[1])
	}
	if got := state(rows[2]); got != "unknown ("+appMarkerUnreadable+")" {
		t.Errorf("own-note state cell %q, want unknown (marker unreadable)", got)
	}

	plain := draw(t, map[string]any{"apps": []map[string]any{
		{"app": "onapp", "state": "on"},
		{"app": "unk", "state": "unknown", "note": appMarkerReadFailed},
	}})
	if len(plain) != 2 || state(plain[0]) != "on" || state(plain[1]) != "unknown ("+appMarkerReadFailed+")" {
		t.Errorf("rows with no note drew %+v, want both state cells", plain)
	}
	other := draw(t, map[string]any{
		"note": appOffDirUnreadable,
		"apps": []map[string]any{{"app": "abc", "state": "unknown", "note": appOffDirUnreadable}},
	})
	if len(other) != 1 || state(other[0]) != "unknown ("+appOffDirUnreadable+")" {
		t.Errorf("another line note drew %+v, want the one row and its state cell", other)
	}
}
