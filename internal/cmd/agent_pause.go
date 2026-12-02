// Per-agent sanctioned pause (gt agent pause / gt agent resume).
//
// An operator freeze (SIGSTOP) of a misbehaving agent is
// indistinguishable from a stuck agent: the stuck-agent dog respawned a
// frozen flint 20 minutes later, and the witness patrol restarted parked
// agents (gt-ahik). This command is the
// sanctioned pause: it writes a durable pause marker (the only source of
// truth every scanner reads), then mirrors agent_state=paused onto the agent
// bead for display. It sends the session no signal: tmux SIGCONTs a stopped
// pane, so a freeze never held (gt-4k3fj.4). The session finishes or idles;
// the marker keeps every restart and kill away from it.
//
// Every scanner that can resurrect a session (patrol scan, the polecat
// staleness assessor)
// consults the pause marker and reports "do not touch" instead of
// restarting. gt status shows PAUSED with the reason.
package cmd

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/agentpause"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/workspace"
)

var agentPauseReason string

var agentCmd = &cobra.Command{
	Use:     "agent",
	GroupID: GroupAgents,
	Short:   "Manage agents (pause/resume individual agents)",
	RunE:    requireSubcommand,
	Long: `Manage agents.

  gt agent pause <rig>/<name> --reason "..."   Park a polecat: no restarts or kills
  gt agent resume <address>                    Clear a pause

Pause targets a polecat: it is only meaningful where a scanner reads the
marker it writes. Resume accepts any agent address, including a stale
deacon/witness/refinery/crew marker or bead mirror left by an older
build.`,
}

var agentPauseCmd = &cobra.Command{
	Use:   "pause <rig>/<name>",
	Short: "Pause a polecat: write a pause marker and sync agent_state=paused",
	Long: `Pause a polecat so no scanner (patrol scan, polecat staleness) will
restart or nuke it.

Writes a durable pause marker and syncs the agent bead to
agent_state=paused. The session is not signaled: it finishes its
current work or idles, and the supervisor refuses to restart or kill it
while the marker stands.

Only polecat is supported: it is the only role any scanner consults the
pause marker for. Other roles are refused.

Use --reason to record why the agent was paused (shown in gt status
and in scanner log output).

Resume with: gt agent resume <address>`,
	Args: cobra.ExactArgs(1),
	RunE: runAgentPause,
}

var agentResumeCmd = &cobra.Command{
	Use:   "resume <address>",
	Short: "Resume a paused agent: clear the pause marker",
	Long: `Resume an agent that was paused with gt agent pause.

Clears the pause marker. The agent bead is not read or written: the
marker is the only source of truth.

Unlike pause, resume accepts any agent address: it exists to clear a
stale marker, not just to undo a pause this command wrote.`,
	Args: cobra.ExactArgs(1),
	RunE: runAgentResume,
}

func init() {
	agentPauseCmd.Flags().StringVarP(&agentPauseReason, "reason", "r", "", "Reason for the pause (shown in gt status)")
	agentCmd.AddCommand(agentPauseCmd)
	agentCmd.AddCommand(agentResumeCmd)
	rootCmd.AddCommand(agentCmd)
}

// agentAddr is a parsed pause target: identity plus its agent bead ID.
type agentAddr struct {
	*session.AgentIdentity
	BeadID string
}

// pauseGatedRoles lists the roles at least one scanner actually consults the
// pause marker for: the witness zombie/stall paths (DetectZombiePolecats,
// DetectStalledPolecats, RestartPolecatSession) gate on agentpause.PauseGate,
// and all of them only ever act on polecats. Witness, refinery, deacon, and crew restarts run
// through code that never reads this marker, so a pause written for them
// would look like it worked and would not (gt-ahik, om kgx0).
var pauseGatedRoles = map[session.Role]bool{
	session.RolePolecat: true,
}

// checkPauseGated refuses a pause target that no scanner honors, rather
// than writing a marker that silently does nothing.
func checkPauseGated(role session.Role) error {
	if pauseGatedRoles[role] {
		return nil
	}
	return fmt.Errorf("gt agent pause does not support role %q: no scanner consults its pause marker for this role", role)
}

// parseAgentAddr parses an address for gt agent pause/resume.
// Accepts <rig>/<name> (polecat) and <rig>/crew/<name>.
func parseAgentAddr(reg *session.PrefixRegistry, address string) (*agentAddr, error) {
	id, err := session.ParseAddressWithRegistry(address, reg)
	if err != nil {
		return nil, fmt.Errorf("invalid agent address %q: %w", address, err)
	}
	addr := &agentAddr{AgentIdentity: id}
	// One role/name mapping (roleAndName), so the bead ID derived here and
	// the marker coordinates derived from the same *agentAddr elsewhere never
	// disagree (gt-ahik: a duplicated switch here once drifted from
	// roleAndName's).
	role, name := addr.roleAndName()
	addr.BeadID = beads.AgentBeadIDWithPrefix(reg.PrefixForRig(id.Rig), id.Rig, role, name)
	return addr, nil
}

// roleAndName returns the agent-bead role and name for this target.
func (a *agentAddr) roleAndName() (string, string) {
	switch a.Role {
	case session.RoleCrew:
		return constants.RoleCrew, a.Name
	case session.RolePolecat:
		return constants.RolePolecat, a.Name
	default:
		return string(a.Role), a.Name
	}
}

// displayAddress returns the address to print for this target, derived from
// the marker coordinates rather than from the caller's string. One agent
// under two names is a copy-paste bug waiting to happen at the moment an
// operator is freezing something (gt-wisp-6ajo), and the derived form still
// parses, so the printed "resume with" line is copy-pasteable.
func (a *agentAddr) displayAddress(role, name string) string {
	if addr := agentpause.AddressFor(a.Rig, role, name); addr != "" {
		return addr
	}
	return a.Address()
}

// readAgentState reads the agent bead's current agent_state verbatim, or ""
// when the bead cannot be read or carries no agent fields.
func readAgentState(townRoot, beadID string) string {
	issue, fields, err := beads.GetAgentBead(beads.New(townRoot), beadID)
	if err != nil || issue == nil || fields == nil {
		return ""
	}
	return beads.ResolveAgentState(issue.Description, fields.AgentState)
}

// currentAgentState returns the agent bead's current agent_state, or "" when
// the bead cannot be read, carries no agent fields, or already reads
// "paused". Used to capture the pre-pause state so `gt agent resume` can
// restore it instead of blindly writing "idle" (gt-ahik).
func currentAgentState(townRoot, beadID string) string {
	state := readAgentState(townRoot, beadID)
	if beads.AgentState(state) == beads.AgentStatePaused {
		// Already paused (idempotent re-pause after a repair): there is no
		// real prior state to capture, so fall back to the caller's default.
		return ""
	}
	return state
}

func runAgentPause(cmd *cobra.Command, args []string) error {
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}
	target, err := parseAgentAddr(townRegistry(), args[0])
	if err != nil {
		return err
	}
	if err := checkPauseGated(target.Role); err != nil {
		return err
	}
	role, name := target.roleAndName()
	display := target.displayAddress(role, name)

	// Idempotency: already paused? A marker that exists but cannot be read
	// is reported as paused *and* as an error (agentpause.IsPaused fails
	// closed). Don't treat that as "already paused" — Pause rewrites the
	// marker atomically, which is the repair.
	if paused, st, perr := agentpause.IsPaused(townRoot, target.Rig, role, name); perr != nil {
		style.PrintWarning("existing pause marker for %s is unreadable (%v); rewriting it", display, perr)
	} else if paused {
		fmt.Printf("%s %s is already paused\n", style.Dim.Render("○"), display)
		if st != nil && st.Reason != "" {
			fmt.Printf("  Reason: %s\n", st.Reason)
		}
		return nil
	}

	// Capture the bead's current agent_state before overwriting it, so the
	// marker records what it was (gt-ahik). The marker keeps this field;
	// resume no longer restores it.
	priorState := currentAgentState(townRoot, target.BeadID)

	// 1. Durable marker file (the only source of truth for scanners).
	if err := agentpause.Pause(townRoot, target.Rig, role, name, agentPauseReason, "human", priorState); err != nil {
		return fmt.Errorf("writing pause marker: %w", err)
	}

	// 2. Mirror agent_state=paused onto the agent bead for display. Best-effort
	//    and never consulted by any scanner — the marker file above is what
	//    gates restarts, so a Dolt blip here cannot undo the pause.
	if err := beads.UpdateAgentState(beads.New(townRoot), target.BeadID, string(beads.AgentStatePaused)); err != nil {
		style.PrintWarning("could not mirror agent_state=paused to bead %s: %v", target.BeadID, err)
	}

	fmt.Printf("%s %s paused\n", style.Bold.Render("⏸️"), display)
	if agentPauseReason != "" {
		fmt.Printf("  Reason: %s\n", agentPauseReason)
	}
	fmt.Printf("  Session: %s\n", target.SessionName())
	fmt.Printf("  Marker: %s\n", agentpause.FilePath(townRoot, target.Rig, role, name))
	fmt.Println()
	fmt.Println("Patrol scan and the polecat staleness checks will not touch it.")
	fmt.Printf("Resume with: %s\n", style.Dim.Render("gt agent resume "+display))
	return nil
}

func runAgentResume(cmd *cobra.Command, args []string) error {
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}
	target, err := parseAgentAddr(townRegistry(), args[0])
	if err != nil {
		return err
	}
	return resumeAgent(cmd.OutOrStdout(), townRoot, target)
}

// resumeAgent clears target's pause marker under townRoot. The marker is the
// only source of truth (gt-ahik): resume reads it, not the agent bead.
func resumeAgent(w io.Writer, townRoot string, target *agentAddr) error {
	role, name := target.roleAndName()
	display := target.displayAddress(role, name)

	// An unreadable marker counts as paused (fail closed, same as PauseGate) —
	// clear it below rather than leave a broken file behind.
	paused, st, ferr := agentpause.IsPaused(townRoot, target.Rig, role, name)
	if ferr != nil {
		style.PrintWarning("pause marker for %s is unreadable (%v); clearing it anyway", display, ferr)
	}
	if !paused {
		fmt.Fprintf(w, "%s %s is not paused\n", style.Dim.Render("○"), display)
		return nil
	}
	if st != nil && st.Reason != "" {
		fmt.Fprintf(w, "  Was paused: %s\n", st.Reason)
	}

	// Clear the marker file (no-op if it is already gone).
	if err := agentpause.Resume(townRoot, target.Rig, role, name); err != nil {
		return fmt.Errorf("removing pause marker: %w", err)
	}

	fmt.Fprintf(w, "%s %s resumed\n", style.Bold.Render("▶️"), display)
	fmt.Fprintf(w, "  Session: %s\n", target.SessionName())
	return nil
}
