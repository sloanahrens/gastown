package specdispatch

import (
	"fmt"
	"regexp"

	"github.com/steveyegge/gastown/internal/beads"
)

// evidenceBoxReason is the fix a refused box gets (gt-7qtrif).
const evidenceBoxReason = "item %q asks for pasted or recorded evidence of a run, which a seat that runs nothing cannot show; delete the evidence clause and keep the behavior and its test command"

// evidenceBoxRecord is a record location and evidenceBoxRun a run object; the
// forms below tie one to the other.
const (
	evidenceBoxRecord = `\b(?:commit (?:body|message)|bead notes?|bead comments?)\b`
	evidenceBoxRun    = `\b(?:output|result|log|failure|error|tail)s?\b`
)

// evidenceBoxRecords is the verb carrying a record location to a run object in
// the forward form; evidenceBoxHolds is the passive tie in the reverse form
// (gt-1ktsu0).
const (
	evidenceBoxRecords = `\b(?:shows|holds|states|gives|quotes|records|carries|names|lists|includes)\b`
	evidenceBoxHolds   = `\b(?:is|are)\s+(?:(?:pasted|quoted|recorded|shown)\s+)?in\s+(?:the\s+)?`
)

// evidenceBoxAsksRun matches a request to paste, a red or failing line, or a
// record location that says it records a run: the location, a recording verb
// and the object forward, or the object, is/are [shown] in the location
// reverse (gt-1ktsu0). A location merely near a run word no longer matches.
var evidenceBoxAsksRun = regexp.MustCompile(`(?i)` +
	`\bpast(?:e|es|ed|ing)\b|\b(?:red|failing)[ -]lines?\b|` +
	evidenceBoxRecord + `\s+` + evidenceBoxRecords + `(?:\s+\S+){0,4}\s+` + evidenceBoxRun + `|` +
	evidenceBoxRun + `\s+` + evidenceBoxHolds + evidenceBoxRecord)

// evidenceBoxRefusal names the first box asking for pasted or recorded
// evidence of a run; boxSubject keeps a finding title from reading as one.
func evidenceBoxRefusal(text string) (Refusal, bool) {
	for _, item := range beads.AcceptanceItems(text) {
		criterion := acceptanceItemText(item)
		if evidenceBoxAsksRun.MatchString(boxSubject(criterion)) {
			return Refusal{Field: acceptanceBoxField, Reason: fmt.Sprintf(evidenceBoxReason, criterion)}, true
		}
	}
	return Refusal{}, false
}
