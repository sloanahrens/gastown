package store

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/steveyegge/gastown/tracker/api"
)

// The wisp age policy, ported from the internal/reaper rules. Classify holds
// every rule and TestClassifyWisp has one row per rule. ReapPass and PurgeWisps
// only gather facts from the Store and act on the verdicts.

// ReapPolicy holds the two ages the policy measures from now. A zero age takes
// its default.
type ReapPolicy struct {
	// MaxAge closes a stale open wisp: one created before now minus MaxAge.
	MaxAge time.Duration
	// PurgeAge deletes a closed wisp: one closed before now minus PurgeAge.
	PurgeAge time.Duration
}

const (
	// DefaultReapMaxAge is the stale-open age the gt reaper uses (--max-age).
	DefaultReapMaxAge = 24 * time.Hour
	// DefaultReapPurgeAge is the closed-wisp age the gt reaper uses (--purge-age).
	DefaultReapPurgeAge = 168 * time.Hour

	// mrStateProtection is how long a cleanup wisp tracking an outstanding merge
	// stays protected. The tracker has no label-set time, so updated_at stands
	// in for it; updated_at is never earlier, so the protection never ends sooner.
	mrStateProtection = 24 * time.Hour

	// maxReapChunk bounds the ids one close or delete call carries.
	maxReapChunk = 500
)

// openStatuses are the statuses a wisp is reaped from.
var openStatuses = []string{"open", "hooked", "in_progress"}

func (p ReapPolicy) withDefaults() ReapPolicy {
	if p.MaxAge == 0 {
		p.MaxAge = DefaultReapMaxAge
	}
	if p.PurgeAge == 0 {
		p.PurgeAge = DefaultReapPurgeAge
	}
	return p
}

// Action is what one pass does to one wisp.
type Action int

const (
	// Keep leaves the wisp alone.
	Keep Action = iota
	// Close closes the wisp with the verdict's reason.
	Close
	// Purge deletes the wisp.
	Purge
)

// Verdict is the policy's decision on one wisp, with the reason a report names.
type Verdict struct {
	Action Action
	Reason string
}

// WispFacts is what the policy reads of one wisp.
type WispFacts struct {
	Wisp api.Issue
	// Parents are the wisp's parent-child targets, with their status and type.
	// A target outside this database is listed id-only, so its status and type
	// are empty and the policy cannot read them.
	Parents []api.IssueDep
}

// Classify decides what the policy does to one wisp at now. It is the whole
// policy: the callers gather facts and act on the verdict, nothing more.
func Classify(f WispFacts, now time.Time, p ReapPolicy) Verdict {
	p = p.withDefaults()
	w := f.Wisp
	switch {
	case isAgentBead(w):
		return keep("agent beads are never reaped")
	case !w.Ephemeral:
		return keep("a durable issue is not a wisp")
	case w.Status == "closed":
		if w.ClosedAt != nil && w.ClosedAt.Before(now.Add(-p.PurgeAge)) {
			return Verdict{Action: Purge, Reason: fmt.Sprintf("closed past purge-age %s", p.PurgeAge)}
		}
		return keep("closed within purge-age")
	case !slices.Contains(openStatuses, w.Status):
		return keep("status " + w.Status + " is not reaped")
	case (w.Status == "hooked" || w.Status == "in_progress") && w.Assignee != "" && !w.UpdatedAt.Before(now.Add(-p.MaxAge)):
		return keep("an assigned " + w.Status + " wisp is kept by its own state")
	case hasLabel(w, "gt:merge-request"):
		return keep("a merge request in flight is protected at any age")
	case hasLabel(w, "cleanup") && hasLabel(w, "state:merge-requested") && !w.UpdatedAt.Before(now.Add(-mrStateProtection)):
		return keep("a cleanup wisp tracking a merge is protected for 24h")
	}

	openParent := false
	closedMolecule := false
	for _, par := range f.Parents {
		if slices.Contains(openStatuses, par.Status) {
			openParent = true
		}
		if par.Type == "molecule" && par.Status == "closed" {
			closedMolecule = true
		}
	}
	switch {
	case w.Parent != "" && !slices.ContainsFunc(f.Parents, func(par api.IssueDep) bool { return par.ID == w.Parent && par.Status != "" }):
		// A parent outside this database is listed id-only, with no status to
		// read, so the wisp stays; so does one the read does not list at all.
		// A local parent always carries its target row's status.
		return keep("an external parent keeps it; its status is not read here")
	case openParent:
		return keep("an open parent keeps it")
	case closedMolecule:
		return Verdict{Action: Close, Reason: "reaper: parent molecule closed"}
	case w.CreatedAt.Before(now.Add(-p.MaxAge)):
		return Verdict{Action: Close, Reason: fmt.Sprintf("reaper: stale wisp past max-age %s", p.MaxAge)}
	}
	return keep("younger than max-age")
}

func keep(reason string) Verdict { return Verdict{Action: Keep, Reason: reason} }

// isAgentBead is the identity the old reaper used: an agent issue type, or the
// gt:agent label on a bead of any other type.
func isAgentBead(w api.Issue) bool {
	return w.Type == "agent" || hasLabel(w, "gt:agent")
}

func hasLabel(w api.Issue, label string) bool {
	return slices.Contains(w.Labels, label)
}

// listAll walks every page of f. A cursor that comes back unchanged is refused
// rather than read again forever.
func listAll(ctx context.Context, s Store, f api.ListFilter) ([]api.Issue, error) {
	var out []api.Issue
	for {
		page, err := s.ListIssues(ctx, f)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Issues...)
		if page.NextCursor == "" {
			return out, nil
		}
		if page.NextCursor == f.Cursor {
			return nil, fmt.Errorf("list: cursor %q did not advance", f.Cursor)
		}
		f.Cursor = page.NextCursor
	}
}

// PassResult counts what one ReapPass did.
type PassResult struct {
	Closed int
	Purged int
}

// ReapPass runs the policy once at now: it closes the stale open wisps the
// policy names, then deletes the expired closed wisps. A failed read or write
// stops the pass with the counts so far and the error.
func ReapPass(ctx context.Context, s Store, now time.Time, p ReapPolicy) (PassResult, error) {
	p = p.withDefaults()
	var res PassResult

	// Every open wisp is read, not only the stale ones: a molecule closed at any
	// age closes its open steps.
	open, err := listAll(ctx, s, api.ListFilter{Ephemeral: true, Statuses: openStatuses})
	if err != nil {
		return res, fmt.Errorf("reap: list open wisps: %w", err)
	}
	byReason := map[string][]string{}
	for _, w := range open {
		parents, err := s.Dependencies(ctx, w.ID, "parent-child")
		if err != nil {
			return res, fmt.Errorf("reap: parents of %s: %w", w.ID, err)
		}
		v := Classify(WispFacts{Wisp: w, Parents: parents}, now, p)
		if v.Action == Close {
			byReason[v.Reason] = append(byReason[v.Reason], w.ID)
		}
	}
	for _, reason := range sortedKeys(byReason) {
		if err := eachChunk(byReason[reason], func(ids []string) error {
			return s.CloseIssues(ctx, ids, reason, true)
		}); err != nil {
			return res, fmt.Errorf("reap: close: %w", err)
		}
		res.Closed += len(byReason[reason])
	}

	closed, err := listAll(ctx, s, api.ListFilter{Ephemeral: true, Statuses: []string{"closed"}, ClosedBefore: now.Add(-p.PurgeAge)})
	if err != nil {
		return res, fmt.Errorf("reap: list closed wisps: %w", err)
	}
	var doomed []string
	for _, w := range closed {
		if Classify(WispFacts{Wisp: w}, now, p).Action == Purge {
			doomed = append(doomed, w.ID)
		}
	}
	if err := eachChunk(doomed, func(ids []string) error {
		return s.DeleteIssues(ctx, ids)
	}); err != nil {
		return res, fmt.Errorf("reap: purge: %w", err)
	}
	res.Purged = len(doomed)
	return res, nil
}

// PurgeWisps deletes the wisps among ids that the policy purges at now, and
// keeps the rest with the policy's reason. An id that names no issue is kept as
// not found. A failed read or delete returns an error and no result.
func PurgeWisps(ctx context.Context, s Store, ids []string, now time.Time, p ReapPolicy) (api.PurgeWispsResult, error) {
	p = p.withDefaults()
	found, err := s.GetIssues(ctx, ids)
	if err != nil {
		return api.PurgeWispsResult{}, fmt.Errorf("purge wisps: read: %w", err)
	}
	res := api.PurgeWispsResult{Purged: []string{}, Kept: []api.KeptWisp{}}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		w, ok := found[id]
		if !ok {
			res.Kept = append(res.Kept, api.KeptWisp{ID: id, Reason: "not found"})
			continue
		}
		v := Classify(WispFacts{Wisp: w}, now, p)
		if v.Action != Purge {
			res.Kept = append(res.Kept, api.KeptWisp{ID: id, Reason: v.Reason})
			continue
		}
		res.Purged = append(res.Purged, id)
	}
	if err := eachChunk(res.Purged, func(ids []string) error {
		return s.DeleteIssues(ctx, ids)
	}); err != nil {
		return api.PurgeWispsResult{}, fmt.Errorf("purge wisps: delete: %w", err)
	}
	return res, nil
}

// eachChunk calls fn with ids in chunks of maxReapChunk, stopping at the first
// error.
func eachChunk(ids []string, fn func([]string) error) error {
	for len(ids) > 0 {
		n := min(len(ids), maxReapChunk)
		if err := fn(ids[:n]); err != nil {
			return err
		}
		ids = ids[n:]
	}
	return nil
}

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
