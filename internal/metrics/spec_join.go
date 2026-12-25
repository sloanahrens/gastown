package metrics

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// specColumns are the three declared-spec columns JoinSpec appends, in order.
var specColumns = []string{"spec_change_lines", "spec_change_files", "spec_gate_runs"}

// specChangeRE matches a Size section's declared change line on its trimmed
// text, as written: the added lines and the files it declares. The singular
// words "line" and "file" match only after the count 1.
var specChangeRE = regexp.MustCompile(`^Change: at most (?:(1) added line|(\d+) added lines) in (?:(1) file|(\d+) files)\.$`)

// specGateRunRE matches a gate command's named test run: "-run " followed by a
// quote or a word character.
var specGateRunRE = regexp.MustCompile(`-run ["'\w]`)

// specNumbers reads the declared size and the gate of a bead's filed text. The
// Change line gives the added lines and the files it declares; gateRuns reports
// whether the "## Gate" section holds a "-run " test selection. A text with no
// Change line, or whose declared numbers do not parse, returns ok false and
// zero numbers.
func specNumbers(text string) (lines, files int, gateRuns bool, ok bool) {
	var change []string
	section := ""
	for _, line := range strings.Split(text, "\n") {
		if name, heading := beadShapeHeading(line); heading {
			section = strings.ToLower(name)
			continue
		}
		if section == "gate" && specGateRunRE.MatchString(line) {
			gateRuns = true
		}
		if change == nil {
			change = specChangeRE.FindStringSubmatch(strings.TrimSpace(line))
		}
	}
	if change == nil {
		return 0, 0, false, false
	}
	var errLines, errFiles error
	lines, errLines = strconv.Atoi(change[1] + change[2])
	files, errFiles = strconv.Atoi(change[3] + change[4])
	if errLines != nil || errFiles != nil {
		return 0, 0, false, false
	}
	return lines, files, gateRuns, true
}

// JoinSpec adds the declared-spec columns to every landing from the description
// the bead was filed with, matched on the bead id against the change row's issue
// id as JoinShape does. spec_change_lines and spec_change_files hold the Size
// section's declared numbers; spec_gate_runs is 1 when the Gate section names a
// test run and 0 when it does not. A landing with no change row, or a text with
// no readable Change line, keeps empty cells.
//
// Only FirstFiledDescription is read, so these are known when the bead is filed
// and stay off the explain-only list. The columns are appended unless the header
// already has them, and the rows are copies with those cells set, so the input
// rows are not changed.
func JoinSpec(header []string, rows []Row, changes []BeadChangeRow) ([]string, []Row) {
	texts := make(map[string]string, len(changes))
	for _, change := range changes {
		if change.Database != "" && change.IssueID != "" {
			texts[change.IssueID] = change.FirstFiledDescription
		}
	}
	header = slices.Clone(header)
	for _, column := range specColumns {
		if !slices.Contains(header, column) {
			header = append(header, column)
		}
	}
	joined := make([]Row, len(rows))
	for i, row := range rows {
		out := make(Row, len(row)+len(specColumns))
		for name, value := range row {
			out[name] = value
		}
		cells := []string{"", "", ""}
		if text := texts[row["bead"]]; text != "" {
			if lines, files, gateRuns, ok := specNumbers(text); ok {
				gate := "0"
				if gateRuns {
					gate = "1"
				}
				cells = []string{strconv.Itoa(lines), strconv.Itoa(files), gate}
			}
		}
		for j, column := range specColumns {
			out[column] = cells[j]
		}
		joined[i] = out
	}
	return header, joined
}
