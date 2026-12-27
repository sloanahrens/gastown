package bdshim

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/tracker/api"
)

// The first write handlers: create, update, close and reopen for a tracker rig
// (gt-p85pw.96). Each answers the flags its recorded goldens cover and refuses
// any other flag by name, so a caller never reads a wider write than it asked
// for. The store is opened through the backend seam, from the route the router
// chose, so this package holds no second tracker client.
//
// The exit codes are bd's, not the shim's: a guard that did not hold exits 13
// and every other refusal exits 1 (bd update --help), and a close that closed
// some of its ids but not all exits 0 (plan section 11, X4). A caller that
// scripts around bd reads the same code from the shim.

// The flag set each write verb answers. A flag outside the set is refused by
// name, never ignored, so a write the shim cannot make in full never happens in
// part.
var (
	createFlags = readFlagSpec{
		"--json": {}, "--title": {}, "--type": {}, "--priority": {},
		"--description": {}, "-d": {}, "--acceptance": {}, "--body-file": {}, "--labels": {}, "-l": {},
		"--assignee": {}, "-a": {}, "--parent": {},
	}
	updateFlags = readFlagSpec{
		"--json": {}, "--status": {}, "-s": {}, "--title": {}, "--description": {}, "-d": {}, "--acceptance": {},
		"--body-file": {}, "--append-notes": {}, "--priority": {}, "-p": {}, "--assignee": {}, "-a": {},
		"--add-label": {}, "--remove-label": {}, "--set-labels": {}, "--claim": {}, "--if-assignee": {},
		"--if-revision": {},
	}
	closeFlags  = readFlagSpec{"--reason": {}, "--if-assignee": {}}
	reopenFlags = readFlagSpec{}
)

// ownerEmailEnv is the environment name bd stamps a new bead's owner from, and
// a seat is spawned with it (config.GitIdentityEnv), so a flipped rig reports
// the same owner bd would.
const ownerEmailEnv = "GIT_AUTHOR_EMAIL"

// defaultCreatePriority is bd's priority for a create that names none.
const defaultCreatePriority = 2

// closeReasonDefault is what bd records, and reports, for a close that names no
// reason.
const closeReasonDefault = "Closed"

// bd's exit codes for a failed write, from `bd update --help`: 13 when every
// failure is an --if-assignee or --if-status guard that did not hold, so
// nothing was written and retrying the same guard is pointless; 1 otherwise.
const (
	bdGuardExit   = 13
	bdFailureExit = 1
)

// writeStore is the part of a rig's store the write handlers use. The handlers
// open the full backend.Store; the narrow interface lets a test drive each
// refusal without a tracker server.
type writeStore interface {
	// readStore is the read an update --json answers with: each bead it wrote,
	// read back.
	readStore
	Create(opts beads.CreateOptions) (*beads.Issue, error)
	Show(id string) (*beads.Issue, error)
	Update(id string, opts beads.UpdateOptions) error
	CloseWithReason(reason string, ids ...string) error
}

// actorCloser is a store that records a close under a named actor.
type actorCloser interface {
	CloseAs(actor, reason string, ids ...string) error
}

// isGuardFailure reports whether err is the tracker's guard_failed: an
// if_assignee, if_status, if_acceptance or if_revision guard did not hold and
// nothing was written (tracker/api/errors.go), which bd answers with its guard
// exit code.
func isGuardFailure(err error) bool {
	var apiErr *api.Error
	return errors.As(err, &apiErr) && apiErr.Kind == api.KindGuardFailed
}

// bdCreateAnswer is bd's answer to create --json: the new bead, then the schema
// version.
type bdCreateAnswer struct {
	Data          bdCreateIssue `json:"data"`
	SchemaVersion int           `json:"schema_version"`
}

// bdCreateIssue is one created bead as bd's create prints it: the creation
// fields only, in bd's member order, with the members a golden omits left out.
type bdCreateIssue struct {
	ID                 string   `json:"id"`
	Title              string   `json:"title"`
	Description        string   `json:"description,omitempty"`
	AcceptanceCriteria string   `json:"acceptance_criteria,omitempty"`
	Status             string   `json:"status"`
	Priority           int      `json:"priority"`
	Type               string   `json:"issue_type"`
	Assignee           string   `json:"assignee,omitempty"`
	Owner              string   `json:"owner,omitempty"`
	CreatedAt          string   `json:"created_at"`
	CreatedBy          string   `json:"created_by"`
	UpdatedAt          string   `json:"updated_at"`
	Labels             []string `json:"labels,omitempty"`
}

// bdCreateRow renders one created bead as bd's create prints it. owner is the
// identity bd stamps on a new bead, which the tracker does not store: the shim
// reads the same source bd does (ownerEmailEnv), and a seat without it answers
// without the member rather than with an owner the store never had.
func bdCreateRow(is *beads.Issue, owner string) bdCreateIssue {
	return bdCreateIssue{
		ID: is.ID, Title: is.Title, Description: is.Description, AcceptanceCriteria: is.AcceptanceCriteria,
		Status: is.Status, Priority: is.Priority, Type: is.Type, Assignee: is.Assignee,
		Owner: owner, CreatedAt: is.CreatedAt, CreatedBy: is.CreatedBy, UpdatedAt: is.UpdatedAt,
		Labels: is.Labels,
	}
}

// createDescription reads the description bd's create takes as --description or
// -d, or from the file --body-file names. A caller who gives both spellings is
// refused, so neither value is dropped without a word, as updateOptions does for
// the same pair. --body-file with either spelling is refused for the same reason.
func createDescription(env Env, fl parsedRead) (string, error) {
	if fl.has("--description") && fl.has("-d") {
		return "", errors.New("create takes --description or -d, not both")
	}
	if fl.has("--body-file") {
		if fl.has("--description") || fl.has("-d") {
			return "", errBodyFileConflict
		}
		description, err := readBodyFile(env, fl.last("--body-file"))
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(description) == "" {
			return "", errors.New("refusing an empty --body-file description: the file is empty or whitespace-only")
		}
		return description, nil
	}
	if fl.has("-d") {
		return fl.last("-d"), nil
	}
	return fl.last("--description"), nil
}

// createLabels reads the labels create takes as --labels or -l, each value read
// as update's label flags are (updateLabelValues): a comma list is split, a
// blank or repeated label is dropped, and the labels keep argv order. The two
// spellings are refused together, since parsedRead does not keep argv order
// across flag names, so neither value is dropped without a word. A create that
// names neither has no labels.
func createLabels(fl parsedRead) ([]string, error) {
	if fl.has("--labels") && fl.has("-l") {
		return nil, errors.New("create takes --labels or -l, not both")
	}
	switch {
	case fl.has("--labels"):
		return updateLabelValues(fl, "--labels")
	case fl.has("-l"):
		return updateLabelValues(fl, "-l")
	}
	return nil, nil
}

// createAssignment reads the owner and the parent a create names: --assignee (or
// -a) sets who the bead is assigned to from creation, and --parent files it under
// another bead. The two owner spellings are refused together, as updateOptions
// refuses the same pair, so neither value is dropped without a word. A create
// that names neither has no assignee and no parent.
func createAssignment(fl parsedRead) (assignee, parent string, err error) {
	if fl.has("--assignee") && fl.has("-a") {
		return "", "", errors.New("create takes --assignee or -a, not both")
	}
	assignee = fl.last("--assignee")
	if fl.has("-a") {
		assignee = fl.last("-a")
	}
	return assignee, fl.last("--parent"), nil
}

// createHandler answers bd create --json for a tracker rig.
func createHandler(env Env, d Decision) int {
	fl, err := parseReadArgs("create", env.Args)
	if err != nil {
		return shimError(env, err)
	}
	if err := refuseUnknownFlags(fl, createFlags, d.Route.Prefix); err != nil {
		return shimError(env, err)
	}
	if !fl.has("--json") {
		return shimError(env, needsJSON("create", d.Route.Prefix))
	}
	if len(fl.operands) > 0 {
		return shimError(env, fmt.Errorf("create takes no operands; %q is not implemented for tracker rig %s", fl.operands[0], d.Route.Prefix))
	}
	title := fl.last("--title")
	if strings.TrimSpace(title) == "" {
		return shimError(env, errors.New("create needs --title"))
	}
	// The seam's create carries the type as bd's deprecated gt:<type> label,
	// not as the issue's type, so only the store's own default can be answered
	// exactly; any other type is refused rather than filed as a task.
	if typ := fl.last("--type"); typ != "" && typ != "task" {
		return shimError(env, fmt.Errorf("create --type %s is not implemented for tracker rig %s: the tracker files every created issue as task", typ, d.Route.Prefix))
	}
	priority, err := readPriority(fl)
	if err != nil {
		return shimError(env, err)
	}
	description, err := createDescription(env, fl)
	if err != nil {
		return shimError(env, err)
	}
	labels, err := createLabels(fl)
	if err != nil {
		return shimError(env, err)
	}
	assignee, parent, err := createAssignment(fl)
	if err != nil {
		return shimError(env, err)
	}
	st, err := openTrackerStore(env, d)
	if err != nil {
		return shimError(env, err)
	}
	is, err := st.Create(beads.CreateOptions{
		Title: title, Priority: priority, Description: description, Acceptance: fl.last("--acceptance"),
		Labels: labels, Assignee: assignee, Parent: parent,
	})
	if err != nil {
		return shimError(env, fmt.Errorf("create %q: %w", title, err))
	}
	answer := bdCreateAnswer{Data: bdCreateRow(is, env.Getenv(ownerEmailEnv)), SchemaVersion: bdSchemaVersion}
	if err := printBDAnswer(env.Stdout, answer); err != nil {
		return shimError(env, err)
	}
	return 0
}

// readPriority reads --priority, which bd spells as 0-4 or P0-P4. A value
// outside that range is refused rather than clamped: a bead filed at the wrong
// priority is work nobody sees.
func readPriority(fl parsedRead) (int, error) {
	if !fl.has("--priority") {
		return defaultCreatePriority, nil
	}
	text := fl.last("--priority")
	trimmed := strings.TrimPrefix(strings.TrimPrefix(text, "P"), "p")
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 0 || n > 4 {
		return 0, fmt.Errorf("--priority %q is not a priority from 0 to 4", text)
	}
	return n, nil
}

// updateHandler answers bd update for a tracker rig: --status (or -s), --title,
// --description (or -d), --body-file, --acceptance, --append-notes,
// --priority (or -p), --assignee (or -a), --add-label, --remove-label and
// --set-labels, each setting its own field, and --if-assignee guards the
// write on the holder and --if-revision on the issue's revision. --claim takes
// the beads for the caller instead (updateClaim).
func updateHandler(env Env, d Decision) int {
	fl, err := parseReadArgs("update", env.Args)
	if err != nil {
		return shimError(env, err)
	}
	if err := refuseUnknownFlags(fl, updateFlags, d.Route.Prefix); err != nil {
		return shimError(env, err)
	}
	if len(fl.operands) == 0 {
		return shimError(env, errors.New("update needs an issue id"))
	}
	if fl.has("--claim") {
		return updateClaim(env, d, fl)
	}
	body, err := updateBody(env, fl)
	if err != nil {
		return shimError(env, err)
	}
	opts, err := updateOptions(fl)
	if err != nil {
		return shimError(env, err)
	}
	if body != nil {
		opts.Description = body
	}
	st, err := openTrackerStore(env, d)
	if err != nil {
		return shimError(env, err)
	}
	return updateIssues(env, st, fl.operands, opts, fl.has("--json"))
}

// errBodyFileConflict refuses a call that names --body-file and a description
// flag too: one description is written, so the other would be dropped.
var errBodyFileConflict = errors.New("cannot specify both --body-file and --description/--body/--message")

// readBodyFile reads the description --body-file names through the file seam,
// so a long description can come from a file rather than a flag. "-" reads
// stdin when Env wires it and is refused when it carries no Stdin; a file that
// cannot be read is refused naming the path. The text is returned as written.
func readBodyFile(env Env, path string) (string, error) {
	if path == "-" && env.Stdin == nil {
		return "", errors.New("--body-file - reads stdin, which the shim does not answer; pass a file path")
	}
	data, err := env.readFile(path)
	if err != nil {
		return "", fmt.Errorf("reading the description file %s: %w", path, err)
	}
	return string(data), nil
}

// updateBody reads the description an update takes from --body-file. It refuses
// a call that also names --description, and a file that holds only blank text
// (refused the way a blank --description is), as readBodyFile refuses stdin and
// an unreadable file. All of these are refused before any write. A nil
// description means the update names no body file.
func updateBody(env Env, fl parsedRead) (*string, error) {
	if !fl.has("--body-file") {
		return nil, nil
	}
	if fl.has("--description") || fl.has("-d") {
		return nil, errBodyFileConflict
	}
	description, err := readBodyFile(env, fl.last("--body-file"))
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(description) == "" {
		return nil, emptyDescriptionError(fl.operands)
	}
	return &description, nil
}

// emptyDescriptionError is the refusal for a blank description. --description and
// a blank --body-file share it, so a caller reads one refusal for either source.
func emptyDescriptionError(ids []string) error {
	return fmt.Errorf("refusing an empty --description for %s: the value is empty or whitespace-only (pass --allow-empty-description if a blank description is intended)", strings.Join(ids, ", "))
}

// updateFieldFlags are the flags that name a field an update changes. An update
// that names none is refused, since bd would change nothing.
var updateFieldFlags = []string{
	"--status", "-s", "--title", "--description", "-d", "--acceptance", "--body-file", "--append-notes", "--priority", "-p",
	"--assignee", "-a", "--add-label", "--remove-label", "--set-labels",
}

// updateOptions maps the flags an update names to the fields it writes, each set
// only when its flag was given. A title that is blank after trimming, a blank
// description, a priority outside 0-4, a --if-revision that is not an integer
// and an update that names no field are refused here, before the store is
// opened, so none of them reaches a write.
// --if-assignee and --if-revision set the write's guards, not fields, so
// neither counts as the field an update changes. The description from
// --body-file is set by updateHandler, not here.
func updateOptions(fl parsedRead) (beads.UpdateOptions, error) {
	var opts beads.UpdateOptions
	if fl.has("--if-revision") {
		text := fl.last("--if-revision")
		revision, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return opts, fmt.Errorf("--if-revision %q is not an integer revision", text)
		}
		opts.IfRevision = &revision
	}
	if !slices.ContainsFunc(updateFieldFlags, fl.has) {
		return opts, errors.New("update needs a field to change")
	}
	// Each field has two spellings, and only one value can be written: a caller
	// who gives both is refused, so neither value is dropped without a word.
	if fl.has("--status") && fl.has("-s") {
		return opts, errors.New("update takes --status or -s, not both")
	}
	if fl.has("--status") || fl.has("-s") {
		status := fl.last("--status")
		if !fl.has("--status") {
			status = fl.last("-s")
		}
		opts.Status = &status
	}
	if fl.has("--assignee") && fl.has("-a") {
		return opts, errors.New("update takes --assignee or -a, not both")
	}
	// An empty --assignee or -a is given and clears the assignee, so has decides
	// whether the field is set; last alone cannot tell "" given from "" missing.
	if fl.has("--assignee") || fl.has("-a") {
		assignee := fl.last("--assignee")
		if !fl.has("--assignee") {
			assignee = fl.last("-a")
		}
		opts.Assignee = &assignee
	}
	if fl.has("--set-labels") && (fl.has("--add-label") || fl.has("--remove-label")) {
		return opts, errors.New("--set-labels cannot be given with --add-label or --remove-label: bd's order for that combination is not recorded")
	}
	labelFlags := []struct {
		name string
		dst  *[]string
	}{{"--add-label", &opts.AddLabels}, {"--remove-label", &opts.RemoveLabels}, {"--set-labels", &opts.SetLabels}}
	for _, lf := range labelFlags {
		if !fl.has(lf.name) {
			continue
		}
		labels, err := updateLabelValues(fl, lf.name)
		if err != nil {
			return opts, err
		}
		*lf.dst = labels
	}
	if fl.has("--title") {
		title := strings.TrimSpace(fl.last("--title"))
		if title == "" {
			return opts, errors.New("title cannot be empty")
		}
		opts.Title = &title
	}
	if fl.has("--description") || fl.has("-d") {
		description := fl.last("--description")
		if !fl.has("--description") {
			description = fl.last("-d")
		}
		if strings.TrimSpace(description) == "" {
			return opts, emptyDescriptionError(fl.operands)
		}
		opts.Description = &description
	}
	if fl.has("--acceptance") {
		acceptance := fl.last("--acceptance")
		opts.Acceptance = &acceptance
	}
	if fl.has("--append-notes") {
		opts.AppendNotes = fl.last("--append-notes")
	}
	priority, err := readUpdatePriority(fl)
	if err != nil {
		return opts, err
	}
	opts.Priority = priority
	if fl.has("--if-assignee") {
		guard := fl.last("--if-assignee")
		opts.IfAssignee = &guard
	}
	return opts, nil
}

// readUpdatePriority reads update's --priority or -p, spelled 0-4 or P0-P4. It is
// separate from create's readPriority because bd words the two refusals
// differently. A value outside the spelling is refused, never clamped. A nil
// priority means the update names none.
func readUpdatePriority(fl parsedRead) (*int, error) {
	text, given := fl.last("--priority"), fl.has("--priority")
	if !given {
		text, given = fl.last("-p"), fl.has("-p")
	}
	if !given {
		return nil, nil
	}
	digits := strings.TrimPrefix(text, "P")
	if len(digits) != 1 || digits[0] < '0' || digits[0] > '4' {
		return nil, fmt.Errorf("invalid priority %q (expected 0-4 or P0-P4, not words like high/medium/low)", text)
	}
	priority := int(digits[0] - '0')
	return &priority, nil
}

// updateLabelValues reads the values a repeatable label flag was given, as bd
// reads them: a value may carry a comma list, each label is trimmed of
// whitespace, an empty label is dropped and a label already seen is dropped, so
// each label keeps the place of its first occurrence in argv order. A flag whose
// labels are all empty names none, and is refused rather than sent as an update
// that changes nothing.
func updateLabelValues(fl parsedRead, name string) ([]string, error) {
	var labels []string
	seen := map[string]bool{}
	for _, value := range fl.values(name) {
		for _, label := range strings.Split(value, ",") {
			label = strings.TrimSpace(label)
			if label == "" || seen[label] {
				continue
			}
			seen[label] = true
			labels = append(labels, label)
		}
	}
	if len(labels) == 0 {
		return nil, fmt.Errorf("%s names no label", name)
	}
	return labels, nil
}

// updateIssues writes opts to ids one at a time, as bd does: a refused id is
// reported and the rest still run. bd exits 13 only when every failure was a
// guard that did not hold, and 1 when any failure was another kind.
//
// Each id is read before its write, so a refused id is named and nothing is
// written for it. The bead is read back after the write, and the read-back is
// what the answer reports: with jsonOut, bd prints no line per bead, and the
// beads read back print once, as one envelope, in argv order. Otherwise bd's
// line names the bead by the title it has after the update. A bead whose write
// or read-back fails is left out and reported on stderr, and when no bead was
// kept nothing is printed.
func updateIssues(env Env, st writeStore, ids []string, opts beads.UpdateOptions, jsonOut bool) int {
	failures, guards := 0, 0
	var kept []bdShowIssue
	for _, id := range ids {
		if _, err := st.Show(id); err != nil {
			failures++
			fmt.Fprintf(env.Stderr, "bdshim: update %s: %v\n", id, err)
			continue
		}
		var row bdShowIssue
		var after *beads.Issue
		err := st.Update(id, opts)
		if err == nil && jsonOut {
			row, err = readBackRow(st, id)
		}
		if err == nil && !jsonOut {
			after, err = st.Show(id)
		}
		if err != nil {
			failures++
			if isGuardFailure(err) {
				guards++
			}
			fmt.Fprintf(env.Stderr, "bdshim: update %s: %v\n", id, err)
			continue
		}
		if jsonOut {
			kept = append(kept, row)
			continue
		}
		if _, err := fmt.Fprintf(env.Stdout, "✓ Updated issue: %s — %s\n", id, after.Title); err != nil {
			return shimError(env, fmt.Errorf("writing bd's answer: %w", err))
		}
	}
	if jsonOut && len(kept) > 0 {
		if err := printBDAnswer(env.Stdout, bdShowAnswer{Data: kept, SchemaVersion: bdSchemaVersion}); err != nil {
			return shimError(env, err)
		}
	}
	switch {
	case failures == 0:
		return 0
	case guards == failures:
		return bdGuardExit
	}
	return bdFailureExit
}

// updateClaim answers bd update --claim for a tracker rig. --claim names no
// field, so any other flag, --json included, is refused by name before the store
// is opened. The caller is BD_ACTOR, else BEADS_ACTOR, as bd reads it.
func updateClaim(env Env, d Decision, fl parsedRead) int {
	for _, name := range fl.order {
		if name != "--claim" {
			return shimError(env, fmt.Errorf("update --claim with %s is not implemented for tracker rig %s", name, d.Route.Prefix))
		}
	}
	caller := env.Getenv("BD_ACTOR")
	if caller == "" {
		caller = env.Getenv("BEADS_ACTOR")
	}
	st, err := openTrackerStore(env, d)
	if err != nil {
		return shimError(env, err)
	}
	return claimIssues(env, st, fl.operands, caller)
}

// claimIssues takes each id for caller, as bd's update --claim does: the bead
// goes to in_progress and is assigned to caller. A bead the caller already holds
// in progress is bd's idempotent success and nothing is written; the holder is
// the caller under any spelling sameActor accepts. A bead another actor holds is
// refused by name, and a closed bead is not claimable. Any other bead is claimed
// by a write that carries the status and the assignee it was read with, so two
// claimants of one bead cannot both win: the loser's write is refused, and bd's
// exit 1 is its answer. An empty caller is refused before any read.
func claimIssues(env Env, st writeStore, ids []string, caller string) int {
	if caller == "" {
		return shimError(env, errors.New("--claim needs an actor"))
	}
	inProgress := "in_progress"
	failures := 0
	for _, id := range ids {
		is, err := st.Show(id)
		if err != nil {
			failures++
			fmt.Fprintf(env.Stderr, "bdshim: update %s: %v\n", id, err)
			continue
		}
		if sameActor(is.Assignee, caller) && is.Status == inProgress {
			if _, err := fmt.Fprintf(env.Stdout, "✓ Updated issue: %s — %s\n", id, is.Title); err != nil {
				return shimError(env, fmt.Errorf("writing bd's answer: %w", err))
			}
			continue
		}
		if is.Assignee != "" && !sameActor(is.Assignee, caller) {
			failures++
			fmt.Fprintf(env.Stderr, "bdshim: update %s: %s\n", id, heldClaimMessage(is))
			continue
		}
		if is.Status == "closed" {
			failures++
			fmt.Fprintf(env.Stderr, "bdshim: update %s: issue not claimable: status %s\n", id, is.Status)
			continue
		}
		// An empty status would leave the status guard absent, so it is refused
		// rather than written unguarded.
		if is.Status == "" {
			failures++
			fmt.Fprintf(env.Stderr, "bdshim: update %s: the bead has no status to guard the claim on\n", id)
			continue
		}
		holder := is.Assignee
		err = st.Update(id, beads.UpdateOptions{
			Status: &inProgress, Assignee: &caller, IfStatus: is.Status, IfAssignee: &holder,
		})
		if err != nil {
			failures++
			fmt.Fprintf(env.Stderr, "bdshim: update %s: %v\n", id, err)
			continue
		}
		if _, err := fmt.Fprintf(env.Stdout, "✓ Updated issue: %s — %s\n", id, is.Title); err != nil {
			return shimError(env, fmt.Errorf("writing bd's answer: %w", err))
		}
	}
	if failures == 0 {
		return 0
	}
	return bdFailureExit
}

// heldClaimMessage is bd's refusal of a bead another actor holds: a bead that is
// still open says how to reach the holder, and one that is not open names the
// holder only.
func heldClaimMessage(is *beads.Issue) string {
	if is.Status == "open" {
		return fmt.Sprintf(`issue already claimed: already assigned to "%s" — coordinate with the holder; if their claim is abandoned (crashed agent), lease expiry will surface it for bd reclaim`, is.Assignee)
	}
	return "issue already claimed by " + is.Assignee
}

// sameActor reports whether a and b name one actor. bd's actorMatches does: an
// actor written with a dot, a hyphen or an underscore for its separator is the
// same actor as one written with another of them, so a claim cannot be refused
// as held by a second actor when the holder is the caller in another spelling.
func sameActor(a, b string) bool {
	return a == b || canonicalActor(a) == canonicalActor(b)
}

// canonicalActor is the form sameActor compares. Each maximal run of '.', '_' and
// '-' becomes one '_', except the two-byte run "--", which becomes '/', so that
// gastown--mayor and gastown/mayor are one actor while gastown__mayor is not.
// The empty name stays empty, so an absent actor never matches a present one.
func canonicalActor(s string) string {
	isSeparator := func(c byte) bool { return c == '.' || c == '_' || c == '-' }
	var b strings.Builder
	for i := 0; i < len(s); {
		if !isSeparator(s[i]) {
			b.WriteByte(s[i])
			i++
			continue
		}
		j := i
		for j < len(s) && isSeparator(s[j]) {
			j++
		}
		if j-i == 2 && s[i] == '-' && s[i+1] == '-' {
			b.WriteByte('/')
		} else {
			b.WriteByte('_')
		}
		i = j
	}
	return b.String()
}

// readBackRow reads id back after its write and answers it as bd's update --json
// does: a show row with the dependency list dropped.
func readBackRow(st readStore, id string) (bdShowIssue, error) {
	rows, err := showRows(st, []string{id}, false)
	if err != nil {
		return bdShowIssue{}, err
	}
	row := rows[0]
	row.Dependencies = nil
	return row, nil
}

// closeHandler answers bd close for a tracker rig.
func closeHandler(env Env, d Decision) int {
	fl, err := parseReadArgs("close", env.Args)
	if err != nil {
		return shimError(env, err)
	}
	if err := refuseUnknownFlags(fl, closeFlags, d.Route.Prefix); err != nil {
		return shimError(env, err)
	}
	if len(fl.operands) == 0 {
		return shimError(env, errors.New("close needs an issue id"))
	}
	st, err := openTrackerStore(env, d)
	if err != nil {
		return shimError(env, err)
	}
	if fl.has("--if-assignee") {
		guard := fl.last("--if-assignee")
		return closeGuardedIssues(env, st, fl.operands, fl.last("--reason"), &guard)
	}
	return closeIssues(env, st, fl.operands, fl.last("--reason"))
}

// closeGuardedIssues closes ids through Update with the assignee guard set (the
// tracker's close route takes no guard); a failed guard exits 13 and a partial
// batch exits 0, as closeIssues does.
func closeGuardedIssues(env Env, st writeStore, ids []string, reason string, guard *string) int {
	if reason == "" {
		reason = closeReasonDefault
	}
	closed := "closed"
	failures, guards, closedCount := 0, 0, 0
	for _, id := range ids {
		if err := st.Update(id, beads.UpdateOptions{Status: &closed, IfAssignee: guard}); err != nil {
			failures++
			if isGuardFailure(err) {
				guards++
			}
			fmt.Fprintf(env.Stderr, "bdshim: close %s: %v\n", id, err)
			continue
		}
		closedCount++
		if code := closeLine(env, id, reason); code != 0 {
			return code
		}
	}
	switch {
	case failures == 0, closedCount > 0:
		return 0
	case guards == failures:
		return bdGuardExit
	}
	return bdFailureExit
}

// closeIssues closes ids the way bd does: every id the store accepts is
// reported, every id it refuses is reported and the rest still close, and a
// batch that closed some of its ids but not all exits 0. A caller from the
// environment closes as that actor; a store that cannot name one is refused.
func closeIssues(env Env, st writeStore, ids []string, reason string) int {
	if reason == "" {
		reason = closeReasonDefault
	}
	caller := ""
	if env.Getenv != nil {
		caller = env.Getenv("BD_ACTOR")
		if caller == "" {
			caller = env.Getenv("BEADS_ACTOR")
		}
	}
	closer, canName := st.(actorCloser)
	if v, ok := st.(bdView); ok {
		closer, canName = v.Store.(actorCloser)
	}
	var err error
	if caller == "" {
		err = st.CloseWithReason(reason, ids...)
	} else if canName {
		err = closer.CloseAs(caller, reason, ids...)
	} else {
		fmt.Fprintf(env.Stderr, "bdshim: close %s: the store cannot close issues as actor %q\n", strings.Join(ids, " "), caller)
		return bdFailureExit
	}
	var partial *beads.PartialCloseError
	switch {
	case err == nil:
		for _, id := range ids {
			if code := closeLine(env, id, reason); code != 0 {
				return code
			}
		}
		return 0
	case errors.As(err, &partial):
		refusal := partial.Err
		if refusal == nil {
			refusal = beads.ErrCloseRefused
		}
		// The refusal is reported before the close lines, so an answer stream
		// that refuses a write cannot drop the ids that stayed open and why.
		fmt.Fprintf(env.Stderr, "bdshim: close %s: %v\n", strings.Join(partial.NotClosed, " "), refusal)
		for _, id := range partial.Closed {
			if code := closeLine(env, id, reason); code != 0 {
				return code
			}
		}
		// bd's 0 is for a batch that closed some of its ids; one that closed
		// none is the failure a single refused close is.
		if len(partial.Closed) > 0 {
			return 0
		}
		if isGuardFailure(refusal) {
			return bdGuardExit
		}
		return bdFailureExit
	}
	fmt.Fprintf(env.Stderr, "bdshim: close %s: %v\n", strings.Join(ids, " "), err)
	if isGuardFailure(err) {
		return bdGuardExit
	}
	return bdFailureExit
}

// closeLine writes bd's close line for one id. A stream that refuses the write
// is the shim's error, not a close the caller does not hear about.
func closeLine(env Env, id, reason string) int {
	if _, err := fmt.Fprintf(env.Stdout, "✓ Closed %s: %s\n", id, reason); err != nil {
		return shimError(env, fmt.Errorf("writing bd's answer: %w", err))
	}
	return 0
}

// reopenHandler answers bd reopen for a tracker rig.
func reopenHandler(env Env, d Decision) int {
	fl, err := parseReadArgs("reopen", env.Args)
	if err != nil {
		return shimError(env, err)
	}
	if err := refuseUnknownFlags(fl, reopenFlags, d.Route.Prefix); err != nil {
		return shimError(env, err)
	}
	if len(fl.operands) == 0 {
		return shimError(env, errors.New("reopen needs an issue id"))
	}
	st, err := openTrackerStore(env, d)
	if err != nil {
		return shimError(env, err)
	}
	return reopenIssues(env, st, fl.operands)
}

// reopenIssues returns ids to open status. An id that is already open is a no-op
// bd reports nothing for (the recorded golden), and one it did reopen gets bd's
// line.
func reopenIssues(env Env, st writeStore, ids []string) int {
	open := "open"
	failures := 0
	for _, id := range ids {
		is, err := st.Show(id)
		if err != nil {
			failures++
			fmt.Fprintf(env.Stderr, "bdshim: reopen %s: %v\n", id, err)
			continue
		}
		if is.Status == open {
			continue
		}
		if err := st.Update(id, beads.UpdateOptions{Status: &open}); err != nil {
			failures++
			fmt.Fprintf(env.Stderr, "bdshim: reopen %s: %v\n", id, err)
			continue
		}
		if _, err := fmt.Fprintf(env.Stdout, "✓ Reopened %s\n", id); err != nil {
			return shimError(env, fmt.Errorf("writing bd's answer: %w", err))
		}
	}
	if failures == 0 {
		return 0
	}
	return bdFailureExit
}
