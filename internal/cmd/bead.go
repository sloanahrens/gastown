package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/lock"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// bead.go is `gt bead`, the agent's write surface on beads (deep review D1
// rule 6, gt-7iwy0.8). Agent prose may name only read-only bd commands; every
// write an agent makes goes through one of these verbs, so gt holds the
// invariants bd alone cannot: cross-rig filing through the rig's own
// database (never bd --repo, be-6mk), an atomic claim, no reset of work
// submitted for landing, and the gt-6hmz close-time invariant on the bead a
// polecat branch was cut for.

var beadCmd = &cobra.Command{
	Use:     "bead",
	GroupID: GroupWork,
	Short:   "Read, file, edit, claim, comment on and close beads",
	Long: `Verbs on beads, for agents and humans alike.

Read:

  gt bead show <id> [flags]            Show a bead's details, as 'gt show' does
  gt bead comments <id> [flags]        Print a bead's comments, oldest first
  gt bead list                         List this project's open beads, one line each
  gt bead ready                        List this project's ready beads, one line each

Write with these:

  gt bead create "title"               File a bead (--rig <rig> files in another rig)
  gt bead note <id> "findings"         Append to the bead's notes
  gt bead update <id> --title=...      Edit title, priority, labels, acceptance
  gt bead tick <id> "<box text>"       Tick one acceptance box, named by its text
  gt bead claim <id>                   Claim a bead (in_progress, assigned to you)
  gt bead reset <id> --reason=...      Return an orphaned claim to open
  gt bead comment <id> "text"          Add a comment
  gt bead review <id> PASS|FAIL        Record an overseer review of its landed head
  gt bead review <id> FAIL --finding=<id>
                                       Fail it, naming the finding bead it broke
  gt bead review <id> WAIVED|AUDITED --reason=...
                                       Clear its risk-path item without a PASS
  gt bead dep add <issue> <needs>      <issue> depends on <needs>
  gt bead dep remove <issue> <needs>   Drop that dependency
  gt bead close <id> --reason=...      Close beads
  gt bead reopen <id>...               Return beads to open

Read across every rig with 'gt bead search':

  gt bead search <words...>            Search all rigs' beads, grouped by rig`,
	RunE: requireSubcommand,
}

var (
	beadResetReason string
	beadCloseReason string
)

var beadCreateCmd = &cobra.Command{
	Use:   "create [title]",
	Short: "File a bead",
	Long: `File a bead in this rig's database, or in another rig's with --rig.

--rig names a rig (or hq for town beads) and files through that rig's own
database: never cd elsewhere or pass bd --repo (be-6mk). --type records the
kind as a gt:<type> label.

--acceptance sets the criteria block on the new bead, so a follow-up that
needs one is a single command rather than create-then-update.

A bead a work pass will dispatch carries five sections — Goal (what exists
after it lands), Constraints (the files to change, and what must not change),
Out of scope, Gate (what the landing gate runs) and Size — so the spec
dispatcher slots it instead of holding it unshaped.

Examples:
  gt bead create "Add --acceptance" --acceptance="- [ ] the flag sets the field"
  gt bead create --rig=beads "bd CLI: slow query on list" -q   # file in another rig
  gt bead create "Fix-merge PR #1234" -l pr-review -q   # print only the ID`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		r, err := beadCreateRequestFrom(cmd.Flags(), args)
		if err != nil {
			return err
		}
		return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.create(r) })
	},
}

// beadCreateRequestFrom maps the create verb's flags and title argument to
// the request it acts on. acceptanceSet records an explicitly given
// --acceptance, so create can refuse a blank one the store would drop.
func beadCreateRequestFrom(f *pflag.FlagSet, args []string) (beadCreateRequest, error) {
	title, _ := f.GetString("title")
	if len(args) == 1 {
		if title != "" {
			return beadCreateRequest{}, fmt.Errorf("give the title once: as an argument or --title")
		}
		title = args[0]
	}
	kind, _ := f.GetString("type")
	priority, _ := f.GetInt("priority")
	labels, _ := f.GetStringArray("label")
	description, _ := f.GetString("description")
	acceptance, _ := f.GetString("acceptance")
	parent, _ := f.GetString("parent")
	rig, _ := f.GetString("rig")
	quiet, _ := f.GetBool("quiet")
	asJSON, _ := f.GetBool("json")
	return beadCreateRequest{
		title: title, kind: kind, priority: priority,
		labels: labels, description: description,
		acceptance: acceptance, acceptanceSet: f.Changed("acceptance"),
		parent: parent, rig: rig,
		quiet: quiet, json: asJSON,
	}, nil
}

var beadNoteCmd = &cobra.Command{
	Use:   "note <id> <text>",
	Short: "Append to a bead's notes",
	Long: `Append text to a bead's notes, on a new line after any notes it has.

Notes survive your session: persist findings there as you go.

Example:
  gt bead note gt-abc "Findings so far: the retry loop never resets"`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.note(args[0], args[1]) })
	},
}

var beadUpdateCmd = &cobra.Command{
	Use:   "update <id>",
	Short: "Edit a bead's title, priority, labels or acceptance criteria",
	Long: `Edit a bead's title, priority, labels or acceptance criteria.

Status moves through the other verbs: claim, reset, close, reopen. Notes
append through 'gt bead note'.

--acceptance takes the whole criteria block, replacing what the bead had, so
use it to amend the criteria. To tick a box your work satisfies, use
'gt bead tick', which reads the field at that moment and flips only that box.
gt done refuses a submit while any '- [ ]' line is left.

Examples:
  gt bead update gt-abc --title="DISPROVEN: <claim>; <what shipped>"
  gt bead update gt-abc --add-label=needs-review --priority=1
  gt bead update gt-abc --acceptance="- [ ] the refusal names the verb"
  gt bead tick gt-abc "the refusal names the verb"`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.update(args[0], beadUpdateOptions(cmd.Flags())) })
	},
}

// beadUpdateOptions maps the update verb's flags to the store options. A flag
// that was not given stays nil, so an omitted --acceptance leaves the
// criteria alone while an explicitly blank one is refused (gt-9smgr).
func beadUpdateOptions(f *pflag.FlagSet) beads.UpdateOptions {
	var opts beads.UpdateOptions
	if f.Changed("title") {
		title, _ := f.GetString("title")
		opts.Title = &title
	}
	if f.Changed("priority") {
		priority, _ := f.GetInt("priority")
		opts.Priority = &priority
	}
	if f.Changed("acceptance") {
		acceptance, _ := f.GetString("acceptance")
		opts.Acceptance = &acceptance
	}
	opts.AddLabels, _ = f.GetStringArray("add-label")
	opts.RemoveLabels, _ = f.GetStringArray("remove-label")
	// The pairs go to bd as written: it reads "key=value" itself and refuses a
	// pair it cannot, which is one rule for the flag and for the verbs.
	opts.SetMetadata, _ = f.GetStringArray("set-metadata")
	opts.UnsetMetadata, _ = f.GetStringArray("unset-metadata")
	return opts
}

var beadTickCmd = &cobra.Command{
	Use:   "tick <id> <box text>",
	Short: "Tick one acceptance box, named by its text",
	Long: fmt.Sprintf(`Tick one unchecked acceptance box. The box is named by its text (what
follows its '[ ] '), and the field is re-read when the tick runs, so a box
another writer added since you read the criteria is kept. Every other line
keeps its bytes. If another writer changes the criteria between that read and
the write, the tick re-reads and tries again, up to %d writes, then reports
the conflict and writes nothing more.

A box whose text is no longer in the field refuses, and the refusal prints
the criteria as they now stand. A box already ticked is left as it is.

Example:
  gt bead tick gt-abc "make lint && make gate pass"`, tickAttempts),
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.tick(args[0], args[1]) })
	},
}

var beadClaimCmd = &cobra.Command{
	Use:   "claim <id>",
	Short: "Claim a bead: in_progress, assigned to you",
	Long: `Claim a bead: set it in_progress and assign it to you, atomically.

A bead that is unassigned, or already yours, is claimed. One held by another
agent is refused.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.claim(args[0]) })
	},
}

var beadResetCmd = &cobra.Command{
	Use:   "reset <id>",
	Short: "Return an orphaned claim to open",
	Long: `Return a bead whose holder is gone to open with no assignee, ready for
dispatch. --reason is appended to its notes.

The reset applies only while the holder read at the start still holds the
bead, and never to work labeled gt:ready-to-land: the landing worker owns
that until it lands or hands it back.

Example:
  gt bead reset gt-abc --reason="Orphaned with partial work on <branch>"`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.reset(args[0], beadResetReason) })
	},
}

// beadCommentCmd is the comment verb registered under gt bead. It is built by
// newBeadCommentCmd so the test that drives a comment from the command to a
// file-mode seat's outbox runs the production command, not a rebuild of it.
var beadCommentCmd = newBeadCommentCmd()

func newBeadCommentCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "comment <id> <text>",
		Short: "Add a comment to a bead",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.comment(args[0], args[1]) })
		},
	}
}

var beadDepCmd = &cobra.Command{
	Use:   "dep",
	Short: "Add or remove a dependency between beads",
	Long: `Add or remove a dependency. "gt bead dep add A B" means A depends on
(is blocked by) B: name the requirement, "A needs B", not the order.`,
	RunE: requireSubcommand,
}

var beadDepAddCmd = &cobra.Command{
	Use:   "add <issue> <depends-on>",
	Short: "Make <issue> depend on <depends-on>",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.depAdd(args[0], args[1]) })
	},
}

var beadDepRemoveCmd = &cobra.Command{
	Use:   "remove <issue> <depends-on>",
	Short: "Remove the dependency of <issue> on <depends-on>",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.depRemove(args[0], args[1]) })
	},
}

var beadCloseCmd = &cobra.Command{
	Use:   "close <id>...",
	Short: "Close beads",
	Long: `Close beads, recording --reason.

The bead your polecat branch was cut for closes here only while the branch
carries no unlanded commits (or with a supersede:/cancel: reason): submit
landed work with 'gt done' instead.

Examples:
  gt bead close gt-abc.2 --reason="sub-issue done"
  gt bead close gt-abc --reason="no-changes: already fixed by gt-xyz"`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.close(beadCloseReason, args...) })
	},
}

var beadReopenCmd = &cobra.Command{
	Use:   "reopen <id>...",
	Short: "Return beads to open",
	Args:  cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return withBeadVerbs(cmd, func(bv *beadVerbs) error { return bv.reopen(args...) })
	},
}

// beadCreateFlags registers the create verb's flags. The test that checks the
// flag-to-request mapping registers them through this function too, so the
// two cannot drift.
func beadCreateFlags(f *pflag.FlagSet) {
	f.String("title", "", "Title (or give it as the argument)")
	f.StringP("type", "t", "", "Kind: task, bug, feature, epic (recorded as a gt:<type> label)")
	f.IntP("priority", "p", -1, "Priority 0-4 (default: bd's, 2)")
	f.StringArrayP("label", "l", nil, "Label to add (repeatable)")
	f.StringP("description", "d", "", "Description")
	f.String("acceptance", "", "Acceptance criteria block for the new bead")
	f.String("parent", "", "Parent bead: the new bead becomes its child")
	f.String("rig", "", "File in this rig's database (hq for town beads)")
	f.BoolP("quiet", "q", false, "Print only the new bead's ID")
	f.Bool("json", false, "Print the new bead as JSON")
}

// beadUpdateFlags registers the update verb's flags; the mapping test uses it
// for the same reason beadCreateFlags exists.
func beadUpdateFlags(f *pflag.FlagSet) {
	f.String("title", "", "New title")
	f.IntP("priority", "p", 0, "New priority 0-4")
	f.StringArray("add-label", nil, "Label to add (repeatable)")
	f.StringArray("remove-label", nil, "Label to remove (repeatable)")
	f.StringArray("set-metadata", nil, "Metadata key=value to set (repeatable)")
	f.StringArray("unset-metadata", nil, "Metadata key to remove (repeatable)")
	f.String("acceptance", "", "New acceptance criteria, the whole block")
}

func init() {
	beadCreateFlags(beadCreateCmd.Flags())
	beadUpdateFlags(beadUpdateCmd.Flags())

	beadResetCmd.Flags().StringVar(&beadResetReason, "reason", "", "Why: appended to the bead's notes")
	beadCloseCmd.Flags().StringVarP(&beadCloseReason, "reason", "r", "", "Close reason")
	beadReviewCmd.Flags().StringVar(&beadReviewSHA, "sha", "", "Review this landing of the bead instead of its newest")
	beadReviewCmd.Flags().StringVar(&beadReviewReason, "reason", "", "Why the head is waived or audited (required for WAIVED and AUDITED)")
	beadReviewCmd.Flags().StringSliceVar(&beadReviewFindings, "finding", nil, "Finding bead a FAIL covers (repeatable; required for FAIL)")

	beadDepCmd.AddCommand(beadDepAddCmd, beadDepRemoveCmd)
	beadCmd.AddCommand(beadShowCmd, beadCommentsCmd, beadListCmd, beadReadyCmd, beadCreateCmd, beadNoteCmd, beadUpdateCmd, beadTickCmd, beadClaimCmd, beadResetCmd,
		beadCommentCmd, beadReviewCmd, beadDepCmd, beadCloseCmd, beadReopenCmd, beadSearchCmd)
	rootCmd.AddCommand(beadCmd)
}

// beadVerbs is what the gt bead verbs act through: the beads client, the
// actor a claim assigns, where they report, and the close-time invariant.
type beadVerbs struct {
	client beads.Client
	actor  string
	out    io.Writer
	// closeRefusal returns why closing id with reason would break the
	// gt-6hmz invariant, or "" when the close may proceed.
	closeRefusal func(id, reason string) string
	// reviewHead returns the landed head an overseer review of id names, from
	// the bead's landing record (the reader gt bead review shares with the
	// attention queue's risk-path item).
	reviewHead func(id, sha string) (string, error)
	// recordClosed logs the run end (events.TypeBeadClosed) of each bead a close
	// closed, so a bead closed by hand and dispatched again later starts its
	// clock over instead of being dated from the dispatch of the run that was
	// closed (events.DispatchStart). nil records nothing.
	recordClosed func(ids []string)
	// seatDir returns the directory the caller's commands run in. A sandbox
	// seat in file mode is found by walking up from it to the runtime archive's
	// marker, and that seat's writes go to its outbox instead of a bead
	// (gt-w9male). nil means no seat: dolt mode.
	seatDir func() string
	// outboxFS is the filesystem a file-mode write runs on. nil is the real one.
	outboxFS outboxFS
}

// newBeadVerbs builds the verbs for this session: a client on the caller's
// directory database that routes each ID by its prefix, and the session's
// actor (BD_ACTOR, else the role gt detects).
func newBeadVerbs(cmd *cobra.Command) (*beadVerbs, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	actor := os.Getenv("BD_ACTOR")
	if actor == "" {
		if a := detectActor(); a != "unknown" {
			actor = a
		}
	}
	return &beadVerbs{
		client:       beads.New(cwd),
		actor:        actor,
		out:          cmd.OutOrStdout(),
		closeRefusal: sessionCloseRefusal(cwd),
		reviewHead: func(id, sha string) (string, error) {
			townRoot := beads.FindTownRoot(cwd)
			if townRoot == "" {
				return "", fmt.Errorf("cannot read the landing record of %s: no town root above %s", id, cwd)
			}
			return landedOverseerHead(townRoot, id, sha)
		},
		recordClosed: func(ids []string) { logClosedBeads(beads.FindTownRoot(cwd), actor, ids) },
		seatDir:      func() string { return cwd },
	}, nil
}

// withBeadVerbs runs one verb over the verbs the caller's directory resolves.
func withBeadVerbs(cmd *cobra.Command, run func(*beadVerbs) error) error {
	bv, err := newBeadVerbs(cmd)
	if err != nil {
		return err
	}
	return run(bv)
}

// logClosedBeads records the run end of each bead a close closed. An event that
// cannot be written is a warning, not a failed close: the close the caller
// asked for already happened, and the next dispatch of the bead falls back to
// the agent bead's time (which can only read short) like a bead the log never
// dispatched.
func logClosedBeads(townRoot, actor string, ids []string) {
	if townRoot == "" {
		return
	}
	for _, id := range ids {
		if err := events.LogAuditTo(townRoot, events.TypeBeadClosed, actor,
			map[string]interface{}{"bead": id}); err != nil {
			style.PrintWarning("could not record the close of %s on the town log: %v", id, err)
		}
	}
}

// sessionCloseRefusal is the guard bd-close-invariant applies to a raw
// bd close, for this session: only the bead the current branch was cut for
// is judged, and an unresolvable session allows the close.
func sessionCloseRefusal(cwd string) func(id, reason string) string {
	return func(id, reason string) string {
		scope, ok := resolveBdCloseInvariantScope(cwd, realGuardProcess())
		if !ok || !branchNamesBead(scope.branch, id) {
			return ""
		}
		return bdCloseInvariantRefusal(scope, id, reason)
	}
}

type beadCreateRequest struct {
	title, kind, description, acceptance, parent, rig string
	priority                                          int
	labels                                            []string
	quiet, json                                       bool
	// acceptanceSet records an explicitly given --acceptance, which create
	// refuses when blank rather than letting the store drop it.
	acceptanceSet bool
}

func (v *beadVerbs) create(r beadCreateRequest) error {
	if strings.TrimSpace(r.title) == "" {
		return fmt.Errorf("a title is required")
	}
	// The other gt verb that writes acceptance is update, which refuses a
	// blank block the same way. Here a blank block would leave the store
	// field empty, so the criteria would look absent rather than deliberately
	// unset (gt-aht2p).
	if r.acceptanceSet && strings.TrimSpace(r.acceptance) == "" {
		return fmt.Errorf("--acceptance is empty: the new bead would carry no acceptance criteria")
	}
	labels := append([]string(nil), r.labels...)
	if r.kind != "" {
		labels = append(labels, "gt:"+r.kind)
	}
	is, err := v.client.Create(beads.CreateOptions{
		Title: r.title, Labels: labels, Priority: r.priority,
		Description: r.description, Acceptance: r.acceptance,
		Parent: r.parent, Rig: r.rig, Actor: v.actor,
	})
	if err != nil {
		return err
	}
	switch {
	case r.json:
		enc := json.NewEncoder(v.out)
		enc.SetIndent("", "  ")
		return enc.Encode(is)
	case r.quiet:
		_, err = fmt.Fprintln(v.out, is.ID)
	default:
		_, err = fmt.Fprintf(v.out, "✓ Created %s: %s\n", is.ID, is.Title)
	}
	return err
}

func (v *beadVerbs) note(id, text string) error {
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("nothing to note: the text is empty")
	}
	seat, err := v.fileOutbox()
	if err != nil {
		return err
	}
	if seat != nil {
		return v.noteToOutbox(seat, id, text)
	}
	if err := v.client.AppendNotes(id, text); err != nil {
		return err
	}
	_, err = fmt.Fprintf(v.out, "✓ Noted on %s\n", id)
	return err
}

// noteToOutbox appends a note to a file-mode seat's outbox rather than to a
// bead. The seat writes only the bead its TASK.md names for it, and the write
// is one atomic append, so a seat killed partway through loses the note it was
// writing and never the notes before it (gt-w9male).
func (v *beadVerbs) noteToOutbox(seat *seatOutbox, id, text string) error {
	if err := ownBeadWrite(seat, "noting", id); err != nil {
		return err
	}
	if err := v.appendOutboxLine(seat, "noting", text); err != nil {
		return err
	}
	_, err := fmt.Fprintf(v.out, "✓ Noted on %s\n", id)
	return err
}

// commentToOutbox appends a comment to a file-mode seat's outbox rather than to
// a bead. The outbox carries one text stream, notes.md, which the host applies
// as the bead's notes, so a comment arrives as a note and a seat's killed run
// loses only the comment it was writing (gt-jqo63z).
func (v *beadVerbs) commentToOutbox(seat *seatOutbox, id, text string) error {
	if err := ownBeadWrite(seat, "commenting", id); err != nil {
		return err
	}
	if err := v.appendOutboxLine(seat, "commenting", text); err != nil {
		return err
	}
	_, err := fmt.Fprintf(v.out, "✓ Commented on %s\n", id)
	return err
}

// ownBeadWrite refuses a file-mode write of id on any bead but the seat's own.
// verb names the write the caller ran, so the refusal reads as that verb.
func ownBeadWrite(seat *seatOutbox, verb, id string) error {
	if id == seat.beadID {
		return nil
	}
	return fmt.Errorf("not %s %s: a file-mode seat writes only its own bead, %s", verb, id, seat.beadID)
}

// seatTaskPath and seatTaskFilePath are the task directory and task file under
// a seat's root; seatTownDir is the sandbox town root under that root. They are
// the walk's own names (taskfile.SeatTaskDir and taskfile.SeatTownDir), so the
// entries these tests read cannot drift from what taskfile.FindSeatRoot looks
// for. seatTaskFile is the TASK.md name escalate reads inside that directory.
const (
	seatTaskPath     = taskfile.SeatTaskDir
	seatTaskFilePath = seatTaskPath + "/" + seatTaskFile
	seatTownDir      = taskfile.SeatTownDir
)

// seatOutbox is the outbox of a seat in file mode: the one bead it may write
// and the directory its notes go in.
type seatOutbox struct {
	// beadID is the seat's own bead, read from TASK.md's heading.
	beadID string
	// dir is the outbox directory.
	dir string
	// taskText is TASK.md as fileOutbox read it, for the acceptance check.
	taskText string
}

// seatRoot returns the file-mode seat root above dir through the shared walk,
// taskfile.FindSeatRoot. A refusal from that walk is prefixed so it reads as
// the outbox refusals the verbs in this package make: file mode forbids a
// fall-through to a bead write, so the caller must not take a refusal here for
// "not a seat" (gt-w9male).
func seatRoot(dir string) (string, error) {
	root, err := taskfile.FindSeatRoot(dir)
	if err != nil {
		return "", fmt.Errorf("not writing the outbox: %w", err)
	}
	return root, nil
}

// fileOutbox returns the outbox the caller's seat writes, or nil when the
// caller is not in a file-mode seat. The seat's own bead is the id TASK.md's
// heading names, and a TASK.md it cannot read or that names no id is an error:
// without that id the seat cannot tell which bead it may write (gt-w9male).
func (v *beadVerbs) fileOutbox() (*seatOutbox, error) {
	if v.seatDir == nil {
		return nil, nil
	}
	root, err := seatRoot(v.seatDir())
	if err != nil {
		return nil, err
	}
	if root == "" {
		return nil, nil
	}
	data, err := os.ReadFile(filepath.Join(root, seatTaskFilePath))
	if err != nil {
		return nil, fmt.Errorf("not writing the outbox: a file-mode seat reads its own bead from TASK.md, which cannot be read: %w", err)
	}
	id, err := taskBeadID(string(data))
	if err != nil {
		return nil, err
	}
	return &seatOutbox{beadID: id, dir: filepath.Join(root, outbox.Dir), taskText: string(data)}, nil
}

// taskBeadID reads the bead id from TASK.md's first line, which
// taskfile.Assemble writes as "# TASK <id>" or "# TASK <id>: <title>". A first
// line of any other shape names no bead, and the seat refuses rather than guess
// which bead it may write (gt-w9male).
func taskBeadID(text string) (string, error) {
	noBead := fmt.Errorf("not writing the outbox: TASK.md's heading names no bead, so the seat cannot tell which bead it may write")
	line, _, _ := strings.Cut(text, "\n")
	rest, ok := strings.CutPrefix(line, "# TASK ")
	if !ok || strings.HasPrefix(rest, ":") {
		return "", noBead
	}
	id, _, _ := strings.Cut(rest, ":")
	id = strings.TrimSpace(id)
	if id == "" || strings.ContainsAny(id, " \t") {
		return "", noBead
	}
	return id, nil
}

// outboxFS is the filesystem a file-mode write runs on: the production value
// is osOutboxFS, and a test supplies one that fails a step the way a killed
// seat would leave it.
type outboxFS interface {
	ReadFile(name string) ([]byte, error)
	MkdirAll(path string, perm fs.FileMode) error
	WriteFile(name string, data []byte, perm fs.FileMode) error
	Rename(oldpath, newpath string) error
	Remove(name string) error
}

// osOutboxFS is the filesystem a file-mode write runs on in production.
type osOutboxFS struct{}

func (osOutboxFS) ReadFile(name string) ([]byte, error) { return os.ReadFile(name) }

func (osOutboxFS) MkdirAll(path string, perm fs.FileMode) error { return os.MkdirAll(path, perm) }

func (osOutboxFS) WriteFile(name string, data []byte, perm fs.FileMode) error {
	return os.WriteFile(name, data, perm)
}

func (osOutboxFS) Rename(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }

func (osOutboxFS) Remove(name string) error { return os.Remove(name) }

// outboxLockFile is the flock file that serializes the outbox writes of one
// seat, notes.md and result.json alike. It sits beside the outbox, outside it,
// for the reason the temporary file does.
const outboxLockFile = ".outbox-write.lock"

// outboxFilesystem is the filesystem the caller's outbox writes run on.
func (v *beadVerbs) outboxFilesystem() outboxFS {
	if v.outboxFS != nil {
		return v.outboxFS
	}
	return osOutboxFS{}
}

// writeOutboxFile composes name's new bytes and lands them under the seat's
// outbox lock. compose reads whatever it needs and returns the whole new file,
// already valid, or the error the caller reports; the bytes then go to a
// temporary file and are renamed over name, so a seat killed partway through
// leaves the previous file, never half of the new one. The lock serializes the
// writes of one seat, whose own tool calls can run together, and a killed seat
// drops its flock when the process ends. The temporary and lock files sit in
// .gt beside the outbox, not in it: the host's copy refuses any name in the
// outbox directory but result.json and notes.md, so a kill must not leave one
// there. verb ("noting", "commenting", "updating") names the caller in each
// failure, so the error reads as the command that ran.
func (v *beadVerbs) writeOutboxFile(seat *seatOutbox, verb, name string, compose func(outboxFS) ([]byte, error)) error {
	fsys := v.outboxFilesystem()
	unlock, err := lock.FlockAcquire(filepath.Join(filepath.Dir(seat.dir), outboxLockFile))
	if err != nil {
		return fmt.Errorf("not %s on %s: the outbox lock cannot be taken: %w", verb, seat.beadID, err)
	}
	defer unlock()
	next, err := compose(fsys)
	if err != nil {
		return err
	}
	if err := fsys.MkdirAll(seat.dir, 0o755); err != nil {
		return fmt.Errorf("not %s on %s: its outbox directory cannot be made: %w", verb, seat.beadID, err)
	}
	tmp := filepath.Join(filepath.Dir(seat.dir), "."+name+"."+strconv.Itoa(os.Getpid())+".tmp")
	if err := fsys.WriteFile(tmp, next, 0o644); err != nil {
		return removeOutboxTemp(fsys, tmp,
			fmt.Errorf("not %s on %s: the outbox write failed, so it keeps the %s it had: %w", verb, seat.beadID, name, err))
	}
	if err := fsys.Rename(tmp, filepath.Join(seat.dir, name)); err != nil {
		return removeOutboxTemp(fsys, tmp,
			fmt.Errorf("not %s on %s: the outbox write did not land, so it keeps the %s it had: %w", verb, seat.beadID, name, err))
	}
	return nil
}

// appendOutboxLine appends one line to a file-mode seat's outbox notes. The new
// notes are composed and validated first, then landed by writeOutboxFile.
func (v *beadVerbs) appendOutboxLine(seat *seatOutbox, verb, text string) error {
	return v.writeOutboxFile(seat, verb, outbox.NotesFile, func(fsys outboxFS) ([]byte, error) {
		previous, err := fsys.ReadFile(filepath.Join(seat.dir, outbox.NotesFile))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("not %s on %s: its outbox notes cannot be read: %w", verb, seat.beadID, err)
		}
		next := appendNoteLine(previous, text)
		// The host validates notes.md with outbox.Validate at seat end. Running
		// the same rules now refuses a note the host would refuse while the seat
		// can still report it, instead of at seat end, where the outbox is all
		// there is.
		raw := []byte(fmt.Sprintf(`{"bead_id":%s,"status":"done"}`, strconv.Quote(seat.beadID)))
		if _, err := outbox.Validate(raw, next, seat.beadID); err != nil {
			return nil, fmt.Errorf("not %s on %s: %w", verb, seat.beadID, err)
		}
		return next, nil
	})
}

// removeOutboxTemp removes a temporary file the outbox write left, naming the
// failure in err rather than replacing it.
func removeOutboxTemp(fsys outboxFS, tmp string, err error) error {
	if rmErr := fsys.Remove(tmp); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		return fmt.Errorf("%w (and the temporary file %s could not be removed: %v)", err, tmp, rmErr)
	}
	return err
}

// appendNoteLine returns previous notes with text on a new line after them. A
// previous text with no final newline still gets the new note on its own line.
func appendNoteLine(previous []byte, text string) []byte {
	next := previous
	if len(next) > 0 && next[len(next)-1] != '\n' {
		next = append(next, '\n')
	}
	next = append(next, text...)
	if !strings.HasSuffix(text, "\n") {
		next = append(next, '\n')
	}
	return next
}

func (v *beadVerbs) update(id string, opts beads.UpdateOptions) error {
	if opts.Title == nil && opts.Priority == nil && opts.Acceptance == nil &&
		len(opts.AddLabels) == 0 && len(opts.RemoveLabels) == 0 {
		return fmt.Errorf("nothing to update: give --title, --priority, --acceptance, --add-label or --remove-label")
	}
	if opts.Title != nil && strings.TrimSpace(*opts.Title) == "" {
		return fmt.Errorf("--title is empty")
	}
	// A blank block would replace the criteria with nothing, and gt done
	// reads zero unchecked boxes as satisfied (gt-9smgr).
	if opts.Acceptance != nil && strings.TrimSpace(*opts.Acceptance) == "" {
		return fmt.Errorf("--acceptance is empty: the acceptance criteria were not changed")
	}
	seat, err := v.fileOutbox()
	if err != nil {
		return err
	}
	if seat != nil {
		return v.updateToOutbox(seat, id, opts)
	}
	if err := v.client.Update(id, opts); err != nil {
		return err
	}
	_, err = fmt.Fprintf(v.out, "✓ Updated %s\n", id)
	return err
}

// updateToOutbox writes a file-mode update into the seat's outbox rather than
// to its bead. The outbox carries two of update's fields, the title and the
// acceptance block; a call reads result.json as it stands, sets what it named
// and rewrites the file under the outbox lock, so a call keeps what an earlier
// one recorded and a killed seat loses only the update it was writing
// (gt-pm55bt).
func (v *beadVerbs) updateToOutbox(seat *seatOutbox, id string, opts beads.UpdateOptions) error {
	if err := ownBeadWrite(seat, "updating", id); err != nil {
		return err
	}
	if err := outboxUpdateRefusal(seat.beadID, opts); err != nil {
		return err
	}
	if err := v.writeOutboxFile(seat, "updating", outbox.ResultFile, func(fsys outboxFS) ([]byte, error) {
		return v.outboxResultWithUpdate(seat, opts, fsys)
	}); err != nil {
		return err
	}
	_, err := fmt.Fprintf(v.out, "✓ Updated %s in its outbox\n", id)
	return err
}

// outboxUpdateRefusal returns why the outbox cannot carry this update, or nil.
// It holds a title and an acceptance block: a priority, a label or a metadata
// pair has no field there, and a seat that wrote one anyway would report
// success for a change the host never makes.
func outboxUpdateRefusal(beadID string, opts beads.UpdateOptions) error {
	var refused []string
	if opts.Priority != nil {
		refused = append(refused, "--priority")
	}
	if len(opts.AddLabels) > 0 {
		refused = append(refused, "--add-label")
	}
	if len(opts.RemoveLabels) > 0 {
		refused = append(refused, "--remove-label")
	}
	if opts.Notes != nil {
		refused = append(refused, "--notes")
	}
	if len(opts.SetMetadata) > 0 {
		refused = append(refused, "--set-metadata")
	}
	if len(opts.UnsetMetadata) > 0 {
		refused = append(refused, "--unset-metadata")
	}
	if len(refused) == 0 {
		return nil
	}
	return fmt.Errorf("not updating %s: the outbox carries a title and an acceptance block, so a file-mode seat cannot set %s",
		beadID, strings.Join(refused, ", "))
}

// outboxResultWithUpdate is the result.json a file-mode update leaves: what the
// file holds, with the title and the acceptance block this call set. A seat
// that has not ended has written no result.json, and the one an update starts
// is deferred, never done: a seat that has not run gt done has reported no
// finished run.
func (v *beadVerbs) outboxResultWithUpdate(seat *seatOutbox, opts beads.UpdateOptions, fsys outboxFS) ([]byte, error) {
	notes, err := readSeatOutboxFile(fsys, filepath.Join(seat.dir, outbox.NotesFile))
	if err != nil {
		return nil, fmt.Errorf("not updating %s: its outbox notes cannot be read: %w", seat.beadID, err)
	}
	raw, err := readSeatOutboxFile(fsys, filepath.Join(seat.dir, outbox.ResultFile))
	if err != nil {
		return nil, fmt.Errorf("not updating %s: its outbox result cannot be read: %w", seat.beadID, err)
	}
	// A seat that has not ended has written no result.json, and an empty file
	// holds nothing an update would lose: either starts the deferred result.
	existing := outbox.Result{Status: outbox.StatusDeferred}
	if len(raw) > 0 {
		decoded, err := outbox.Validate(raw, notes, seat.beadID)
		if err != nil {
			return nil, fmt.Errorf("not updating %s: the outbox result %s does not validate, so no update is written: %w",
				seat.beadID, filepath.Join(seat.dir, outbox.ResultFile), err)
		}
		existing = decoded
	}
	// Ticked boxes are indexes into the block the seat last had, so replacing
	// that block would leave them naming other lines.
	if opts.Acceptance != nil && len(existing.Ticked) > 0 {
		return nil, fmt.Errorf("not updating %s: the outbox already reports ticked boxes, which name lines of the acceptance block this update replaces",
			seat.beadID)
	}
	if opts.Acceptance != nil {
		if err := outboxAcceptanceMismatch(seat, *opts.Acceptance); err != nil {
			return nil, err
		}
	}
	if opts.Title != nil {
		existing.Title = opts.Title
	}
	if opts.Acceptance != nil {
		existing.Acceptance = opts.Acceptance
	}
	next := outbox.Encode(seat.beadID, existing)
	// The host validates result.json at seat end. Running the same rules now
	// refuses an update the host would refuse while the seat can still report
	// it, instead of at seat end, where the outbox is all there is.
	if _, err := outbox.Validate(next, notes, seat.beadID); err != nil {
		return nil, fmt.Errorf("not updating %s: %w", seat.beadID, err)
	}
	return next, nil
}

// outboxAcceptanceMismatch refuses an acceptance block whose boxes are not
// TASK.md's (marks may differ): the host refuses a rewritten criterion at seat
// end, when the seat is gone, so the update refuses now and names gt escalate.
func outboxAcceptanceMismatch(seat *seatOutbox, block string) error {
	boxes, err := taskfile.ParseBoxes(seat.taskText)
	if err != nil {
		return fmt.Errorf("not updating %s: TASK.md's acceptance boxes cannot be read: %w", seat.beadID, err)
	}
	want := make([]string, len(boxes))
	for i, box := range boxes {
		want[i] = strings.TrimSpace(tickBoxFirstLine(box.Text))
	}
	var got []string
	for _, box := range tickBoxes(nil, outbox.Result{Acceptance: &block}) {
		got = append(got, box.Text)
	}
	if line, ok := outboxAcceptanceExtraLine(block); ok {
		return fmt.Errorf("not updating %s: the acceptance block holds a line that is not a box, %q; a file-mode seat ticks TASK.md's boxes but cannot change a criterion: run gt escalate to ask for it", seat.beadID, line)
	}
	if slices.Equal(want, got) {
		return nil
	}
	return fmt.Errorf("not updating %s: the acceptance block's boxes are %q, TASK.md's are %q; a file-mode seat ticks TASK.md's boxes but cannot change a criterion: run gt escalate to ask for it", seat.beadID, got, want)
}

// outboxAcceptanceExtraLine returns the first line of block that is neither blank, the Acceptance
// heading nor a box: TASK.md holds one line per box, so it is text the seat added or rewrote.
func outboxAcceptanceExtraLine(block string) (string, bool) {
	boxLine := map[int]bool{}
	for _, box := range beads.AcceptanceBoxes(block) {
		boxLine[box.Line] = true
	}
	for i, line := range strings.Split(block, "\n") {
		t := strings.TrimSpace(line)
		if t != "" && !strings.HasPrefix(t, "## Acceptance") && !boxLine[i] {
			return t, true
		}
	}
	return "", false
}

// readSeatOutboxFile reads a file in a seat's outbox, returning nothing when it
// is not there. Any other failure is returned: an unreadable outbox is not an
// empty one, and a write must not be composed over it.
func readSeatOutboxFile(fsys outboxFS, path string) ([]byte, error) {
	data, err := fsys.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

// tickAttempts bounds the guarded write of tick: a block amended between the
// read and the write is re-read and re-ticked, up to this many writes in all,
// then the conflict is reported (gt-xmogc2).
const tickAttempts = 3

// tick flips the one unchecked acceptance box whose text is box. A file-mode
// seat records the tick in its outbox instead and reads no bead (tickToOutbox).
// Otherwise each attempt reads the field now, not at any earlier read, so a box
// another writer added since the caller started is kept, and it names the box
// by text, not position. A box that is no longer in the field refuses with the
// field as it stands now. The write carries bd's --if-acceptance guard: the
// sha256 of the block this attempt read. A writer that landed between the read
// and the write makes bd refuse (ErrGuardNotHeld), so the amendment is never
// overwritten; the next attempt re-reads and re-ticks. After tickAttempts
// refusals the conflict is reported and nothing more is written.
func (v *beadVerbs) tick(id, box string) error {
	seat, err := v.fileOutbox()
	if err != nil {
		return err
	}
	if seat != nil {
		return v.tickToOutbox(seat, id, box)
	}
	for attempt := 1; ; attempt++ {
		is, err := v.client.Show(id)
		if err != nil {
			return err
		}
		// An empty field takes its block from the description's Acceptance
		// section (beads.AcceptanceText), and the write sets the field to that
		// block with the box ticked; the description is never edited. The guard
		// still hashes the field as read, so a writer that set it since makes
		// bd refuse and the loop re-reads. With no section either, there is no
		// box to tick: refuse, and name the one write that gives the field its
		// block, rather than refuse as if a box had gone missing.
		block := is.AcceptanceCriteria
		if strings.TrimSpace(block) == "" {
			block = beads.AcceptanceText(is)
		}
		if strings.TrimSpace(block) == "" {
			return fmt.Errorf("not ticking %s: its acceptance field is empty, so no box is in it; "+
				"the criteria may sit in the description's Acceptance section, which tick does not edit. "+
				"Set the field once with gt bead update %s --acceptance=\"<the block, those lines ticked>\", then tick", id, id)
		}
		next, err := beads.TickAcceptanceBox(block, box)
		if err != nil {
			return fmt.Errorf("not ticking %s: %q: %w; its criteria now read:\n%s",
				id, box, err, block)
		}
		if next == block {
			_, err = fmt.Fprintf(v.out, "✓ %s already has %q ticked\n", id, box)
			return err
		}
		sum := sha256.Sum256([]byte(is.AcceptanceCriteria))
		// The tick names the holder it read, so the held-edit guard lets a crew
		// session's tick through; an empty holder is written as the empty string.
		holder := is.Assignee
		err = v.client.Update(id, beads.UpdateOptions{Acceptance: &next, IfAcceptance: hex.EncodeToString(sum[:]), IfAssignee: &holder})
		switch {
		case err == nil:
			_, err = fmt.Fprintf(v.out, "✓ Ticked %q on %s\n", box, id)
			return err
		case !errors.Is(err, beads.ErrGuardNotHeld):
			return fmt.Errorf("not ticking %s: the guarded write failed: %w", id, err)
		case attempt == tickAttempts:
			return fmt.Errorf("not ticking %s: %q: its criteria changed between every read and write over %d tries; "+
				"nothing was written. Re-run gt bead tick once the amendment has settled", id, box, tickAttempts)
		}
	}
}

func (v *beadVerbs) claim(id string) error {
	if v.actor == "" {
		return fmt.Errorf("cannot claim %s: no actor (set BD_ACTOR or run in an agent session)", id)
	}
	is, err := v.client.Show(id)
	if err != nil {
		return err
	}
	if is.Status == string(beads.StatusClosed) {
		return fmt.Errorf("cannot claim %s: it is closed", id)
	}
	if is.Assignee != "" && is.Assignee != v.actor {
		return fmt.Errorf("cannot claim %s: %s holds it", id, is.Assignee)
	}
	ok, err := v.client.TransferIfAssignee(id, is.Assignee, string(beads.StatusInProgress), v.actor)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("cannot claim %s: someone claimed it first", id)
	}
	_, err = fmt.Fprintf(v.out, "✓ Claimed %s\n", id)
	return err
}

func (v *beadVerbs) reset(id, reason string) error {
	is, err := v.client.Show(id)
	if err != nil {
		return err
	}
	for _, l := range is.Labels {
		if l == land.LabelReadyToLand {
			return fmt.Errorf("not resetting %s: it is labeled %s, and the landing worker owns it", id, land.LabelReadyToLand)
		}
	}
	if is.Status == string(beads.StatusClosed) {
		return fmt.Errorf("not resetting %s: it is closed (use gt bead reopen)", id)
	}
	ok, err := v.client.ReleaseIfAssignee(id, is.Assignee)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("not resetting %s: its claim changed since it was read (was %q)", id, is.Assignee)
	}
	if err := v.client.AppendNotes(id, reason); err != nil {
		return fmt.Errorf("%s reset to open, but recording the reason failed: %w", id, err)
	}
	_, err = fmt.Fprintf(v.out, "✓ Reset %s to open\n", id)
	return err
}

func (v *beadVerbs) comment(id, text string) error {
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("nothing to comment: the text is empty")
	}
	seat, err := v.fileOutbox()
	if err != nil {
		return err
	}
	if seat != nil {
		return v.commentToOutbox(seat, id, text)
	}
	if err := v.client.AddComment(id, text); err != nil {
		return err
	}
	_, err = fmt.Fprintf(v.out, "✓ Commented on %s\n", id)
	return err
}

func (v *beadVerbs) depAdd(issue, dependsOn string) error {
	if issue == dependsOn {
		return fmt.Errorf("%s cannot depend on itself", issue)
	}
	if err := v.client.AddDependency(issue, dependsOn); err != nil {
		return err
	}
	_, err := fmt.Fprintf(v.out, "✓ %s now depends on %s\n", issue, dependsOn)
	return err
}

func (v *beadVerbs) depRemove(issue, dependsOn string) error {
	if err := v.client.RemoveDependency(issue, dependsOn); err != nil {
		return err
	}
	_, err := fmt.Fprintf(v.out, "✓ %s no longer depends on %s\n", issue, dependsOn)
	return err
}

func (v *beadVerbs) close(reason string, ids ...string) error {
	for _, id := range ids {
		if refusal := v.closeRefusal(id, reason); refusal != "" {
			return fmt.Errorf("not closing %s: %s", id, refusal)
		}
	}
	var err error
	if reason == "" {
		err = v.client.Close(ids...)
	} else {
		err = v.client.CloseWithReason(reason, ids...)
	}
	// A closed work bead ends its molecule with it. This is the only path that
	// ends the bead for a session that closes its own to report no-changes and
	// then exits without a landing (`gt bead close --reason="no-changes: ..."`),
	// and nothing after it ends the molecule: gt done's close block needs a
	// COMPLETED or ESCALATED exit, and a landed bead's molecule is the landing's
	// (gt-x1d8s).
	closed := beads.ClosedIDs(ids, err)
	v.endMoleculesOf(closed)
	// The close also ends the bead's run on the town's clock, so the dispatch
	// that follows a reopen is policed from its own start (gt-tzbtf).
	if v.recordClosed != nil {
		v.recordClosed(closed)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(v.out, "✓ Closed %s\n", strings.Join(ids, " "))
	return err
}

// endMoleculesOf ends the workflow each of ids carries in its attached_molecule
// field. Only the beads a close actually closed arrive here, and only a bead
// carrying an attachment acts, so a plain close is unchanged. Failures are
// warnings: the close the caller asked for already happened.
func (v *beadVerbs) endMoleculesOf(ids []string) {
	for _, id := range ids {
		is, err := v.client.Show(id)
		if err != nil {
			style.PrintWarning("reading %s to end its molecule: %v", id, err)
			continue
		}
		closeMoleculeOfClosedBead(v.client, id, is, "work bead closed")
	}
}

func (v *beadVerbs) reopen(ids ...string) error {
	open := string(beads.StatusOpen)
	for _, id := range ids {
		if err := v.client.Update(id, beads.UpdateOptions{Status: &open}); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(v.out, "✓ Reopened %s\n", strings.Join(ids, " "))
	return err
}
