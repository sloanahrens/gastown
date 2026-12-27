package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/update"
)

// setSweepHold writes body as the sweep hold file under townRoot and returns its path.
func setSweepHold(t *testing.T, townRoot, body string) string {
	t.Helper()
	dir := update.Dir(townRoot)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sweep-hold.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// holdBody is a hold by operator from since to until.
func holdBody(since, until time.Time) string {
	return fmt.Sprintf(`{"owner":"operator","reason":"deployer sitting","since":%q,"until":%q}`, since.Format(time.RFC3339), until.Format(time.RFC3339))
}

// TestTierSweepHold: a sweep hold starts no cycle and says whether one is running;
// a running cycle finishes; an unreadable hold file holds until its bound (gt-rwonzu).
func TestTierSweepHold(t *testing.T) {
	t.Parallel()
	t.Run("a due trigger starts no cycle until Until, then starts one", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			now := atHour(time.Now(), 15)
			d, rec, _, logs := newTierSweepDaemon(t, now, "gastown")
			d.tierSweepSeams.mainSHA = func(context.Context, string) (string, error) { return "abc123", nil }
			d.tierSweepSeams.worktree = func(context.Context, string, string, string) (func(), error) { return func() {}, nil }
			until := now.Add(time.Hour)
			setSweepHold(t, d.config.TownRoot, holdBody(now, until))

			d.triggerTierSweep()
			d.triggerTierSweep()
			synctest.Wait()
			want := "tier_sweep: not starting: sweep hold (owner operator, reason deployer sitting, until " + until.Format(time.RFC3339) + "); no cycle running"
			if n := strings.Count(logs.String(), want); n != 1 || len(rec.stages) != 0 {
				t.Fatalf("held trigger: hold line logged %d times, stages=%d; want once and none:\n%s", n, len(rec.stages), logs.String())
			}

			d.clock.(*clockwork.FakeClock).Advance(time.Hour)
			d.triggerTierSweep()
			synctest.Wait()
			if len(rec.stages) == 0 {
				t.Fatal("no cycle started once the hold reached its Until")
			}
		})
	})
	t.Run("a cycle running when the hold is set finishes, and the next tick logs none running", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			now := atHour(time.Now(), 15)
			d, rec, _, logs := newTierSweepDaemon(t, now, "gastown")
			d.tierSweepRunning.Store(true)
			d.tierSweepStartedAt.Store(now.UnixNano())
			setSweepHold(t, d.config.TownRoot, holdBody(now, now.Add(time.Hour)))

			d.triggerTierSweep()
			d.triggerTierSweep()
			if n := strings.Count(logs.String(), "; a cycle is still running"); n != 1 || !d.tierSweepRunning.Load() {
				t.Fatalf("running cycle: logged %d times, guard held=%v; want once and held:\n%s", n, d.tierSweepRunning.Load(), logs.String())
			}

			d.tierSweepRunning.Store(false)
			d.triggerTierSweep()
			d.triggerTierSweep()
			if n := strings.Count(logs.String(), "; no cycle running"); n != 1 || len(rec.stages) != 0 {
				t.Fatalf("cycle ended under the hold: logged %d times, stages=%d; want once and none:\n%s", n, len(rec.stages), logs.String())
			}
		})
	})

	t.Run("an unreadable hold file starts nothing and is named in the log", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			now := atHour(time.Now(), 15)
			d, rec, _, logs := newTierSweepDaemon(t, now, "gastown")
			path := setSweepHold(t, d.config.TownRoot, "{not json")

			d.triggerTierSweep()
			synctest.Wait()
			if len(rec.stages) != 0 || !strings.Contains(logs.String(), "sweep hold unreadable (") || !strings.Contains(logs.String(), path) {
				t.Fatalf("unreadable hold: stages=%d; want none, and the log names %s:\n%s", len(rec.stages), path, logs.String())
			}
		})
	})
	t.Run("an unreadable hold file older than its bound holds nothing: the due cycle starts", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			now := atHour(time.Now(), 15)
			d, rec, _, logs := newTierSweepDaemon(t, now, "gastown")
			d.tierSweepSeams.mainSHA = func(context.Context, string) (string, error) { return "abc123", nil }
			d.tierSweepSeams.worktree = func(context.Context, string, string, string) (func(), error) { return func() {}, nil }
			path := setSweepHold(t, d.config.TownRoot, "{not json")
			// The file's bound ends SweepHoldMax after its modification time: one hour before now.
			mtime := now.Add(-update.SweepHoldMax - time.Hour)
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}

			d.triggerTierSweep()
			synctest.Wait()
			if len(rec.stages) == 0 || strings.Contains(logs.String(), "sweep hold") {
				t.Fatalf("expired unreadable hold: stages=%d; want a cycle and no hold line:\n%s", len(rec.stages), logs.String())
			}
		})
	})
}
