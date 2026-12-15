//go:build integration && !windows

package doltsquash

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

// resetSoftStatement is the statement SwapInPlace moves main with. The gate
// matches it exactly: resume and cutsquash run other resets.
const resetSoftStatement = "CALL DOLT_RESET('--soft', 'compact-work')"

// resetGate runs the run's statements over inner. Once the soft reset returns,
// it calls commit, so the commit lands after the reset and before the run's
// next statement: ordered by the statement, not by time.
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

// seedIgnoredTable ignores scratch_ignored in dolt_ignore, commits that rule, and
// creates the ignored table with two rows that no commit carries.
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

// TestIntegrationSwapCommitsTransactionAcrossReset holds a transaction open on
// a pinned connection from before the run until the soft reset, and commits it
// right after the reset returns. Its tracked and ignored rows must be on main.
func TestIntegrationSwapCommitsTransactionAcrossReset(t *testing.T) {
	t.Parallel()
	requireLabDolt(t)
	srv := startLabServer(t)

	now := time.Now().UTC().Truncate(time.Second)
	cut := now.AddDate(0, 0, -labKeepDays)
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
	if _, err := Run(ctx, RunInput{
		Exec:    gate,
		Marker:  &labMarker{},
		Clock:   labClock{},
		Sleeper: labSleeper{},
		Cut:     cut,
	}); err != nil {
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
