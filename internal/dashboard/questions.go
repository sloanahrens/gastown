package dashboard

// The question rows of the Attention panel: the questions the overseer has
// filed for the operator, so they can see what is waiting on them and answer it
// from a terminal. The page stays read-only — there is no form and no write
// path, and the operator answers with gt answer, which comments on the bead.
//
// The reader that fills this payload lives with the town's other bd readers,
// internal/cmd/dashboard_questions.go: every bd read this page makes runs
// through internal/beads' typed client, which the dashboard package does not
// import.

// A question's state, read from the operator's reply since the overseer's last
// comment.
const (
	// QuestionAwaiting is no reply from the operator since the overseer last
	// spoke, or no comment at all: the question is still the operator's to answer.
	QuestionAwaiting = "awaiting"
	// QuestionAnswered is a reply from the operator since the overseer's last
	// comment, and the overseer is to act on it.
	QuestionAnswered = "answered"
)

// QuestionRow is one open overseer question as the pane draws it.
type QuestionRow struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Priority is the bead's own priority, bd's 0-4, which the queue sorts by:
	// the question that can stop the town is the one the operator reads first.
	Priority int `json:"priority"`
	// Question and Recommended are the description's ## Question and
	// ## Recommended answer sections, each as one line, or empty when the
	// description does not carry them.
	Question    string `json:"question,omitempty"`
	Recommended string `json:"recommended,omitempty"`
	// Held are the bead ids the ## Held work section names.
	Held []string `json:"held,omitempty"`
	// HeldCount is bd's own count of the beads that depend on the question: the
	// work that leaves bd ready until the question is closed. It is read off
	// the bead, so a hold added after the question was filed is counted too,
	// and a description whose ids a hold never took is not.
	HeldCount int `json:"held_count"`
	// Effort is the tag gt ask was given for what answering takes, "" when the
	// question carries none.
	Effort string `json:"effort,omitempty"`
	// AgeSec is how long ago the overseer asked, off the bead's own creation
	// time, and is nil for a bead whose time the reader cannot parse: an age of
	// zero would read as "asked just now".
	AgeSec *int64 `json:"age_sec,omitempty"`
	// Comments is how many comments the bead carries.
	Comments int `json:"comments"`
	// State is answered once the operator has replied since the overseer's last
	// comment, and awaiting otherwise.
	State string `json:"state"`
	// Malformed marks a description without both sections the pane draws. The
	// row is still shown, with the title alone: a question the operator cannot
	// answer from the page is still one he should know about.
	Malformed bool `json:"malformed,omitempty"`
}

// Questions is the town's open overseer questions, most urgent first and, at
// one priority, the longest wait first. Unavailable says the read failed, which
// the pane draws as itself and never as an empty list: "the overseer has asked
// nothing" and "the questions could not be read" are different things to tell
// the operator. Why names the failure behind an unavailable list, the first
// line of its error with paths cut to the file name (gt-6qc3nw.2).
type Questions struct {
	Rows        []QuestionRow `json:"rows"`
	More        int           `json:"more,omitempty"`
	Unavailable bool          `json:"unavailable,omitempty"`
	Why         string        `json:"why,omitempty"`
}
