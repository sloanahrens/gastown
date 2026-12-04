// Package beads provides agent bead management.
package beads

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gofrs/flock"

	"github.com/steveyegge/gastown/internal/constants"
)

// lockAgentBead acquires an exclusive file lock for a specific agent bead ID.
// This prevents concurrent read-modify-write races in the agent-bead writer
// ResetAgentBeadWhileHooked. Caller must defer fl.Unlock().
func (b *Beads) lockAgentBead(id string) (*flock.Flock, error) {
	lockDir := filepath.Join(b.getResolvedBeadsDir(), ".locks")
	if err := os.MkdirAll(lockDir, 0755); err != nil {
		return nil, fmt.Errorf("creating bead lock dir: %w", err)
	}
	lockPath := filepath.Join(lockDir, fmt.Sprintf("agent-%s.lock", id))
	fl := flock.New(lockPath)
	if err := fl.Lock(); err != nil {
		return nil, fmt.Errorf("acquiring agent bead lock for %s: %w", id, err)
	}
	return fl, nil
}

// unlockAgentBead releases a lock from lockAgentBead. An unlock error is
// dropped: the lock file's descriptor closes with it, and the write it guarded
// has already succeeded or failed on its own.
func unlockAgentBead(fl *flock.Flock) { _ = fl.Unlock() }

// AgentFields holds structured fields for agent beads.
// These are stored as "key: value" lines in the description.
type AgentFields struct {
	RoleType          string // polecat, witness, refinery, deacon
	Rig               string // Rig name (empty for global agents like deacon)
	AgentState        string // spawning, working, done, stuck, escalated, idle, running, nuked
	HookBead          string // Currently pinned work bead ID
	CleanupStatus     string // ZFC: polecat self-reports git state (clean, has_uncommitted, has_stash, has_unpushed)
	ActiveMR          string // Currently active merge request bead ID (for traceability)
	NotificationLevel string // DND mode: verbose, normal, muted (default: normal)
	Mode              string // Execution mode: "" (normal) or "ralph" (Ralph Wiggum loop)
	Agent             string // Agent the sling spawned the seat on (e.g. "claude-sonnet"), kept after its session ends
	// Note: RoleBead field removed - role definitions are now config-based.
	// See internal/config/roles/*.toml and config-based-roles.md.

	// Completion metadata fields (gt-x7t9).
	// Written by gt done, read by witness survey-workers to discover
	// completion state from beads instead of POLECAT_DONE mail.
	ExitType        string // COMPLETED, ESCALATED, DEFERRED, PHASE_COMPLETE (see witness.ExitType*)
	MRID            string // MR bead ID (if MR was created)
	Branch          string // Polecat working branch name
	LastSourceIssue string // Last source/work bead ID, preserved after hook_bead is cleared
	MRFailed        bool   // True when MR creation was attempted but failed
	PushFailed      bool   // True when branch push to origin failed (gas-556)
	CompletionTime  string // RFC3339 timestamp of when gt done was called
}

// Notification level constants
const (
	NotifyVerbose = "verbose" // All notifications (mail, escalations, etc.)
	NotifyNormal  = "normal"  // Important events only (default)
	NotifyMuted   = "muted"   // Silent/DND mode - batch for later
)

// agentLineReplacer flattens line breaks in the agent value to spaces.
var agentLineReplacer = strings.NewReplacer("\r", " ", "\n", " ")

// FormatAgentDescription creates a description string from agent fields.
func FormatAgentDescription(title string, fields *AgentFields) string {
	if fields == nil {
		return title
	}

	var lines []string
	lines = append(lines, title)
	lines = append(lines, "")
	lines = append(lines, fmt.Sprintf("role_type: %s", fields.RoleType))

	if fields.Rig != "" {
		lines = append(lines, fmt.Sprintf("rig: %s", fields.Rig))
	} else {
		lines = append(lines, "rig: null")
	}

	lines = append(lines, fmt.Sprintf("agent_state: %s", fields.AgentState))

	if fields.HookBead != "" {
		lines = append(lines, fmt.Sprintf("hook_bead: %s", fields.HookBead))
	} else {
		lines = append(lines, "hook_bead: null")
	}

	// Note: role_bead field no longer written - role definitions are config-based

	if fields.CleanupStatus != "" {
		lines = append(lines, fmt.Sprintf("cleanup_status: %s", fields.CleanupStatus))
	} else {
		lines = append(lines, "cleanup_status: null")
	}

	if fields.ActiveMR != "" {
		lines = append(lines, fmt.Sprintf("active_mr: %s", fields.ActiveMR))
	} else {
		lines = append(lines, "active_mr: null")
	}

	if fields.NotificationLevel != "" {
		lines = append(lines, fmt.Sprintf("notification_level: %s", fields.NotificationLevel))
	} else {
		lines = append(lines, "notification_level: null")
	}

	if fields.Mode != "" {
		lines = append(lines, fmt.Sprintf("mode: %s", fields.Mode))
	}

	if fields.Agent != "" {
		// One line: a line break in the value would start a second field
		// ("claude\nhook_bead: x") that ParseAgentFields reads as real.
		lines = append(lines, fmt.Sprintf("agent: %s", agentLineReplacer.Replace(fields.Agent)))
	}

	// Completion metadata fields (gt-x7t9)
	if fields.ExitType != "" {
		lines = append(lines, fmt.Sprintf("exit_type: %s", fields.ExitType))
	}
	if fields.MRID != "" {
		lines = append(lines, fmt.Sprintf("mr_id: %s", fields.MRID))
	}
	if fields.Branch != "" {
		lines = append(lines, fmt.Sprintf("branch: %s", fields.Branch))
	}
	if fields.LastSourceIssue != "" {
		lines = append(lines, fmt.Sprintf("last_source_issue: %s", fields.LastSourceIssue))
	}
	if fields.MRFailed {
		lines = append(lines, "mr_failed: true")
	}
	if fields.PushFailed {
		lines = append(lines, "push_failed: true")
	}
	if fields.CompletionTime != "" {
		lines = append(lines, fmt.Sprintf("completion_time: %s", fields.CompletionTime))
	}

	return strings.Join(lines, "\n")
}

// ParseAgentFields extracts agent fields from an issue's description.
func ParseAgentFields(description string) *AgentFields {
	fields := &AgentFields{}

	for _, line := range strings.Split(description, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		colonIdx := strings.Index(line, ":")
		if colonIdx == -1 {
			continue
		}

		key := strings.TrimSpace(line[:colonIdx])
		value := strings.TrimSpace(line[colonIdx+1:])
		if value == "null" || value == "" {
			value = ""
		}

		switch strings.ToLower(key) {
		case "role_type":
			fields.RoleType = value
		case "rig":
			fields.Rig = value
		case "agent_state":
			fields.AgentState = value
		case "hook_bead":
			fields.HookBead = value
		case "cleanup_status":
			fields.CleanupStatus = value
		case "active_mr":
			fields.ActiveMR = value
		case "notification_level":
			fields.NotificationLevel = value
		case "mode":
			fields.Mode = value
		case "agent":
			fields.Agent = value
		// Completion metadata fields (gt-x7t9)
		case "exit_type":
			fields.ExitType = value
		case "mr_id":
			fields.MRID = value
		case "branch":
			fields.Branch = value
		case "last_source_issue":
			fields.LastSourceIssue = value
		case "mr_failed":
			fields.MRFailed = value == "true"
		case "push_failed":
			fields.PushFailed = value == "true"
		case "completion_time":
			fields.CompletionTime = value
		}
	}

	return fields
}

// SetHookBead and ClearHookBead removed (hq-l6mm5).
// Hook slot on agent beads is no longer maintained. Work bead status=hooked
// and assignee=<agent> is the authoritative source for hook tracking.

// AgentFieldUpdates carries a turn's completion facts and cleanup_status from
// gt done to the seat's intent-record write. A nil field carries no value; the
// zero value means the caller gathered none.
type AgentFieldUpdates struct {
	AgentState        *string // Sync description agent_state with column (gt-ulom)
	CleanupStatus     *string
	ActiveMR          *string
	NotificationLevel *string
	Mode              *string
	HookBead          *string // Clear hook_bead on completion (gt-qbh)
	// Completion metadata fields (gt-x7t9)
	ExitType        *string
	MRID            *string
	Branch          *string
	LastSourceIssue *string
	MRFailed        *bool
	PushFailed      *bool // True when branch push to origin failed (gas-556)
	CompletionTime  *string
}

// CompletionMetadata holds the fields written by gt done to record
// polecat work completion on the agent bead. The witness survey-workers
// step reads these fields to discover completion state from beads
// instead of POLECAT_DONE mail (nudge-over-mail redesign, gt-x7t9).
type CompletionMetadata struct {
	ExitType       string // COMPLETED, ESCALATED, DEFERRED, PHASE_COMPLETE
	MRID           string // MR bead ID (empty if no MR)
	Branch         string // Polecat working branch
	HookBead       string // The work bead ID
	MRFailed       bool   // True when MR creation was attempted but failed
	PushFailed     bool   // True when branch push to origin failed (gas-556)
	CompletionTime string // RFC3339 timestamp
}

// agentBeadFields validates issue as an agent bead and parses its fields —
// the shared tail of the paths that already hold the issue.
func agentBeadFields(id string, issue *Issue) (*Issue, *AgentFields, error) {
	if !IsAgentBead(issue) {
		return nil, nil, fmt.Errorf("issue %s is not an agent bead (type=%s)", id, issue.Type)
	}

	fields := ParseAgentFields(issue.Description)
	fields.AgentState = ResolveAgentState(issue.Description, issue.AgentState)
	return issue, fields, nil
}

// AgentBeadsFromWisps classifies wisps as agent beads, keyed by ID, by the test
// the bd path applies. A caller that reads the wisps through its own Client
// (a tracker store, which has no wisp SQL) needs the same classification. The
// wisps must be the unfiltered wisp read: the ID-shape and type-only fallbacks
// keep wisps that a gt:agent label filter would drop.
func AgentBeadsFromWisps(wisps []*Issue) map[string]*Issue {
	return agentBeadsFromWisps(wisps)
}

// isAgentBeadByID detects agent beads by their ID naming convention.
// Agent bead IDs follow two patterns:
//   - Full form (prefix != rig): prefix-rig-role[-name] (e.g., gt-gastown-crew-max)
//   - Collapsed form (prefix == rig): prefix-role[-name] (e.g., bcc-crew-max)
//
// where role is one of: crew, polecat.
// The collapsed form has only 2 parts for role-only IDs, so we must check
// from parts[1:] not parts[2:].
func isAgentBeadByID(id string) bool {
	parts := strings.Split(id, "-")
	if len(parts) < 2 {
		return false
	}
	// Check parts[1:] to handle both full-form (role at parts[2]) and
	// collapsed-form (role at parts[1]) agent bead IDs.
	for _, part := range parts[1:] {
		switch part {
		case constants.RoleCrew, constants.RolePolecat:
			return true
		}
	}
	return false
}

// ListWispIDs returns a set of all wisp IDs in the wisps table.
// This is useful for existence checks where wisp metadata (type, labels)
// may not be available in the list output.
func (b *Beads) ListWispIDs() (map[string]bool, error) {
	out, err := b.run("mol", "wisp", "list", "--json")
	if err != nil {
		return nil, nil
	}

	var wrapper struct {
		Wisps []struct {
			ID string `json:"id"`
		} `json:"wisps"`
	}
	if err := json.Unmarshal(out, &wrapper); err != nil {
		return nil, nil
	}

	result := make(map[string]bool, len(wrapper.Wisps))
	for _, w := range wrapper.Wisps {
		result[w.ID] = true
	}
	return result, nil
}
