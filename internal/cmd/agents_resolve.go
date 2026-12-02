package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
)

var (
	agentsResolveRole  string
	agentsResolveRig   string
	agentsResolveJSON  bool
	agentsResolveQuiet bool
)

var agentsResolveCmd = &cobra.Command{
	Use:   "resolve",
	Short: "Resolve the active agent bead for a role",
	Long: `Resolve the active agent bead for a role.

The resolver searches the current rig database and the town database across
both durable issues and ephemeral wisps. It prefers the current rig's wisp
record, then rig issue, town wisp, and town issue. Closed beads are ignored.`,
	RunE: runAgentsResolve,
}

func init() {
	agentsResolveCmd.Flags().StringVar(&agentsResolveRole, "role", "", "Agent role to resolve (crew, polecat)")
	agentsResolveCmd.Flags().StringVar(&agentsResolveRig, "rig", "", "Rig name for rig-scoped roles")
	agentsResolveCmd.Flags().BoolVar(&agentsResolveJSON, "json", false, "Output match provenance as JSON")
	agentsResolveCmd.Flags().BoolVar(&agentsResolveQuiet, "quiet", false, "Suppress no-match diagnostics")
	agentsCmd.AddCommand(agentsResolveCmd)
}

type agentBeadSource string

const agentSourceIntentRecord agentBeadSource = "intent-record"

const (
	agentSourceRigWisps   agentBeadSource = "rig-wisps"
	agentSourceRigIssues  agentBeadSource = "rig-issues"
	agentSourceTownWisps  agentBeadSource = "town-wisps"
	agentSourceTownIssues agentBeadSource = "town-issues"
)

type agentBeadCandidate struct {
	ID       string
	Source   agentBeadSource
	BeadsDir string
	Status   string
	Issue    *beads.Issue
}

type agentsResolveResult struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	BeadsDir string `json:"beads_dir"`
	Status   string `json:"status"`
}

func runAgentsResolve(cmd *cobra.Command, _ []string) error {
	return agentsResolve(cmd, agentsResolveRole, agentsResolveRig, agentsResolveJSON, agentsResolveQuiet)
}

// agentsResolve takes the flag values as arguments, so a test drives it with no
// package state.
func agentsResolve(cmd *cobra.Command, role, rig string, asJSON, quiet bool) error {
	role = strings.TrimSpace(role)
	rig = strings.TrimSpace(rig)
	if role == "" {
		return fmt.Errorf("--role is required")
	}

	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("getting the caller's directory: %w", err)
	}
	if handled, err := resolvePolecatRecord(cmd, cwd, role, rig, asJSON, quiet); err != nil || handled {
		return err
	}
	currentBeadsDir, err := resolveAgentTrackingBeadsDir()
	if err != nil {
		return err
	}

	candidates, err := findAgentBeadCandidates(cwd, currentBeadsDir)
	if err != nil {
		return err
	}

	var matches []agentBeadCandidate
	for _, candidate := range candidates {
		if agentBeadMatches(candidate.Issue, role, rig) {
			matches = append(matches, candidate)
		}
	}

	match, err := pickBestAgentBead(matches)
	if err != nil {
		return err
	}
	if match == nil {
		message := agentBeadNotFoundMessage(role, rig, closedAgentBeads(matches))
		return noAgentMatch(cmd, message, asJSON, quiet)
	}
	if rig != "" && agentBeadSourceIsTown(match.Source) && !asJSON {
		return fmt.Errorf("agent bead %s was found only in %s; patrol await/state commands require a rig-local agent bead", match.ID, match.Source)
	}

	if asJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(agentsResolveResult{
			ID:       match.ID,
			Source:   string(match.Source),
			BeadsDir: match.BeadsDir,
			Status:   match.Status,
		})
	}

	fmt.Fprintln(cmd.OutOrStdout(), match.ID)
	return nil
}

// invalidPolecatRigArg refuses a rig value that is not one path element: a
// path separator (including an empty element), "." or ".." would leave the
// records directory, so it is an error rather than a name.
func invalidPolecatRigArg(rig string) error {
	if rig == "" {
		return nil
	}
	if rig == "." || rig == ".." || strings.ContainsAny(rig, `/\`) {
		return fmt.Errorf("invalid --rig %q: a rig name is a single name, not a path", rig)
	}
	return nil
}

// resolvePolecatRecord answers a polecat resolve from the town's newest intent
// record, before any agent bead is read. handled is true only when it answered
// (the id or the not-found diagnostic), false for other roles and failures. No
// town root above cwd, or a record that cannot be read, is an error: neither is
// read as "no recorded seat". A rig value that is not a single name is refused
// before any record path is built.
func resolvePolecatRecord(cmd *cobra.Command, cwd, role, rig string, asJSON, quiet bool) (bool, error) {
	if role != constants.RolePolecat {
		return false, nil
	}
	if err := invalidPolecatRigArg(rig); err != nil {
		return false, err
	}
	townRoot := beads.FindTownRoot(cwd)
	if townRoot == "" {
		return false, fmt.Errorf("resolving a polecat: no town root above %s", cwd)
	}
	seat, found, err := newestPolecatRecord(townRoot, rig)
	if err != nil {
		return false, err
	}
	if !found {
		// A polecat with no intent record is not found; it no longer resolves
		// through its agent bead, because every live polecat has a record (gt-lanw84).
		message := fmt.Sprintf("no recorded seat found for role %q", role)
		if rig != "" {
			message += fmt.Sprintf(" in rig %q", rig)
		}
		return true, noAgentMatch(cmd, message, asJSON, quiet)
	}
	id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(townRoot, seat.Rig), seat.Rig, seat.Name)
	if !asJSON {
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), id); err != nil {
			return false, err
		}
		return true, nil
	}
	result := agentsResolveResult{ID: id, Source: string(agentSourceIntentRecord), Status: "open"}
	if err := json.NewEncoder(cmd.OutOrStdout()).Encode(result); err != nil {
		return false, err
	}
	return true, nil
}

// newestPolecatRecord answers the most recently updated polecat intent record,
// under rig when one is named and under every rig otherwise. A record
// directory that cannot be listed, or a record that cannot be read, is an
// error: a broken town is never read as "no seats".
func newestPolecatRecord(townRoot, rig string) (intent.Seat, bool, error) {
	agentsDir := filepath.Join(townRoot, ".runtime", "agents")
	var rigs []string
	if rig != "" {
		rigs = []string{rig}
	} else {
		entries, err := os.ReadDir(agentsDir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return intent.Seat{}, false, fmt.Errorf("listing intent records in %s: %w", agentsDir, err)
		}
		for _, entry := range entries {
			// A regular .json file directly under agents/ is a town-level
			// seat's record, not a rig. Any other entry is a rig name; a file
			// there fails the listing below instead of reading as no seats.
			if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			rigs = append(rigs, entry.Name())
		}
	}
	var newest intent.Seat
	var newestAt time.Time
	found := false
	for _, rigName := range rigs {
		entries, err := os.ReadDir(filepath.Join(agentsDir, rigName))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // a rig with no records has no recorded seats
			}
			return intent.Seat{}, false, fmt.Errorf("listing intent records of rig %q: %w", rigName, err)
		}
		for _, entry := range entries {
			stem, ok := strings.CutSuffix(entry.Name(), ".json")
			name, isPolecat := strings.CutPrefix(stem, constants.RolePolecat+".")
			if !ok || !isPolecat || name == "" {
				continue
			}
			seat := intent.Seat{Rig: rigName, Role: constants.RolePolecat, Name: name}
			updated, present, err := polecatRecordUpdated(townRoot, seat)
			if err != nil {
				return intent.Seat{}, false, err
			}
			if present && (!found || updated.After(newestAt) ||
				(updated.Equal(newestAt) && seat.String() < newest.String())) {
				newest, newestAt, found = seat, updated, true
			}
		}
	}
	return newest, found, nil
}

// polecatRecordUpdated reports whether the seat is a candidate for the newest
// record and when that record was last updated. An unreadable or malformed
// record is an error, never an absent seat. A zero UpdatedAt after a successful
// Read is re-checked with intent.Exists: absent now means the seat was removed
// mid-scan (not a candidate, no error); present means a record with no
// updated_at, an error naming the seat, never silently dropped and never the
// newest.
func polecatRecordUpdated(townRoot string, seat intent.Seat) (time.Time, bool, error) {
	present, err := intent.Exists(townRoot, seat)
	if err == nil && present {
		var rec intent.Record
		if rec, err = intent.Read(townRoot, seat); err == nil {
			if !rec.UpdatedAt.IsZero() {
				return rec.UpdatedAt, true, nil
			}
			if present, err = intent.Exists(townRoot, seat); err == nil && present {
				err = fmt.Errorf("intent record for %s has no updated_at", seat)
			}
		}
	}
	return time.Time{}, false, err
}

// noAgentMatch answers a resolve miss: JSON writes the error object and exits
// 1, quiet exits 1 without writing, and plain returns the message as an error.
// A failed JSON encode is returned, never dropped.
func noAgentMatch(cmd *cobra.Command, message string, asJSON, quiet bool) error {
	if asJSON {
		if err := json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"error": message}); err != nil {
			return err
		}
		return NewSilentExit(1)
	}
	if quiet {
		return NewSilentExit(1)
	}
	return fmt.Errorf("%s", message)
}

// agentBeadNotFoundMessage explains a no-open-match failure. Naming the closed
// candidates matters because a closed agent bead is one reopen away from
// working, while the bare "no agent bead found" sends the caller hunting for a
// bead that exists (gt-2gj6).
func agentBeadNotFoundMessage(role, rig string, closed []agentBeadCandidate) string {
	message := fmt.Sprintf("no agent bead found for role %q", role)
	if rig != "" {
		message += fmt.Sprintf(" in rig %q", rig)
	}
	if len(closed) == 0 {
		return message
	}
	described := make([]string, 0, len(closed))
	for _, candidate := range closed {
		described = append(described, fmt.Sprintf("%s (%s)", candidate.ID, candidate.Source))
	}
	if len(closed) == 1 {
		return fmt.Sprintf("%s; closed bead %s also matches — reopen it to reuse", message, described[0])
	}
	return fmt.Sprintf("%s; %d closed beads also match: %s — reopen the intended one to reuse",
		message, len(closed), strings.Join(described, ", "))
}

// closedAgentBeads returns the closed candidates ordered by id, so the
// diagnostic does not depend on listing order.
func closedAgentBeads(candidates []agentBeadCandidate) []agentBeadCandidate {
	var closed []agentBeadCandidate
	for _, candidate := range candidates {
		if strings.EqualFold(candidate.Status, "closed") {
			closed = append(closed, candidate)
		}
	}
	sort.Slice(closed, func(i, j int) bool { return closed[i].ID < closed[j].ID })
	return closed
}

func findAgentBeadCandidates(cwd, currentBeadsDir string) ([]agentBeadCandidate, error) {
	return findAgentBeadCandidatesWith(cwd, currentBeadsDir, loadAgentBeadsFromDir)
}

// agentBeadsLoader reads the agent beads of one beads database.
type agentBeadsLoader func(beadsDir string, issueSource, wispSource agentBeadSource) ([]agentBeadCandidate, error)

func findAgentBeadCandidatesWith(cwd, currentBeadsDir string, load agentBeadsLoader) ([]agentBeadCandidate, error) {
	var candidates []agentBeadCandidate

	rigCandidates, err := load(currentBeadsDir, agentSourceRigIssues, agentSourceRigWisps)
	if err != nil {
		return nil, err
	}
	candidates = append(candidates, rigCandidates...)

	townRoot := beads.FindTownRoot(cwd)
	if townRoot == "" {
		return candidates, nil
	}
	townBeadsDir := beads.ResolveBeadsDir(beads.GetTownBeadsPath(townRoot))
	if townBeadsDir == "" || filepath.Clean(townBeadsDir) == filepath.Clean(currentBeadsDir) {
		return candidates, nil
	}

	townCandidates, err := load(townBeadsDir, agentSourceTownIssues, agentSourceTownWisps)
	if err != nil {
		return nil, err
	}
	candidates = append(candidates, townCandidates...)
	return candidates, nil
}

func loadAgentBeadsFromDir(beadsDir string, issueSource, wispSource agentBeadSource) ([]agentBeadCandidate, error) {
	return loadAgentBeadsFrom(beads.NewWithBeadsDir(filepath.Dir(beadsDir), beadsDir), beadsDir, issueSource, wispSource)
}

func loadAgentBeadsFrom(db beads.Client, beadsDir string, issueSource, wispSource agentBeadSource) ([]agentBeadCandidate, error) {
	var candidates []agentBeadCandidate

	issues, err := listAgentIssues(db)
	if err != nil {
		return nil, fmt.Errorf("listing agent issues in %s: %w", beadsDir, err)
	}
	for _, issue := range issues {
		candidates = append(candidates, agentBeadCandidate{
			ID:       issue.ID,
			Source:   issueSource,
			BeadsDir: beadsDir,
			Status:   issue.Status,
			Issue:    issue,
		})
	}

	wisps, err := listAgentWisps(db)
	if err != nil {
		return nil, fmt.Errorf("listing agent wisps in %s: %w", beadsDir, err)
	}
	for _, wisp := range wisps {
		candidates = append(candidates, agentBeadCandidate{
			ID:       wisp.ID,
			Source:   wispSource,
			BeadsDir: beadsDir,
			Status:   wisp.Status,
			Issue:    wisp,
		})
	}

	return candidates, nil
}

func listAgentIssues(db beads.Client) ([]*beads.Issue, error) {
	// Limit 0 is unlimited (bd's default page is 50); Priority -1 leaves the
	// priority unfiltered, where 0 would mean P0 only.
	return db.List(beads.ListOptions{
		Label:        "gt:agent",
		IncludeInfra: true,
		Status:       "all",
		Limit:        0,
		Priority:     -1,
	})
}

func listAgentWisps(db beads.Client) ([]*beads.Issue, error) {
	// Same trap as listAgentIssues: CreateAgentBead passes no --priority, so bd
	// files agent wisps at its default P2 and the zero value here would read
	// P0 only (gt-vqkah).
	return db.List(beads.ListOptions{
		Ephemeral: true,
		Label:     "gt:agent",
		Status:    "all",
		Limit:     0,
		Priority:  -1,
	})
}

func agentBeadMatches(issue *beads.Issue, role, rig string) bool {
	if issue == nil {
		return false
	}

	fields := beads.ParseAgentFields(issue.Description)
	if fields.RoleType == role {
		if rig == "" || fields.Rig == rig {
			return true
		}
	}

	idRig, idRole, _, ok := beads.ParseAgentBeadID(issue.ID)
	if !ok || idRole != role {
		return false
	}
	if rig == "" {
		return idRig == ""
	}
	return idRig == rig
}

func pickBestAgentBead(candidates []agentBeadCandidate) (*agentBeadCandidate, error) {
	// A fresh slice, not candidates[:0]: callers still read their own
	// candidates afterwards to report the closed ones (gt-2gj6).
	var open []agentBeadCandidate
	for _, candidate := range candidates {
		if strings.EqualFold(candidate.Status, "closed") {
			continue
		}
		open = append(open, candidate)
	}
	if len(open) == 0 {
		return nil, nil
	}

	sort.Slice(open, func(i, j int) bool {
		leftRank := agentBeadSourceRank(open[i].Source)
		rightRank := agentBeadSourceRank(open[j].Source)
		if leftRank != rightRank {
			return leftRank < rightRank
		}
		return open[i].ID < open[j].ID
	})

	bestRank := agentBeadSourceRank(open[0].Source)
	var sameRank []string
	for _, candidate := range open {
		if agentBeadSourceRank(candidate.Source) != bestRank {
			break
		}
		sameRank = append(sameRank, candidate.ID)
	}
	if len(sameRank) > 1 {
		return nil, fmt.Errorf("multiple matching agent beads in %s: %s", open[0].Source, strings.Join(sameRank, ", "))
	}

	return &open[0], nil
}

func agentBeadSourceRank(source agentBeadSource) int {
	switch source {
	case agentSourceRigWisps:
		return 0
	case agentSourceRigIssues:
		return 1
	case agentSourceTownWisps:
		return 2
	case agentSourceTownIssues:
		return 3
	default:
		return 99
	}
}

func agentBeadSourceIsTown(source agentBeadSource) bool {
	return source == agentSourceTownWisps || source == agentSourceTownIssues
}
