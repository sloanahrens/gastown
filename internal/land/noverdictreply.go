package land

import "fmt"

// commentNoVerdictReply writes the reply an om execution error carried on the
// work bead, so a reply that reached no verdict survives the pod's temp files
// (gt-7qtrif). The reply rides its own comment, since reviewErrorReason cuts
// the error to 200 runes; an error with no reply writes nothing. It does not
// open with "om ", so VerdictCommentQueued cannot take it for the verdict
// comment, and the reply is defused (gt-ri7cu1).
func (l *Lander) commentNoVerdictReply(w Work, attempt int, err error) {
	reply := OMRawReply(err)
	if reply == "" {
		return
	}
	l.commentBounded(w.BeadID, fmt.Sprintf("no-verdict om reply, attempt %d %s%s",
		attempt, verdictCommentHead(w.CandidateHead), defuseMarkers(reply)), "the om execution error's reply")
}
