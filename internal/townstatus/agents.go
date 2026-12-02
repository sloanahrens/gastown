package townstatus

import (
	"path/filepath"
	"sync"

	"github.com/steveyegge/gastown/internal/agentpause"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/mail"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/session"
)

// discoverRigHooks finds all hook attachments for agents in a rig.
// It fetches all pinned handoff beads in a single bd call, then resolves
// each agent's hook in-memory. This replaces the previous N+1 pattern where
// each agent triggered a separate bd subprocess.
func discoverRigHooks(r *rig.Rig, crews []string) []AgentHookInfo {
	var hooks []AgentHookInfo

	// Create beads instance for the rig
	b := beads.New(r.Path)

	// Batch-fetch all handoff beads in one bd call
	allHandoffs, err := beads.FindAllHandoffBeads(b)
	if err != nil {
		// On error, return empty hooks for all agents rather than failing
		allHandoffs = make(map[string]*beads.Issue)
	}

	// Check polecats
	for _, name := range r.Polecats {
		hooks = append(hooks, resolveHookFromMap(allHandoffs, name, r.Name+"/"+name, constants.RolePolecat))
	}

	// Check crew workers
	for _, name := range crews {
		hooks = append(hooks, resolveHookFromMap(allHandoffs, name, r.Name+"/crew/"+name, constants.RoleCrew))
	}

	return hooks
}

// resolveHookFromMap builds an AgentHookInfo from a pre-fetched map of handoff
// beads: the in-memory equivalent of one handoff lookup per agent, so a rig's
// hooks cost one bd call rather than one per agent.
func resolveHookFromMap(allHandoffs map[string]*beads.Issue, role, agentAddress, roleType string) AgentHookInfo {
	hook := AgentHookInfo{
		Agent: agentAddress,
		Role:  roleType,
	}

	handoff, ok := allHandoffs[role]
	if !ok || handoff == nil {
		return hook
	}

	attachment := beads.ParseAttachmentFields(handoff)
	if attachment != nil && attachment.AttachedMolecule != "" {
		hook.HasWork = true
		hook.Molecule = attachment.AttachedMolecule
		hook.Title = handoff.Title
	} else if handoff.Description != "" {
		hook.HasWork = true
		hook.Title = handoff.Title
	}

	return hook
}

// applyPauseMarker checks the pause marker file layer for this agent
// (gt-ahik) and records the reason on the AgentRuntime so the status
// line can show [paused (reason)]. File layer only — cheap, no Dolt.
func applyPauseMarker(agent *AgentRuntime, townRoot string) {
	rigName, role, name, ok := MarkerTriple(agent.Address)
	if !ok {
		return
	}
	if st := agentpause.PausedByState(townRoot, rigName, role, name); st != nil {
		agent.Paused = true
		agent.PausedReason = st.Reason
	}
}

// MarkerTriple maps an agent status address to the (rig, role, name)
// used by the pause marker path, and reports whether the address names a
// marker-backed agent at all.
//
// It goes through session.ParseAddressWithRegistry rather than splitting the
// string (with no registry: the triple carries no prefix), so
// every address form the rest of the system uses resolves to the same marker
// the pauser wrote: "rig/name" and "rig/polecats/name" (polecat) and
// "rig/crew/name" (gt-wisp-6ajo).
func MarkerTriple(address string) (rig, role, name string, ok bool) {
	id, err := session.ParseAddressWithRegistry(address, nil)
	if err != nil {
		return "", "", "", false
	}
	return id.Rig, string(id.Role), id.Name, true
}

// applyMailSummary copies a pre-fetched batch mail summary onto an agent.
// Summaries come from Router.BatchMailSummaries, fetched once per set of
// agents rather than once per agent (gt-978i).
func applyMailSummary(agent *AgentRuntime, summary mail.MailSummary) {
	agent.UnreadMail = summary.UnreadCount
	agent.FirstSubject = summary.FirstSubject
}

// detectCurrentDNDStatus returns DND status for the currently resolved role context.

type agentDef struct {
	name    string
	address string
	session string
	role    string
	beadID  string
}

// discoverRigAgents checks runtime state for all agents in a rig.
// Uses parallel fetching for performance. If skipMail is true, mail lookups are skipped.
// allSessions is a preloaded map of tmux sessions for O(1) lookup.
// allAgentBeads is a preloaded map of agent beads for O(1) lookup.
// allHookBeads is a preloaded map of hook beads for O(1) lookup.
//
// A polecat's hook and state come from its seat's intent record, read through
// seatfacts.Read. discoverRigAgentsWith takes the read a test replaces.
func discoverRigAgents(reg *session.PrefixRegistry, allSessions map[string]bool, r *rig.Rig, crews []string, allAgentBeads map[string]*beads.Issue, allHookBeads map[string]*beads.Issue, mailRouter *mail.Router, skipMail bool) []AgentRuntime {
	return discoverRigAgentsWith(reg, allSessions, r, crews, allAgentBeads, allHookBeads, mailRouter, skipMail, seatfacts.Read)
}

// discoverRigAgentsWith is discoverRigAgents with the intent-record read the
// caller supplies. A polecat's hook and state come from the record when it
// answers with a work bead, and from the agent bead when the record is silent
// or names no work bead. A record that cannot be read shows the seat unknown
// with no work — never the agent bead's stand-in — so it never reads as a free
// or finished seat. The agent-bead collection reads the same record and names
// it in status.AgentBeadsUnread when it cannot be read.
func discoverRigAgentsWith(reg *session.PrefixRegistry, allSessions map[string]bool, r *rig.Rig, crews []string, allAgentBeads map[string]*beads.Issue, allHookBeads map[string]*beads.Issue, mailRouter *mail.Router, skipMail bool, read func(townRoot string, s intent.Seat) (seatfacts.Facts, error)) []AgentRuntime {
	// Build list of all agents to discover
	var defs []agentDef
	townRoot := filepath.Dir(r.Path)
	prefix := beads.GetPrefixForRig(townRoot, r.Name)

	// Polecats
	for _, name := range r.Polecats {
		defs = append(defs, agentDef{
			name:    name,
			address: r.Name + "/" + name,
			session: session.PolecatSessionName(reg.PrefixForRig(r.Name), name),
			role:    constants.RolePolecat,
			beadID:  beads.PolecatBeadIDWithPrefix(prefix, r.Name, name),
		})
	}

	// Crew
	for _, name := range crews {
		defs = append(defs, agentDef{
			name:    name,
			address: r.Name + "/crew/" + name,
			session: session.CrewSessionName(reg.PrefixForRig(r.Name), name),
			role:    constants.RoleCrew,
			beadID:  beads.CrewBeadIDWithPrefix(prefix, r.Name, name),
		})
	}

	if len(defs) == 0 {
		return nil
	}

	// Batch-fetch mail summaries for all agents in this rig in one pair of
	// bd calls instead of one bd subprocess fan-out per agent (gt-978i).
	var mailSummaries map[string]mail.MailSummary
	if !skipMail && mailRouter != nil {
		addresses := make([]string, len(defs))
		for i, d := range defs {
			addresses[i] = d.address
		}
		mailSummaries, _ = mailRouter.BatchMailSummaries(addresses)
	}

	// Fetch all agents in parallel
	agents := make([]AgentRuntime, len(defs))
	var wg sync.WaitGroup

	for i, def := range defs {
		wg.Add(1)
		go func(idx int, d agentDef) {
			defer wg.Done()

			agent := AgentRuntime{
				Name:    d.name,
				Address: d.address,
				Session: d.session,
				Role:    d.role,
			}

			// Check tmux session from preloaded map (O(1))
			agent.Running = allSessions[d.session]

			issue := allAgentBeads[d.beadID]
			// The notification level stays on the agent bead for every role but
			// a polecat: a polecat's mute is dropped (overseer ruling
			// 2026-12-01), so no level is read for it.
			if issue != nil && d.role != constants.RolePolecat {
				if fields := beads.ParseAgentFields(issue.Description); fields != nil {
					agent.NotificationLevel = fields.NotificationLevel
				}
			}

			// applyFields shows the hook and state one source answers with, and
			// the hook's title from the preloaded map.
			applyFields := func(hookBead, state string) {
				agent.HookBead = hookBead
				agent.State = state
				if hookBead != "" {
					agent.HasWork = true
					if pinnedIssue, ok := allHookBeads[hookBead]; ok {
						agent.WorkTitle = pinnedIssue.Title
					}
				}
			}

			if d.role != constants.RolePolecat {
				// Another role's bead is never read from a record.
				if issue != nil {
					// HookBead is authoritative over description parsing (cleared
					// by unsling).
					applyFields(issue.HookBead, beads.ResolveAgentState(issue.Description, issue.AgentState))
				}
			} else {
				facts, err := read(townRoot, intent.Seat{Rig: r.Name, Role: constants.RolePolecat, Name: d.name})
				fields, answered := polecat.AgentFieldsFromFacts(facts)
				switch {
				case err != nil:
					// The record exists but cannot be read: show the seat unknown
					// with no work, not the agent bead's stand-in, so it never
					// reads as free. The agent-bead collection keeps the error in
					// status.AgentBeadsUnread.
					agent.State = "unknown"
				case answered && fields.HookBead != "" && beads.IsValidBeadID(fields.HookBead):
					applyFields(fields.HookBead, fields.AgentState)
				case issue != nil:
					// A silent record, one naming no work bead, or one whose
					// work bead is not shaped like a bead id (gt-ejojbn) keeps
					// today's agent-bead answer.
					applyFields(issue.HookBead, beads.ResolveAgentState(issue.Description, issue.AgentState))
				}
			}

			// Apply pre-fetched mail summary (skip if --fast)
			if !skipMail {
				applyMailSummary(&agent, mailSummaries[agent.Address])
			}

			applyPauseMarker(&agent, townRoot)

			agents[idx] = agent
		}(i, def)
	}

	wg.Wait()
	return agents
}
