package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/steveyegge/gastown/tracker/api"
)

// builtinStatuses are the statuses every database has; others come from
// tracker.custom_statuses.
var builtinStatuses = []string{"open", "in_progress", "blocked", "closed", "deferred", "hooked", "pinned"}

func isBuiltinStatus(s string) bool { return slices.Contains(builtinStatuses, s) }

// appendNote adds line to notes on a new line, leaving notes alone when line
// is empty and not doubling a trailing newline.
func appendNote(notes, line string) string {
	if line == "" {
		return notes
	}
	if notes == "" {
		return line
	}
	return strings.TrimRight(notes, "\n") + "\n" + line
}

// notesChange is what a patch's notes fields do over cur: changed false writes
// nothing and emits no event. old, new and comment are the updated event's.
type notesChange struct {
	changed  bool
	notes    string
	old, new *string
	comment  string
}

// notesPatchConflict refuses a patch that sets both notes fields.
func notesPatchConflict(patch api.UpdatePatch) error {
	if patch.Notes != nil && patch.AppendNotes != "" {
		return api.Invalid("notes and append_notes cannot both be set")
	}
	return nil
}

// planNotes decides what patch does to notes over cur. Notes replaces the
// whole field; an equal value is no change, and a change's event carries the
// whole previous and new notes. AppendNotes adds a line and its event carries
// the line, so replay appends it (bd update --append-notes). Both fields
// together is api.Invalid.
func planNotes(cur string, patch api.UpdatePatch) (notesChange, error) {
	if err := notesPatchConflict(patch); err != nil {
		return notesChange{}, err
	}
	switch {
	case patch.Notes != nil:
		if *patch.Notes == cur {
			return notesChange{}, nil
		}
		old := cur
		return notesChange{changed: true, notes: *patch.Notes, old: &old, new: patch.Notes, comment: "notes_replaced"}, nil
	case patch.AppendNotes != "":
		line := patch.AppendNotes
		return notesChange{changed: true, notes: appendNote(cur, line), new: &line, comment: "notes"}, nil
	}
	return notesChange{}, nil
}

// current is the state of an issue a write reads under its row lock.
type current struct {
	title, description, acceptance, notes, status, assignee string
	priority                                                int
	ephemeral                                               bool
	startedAt                                               *time.Time
	deferUntil                                              *time.Time
	metadata                                                map[string]json.RawMessage
	revision                                                int64
}

func lockIssue(ctx context.Context, tx pgx.Tx, id string) (current, error) {
	var c current
	var meta []byte
	err := tx.QueryRow(ctx, `SELECT title, description, acceptance_criteria, notes, status, assignee, priority, ephemeral, started_at, defer_until, metadata, revision
FROM tracker.issues WHERE id = $1 FOR UPDATE`, id).Scan(&c.title, &c.description, &c.acceptance, &c.notes, &c.status, &c.assignee, &c.priority, &c.ephemeral, &c.startedAt, &c.deferUntil, &meta, &c.revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, api.NotFound(id)
	}
	if err != nil {
		return c, fmt.Errorf("store: lock %s: %w", id, err)
	}
	c.metadata, err = parseMetadata(meta)
	return c, err
}

// parseMetadata reads a stored metadata column; a non-object is an error.
func parseMetadata(b []byte) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("store: metadata is not an object: %w", err)
	}
	return m, nil
}

func validateStatus(ctx context.Context, tx pgx.Tx, status string) error {
	if isBuiltinStatus(status) {
		return nil
	}
	var ok bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM tracker.custom_statuses WHERE name = $1)", status).Scan(&ok); err != nil {
		return fmt.Errorf("store: check status: %w", err)
	}
	if !ok {
		return api.Invalid("unknown status %q", status)
	}
	return nil
}

// validatePatch refuses a patch the store cannot apply, whatever the issue;
// callers check it before writing anything.
func validatePatch(patch api.UpdatePatch) error {
	if patch.Title != nil && strings.TrimSpace(*patch.Title) == "" {
		return api.Invalid("title cannot be empty")
	}
	if err := notesPatchConflict(patch); err != nil {
		return err
	}
	for _, k := range slices.Concat(slices.Collect(maps.Keys(patch.SetMetadata)), patch.UnsetMetadata) {
		if k == "" {
			return api.Invalid("metadata key cannot be empty")
		}
	}
	for _, k := range patch.UnsetMetadata {
		if _, both := patch.SetMetadata[k]; both {
			return api.Invalid("metadata key %q is both set and unset", k)
		}
	}
	return nil
}

// UpdateIssue applies patch to one issue in a transaction while g holds. The
// guards compare the assignee and status under the row lock, so two callers
// racing to claim an issue cannot both win. Changing the assignee of an issue
// another actor holds is refused, whatever its status, unless the token is
// admin-scope (the daemon's dead-holder recovery).
func (p *Postgres) UpdateIssue(ctx context.Context, id string, patch api.UpdatePatch, g api.Guard) error {
	if err := validatePatch(patch); err != nil {
		return err
	}
	if patch.Actor == "" {
		patch.Actor = api.ActorFrom(ctx)
	}
	return p.inTx(ctx, func(tx pgx.Tx) error { return updateInTx(ctx, tx, id, patch, g) })
}

// mayReassign reports whether a write may set the assignee to next (nil when
// the patch does not reassign) over holder, the issue's current assignee, as
// actor. Only the holder reassigns an issue, or a scope that may act for others
// (a proxy or admin: the daemon recovers a dead holder's bead; landing and sling
// reassign too). An unheld issue and an unchanged assignee are always allowed. A
// guard does not make the caller the holder, since the caller writes it, so it
// does not bypass this check.
func mayReassign(next *string, holder, actor string, scope api.Scope) bool {
	if next == nil || *next == holder || holder == "" || holder == actor {
		return true
	}
	return scope.MayActForOthers()
}

// mayRewriteDescription reports whether a write may set the description to
// next (nil when the patch leaves it alone) over current, as actor with scope.
// A seat-scope actor must be a crew address: exactly three non-empty segments
// whose middle segment is "crew". An empty scope is not restricted.
func mayRewriteDescription(next *string, current, actor string, scope api.Scope) bool {
	if next == nil || *next == current || scope != api.ScopeSeat {
		return true
	}
	return isCrew(actor)
}

// isCrew reports whether actor is a crew address: exactly three non-empty segments whose middle is "crew".
func isCrew(actor string) bool {
	parts := strings.Split(actor, "/")
	return len(parts) == 3 && parts[0] != "" && parts[1] == "crew" && parts[2] != ""
}

// descriptionAcceptance is the body under description's first "Acceptance"
// heading ("## Acceptance" exact wins), up to the next "## " heading. Headings
// inside a fenced code block are body text, as gt's acceptanceSection reads
// them. A tick on a blank field writes it into the field (internal/cmd/bead.go).
func descriptionAcceptance(desc string) string {
	lines := strings.Split(desc, "\n")
	fence, fenced := "", make([]bool, len(lines))
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if fence != "" {
			fenced[i] = true
			if m := fenceMarker(t); m != "" && strings.HasPrefix(m, fence) {
				fence = ""
			}
		} else if m := fenceMarker(t); m != "" {
			fenced[i], fence = true, m
		}
	}
	start := -1
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if fenced[i] || !strings.HasPrefix(t, "## ") {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(t[3:]))
		if k == "acceptance" {
			start = i
			break
		}
		if start < 0 && strings.HasPrefix(k, "acceptance") {
			start = i
		}
	}
	if start < 0 {
		return ""
	}
	end := start + 1
	for end < len(lines) && (fenced[end] || !strings.HasPrefix(strings.TrimSpace(lines[end]), "## ")) {
		end++
	}
	return strings.TrimSpace(strings.Join(lines[start+1:end], "\n"))
}

// fenceMarker is the fence marker at the start of trimmed line t: three or more
// backticks or tildes, or "" (a later backtick makes it inline code).
func fenceMarker(t string) string {
	for _, c := range []string{"`", "~"} {
		n := len(t) - len(strings.TrimLeft(t, c))
		if n >= 3 && (c == "~" || !strings.Contains(t[n:], "`")) {
			return t[:n]
		}
	}
	return ""
}

// acceptanceBoxRe matches a checkbox mark in acceptance criteria.
var acceptanceBoxRe = regexp.MustCompile(`\[[ xX]\]`)

// tickedAcceptance reports whether next is current with only unchecked boxes ticked: equal trimmed and with every checkbox mark blanked, and no checked mark became unchecked.
func tickedAcceptance(next, current string) bool {
	cur, nxt := strings.TrimSpace(current), strings.TrimSpace(next)
	if acceptanceBoxRe.ReplaceAllString(cur, "[ ]") != acceptanceBoxRe.ReplaceAllString(nxt, "[ ]") {
		return false
	}
	curMarks, nxtMarks := acceptanceBoxRe.FindAllString(cur, -1), acceptanceBoxRe.FindAllString(nxt, -1)
	for i, m := range curMarks {
		if m != "[ ]" && nxtMarks[i] == "[ ]" {
			return false
		}
	}
	return true
}

// mayTickAcceptance reports whether a write may set acceptance to next (nil when absent) over current, as actor with scope. A seat actor that is not crew may only tick boxes; an empty current criteria refuses the change.
func mayTickAcceptance(next *string, current, actor string, scope api.Scope) bool {
	if next == nil || *next == current || scope != api.ScopeSeat || isCrew(actor) {
		return true
	}
	return strings.TrimSpace(current) != "" && tickedAcceptance(*next, current)
}

// acceptanceGuard refuses a write whose if_acceptance digest is not the digest
// of the acceptance text the row now holds, so a caller that read the criteria
// before they were amended writes nothing. A nil digest is no guard.
func acceptanceGuard(id string, ifAcceptance *string, current string) error {
	if ifAcceptance == nil || api.AcceptanceDigest(current) == *ifAcceptance {
		return nil
	}
	return api.GuardFailed(fmt.Sprintf("%s acceptance criteria changed since they were read", id))
}

// revisionGuard refuses a write whose if_revision is not the revision the row
// carries now, so a write from a caller that read the issue earlier changes
// nothing. A nil guard is no guard and 0 is a value to compare, not "none".
func revisionGuard(id string, ifRevision *int64, current int64) error {
	if ifRevision == nil || *ifRevision == current {
		return nil
	}
	return api.GuardFailed(fmt.Sprintf("%s is at revision %d, not the guarded %d", id, current, *ifRevision))
}

func updateInTx(ctx context.Context, tx pgx.Tx, id string, patch api.UpdatePatch, g api.Guard) error {
	cur, err := lockIssue(ctx, tx, id)
	if err != nil {
		return err
	}
	if g.IfAssignee != nil && cur.assignee != *g.IfAssignee {
		return api.GuardFailed(fmt.Sprintf("%s is assigned to %q, not %q", id, cur.assignee, *g.IfAssignee))
	}
	if g.IfStatus != nil && cur.status != *g.IfStatus {
		return api.GuardFailed(fmt.Sprintf("%s has status %q, not %q", id, cur.status, *g.IfStatus))
	}
	if err := errors.Join(revisionGuard(id, g.IfRevision, cur.revision), acceptanceGuard(id, g.IfAcceptance, cur.acceptance)); err != nil {
		return err
	}
	if !mayReassign(patch.Assignee, cur.assignee, patch.Actor, api.ScopeFrom(ctx)) {
		return api.GuardFailed(fmt.Sprintf("%s is held by %q; only the holder can reassign it", id, cur.assignee))
	}
	if !mayRewriteDescription(patch.Description, cur.description, api.ActorFrom(ctx), api.ScopeFrom(ctx)) {
		return api.GuardFailed(fmt.Sprintf("%s: this actor may not change a description", id))
	}
	if patch.Acceptance != nil && *patch.Acceptance != cur.acceptance {
		criteria := cur.acceptance
		if strings.TrimSpace(criteria) == "" {
			criteria = descriptionAcceptance(cur.description)
		}
		actor := api.ActorFrom(ctx)
		if !mayTickAcceptance(patch.Acceptance, criteria, actor, api.ScopeFrom(ctx)) {
			return api.GuardFailed(fmt.Sprintf("%s: actor %q may only tick acceptance boxes; run gt escalate to change the criteria", id, actor))
		}
	}

	var sets []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	type ev struct {
		op       string
		old, new *string
		comment  *string
	}
	var events []ev
	str := func(s string) *string { return &s }
	closing := false

	if patch.Title != nil && *patch.Title != cur.title {
		sets = append(sets, "title = "+arg(*patch.Title))
		events = append(events, ev{op: "updated", old: str(cur.title), new: patch.Title, comment: str("title")})
	}
	if patch.Priority != nil && *patch.Priority != cur.priority {
		sets = append(sets, "priority = "+arg(*patch.Priority))
		events = append(events, ev{op: "updated", old: str(strconv.Itoa(cur.priority)), new: str(strconv.Itoa(*patch.Priority)), comment: str("priority")})
	}
	// The whole-text fields carry their new value, so an events feed can replay
	// them onto a Dolt rig that flipped back (gt tracker replay).
	if patch.Description != nil && *patch.Description != cur.description {
		sets = append(sets, "description = "+arg(*patch.Description))
		events = append(events, ev{op: "updated", old: str(cur.description), new: patch.Description, comment: str("description")})
	}
	if patch.Acceptance != nil && *patch.Acceptance != cur.acceptance {
		sets = append(sets, "acceptance_criteria = "+arg(*patch.Acceptance))
		events = append(events, ev{op: "updated", old: str(cur.acceptance), new: patch.Acceptance, comment: str("acceptance_criteria")})
	}
	if patch.Assignee != nil && *patch.Assignee != cur.assignee {
		sets = append(sets, "assignee = "+arg(*patch.Assignee))
		events = append(events, ev{op: "updated", old: str(cur.assignee), new: patch.Assignee, comment: str("assignee")})
	}
	plan, err := planNotes(cur.notes, patch)
	if err != nil {
		return err
	}
	if plan.changed {
		sets = append(sets, "notes = "+arg(plan.notes))
		events = append(events, ev{op: "updated", old: plan.old, new: plan.new, comment: str(plan.comment)})
	}
	if patch.DeferUntil != nil {
		if patch.DeferUntil.IsZero() {
			sets = append(sets, "defer_until = NULL")
		} else {
			sets = append(sets, "defer_until = "+arg(*patch.DeferUntil))
		}
		oldValue, newValue := deferUntilValues(cur.deferUntil, patch.DeferUntil)
		events = append(events, ev{op: "updated", old: oldValue, new: newValue, comment: str("defer_until")})
	}
	if patch.Persistent && cur.ephemeral {
		sets = append(sets, "ephemeral = false")
		events = append(events, ev{op: "updated", comment: str("promoted to persistent")})
	}
	if patch.Status != nil && *patch.Status != cur.status {
		ns := *patch.Status
		if err := validateStatus(ctx, tx, ns); err != nil {
			return err
		}
		switch {
		case ns == "closed":
			closing = true
		case cur.status == "closed":
			sets = append(sets, "status = "+arg(ns), "closed_at = NULL", "close_reason = ''")
			events = append(events, ev{op: "reopened", old: str(cur.status), new: str(ns)})
		default:
			sets = append(sets, "status = "+arg(ns))
			events = append(events, ev{op: "status_changed", old: str(cur.status), new: str(ns)})
		}
		if ns == "in_progress" && cur.startedAt == nil {
			sets = append(sets, "started_at = now()")
		}
	}
	if keys := metadataChanges(cur.metadata, patch); len(keys) > 0 {
		obj, err := metadataJSON(cur.metadata, patch)
		if err != nil {
			return err
		}
		sets = append(sets, "metadata = "+arg(obj)+"::jsonb")
		for _, k := range keys {
			oldValue, newValue := metadataEventValues(cur.metadata, patch, k)
			events = append(events, ev{op: "updated", old: oldValue, new: newValue, comment: str("metadata." + k)})
		}
	}

	labelEvents, err := applyLabels(ctx, tx, id, patch)
	if err != nil {
		return err
	}

	if len(sets) > 0 {
		sets = append(sets, "updated_at = now()")
		args = append(args, id)
		if _, err := tx.Exec(ctx, "UPDATE tracker.issues SET "+strings.Join(sets, ", ")+" WHERE id = $"+strconv.Itoa(len(args)), args...); err != nil {
			return fmt.Errorf("store: update %s: %w", id, err)
		}
	} else if len(labelEvents) > 0 {
		if _, err := tx.Exec(ctx, "UPDATE tracker.issues SET updated_at = now() WHERE id = $1", id); err != nil {
			return fmt.Errorf("store: update %s: %w", id, err)
		}
	}
	for _, e := range events {
		if err := appendEvent(ctx, tx, e.op, id, patch.Actor, e.old, e.new, e.comment); err != nil {
			return err
		}
	}
	for _, e := range labelEvents {
		if err := appendEvent(ctx, tx, e.op, id, patch.Actor, nil, &e.label, nil); err != nil {
			return err
		}
	}
	// Closing is checked last but shares this transaction: a refused close
	// (open children or blockers) rolls back every change made above.
	if closing {
		return closeRow(ctx, tx, id, "", patch.Force, patch.Actor, []string{id}, false)
	}
	return nil
}

// deferUntilValues returns the old and new event values for a defer_until
// change: RFC 3339 with nanoseconds in UTC, nil for SQL NULL or the zero time.
func deferUntilValues(old, new *time.Time) (oldValue, newValue *string) {
	format := func(t *time.Time) *string {
		if t == nil || t.IsZero() {
			return nil
		}
		s := t.UTC().Format(time.RFC3339Nano)
		return &s
	}
	return format(old), format(new)
}

// metadataEventValues returns the old and new event values for one metadata
// key patch changes in cur: a stored JSON string is decoded, another stored
// value is its JSON text, an absent key gives nil old and an unset key nil new.
func metadataEventValues(cur map[string]json.RawMessage, patch api.UpdatePatch, key string) (old, new *string) {
	if raw, ok := cur[key]; ok {
		text := string(raw)
		old = &text
		var s string
		if strings.HasPrefix(strings.TrimSpace(text), `"`) && json.Unmarshal(raw, &s) == nil {
			old = &s
		}
	}
	if v, ok := patch.SetMetadata[key]; ok {
		new = &v
	}
	return old, new
}

// metadataChanges returns the keys patch changes in cur; a no-op set or unset is none.
func metadataChanges(cur map[string]json.RawMessage, patch api.UpdatePatch) []string {
	var changed []string
	for _, k := range slices.Sorted(maps.Keys(patch.SetMetadata)) {
		var held string
		if json.Unmarshal(cur[k], &held) != nil || held != patch.SetMetadata[k] {
			changed = append(changed, k)
		}
	}
	for _, k := range uniqueStrings(patch.UnsetMetadata) {
		if _, ok := cur[k]; ok {
			changed = append(changed, k)
		}
	}
	return changed
}

// metadataJSON is the object patch leaves cur as, the JSON text the write stores.
func metadataJSON(cur map[string]json.RawMessage, patch api.UpdatePatch) (string, error) {
	obj := make(map[string]any, len(cur)+len(patch.SetMetadata))
	for k, v := range cur {
		obj[k] = v
	}
	for k, v := range patch.SetMetadata {
		obj[k] = v
	}
	for _, k := range patch.UnsetMetadata {
		delete(obj, k)
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return "", fmt.Errorf("store: encode metadata: %w", err)
	}
	return string(b), nil
}

type labelEvent struct{ op, label string }

// applyLabels applies SetLabels, then AddLabels, then RemoveLabels, and
// returns one event per label actually added or removed.
func applyLabels(ctx context.Context, tx pgx.Tx, id string, patch api.UpdatePatch) ([]labelEvent, error) {
	if patch.SetLabels == nil && len(patch.AddLabels) == 0 && len(patch.RemoveLabels) == 0 {
		return nil, nil
	}
	have, err := stringsFrom(ctx, tx, "SELECT label FROM tracker.labels WHERE issue_id = $1", id)
	if err != nil {
		return nil, err
	}
	target := slices.Clone(have)
	if patch.SetLabels != nil {
		target = uniqueStrings(patch.SetLabels)
	}
	target = uniqueStrings(append(target, patch.AddLabels...))
	target = slices.DeleteFunc(target, func(l string) bool { return slices.Contains(patch.RemoveLabels, l) })

	var events []labelEvent
	for _, l := range uniqueStrings(have) {
		if !slices.Contains(target, l) {
			if _, err := tx.Exec(ctx, "DELETE FROM tracker.labels WHERE issue_id = $1 AND label = $2", id, l); err != nil {
				return nil, fmt.Errorf("store: remove label: %w", err)
			}
			events = append(events, labelEvent{"label_removed", l})
		}
	}
	for _, l := range target {
		if !slices.Contains(have, l) {
			if _, err := tx.Exec(ctx, "INSERT INTO tracker.labels (issue_id, label) VALUES ($1, $2)", id, l); err != nil {
				return nil, fmt.Errorf("store: add label: %w", err)
			}
			events = append(events, labelEvent{"label_added", l})
		}
	}
	return events, nil
}
