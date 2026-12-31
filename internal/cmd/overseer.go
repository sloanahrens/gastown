package cmd

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/overseer"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/workspace"
)

// The overseer's two small writes: a heartbeat that says it is alive, and a
// journal line for each intervention. The files and their readers are
// internal/overseer's; the daemon's silent-overseer rule and the dashboard's
// Overseer pane read what these commands leave.

var (
	overseerBeatState   string
	overseerBeatSession string
	overseerLogBead     string
)

var overseerCmd = &cobra.Command{
	Use:     "overseer",
	GroupID: GroupDiag,
	Short:   "Record the overseer's heartbeat and journal its interventions",
	Long: `The overseer session reports to the town through two files under
.runtime/overseer/: a heartbeat the dashboard and the daemon read to tell
whether it is alive, and a journal of what it did, by kind. Neither starts,
stops or restarts anything.`,
	RunE: requireSubcommand,
}

var overseerBeatCmd = &cobra.Command{
	Use:   "beat",
	Short: "Write the overseer heartbeat",
	Long: `Write .runtime/overseer/heartbeat.json: the time, the state and the session.

The state is one of working, idle or away. The daemon raises overseer.silent,
as info, when the heartbeat is older than overseer.silent_after (default 90m)
while ready work or an unanswered question waits.

Examples:
  gt overseer beat
  gt overseer beat --state idle`,
	Args: cobra.NoArgs,
	RunE: runOverseerBeat,
}

var overseerLogCmd = &cobra.Command{
	Use:   "log <kind> <text>",
	Short: "Journal one intervention",
	Long: `Append one line to .runtime/overseer/journal.jsonl: the time, the kind, the
text and, with --bead, the bead it concerned. The text is cut to 300
characters and collapsed to one line. The dashboard counts the last seven days
by kind: the backlog for what to automate next.

Kinds: ` + "file_bead, review, config_edit, hold, install, nuke_seat, answer, decision, fix_by_hand" + `.

Examples:
  gt overseer log hold "parked gt-abc until the retry question is answered" --bead gt-abc
  gt overseer log fix_by_hand "reverted the bad formula sync"`,
	Args: cobra.ExactArgs(2),
	RunE: runOverseerLog,
}

func init() {
	overseerBeatCmd.Flags().StringVar(&overseerBeatState, "state", overseer.StateWorking, "State to report: "+strings.Join(overseer.States(), ", "))
	overseerBeatCmd.Flags().StringVar(&overseerBeatSession, "session", "", "Session to record (default: $GT_SESSION)")
	overseerLogCmd.Flags().StringVar(&overseerLogBead, "bead", "", "The bead the intervention concerned")
	overseerCmd.AddCommand(overseerBeatCmd, overseerLogCmd)
	rootCmd.AddCommand(overseerCmd)
}

func runOverseerBeat(cmd *cobra.Command, _ []string) error {
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("finding the town root: %w", err)
	}
	session := overseerBeatSession
	if session == "" {
		session = os.Getenv("GT_SESSION")
	}
	return overseerBeat(cmd.OutOrStdout(), townRoot, overseerBeatState, session, time.Now())
}

// overseerOpenWork reads what a working beat must see at zero: the keys of the
// unacknowledged attention items, the count of open escalations, the polecat
// seats running and the ready backlog. It is a parameter and not a package
// variable, so a test passes its own readers.
type overseerOpenWork struct {
	items       func(townRoot string) ([]string, error)
	escalations func(townRoot string) (int, error)
	running     func(townRoot string) (int, error)
	backlog     func(townRoot string) (int, error)
}

// overseerBacklogReaders are the readers the beat's backlog takes: the ready
// board, the live sandbox records, the landing-queue hold hook, the rig's last
// landing and the clock. liveOverseerBacklogReaders is the production default;
// a test passes its own so the backlog wiring runs without bd.
type overseerBacklogReaders struct {
	board       func(townRoot string) func() specBoardRead
	records     func(townRoot string) ([]session.SandboxRecord, error)
	hold        func(townRoot string) func(rig string) (string, error)
	lastLanding func(townRoot, rig string) (time.Time, error)
	now         func() time.Time
}

// overseerLandingHold returns the beat's landing-queue hold hook for townRoot:
// the dispatcher's own gate, so a rework bead is never held, over the rig's
// pinned bead lister as at the tick's LandingHold.
func overseerLandingHold(townRoot string) func(rig string) (string, error) {
	return specLandingHold(townRoot, newSpecTickReads(), func(rigPath string) dispatchMRLister {
		return beads.NewPinned(beads.ResolveBeadsDir(rigPath))
	})
}

// liveOverseerBacklogReaders is the production reader set: the live ready
// board, the live sandbox registry, the landing gate hook and the landing log.
func liveOverseerBacklogReaders() overseerBacklogReaders {
	return overseerBacklogReaders{
		board:       overseerBoard,
		records:     specLiveSandboxRecords,
		hold:        overseerLandingHold,
		lastLanding: overseerLastLanding,
		now:         time.Now,
	}
}

// liveOverseerOpenWork reads the town's attention store, the bead plane, the
// running polecat seats and the ready board. newClient gives the bead client
// for a town; production passes overseerBeadsClient, a test passes a fake. A
// test may pass readers to replace the production backlog readers.
func liveOverseerOpenWork(newClient func(townRoot string) beads.Client, readers ...overseerBacklogReaders) overseerOpenWork {
	backlogReaders := liveOverseerBacklogReaders()
	if len(readers) > 0 {
		backlogReaders = readers[0]
	}
	return overseerOpenWork{
		items: overseerUnackedItems,
		escalations: func(townRoot string) (int, error) {
			return countOpenEscalations(newClient(townRoot), townRoot)
		},
		running: func(townRoot string) (int, error) {
			return overseerRunningSeats(townRoot, overseerSeats)
		},
		backlog: func(townRoot string) (int, error) {
			board := overseerDropPausedBoard(
				backlogReaders.board(townRoot),
				backlogReaders.hold(townRoot),
				func(rig string) (time.Time, error) { return backlogReaders.lastLanding(townRoot, rig) },
				backlogReaders.now,
			)
			return overseerBacklog(board, func() ([]session.SandboxRecord, error) {
				return backlogReaders.records(townRoot)
			})
		},
	}
}

// overseerBeadsClient is the bead client the live readers use for a town.
func overseerBeadsClient(townRoot string) beads.Client {
	return beads.New(beads.ResolveBeadsDir(townRoot))
}

// countOpenEscalations counts the open escalations except those a needed-human
// ack exempts: acks.json acks esc:<id> and the newest acks-history line for that
// key says needed-human, so the item waits on a person.
func countOpenEscalations(c beads.Client, townRoot string) (int, error) {
	issues, err := beads.ListEscalationsAcrossRigs(c)
	if err != nil {
		return 0, err
	}
	waiting, err := attention.WaitingOnHuman(townRoot)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, issue := range issues {
		if !waiting["esc:"+issue.ID] {
			n++
		}
	}
	return n, nil
}

// overseerUnackedItems lists the keys of the attention items no human has
// acknowledged yet. An escalation the daemon raised also appears here, so the
// escalations counted separately are the ones an ack has hidden.
func overseerUnackedItems(townRoot string) ([]string, error) {
	state, err := attention.ReadState(townRoot)
	if err != nil {
		return nil, err
	}
	// The old check read only the state item's acked_at, which the daemon never writes; acks live
	// in acks.json (gt attention ack writes them there). An item counts as acked when either says
	// so. An unreadable acks.json is an error, so the beat refuses rather than guessing.
	acks, err := attention.ReadAcks(townRoot)
	if err != nil {
		return nil, fmt.Errorf("reading acks: %w", err)
	}
	var keys []string
	for _, item := range state.Items {
		if item.AckedAt != nil || attention.AckedKey(acks, item.Key) {
			continue
		}
		keys = append(keys, item.Key)
	}
	return keys, nil
}

// overseerBeat writes the heartbeat at now, reading the live town for the
// working-beat check.
func overseerBeat(out io.Writer, townRoot, state, session string, now time.Time) error {
	return overseerBeatWith(out, townRoot, state, session, now, liveOverseerOpenWork(overseerBeadsClient))
}

// overseerBeatWith writes the heartbeat at now. A working beat is refused while
// an attention item is unacknowledged or an escalation is open: the overseer has
// to triage them before it can say it is working, and the refusal lists them. It
// is also refused while the town is stalled (no seat running with a backlog).
func overseerBeatWith(out io.Writer, townRoot, state, session string, now time.Time, open overseerOpenWork) error {
	if state == overseer.StateWorking {
		if err := overseerRefuseIfOpen(townRoot, open); err != nil {
			return err
		}
	}
	hb := overseer.Heartbeat{TS: now.UTC(), State: state, Session: session}
	if err := overseer.WriteHeartbeat(townRoot, hb); err != nil {
		return fmt.Errorf("gt overseer beat: %w", err)
	}
	fmt.Fprintf(out, "heartbeat %s at %s\n", state, hb.TS.Format(time.RFC3339))
	return nil
}

// overseerRefuseIfOpen returns an error naming every open item or, once none
// are open, the stalled-town refusal, or nil when the town is not stalled.
func overseerRefuseIfOpen(townRoot string, open overseerOpenWork) error {
	keys, err := open.items(townRoot)
	if err != nil {
		return fmt.Errorf("gt overseer beat: reading attention: %w", err)
	}
	escalations, err := open.escalations(townRoot)
	if err != nil {
		return fmt.Errorf("gt overseer beat: counting escalations: %w", err)
	}
	// A daemon-raised escalation is counted in both lists: its attention item's key is esc:<id>.
	// Only the escalations with no such item are added to the count, so each is named once.
	extra := escalations - escalationItemKeys(keys)
	if extra < 0 {
		extra = 0
	}
	if len(keys) == 0 && extra == 0 {
		running, err := open.running(townRoot)
		if err != nil {
			// overseerRunningSeats already names what failed, so only the beat prefix is added.
			return fmt.Errorf("gt overseer beat: %w", err)
		}
		backlog, err := open.backlog(townRoot)
		if err != nil {
			return fmt.Errorf("gt overseer beat: reading the backlog: %w", err)
		}
		return overseerStalledRefusal(running, backlog)
	}
	quoted := make([]string, len(keys))
	for i, k := range keys {
		quoted[i] = strconv.Quote(k)
	}
	return fmt.Errorf("gt overseer beat: refusing to record working with %d unacked attention item(s) and %d open escalation(s) with no attention item; triage each with gt attention ack <key> --disposition needed-human|fixed-by-overseer|noise, then gt escalate close:\n  %s",
		len(keys), extra, strings.Join(quoted, "\n  "))
}

// escalationItemKeys counts the attention keys that name an escalation.
func escalationItemKeys(keys []string) int {
	n := 0
	for _, k := range keys {
		if strings.HasPrefix(k, "esc:") {
			n++
		}
	}
	return n
}

func runOverseerLog(cmd *cobra.Command, args []string) error {
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("finding the town root: %w", err)
	}
	return overseerLog(cmd.OutOrStdout(), townRoot, args[0], args[1], overseerLogBead, time.Now())
}

// overseerLog appends one journal line at now. An unknown kind is refused with
// the allowed ones, before anything is written.
func overseerLog(out io.Writer, townRoot, kind, text, bead string, now time.Time) error {
	e := overseer.Entry{TS: now.UTC(), Kind: kind, Text: text, Bead: bead}
	if err := overseer.AppendEntry(townRoot, e); err != nil {
		return fmt.Errorf("gt overseer log: %w", err)
	}
	fmt.Fprintf(out, "journaled %s\n", kind)
	return nil
}
