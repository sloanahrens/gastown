package dashboard

import (
	"strings"
	"testing"
)

// The report is model output: the pane's first statement is the push guard, a
// note is the only line drawn, and every cell goes through el(), never markup.
func TestExecutivePageGuardsNoteAndTextCells(t *testing.T) {
	t.Parallel()

	draw := pageFunc(t, "renderExecutive")
	if guard := strings.Index(draw, `if (pushSkip("executive", s)) return;`); guard < 0 || guard > strings.Index(draw, "box.replaceChildren()") {
		t.Errorf("renderExecutive does not start with the push guard (at %d)", guard)
	}
	note := strings.Index(draw, `if (e.note) { box.append(el("div", "badc", "executive: " + e.note)); return; }`)
	if note < 0 || note > strings.Index(draw, `" of $"`) {
		t.Errorf("renderExecutive does not draw a note as the only line (at %d)", note)
	}
	if strings.Contains(draw, "innerHTML") || !strings.Contains(draw, "el(") {
		t.Error("renderExecutive does not write every cell through el() and never innerHTML")
	}
}

// The spend line carries its amber and red thresholds, the held count reads
// its header, and an empty list says none yet.
func TestExecutivePageDrawsSpendThresholdsAndCounts(t *testing.T) {
	t.Parallel()

	draw := pageFunc(t, "renderExecutive")
	for _, want := range []string{
		`" of $"`,
		`pct >= 90 ? "badc" : pct >= 50 ? "warnc" : ""`,
		`"held cards: " + held.length + " · approved " + e.approved + " · rejected " + e.rejected`,
		`"none yet"`,
	} {
		if !strings.Contains(draw, want) {
			t.Errorf("renderExecutive has no %q", want)
		}
	}
}

// The section sits after Cloud, with its panel row and a draw in both render
// lists right after renderCloud.
func TestExecutivePageSitsAfterCloudAndIsWired(t *testing.T) {
	t.Parallel()

	page := string(indexHTML)
	for _, want := range []string{
		`<section data-fold="executive"><h2>Executive <span class="r" id="execnote"></span></h2><div class="body" id="exec"></div></section>`,
		`executive: {sec: "executive", body: ["exec"], read: s => s.executive, draw: s => renderExecutive(s)},`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html has no %q", want)
		}
	}
	if n := strings.Count(page, "renderCloud(state); renderExecutive(state); renderDeploys(state);"); n != 2 {
		t.Errorf("both render lists call renderExecutive after renderCloud: got %d, want 2", n)
	}
}
