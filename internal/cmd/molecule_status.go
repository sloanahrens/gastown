package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/workspace"
)

// moleculeIssueType is bd's issue type for a molecule root: the one issue type
// whose empty step list means "steps are not tracked" rather than "this is not
// a molecule".
const moleculeIssueType = "molecule"

// Note: Agent field parsing is now in internal/beads/fields.go (AgentFields, ParseAgentFields)

// buildAgentBeadID constructs the agent bead ID from an agent identity.
// Uses canonical naming: prefix-rig-role-name
// Rig-level agents use the rig's prefix.
// Examples:
//   - "gastown/nux" (polecat) -> "gt-gastown-polecat-nux"
//   - "gastown/crew/max" -> "gt-gastown-crew-max"
//
// If role is unknown, it tries to infer from the identity string.
// townRoot is needed to look up the rig's configured prefix.
func buildAgentBeadID(identity string, role Role, townRoot string) string {
	parts := strings.Split(identity, "/")

	// Helper to get prefix for a rig
	getPrefix := func(rig string) string {
		return config.GetRigPrefix(townRoot, rig)
	}

	// An unreadable rigs.json yields no prefix, and an id built from none is
	// malformed: return no id, which every caller already checks for.
	if len(parts) >= 2 && getPrefix(parts[0]) == "" {
		return ""
	}

	// If role is unknown or empty, try to infer from identity
	if role == RoleUnknown || role == Role("") {
		switch {
		case len(parts) == 2:
			// Assume rig/name is a polecat
			return beads.PolecatBeadIDWithPrefix(getPrefix(parts[0]), parts[0], parts[1])
		case len(parts) == 3 && parts[1] == "crew":
			// rig/crew/name - crew member
			return beads.CrewBeadIDWithPrefix(getPrefix(parts[0]), parts[0], parts[2])
		case len(parts) == 3 && parts[1] == "polecats":
			// rig/polecats/name - explicit polecat
			return beads.PolecatBeadIDWithPrefix(getPrefix(parts[0]), parts[0], parts[2])
		default:
			return ""
		}
	}

	switch role {
	case RolePolecat:
		// Handle both 2-part (rig/name) and 3-part (rig/polecats/name) formats
		if len(parts) == 3 && parts[1] == "polecats" {
			return beads.PolecatBeadIDWithPrefix(getPrefix(parts[0]), parts[0], parts[2])
		}
		if len(parts) >= 2 {
			return beads.PolecatBeadIDWithPrefix(getPrefix(parts[0]), parts[0], parts[1])
		}
		return ""
	case RoleCrew:
		if len(parts) >= 3 && parts[1] == "crew" {
			return beads.CrewBeadIDWithPrefix(getPrefix(parts[0]), parts[0], parts[2])
		}
		return ""
	default:
		return ""
	}
}

// resolveHookAgentBeadID reports the agent id gt hook status shows for target:
// a polecat's from its intent record, empty when that record is absent or
// unreadable with no bead read; every other role keeps the bead check (gt-wgfmdn).
func resolveHookAgentBeadID(target string, role Role, townRoot, workDir string, b beads.Client) string {
	seatRole, rig, name := parseRoleString(target)
	agentBeadID := buildAgentBeadID(target, role, townRoot)
	if agentBeadID == "" {
		return ""
	}
	if seatRole == RolePolecat {
		if recorded, err := intent.Exists(townRoot, intent.Seat{Rig: rig, Role: string(seatRole), Name: name}); err != nil || !recorded {
			return ""
		}
		return agentBeadID
	}
	agentB := b
	if path := beads.ResolveHookDir(townRoot, agentBeadID, workDir); path != workDir {
		agentB = beads.New(path)
	}
	if agentBead, err := agentB.Show(agentBeadID); err != nil || !beads.IsAgentBead(agentBead) {
		return ""
	}
	return agentBeadID
}

// MoleculeProgressInfo contains progress information for a molecule instance.
type MoleculeProgressInfo struct {
	RootID       string   `json:"root_id"`
	RootTitle    string   `json:"root_title"`
	MoleculeID   string   `json:"molecule_id,omitempty"`
	NoSteps      bool     `json:"no_steps,omitempty"` // the root poured no step beads (bonded root-only)
	TotalSteps   int      `json:"total_steps"`
	DoneSteps    int      `json:"done_steps"`
	InProgress   int      `json:"in_progress_steps"`
	ReadySteps   []string `json:"ready_steps"`
	BlockedSteps []string `json:"blocked_steps"`
	Percent      int      `json:"percent_complete"`
	Complete     bool     `json:"complete"`
}

// noStepsPouredLine is what a molecule reader prints for a molecule bonded
// root-only: it carries its checklist in the formula and pours no step beads.
const noStepsPouredLine = "no steps poured (root-only): the checklist is in the formula, read it with gt prime --step"

// MoleculeStatusInfo contains status information for an agent's work.
type MoleculeStatusInfo struct {
	Target           string                `json:"target"`
	Role             string                `json:"role"`
	AgentBeadID      string                `json:"agent_bead_id,omitempty"` // The agent bead if found
	HasWork          bool                  `json:"has_work"`
	PinnedBead       *beads.Issue          `json:"pinned_bead,omitempty"`
	AttachedMolecule string                `json:"attached_molecule,omitempty"`
	AttachedFormula  string                `json:"attached_formula,omitempty"`
	AttachedAt       string                `json:"attached_at,omitempty"`
	AttachedArgs     string                `json:"attached_args,omitempty"`
	AttachedVars     []string              `json:"attached_vars,omitempty"`
	IsWisp           bool                  `json:"is_wisp"`
	Progress         *MoleculeProgressInfo `json:"progress,omitempty"`
	NextAction       string                `json:"next_action,omitempty"`
}

// MoleculeCurrentInfo contains info about what an agent should be working on.
type MoleculeCurrentInfo struct {
	Identity      string `json:"identity"`
	HandoffID     string `json:"handoff_id,omitempty"`
	HandoffTitle  string `json:"handoff_title,omitempty"`
	MoleculeID    string `json:"molecule_id,omitempty"`
	MoleculeTitle string `json:"molecule_title,omitempty"`
	StepsComplete int    `json:"steps_complete"`
	StepsTotal    int    `json:"steps_total"`
	CurrentStepID string `json:"current_step_id,omitempty"`
	CurrentStep   string `json:"current_step,omitempty"`
	Status        string `json:"status"`          // "working", "naked", "complete", "blocked", "unknown"
	Error         string `json:"error,omitempty"` // why Status is "unknown"
}

func runMoleculeProgress(cmd *cobra.Command, args []string) error {
	workDir, err := findLocalBeadsDir()
	if err != nil {
		return fmt.Errorf("not in a beads workspace: %w", err)
	}

	return moleculeProgressRun{
		out:    os.Stdout,
		client: beads.New(workDir),
		rootID: args[0],
		asJSON: moleculeJSON,
	}.run()
}

// moleculeProgressRun is one gt mol progress call with its environment
// resolved, so a test drives it without a beads workspace.
type moleculeProgressRun struct {
	out    io.Writer
	client beads.Client
	rootID string
	asJSON bool
}

func (r moleculeProgressRun) run() error {
	// Get the root issue
	root, err := r.client.Show(r.rootID)
	if err != nil {
		return fmt.Errorf("getting root issue: %w", err)
	}

	// Find all children of the root issue
	children, err := r.client.List(beads.ListOptions{
		Parent:   r.rootID,
		Status:   "all",
		Priority: -1,
	})
	if err != nil {
		return fmt.Errorf("listing children: %w", err)
	}

	if len(children) == 0 {
		if root.Type != moleculeIssueType {
			return fmt.Errorf("no steps found for %s (not a molecule root?)", r.rootID)
		}
		// A molecule bonded root-only carries its checklist in the formula and
		// pours no step beads, so there is no progress to plot.
		return r.write(&MoleculeProgressInfo{RootID: r.rootID, RootTitle: root.Title, NoSteps: true})
	}

	progress, err := buildProgressInfo(r.client, root, children)
	if err != nil {
		return err
	}
	return r.write(progress)
}

// write prints progress to r.out, as JSON under --json and as the human
// report otherwise.
func (r moleculeProgressRun) write(progress *MoleculeProgressInfo) error {
	if r.asJSON {
		enc := json.NewEncoder(r.out)
		enc.SetIndent("", "  ")
		return enc.Encode(progress)
	}

	fmt.Fprintf(r.out, "\n%s %s\n\n", style.Bold.Render("🧬 Molecule Progress:"), progress.RootTitle)
	fmt.Fprintf(r.out, "  Root: %s\n", progress.RootID)
	if progress.MoleculeID != "" {
		fmt.Fprintf(r.out, "  Molecule: %s\n", progress.MoleculeID)
	}
	fmt.Fprintln(r.out)

	if progress.NoSteps {
		fmt.Fprintf(r.out, "  %s\n", noStepsPouredLine)
		return nil
	}

	// Progress bar
	barWidth := 20
	filled := (progress.Percent * barWidth) / 100
	bar := strings.Repeat("█", filled) + strings.Repeat("░", barWidth-filled)
	fmt.Fprintf(r.out, "  [%s] %d%% (%d/%d)\n\n", bar, progress.Percent, progress.DoneSteps, progress.TotalSteps)

	// Step status
	fmt.Fprintf(r.out, "  Done:        %d\n", progress.DoneSteps)
	fmt.Fprintf(r.out, "  In Progress: %d\n", progress.InProgress)
	fmt.Fprintf(r.out, "  Ready:       %d", len(progress.ReadySteps))
	if len(progress.ReadySteps) > 0 {
		fmt.Fprintf(r.out, " (%s)", strings.Join(progress.ReadySteps, ", "))
	}
	fmt.Fprintln(r.out)
	fmt.Fprintf(r.out, "  Blocked:     %d\n", len(progress.BlockedSteps))

	if progress.Complete {
		fmt.Fprintf(r.out, "\n  %s\n", style.Bold.Render("✓ Molecule complete!"))
	}

	return nil
}

// extractMoleculeID extracts the molecule ID from an issue's description.
func extractMoleculeID(description string) string {
	lines := strings.Split(description, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "instantiated_from:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "instantiated_from:"))
		}
	}
	return ""
}

func runMoleculeStatus(cmd *cobra.Command, args []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("getting current directory: %w", err)
	}

	// Find town root
	townRoot, err := workspace.FindFromCwd()
	if err != nil {
		return fmt.Errorf("finding workspace: %w", err)
	}
	if townRoot == "" {
		return fmt.Errorf("not in a Gas Town workspace")
	}

	// Determine target agent
	var target string
	var roleCtx RoleContext
	validationRole := RoleUnknown

	if len(args) > 0 {
		// Explicit target provided
		target = normalizeHookShowTarget(townRegistry(), args[0])
		callerCtx := detectRole(cwd, townRoot)
		validationRole = callerCtx.Role
	} else {
		// Use cwd-based detection for status display
		// This ensures we show the hook for the agent whose directory we're in,
		// not the agent from the GT_ROLE env var (which might be different if
		// we cd'd into another rig's crew/polecat directory)
		roleCtx = detectRole(cwd, townRoot)
		if roleCtx.Role == RoleUnknown {
			// Fall back to GT_ROLE when cwd doesn't identify an agent
			// (e.g., at rig root like ~/gt/beads instead of ~/gt/beads/witness)
			roleCtx, _ = GetRoleWithContext(cwd, townRoot)
		}
		target = buildAgentIdentity(roleCtx)
		if target == "" {
			return fmt.Errorf("cannot determine agent identity (role: %s)", roleCtx.Role)
		}
		validationRole = roleCtx.Role
	}
	if err := ensureRoleWorktreeIntegrity(cwd, townRoot, validationRole); err != nil {
		return err
	}

	// Find beads directory.
	// First try CWD-based discovery, then resolve to the correct rig database
	// based on the agent's identity. Without this, CWD at the town root (~/gt)
	// queries the hq database instead of the rig's database where hooked beads
	// actually live. See bd-hook-status-cwd-bug.
	workDir, err := findLocalBeadsDir()
	if err != nil {
		return fmt.Errorf("not in a beads workspace: %w", err)
	}

	// Resolve to the agent's rig beads directory if CWD-based discovery
	// found the wrong database. This matches runHookShow's resolution logic.
	if townRoot != "" {
		workDir = resolveHookLookupWorkDir(workDir, target, townRoot)
	}

	b := beads.New(workDir)

	// lookupHookedWork performs the full multi-step hook lookup for target,
	// returning the agent bead to display and the hooked bead it found. Called
	// in a retry loop for polecats to handle Dolt propagation lag.
	lookupHookedWork := func() (agentBeadID string, hookBead *beads.Issue) {
		// Resolve agent bead ID for display purposes only. A polecat's comes
		// from its intent record; every other role reads the bead. The bead's
		// hook_bead field is stale (GH#2371).
		agentBeadID = resolveHookAgentBeadID(target, roleCtx.Role, townRoot, workDir, b)

		// Query for active work using the authoritative source: bead status + assignee.
		hookedBeads, err := listAssignedActiveWork(b, target)
		if err != nil {
			return agentBeadID, nil
		}

		// For rig-level agents (polecats, crew), also search town-level beads.
		// When an hq-* bead is slung to a polecat, the bead lives in
		// townRoot/.beads, not the rig's .beads database.
		// See: https://github.com/steveyegge/gastown/issues/1438
		if len(hookedBeads) == 0 && townRoot != "" {
			townB := beads.New(filepath.Join(townRoot, ".beads"))
			if townWork, err := listAssignedActiveWork(townB, target); err == nil && len(townWork) > 0 {
				hookedBeads = townWork
			}
		}

		if len(hookedBeads) > 0 {
			return agentBeadID, hookedBeads[0]
		}
		return agentBeadID, nil
	}

	// Run the lookup. In polecat context, retry with backoff to handle Dolt
	// propagation lag between the sling write and the nudge arriving here.
	// See: https://github.com/steveyegge/gastown/issues/2389
	isPolecat := roleCtx.Role == RolePolecat ||
		(os.Getenv("GT_ROLE") != "" && func() bool {
			r, _, _ := parseRoleString(os.Getenv("GT_ROLE"))
			return r == RolePolecat
		}())

	agentBeadID, hookBead := lookupHookedWork()
	if hookBead == nil && isPolecat {
		const maxRetries = 5
		const baseBackoff = 500 * time.Millisecond
		const maxBackoff = 8 * time.Second
		for attempt := 1; attempt <= maxRetries; attempt++ {
			backoff := slingBackoff(attempt, baseBackoff, maxBackoff)
			clockwork.NewRealClock().Sleep(backoff)
			id, found := lookupHookedWork()
			if id != "" {
				agentBeadID = id
			}
			hookBead = found
			if hookBead != nil {
				break
			}
		}
	}

	return moleculeStatusRun{
		out:         os.Stdout,
		warn:        os.Stderr,
		client:      b,
		target:      target,
		role:        roleCtx.Role,
		agentBeadID: agentBeadID,
		hookBead:    hookBead,
		asJSON:      moleculeJSON,
		hints: func() {
			showGitDivergenceWarning()
			showRecentTrailSummary()
		},
	}.run()
}

// moleculeStatusRun is one gt mol status call with its environment resolved:
// the store the hook and its molecule are read from, the agent it names, what
// the lookup found and where its output goes, so a test drives the command body
// without a beads workspace.
type moleculeStatusRun struct {
	out         io.Writer
	warn        io.Writer
	client      beads.Client
	target      string
	role        Role
	agentBeadID string
	hookBead    *beads.Issue
	asJSON      bool
	// hints prints the git divergence warning and recent trail for the current
	// directory; nil prints nothing, so a test never touches a real checkout.
	hints func()
}

func (r moleculeStatusRun) run() error {
	status := MoleculeStatusInfo{
		Target:      r.target,
		Role:        string(r.role),
		AgentBeadID: r.agentBeadID,
	}

	if r.hookBead != nil {
		status.HasWork = true
		status.PinnedBead = r.hookBead

		// Check for attached molecule
		applyHookAttachment(r.warn, r.client, &status, r.hookBead)
	}

	// Determine next action if no work is slung
	switch {
	case !status.HasWork:
		status.NextAction = "Check inbox for work assignments: gt mail inbox"
	case status.AttachedMolecule == "" && status.AttachedFormula == "":
		status.NextAction = "Attach a molecule to start work: gt mol attach <bead-id> <molecule-id>"
	case status.AttachedFormula != "" && status.NextAction == "" && status.PinnedBead != nil:
		status.NextAction = "Show the workflow steps: gt prime or gt mol current"
	}

	// JSON output
	if r.asJSON {
		enc := json.NewEncoder(r.out)
		enc.SetIndent("", "  ")
		return enc.Encode(status)
	}

	// Human-readable output
	hints := r.hints
	if hints == nil {
		hints = func() {}
	}
	outputMoleculeStatus(r.out, status, hints)
	return nil
}

// applyHookAttachment reads hookBead's attachment into status, including the
// attached molecule's progress and the next action. w receives the warning
// when the molecule cannot be read; it is stderr because status prints to
// stdout.
func applyHookAttachment(w io.Writer, b beads.Client, status *MoleculeStatusInfo, hookBead *beads.Issue) {
	attachment := beads.ParseAttachmentFields(hookBead)
	if attachment == nil {
		return
	}
	status.AttachedMolecule = attachment.AttachedMolecule
	status.AttachedFormula = attachment.AttachedFormula
	status.AttachedAt = attachment.AttachedAt
	status.AttachedArgs = attachment.AttachedArgs
	status.AttachedVars = attachment.AttachedVars

	status.IsWisp = strings.Contains(hookBead.Description, "wisp: true") ||
		strings.Contains(hookBead.Description, "is_wisp: true")

	// A standalone formula keeps no molecule bead, so its steps hang off the
	// hooked bead itself.
	switch {
	case attachment.AttachedMolecule != "":
		status.Progress = moleculeProgressOrWarn(w, b, attachment.AttachedMolecule)
	case attachment.AttachedFormula != "":
		status.Progress = moleculeProgressOrWarn(w, b, hookBead.ID)
	default:
		return
	}
	status.NextAction = determineNextAction(*status)
}

// extractRoleFromIdentity extracts the role name from an agent identity string
// for handoff bead lookup. Handles trailing slashes (e.g. "crew/" → "crew")
// and compound paths (e.g. "gastown/crew/jack" → "jack").
func extractRoleFromIdentity(target string) string {
	target = strings.TrimRight(target, "/")
	parts := strings.Split(target, "/")
	return parts[len(parts)-1]
}

// buildAgentIdentity constructs the agent identity string from role context,
// matching the format used when setting assignee on hooked beads (see
// resolveSelfTarget in sling.go).
func buildAgentIdentity(ctx RoleContext) string {
	switch ctx.Role {
	case RolePolecat:
		return ctx.Rig + "/polecats/" + ctx.Polecat
	case RoleCrew:
		return ctx.Rig + "/crew/" + ctx.Polecat
	default:
		return ""
	}
}

// getMoleculeProgressInfo gets progress info for a molecule instance.
// moleculeProgressOrWarn is the molecule's progress, or nil with a warning on w
// when it cannot be read. Status output goes to stdout, so w is stderr.
func moleculeProgressOrWarn(w io.Writer, b beads.Client, moleculeRootID string) *MoleculeProgressInfo {
	progress, err := getMoleculeProgressInfo(b, moleculeRootID)
	if err != nil {
		style.FprintWarning(w, "progress unavailable: %v", err)
		return nil
	}
	return progress
}

func getMoleculeProgressInfo(b beads.Client, moleculeRootID string) (*MoleculeProgressInfo, error) {
	// Get the molecule root issue
	root, err := b.Show(moleculeRootID)
	if err != nil {
		return nil, fmt.Errorf("getting molecule root: %w", err)
	}

	// Find all children of the root issue
	children, err := b.List(beads.ListOptions{
		Parent:   moleculeRootID,
		Status:   "all",
		Priority: -1,
	})
	if err != nil {
		return nil, fmt.Errorf("listing children: %w", err)
	}

	if len(children) == 0 {
		// A molecule bonded root-only pours no step beads: its checklist lives
		// in the formula. Any other childless bead is a simple issue, not a
		// molecule, and has no progress to report.
		if root.Type == moleculeIssueType {
			return &MoleculeProgressInfo{
				RootID:    moleculeRootID,
				RootTitle: root.Title,
				NoSteps:   true,
			}, nil
		}
		return nil, nil
	}

	return buildProgressInfo(b, root, children)
}

// buildProgressInfo categorizes the poured steps of root into progress.
func buildProgressInfo(b beads.Client, root *beads.Issue, children []*beads.Issue) (*MoleculeProgressInfo, error) {
	progress := &MoleculeProgressInfo{
		RootID:    root.ID,
		RootTitle: root.Title,
	}

	// Try to find molecule ID from first child's description
	for _, child := range children {
		if molID := extractMoleculeID(child.Description); molID != "" {
			progress.MoleculeID = molID
			break
		}
	}

	// Collect open step IDs for dependency checking
	var openStepIDs []string
	for _, child := range children {
		if child.Status == "open" {
			openStepIDs = append(openStepIDs, child.ID)
		}
	}

	// Fetch full details for open steps to get dependency info.
	// bd list doesn't return dependencies, but bd show does.
	var openStepsMap map[string]*beads.Issue
	if len(openStepIDs) > 0 {
		var err error
		openStepsMap, err = b.ShowMultiple(openStepIDs)
		if err != nil {
			// Without the dependencies every open step would read as ready, and
			// a blocked step would be offered for claiming.
			return nil, fmt.Errorf("reading %d open step(s) of %s: %w", len(openStepIDs), root.ID, err)
		}
	}

	// Categorize steps
	for _, child := range children {
		progress.TotalSteps++

		switch child.Status {
		case "closed":
			progress.DoneSteps++
		case "in_progress":
			progress.InProgress++
		case "open":
			// Dependencies come from bd show (bd list leaves DependsOn empty).
			step := openStepsMap[child.ID]
			if step == nil || moleculeStepReady(step) {
				progress.ReadySteps = append(progress.ReadySteps, child.ID)
			} else {
				progress.BlockedSteps = append(progress.BlockedSteps, child.ID)
			}
		}
	}

	// Sort ready steps by sequence number so step 1 comes before step 2, etc.
	sortStepIDsBySequence(progress.ReadySteps)

	// Calculate completion percentage
	if progress.TotalSteps > 0 {
		progress.Percent = (progress.DoneSteps * 100) / progress.TotalSteps
	}
	progress.Complete = progress.DoneSteps == progress.TotalSteps

	return progress, nil
}

// determineNextAction suggests the next action based on status.
func determineNextAction(status MoleculeStatusInfo) string {
	if status.Progress == nil {
		return ""
	}

	if status.Progress.NoSteps {
		return noStepsPouredLine
	}

	if status.Progress.Complete {
		return "Molecule complete! Close the bead: gt bead close " + status.PinnedBead.ID
	}

	if status.Progress.InProgress > 0 {
		return "Continue working on in-progress steps"
	}

	if len(status.Progress.ReadySteps) > 0 {
		return fmt.Sprintf("Start next ready step: gt bead claim %s", status.Progress.ReadySteps[0])
	}

	if len(status.Progress.BlockedSteps) > 0 {
		return "All remaining steps are blocked - waiting on dependencies"
	}

	return ""
}

// outputMoleculeStatus writes human-readable status to w. workspaceHints
// prints the git divergence warning and recent trail for the current
// directory; tests pass a no-op so nothing touches the real checkout.
func outputMoleculeStatus(w io.Writer, status MoleculeStatusInfo, workspaceHints func()) {
	// Header with hook icon
	fmt.Fprintf(w, "\n%s Hook Status: %s\n", style.Bold.Render("🪝"), status.Target)
	if status.Role != "" && status.Role != "unknown" {
		fmt.Fprintf(w, "Role: %s\n", status.Role)
	}
	fmt.Fprintln(w)

	if !status.HasWork {
		fmt.Fprintf(w, "%s\n", style.Dim.Render("Nothing on hook - no work slung"))
		fmt.Fprintf(w, "\n%s %s\n", style.Bold.Render("Next:"), status.NextAction)
		return
	}

	// Show hooked bead info
	if status.PinnedBead == nil {
		fmt.Fprintf(w, "%s\n", style.Dim.Render("Work indicated but no bead found"))
		return
	}

	// AUTONOMOUS MODE banner - hooked work triggers autonomous execution
	fmt.Fprintln(w, style.Bold.Render("🚀 AUTONOMOUS MODE - Work on hook triggers immediate execution"))
	fmt.Fprintln(w)

	// Check if the hooked bead is already closed (someone closed it externally)
	if status.PinnedBead.Status == "closed" {
		fmt.Fprintf(w, "%s Hooked bead %s is already closed!\n", style.Bold.Render("⚠"), status.PinnedBead.ID)
		fmt.Fprintf(w, "   Title: %s\n", status.PinnedBead.Title)
		fmt.Fprintf(w, "   This work was completed elsewhere. Clear your hook with: gt unsling\n")
		return
	}

	// Check if this is a mail bead - display mail-specific format
	if status.PinnedBead.Type == "message" {
		sender := extractMailSender(status.PinnedBead.Labels)
		fmt.Fprintf(w, "%s %s (mail)\n", style.Bold.Render("🪝 Hook:"), status.PinnedBead.ID)
		if sender != "" {
			fmt.Fprintf(w, "   From: %s\n", sender)
		}
		fmt.Fprintf(w, "   Subject: %s\n", status.PinnedBead.Title)
		fmt.Fprintf(w, "   Run: gt mail read %s\n", status.PinnedBead.ID)
		return
	}

	fmt.Fprintf(w, "%s %s: %s\n", style.Bold.Render("🪝 Hooked:"), status.PinnedBead.ID, status.PinnedBead.Title)
	if status.AttachedFormula != "" {
		fmt.Fprintf(w, "%s %s\n", style.Bold.Render("📐 Formula:"), status.AttachedFormula)
	}
	if len(status.AttachedVars) > 0 {
		fmt.Fprintf(w, "%s\n", style.Bold.Render("🧩 Vars:"))
		for _, variable := range status.AttachedVars {
			fmt.Fprintf(w, "   --var %s\n", variable)
		}
	}
	if status.AttachedArgs != "" {
		fmt.Fprintf(w, "%s %s\n", style.Bold.Render("📋 Args:"), status.AttachedArgs)
	}
	// Show attached molecule
	if status.AttachedMolecule != "" {
		molType := "Molecule"
		if status.IsWisp {
			molType = "Wisp"
		}
		fmt.Fprintf(w, "%s %s: %s\n", style.Bold.Render("🧬 "+molType+":"), status.AttachedMolecule, "")
		if status.AttachedAt != "" {
			fmt.Fprintf(w, "   Attached: %s\n", status.AttachedAt)
		}
	} else if status.AttachedFormula == "" {
		fmt.Fprintf(w, "%s\n", style.Dim.Render("No molecule attached (hooked bead still triggers autonomous work)"))
	}

	// Show progress if available. A root-only molecule has no steps to plot:
	// the next action names where its checklist is instead.
	if status.Progress != nil && !status.Progress.NoSteps {
		fmt.Fprintln(w)

		// Progress bar
		barWidth := 20
		filled := (status.Progress.Percent * barWidth) / 100
		bar := strings.Repeat("█", filled) + strings.Repeat("░", barWidth-filled)
		fmt.Fprintf(w, "Progress: [%s] %d%% (%d/%d steps)\n",
			bar, status.Progress.Percent, status.Progress.DoneSteps, status.Progress.TotalSteps)

		// Step breakdown
		fmt.Fprintf(w, "  Done:        %d\n", status.Progress.DoneSteps)
		fmt.Fprintf(w, "  In Progress: %d\n", status.Progress.InProgress)
		fmt.Fprintf(w, "  Ready:       %d", len(status.Progress.ReadySteps))
		if len(status.Progress.ReadySteps) > 0 && len(status.Progress.ReadySteps) <= 3 {
			fmt.Fprintf(w, " (%s)", strings.Join(status.Progress.ReadySteps, ", "))
		}
		fmt.Fprintln(w)
		fmt.Fprintf(w, "  Blocked:     %d\n", len(status.Progress.BlockedSteps))

		if status.Progress.Complete {
			fmt.Fprintf(w, "\n%s\n", style.Bold.Render("✓ Molecule complete!"))
		}
	}

	// Git divergence warning and recent trail (gt-7w6cq)
	workspaceHints()

	// Next action hint
	if status.NextAction != "" {
		fmt.Fprintf(w, "\n%s %s\n", style.Bold.Render("Next:"), status.NextAction)
	}
}

// molStatusGit is git's surface for gt mol status's divergence check: the
// reads it makes and the bounded fetch it uses to refresh them. *git.Git in
// production, a recorder in a test.
type molStatusGit interface {
	IsRepo() bool
	CurrentBranch() (string, error)
	FetchRefspecWithTimeout(remote, refspec string, timeout time.Duration) error
	CommitsAhead(base, branch string) (int, error)
	CountCommitsBehind(ref string) (int, error)
}

// showGitDivergenceWarning fetches from origin and checks if the current branch
// has diverged from its remote tracking branch, showing a warning if so.
func showGitDivergenceWarning() {
	showGitDivergenceWarningFor(git.NewGit("."))
}

// showGitDivergenceWarningFor is the check for one repository handle, so a
// test can drive it without a network.
func showGitDivergenceWarningFor(g molStatusGit) {
	if !g.IsRepo() {
		return
	}

	branch, err := g.CurrentBranch()
	if err != nil || branch == "" {
		return
	}

	// Fetch quietly to get fresh remote refs. Non-fatal if it fails (e.g.,
	// offline, no remote), but bounded: an unreachable remote must not hang
	// gt mol status (gt-2czgm). Every branch is refreshed, as a bare
	// `git fetch origin` would, so both origin/<branch> and origin/main are
	// current for the checks below.
	_ = g.FetchRefspecWithTimeout("origin", "+refs/heads/*:refs/remotes/origin/*", git.RemoteQueryTimeout)

	remote := "origin/" + branch
	ahead, aErr := g.CommitsAhead(remote, "HEAD")
	behind, bErr := g.CountCommitsBehind(remote)

	// Also check divergence from origin/main as a fallback — polecats
	// work on feature branches that may not have a remote tracking branch,
	// but we still want to warn if they're behind main.
	if aErr != nil || bErr != nil {
		// No tracking branch for current branch; check against origin/main
		ahead, aErr = g.CommitsAhead("origin/main", "HEAD")
		behind, bErr = g.CountCommitsBehind("origin/main")
		if aErr != nil || bErr != nil {
			return // Can't determine divergence at all — skip silently
		}
		remote = "origin/main"
	}

	if ahead == 0 && behind == 0 {
		return // In sync
	}

	fmt.Println()
	if ahead > 0 && behind > 0 {
		fmt.Printf("%s Branch diverged: %d ahead, %d behind %s\n",
			style.Warning.Render("⚠"), ahead, behind, remote)
		fmt.Printf("  Run 'git pull --rebase' before starting work\n")
	} else if behind > 0 {
		fmt.Printf("%s Branch is %d commits behind %s\n",
			style.Warning.Render("⚠"), behind, remote)
		fmt.Printf("  Run 'git pull' to update\n")
	} else {
		fmt.Printf("%s Branch is %d commits ahead of %s (unpushed work)\n",
			style.Dim.Render("ℹ"), ahead, remote)
	}
}

// showRecentTrailSummary shows a compact summary of recent agent activity.
// Leverages git log and beads to show what happened since last activity.
func showRecentTrailSummary() {
	g := git.NewGit(".")
	if !g.IsRepo() {
		return
	}

	// Get recent commits (last 24h) — summarize by author
	since := time.Now().Add(-24 * time.Hour).Format(time.RFC3339)
	gitArgs := []string{
		"log",
		"--format=%an",
		"--since=" + since,
		"-n50",
		"--all",
	}
	gitCmd := exec.Command("git", gitArgs...)
	output, err := gitCmd.Output()
	if err != nil {
		return
	}

	// Count commits per author
	authorCounts := make(map[string]int)
	totalCommits := 0
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		authorCounts[line]++
		totalCommits++
	}

	if totalCommits == 0 {
		return
	}

	// Build compact author summary (e.g., "3 commits by darcy, 2 by nux")
	type authorCount struct {
		name  string
		count int
	}
	var authors []authorCount
	for name, count := range authorCounts {
		authors = append(authors, authorCount{name, count})
	}
	// Sort by count descending
	for i := 0; i < len(authors); i++ {
		for j := i + 1; j < len(authors); j++ {
			if authors[j].count > authors[i].count {
				authors[i], authors[j] = authors[j], authors[i]
			}
		}
	}

	var parts []string
	for i, a := range authors {
		if i >= 3 {
			remaining := len(authors) - 3
			parts = append(parts, fmt.Sprintf("+%d others", remaining))
			break
		}
		parts = append(parts, fmt.Sprintf("%d by %s", a.count, a.name))
	}

	fmt.Printf("\n%s Recent (24h): %d commits (%s)\n",
		style.Dim.Render("📍"), totalCommits, strings.Join(parts, ", "))
}

func runMoleculeCurrent(cmd *cobra.Command, args []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("getting current directory: %w", err)
	}

	// Find town root
	townRoot, err := workspace.FindFromCwd()
	if err != nil {
		return fmt.Errorf("finding workspace: %w", err)
	}
	if townRoot == "" {
		return fmt.Errorf("not in a Gas Town workspace")
	}

	// Determine target agent identity
	var target string
	var roleCtx RoleContext

	if len(args) > 0 {
		// Explicit target provided
		target = args[0]
	} else {
		// Use cwd-based detection for status display
		// This ensures we show the hook for the agent whose directory we're in,
		// not the agent from the GT_ROLE env var (which might be different if
		// we cd'd into another rig's crew/polecat directory)
		roleCtx = detectRole(cwd, townRoot)
		if roleCtx.Role == RoleUnknown {
			// Fall back to GT_ROLE when cwd doesn't identify an agent
			// (e.g., at rig root like ~/gt/beads instead of ~/gt/beads/witness)
			roleCtx, _ = GetRoleWithContext(cwd, townRoot)
		}
		target = buildAgentIdentity(roleCtx)
		if target == "" {
			return fmt.Errorf("cannot determine agent identity (role: %s)", roleCtx.Role)
		}
	}

	// Find beads directory
	workDir, err := findLocalBeadsDir()
	if err != nil {
		return fmt.Errorf("not in a beads workspace: %w", err)
	}

	b := beads.New(workDir)

	// Extract role from target for handoff bead lookup
	role := extractRoleFromIdentity(target)

	// Find handoff bead for this identity
	handoff, err := beads.FindHandoffBead(b, role)
	if err != nil {
		return fmt.Errorf("finding handoff bead: %w", err)
	}

	return outputMoleculeCurrent(moleculeCurrentFrom(b, handoff, target))
}

// moleculeCurrentFrom builds the current-molecule info for target's handoff
// bead, reading the molecule and its steps through b. A read that fails reports
// status unknown with the error: naming the molecule working or blocked would
// report a state no read established, and blocked is how a molecule with steps
// nobody can see gets described as waiting on dependencies that may be closed
// (gt-abr6v).
func moleculeCurrentFrom(b beads.Client, handoff *beads.Issue, target string) MoleculeCurrentInfo {
	info := MoleculeCurrentInfo{
		Identity: target,
	}

	if handoff == nil {
		info.Status = "naked"
		return info
	}

	info.HandoffID = handoff.ID
	info.HandoffTitle = handoff.Title

	// Check for attached molecule
	attachment := beads.ParseAttachmentFields(handoff)
	if attachment == nil || attachment.AttachedMolecule == "" {
		info.Status = "naked"
		return info
	}

	info.MoleculeID = attachment.AttachedMolecule

	// Get the molecule root to find its title and children
	molRoot, err := b.Show(attachment.AttachedMolecule)
	if err != nil {
		if errors.Is(err, beads.ErrNotFound) {
			// Not a bead: the attachment names a template, and there is
			// nothing more to say about it.
			info.Status = "working"
			return info
		}
		return moleculeCurrentUnknown(info, fmt.Errorf("reading molecule %s: %w", attachment.AttachedMolecule, err))
	}

	info.MoleculeTitle = molRoot.Title

	// Find all children (steps) of the molecule root
	children, err := b.List(beads.ListOptions{
		Parent:   attachment.AttachedMolecule,
		Status:   "all",
		Priority: -1,
	})
	if err != nil {
		return moleculeCurrentUnknown(info, fmt.Errorf("listing steps of molecule %s: %w", attachment.AttachedMolecule, err))
	}

	info.StepsTotal = len(children)

	// Collect open step IDs for dependency checking
	var inProgressSteps []*beads.Issue
	var openStepIDs []string

	for _, child := range children {
		switch child.Status {
		case "closed":
			info.StepsComplete++
		case "in_progress", "pinned", "hooked":
			// A pinned or hooked step is held by an agent, as in_progress says.
			inProgressSteps = append(inProgressSteps, child)
		case "open":
			openStepIDs = append(openStepIDs, child.ID)
		}
		// blocked and deferred steps stay in no bucket: with nothing else
		// active or ready the molecule is blocked, which is what they mean.
	}

	// Fetch full details for open steps to get dependency info.
	// bd list doesn't return dependencies, but bd show does.
	var openStepsMap map[string]*beads.Issue
	if len(openStepIDs) > 0 {
		openStepsMap, err = b.ShowMultiple(openStepIDs)
		if err != nil {
			// Every open step is missing from the map, so the ready scan
			// below would find none and report the molecule blocked — a
			// status this read did not earn.
			return moleculeCurrentUnknown(info, fmt.Errorf("reading %d open step(s) of molecule %s: %w",
				len(openStepIDs), attachment.AttachedMolecule, err))
		}
		if openStepsMap == nil {
			openStepsMap = make(map[string]*beads.Issue)
		}
	}

	// Find ready steps (open with all deps closed)
	var readySteps []*beads.Issue
	for _, stepID := range openStepIDs {
		step := openStepsMap[stepID]
		if step == nil {
			continue
		}

		if moleculeStepReady(step) {
			readySteps = append(readySteps, step)
		}
	}

	// Sort ready steps by sequence number so step 1 comes before step 2, etc.
	sortStepsBySequence(readySteps)

	// Determine current step and status
	if info.StepsComplete == info.StepsTotal && info.StepsTotal > 0 {
		info.Status = "complete"
	} else if len(inProgressSteps) > 0 {
		// First in-progress step is the current one
		info.Status = "working"
		info.CurrentStepID = inProgressSteps[0].ID
		info.CurrentStep = inProgressSteps[0].Title
	} else if len(readySteps) > 0 {
		// First ready step is the next to work on
		info.Status = "working"
		info.CurrentStepID = readySteps[0].ID
		info.CurrentStep = readySteps[0].Title
	} else if info.StepsTotal > 0 {
		// Has steps but none ready or in-progress -> blocked
		info.Status = "blocked"
	} else {
		info.Status = "working"
	}

	return info
}

// moleculeCurrentUnknown marks info unreadable and carries the read error that
// says so.
func moleculeCurrentUnknown(info MoleculeCurrentInfo, err error) MoleculeCurrentInfo {
	info.Status = "unknown"
	info.Error = err.Error()
	return info
}

// outputMoleculeCurrent outputs the current info in the appropriate format.
func outputMoleculeCurrent(info MoleculeCurrentInfo) error {
	if moleculeJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(info)
	}

	// Human-readable output matching spec format
	fmt.Printf("Identity: %s\n", info.Identity)

	if info.HandoffID != "" {
		fmt.Printf("Handoff:  %s (%s)\n", info.HandoffID, info.HandoffTitle)
	} else {
		fmt.Printf("Handoff:  %s\n", style.Dim.Render("(none)"))
	}

	if info.MoleculeID != "" {
		if info.MoleculeTitle != "" {
			fmt.Printf("Molecule: %s (%s)\n", info.MoleculeID, info.MoleculeTitle)
		} else {
			fmt.Printf("Molecule: %s\n", info.MoleculeID)
		}
	} else {
		fmt.Printf("Molecule: %s\n", style.Dim.Render("(none attached)"))
	}

	if info.StepsTotal > 0 {
		fmt.Printf("Progress: %d/%d steps complete\n", info.StepsComplete, info.StepsTotal)
	}

	if info.CurrentStepID != "" {
		fmt.Printf("Current:  %s - %s\n", info.CurrentStepID, info.CurrentStep)
	} else if info.Status == "naked" {
		fmt.Printf("Status:   %s\n", style.Dim.Render("naked - awaiting work assignment"))
	} else if info.Status == "complete" {
		fmt.Printf("Status:   %s\n", style.Bold.Render("complete - molecule finished"))
	} else if info.Status == "blocked" {
		fmt.Printf("Status:   %s\n", style.Dim.Render("blocked - waiting on dependencies"))
	} else if info.Status == "unknown" {
		fmt.Printf("Status:   %s\n", style.Error.Render("unknown - the molecule could not be read: "+info.Error))
	}

	return nil
}

// extractMailSender extracts the sender from mail bead labels.
// Mail beads have a "from:X" label containing the sender address.
func extractMailSender(labels []string) string {
	for _, label := range labels {
		if strings.HasPrefix(label, "from:") {
			return strings.TrimPrefix(label, "from:")
		}
	}
	return ""
}
