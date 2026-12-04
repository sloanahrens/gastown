package beads

import (
	"errors"
	"fmt"

	"github.com/gofrs/flock"
)

// The functions in this file are the merge-request and agent-bead helpers
// written over Client, so any Client (internal/beads/beadsfake in unit tests)
// runs the same logic *Beads does. Each one hands a *Beads to its method,
// which adds what only a bd-backed store has: prefix routing to another
// database, the per-process caches, the cross-process agent-bead lock and,
// for merge requests, the one-round-trip SQL read of the wisps table. The
// logic after that is shared: the *Beads method ends in the same unexported
// function the Client path runs. beadsfake.RunClientContract pins the two
// paths to the same answers.
//
// The agent-bead reset below takes that split one step further: it routes
// through ForAgentBead and takes the agent-bead lock when the Client keeps
// one, so the read-modify-write runs under the same lock whatever the Client
// is. The reads differ only in what a Client can answer from memory:
// ListAgentBeads consults a *Beads' preload snapshot and falls through to a
// query for everyone else.

// ListMergeRequests returns the merge-request beads matching opts, durable
// issues and wisps alike, hydrated with their full details. opts.Label
// defaults to gt:merge-request for the wisps; a wisp's status matches
// opts.Status, with "" meaning open and "all" any. opts.Rig drops MRs whose
// description names another rig. A failed wisp read is an error wrapping
// ErrUnavailable, never a shorter list.
func ListMergeRequests(c Client, opts ListOptions) ([]*Issue, error) {
	if b, ok := c.(*Beads); ok {
		return b.ListMergeRequests(opts)
	}
	opts.Ephemeral = false
	issues, err := c.List(opts)
	if err != nil {
		return nil, err
	}
	label := opts.Label
	if label == "" {
		label = "gt:merge-request"
	}
	// As on *Beads, an unreadable wisps table is an unknown answer: every
	// merge request lives there, so the issues alone would hide a live one.
	wisps, err := c.List(ListOptions{Label: label, Status: "all", Priority: -1, Ephemeral: true})
	if err != nil {
		return nil, markUnavailable(err)
	}
	return finishMergeRequests(c, issues, wisps, opts)
}

// finishMergeRequests merges the listed wisps into the listed issues (the
// issue wins a duplicate ID), applies the status and rig filters, and
// hydrates the result.
func finishMergeRequests(c Client, issues, wisps []*Issue, opts ListOptions) ([]*Issue, error) {
	seen := make(map[string]bool, len(issues))
	for _, issue := range issues {
		seen[issue.ID] = true
	}
	for _, w := range wisps {
		if seen[w.ID] || !mrWispStatusMatches(w.Status, opts.Status) {
			continue
		}
		seen[w.ID] = true
		issues = append(issues, w)
	}
	return hydrateMergeRequestDetails(c, filterMergeRequestsByRig(issues, opts.Rig))
}

// GetAgentBead returns an agent bead and its parsed fields; nil, nil, nil
// when id does not exist, and an error when it exists but is not an agent
// bead.
func GetAgentBead(c Client, id string) (*Issue, *AgentFields, error) {
	if b, ok := c.(*Beads); ok {
		return b.GetAgentBead(id)
	}
	return getAgentBead(c, id)
}

func getAgentBead(c Client, id string) (*Issue, *AgentFields, error) {
	issue, err := c.Show(id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	return agentBeadFields(id, issue)
}

// ForAgentBead returns the Client agent-bead operations should go through:
// (*Beads).ForAgentBead for a *Beads, which routes each agent bead ID to its
// canonical database, and c itself for any other Client, which is one
// database.
func ForAgentBead(c Client) Client {
	if b, ok := c.(*Beads); ok {
		return b.ForAgentBead()
	}
	return c
}

// agentBeadLocker is the per-ID cross-process lock a store holds around a
// read-modify-write of one agent bead. Only *Beads implements it: the lock
// file lives in the store's own .beads directory, which a Client in general
// has no way to name.
type agentBeadLocker interface {
	lockAgentBead(id string) (*flock.Flock, error)
}

// lockAgentBeadFor takes c's agent-bead lock for id and returns the release.
// A Client that keeps no such lock (beadsfake in unit tests) releases
// nothing: there is no file to guard, and no second process to race.
func lockAgentBeadFor(c Client, id string) (func(), error) {
	l, ok := c.(agentBeadLocker)
	if !ok {
		return func() {}, nil
	}
	fl, err := l.lockAgentBead(id)
	if err != nil {
		return nil, fmt.Errorf("locking agent bead %s: %w", id, err)
	}
	return func() { unlockAgentBead(fl) }, nil
}

// ListAgentBeads returns every agent bead in one pass, keyed by ID: the
// durable issues carrying the gt:agent label, merged with the wisps that are
// agent beads, an issue winning a duplicate ID.
//
// Agent beads are infrastructure rows that bd list hides by default, so the
// issues half asks for them; the wisp half is the fallback existence source
// for agents that live as wisps, which is also why it is read unfiltered —
// see agentBeadsFromWisps. A *Beads answers from its PreloadBeads snapshot
// when one covers gt:agent.
func ListAgentBeads(c Client) (map[string]*Issue, error) {
	if b, ok := c.(*Beads); ok {
		return b.ListAgentBeads()
	}
	issues, err := c.List(ListOptions{Label: "gt:agent", IncludeInfra: true, Priority: -1})
	if err != nil {
		return nil, err
	}
	issuesByID := make(map[string]*Issue, len(issues))
	for _, issue := range issues {
		issuesByID[issue.ID] = issue
	}
	// As on *Beads, a failed wisp read degrades to the issues alone.
	wisps, _ := c.List(ListOptions{Ephemeral: true, Priority: -1})
	return mergeAgentBeadSources(issuesByID, agentBeadsFromWisps(wisps)), nil
}

// agentBeadsFromWisps selects the agent beads among wisps, keyed by ID: on
// the type and label test, then on the ID shape for the wisps whose JSON
// omits issue_type and labels (isAgentBeadByID).
func agentBeadsFromWisps(wisps []*Issue) map[string]*Issue {
	result := make(map[string]*Issue)
	for _, w := range wisps {
		if IsAgentBead(w) || isAgentBeadByID(w.ID) {
			result[w.ID] = w
		}
	}
	return result
}

// GetAgentNotificationLevel returns an agent's notification level, "normal"
// when the agent bead or the field is absent.
func GetAgentNotificationLevel(c Client, id string) (string, error) {
	_, fields, err := GetAgentBead(c, id)
	if err != nil {
		return "", err
	}
	if fields == nil || fields.NotificationLevel == "" {
		return NotifyNormal, nil
	}
	return fields.NotificationLevel, nil
}

// CompletionUpdates is the completion metadata as an AgentFieldUpdates value,
// for gt done to carry a turn's completion facts together with the
// cleanup_status it reports on the seat's intent record.
func CompletionUpdates(meta *CompletionMetadata) AgentFieldUpdates {
	mrFailed := meta.MRFailed
	pushFailed := meta.PushFailed
	return AgentFieldUpdates{
		ExitType:        &meta.ExitType,
		MRID:            &meta.MRID,
		Branch:          &meta.Branch,
		LastSourceIssue: &meta.HookBead,
		MRFailed:        &mrFailed,
		PushFailed:      &pushFailed,
		CompletionTime:  &meta.CompletionTime,
	}
}

// ResetAgentBeadWhileHooked clears the seat's work fields (hook_bead, active_mr,
// cleanup_status, mode and the completion metadata), leaving agent_state=nuked,
// but only while its hook_bead is still bead, and reports whether it did. A bead
// that is missing, already reset, or hooked to other work (the seat took new
// work) is left alone, so a rollback never clobbers a seat that has moved on.
// The hook is read and the reset written under the agent-bead lock, so a
// concurrent re-sling cannot slip in between the two.
func ResetAgentBeadWhileHooked(c Client, id, bead, reason string) (bool, error) {
	if bead == "" {
		return false, nil
	}
	stillHooked := func(f *AgentFields) bool { return f.HookBead == bead }
	if b, ok := c.(*Beads); ok {
		fl, err := b.lockAgentBead(id)
		if err != nil {
			return false, fmt.Errorf("locking agent bead %s: %w", id, err)
		}
		defer func() { unlockAgentBead(fl) }()
		return resetAgentBeadIf(b.resolveAgentBead(id), id, stillHooked)
	}
	target := ForAgentBead(c)
	release, err := lockAgentBeadFor(target, id)
	if err != nil {
		return false, err
	}
	defer release()
	return resetAgentBeadIf(target, id, stillHooked)
}

// resetAgentBeadIf is the reset read-modify-write for a bead that passes
// shouldReset (nil: always), and reports whether it reset. A bead that does not
// exist is not reset when a condition is given, and is an error otherwise.
func resetAgentBeadIf(c Client, id string, shouldReset func(*AgentFields) bool) (bool, error) {
	issue, err := c.Show(id)
	if err != nil {
		if shouldReset != nil && errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if shouldReset != nil && !shouldReset(ParseAgentFields(issue.Description)) {
		return false, nil
	}

	// Preserve the immutable fields (title, role_type, rig); clear the rest.
	fields := ParseAgentFields(issue.Description)
	fields.HookBead = ""
	fields.ActiveMR = ""
	fields.CleanupStatus = ""
	fields.Mode = ""
	fields.AgentState = string(AgentStateNuked)
	fields.ExitType = ""
	fields.MRID = ""
	fields.Branch = ""
	fields.LastSourceIssue = ""
	fields.MRFailed = false
	fields.PushFailed = false
	fields.CompletionTime = ""

	description := FormatAgentDescription(issue.Title, fields)
	if err := c.Update(id, UpdateOptions{Description: &description}); err != nil {
		return false, fmt.Errorf("resetting agent bead fields: %w", err)
	}
	return true, nil
}
