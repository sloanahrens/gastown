package daemon

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/steveyegge/gastown/internal/omlessons"
)

const (
	// omLessonsDigestExamples is how many example beads a class line names.
	omLessonsDigestExamples = 2
	// omLessonsDigestJumpMin is the fewest current findings that count as jumped.
	omLessonsDigestJumpMin = 3
	// omLessonsDigestJumpRatio is the multiple of prior findings the current ones must reach to count as jumped.
	omLessonsDigestJumpRatio = 2
)

// omLessonsDigest builds the digest bead's title and body for one window. The
// body has three headed sections: the class table, the jumped classes, and the
// gap classes that draft and have no directive ruling yet.
func omLessonsDigest(proposals []omlessons.Proposal, window string) (title, body string, err error) {
	if window == "" {
		return "", "", errors.New("om lessons digest: empty window")
	}
	sorted := append([]omlessons.Proposal(nil), proposals...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Current.Findings != sorted[j].Current.Findings {
			return sorted[i].Current.Findings > sorted[j].Current.Findings
		}
		return sorted[i].ID < sorted[j].ID
	})
	var table, jumped, ruling []string
	for _, p := range sorted {
		line := omLessonsDigestLine(p)
		table = append(table, line)
		if p.Current.Findings >= omLessonsDigestJumpMin && p.Current.Findings >= omLessonsDigestJumpRatio*p.Prior.Findings {
			jumped = append(jumped, line)
		}
		if p.Drafts() && strings.HasPrefix(p.Coverage, "gap") {
			ruling = append(ruling, fmt.Sprintf("- %s (%s): %s", p.ID, p.Name, p.Coverage))
		}
	}
	var b strings.Builder
	omLessonsDigestSection(&b, "Class table", table)
	omLessonsDigestSection(&b, "Jumped", jumped)
	omLessonsDigestSection(&b, "No directive ruling yet", ruling)
	return "om lessons digest: " + window, b.String(), nil
}

// omLessonsDigestLine is one class's counts in both windows, with its major or
// critical findings, its rounds burned and its first examples.
func omLessonsDigestLine(p omlessons.Proposal) string {
	examples := p.Examples
	if len(examples) > omLessonsDigestExamples {
		examples = examples[:omLessonsDigestExamples]
	}
	shown := "none"
	if len(examples) > 0 {
		shown = strings.Join(examples, ", ")
	}
	return fmt.Sprintf("- %s (%s): %d finding(s), %d major, on %d bead(s), %d round(s); prior %d, %d major, on %d, %d round(s); examples %s",
		p.ID, p.Name, p.Current.Findings, p.Current.Majors, p.Current.Beads, p.Current.Rounds,
		p.Prior.Findings, p.Prior.Majors, p.Prior.Beads, p.Prior.Rounds, shown)
}

// omLessonsDigestSection writes one headed section, "None." when it has no lines.
func omLessonsDigestSection(b *strings.Builder, heading string, lines []string) {
	fmt.Fprintf(b, "## %s\n", heading)
	if len(lines) == 0 {
		b.WriteString("None.\n")
	}
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	b.WriteString("\n")
}
