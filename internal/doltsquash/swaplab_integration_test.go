//go:build integration && !windows

package doltsquash

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// resetSoftStatement is the statement SwapInPlace moves main with. The gate
// matches it exactly: resume and cutsquash run other resets.
const resetSoftStatement = "CALL DOLT_RESET('--soft', 'compact-work')"

// resetGate runs the run's statements over inner and calls commit once the soft
// reset returns: the commit is ordered by the statement, not by time.
type resetGate struct {
	inner     Exec
	commit    func(ctx context.Context) error
	reset     bool
	commitErr error
}

// Exec runs statement, and after the soft reset calls commit and records its error.
func (g *resetGate) Exec(ctx context.Context, statement string) (Rows, error) {
	rows, err := g.inner.Exec(ctx, statement)
	if err != nil || statement != resetSoftStatement {
		return rows, err
	}
	g.reset = true
	g.commitErr = g.commit(ctx)
	return rows, nil
}

// seedIgnoredTable ignores scratch_ignored, then creates it with two ignored rows.
func seedIgnoredTable(t *testing.T, conn *sql.Conn) {
	t.Helper()
	for _, statement := range []string{
		"INSERT INTO dolt_ignore VALUES ('scratch_ignored', 1)",
		"CALL DOLT_COMMIT('-Am', 'ignore scratch', '--author', 'Lab <lab@example.com>')",
		"CREATE TABLE scratch_ignored (id VARCHAR(64) PRIMARY KEY, body VARCHAR(64))",
		"INSERT INTO scratch_ignored VALUES ('ignored-1', 'ignored'), ('ignored-2', 'ignored')",
	} {
		if _, err := conn.ExecContext(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// runLabSwap runs the squash over exec, cutting history at cut.
func runLabSwap(ctx context.Context, exec Exec, cut time.Time) error {
	_, err := Run(ctx, RunInput{Exec: exec, Marker: &labMarker{}, Clock: labClock{}, Sleeper: labSleeper{}, Cut: cut})
	return err
}

// TestIntegrationSwapKeepsIgnoredRowsAcrossRestart runs the squash, then restarts
// the server on its data directory: the ignored rows and main must survive.
func TestIntegrationSwapKeepsIgnoredRowsAcrossRestart(t *testing.T) {
	t.Parallel()
	requireLabDolt(t)
	srv := startLabServer(t)
	now := time.Now().UTC().Truncate(time.Second)
	seedLabHistory(t, srv.pin(t), now)
	seedIgnoredTable(t, srv.pin(t))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := runLabSwap(ctx, labExec{conn: srv.pin(t)}, now.AddDate(0, 0, -labKeepDays)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if n := labCount(t, srv.pin(t), "SELECT COUNT(*) FROM scratch_ignored"); n != 2 {
		t.Errorf("the ignored table has %d rows on main after the run, want 2", n)
	}

	conn := restartLabServer(t, srv).pin(t)
	if n := labCount(t, conn, "SELECT active_branch() = 'main'"); n != 1 {
		t.Errorf("a new session after the restart is not on main")
	}
	if n := labCount(t, conn, "SELECT COUNT(*) FROM scratch_ignored"); n != 2 {
		t.Errorf("the ignored table has %d rows after the restart, want 2", n)
	}
}

// TestIntegrationSwapCommitsTransactionAcrossReset commits a transaction held open
// across the soft reset. Its tracked and ignored rows must be on main.
func TestIntegrationSwapCommitsTransactionAcrossReset(t *testing.T) {
	t.Parallel()
	requireLabDolt(t)
	srv := startLabServer(t)
	now := time.Now().UTC().Truncate(time.Second)
	seedLabHistory(t, srv.pin(t), now)
	seedIgnoredTable(t, srv.pin(t))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	writer := srv.pin(t)
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("opening the writer's transaction: %v", err)
	}
	for _, insert := range []string{
		"INSERT INTO issues VALUES ('tx-tracked', 'tx')",
		"INSERT INTO scratch_ignored VALUES ('tx-ignored', 'tx')",
	} {
		if _, err := tx.ExecContext(ctx, insert); err != nil {
			t.Fatalf("%s: %v", insert, err)
		}
	}
	gate := &resetGate{
		inner: labExec{conn: srv.pin(t)},
		commit: func(ctx context.Context) error {
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("committing the transaction: %w", err)
			}
			_, err := writer.ExecContext(ctx, "CALL DOLT_COMMIT('-Am', 'tx tracked row', '--author', 'Lab Writer <writer@example.com>')")
			return err
		},
	}
	if err := runLabSwap(ctx, gate, now.AddDate(0, 0, -labKeepDays)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !gate.reset {
		t.Fatalf("the run never reached %s, so the transaction never crossed the reset", resetSoftStatement)
	}
	if gate.commitErr != nil {
		t.Errorf("the transaction open across the reset did not commit: %v", gate.commitErr)
	}

	onMain := srv.pin(t)
	if !labIssueIDs(t, onMain)["tx-tracked"] {
		t.Errorf("the transaction's tracked row is not on main")
	}
	if n := labCount(t, onMain, "SELECT COUNT(*) FROM scratch_ignored WHERE id = 'tx-ignored'"); n != 1 {
		t.Errorf("the transaction's ignored row is on main %d times, want 1", n)
	}
}

// windowCommitExec is labExec with a row committed on writer just before the
// statement before, so the row lands after the verified tip, in statement order.
type windowCommitExec struct {
	labExec
	before   string
	writer   *sql.Conn
	injected bool
	working  bool
}

// Exec runs the statement, after the window commit when it is before, and notes a WORKING diff.
func (e *windowCommitExec) Exec(ctx context.Context, statement string) (Rows, error) {
	if strings.Contains(statement, "dolt_diff_summary(") && strings.Contains(statement, "'WORKING'") {
		e.working = true
	}
	if statement == e.before && !e.injected {
		e.injected = true
		if _, err := e.writer.ExecContext(ctx, "INSERT INTO issues VALUES ('window-0001', 'window')"); err != nil {
			return Rows{}, err
		}
		if _, err := e.writer.ExecContext(ctx, "CALL DOLT_COMMIT('-Am', 'window row', '--author', 'Lab Window <window@example.com>')"); err != nil {
			return Rows{}, err
		}
	}
	return e.labExec.Exec(ctx, statement)
}

// TestIntegrationSwapWindowCommitPassesTheCheck squashes on the lab server with a
// row committed after the verified tip, so the WORKING diff counts it. The failing
// verdict cannot be produced on Dolt 2.7.2: swapinplace_test.go's unit rows cover it.
func TestIntegrationSwapWindowCommitPassesTheCheck(t *testing.T) {
	t.Parallel()
	requireLabDolt(t)
	srv := startLabServer(t)
	now := time.Now().UTC().Truncate(time.Second)
	seedLabHistory(t, srv.pin(t), now)
	ex := &windowCommitExec{labExec: labExec{conn: srv.pin(t)}, before: "CALL DOLT_BRANCH('main-pre-squash', 'main')", writer: srv.pin(t)}
	if err := runLabSwap(context.Background(), ex, now.AddDate(0, 0, -labKeepDays)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !ex.injected {
		t.Fatalf("the run sent no %s, so no row landed beside the swap", ex.before)
	}
	if !ex.working {
		t.Errorf("the run sent no WORKING diff, so the window check did not run")
	}
	if !labIssueIDs(t, srv.pin(t))["window-0001"] {
		t.Errorf("the window row is not on main after the swap")
	}
}
