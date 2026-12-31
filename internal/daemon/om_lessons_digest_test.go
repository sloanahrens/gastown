package daemon

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/omlessons"
)

const omLessonsDigestTestWindow = "2026-W48"

// digestSection returns one heading's text from the digest of proposals.
func digestSection(t *testing.T, heading string, proposals ...omlessons.Proposal) string {
	t.Helper()
	_, body, err := omLessonsDigest(proposals, omLessonsDigestTestWindow)
	if err != nil {
		t.Fatalf("omLessonsDigest: %v", err)
	}
	marker := "## " + heading + "\n"
	start := strings.Index(body, marker)
	if start < 0 {
		t.Fatalf("digest body has no %q section:\n%s", heading, body)
	}
	rest := body[start+len(marker):]
	if end := strings.Index(rest, "## "); end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

// digestProposal is a class with one bead on each side of the window.
func digestProposal(id, name string, current, prior int) omlessons.Proposal {
	return omlessons.Proposal{
		ID:      id,
		Name:    name,
		Current: omlessons.ClassCounts{Findings: current, Beads: 1},
		Prior:   omlessons.ClassCounts{Findings: prior, Beads: 1},
	}
}

func TestOmLessonsDigestClassTable(t *testing.T) {
	t.Parallel()
	proposals := []omlessons.Proposal{
		{ID: "om-b", Name: "beta", Current: omlessons.ClassCounts{Findings: 5, Beads: 2}, Prior: omlessons.ClassCounts{Findings: 1, Beads: 1}, Examples: []string{"gt-1", "gt-2", "gt-3"}},
		{ID: "om-a", Name: "alpha", Current: omlessons.ClassCounts{Findings: 7, Beads: 3}},
		{ID: "om-c", Name: "gamma", Current: omlessons.ClassCounts{Findings: 5, Beads: 1}, Prior: omlessons.ClassCounts{Findings: 2, Beads: 1}, Examples: []string{"gt-9"}},
	}
	title, _, err := omLessonsDigest(proposals, omLessonsDigestTestWindow)
	if err != nil {
		t.Fatalf("omLessonsDigest: %v", err)
	}
	if want := "om lessons digest: 2026-W48"; title != want {
		t.Errorf("title = %q, want %q", title, want)
	}
	// Sorted by current findings descending, then ID; two examples at most.
	want := "- om-a (alpha): 7 finding(s), 0 major, on 3 bead(s), 0 round(s); prior 0, 0 major, on 0, 0 round(s); examples none\n" +
		"- om-b (beta): 5 finding(s), 0 major, on 2 bead(s), 0 round(s); prior 1, 0 major, on 1, 0 round(s); examples gt-1, gt-2\n" +
		"- om-c (gamma): 5 finding(s), 0 major, on 1 bead(s), 0 round(s); prior 2, 0 major, on 1, 0 round(s); examples gt-9"
	if got := digestSection(t, "Class table", proposals...); got != want {
		t.Errorf("Class table =\n%s\nwant\n%s", got, want)
	}
}

// TestOmLessonsDigestLineCountsMajorsAndRounds: a class's line names the
// major or critical findings and the rounds burned in both windows.
func TestOmLessonsDigestLineCountsMajorsAndRounds(t *testing.T) {
	t.Parallel()
	p := omlessons.Proposal{
		ID:       "om-m",
		Name:     "majors",
		Current:  omlessons.ClassCounts{Findings: 5, Majors: 2, Beads: 3, Rounds: 4},
		Prior:    omlessons.ClassCounts{Findings: 2, Majors: 1, Beads: 2, Rounds: 1},
		Examples: []string{"gt-1", "gt-2", "gt-3"},
	}
	want := "- om-m (majors): 5 finding(s), 2 major, on 3 bead(s), 4 round(s); prior 2, 1 major, on 2, 1 round(s); examples gt-1, gt-2"
	if got := digestSection(t, "Class table", p); got != want {
		t.Errorf("Class table =\n%s\nwant\n%s", got, want)
	}
}

func TestOmLessonsDigestEmptyProposals(t *testing.T) {
	t.Parallel()
	title, body, err := omLessonsDigest(nil, omLessonsDigestTestWindow)
	if err != nil {
		t.Fatalf("omLessonsDigest: %v", err)
	}
	if want := "om lessons digest: 2026-W48"; title != want {
		t.Errorf("title = %q, want %q", title, want)
	}
	for _, heading := range []string{"Class table", "Jumped", "No directive ruling yet"} {
		if got := digestSection(t, heading); got != "None." {
			t.Errorf("%s with no proposals = %q, want %q; body:\n%s", heading, got, "None.", body)
		}
	}
}

func TestOmLessonsDigestJumped(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name string
		p    omlessons.Proposal
		want string
	}{
		{"3 against 1 jumps", digestProposal("om-x", "x", 3, 1), "- om-x (x): 3 finding(s), 0 major, on 1 bead(s), 0 round(s); prior 1, 0 major, on 1, 0 round(s); examples none"},
		{"3 against 2 does not jump", digestProposal("om-x", "x", 3, 2), "None."},
		{"2 against 0 does not jump", digestProposal("om-x", "x", 2, 0), "None."},
	}
	for _, tc := range rows {
		if got := digestSection(t, "Jumped", tc.p); got != tc.want {
			t.Errorf("%s: Jumped = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOmLessonsDigestJumpedListsEachJumpedClass(t *testing.T) {
	t.Parallel()
	// Two jumped classes and two that do not, in one digest: the jumped lines
	// keep the class table's order (current findings descending, then ID).
	got := digestSection(t, "Jumped",
		digestProposal("om-b", "b", 4, 1),
		digestProposal("om-a", "a", 3, 1),
		digestProposal("om-c", "c", 9, 5),
		digestProposal("om-d", "d", 2, 0),
	)
	want := "- om-b (b): 4 finding(s), 0 major, on 1 bead(s), 0 round(s); prior 1, 0 major, on 1, 0 round(s); examples none\n" +
		"- om-a (a): 3 finding(s), 0 major, on 1 bead(s), 0 round(s); prior 1, 0 major, on 1, 0 round(s); examples none"
	if got != want {
		t.Errorf("Jumped =\n%s\nwant\n%s", got, want)
	}
}

func TestOmLessonsDigestNoRuling(t *testing.T) {
	t.Parallel()
	gap := "gap: no numbered rule covers it"
	rows := []struct {
		name string
		p    omlessons.Proposal
		want string
	}{
		{"gap class is listed", omlessons.Proposal{ID: "om-g", Name: "g", Coverage: gap, Current: omlessons.ClassCounts{Findings: 5}}, "- om-g (g): " + gap},
		{"too-few class is not", omlessons.Proposal{ID: "om-t", Name: "t", TooFew: true, Coverage: gap, Current: omlessons.ClassCounts{Findings: 4}}, "None."},
		{"violated-anyway class is not", omlessons.Proposal{ID: "om-v", Name: "v", Coverage: "violated-anyway: rule #3 covers it and it still appears", Current: omlessons.ClassCounts{Findings: 5}}, "None."},
	}
	for _, tc := range rows {
		if got := digestSection(t, "No directive ruling yet", tc.p); got != tc.want {
			t.Errorf("%s: No directive ruling yet = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOmLessonsDigestNoRulingListsEachGapClass(t *testing.T) {
	t.Parallel()
	gap := "gap: no numbered rule covers it"
	// Two gap classes and a too-few gap class: only the two are listed, in the
	// class table's order (current findings descending, then ID).
	first := omlessons.Proposal{ID: "om-g1", Name: "g1", Coverage: gap, Current: omlessons.ClassCounts{Findings: 2}}
	second := omlessons.Proposal{ID: "om-g2", Name: "g2", Coverage: gap, Current: omlessons.ClassCounts{Findings: 6}}
	tooFew := omlessons.Proposal{ID: "om-t", Name: "t", TooFew: true, Coverage: gap, Current: omlessons.ClassCounts{Findings: 7}}
	got := digestSection(t, "No directive ruling yet", first, second, tooFew)
	want := "- om-g2 (g2): " + gap + "\n" +
		"- om-g1 (g1): " + gap
	if got != want {
		t.Errorf("No directive ruling yet =\n%s\nwant\n%s", got, want)
	}
}

// TestOmLessonsDigestNoRulingSkipsANoSeatActionClass: a class no seat can act
// on stays in the class table, for its volume, but is not listed under "No
// directive ruling yet" even when its entry carries a gap: no directive edit
// can stop it. A gap class that drafts is still listed. Without the Drafts
// guard both classes are listed under no-ruling.
func TestOmLessonsDigestNoRulingSkipsANoSeatActionClass(t *testing.T) {
	t.Parallel()
	gap := "gap: no numbered rule covers it"
	noSeat := omlessons.Proposal{ID: "reviewer-did-not-run", Name: "om could not run the gate or check test-first order", NoSeatAction: true, Coverage: gap, Current: omlessons.ClassCounts{Findings: 168, Beads: 168}}
	ordinary := omlessons.Proposal{ID: "wall-clock-wait", Name: "a wait or sleep on the wall clock", Coverage: gap, Current: omlessons.ClassCounts{Findings: 6, Beads: 6}}
	proposals := []omlessons.Proposal{noSeat, ordinary}
	table := digestSection(t, "Class table", proposals...)
	if !strings.Contains(table, "- reviewer-did-not-run (") || !strings.Contains(table, "- wall-clock-wait (") {
		t.Errorf("the class table must list both classes for their volume; table:\n%s", table)
	}
	want := "- wall-clock-wait (a wait or sleep on the wall clock): " + gap
	if got := digestSection(t, "No directive ruling yet", proposals...); got != want {
		t.Errorf("No directive ruling yet =\n%s\nwant only the ordinary gap class\n%s", got, want)
	}
}

func TestOmLessonsDigestRefusesEmptyWindow(t *testing.T) {
	t.Parallel()
	title, body, err := omLessonsDigest([]omlessons.Proposal{digestProposal("om-x", "x", 5, 0)}, "")
	if err == nil {
		t.Fatal("omLessonsDigest with an empty window returned no error")
	}
	if title != "" || body != "" {
		t.Errorf("empty window returned title %q and body %q, want both empty", title, body)
	}
}
