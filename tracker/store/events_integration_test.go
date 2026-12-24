//go:build integration

package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/steveyegge/gastown/tracker/store/pgtest"
)

func mustOK(t *testing.T, err error) {
	if err != nil {
		t.Fatal(err)
	}
}

// TestEventsAfterNeverSkipsALateCommit holds write A open after its appendEvent, runs B, reads while B committed or waits for the write lock, then releases A and reads from the cursor: both events appear once, in commit order.
func TestEventsAfterNeverSkipsALateCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p := NewPostgres(pgtest.New(t, "migrated"))
	txA, err := p.pool.Begin(ctx)
	mustOK(t, err)
	defer func() { _ = txA.Rollback(context.WithoutCancel(ctx)) }()
	_, err = txA.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", writeLockKey)
	mustOK(t, err)
	v := "a"
	mustOK(t, appendEvent(ctx, txA, "updated", "gt-aaaaa", "writer-a", nil, &v, nil))
	done := make(chan error, 1)
	go func() {
		done <- p.inTx(ctx, func(tx pgx.Tx) error {
			v := "b"
			return appendEvent(ctx, tx, "updated", "gt-bbbbb", "writer-b", nil, &v, nil)
		})
	}()
	for settled := false; !settled; {
		mustOK(t, p.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted AND objsubid = 1 AND database = (SELECT oid FROM pg_database WHERE datname = current_database())) OR EXISTS (SELECT 1 FROM tracker.events WHERE issue_id = 'gt-bbbbb')`).Scan(&settled))
	}
	first, err := p.EventsAfter(ctx, 0, 0)
	mustOK(t, err)
	mustOK(t, txA.Commit(ctx))
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("write B = %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	second, err := p.EventsAfter(ctx, first.NextAfter, 0)
	mustOK(t, err)
	var seen []string
	for _, e := range append(first.Events, second.Events...) {
		seen = append(seen, e.IssueID)
	}
	if len(seen) != 2 || seen[0] != "gt-aaaaa" || seen[1] != "gt-bbbbb" {
		t.Errorf("events across both reads = %v, want gt-aaaaa then gt-bbbbb once each", seen)
	}
}

// cancelWriteLock cancels the context when the statement is the write lock, so taking the lock fails.
type cancelWriteLock struct{ cancel context.CancelFunc }

func (c cancelWriteLock) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.Contains(d.SQL, "pg_advisory_xact_lock") {
		c.cancel()
	}
	return ctx
}
func (cancelWriteLock) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// If taking the write lock fails, the write returns that error and changes nothing.
func TestWriteLockFailureReturnsTheErrorAndChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := pgtest.New(t, "migrated")
	_, err := pool.Exec(ctx, "INSERT INTO tracker.rigs (prefix, name) VALUES ('gt', 'gastown'); INSERT INTO tracker.issues (id, rig, issue_type, status, title) VALUES ('gt-a', 'gt', 'task', 'open', 'a'), ('gt-b', 'gt', 'task', 'open', 'b')")
	mustOK(t, err)
	fail, cancel := context.WithCancel(ctx)
	cfg := pool.Config()
	cfg.ConnConfig.Tracer = cancelWriteLock{cancel: cancel}
	failing, err := pgxpool.NewWithConfig(ctx, cfg)
	mustOK(t, err)
	t.Cleanup(failing.Close)
	err = NewPostgres(failing).AddDependency(fail, "gt-a", "gt-b", "blocks")
	if err == nil || !strings.Contains(err.Error(), "lock writes") {
		t.Fatalf("AddDependency = %v, want the write-lock error", err)
	}
	var deps, events int
	mustOK(t, pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM tracker.dependencies), (SELECT count(*) FROM tracker.events)").Scan(&deps, &events))
	if deps != 0 || events != 0 {
		t.Errorf("lock failure left %d dependencies and %d events, want none", deps, events)
	}
}
