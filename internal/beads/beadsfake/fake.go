// Package beadsfake is an in-memory beads database for unit tests. Its
// behavior is pinned to real bd by RunClientContract, which runs against the
// fake in the unit tier and against bd on a Dolt test database in the
// integration tier.
//
// A Fake is one database: there is no prefix routing between databases, no
// town, and every issue is issue_type "task", or "event" when created with
// an EventKind. What it models is listed on
// each method; anything a test needs beyond that belongs in the contract
// first.
package beadsfake

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/constants"
)

var _ beads.Client = (*Fake)(nil)

// Dependency relations the fake records. They are bd's dependency_type
// values.
const (
	depBlocks      = "blocks"
	depParentChild = "parent-child"
)

// defaultCloseReason is what bd records when an issue is closed without one.
const defaultCloseReason = "Closed"

type edge struct {
	to  string
	typ string
}

type record struct {
	issue    beads.Issue
	seq      int    // creation order
	rev      int64  // revision, incremented on every Update
	deps     []edge // what this issue depends on
	comments []beads.Comment
	children int // children minted from this ID
}

// Fake is an in-memory beads database. The zero value is not usable; call New.
type Fake struct {
	mu     sync.Mutex
	prefix string
	actor  string
	clock  clockwork.Clock
	// own is the default clock when no WithClock was given. It moves one
	// second at every write, as timestamps on a real database move on.
	own    *clockwork.FakeClock
	seq    int
	issues map[string]*record

	// The formula verb surface (formula.go).
	formulas []fakeFormula

	// The maintenance surface (admin.go).
	config      map[string]string
	kv          map[string]string
	sql         func(query string) ([][]string, error)
	sqlLog      []string
	inits       []beads.InitOptions
	failures    map[string]error
	version     *beads.VersionInfo
	schemaLevel int
	// samples is the cost samples table, in write order, and usageRecords its
	// usage_record rows.
	samples      []beads.Sample
	usageRecords []beads.UsageRecordRow

	// journal is the events journal (bd events tail): one record per
	// create, update, close and comment, as bd journals them in a store whose
	// config turns events-journal on.
	journal []beads.EventRecord
}

// Option configures a Fake.
type Option func(*Fake)

// WithPrefix sets the issue ID prefix (default "gt").
func WithPrefix(p string) Option { return func(f *Fake) { f.prefix = p } }

// WithActor sets the name recorded as created_by and comment author
// (default "tester").
func WithActor(a string) Option { return func(f *Fake) { f.actor = a } }

// WithClock sets the clock timestamps come from. The default is a fake clock
// at Epoch that the Fake advances one second at every write; a clock given
// here is only read.
func WithClock(c clockwork.Clock) Option { return func(f *Fake) { f.clock, f.own = c, nil } }

// Epoch is the default fake clock's start.
var Epoch = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// New returns an empty database.
func New(opts ...Option) *Fake {
	own := clockwork.NewFakeClockAt(Epoch)
	f := &Fake{
		prefix: "gt",
		actor:  "tester",
		clock:  own,
		own:    own,
		issues: map[string]*record{},
		// The store reports the fork build and schema level a town runs on
		// unless a test says otherwise: the handshake's contract case asserts
		// they agree.
		version: &beads.VersionInfo{
			Version: "1.2.2", Build: "fake", BuildID: "fake", Commit: "fake",
			ContractVersion: 1, DBSchemaVersion: beadsql.SchemaVersion,
		},
		schemaLevel: beadsql.SchemaVersion,
	}
	for _, o := range opts {
		o(f)
	}
	return f
}

func (f *Fake) now() string { return f.clock.Now().UTC().Format(time.RFC3339) }

// tick moves the Fake's own clock one second, at the start of every write.
// Callers hold f.mu.
func (f *Fake) tick() {
	if f.own != nil {
		f.own.Advance(time.Second)
	}
}

func notFound(id string) error { return fmt.Errorf("%s: %w", id, beads.ErrNotFound) }

// snapshot returns a copy of r's issue with the fields show derives
// (labels, parent, dependencies) filled from the store. Callers hold f.mu.
func (f *Fake) snapshot(r *record) *beads.Issue {
	is := r.issue
	is.Labels = append([]string(nil), r.issue.Labels...)
	is.Dependencies = nil
	for _, e := range r.deps {
		if isExternalRef(e.to) {
			continue // bd's show omits external targets
		}
		dep := beads.IssueDep{ID: e.to, DependencyType: e.typ}
		if t, ok := f.issues[e.to]; ok {
			dep.Title, dep.Status, dep.Priority, dep.Type = t.issue.Title, t.issue.Status, t.issue.Priority, t.issue.Type
			dep.CloseReason = t.issue.CloseReason
		}
		is.Dependencies = append(is.Dependencies, dep)
		if e.typ == depParentChild {
			is.Parent = e.to
		}
	}
	is.DependencyCount = len(is.Dependencies)
	rev := r.rev
	is.Revision = &rev
	is.Comments = nil
	is.Metadata = append([]byte(nil), r.issue.Metadata...)
	return &is
}

// ordered returns every record in bd list's order: priority first (0 is
// highest), then newest first. Callers hold f.mu.
func (f *Fake) ordered() []*record {
	out := make([]*record, 0, len(f.issues))
	for _, r := range f.issues {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].issue.Priority != out[j].issue.Priority {
			return out[i].issue.Priority < out[j].issue.Priority
		}
		return out[i].seq > out[j].seq
	})
	return out
}

// Show returns the issue, or an error wrapping beads.ErrNotFound. Its
// Dependencies list what it depends on, with dependency_type "blocks" or
// "parent-child", and Parent names its parent. Revision is non-nil and
// changes on every Update.
func (f *Fake) Show(id string) (*beads.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failure("show"); err != nil {
		return nil, err
	}
	r, ok := f.issues[id]
	if !ok {
		return nil, notFound(id)
	}
	return f.snapshot(r), nil
}

// ShowText renders one issue as bd show prints it for a person. The fake has
// no bd to hand the flags to, so it models the plain `bd show <id>` form and
// ignores args; a test of a flag asserts on the argv *Beads records instead.
func (f *Fake) ShowText(id string, args []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failure("show"); err != nil {
		return "", err
	}
	r, ok := f.issues[id]
	if !ok {
		return "", notFound(id)
	}
	is := f.snapshot(r)
	var b strings.Builder
	fmt.Fprintf(&b, "◇ %s · %s   [P%d · %s]\n", is.ID, is.Title, is.Priority, strings.ToUpper(is.Status))
	if is.Description != "" {
		fmt.Fprintf(&b, "\nDESCRIPTION\n\n%s\n", is.Description)
	}
	return b.String(), nil
}

// ShowMultiple returns the issues that exist among ids; missing IDs are left
// out without an error, as bd does.
func (f *Fake) ShowMultiple(ids []string) (map[string]*beads.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]*beads.Issue, len(ids))
	for _, id := range ids {
		if r, ok := f.issues[id]; ok {
			out[id] = f.snapshot(r)
		}
	}
	return out, nil
}

func statusMatches(status, filter string) bool {
	switch filter {
	case "":
		return status != string(beads.StatusClosed)
	case "all":
		return true
	default:
		for _, f := range strings.Split(filter, ",") {
			if status == f {
				return true
			}
		}
		return false
	}
}

// closedAtOrAfter reports whether is was closed at or after t; an issue
// never closed is not.
func closedAtOrAfter(is *beads.Issue, t time.Time) bool {
	at, err := time.Parse(time.RFC3339, is.ClosedAt)
	return err == nil && !at.Before(t.Truncate(time.Second))
}

// createdAtOrAfter reports whether is was created at or after t.
func createdAtOrAfter(is *beads.Issue, t time.Time) bool {
	at, err := time.Parse(time.RFC3339, is.CreatedAt)
	return err == nil && !at.Before(t.Truncate(time.Second))
}

// updatedAtOrAfter reports whether is was updated at or after t. An issue
// whose updated_at cannot be read is not shown to fall inside the window, so
// it is left out, as bd leaves out an issue it cannot date.
func updatedAtOrAfter(is *beads.Issue, t time.Time) bool {
	at, err := time.Parse(time.RFC3339, is.UpdatedAt)
	return err == nil && !at.Before(t.Truncate(time.Second))
}

// notesContain reports whether notes holds sub, case-insensitively, as bd's
// --notes-contains does.
func notesContain(notes, sub string) bool {
	return strings.Contains(strings.ToLower(notes), strings.ToLower(sub))
}

// hasLabels reports whether is carries every one of labels.
func hasLabels(is *beads.Issue, labels []string) bool {
	for _, l := range labels {
		if l != "" && !hasLabel(is, l) {
			return false
		}
	}
	return true
}

// hasAnyLabel reports whether is carries at least one of labels; no label
// named keeps every issue.
func hasAnyLabel(is *beads.Issue, labels []string) bool {
	named := false
	for _, l := range labels {
		if l == "" {
			continue
		}
		named = true
		if hasLabel(is, l) {
			return true
		}
	}
	return !named
}

func hasLabel(is *beads.Issue, label string) bool {
	for _, l := range is.Labels {
		if l == label {
			return true
		}
	}
	return false
}

// List returns the issues matching opts, newest first. Ephemeral selects the
// wisps instead of the issues. Status "" leaves out closed issues and "all"
// keeps them; Type is read as the label "gt:<Type>"; Labels must all be
// present; PriorityAny (the zero value) means any. NotesContains matches a
// note substring case-insensitively; UpdatedAfter keeps issues updated at or
// after it. LabelsAny with Ephemeral is refused, as the real List does. Rig
// is ignored: a Fake is one database. IncludeInfra changes nothing: no fake
// issue has an infrastructure type.
func (f *Fake) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	// The real Beads.List refuses the pair: bd's wisp query has no --label-any.
	if opts.Ephemeral && len(opts.LabelsAny) > 0 {
		return nil, errors.New("beads: LabelsAny is not supported with Ephemeral")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	label := opts.Label
	if label == "" && opts.Type != "" {
		label = "gt:" + opts.Type
	}
	var out []*beads.Issue
	for _, r := range f.ordered() {
		is := f.snapshot(r)
		switch {
		case is.Ephemeral != opts.Ephemeral,
			!statusMatches(is.Status, opts.Status),
			label != "" && !hasLabel(is, label),
			!hasLabels(is, opts.Labels),
			!hasAnyLabel(is, opts.LabelsAny),
			!opts.Priority.Matches(is.Priority),
			opts.Parent != "" && is.Parent != opts.Parent,
			opts.Assignee != "" && is.Assignee != opts.Assignee,
			opts.NoAssignee && is.Assignee != "",
			opts.IssueType != "" && is.Type != opts.IssueType,
			len(opts.IDs) > 0 && !slices.Contains(opts.IDs, is.ID),
			!opts.ClosedAfter.IsZero() && !closedAtOrAfter(is, opts.ClosedAfter),
			!opts.CreatedAfter.IsZero() && !createdAtOrAfter(is, opts.CreatedAfter),
			opts.NotesContains != "" && !notesContain(is.Notes, opts.NotesContains),
			!opts.UpdatedAfter.IsZero() && !updatedAtOrAfter(is, opts.UpdatedAfter):
			continue
		}
		out = append(out, is)
		if opts.Limit > 0 && len(out) == opts.Limit {
			break
		}
	}
	return out, nil
}

// ListByAssignee returns assignee's issues in every status.
func (f *Fake) ListByAssignee(assignee string) ([]*beads.Issue, error) {
	return f.List(beads.ListOptions{Status: "all", Assignee: assignee, Priority: -1})
}

// GetAssignedIssue returns assignee's open issue, else in_progress, else
// hooked; nil, nil when there is none.
func (f *Fake) GetAssignedIssue(assignee string) (*beads.Issue, error) {
	issues, err := f.ListByAssignee(assignee)
	if err != nil {
		return nil, err
	}
	for _, status := range []string{"open", "in_progress", beads.StatusHooked} {
		for _, is := range issues {
			if is.Status == status {
				return is, nil
			}
		}
	}
	return nil, nil
}

func inStatuses(status string, statuses []beads.IssueStatus) bool {
	for _, s := range statuses {
		if s != "" && string(s) == status {
			return true
		}
	}
	return false
}

// ListIssueStatuses returns the issues (not wisps) in any of statuses.
func (f *Fake) ListIssueStatuses(statuses ...beads.IssueStatus) ([]*beads.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*beads.Issue
	for _, r := range f.ordered() {
		if !r.issue.Ephemeral && inStatuses(r.issue.Status, statuses) {
			out = append(out, f.snapshot(r))
		}
	}
	return out, nil
}

// ListAssignedIssueStatuses returns assignee's issues and wisps in any of
// statuses.
func (f *Fake) ListAssignedIssueStatuses(assignee string, statuses ...beads.IssueStatus) ([]*beads.Issue, error) {
	if assignee == "" {
		return nil, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*beads.Issue
	for _, r := range f.ordered() {
		if r.issue.Assignee == assignee && inStatuses(r.issue.Status, statuses) {
			out = append(out, f.snapshot(r))
		}
	}
	return out, nil
}

func dispatchable(is *beads.Issue) bool {
	for _, t := range constants.NonDispatchableBeadTypes {
		if is.Type == t {
			return false
		}
	}
	for _, l := range constants.NonDispatchableBeadLabels {
		if hasLabel(is, l) {
			return false
		}
	}
	return true
}

// blocked reports whether r depends, through "blocks", on an issue that is
// not closed. Callers hold f.mu.
func (f *Fake) blocked(r *record) bool { return len(f.openBlockers(r)) > 0 }

// Ready returns the open issues that nothing open blocks, leaving out the
// town's bookkeeping labels and types (constants.NonDispatchableBead*).
// Parent-child links do not block. Only direct "blocks" dependencies are
// modeled.
func (f *Fake) Ready() ([]*beads.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*beads.Issue
	for _, r := range f.ordered() {
		is := f.snapshot(r)
		if is.Ephemeral || is.Status != string(beads.StatusOpen) || f.blocked(r) || !dispatchable(is) {
			continue
		}
		out = append(out, is)
	}
	return out, nil
}

// ReadyAll is Ready: the fake has no page cap to lift.
func (f *Fake) ReadyAll() ([]*beads.Issue, error) { return f.Ready() }

// ReadyFiltered returns the ready issues matching opts: open, unblocked and
// non-ephemeral, then opts' own exclusions and cap. It applies none of Ready's
// bookkeeping exclusions, because the caller names every filter it wants.
// A positive Limit that cuts the answer returns the page AND *ErrReadyTruncated,
// as bd's capped page does.
func (f *Fake) ReadyFiltered(opts beads.ReadyOptions) ([]*beads.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*beads.Issue
	for _, r := range f.ordered() {
		is := f.snapshot(r)
		if is.Ephemeral || is.Status != string(beads.StatusOpen) || f.blocked(r) {
			continue
		}
		if opts.Unassigned && is.Assignee != "" {
			continue
		}
		if excludedBead(is, opts) {
			continue
		}
		out = append(out, is)
	}
	if opts.Limit > 0 && len(out) > opts.Limit {
		total := len(out)
		return out[:opts.Limit], &beads.ErrReadyTruncated{Found: opts.Limit, Cap: opts.Limit, TrueCount: total}
	}
	return out, nil
}

// excludedBead reports whether opts names the issue's type or one of its
// labels.
func excludedBead(is *beads.Issue, opts beads.ReadyOptions) bool {
	if slices.Contains(opts.ExcludeTypes, is.Type) {
		return true
	}
	for _, l := range opts.ExcludeLabels {
		if hasLabel(is, l) {
			return true
		}
	}
	return false
}

// Children returns the issues and wisps whose parent is parentID.
func (f *Fake) Children(parentID string) ([]*beads.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*beads.Issue
	for _, r := range f.ordered() {
		for _, e := range r.deps {
			if e.typ == depParentChild && e.to == parentID {
				out = append(out, f.snapshot(r))
				break
			}
		}
	}
	return out, nil
}

// ChildrenOf returns Children for each of parentIDs, keyed by parent; a
// parent with no children is absent.
func (f *Fake) ChildrenOf(parentIDs ...string) (map[string][]*beads.Issue, error) {
	out := make(map[string][]*beads.Issue)
	for _, id := range parentIDs {
		kids, err := f.Children(id)
		if err != nil {
			return nil, err
		}
		if len(kids) > 0 {
			out[id] = kids
		}
	}
	return out, nil
}

// Comments returns an issue's comments, oldest first, or an error for a
// missing issue.
func (f *Fake) Comments(id string) ([]beads.Comment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.issues[id]
	if !ok {
		return nil, notFound(id)
	}
	return append([]beads.Comment(nil), r.comments...), nil
}

// Create creates an issue. IDs are "<prefix>-f<n>", a child's is
// "<parent>.<n>" and a wisp's "<prefix>-wisp-<n>". Priority -1 means bd's
// default, 2. A flag-like title is refused with beads.ErrFlagTitle, as
// *beads.Beads refuses it.
func (f *Fake) Create(opts beads.CreateOptions) (*beads.Issue, error) {
	if beads.IsFlagLikeTitle(opts.Title) {
		return nil, fmt.Errorf("refusing to create bead: %w (got %q)", beads.ErrFlagTitle, opts.Title)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tick()
	f.seq++
	id := fmt.Sprintf("%s-f%d", f.prefix, f.seq)
	if opts.ID != "" {
		if _, taken := f.issues[opts.ID]; taken {
			return nil, fmt.Errorf("issue %s already exists", opts.ID)
		}
		id = opts.ID
	}
	var deps []edge
	if opts.Parent != "" {
		p, ok := f.issues[opts.Parent]
		if !ok {
			return nil, notFound(opts.Parent)
		}
		p.children++
		id = fmt.Sprintf("%s.%d", opts.Parent, p.children)
		deps = append(deps, edge{to: opts.Parent, typ: depParentChild})
	}
	if opts.Ephemeral && opts.Parent == "" {
		id = fmt.Sprintf("%s-wisp-%d", f.prefix, f.seq)
	}
	labels := opts.Labels
	switch {
	case len(labels) > 0:
	case opts.Label != "":
		labels = []string{opts.Label}
	case opts.Type != "":
		labels = []string{"gt:" + opts.Type}
	}
	priority := opts.Priority
	if priority < 0 {
		priority = 2
	}
	actor := opts.Actor
	if actor == "" {
		actor = f.actor
	}
	now := f.now()
	r := &record{
		seq:  f.seq,
		rev:  1,
		deps: deps,
		issue: beads.Issue{
			ID:                 id,
			Title:              opts.Title,
			Description:        opts.Description,
			AcceptanceCriteria: opts.Acceptance,
			Status:             string(beads.StatusOpen),
			Priority:           priority,
			Assignee:           opts.Assignee,
			Type:               "task",
			CreatedAt:          now,
			CreatedBy:          actor,
			UpdatedAt:          now,
			Labels:             sortedSet(labels),
			Ephemeral:          opts.Ephemeral,
		},
	}
	if opts.EventKind != "" {
		r.issue.Type, r.issue.EventKind, r.issue.Payload = "event", opts.EventKind, opts.EventPayload
	}
	f.issues[id] = r
	f.journalWrite("create", id)
	return f.snapshot(r), nil
}

func sortedSet(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// openChildren counts id's children that are not closed. Callers hold f.mu.
func (f *Fake) openChildren(id string) int {
	n := 0
	for _, r := range f.issues {
		for _, e := range r.deps {
			if e.typ == depParentChild && e.to == id && r.issue.Status != string(beads.StatusClosed) {
				n++
			}
		}
	}
	return n
}

// errClaimHeld is bd's refusal to reassign another actor's live claim.
func errClaimHeld(id, holder string) error {
	return fmt.Errorf("cannot reassign %s: held by %q (in_progress); pass --force only if their claim is abandoned", id, holder)
}

// errNotActors is bd's refusal to close an issue assigned to someone else.
func errNotActors(id, assignee, actor string) error {
	return fmt.Errorf("cannot close %s: assignee is %q, actor is %q; reclaim or use --force to override", id, assignee, actor)
}

// errBlocked is bd's refusal to close an issue an open issue blocks.
func errBlocked(id string, by []string) error {
	return fmt.Errorf("cannot close blocked issue: %s is blocked by %v (use --force to override)", id, by)
}

// errPinned is bd's refusal to close a pinned issue, whoever holds it. The
// pin is a close fence, as an assignee other than the actor is: an update to
// status closed passes it.
func errPinned(id string) error {
	return fmt.Errorf("cannot modify pinned issue %s (use --force to override)", id)
}

// openBlockers lists the issues r depends on ("blocks") that are not
// closed. Callers hold f.mu.
func (f *Fake) openBlockers(r *record) []string {
	var out []string
	for _, e := range r.deps {
		if t, ok := f.issues[e.to]; ok && e.typ == depBlocks && t.issue.Status != string(beads.StatusClosed) {
			out = append(out, e.to)
		}
	}
	return out
}

// updateCloseRefusal is why bd would refuse to move r to closed through an
// update without --force: open children or an open blocker. Callers hold
// f.mu.
func (f *Fake) updateCloseRefusal(r *record) error {
	id := r.issue.ID
	if n := f.openChildren(id); n > 0 {
		return errOpenChildren(id, n)
	}
	if by := f.openBlockers(r); len(by) > 0 {
		return errBlocked(id, by)
	}
	return nil
}

// closeRefusal is why bd would refuse to close r without --force: an update's
// refusals, a pin, or an assignee other than the actor. Callers hold f.mu.
func (f *Fake) closeRefusal(r *record) error {
	id := r.issue.ID
	if err := f.updateCloseRefusal(r); err != nil {
		return err
	}
	if r.issue.Status == string(beads.StatusPinned) {
		return errPinned(id)
	}
	if a := r.issue.Assignee; a != "" && a != f.actor {
		return errNotActors(id, a, f.actor)
	}
	return nil
}

// errOpenChildren is bd's refusal to close a parent with open children.
func errOpenChildren(id string, n int) error {
	return fmt.Errorf("cannot close %s: %d open child issue(s); close children first or use --force to override", id, n)
}

// setStatus moves r to status, stamping or clearing the close fields as bd
// does. reason is recorded as given: bd close defaults it to "Closed", an
// update to status closed leaves it empty. Callers hold f.mu.
func (f *Fake) setStatus(r *record, status, reason string) {
	r.issue.Status = status
	if status == string(beads.StatusClosed) {
		r.issue.ClosedAt = f.now()
		r.issue.CloseReason = reason
		return
	}
	r.issue.ClosedAt = ""
	r.issue.CloseReason = ""
}

// applyMetadata returns raw with the metadata edits applied, as the tracker
// stores them: a key set takes a string value, a key unset is removed, and
// every other key keeps its raw JSON value, so a number another writer stored
// reads back unchanged. nil when no key is left.
func applyMetadata(raw json.RawMessage, set, unset []string) (json.RawMessage, error) {
	edits, unsets, err := beads.MetadataEdits(set, unset)
	if err != nil {
		return nil, err
	}
	if len(edits) == 0 && len(unsets) == 0 {
		return raw, nil
	}
	var fields map[string]json.RawMessage
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, fmt.Errorf("metadata is not a JSON object: %w", err)
		}
	}
	m := make(map[string]any, len(fields)+len(edits))
	for k, v := range fields {
		m[k] = v
	}
	for k, v := range edits {
		m[k] = v
	}
	for _, k := range unsets {
		delete(m, k)
	}
	if len(m) == 0 {
		return nil, nil
	}
	return json.Marshal(m)
}

// Update applies opts. Like bd it refuses, unless opts.Force, to reassign an
// in_progress issue another assignee holds, and to close an issue that has
// open children or an open blocker. (Close's assignee refusal does not apply
// to an update.) SetLabels replaces the labels; otherwise AddLabels and
// RemoveLabels apply. Persistent promotes a wisp to a regular issue. A stale
// IfAcceptance, IfStatus, IfAssignee or IfRevision guard wraps
// beads.ErrGuardNotHeld and writes nothing; a successful Update changes the
// revision Show reports.
func (f *Fake) Update(id string, opts beads.UpdateOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.issues[id]
	if !ok {
		return notFound(id)
	}
	meta, err := applyMetadata(r.issue.Metadata, opts.SetMetadata, opts.UnsetMetadata)
	if err != nil {
		return fmt.Errorf("update %s: %w", id, err)
	}
	if err := beads.CheckAcceptanceGuard(opts); err != nil {
		return fmt.Errorf("update %s: %w", id, err)
	}
	if opts.IfAcceptance != "" && acceptanceDigest(r.issue.AcceptanceCriteria) != opts.IfAcceptance {
		return fmt.Errorf("update %s: acceptance criteria changed since they were read: %w", id, beads.ErrGuardNotHeld)
	}
	if opts.IfStatus != "" && r.issue.Status != opts.IfStatus {
		return fmt.Errorf("update %s: status is %s, not %s: %w", id, r.issue.Status, opts.IfStatus, beads.ErrGuardNotHeld)
	}
	if opts.IfAssignee != nil && r.issue.Assignee != *opts.IfAssignee {
		return fmt.Errorf("update %s: assignee is %q, not %q: %w", id, r.issue.Assignee, *opts.IfAssignee, beads.ErrGuardNotHeld)
	}
	if opts.IfRevision != nil && r.rev != *opts.IfRevision {
		return fmt.Errorf("update %s: revision is %d, not %d: %w", id, r.rev, *opts.IfRevision, beads.ErrGuardNotHeld)
	}
	f.tick()
	if !opts.Force {
		if opts.Assignee != nil && r.issue.Status == string(beads.StatusInProgress) &&
			r.issue.Assignee != "" && r.issue.Assignee != *opts.Assignee {
			return errClaimHeld(id, r.issue.Assignee)
		}
		if opts.Status != nil && *opts.Status == string(beads.StatusClosed) {
			if err := f.updateCloseRefusal(r); err != nil {
				return err
			}
		}
	}
	is := &r.issue
	if opts.Title != nil {
		is.Title = *opts.Title
	}
	if opts.Status != nil {
		f.setStatus(r, *opts.Status, "")
	}
	if opts.Priority != nil {
		is.Priority = *opts.Priority
	}
	if opts.Description != nil {
		is.Description = *opts.Description
	}
	if opts.Assignee != nil {
		is.Assignee = *opts.Assignee
	}
	if opts.Acceptance != nil {
		is.AcceptanceCriteria = *opts.Acceptance
	}
	is.Metadata = meta
	if opts.Notes != nil {
		is.Notes = *opts.Notes
	}
	if opts.AppendNotes != "" {
		if is.Notes != "" {
			is.Notes += "\n"
		}
		is.Notes += opts.AppendNotes
	}
	if opts.Persistent {
		is.Ephemeral = false
	}
	switch {
	case len(opts.SetLabels) > 0:
		is.Labels = sortedSet(opts.SetLabels)
	default:
		labels := append([]string(nil), is.Labels...)
		labels = append(labels, opts.AddLabels...)
		var kept []string
		for _, l := range labels {
			drop := false
			for _, rm := range opts.RemoveLabels {
				if l == rm {
					drop = true
				}
			}
			if !drop {
				kept = append(kept, l)
			}
		}
		is.Labels = sortedSet(kept)
	}
	is.UpdatedAt = f.now()
	r.rev++
	f.journalWrite("update", id)
	return nil
}

func (f *Fake) close(reason string, force bool, ids []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tick()
	if reason == "" {
		reason = defaultCloseReason
	}
	// A missing id no longer fails the whole batch: the batch closes every
	// id that resolves and reports the ids it could not, as bd does since
	// be-sut. A batch of nothing but missing ids still answers not-found, so
	// a caller naming a gone id never reads the answer as a clean close.
	var firstRefusal error
	var missing, refused, closed []string
	for _, id := range ids {
		r, ok := f.issues[id]
		if !ok {
			missing = append(missing, id)
			continue
		}
		if !force {
			if err := f.closeRefusal(r); err != nil {
				if firstRefusal == nil {
					firstRefusal = err
				}
				refused = append(refused, id)
				continue
			}
		}
		f.setStatus(r, string(beads.StatusClosed), reason)
		r.issue.UpdatedAt = f.now()
		closed = append(closed, id)
		f.journalWrite("close", id)
	}
	notClosed := append(append([]string(nil), missing...), refused...)
	switch {
	case len(notClosed) == 0:
		return nil
	case len(closed) == 0:
		if len(missing) > 0 && len(refused) == 0 {
			return notFound(strings.Join(missing, ", "))
		}
		return firstRefusal
	}
	// Some ids closed and some did not: bd exits partial, keeping each
	// failure's own kind in the error. The batch's cause is the one kind
	// every failure shares, as *beads.Beads derives it from bd's envelope.
	pe := &beads.PartialCloseError{Closed: closed, NotClosed: notClosed}
	switch {
	case len(refused) == 0:
		pe.Err = beads.ErrNotFound
	case len(missing) == 0:
		pe.Err = beads.ErrCloseRefused
	default:
		pe.Err = firstRefusal
	}
	return pe
}

// Close closes ids with bd's default reason, "Closed". An issue with open
// children or an open blocker, pinned, or assigned to someone other than the
// actor, is refused: skipped, the rest closing, and reported in a
// *beads.PartialCloseError (the first refusal when every issue is refused).
// An id that is not there is reported the same way and the rest still close,
// as bd does since be-sut; a batch of nothing but missing ids is not-found.
func (f *Fake) Close(ids ...string) error { return f.close("", false, ids) }

// CloseWithReason closes ids recording reason, with Close's refusals.
func (f *Fake) CloseWithReason(reason string, ids ...string) error {
	return f.close(reason, false, ids)
}

// ForceCloseWithReason closes ids recording reason, past Close's refusals.
func (f *Fake) ForceCloseWithReason(reason string, ids ...string) error {
	return f.close(reason, true, ids)
}

// DeleteIssues removes the issues from the database, with their comments and
// their dependency links in both directions, as bd delete --force does. No
// ids is a no-op; an id that is not there fails the whole batch, naming it,
// before anything is removed.
func (f *Fake) DeleteIssues(ids ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(ids) == 0 {
		return nil
	}
	var missing []string
	for _, id := range ids {
		if _, ok := f.issues[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("issues not found: %s", strings.Join(missing, ", "))
	}
	f.tick()
	gone := make(map[string]bool, len(ids))
	for _, id := range ids {
		gone[id] = true
		delete(f.issues, id)
	}
	for _, r := range f.issues {
		var kept []edge
		for _, e := range r.deps {
			if !gone[e.to] {
				kept = append(kept, e)
			}
		}
		r.deps = kept
	}
	return nil
}

// Release returns an issue to open and clears its assignee. Like bd it does
// not force: an in_progress issue another assignee holds is refused, and only
// the Fake's own claim is released.
func (f *Fake) Release(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.issues[id]
	if !ok {
		return notFound(id)
	}
	f.tick()
	if r.issue.Status == string(beads.StatusInProgress) && r.issue.Assignee != "" && r.issue.Assignee != f.actor {
		return errClaimHeld(id, r.issue.Assignee)
	}
	f.setStatus(r, string(beads.StatusOpen), "")
	r.issue.Assignee = ""
	r.issue.UpdatedAt = f.now()
	f.journalWrite("update", id)
	return nil
}

// AppendNotes appends note to the issue's notes, after a newline when
// there are notes already, as bd update --append-notes does. An empty note
// is a no-op, as on *beads.Beads, which sends bd nothing for it.
func (f *Fake) AppendNotes(id, note string) error {
	if note == "" {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.issues[id]
	if !ok {
		return notFound(id)
	}
	f.tick()
	if r.issue.Notes != "" {
		r.issue.Notes += "\n"
	}
	r.issue.Notes += note
	r.issue.UpdatedAt = f.now()
	f.journalWrite("update", id)
	return nil
}

// ReleaseIfAssignee is TransferIfAssignee to open with no assignee.
func (f *Fake) ReleaseIfAssignee(id, expected string) (bool, error) {
	return f.TransferIfAssignee(id, expected, string(beads.StatusOpen), "")
}

// TransferIfAssignee sets status and assignee only while expected is the
// assignee (an empty expected means unassigned), and reports false with no
// error, writing nothing, when it is not. The guard stands in for the claim
// fence: an in_progress claim moves when its holder is the one expected. A
// transfer to closed is refused, as an update to closed is, for an issue
// with an open child or blocker.
func (f *Fake) TransferIfAssignee(id, expected, status, assignee string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.issues[id]
	if !ok {
		return false, notFound(id)
	}
	if r.issue.Assignee != expected {
		return false, nil
	}
	if status == string(beads.StatusClosed) {
		if err := f.updateCloseRefusal(r); err != nil {
			return false, err
		}
	}
	f.tick()
	f.setStatus(r, status, "")
	r.issue.Assignee = assignee
	r.issue.UpdatedAt = f.now()
	f.journalWrite("update", id)
	return true, nil
}

// AddComment appends a comment authored by the fake's actor.
func (f *Fake) AddComment(id, text string) error {
	return f.AddCommentAs(id, f.actor, text)
}

// AddCommentAs appends a comment recorded as written by author.
func (f *Fake) AddCommentAs(id, author, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.issues[id]
	if !ok {
		return notFound(id)
	}
	f.tick()
	r.comments = append(r.comments, beads.Comment{
		ID:        fmt.Sprintf("c%d", len(r.comments)+1),
		IssueID:   id,
		Author:    author,
		Text:      text,
		CreatedAt: f.now(),
	})
	f.journalWrite("comment", id)
	return nil
}

// AddDependency makes issue depend on dependsOn ("blocks"). Both must exist;
// adding an existing dependency again is a no-op.
func (f *Fake) AddDependency(issue, dependsOn string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.issues[issue]
	if !ok {
		return notFound(issue)
	}
	if _, ok := f.issues[dependsOn]; !ok {
		return notFound(dependsOn)
	}
	for _, e := range r.deps {
		if e.to == dependsOn {
			return nil
		}
	}
	r.deps = append(r.deps, edge{to: dependsOn, typ: depBlocks})
	return nil
}

// AddTypedDependency makes issue depend on dependsOn with relation depType.
// issue must exist; dependsOn must too unless it is an external:<rig>:<id>
// reference, which bd records without resolving. Adding the same edge again
// is a no-op.
func (f *Fake) AddTypedDependency(issue, dependsOn, depType string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.issues[issue]
	if !ok {
		return notFound(issue)
	}
	if _, ok := f.issues[dependsOn]; !ok && !isExternalRef(dependsOn) {
		return notFound(dependsOn)
	}
	for _, e := range r.deps {
		if e.to == dependsOn && e.typ == depType {
			return nil
		}
	}
	r.deps = append(r.deps, edge{to: dependsOn, typ: depType})
	return nil
}

// DepList returns the issues id depends on with relation depType ("" for
// any), each with its relation in DependencyType, in the order the edges
// were added. External targets are left out, as bd's join leaves them out.
func (f *Fake) DepList(id, depType string) ([]beads.IssueDep, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.issues[id]
	if !ok {
		return nil, notFound(id)
	}
	var out []beads.IssueDep
	for _, d := range f.snapshot(r).Dependencies {
		if depType == "" || d.DependencyType == depType {
			out = append(out, d)
		}
	}
	return out, nil
}

// DepListUp returns the issues that depend on id with relation depType ("" for
// any), each with its relation in DependencyType, in creation order. The fake
// keys durable issues and wisps alike in one table, so an ephemeral dependent
// needs no special path. A dependent whose edge names id as
// external:<rig>:<id> is listed too, once, at its relation (the plain edge's
// when it holds both), as the tracker lists it.
func (f *Fake) DepListUp(id, depType string) ([]beads.IssueDep, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.issues[id]; !ok {
		return nil, notFound(id)
	}
	records := make([]*record, 0, len(f.issues))
	for _, r := range f.issues {
		records = append(records, r)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].seq < records[j].seq })
	var out []beads.IssueDep
	for _, r := range records {
		for _, e := range upEdges(r.deps, id) {
			if depType != "" && e.typ != depType {
				continue
			}
			out = append(out, beads.IssueDep{
				ID:             r.issue.ID,
				Title:          r.issue.Title,
				Status:         r.issue.Status,
				Priority:       r.issue.Priority,
				Type:           r.issue.Type,
				DependencyType: e.typ,
			})
		}
	}
	return out, nil
}

// upEdges returns the edges of a dependent that name id: its plain edges when
// it has any, otherwise one external:<rig>:<id> edge naming id. The choice is
// made before any relation filter, so a dependent holding both kinds is listed
// once, at the plain relation, as the tracker lists it.
func upEdges(deps []edge, id string) []edge {
	var plain, external []edge
	for _, e := range deps {
		switch {
		case e.to == id:
			plain = append(plain, e)
		case externalNames(e.to, id):
			external = append(external, e)
		}
	}
	if len(plain) > 0 {
		return plain
	}
	if len(external) > 0 {
		return external[:1]
	}
	return nil
}

// externalNames reports whether ref is external:<rig>:<id> naming id, the rule
// stated on the tracker contract case depsExternalDependents.
func externalNames(ref, id string) bool {
	return isExternalRef(ref) && strings.Count(ref, ":") >= 2 && ref[strings.LastIndex(ref, ":")+1:] == id
}

// isExternalRef reports whether id is a cross-database reference
// (external:<rig>:<id>), which bd stores but show does not list.
func isExternalRef(id string) bool { return strings.HasPrefix(id, "external:") }

// RemoveDependency removes the dependency of issue on dependsOn.
func (f *Fake) RemoveDependency(issue, dependsOn string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.issues[issue]
	if !ok {
		return notFound(issue)
	}
	kept := r.deps[:0]
	for _, e := range r.deps {
		if e.to != dependsOn {
			kept = append(kept, e)
		}
	}
	r.deps = kept
	return nil
}

// GateCheck reports nothing: the fake models no gates, so no type has one to
// resolve.
func (f *Fake) GateCheck(types ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failure("GateCheck"); err != nil {
		return "", err
	}
	return "", nil
}

// Seed stores issues exactly as given, IDs included, replacing any issue
// with the same ID. It sets up a test's starting state (an issue with a
// fixed ID, such as a rig identity bead) and is not a bd operation: labels,
// status and timestamps are taken as they are, and no dependencies are
// recorded.
func (f *Fake) Seed(issues ...beads.Issue) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, is := range issues {
		f.seq++
		is.Labels = sortedSet(is.Labels)
		if is.Status == "" {
			is.Status = string(beads.StatusOpen)
		}
		f.issues[is.ID] = &record{seq: f.seq, rev: 1, issue: is}
	}
}
