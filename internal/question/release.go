package question

// ReleasableHolds is the rule for clearing the question hold: the ids of the
// beads wearing constants.LabelQuestionHeld that no open question still names
// under its ## Held work section, in the order labelled gave them and with a
// repeated id kept once. labelled is the ids of the beads that wear the label
// today, in any rig; openQuestions is the description of each question still
// open. The function reads neither a question's status nor the clock, so the
// caller passes every open question or none: an incomplete list releases a
// bead that an unlisted question still holds.
func ReleasableHolds(labelled []string, openQuestions []string) []string {
	if labelled == nil {
		return nil
	}
	held := make(map[string]bool)
	for _, description := range openQuestions {
		for _, id := range HeldIDs(Sections(description)[HeadingHeld]) {
			held[id] = true
		}
	}
	var out []string
	seen := make(map[string]bool)
	for _, id := range labelled {
		if held[id] || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}
