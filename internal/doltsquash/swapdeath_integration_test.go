//go:build integration && !windows

package doltsquash

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// swapDeathExec counts the statements it gets and fails statement failAt before it runs.
type swapDeathExec struct {
	inner  Exec
	failAt int
	sent   int
}

func (e *swapDeathExec) Exec(ctx context.Context, statement string) (Rows, error) {
	e.sent++
	if e.sent == e.failAt {
		return Rows{}, errDeath
	}
	return e.inner.Exec(ctx, statement)
}

func swapLabSeeded(t *testing.T) (*labServer, time.Time) {
	t.Helper()
	srv := startLabServer(t)
	now := time.Now().UTC().Truncate(time.Second)
	seedLabHistory(t, srv.pin(t), now)
	seedIgnoredTable(t, srv.pin(t))
	return srv, now
}

func swapLabOK(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func swapLabString(t *testing.T, conn *sql.Conn, statement string) string {
	t.Helper()
	var value string
	swapLabOK(t, conn.QueryRowContext(context.Background(), statement).Scan(&value), statement)
	return value
}

// swapLabBuild builds compact-work as a run does, and returns its tip and commit count.
func swapLabBuild(t *testing.T, srv *labServer, oldTip string, cut time.Time) (string, int64) {
	t.Helper()
	_, err := SquashAtCut(context.Background(), labExec{conn: srv.pin(t)}, Before{Tip: oldTip}, cut)
	swapLabOK(t, err, "building compact-work")
	conn := srv.pin(t)
	tip := swapLabString(t, conn, "SELECT dolt_hashof('compact-work')")
	return tip, labCount(t, conn, fmt.Sprintf("SELECT COUNT(*) FROM dolt_log(%s)", quoteLiteral(tip)))
}

// swapLabRequireRows fails unless main holds every issue id in want and both ignored rows.
func swapLabRequireRows(t *testing.T, conn *sql.Conn, want map[string]bool) {
	t.Helper()
	got := labIssueIDs(t, conn)
	for id := range want {
		if !got[id] {
			t.Errorf("the row %s is not on main", id)
		}
	}
	if n := labCount(t, conn, "SELECT COUNT(*) FROM scratch_ignored"); n != 2 {
		t.Errorf("the ignored table has %d rows on main, want 2", n)
	}
}

// swapLabDeath kills SwapInPlace at statement died, recovers in a new session, and checks it.
func swapLabDeath(t *testing.T, died int) {
	t.Helper()
	srv, now := swapLabSeeded(t)
	cut := now.AddDate(0, 0, -labKeepDays)
	conn := srv.pin(t)
	ids := labIssueIDs(t, conn)
	oldTip := swapLabString(t, conn, "SELECT dolt_hashof('main')")
	oldCount := labCount(t, conn, "SELECT COUNT(*) FROM dolt_log('main')")
	swappedTip, squashedCount := swapLabBuild(t, srv, oldTip, cut)

	ex := &swapDeathExec{inner: labExec{conn: srv.pin(t)}, failAt: died}
	if _, err := SwapInPlace(context.Background(), ex, oldTip); !errors.Is(err, errDeath) {
		t.Fatalf("the swap that dies at statement %d returned %v, want the injected death", died, err)
	}
	_, err := Recover(context.Background(), labExec{conn: srv.pin(t)}, cut)
	swapLabOK(t, err, fmt.Sprintf("the recovery after a death at statement %d", died))
	after := srv.pin(t)
	swapLabRequireRows(t, after, ids)

	data, err := os.ReadFile(filepath.Join(srv.dataDir, "lab", ".dolt", "repo_state.json"))
	swapLabOK(t, err, "reading the recorded head")
	var state struct {
		Head string `json:"head"`
	}
	swapLabOK(t, json.Unmarshal(data, &state), "parsing repo_state.json")
	if state.Head != "refs/heads/main" {
		t.Errorf("after a death at statement %d the recorded head is %q, want refs/heads/main", died, state.Head)
	}

	tip := swapLabString(t, after, "SELECT dolt_hashof('main')")
	count := labCount(t, after, "SELECT COUNT(*) FROM dolt_log('main')")
	if !(tip == oldTip && count == oldCount) && !(tip == swappedTip && count == squashedCount) {
		t.Errorf("after a death at statement %d main is %s with %d commits, want the old history (%s, %d) or the squashed one (%s, %d)", died, tip, count, oldTip, oldCount, swappedTip, squashedCount)
	}
}

// TestIntegrationSwapRecoversADeathAfterEveryStatement kills SwapInPlace at each statement and recovers.
func TestIntegrationSwapRecoversADeathAfterEveryStatement(t *testing.T) {
	t.Parallel()
	requireLabDolt(t)
	srv, now := swapLabSeeded(t)
	oldTip := swapLabString(t, srv.pin(t), "SELECT dolt_hashof('main')")
	swapLabBuild(t, srv, oldTip, now.AddDate(0, 0, -labKeepDays))
	healthy := &swapDeathExec{inner: labExec{conn: srv.pin(t)}}
	_, err := SwapInPlace(context.Background(), healthy, oldTip)
	swapLabOK(t, err, "the healthy swap")
	for died := 1; died <= healthy.sent; died++ {
		t.Run(fmt.Sprintf("death_at_statement_%d", died), func(t *testing.T) {
			t.Parallel()
			swapLabDeath(t, died)
		})
	}
}

// TestIntegrationSwapRollsBackToTheOldHistory soft resets main to main-pre-squash after a swap and a write.
func TestIntegrationSwapRollsBackToTheOldHistory(t *testing.T) {
	t.Parallel()
	requireLabDolt(t)
	srv, now := swapLabSeeded(t)
	cut := now.AddDate(0, 0, -labKeepDays)
	conn := srv.pin(t)
	ids := labIssueIDs(t, conn)
	oldTip := swapLabString(t, conn, "SELECT dolt_hashof('main')")
	oldCount := labCount(t, conn, "SELECT COUNT(*) FROM dolt_log('main')")
	swapLabBuild(t, srv, oldTip, cut)
	_, err := SwapInPlace(context.Background(), labExec{conn: srv.pin(t)}, oldTip)
	swapLabOK(t, err, "SwapInPlace")

	swapLabOK(t, labWrite(context.Background(), srv.pin(t), "after-swap-0001"), "the write after the swap")
	ids["after-swap-0001"] = true
	_, err = srv.pin(t).ExecContext(context.Background(), "CALL DOLT_RESET('--soft', 'main-pre-squash')")
	swapLabOK(t, err, "the soft reset to main-pre-squash")
	if n := labCount(t, srv.pin(t), "SELECT COUNT(*) FROM dolt_log('main')"); n != oldCount {
		t.Errorf("main holds %d commits after the soft reset, want the old %d", n, oldCount)
	}
	swapLabRequireRows(t, srv.pin(t), ids)
}

// TestIntegrationSwapRetentionKeepsTheRowAfterTheVerifiedTip drops main-pre-squash past its period.
func TestIntegrationSwapRetentionKeepsTheRowAfterTheVerifiedTip(t *testing.T) {
	t.Parallel()
	requireLabDolt(t)
	srv, now := swapLabSeeded(t)
	cut := now.AddDate(0, 0, -labKeepDays)
	conn := srv.pin(t)
	ids := labIssueIDs(t, conn)
	verified := swapLabString(t, conn, "SELECT dolt_hashof('main')")
	swapLabOK(t, labWrite(context.Background(), conn, "retained-0001"), "the row past the verified tip")
	ids["retained-0001"] = true
	swapLabBuild(t, srv, verified, cut)
	_, err := SwapInPlace(context.Background(), labExec{conn: srv.pin(t)}, verified)
	swapLabOK(t, err, "SwapInPlace")

	retain, err := Retain(context.Background(), labExec{conn: srv.pin(t)}, now.Add(RetainPeriod+time.Minute), now)
	swapLabOK(t, err, "Retain")
	left := labCount(t, srv.pin(t), "SELECT COUNT(*) FROM dolt_branches WHERE name = 'main-pre-squash'")
	if !retain.Dropped || left != 0 {
		t.Errorf("the retention check did not drop main-pre-squash (%d left): %s", left, retain.Reason)
	}
	swapLabRequireRows(t, srv.pin(t), ids)
}
