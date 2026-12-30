package bdshim

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/backend"
)

// The first read handlers: show, list and children for a tracker rig
// (gt-p85pw.94). Each answers the flags in its spec and refuses any other flag
// by name, so a caller never reads a filtered answer as an unfiltered one. The
// store is opened through the backend seam, from the route the router chose, so
// this package holds no second tracker client.

// The flag set each read verb answers. show's --include-comments prints the
// comments the row still counts; --flat and --no-pager choose how bd renders a
// list; the shim always prints the flat JSON shape the goldens hold, so they
// are accepted and change nothing.
var (
	showFlags     = readFlagSpec{"--json": {}, "--include-comments": {}}
	childrenFlags = readFlagSpec{"--json": {}}
	listFlags     = readFlagSpec{
		"--json": {}, "--flat": {}, "--no-pager": {}, "--include-infra": {}, "--all": {},
		"--status": {}, "--limit": {}, "--parent": {}, "--type": {}, "--label": {}, "--id": {},
	}
)

// readFlagSpec is the set of flags one read verb answers. A flag outside the
// set is refused, never ignored. Whether a flag takes a value is bd's own table
// (takesValue, flags.go), so parsing and this set cannot disagree about a
// flag's shape.
type readFlagSpec map[string]struct{}

// parsedRead is a read command's flags and operands.
type parsedRead struct {
	// flags holds the values given for each flag, in argv order; a boolean
	// flag's entry is empty.
	flags map[string][]string
	// order is the flags as they first appeared, so a refusal names the first
	// unrecognized one as the caller wrote it.
	order []string
	// operands are the tokens after the command's own words.
	operands []string
}

func (p parsedRead) has(name string) bool { return len(p.flags[name]) > 0 }

func (p parsedRead) values(name string) []string { return p.flags[name] }

// last returns the last value given for a flag, or "" when it was not given.
func (p parsedRead) last(name string) string {
	values := p.flags[name]
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}

// allowsEmptyValue reports whether a flag may take an empty value. update's
// --assignee and -a may: an empty value there clears the assignee. update's
// --if-assignee may too: an empty guard means the bead must be unassigned.
// update's --notes may: an empty value clears the notes. Every other flag
// refuses an empty value.
func allowsEmptyValue(command, name string) bool {
	switch command {
	case "update":
		return name == "--assignee" || name == "-a" || name == "--if-assignee" || name == "--notes"
	}
	return false
}

// attachedValueFlags holds the flags a command answers only as --name=value.
// They are flags gt sends that bd 1.2.2's recorded help (valueFlags) does not
// list, so they stay out of that table. parseReadArgs refuses the flag when it
// is given without an attached value.
var attachedValueFlags = map[string]map[string]bool{
	"update": {"--if-revision": true},
}

// canonicalFlag maps list's -l and -n to the long flags they answer as; any
// other name is returned as given.
func canonicalFlag(command, name string) string {
	switch {
	case command == "list" && name == "-l":
		return "--label"
	case command == "list" && name == "-n":
		return "--limit"
	}
	return name
}

// parseReadArgs reads args for the command path, which is the first len(words)
// operands. Whether a flag takes a value is bd's own table, so a flag this
// verb refuses still keeps its value from being read as an operand.
func parseReadArgs(command string, args []string) (parsedRead, error) {
	out := parsedRead{flags: map[string][]string{}}
	words := len(strings.Fields(command))
	pastSeparator := false
	pending := "" // a value flag whose value is the next token
	for _, arg := range args {
		switch {
		case pending != "":
			if arg == "" && !allowsEmptyValue(command, pending) {
				return out, fmt.Errorf("flag %s needs a value", pending)
			}
			name := canonicalFlag(command, pending)
			out.flags[name] = append(out.flags[name], arg)
			pending = ""
		case pastSeparator:
			out.operands = append(out.operands, arg)
		case arg == "--":
			pastSeparator = true
		case isFlag(arg):
			typed, value, inline := strings.Cut(arg, "=")
			takes := takesValue(command, typed)
			name := canonicalFlag(command, typed)
			if _, seen := out.flags[name]; !seen {
				out.order = append(out.order, name)
			}
			switch {
			case takes && inline:
				if value == "" && !allowsEmptyValue(command, name) {
					return out, fmt.Errorf("flag %s needs a value", typed)
				}
				out.flags[name] = append(out.flags[name], value)
			case takes:
				pending = typed
			case inline && attachedValueFlags[command][name]:
				out.flags[name] = append(out.flags[name], value)
			case attachedValueFlags[command][name]:
				return out, fmt.Errorf("flag %s takes its value attached: %s=<value>", name, name)
			case inline:
				return out, fmt.Errorf("flag %s takes no value", name)
			default:
				out.flags[name] = append(out.flags[name], "")
			}
		case words > 0:
			words--
		default:
			out.operands = append(out.operands, arg)
		}
	}
	if pending != "" {
		return out, fmt.Errorf("flag %s needs a value", pending)
	}
	return out, nil
}

// refuseUnknownFlags refuses the first flag outside the verb's flag spec,
// naming it and the rig. A spec flag that takes a value may not be given
// without one; parseReadArgs already refused that.
func refuseUnknownFlags(fl parsedRead, spec readFlagSpec, prefix string) error {
	for _, name := range fl.order {
		if _, ok := spec[name]; !ok {
			return fmt.Errorf("flag %s is not implemented for tracker rig %s", name, prefix)
		}
	}
	return nil
}

// openTrackerStore opens the store the route names, through the backend seam,
// in the town the router found. The walk up to the town is Decide's, so this
// reads no working directory of its own: a handler answers in the town the
// command was routed in, whatever directory the process is in. The store comes
// back as bdView, so every handler renders bd's answer.
func openTrackerStore(env Env, d Decision) (backend.Store, error) {
	if d.TownRoot == "" {
		return nil, fmt.Errorf("the command reached tracker rig %s with no town root, so its store cannot be opened", d.Route.Prefix)
	}
	st, err := backend.Open(d.TownRoot, routeBeadsDir(d.TownRoot, d.Route), backend.FromEnv(env.Getenv))
	if err != nil {
		return nil, err
	}
	return bdView{st}, nil
}

// bdNotFoundStatus is bd's exit status for a not_found failure in machine mode.
const bdNotFoundStatus = 20

// bdErrorAnswer is bd's machine-mode failure envelope: a caller reads the kind.
type bdErrorAnswer struct {
	SchemaVersion   int `json:"schema_version"`
	ContractVersion int `json:"contract_version"`
	Data            any `json:"data"`
	Pagination      any `json:"pagination"`
	Error           struct {
		Kind    string `json:"kind"`
		Message string `json:"message"`
	} `json:"error"`
}

// shimError prints one of the shim's own messages and returns its exit code.
// Under BD_MACHINE=1 it also writes bd's typed failure to stdout: not_found at
// exit 20 for a missing bead, internal at exit 1 for anything else.
func shimError(env Env, err error) int {
	fmt.Fprintf(env.Stderr, "bdshim: %v\n", err)
	if env.Getenv == nil || env.Getenv("BD_MACHINE") != "1" {
		return 1
	}
	answer := bdErrorAnswer{SchemaVersion: bdSchemaVersion, ContractVersion: bdContractVersion}
	answer.Error.Kind, answer.Error.Message = "internal", err.Error()
	code := 1
	if errors.Is(err, beads.ErrNotFound) {
		answer.Error.Kind, code = "not_found", bdNotFoundStatus
	}
	if werr := printBDAnswer(env.Stdout, answer); werr != nil {
		fmt.Fprintf(env.Stderr, "bdshim: writing the failure: %v\n", werr)
		return 1
	}
	return code
}

// needsJSON is the refusal for a plain-text verb on a tracker rig. The tracker
// answers in JSON only, so the sentence names --json as the way to an answer.
func needsJSON(verb, prefix string) error {
	return fmt.Errorf("%s without --json is not implemented for tracker rig %s; the tracker answers in JSON only, so add --json", verb, prefix)
}

// showHandler answers bd show --json for a tracker rig.
func showHandler(env Env, d Decision) int {
	fl, err := parseReadArgs("show", env.Args)
	if err != nil {
		return shimError(env, err)
	}
	if err := refuseUnknownFlags(fl, showFlags, d.Route.Prefix); err != nil {
		return shimError(env, err)
	}
	if !fl.has("--json") {
		return shimError(env, needsJSON("show", d.Route.Prefix))
	}
	if len(fl.operands) == 0 {
		return shimError(env, errors.New("show needs an issue id"))
	}
	st, err := openTrackerStore(env, d)
	if err != nil {
		return shimError(env, err)
	}
	rows, err := showRows(st, fl.operands, fl.has("--include-comments"))
	if err != nil {
		return shimError(env, err)
	}
	if err := printBDAnswer(env.Stdout, bdShowAnswer{Data: rows, SchemaVersion: bdSchemaVersion}); err != nil {
		return shimError(env, err)
	}
	return 0
}

// readStore is the part of a rig's store the read rows use. The handlers open
// the full backend.Store; the narrow interface lets a test drive each read's
// failure without a tracker server.
type readStore interface {
	ShowMultiple(ids []string) (map[string]*beads.Issue, error)
	List(opts beads.ListOptions) ([]*beads.Issue, error)
	Children(parentID string) ([]*beads.Issue, error)
	Comments(id string) ([]beads.Comment, error)
}

// showRows answers every issue a show command names. The named beads are read
// in one call and the beads they depend on in a second, so the answer costs two
// reads however many ids the command names; only the comments, which the store
// answers per issue, are read per id. includeComments prints those comments
// instead of bd's comments_omitted marker; the read is made either way, so the
// count and a failed read are the same with and without the flag.
func showRows(st readStore, ids []string, includeComments bool) ([]bdShowIssue, error) {
	issues, err := st.ShowMultiple(ids)
	if err != nil {
		return nil, fmt.Errorf("show %s: %w", strings.Join(ids, " "), err)
	}
	var depIDs []string
	for _, id := range ids {
		is, ok := issues[id]
		if !ok {
			return nil, fmt.Errorf("show %s: %w", id, beads.ErrNotFound)
		}
		for _, dep := range is.Dependencies {
			depIDs = append(depIDs, dep.ID)
		}
	}
	targets, err := st.ShowMultiple(depIDs)
	if err != nil {
		return nil, fmt.Errorf("show %s: reading the beads they depend on: %w", strings.Join(ids, " "), err)
	}
	rows := make([]bdShowIssue, 0, len(ids))
	for _, id := range ids {
		comments, err := st.Comments(id)
		if err != nil {
			return nil, fmt.Errorf("show %s: reading its comments: %w", id, err)
		}
		row, err := bdShowRow(issues[id], targets, len(comments))
		if err != nil {
			return nil, err
		}
		if includeComments {
			row.Comments = comments
			row.CommentsOmitted = false
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// listHandler answers bd list --json for a tracker rig.
func listHandler(env Env, d Decision) int {
	fl, err := parseReadArgs("list", env.Args)
	if err != nil {
		return shimError(env, err)
	}
	if err := refuseUnknownFlags(fl, listFlags, d.Route.Prefix); err != nil {
		return shimError(env, err)
	}
	if !fl.has("--json") {
		return shimError(env, needsJSON("list", d.Route.Prefix))
	}
	if len(fl.operands) > 0 {
		return shimError(env, fmt.Errorf("list takes no operands; %q is not implemented for tracker rig %s", fl.operands[0], d.Route.Prefix))
	}
	opts, err := readListOptions(fl)
	if err != nil {
		return shimError(env, err)
	}
	st, err := openTrackerStore(env, d)
	if err != nil {
		return shimError(env, err)
	}
	issues, err := st.List(opts)
	if err != nil {
		return shimError(env, fmt.Errorf("list: %w", err))
	}
	rows, err := listRows(st, issues)
	if err != nil {
		return shimError(env, err)
	}
	if err := printBDAnswer(env.Stdout, bdListAnswer{Data: rows, SchemaVersion: bdSchemaVersion}); err != nil {
		return shimError(env, err)
	}
	return 0
}

// childrenHandler answers bd children --json for a tracker rig.
func childrenHandler(env Env, d Decision) int {
	fl, err := parseReadArgs("children", env.Args)
	if err != nil {
		return shimError(env, err)
	}
	if err := refuseUnknownFlags(fl, childrenFlags, d.Route.Prefix); err != nil {
		return shimError(env, err)
	}
	if !fl.has("--json") {
		return shimError(env, needsJSON("children", d.Route.Prefix))
	}
	if len(fl.operands) != 1 {
		return shimError(env, errors.New("children needs one parent id"))
	}
	st, err := openTrackerStore(env, d)
	if err != nil {
		return shimError(env, err)
	}
	kids, err := st.Children(fl.operands[0])
	if err != nil {
		return shimError(env, fmt.Errorf("children of %s: %w", fl.operands[0], err))
	}
	rows, err := childrenRows(st, kids)
	if err != nil {
		return shimError(env, err)
	}
	if err := printBDAnswer(env.Stdout, bdListAnswer{Data: rows, SchemaVersion: bdSchemaVersion}); err != nil {
		return shimError(env, err)
	}
	return 0
}

// listRows renders the issues a list read answered as bd's rows. The list read
// fills each row's comment count; one more read answers every row's links,
// which bd prints as the dependencies array and counts itself.
func listRows(st readStore, issues []*beads.Issue) ([]bdListIssue, error) {
	full, err := rowDependencies(st, issues)
	if err != nil {
		return nil, err
	}
	rows := make([]bdListIssue, 0, len(issues))
	for _, is := range issues {
		rows = append(rows, bdListRow(full[is.ID], is.CommentCount))
	}
	return rows, nil
}

// childrenRows renders the children a children read answered as bd's rows. A
// children read fills no comment count, and the store answers one only per
// issue, so each child's comments are read once; its links come from the one
// read rowDependencies makes for the whole page.
func childrenRows(st readStore, kids []*beads.Issue) ([]bdListIssue, error) {
	full, err := rowDependencies(st, kids)
	if err != nil {
		return nil, err
	}
	rows := make([]bdListIssue, 0, len(kids))
	for _, is := range kids {
		comments, err := st.Comments(is.ID)
		if err != nil {
			return nil, fmt.Errorf("reading %s's comments: %w", is.ID, err)
		}
		rows = append(rows, bdListRow(full[is.ID], len(comments)))
	}
	return rows, nil
}

// rowDependencies reads every listed issue by id in one call and returns the
// full rows, which carry the links a list row prints. A listed issue the read
// does not answer is refused rather than printed without its links, which
// would undercount what the row's counts state.
func rowDependencies(st readStore, issues []*beads.Issue) (map[string]*beads.Issue, error) {
	ids := make([]string, len(issues))
	for i, is := range issues {
		ids[i] = is.ID
	}
	full, err := st.ShowMultiple(ids)
	if err != nil {
		return nil, fmt.Errorf("reading the listed beads: %w", err)
	}
	for _, id := range ids {
		if _, ok := full[id]; !ok {
			return nil, fmt.Errorf("the store listed %s and then did not answer it", id)
		}
	}
	return full, nil
}

// readListOptions maps the flags the handler answers to the store's list
// filter. A combination the goldens do not cover is refused rather than given
// one flag's meaning.
func readListOptions(fl parsedRead) (beads.ListOptions, error) {
	var opts beads.ListOptions
	if fl.has("--all") && fl.has("--status") {
		return opts, errors.New("list --all together with --status is not implemented: name one of them")
	}
	if fl.has("--all") {
		opts.Status = "all"
	}
	if status := fl.last("--status"); status != "" {
		opts.Status = status
	}
	opts.Parent = fl.last("--parent")
	opts.IssueType = fl.last("--type")
	opts.Labels = fl.values("--label")
	opts.IDs = fl.values("--id")
	opts.IncludeInfra = fl.has("--include-infra")
	if fl.has("--limit") {
		n, err := strconv.Atoi(fl.last("--limit"))
		if err != nil || n < 0 {
			return opts, fmt.Errorf("--limit %q is not a count of results", fl.last("--limit"))
		}
		opts.Limit = n
	}
	return opts, nil
}
