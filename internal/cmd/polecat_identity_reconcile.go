package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/workspace"
)

var (
	polecatIdentityReconcileApply      bool
	polecatIdentityReconcileDeleteOnly bool
	polecatIdentityReconcileRigRow     bool
	polecatIdentityReconcileID         string
)

var polecatIdentityReconcileCmd = &cobra.Command{
	Use:   "reconcile [<rig>/<name>]",
	Short: "Delete a finished legacy agent-bead record from the town database",
	Long: `Deletes ONE retired agent-bead row from the town database (gt-a6g, P5).

The merge, archive and verify paths are retired with the agent beads: only
--delete-only remains, and the command refuses without it. A dry run (no
--apply) names the record it would delete and writes nothing; --apply deletes.
A row that still holds work (hook_bead set) or has not finished is refused.

The delete is store-pinned: an ID the town database does not hold is refused,
so a live seat whose row is in the rig database is never touched, and bd's
prefix routing cannot redirect the delete to the rig row (gt-1361).

With --rig-row, --delete-only deletes ONE finished gt:agent row from the rig
database its ID routes to instead of the town database, for rows the town
database does not hold. A row that still holds work (hook_bead set) or is not
finished is refused by the same verdict.

The positional argument accepts:
  <rig>/<name>        polecat worker
  <rig>/crew/<name>   named crew worker

Use --id to pass a raw agent bead ID directly (e.g. gt-gastown-refinery),
bypassing <rig>/<name> parsing entirely — needed for legacy IDs the builder
above cannot reconstruct.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var arg string
		if len(args) == 1 {
			arg = args[0]
		}
		townRoot, err := workspace.FindFromCwd()
		if err != nil {
			return err
		}
		id, err := resolveReconcileID(townRoot, polecatIdentityReconcileID, arg)
		if err != nil {
			return err
		}
		if polecatIdentityReconcileRigRow {
			return runReconcileRigRow(os.Stdout, rigRowStores{}, rigRowDeleteStores{}, townRoot, id, polecatIdentityReconcileApply, polecatIdentityReconcileDeleteOnly)
		}
		return runReconcile(os.Stdout, reconcileStores{}, townRoot, id, polecatIdentityReconcileApply, polecatIdentityReconcileDeleteOnly)
	},
}

func init() {
	polecatIdentityReconcileCmd.Flags().BoolVar(&polecatIdentityReconcileApply, "apply", false, "perform the delete (default is dry-run)")
	polecatIdentityReconcileCmd.Flags().BoolVar(&polecatIdentityReconcileDeleteOnly, "delete-only", false, "delete the legacy town row; the only supported mode")
	polecatIdentityReconcileCmd.Flags().BoolVar(&polecatIdentityReconcileRigRow, "rig-row", false, "with --delete-only, delete a finished agent row from its own rig database instead of the town database")
	polecatIdentityReconcileCmd.Flags().StringVar(&polecatIdentityReconcileID, "id", "", "raw agent bead ID to delete, bypassing <rig>/<name> parsing")
	polecatIdentityCmd.AddCommand(polecatIdentityReconcileCmd)
}

// resolveReconcileID builds the agent bead ID to reconcile from either the
// --id override or the <rig>/<name> positional argument.
//
// <rig>/<name> defaults to a polecat worker name for backward compatibility,
// and "crew/<name>" resolves to a named crew worker. Legacy IDs that don't fit
// this shape (e.g. a collapsed prefix==rig singleton) must use --id.
func resolveReconcileID(townRoot, rawID, arg string) (string, error) {
	if rawID != "" {
		if arg != "" {
			return "", fmt.Errorf("--id and <rig>/<name> are mutually exclusive")
		}
		return rawID, nil
	}
	if arg == "" {
		return "", fmt.Errorf("expected <rig>/<name> or --id")
	}
	parts := strings.Split(arg, "/")
	rig := parts[0]
	if rig == "" {
		return "", fmt.Errorf("expected <rig>/<name>, got %q", arg)
	}
	prefix := beads.GetPrefixForRig(townRoot, rig)
	switch len(parts) {
	case 2:
		return beads.PolecatBeadIDWithPrefix(prefix, rig, parts[1]), nil
	case 3:
		if parts[1] != constants.RoleCrew || parts[2] == "" {
			return "", fmt.Errorf("expected <rig>/<name> or <rig>/crew/<name>, got %q", arg)
		}
		return beads.CrewBeadIDWithPrefix(prefix, rig, parts[2]), nil
	default:
		return "", fmt.Errorf("expected <rig>/<name> or <rig>/crew/<name>, got %q", arg)
	}
}

// reconcileStore is a database as reconcile reads and deletes from it, with
// no prefix routing; *beads.Beads from beads.NewRigLocal implements it.
type reconcileStore interface {
	GetAgentBeadInStoreOnly(id string) (*beads.Issue, *beads.AgentFields, error)
	DeleteLegacyAgentBead(id string) error
}

// reconcileStores opens the database reconcile reads and deletes from. The
// zero value is bd; unit tests answer from fakes.
type reconcileStores struct {
	// local opens the database of dir alone; nil is beads.NewRigLocal.
	local func(dir string) reconcileStore
}

func (s reconcileStores) localAt(dir string) reconcileStore {
	if s.local == nil {
		return beads.NewRigLocal(dir)
	}
	return s.local(dir)
}

// runReconcile is the testable core of `gt polecat identity reconcile`.
func runReconcile(out io.Writer, stores reconcileStores, townRoot, id string, apply, deleteOnly bool) error {
	if !deleteOnly {
		return fmt.Errorf("refusing %s: the merge path is retired; re-run with --delete-only", id)
	}
	townBeadsDir := beads.GetTownBeadsPath(townRoot)
	if beads.ResolveBeadsDir(beads.ResolveBeadsDirForID(townBeadsDir, id)) == beads.ResolveBeadsDir(townBeadsDir) {
		return fmt.Errorf("%s routes to the town database; nothing to delete", id)
	}
	// The one read the delete keeps: the row about to be removed, pinned.
	store := stores.localAt(townRoot)
	issue, fields, err := store.GetAgentBeadInStoreOnly(id)
	if err != nil {
		return fmt.Errorf("reading legacy town row %s: %w", id, err)
	}
	// A refused row is an error in dry-run too, so a script sees exit 1.
	if refusal := legacyRowRefusal(id, issue, fields); refusal != "" {
		return errors.New(refusal)
	}
	if !apply {
		if issue == nil {
			return fmt.Errorf("refusing %s: not present in the town database; nothing to delete", id)
		}
		fmt.Fprintf(out, "dry-run: nothing written; --apply --delete-only would delete %s from the town database.\n", id)
		return nil
	}
	if err := store.DeleteLegacyAgentBead(id); err != nil {
		return fmt.Errorf("deleting town row %s: %w", id, err)
	}
	fmt.Fprintf(out, "deleted %s: legacy town row removed\n", id)
	return nil
}

// legacyRowRefusal names why a present legacy town row must not be deleted,
// or returns "" when it is finished (an absent row returns "" here: with
// --apply the store refuses it). "closed" and "deferred" are legacy states.
func legacyRowRefusal(id string, issue *beads.Issue, fields *beads.AgentFields) string {
	if issue == nil {
		return ""
	}
	if fields.HookBead != "" {
		return fmt.Sprintf("refusing %s: hook_bead is %q, so the seat still holds work", id, fields.HookBead)
	}
	switch beads.AgentState(fields.AgentState) {
	case beads.AgentStateDone, beads.AgentStateStuck, "closed", "deferred":
		return ""
	}
	return fmt.Sprintf("refusing %s: agent_state is %q, not a finished state (done, closed, stuck or deferred)", id, fields.AgentState)
}

// rigRowDeleter is a pinned rig database as runReconcileRigRow deletes from it.
type rigRowDeleter interface {
	DeleteLegacyAgentBead(id string) error
}

// rigRowDeleteStores opens the rig database a deletable row is deleted from.
// The zero value is beads.NewPinned; unit tests answer from fakes.
type rigRowDeleteStores struct {
	pinned func(dir string) rigRowDeleter
}

func (s rigRowDeleteStores) pinnedAt(dir string) rigRowDeleter {
	if s.pinned == nil {
		return beads.NewPinned(dir)
	}
	return s.pinned(dir)
}

// runReconcileRigRow is the testable core of `gt polecat identity reconcile
// --rig-row`: it deletes ONE finished gt:agent row from the rig database its
// ID routes to, writing nothing before --apply.
func runReconcileRigRow(out io.Writer, reads rigRowStores, deletes rigRowDeleteStores, townRoot, id string, apply, deleteOnly bool) error {
	if !deleteOnly {
		return fmt.Errorf("refusing %s: --rig-row requires --delete-only", id)
	}
	if id == "" {
		return errors.New("refusing --rig-row: an id is required (--id or <rig>/<name>)")
	}
	status, fields, err := readRigRow(townRoot, id, reads)
	if err != nil {
		return err
	}
	if deletable, reason := rigRowVerdict(status, fields); !deletable {
		return fmt.Errorf("refusing %s: %s", id, reason)
	}
	if !apply {
		fmt.Fprintf(out, "dry-run: nothing written; --apply --delete-only --rig-row would delete %s from its rig database.\n", id)
		return nil
	}
	rigDir := beads.ResolveBeadsDirForID(beads.GetTownBeadsPath(townRoot), id)
	if err := deletes.pinnedAt(rigDir).DeleteLegacyAgentBead(id); err != nil {
		return fmt.Errorf("deleting rig row %s: %w", id, err)
	}
	fmt.Fprintf(out, "deleted %s: rig row removed\n", id)
	return nil
}
