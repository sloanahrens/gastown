package metrics

import (
	"slices"
	"strconv"
)

var shapeColumns = []string{"shape_boxes", "shape_constraints", "shape_chars", "shape_files", "shape_packages", "shape_test_mentions"}

// JoinShape adds the filed-text shape columns to every landing from the
// description the bead was filed with, matched on the bead id against the
// change row's issue id. The issue id is the identity because a rig's events
// database is not named after the rig (gastown archives to "gt"). A landing
// with no change row, or an empty first filed description, keeps empty cells.
//
// Only FirstFiledDescription is read, so a later text edit cannot leak the
// outcome. With no change rows the header and rows come back unchanged, as
// JoinPeaks does; otherwise the columns are appended unless the header already
// has them, and the rows are copies with those cells set.
func JoinShape(header []string, rows []Row, changes []BeadChangeRow) ([]string, []Row) {
	if len(changes) == 0 {
		return header, rows
	}
	texts := make(map[string]string, len(changes))
	for _, change := range changes {
		if change.Database != "" && change.IssueID != "" {
			texts[change.IssueID] = change.FirstFiledDescription
		}
	}
	header = slices.Clone(header)
	for _, column := range shapeColumns {
		if !slices.Contains(header, column) {
			header = append(header, column)
		}
	}
	joined := make([]Row, len(rows))
	for i, row := range rows {
		out := make(Row, len(row)+len(shapeColumns))
		for name, value := range row {
			out[name] = value
		}
		var cells []string
		if text := texts[row["bead"]]; text != "" {
			cells = shapeCells(textShape(text))
		}
		for j, column := range shapeColumns {
			out[column] = ""
			if cells != nil {
				out[column] = cells[j]
			}
		}
		joined[i] = out
	}
	return header, joined
}

// shapeCells returns shape's six cells in shapeColumns order.
func shapeCells(shape beadTextShape) []string {
	return []string{
		strconv.Itoa(shape.AcceptanceCheckboxes), strconv.Itoa(shape.ConstraintBullets),
		strconv.Itoa(shape.Characters), strconv.Itoa(shape.FilePaths),
		strconv.Itoa(shape.PackagePaths), strconv.Itoa(shape.TestMentions),
	}
}
