package api

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"
)

// CreateParams creates an issue. Rig is required unless ID is given; an ID
// must start with its rig's prefix and a dash. Actor becomes created_by.
type CreateParams struct {
	ID           string   `json:"id,omitempty"`
	Rig          string   `json:"rig,omitempty"`
	Title        string   `json:"title"`
	Type         string   `json:"issue_type,omitempty"`
	Labels       []string `json:"labels,omitempty"`
	Priority     int      `json:"priority"`
	Description  string   `json:"description,omitempty"`
	Acceptance   string   `json:"acceptance_criteria,omitempty"`
	Parent       string   `json:"parent,omitempty"`
	Assignee     string   `json:"assignee,omitempty"`
	Actor        string   `json:"actor,omitempty"`
	Ephemeral    bool     `json:"ephemeral,omitempty"`
	EventKind    string   `json:"event_kind,omitempty"`
	EventPayload string   `json:"event_payload,omitempty"`
}

// ListFilter selects issues. The zero value matches every non-ephemeral
// issue that is not an infrastructure type. Statuses are ORed; Labels are
// ANDed. Limit 0 means no limit (a page is still bounded by the server, and
// NextCursor says so).
//
// Rig scopes the answer to one rig and Rigs to several, which is what a
// cross-rig read asks (internal/beads.ListAcross); both name a prefix the
// tracker files issues under (tracker.rigs), not the town's directory name.
// Rigs beside Rig is a caller's mistake. A rig the tracker does not hold is
// reported in the page's RigErrors and answered with no issues of its own; the
// count refuses it instead, since a count has no per-rig answer to carry it.
type ListFilter struct {
	Statuses     []string `json:"statuses,omitempty"`
	Labels       []string `json:"labels,omitempty"`
	Priority     *int     `json:"priority,omitempty"`
	Parent       string   `json:"parent,omitempty"`
	Assignee     string   `json:"assignee,omitempty"`
	NoAssignee   bool     `json:"no_assignee,omitempty"`
	IssueType    string   `json:"issue_type,omitempty"`
	Rig          string   `json:"rig,omitempty"`
	Rigs         []string `json:"rigs,omitempty"`
	IDs          []string `json:"ids,omitempty"`
	Ephemeral    bool     `json:"ephemeral,omitempty"`
	IncludeInfra bool     `json:"include_infra,omitempty"`
	// ClosedAfter and ClosedBefore keep the issues closed at or after, and
	// before, those instants; an issue that is not closed has no close time,
	// so neither bound matches one.
	ClosedAfter  time.Time `json:"closed_after,omitzero"`
	ClosedBefore time.Time `json:"closed_before,omitzero"`
	// CreatedAfter and CreatedBefore bound creation the same way.
	CreatedAfter  time.Time `json:"created_after,omitzero"`
	CreatedBefore time.Time `json:"created_before,omitzero"`
	// Limit and Cursor page a list.
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

// InfraTypes are the issue types bd's list leaves out unless it is asked for
// infrastructure issues: the town's own records (agents, roles, messages), not
// the work. The Postgres list query and the in-memory fake apply this one list,
// so a filter cannot leave out a type the other includes.
var InfraTypes = []string{"agent", "role", "message"}

// IsInfraType reports whether t is a type a list leaves out unless asked.
func IsInfraType(t string) bool { return slices.Contains(InfraTypes, t) }

// UpdatePatch changes the fields it sets. A nil pointer leaves a field alone.
// Notes replaces the whole notes field (a pointer to "" clears it) and may not
// be combined with AppendNotes, which adds a line. Persistent promotes a wisp.
type UpdatePatch struct {
	Title        *string  `json:"title,omitempty"`
	Status       *string  `json:"status,omitempty"`
	Priority     *int     `json:"priority,omitempty"`
	Description  *string  `json:"description,omitempty"`
	Assignee     *string  `json:"assignee,omitempty"`
	Acceptance   *string  `json:"acceptance_criteria,omitempty"`
	AddLabels    []string `json:"add_labels,omitempty"`
	RemoveLabels []string `json:"remove_labels,omitempty"`
	SetLabels    []string `json:"set_labels,omitempty"`
	Notes        *string  `json:"notes,omitempty"`
	AppendNotes  string   `json:"append_notes,omitempty"`
	Persistent   bool     `json:"persistent,omitempty"`
	// DeferUntil sets when a deferred or open issue becomes workable again; a
	// pointer to the zero time clears it.
	DeferUntil *time.Time `json:"defer_until,omitempty"`
	Force      bool       `json:"force,omitempty"`
	Actor      string     `json:"actor,omitempty"`

	// SetMetadata and UnsetMetadata change keys of the metadata; a key may not be both.
	SetMetadata   map[string]string `json:"set_metadata,omitempty"`
	UnsetMetadata []string          `json:"unset_metadata,omitempty"`
}

// Guard makes a write conditional: it applies only while the issue's assignee
// (and, if set, status, acceptance criteria and revision) still equal the
// expected values. IfAcceptance is the AcceptanceDigest of the acceptance text
// the caller read. IfRevision is the Issue.Revision the caller read, so a write
// after any move of the issue is refused. A guard that does not hold returns a
// guard_failed error and writes nothing. The zero Guard is no guard.
type Guard struct {
	IfAssignee   *string `json:"if_assignee,omitempty"`
	IfStatus     *string `json:"if_status,omitempty"`
	IfAcceptance *string `json:"if_acceptance,omitempty"`
	IfRevision   *int64  `json:"if_revision,omitempty"`
}

// AcceptanceDigest is the hex sha256 of an acceptance text: the value a
// Guard's IfAcceptance carries, so a write can be refused when the criteria
// it was read against have changed.
func AcceptanceDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// ReadyFilter selects ready or blocked work. Parent and Molecule scope to a
// subtree; Unassigned and the Exclude lists narrow the board; Gated includes
// work behind a gate.
type ReadyFilter struct {
	Rig           string   `json:"rig,omitempty"`
	Parent        string   `json:"parent,omitempty"`
	Molecule      string   `json:"molecule,omitempty"`
	Unassigned    bool     `json:"unassigned,omitempty"`
	ExcludeLabels []string `json:"exclude_labels,omitempty"`
	ExcludeTypes  []string `json:"exclude_types,omitempty"`
	Gated         bool     `json:"gated,omitempty"`
	Limit         int      `json:"limit,omitempty"`
	Cursor        string   `json:"cursor,omitempty"`
}
