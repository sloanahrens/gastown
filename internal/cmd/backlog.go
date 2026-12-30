package cmd

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/backlog"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/workspace"
)

// backlog.go is `gt backlog digest`: the stale backlog of every rig and of the
// town and claude trackers, as text. It reads and prints only; it never writes a bead (gt-fo0l8l).

// backlogDays is how long a bead must sit untouched to count as stale.
const backlogDays = 14

// backlogRigTimeout bounds one rig's bead read the way gt bead search bounds
// its search, so one wedged database costs its rig a line and the other rigs
// still print. It reuses that bound so searchFailureReason's timeout line
// stays true for this command's reads.
const backlogRigTimeout = beadSearchRigTimeout

var backlogCmd = &cobra.Command{
	Use:     "backlog",
	GroupID: GroupWork,
	Short:   "Report the open work beads nobody has touched",
	RunE:    requireSubcommand,
}

var backlogDigestCmd = &cobra.Command{
	Use:   "digest",
	Short: "Print each rig's and tracker's stale backlog, oldest first",
	Long: `Print, per rig, the work beads (task, bug or feature) in open, in_progress,
blocked or hooked status whose last update is more than 14 days old: the rig's
count by priority, then each bead's id, priority, assignee, age in days and
title, oldest first. Deferred beads are left out, and so is any bead labeled
handoff: a crew session's handoff bead is its resume record. A rig lists at most
20 beads; the count covers every stale bead of the rig.

The town tracker (hq- beads) and the claude tracker (claude- beads, when the town
has a claude-beads entry) print after the rigs as "town" and "claude". A claude-beads
entry that is not a readable directory prints as an unavailable "claude" line.

A rig or tracker whose beads cannot be read prints one "rig <name>: unavailable"
line instead, the others still print, and the command exits non-zero after
printing. Read-only: no bead is written and no model is called.

Examples:
  gt backlog digest`,
	Args: cobra.NoArgs,
	RunE: runBacklogDigestCmd,
}

func init() {
	backlogCmd.AddCommand(backlogDigestCmd)
	rootCmd.AddCommand(backlogCmd)
}

func runBacklogDigestCmd(cmd *cobra.Command, args []string) error {
	return runBacklogDigestFrom(cmd.OutOrStdout(), workspace.FindFromCwdOrError, readRigBeads, time.Now())
}

// runBacklogDigestFrom is runBacklogDigestCmd's body with the workspace lookup
// and the bead read injected, so the refusals have tests needing no chdir or bd.
func runBacklogDigestFrom(out io.Writer, find func() (string, error), read func(beadsDir string) ([]*beads.Issue, error), now time.Time) error {
	townRoot, err := find()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}
	return runBacklogDigest(out, func() ([]backlogRig, error) {
		return readBacklogTrackers(townRoot, read, os.Lstat, os.Stat)
	}, now)
}

// backlogRig is one rig's open beads, or the error that kept them unreadable.
// A rig with err is never handed to Build: an unread rig is not a rig with no
// stale beads.
type backlogRig struct {
	name  string
	beads []*beads.Issue
	err   error
}

// backlogLister lists the town's rigs and each rig's open beads. It is the
// seam a test replaces with fake rigs, so no bd runs.
type backlogLister func() ([]backlogRig, error)

// readBacklogRigs lists the town's registered rigs, sorted by name, and reads
// each rig's open beads with read. One rig's failed read is kept on the rig and
// leaves the other rigs' answers intact.
func readBacklogRigs(townRoot string, read func(beadsDir string) ([]*beads.Issue, error)) ([]backlogRig, error) {
	rigsConfig, err := config.LoadRigsConfigOrEmpty(filepath.Join(townRoot, "mayor", "rigs.json"))
	if err != nil {
		return nil, fmt.Errorf("loading rigs config: %w", err)
	}
	names := slices.Sorted(maps.Keys(rigsConfig.Rigs))
	rigs := make([]backlogRig, 0, len(names))
	for _, name := range names {
		issues, err := read(beads.ResolveBeadsDir(filepath.Join(townRoot, name)))
		rigs = append(rigs, backlogRig{name: name, beads: issues, err: err})
	}
	return rigs, nil
}

// readBacklogTrackers returns readBacklogRigs's rows and then the town tracker
// ("town") and the claude tracker ("claude"). The claude row exists only when
// claude-beads is there: an lstat not-exist leaves it out, while any other lstat
// error, any stat error (a dangling link included) or a non-directory keeps its
// error on the row. A rig named like a tracker is refused, since its row would
// share the tracker's name.
func readBacklogTrackers(townRoot string, read func(beadsDir string) ([]*beads.Issue, error), lstat, stat func(string) (os.FileInfo, error)) ([]backlogRig, error) {
	rigs, err := readBacklogRigs(townRoot, read)
	if err != nil || len(rigs) == 0 {
		return nil, err
	}
	for _, r := range rigs {
		if r.name == "town" || r.name == "claude" {
			return nil, fmt.Errorf("rig %q is named like a tracker: rename it in mayor/rigs.json", r.name)
		}
	}
	issues, err := read(beads.ResolveBeadsDir(townRoot))
	rigs = append(rigs, backlogRig{name: "town", beads: issues, err: err})
	claudeRoot := filepath.Join(townRoot, "claude-beads")
	_, err = lstat(claudeRoot)
	if errors.Is(err, os.ErrNotExist) {
		return rigs, nil
	}
	if err != nil {
		return append(rigs, backlogRig{name: "claude", err: fmt.Errorf("lstat claude-beads: %w", err)}), nil
	}
	info, err := stat(claudeRoot)
	if err != nil {
		return append(rigs, backlogRig{name: "claude", err: fmt.Errorf("stat claude-beads: %w", err)}), nil
	}
	if !info.IsDir() {
		return append(rigs, backlogRig{name: "claude", err: errors.New("claude-beads is not a directory")}), nil
	}
	issues, err = read(beads.ResolveBeadsDir(claudeRoot))
	return append(rigs, backlogRig{name: "claude", beads: issues, err: err}), nil
}

// backlogStatuses are the states of work to report: open work and work somebody
// claimed and left behind. Deferred beads are parked on purpose and stay out.
const backlogStatuses = "open,in_progress,blocked,hooked"

// backlogBeadLister is the one call listStaleWork makes on a rig's store, so a
// test stands a fake in for bd.
type backlogBeadLister interface {
	List(beads.ListOptions) ([]*beads.Issue, error)
}

// listStaleWork reads a rig's open, in_progress, blocked and hooked beads and
// drops beads labeled handoff: a crew session's handoff bead is its resume
// record, stays in progress by design and is not work to pick up. A failed List
// returns its error and no beads.
func listStaleWork(lister backlogBeadLister) ([]*beads.Issue, error) {
	issues, err := lister.List(beads.ListOptions{Status: backlogStatuses})
	if err != nil {
		return nil, err
	}
	work := make([]*beads.Issue, 0, len(issues))
	for _, is := range issues {
		if !slices.Contains(is.Labels, "handoff") {
			work = append(work, is)
		}
	}
	return work, nil
}

// readRigBeads is the production read: bd pinned to the rig's own database (no
// prefix routing), bounded at backlogRigTimeout.
func readRigBeads(beadsDir string) ([]*beads.Issue, error) {
	env := append(os.Environ(), "BEADS_DIR="+beadsDir)
	store := beads.NewPlain(filepath.Dir(beadsDir), env).WithTimeout(backlogRigTimeout)
	return listStaleWork(store)
}

// runBacklogDigest builds the digest from what the lister reports and writes
// one block per rig, in the lister's order. A rig that could not be read
// prints one "unavailable" line instead. Every rig prints before the function
// returns an error, so the exit is non-zero and no rig is silently left out.
// A lister that reports no rigs is refused: an empty registry is not a clean
// backlog.
func runBacklogDigest(out io.Writer, list backlogLister, now time.Time) error {
	rigs, err := list()
	if err != nil {
		return err
	}
	if len(rigs) == 0 {
		return errors.New("no rigs registered in this town")
	}
	readable := make([]backlog.RigBeads, 0, len(rigs))
	for _, r := range rigs {
		if r.err == nil {
			readable = append(readable, backlog.RigBeads{Rig: r.name, Beads: r.beads})
		}
	}
	digest := backlog.Build(readable, now, backlogDays)
	byRig := make(map[string]backlog.RigDigest, len(digest.Rigs))
	for _, d := range digest.Rigs {
		byRig[d.Rig] = d
	}
	failed := 0
	for _, r := range rigs {
		if r.err != nil {
			failed++
			fmt.Fprintf(out, "rig %s: unavailable (%s)\n", r.name, searchFailureReason(r.err))
			continue
		}
		writeRigDigest(out, byRig[r.name])
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d rigs could not be read", failed, len(rigs))
	}
	return nil
}

// writeRigDigest prints one rig's count by priority and its listed beads,
// oldest first.
func writeRigDigest(out io.Writer, d backlog.RigDigest) {
	if d.Count == 0 {
		fmt.Fprintf(out, "%s: no stale beads\n", d.Rig)
		return
	}
	noun := "beads"
	if d.Count == 1 {
		noun = "bead"
	}
	fmt.Fprintf(out, "%s: %d stale %s (%s)\n", d.Rig, d.Count, noun, priorityCounts(d.ByPriority))
	for _, e := range d.Beads {
		fmt.Fprintf(out, "  %s [P%d] %s %s %s\n", e.ID, e.Priority, e.Assignee, e.Age(), e.Title)
	}
}

// priorityCounts renders a count by priority, lowest priority number first, as
// "P1 2, P2 1".
func priorityCounts(byPriority map[int]int) string {
	parts := make([]string, 0, len(byPriority))
	for _, p := range slices.Sorted(maps.Keys(byPriority)) {
		parts = append(parts, fmt.Sprintf("P%d %d", p, byPriority[p]))
	}
	return strings.Join(parts, ", ")
}
