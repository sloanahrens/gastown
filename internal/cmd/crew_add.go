package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/callercwd"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/crew"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/workspace"
)

// crewAddRun is one `gt crew add` pass over its names: the crew manager's Add
// and the agent-bead store. The crew agent bead is retired (gt-tzyzb1), so
// addAll never calls bd; the store is the seam
// TestAgentBeadRetireCrewAddNoBead puts a recording fake on.
type crewAddRun struct {
	add func(name string, createBranch bool) (*crew.CrewWorker, error)
	bd  beads.Client
}

// addAll creates each named crew workspace through add, returning the names it
// created, the names it skipped or failed, and the last worker created.
func (r crewAddRun) addAll(baseRig string, createBranch bool, args []string) (created, failed []string, lastWorker *crew.CrewWorker) {
	for _, arg := range args {
		name := arg
		rigName := baseRig

		// Parse rig/name format (e.g., "beads/emma" -> rig=beads, name=emma)
		if parsedRig, crewName, ok := parseRigSlashName(arg); ok {
			// For rig/name format, use that rig (but warn if different from base)
			if parsedRig != baseRig {
				style.PrintWarning("%s: different rig '%s' ignored (use --rig to change)", arg, parsedRig)
			}
			name = crewName
		}

		// Create crew workspace
		fmt.Printf("Creating crew workspace %s in %s...\n", name, rigName)

		worker, err := r.add(name, createBranch)
		if err != nil {
			if err == crew.ErrCrewExists {
				style.PrintWarning("crew workspace '%s' already exists, skipping", name)
				failed = append(failed, name+" (exists)")
				continue
			}
			style.PrintWarning("creating crew workspace '%s': %v", name, err)
			failed = append(failed, name)
			continue
		}

		fmt.Printf("%s Created crew workspace: %s/%s\n",
			style.Bold.Render("✓"), rigName, name)
		fmt.Printf("  Path: %s\n", worker.ClonePath)
		fmt.Printf("  Branch: %s\n", worker.Branch)

		created = append(created, name)
		lastWorker = worker
		fmt.Println()
	}
	return created, failed, lastWorker
}

func runCrewAdd(cmd *cobra.Command, args []string) error {
	// Deduplicate args to handle cases like "gt crew add foo --branch foo"
	// where "foo" appears twice because --branch is a boolean flag.
	// This prevents confusing "already exists" errors after a successful create.
	seen := make(map[string]bool)
	var dedupedArgs []string
	for _, arg := range args {
		if !seen[arg] {
			seen[arg] = true
			dedupedArgs = append(dedupedArgs, arg)
		}
	}
	args = dedupedArgs

	// Find workspace first (needed for all names)
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	// Load rigs config
	rigsConfigPath := filepath.Join(townRoot, "mayor", "rigs.json")
	rigsConfig, err := config.LoadRigsConfigOrEmpty(rigsConfigPath)
	if err != nil {
		return fmt.Errorf("loading rigs config: %w", err)
	}

	// Determine base rig from --rig flag or first name's rig/name format
	baseRig := crewRig
	if baseRig == "" {
		// Check if first arg has rig/name format
		if parsedRig, _, ok := parseRigSlashName(args[0]); ok {
			baseRig = parsedRig
		}
	}
	if baseRig == "" {
		// Try to infer from cwd
		baseRig, err = inferRigFromCwd(townRoot)
		if err != nil {
			return fmt.Errorf("could not determine rig (use --rig flag): %w", err)
		}
	}

	// Get rig
	g := git.NewGit(townRoot)
	rigMgr := rig.NewManager(townRoot, rigsConfig, g)
	r, err := rigMgr.GetRig(baseRig)
	if err != nil {
		return fmt.Errorf("rig '%s' not found", baseRig)
	}

	// Create crew manager
	crewGit := git.NewGit(r.Path)
	crewMgr := crew.NewManager(r, crewGit, townRegistry())

	// The crew agent bead is retired (gt-tzyzb1): the client stays on the run as
	// the seam the retire test drives, and addAll never calls it.
	run := crewAddRun{
		add: crewMgr.Add,
		bd:  beads.New(beads.ResolveBeadsDir(r.Path)),
	}

	created, failed, lastWorker := run.addAll(baseRig, crewBranch, args)

	// GT_CALLER_CWD is set when the Mac wrapper runs gt in the daemon pod
	// (gt-52yuml); the workspace is then only in the pod.
	_, wrapped := os.LookupEnv(callercwd.EnvCallerCwd)
	printCrewAddSummary(os.Stdout, created, failed, lastWorker, wrapped)

	// Return error if all failed
	if len(created) == 0 && len(failed) > 0 {
		return fmt.Errorf("failed to create any crew workspaces")
	}

	return nil
}

// printCrewAddSummary writes the result of a crew add pass. wrapped reports a
// call through the Mac wrapper, whose workspace lives in the daemon pod: the
// cd hint would name a path absent on the caller's machine, so the pod notice
// replaces it (gt-52yuml).
func printCrewAddSummary(out io.Writer, created, failed []string, lastWorker *crew.CrewWorker, wrapped bool) {
	if len(created) > 0 {
		fmt.Fprintf(out, "%s Created %d crew workspace(s): %v\n",
			style.Bold.Render("✓"), len(created), created)
		if wrapped {
			fmt.Fprintf(out, "\n%s\n", style.Dim.Render(
				"The workspace is in the daemon pod. A Mac clone is a plain git clone; see docs/daemon-container.md."))
		} else if lastWorker != nil && len(created) == 1 {
			fmt.Fprintf(out, "\n%s\n", style.Dim.Render("Start working with: cd "+lastWorker.ClonePath))
		}
	}
	if len(failed) > 0 {
		fmt.Fprintf(out, "%s Failed to create %d workspace(s): %v\n",
			style.Warning.Render("!"), len(failed), failed)
	}
}
