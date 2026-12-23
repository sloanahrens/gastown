package bdshim

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
)

// The first auxiliary handlers: comments and label for a tracker rig
// (gt-p85pw.98). Each answers the flags its recorded goldens cover and refuses
// any other flag by name, so a caller never gets a wider read or write than it
// asked for. The store is opened through the backend seam, from the route the
// router chose, so this package holds no second tracker client.
//
// bd's comments (plural) reads an issue's comments. label is one verb with two
// subcommands, list and add, and the handler reads which one the argv names
// before it does anything.

// The flag set each auxiliary verb answers: the flags its golden rows cover.
// comments add answers the author it writes as, and --file or -f, which are one
// flag naming the file the comment's text is read from; --stdin and --json are
// refused by name with the rest.
var (
	commentsFlags    = readFlagSpec{"--json": {}}
	commentsAddFlags = readFlagSpec{"--author": {}, "-a": {}, "--file": {}, "-f": {}}
	labelListFlags   = readFlagSpec{"--json": {}}
	labelAddFlags    = readFlagSpec{}
)

// bdCommentsAnswer is bd's answer to comments --json: the comments oldest
// first, then the schema version.
type bdCommentsAnswer struct {
	Data          []bdComment `json:"data"`
	SchemaVersion int         `json:"schema_version"`
}

// bdComment is one comment as bd's comments prints it, in bd's member order.
type bdComment struct {
	ID        string `json:"id"`
	IssueID   string `json:"issue_id"`
	Author    string `json:"author"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

// bdLabelAnswer is bd's answer to label list --json: the issue's labels, then
// the schema version.
type bdLabelAnswer struct {
	Data          []string `json:"data"`
	SchemaVersion int      `json:"schema_version"`
}

// auxLabelStore is the part of a rig's store the label handler uses, narrowed
// for the same reason.
type auxLabelStore interface {
	Show(id string) (*beads.Issue, error)
	Update(id string, opts beads.UpdateOptions) error
}

// commentWriter is the part of a rig's store a comment is written through,
// narrowed so the rows drive addComment with a stub.
type commentWriter interface {
	AddCommentAs(id, author, text string) error
}

// commentsHandler answers bd comments for a tracker rig: the read (comments
// --json) and the write (comments add). The command path picks which; any
// other subcommand is refused by name before its flags are read as either.
func commentsHandler(env Env, d Decision) int {
	switch command := commandPath(env.Args); command {
	case "comments":
		return commentsRead(env, d)
	case "comments add":
		return commentsAddHandler(env, d)
	default:
		return shimError(env, fmt.Errorf("%s is not implemented for tracker rig %s: only comments and comments add are", command, d.Route.Prefix))
	}
}

// commentsRead answers bd comments --json for a tracker rig.
func commentsRead(env Env, d Decision) int {
	fl, err := parseReadArgs("comments", env.Args)
	if err != nil {
		return shimError(env, err)
	}
	if err := refuseUnknownFlags(fl, commentsFlags, d.Route.Prefix); err != nil {
		return shimError(env, err)
	}
	// The goldens record comments only as JSON, and bd's other shapes are not
	// recorded, so a command without --json is refused rather than printed in
	// a shape the shim cannot compare with bd.
	if !fl.has("--json") {
		return shimError(env, needsJSON("comments", d.Route.Prefix))
	}
	switch len(fl.operands) {
	case 0:
		return shimError(env, errors.New("comments needs an issue id"))
	case 1:
	default:
		return shimError(env, fmt.Errorf("comments takes one issue id; %q is not implemented for tracker rig %s", fl.operands[1], d.Route.Prefix))
	}
	st, err := openTrackerStore(env, d)
	if err != nil {
		return shimError(env, err)
	}
	comments, err := st.Comments(fl.operands[0])
	if err != nil {
		return shimError(env, fmt.Errorf("comments %s: %w", fl.operands[0], err))
	}
	answer := bdCommentsAnswer{Data: commentRows(comments), SchemaVersion: bdSchemaVersion}
	if err := printBDAnswer(env.Stdout, answer); err != nil {
		return shimError(env, err)
	}
	return 0
}

// ACCEPTED-RISK: the join (one space) and blank-text rules and the two refusal texts mirror bd 1.2.2 textFromSources and requireTextFromSources; this repo holds no bd source, so the overseer read them in the beads rig and recorded them on gt-ozycsj (HELP hq-wisp-mfaw2). A recorded write golden for comments add would replace this note.
//
// commentText is the text a comments add writes: the positional words after the
// id joined with one space, or the whole contents of the file --file or -f
// names. The two do not combine, and a file is read only once the call names
// exactly one, so a refused call reads nothing it would not write. Blank text is
// refused the same way from either source, judged on the whole text.
func commentText(env Env, fl parsedRead, words []string) (string, error) {
	files := slices.Concat(fl.values("--file"), fl.values("-f"))
	switch {
	case len(files) > 1:
		return "", errors.New("comments add takes one --file or -f")
	case len(files) == 1 && len(words) > 0:
		return "", errors.New("comments add takes text or --file, not both")
	case len(files) == 1:
		data, err := env.readFile(files[0])
		if err != nil {
			return "", fmt.Errorf("reading the comment file %s: %w", files[0], err)
		}
		if strings.TrimSpace(string(data)) == "" {
			return "", errors.New("comment text cannot be empty")
		}
		return string(data), nil
	case len(words) == 0:
		return "", errors.New("no comment text provided (use positional args or -f to read from file)")
	}
	text := strings.Join(words, " ")
	if strings.TrimSpace(text) == "" {
		return "", errors.New("comment text cannot be empty")
	}
	return text, nil
}

// commentsAddHandler answers bd comments add for a tracker rig: the text from
// commentText, written as the caller. The author is the caller only, by decision
// and not pending anything: a comment written as another name is out of scope,
// though the gateway reads --author (gt-ef17j0).
func commentsAddHandler(env Env, d Decision) int {
	fl, err := parseReadArgs("comments add", env.Args)
	if err != nil {
		return shimError(env, err)
	}
	if err := refuseUnknownFlags(fl, commentsAddFlags, d.Route.Prefix); err != nil {
		return shimError(env, err)
	}
	if len(fl.operands) == 0 {
		return shimError(env, errors.New("comments add needs an issue id"))
	}
	id, words := fl.operands[0], fl.operands[1:]
	text, err := commentText(env, fl, words)
	if err != nil {
		return shimError(env, err)
	}
	author, err := commentAuthor(env, fl, d.Route.Prefix)
	if err != nil {
		return shimError(env, err)
	}
	st, err := openTrackerStore(env, d)
	if err != nil {
		return shimError(env, err)
	}
	return addComment(env, st, id, author, text)
}

// commentAuthor reads the author a comment is written as: the caller, BD_ACTOR
// else BEADS_ACTOR. -a is the same flag as --author, and --author or -a is
// accepted only when it names that caller. The shim resolves no git or $USER
// identity, so a call with no caller is refused rather than written under the
// token's actor, which may be an operator's.
func commentAuthor(env Env, fl parsedRead, prefix string) (string, error) {
	caller := env.Getenv("BD_ACTOR")
	if caller == "" {
		caller = env.Getenv("BEADS_ACTOR")
	}
	for _, flag := range []string{"--author", "-a"} {
		if named := fl.last(flag); named != "" && named != caller {
			return "", fmt.Errorf("comments add --author must name the caller for tracker rig %s", prefix)
		}
	}
	if caller == "" {
		return "", fmt.Errorf("comments add needs an author: pass --author or set BD_ACTOR or BEADS_ACTOR for tracker rig %s", prefix)
	}
	return caller, nil
}

// addComment writes one comment as author and prints bd's line for it. A store
// refusal is printed with its error and exits 1; the tracker's own refusal is
// not retried as another author.
func addComment(env Env, st commentWriter, id, author, text string) int {
	if err := st.AddCommentAs(id, author, text); err != nil {
		return shimError(env, fmt.Errorf("comments add %s: %w", id, err))
	}
	if _, err := fmt.Fprintf(env.Stdout, "Comment added to %s\n", id); err != nil {
		return shimError(env, fmt.Errorf("writing bd's answer: %w", err))
	}
	return 0
}

// commentRows renders the comments a comments read answered as bd's rows.
func commentRows(comments []beads.Comment) []bdComment {
	rows := make([]bdComment, 0, len(comments))
	for _, c := range comments {
		rows = append(rows, bdComment{
			ID: c.ID, IssueID: c.IssueID, Author: c.Author, Text: c.Text, CreatedAt: c.CreatedAt,
		})
	}
	return rows
}

// labelHandler answers bd label list and label add for a tracker rig. Any
// other subcommand is refused by name: the shim answers only the two the
// goldens cover.
func labelHandler(env Env, d Decision) int {
	switch command := commandPath(env.Args); command {
	case "label list":
		return labelList(env, d)
	case "label add":
		return labelAdd(env, d)
	default:
		return shimError(env, fmt.Errorf("%s is not implemented for tracker rig %s: only label list and label add are", command, d.Route.Prefix))
	}
}

// labelList answers bd label list --json for a tracker rig.
func labelList(env Env, d Decision) int {
	fl, err := parseReadArgs("label list", env.Args)
	if err != nil {
		return shimError(env, err)
	}
	if err := refuseUnknownFlags(fl, labelListFlags, d.Route.Prefix); err != nil {
		return shimError(env, err)
	}
	if !fl.has("--json") {
		return shimError(env, needsJSON("label list", d.Route.Prefix))
	}
	switch len(fl.operands) {
	case 0:
		return shimError(env, errors.New("label list needs an issue id"))
	case 1:
	default:
		return shimError(env, fmt.Errorf("label list takes one issue id; %q is not implemented for tracker rig %s", fl.operands[1], d.Route.Prefix))
	}
	st, err := openTrackerStore(env, d)
	if err != nil {
		return shimError(env, err)
	}
	labels, err := labelRows(st, fl.operands[0])
	if err != nil {
		return shimError(env, err)
	}
	if err := printBDAnswer(env.Stdout, bdLabelAnswer{Data: labels, SchemaVersion: bdSchemaVersion}); err != nil {
		return shimError(env, err)
	}
	return 0
}

// labelRows reads one issue's labels. An issue with none answers an empty
// array rather than null, which is the list bd prints.
func labelRows(st auxLabelStore, id string) ([]string, error) {
	is, err := st.Show(id)
	if err != nil {
		return nil, fmt.Errorf("label list %s: %w", id, err)
	}
	if is.Labels == nil {
		return []string{}, nil
	}
	return is.Labels, nil
}

// labelAdd answers bd label add for a tracker rig.
func labelAdd(env Env, d Decision) int {
	fl, err := parseReadArgs("label add", env.Args)
	if err != nil {
		return shimError(env, err)
	}
	if err := refuseUnknownFlags(fl, labelAddFlags, d.Route.Prefix); err != nil {
		return shimError(env, err)
	}
	ids, labels, err := labelAddOperands(fl.operands)
	if err != nil {
		return shimError(env, err)
	}
	st, err := openTrackerStore(env, d)
	if err != nil {
		return shimError(env, err)
	}
	return addLabels(env, st, ids, labels)
}

// labelAddOperands reads the two operand slots bd's label add names: the
// issues the command writes (a variadic slot) and the labels it writes on them
// (the slot after it, one or more labels joined by commas). The read is the
// router's own (slotOf), so an operand the router does not read as a bead is
// not read as one here either. A command that names no issue, or an empty
// label, is refused rather than written as the other slot's value.
// An operand past the declared slots is read as an issue id, as the router
// reads it.
func labelAddOperands(ops []string) (ids, labels []string, err error) {
	slots := operandSlots["label add"]
	for i, op := range ops {
		slot, ok := slotOf(slots, len(ops), i)
		if !ok || slot.bead {
			ids = append(ids, op)
			continue
		}
		labels = append(labels, strings.Split(op, ",")...)
	}
	if len(ids) == 0 {
		return nil, nil, errors.New("label add needs an issue id")
	}
	for _, label := range labels {
		if label == "" {
			return nil, nil, errors.New("label add needs a label")
		}
	}
	return ids, labels, nil
}

// addLabels adds each label to each id and prints bd's line for every label it
// added. An id the store refuses is reported and the rest still run, as bd
// writes them one at a time; any refusal exits 1. A label the issue already
// carries still gets its line, as bd's own add does. A call naming no label is
// refused before any write: it would otherwise exit 0 having added nothing.
func addLabels(env Env, st auxLabelStore, ids, labels []string) int {
	if len(labels) == 0 {
		return shimError(env, errors.New("label add needs a label"))
	}
	failures := 0
	for _, id := range ids {
		if err := st.Update(id, beads.UpdateOptions{AddLabels: labels}); err != nil {
			failures++
			fmt.Fprintf(env.Stderr, "bdshim: label add %s: %v\n", id, err)
			continue
		}
		for _, label := range labels {
			if _, err := fmt.Fprintf(env.Stdout, "✓ Added label '%s' to %s\n", label, id); err != nil {
				return shimError(env, fmt.Errorf("writing bd's answer: %w", err))
			}
		}
	}
	if failures == 0 {
		return 0
	}
	return bdFailureExit
}
