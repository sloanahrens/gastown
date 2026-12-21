package trackerclient

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/tracker/api"
	"github.com/steveyegge/gastown/tracker/client"
)

// listFilter maps beads.ListOptions to the tracker's filter. The tracker shares
// bd's status rule: no status means every issue that is not closed, "all"
// means every issue, and a comma list names statuses. ListOptions.Rig is not
// mapped: in bd it narrows merge requests by the rig named in their
// description (beads.ListMergeRequests does that), not by the database.
func listFilter(o beads.ListOptions) api.ListFilter {
	f := api.ListFilter{
		Labels: o.Labels, Parent: o.Parent, Assignee: o.Assignee, NoAssignee: o.NoAssignee,
		IssueType: o.IssueType, IDs: o.IDs, Ephemeral: o.Ephemeral, IncludeInfra: o.IncludeInfra,
		ClosedAfter: o.ClosedAfter, CreatedAfter: o.CreatedAfter, Limit: o.Limit,
	}
	label := o.Label
	if label == "" && o.Type != "" {
		label = "gt:" + o.Type // the deprecated type filter is a label
	}
	if label != "" {
		f.Labels = append([]string{label}, f.Labels...)
	}
	if p := int(o.Priority) - 1; o.Priority > beads.PriorityAny {
		f.Priority = &p
	}
	switch o.Status {
	case "":
	case "all":
		f.Statuses = []string{"all"}
	default:
		f.Statuses = strings.Split(o.Status, ",")
	}
	return f
}

// refusedListFilter names the ListOptions filter the tracker's list query
// cannot express, or nil. Dropping one would answer the caller's narrower
// question with a wider set, so ListAcross refuses it instead.
func refusedListFilter(o beads.ListOptions) error {
	switch {
	case o.NotesContains != "":
		return fmt.Errorf("List{NotesContains}: %w", ErrListFilter)
	case !o.UpdatedAfter.IsZero():
		return fmt.Errorf("List{UpdatedAfter}: %w", ErrListFilter)
	case len(o.LabelsAny) > 0:
		return fmt.Errorf("List{LabelsAny}: %w", ErrListFilter)
	}
	return nil
}

// refusedWithLimit refuses a client-side filter paired with a Limit: the tracker would cut the reply before the filter ran.
func refusedWithLimit(o beads.ListOptions) error {
	if o.Limit <= 0 {
		return nil
	}
	var name string
	switch {
	case o.NotesContains != "":
		name = "NotesContains"
	case !o.UpdatedAfter.IsZero():
		name = "UpdatedAfter"
	case len(o.LabelsAny) > 0:
		name = "LabelsAny"
	default:
		return nil
	}
	return fmt.Errorf("List{%s} with a Limit: %w", name, ErrListFilter)
}

// filterListed keeps the issues keepsListed accepts, in order.
func filterListed(o beads.ListOptions, in []*beads.Issue) []*beads.Issue {
	return slices.DeleteFunc(in, func(is *beads.Issue) bool { return !keepsListed(o, is) })
}

// keepsListed reports whether is passes the filters of o that the tracker's
// list query cannot express, by the rules of the fake store and bd. LabelsAny
// skips empty names and keeps an issue carrying one of the rest; when no name
// is left it keeps every issue, as the fake store's hasAnyLabel does.
// NotesContains keeps an issue whose notes hold the text, compared
// case-insensitively. UpdatedAfter keeps an issue updated at or after the bound
// truncated to the second; an UpdatedAt that does not parse is dropped. A filter
// that is not set keeps every issue, and the filters combine as a conjunction.
func keepsListed(o beads.ListOptions, is *beads.Issue) bool {
	var named, carried bool
	for _, l := range o.LabelsAny {
		if l != "" {
			named = true
			carried = carried || slices.Contains(is.Labels, l)
		}
	}
	if named && !carried {
		return false
	}
	if o.NotesContains != "" && !strings.Contains(strings.ToLower(is.Notes), strings.ToLower(o.NotesContains)) {
		return false
	}
	if !o.UpdatedAfter.IsZero() {
		at, err := time.Parse(time.RFC3339, is.UpdatedAt)
		return err == nil && !at.Before(o.UpdatedAfter.Truncate(time.Second))
	}
	return true
}

// List returns the issues matching opts in the client's rig, applying the
// filters the tracker cannot express. A client with no rig lists every rig.
func (c *Client) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	if err := refusedWithLimit(opts); err != nil {
		return nil, err
	}
	f := listFilter(opts)
	f.Rig = c.rig
	if f.Limit > 0 {
		page, err := c.tc.List(ctx(), f)
		if err != nil {
			return nil, mapErr(err)
		}
		return filterListed(opts, issues(page.Issues)), nil
	}
	all, err := c.tc.ListAll(ctx(), f)
	if err != nil {
		return nil, mapErr(err)
	}
	return filterListed(opts, issues(all)), nil
}

// ListAcross returns the issues matching opts for each rig of rigs, from one
// request: the tracker holds every rig in one database, so a rig-scope list
// answers them together. Each rig asked for is in Rigs, empty when it matched
// nothing, or in Errors with why. A rig lands in Errors when the tracker does
// not hold it, and when its prefix has a dash: the store reads an id's rig as
// the text before its first dash, so no id of such a rig can be filed or
// matched. An opts filter the list query cannot express refuses the call. Each
// issue is filed under the rig its id starts with, which is the rig the store
// holds it under: newID mints "<rig>-", and a child keeps its parent's prefix.
func (c *Client) ListAcross(rigs []string, opts beads.ListOptions) (beads.AcrossResult, error) {
	res := beads.AcrossResult{Rigs: map[string][]*beads.Issue{}, Errors: map[string]error{}}
	if err := refusedListFilter(opts); err != nil {
		return res, err
	}
	var asked []string
	for _, rig := range rigs {
		if strings.Contains(rig, "-") {
			res.Errors[rig] = fmt.Errorf("trackerclient: rig %q has a dash in its prefix, which no tracker id can carry", rig)
			continue
		}
		asked = append(asked, rig)
	}
	if len(asked) == 0 {
		return res, nil
	}
	f := listFilter(opts)
	f.Rigs = asked
	refused := map[string]string{}
	fetch := func(cx context.Context, cursor string) ([]api.Issue, string, error) {
		f.Cursor = cursor
		p, err := c.tc.List(cx, f)
		for rig, why := range p.RigErrors {
			refused[rig] = why
		}
		return p.Issues, p.NextCursor, err
	}
	var page []api.Issue
	var err error
	if f.Limit > 0 {
		page, _, err = fetch(ctx(), "")
	} else {
		page, err = client.All(ctx(), fetch)
	}
	if err != nil {
		return res, mapErr(err)
	}
	for _, rig := range asked {
		if why, ok := refused[rig]; ok {
			res.Errors[rig] = fmt.Errorf("trackerclient: list rig %s: %s", rig, why)
			continue
		}
		res.Rigs[rig] = []*beads.Issue{}
	}
	for _, a := range page {
		// The request named the rigs it answers, so an issue whose id is under
		// any other rig is not an answer to this read. It is left out, and the
		// rigs that answered keep their issues.
		rig, _, hasPrefix := strings.Cut(a.ID, "-")
		if _, held := res.Rigs[rig]; !hasPrefix || !held {
			continue
		}
		res.Rigs[rig] = append(res.Rigs[rig], issue(a))
	}
	return res, nil
}

// ListByAssignee returns every issue, open or closed, assigned to assignee.
func (c *Client) ListByAssignee(assignee string) ([]*beads.Issue, error) {
	return c.List(beads.ListOptions{Status: "all", Assignee: assignee, Priority: beads.PriorityAny})
}

// GetAssignedIssue returns assignee's issue, preferring open over in_progress
// over hooked; nil when there is none.
func (c *Client) GetAssignedIssue(assignee string) (*beads.Issue, error) {
	all, err := c.ListByAssignee(assignee)
	if err != nil {
		return nil, err
	}
	for _, status := range []string{"open", "in_progress", beads.StatusHooked} {
		for _, is := range all {
			if is.Status == status {
				return is, nil
			}
		}
	}
	return nil, nil
}

func statusNames(statuses []beads.IssueStatus) []string {
	out := make([]string, 0, len(statuses))
	for _, s := range statuses {
		if s != "" {
			out = append(out, string(s))
		}
	}
	return out
}

// ListIssueStatuses returns the durable issues in any of statuses in the
// client's rig.
func (c *Client) ListIssueStatuses(statuses ...beads.IssueStatus) ([]*beads.Issue, error) {
	names := statusNames(statuses)
	if len(names) == 0 {
		return nil, nil
	}
	all, err := c.tc.ListAll(ctx(), api.ListFilter{Rig: c.rig, Statuses: names})
	if err != nil {
		return nil, mapErr(err)
	}
	return issues(all), nil
}

// ListAssignedIssueStatuses returns assignee's issues and wisps in the client's
// rig in any of statuses.
func (c *Client) ListAssignedIssueStatuses(assignee string, statuses ...beads.IssueStatus) ([]*beads.Issue, error) {
	names := statusNames(statuses)
	if assignee == "" || len(names) == 0 {
		return nil, nil
	}
	var out []*beads.Issue
	for _, wisps := range []bool{false, true} {
		all, err := c.tc.ListAll(ctx(), api.ListFilter{Rig: c.rig, Statuses: names, Assignee: assignee, Ephemeral: wisps, IncludeInfra: true})
		if err != nil {
			return nil, mapErr(err)
		}
		out = append(out, issues(all)...)
	}
	return out, nil
}

// readyFilter is the dispatchable board of the client's rig: the same exclusions
// the fake models.
func (c *Client) readyFilter() api.ReadyFilter {
	return api.ReadyFilter{Rig: c.rig, ExcludeLabels: constants.NonDispatchableBeadLabels, ExcludeTypes: constants.NonDispatchableBeadTypes}
}

// Ready returns open, unblocked, dispatchable issues of the client's rig (the
// first page).
func (c *Client) Ready() ([]*beads.Issue, error) {
	page, err := c.tc.Ready(ctx(), c.readyFilter())
	if err != nil {
		return nil, mapErr(err)
	}
	return issues(page.Issues), nil
}

// ReadyAll returns every issue Ready would, across all pages.
func (c *Client) ReadyAll() ([]*beads.Issue, error) {
	all, err := c.tc.ReadyAll(ctx(), c.readyFilter())
	if err != nil {
		return nil, mapErr(err)
	}
	return issues(all), nil
}

// ReadyFiltered returns the ready issues matching opts. A zero Limit asks for
// the whole board, so it pages the tracker's ready query to the end; a
// positive one is that one page, and a page whose NextCursor is set has more
// rows behind it, so it comes back with *ErrReadyTruncated as the Client
// contract says. The tracker reports a cursor, not a board size, so the
// sentinel's TrueCount is the proven lower bound: one more than the page.
func (c *Client) ReadyFiltered(opts beads.ReadyOptions) ([]*beads.Issue, error) {
	f := api.ReadyFilter{
		Rig:           c.rig,
		Unassigned:    opts.Unassigned,
		ExcludeLabels: opts.ExcludeLabels,
		ExcludeTypes:  opts.ExcludeTypes,
		Limit:         opts.Limit,
	}
	if opts.Limit == 0 {
		all, err := c.tc.ReadyAll(ctx(), f)
		if err != nil {
			return nil, mapErr(err)
		}
		return issues(all), nil
	}
	page, err := c.tc.Ready(ctx(), f)
	if err != nil {
		return nil, mapErr(err)
	}
	out := issues(page.Issues)
	if page.NextCursor != "" {
		return out, &beads.ErrReadyTruncated{Found: len(out), Cap: opts.Limit, TrueCount: len(out) + 1}
	}
	return out, nil
}

// Blocked returns every issue the client's rig holds under an open blocker,
// following the tracker's blocked query to the last page. A client with no rig
// is refused, since a read with no rig answers for every rig. A page error is
// returned with no issues: a short list would read as a rig with nothing blocked.
func (c *Client) Blocked() ([]*beads.Issue, error) {
	if c.rig == "" {
		return nil, fmt.Errorf("trackerclient: Blocked needs the client's rig: a read with no rig answers for every rig")
	}
	all, err := client.All(ctx(), func(cx context.Context, cursor string) ([]api.Issue, string, error) {
		page, err := c.tc.Blocked(cx, api.ReadyFilter{Rig: c.rig, Cursor: cursor})
		return page.Issues, page.NextCursor, err
	})
	if err != nil {
		return nil, mapErr(err)
	}
	return issues(all), nil
}

// Children returns the direct children of parentID.
func (c *Client) Children(parentID string) ([]*beads.Issue, error) {
	m, err := c.ChildrenOf(parentID)
	if err != nil {
		return nil, err
	}
	return m[parentID], nil
}

// ChildrenOf returns the direct children of each parent in one read, keyed by
// parent; a parent with no children is absent.
func (c *Client) ChildrenOf(parentIDs ...string) (map[string][]*beads.Issue, error) {
	m, err := c.tc.ChildrenOf(ctx(), parentIDs)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make(map[string][]*beads.Issue, len(m))
	for parent, kids := range m {
		out[parent] = issues(kids)
	}
	return out, nil
}
