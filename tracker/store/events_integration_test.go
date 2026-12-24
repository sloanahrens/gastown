//go:build integration

package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/steveyegge/gastown/tracker/api"
	"github.com/steveyegge/gastown/tracker/store/pgtest"
)

func mustOK(t *testing.T, err error) {
	if err != nil {
		t.Fatal(err)
	}
}

// TestEventsAfterNeverSkipsALateCommit runs write B from inside open write A
// with lock_timeout set: with the write lock B is refused (55P03) and runs again
// after A commits; without it B commits first and the cursor skips A's event.
func TestEventsAfterNeverSkipsALateCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := pgtest.New(t, "migrated")
	_, err := pool.Exec(ctx, "INSERT INTO tracker.rigs (prefix, name) VALUES ('gt', 'gastown'); INSERT INTO tracker.issues (id, rig, issue_type, status, title) VALUES ('gt-a', 'gt', 'task', 'open', 'a'), ('gt-b', 'gt', 'task', 'open', 'b')")
	mustOK(t, err)
	p := NewPostgres(pool)
	cfg := pool.Config()
	cfg.ConnConfig.RuntimeParams["lock_timeout"] = "100ms"
	waitPool, err := pgxpool.NewWithConfig(ctx, cfg)
	mustOK(t, err)
	t.Cleanup(waitPool.Close)
	b := NewPostgres(waitPool)

	var first api.EventsPage
	var errB error
	mustOK(t, p.inTx(ctx, func(tx pgx.Tx) error {
		v := "a"
		if err := appendEvent(ctx, tx, "updated", "gt-a", "writer-a", nil, &v, nil); err != nil {
			return err
		}
		errB = b.AddComment(ctx, "gt-b", "writer-b", "b")
		var err error
		first, err = p.EventsAfter(ctx, 0, 0)
		return err
	}))
	if errB != nil {
		if code, _ := pgCode(errB); code != "55P03" {
			t.Fatalf("write B = %v (SQLSTATE %q), want 55P03 lock not available", errB, code)
		}
		mustOK(t, b.AddComment(ctx, "gt-b", "writer-b", "b"))
	}
	second, err := p.EventsAfter(ctx, first.NextAfter, 0)
	mustOK(t, err)
	all := append(first.Events, second.Events...)
	if len(all) != 2 || all[0].IssueID != "gt-a" || all[1].IssueID != "gt-b" {
		t.Errorf("first read %v, second read %v; want gt-a then gt-b exactly once across both", first.Events, second.Events)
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
