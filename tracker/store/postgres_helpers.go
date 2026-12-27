package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/steveyegge/gastown/tracker/api"
)

// SQLSTATEs the store maps to API errors.
const (
	sqlUniqueViolation     = "23505"
	sqlForeignKeyViolation = "23503"
)

// issueColumns is the SELECT list scanIssue reads, in order.
const issueColumns = `id, title, description, design, notes, acceptance_criteria, status, priority,
issue_type, assignee, owner, created_by, created_at, updated_at, closed_at, defer_until, close_reason, coalesce(parent_id, ''),
ephemeral, wisp_type, event_kind, coalesce(payload::text, ''), hook_bead, agent_state, last_activity, metadata, revision`

// scanIssue reads one row of issueColumns. Labels are loaded separately.
func scanIssue(row pgx.Row) (api.Issue, error) {
	var is api.Issue
	var eventKind string
	var metadata []byte
	err := row.Scan(&is.ID, &is.Title, &is.Description, &is.Design, &is.Notes, &is.AcceptanceCriteria, &is.Status, &is.Priority,
		&is.Type, &is.Assignee, &is.Owner, &is.CreatedBy, &is.CreatedAt, &is.UpdatedAt, &is.ClosedAt, &is.DeferUntil, &is.CloseReason, &is.Parent,
		&is.Ephemeral, &is.WispType, &eventKind, &is.Payload, &is.HookBead, &is.AgentState, &is.LastActivity, &metadata, &is.Revision)
	is.EventKind = eventKind
	if len(metadata) > 0 && string(metadata) != "{}" {
		is.Metadata = metadata
	}
	return is, err
}

// querier is what the pool and a transaction share.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// loadLabels returns the sorted labels of each of ids that has any.
func loadLabels(ctx context.Context, q querier, ids []string) (map[string][]string, error) {
	out := map[string][]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, "SELECT issue_id, label FROM tracker.labels WHERE issue_id = ANY($1) ORDER BY issue_id, label", ids)
	if err != nil {
		return nil, fmt.Errorf("store: load labels: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, label string
		if err := rows.Scan(&id, &label); err != nil {
			return nil, fmt.Errorf("store: load labels: %w", err)
		}
		out[id] = append(out[id], label)
	}
	return out, rows.Err()
}

// appendEvent adds one row to the append-only events feed inside tx. Writers
// call it in the same transaction as the change it records, after making it, so
// the row's payload carries {"status": <the issue's status after the change>};
// a delete has no surviving row for that status, so DeleteIssues writes its
// deleted event through appendDeletedEvent with {"deleted": <the issue as it
// was>} instead.
func appendEvent(ctx context.Context, tx pgx.Tx, op, issueID, actor string, oldValue, newValue, comment *string) error {
	_, err := tx.Exec(ctx, `INSERT INTO tracker.events (op, issue_id, actor, old_value, new_value, comment, payload)
VALUES ($1, $2, $3, $4, $5, $6, (SELECT jsonb_build_object('status', status) FROM tracker.issues WHERE id = $2))`,
		op, issueID, actor, oldValue, newValue, comment)
	if err != nil {
		return fmt.Errorf("store: append %s event for %s: %w", op, issueID, err)
	}
	return nil
}

// appendDeletedEvent adds the deleted event for issueID inside tx, with
// payload {"deleted": <document>} holding the issue as it was before the
// delete; a deleted issue has no row left for appendEvent's status read.
func appendDeletedEvent(ctx context.Context, tx pgx.Tx, issueID, actor, document string) error {
	_, err := tx.Exec(ctx, `INSERT INTO tracker.events (op, issue_id, actor, payload)
VALUES ('deleted', $1, $2, jsonb_build_object('deleted', $3::jsonb))`, issueID, actor, document)
	if err != nil {
		return fmt.Errorf("store: append deleted event for %s: %w", issueID, err)
	}
	return nil
}

// WriteLockKey is the transaction advisory lock every write takes first, so
// tracker.events seq order is commit order.
const WriteLockKey int64 = 7261002

// inTx runs fn in a transaction: committed when fn returns nil, rolled back
// otherwise. It takes WriteLockKey first, before any other lock, so event seq
// order is commit order. The rollback uses a context that outlives ctx's
// cancellation so a canceled request does not leave the transaction open.
func (p *Postgres) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", WriteLockKey); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return fmt.Errorf("store: lock writes: %w", err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit: %w", err)
	}
	return nil
}

// pgCode returns the SQLSTATE and constraint name of err, if it is a
// Postgres error.
func pgCode(err error) (code, constraint string) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code, pe.ConstraintName
	}
	return "", ""
}

// uniqueStrings returns ss sorted with duplicates and empty strings removed.
func uniqueStrings(ss []string) []string {
	out := slices.DeleteFunc(slices.Clone(ss), func(s string) bool { return s == "" })
	slices.Sort(out)
	return slices.Compact(out)
}
