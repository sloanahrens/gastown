package doltsquash

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// CatchupQuietTip is how long main's tip must hold still before an empty tail
// ends the replay.
const CatchupQuietTip = 300 * time.Millisecond

// catchupQuietWaits bounds the quiet windows one stretch of empty passes may
// spend. The window ends the replay on the second empty pass at a tip, so a
// clock that has not advanced past it after this many waits is not keeping
// time, and the replay stops instead of waiting forever. A pass that picks
// commits starts a new stretch: main was active, and those windows were spent
// watching a tail that has since been replayed.
const catchupQuietWaits = 8

// catchupMaxPasses bounds how many times one run may read main's tip. Each
// pass reads it once, and a stretch of empty passes spends at most
// catchupQuietWaits+1 of them, so a catch-up that ends at a quiet tip uses far
// fewer than this many; a run that reaches the bound has not seen main hold
// still and stops instead of replaying without end.
const catchupMaxPasses = 10000

// catchupRetries bounds how many times one pick's "uncommitted changes" is
// retried before the run returns it. The waits double from catchupBackoff to
// catchupBackoffCap, so a working set a writer holds longer fails the pick
// instead of stalling the run.
const catchupRetries = 8

// catchupBackoff is the wait before the first retry of a pick; each later wait
// doubles, up to catchupBackoffCap.
const (
	catchupBackoff    = 25 * time.Millisecond
	catchupBackoffCap = time.Second
)

// The two texts Dolt answers a cherry-pick with that the replay reads
// differently: one is success, the other is a wait.
const (
	pickNothingToCommit    = "nothing to commit"
	pickUncommittedChanges = "uncommitted changes"
)

// Clock is the time source the quiet-tip rule reads. A clockwork.Clock
// satisfies it.
type Clock interface {
	Now() time.Time
}

// Sleeper is the package's wait seam: the retry backoff and the quiet-tip
// window wait through it, so a test drives the waits without sleeping.
type Sleeper interface {
	Sleep(d time.Duration)
}

// CatchupResult is what the replay did.
type CatchupResult struct {
	// Tip is the tip of main the replay stopped at: the quiet tip.
	Tip string
	// Passes is how many times the replay read main's tip; the last read saw
	// the tail empty at that tip for the second time.
	Passes int
	// Picks is how many commits the replay attempted, in order.
	Picks int
	// Empty is how many of those Dolt answered "nothing to commit": the
	// change was already on compact-work, which is benign.
	Empty int
	// Retries is how many waits the replay spent on picks that reported
	// uncommitted changes.
	Retries int
	// Cleared is how many foreign key violations the picks cleared.
	Cleared int64
}

// Catchup replays the commits after from that main has and compact-work does
// not, one cherry-pick at a time, until main's tip has held still for
// CatchupQuietTip with nothing left to pick.
//
// from is the tip the squash branched compact-work at. It is the replay's
// lower bound, and each pass's upper bound is a tip read before that pass, so
// no range reaches past the tip it recorded.
func Catchup(ctx context.Context, ex Exec, from string, clk Clock, sleep Sleeper) (CatchupResult, error) {
	if err := checkCommitHash("the commit the replay starts after", from); err != nil {
		return CatchupResult{}, err
	}
	s := &designStep{ex: ex}
	branch, err := s.scalar(ctx, "SELECT active_branch()")
	if err != nil {
		return CatchupResult{}, err
	}
	if branch != "compact-work" {
		return CatchupResult{}, fmt.Errorf(
			"doltsquash: statement %d (SELECT active_branch()) answered %q, want compact-work: a pick must land on the squashed branch, and a pick on another branch would rewrite it",
			s.n, branch)
	}
	var result CatchupResult
	picked := from
	var seenTip string
	var seenAt time.Time
	quietWaits := 0
	for {
		if err := ctx.Err(); err != nil {
			return result, fmt.Errorf("doltsquash: the replay stopped between passes: %w", err)
		}
		if result.Passes >= catchupMaxPasses {
			return result, fmt.Errorf(
				"doltsquash: the replay read main's tip %d times without reaching a quiet tip, so it stopped at tip %s: main is not holding still",
				result.Passes, result.Tip)
		}
		tip, err := s.scalar(ctx, "SELECT dolt_hashof('main')")
		if err != nil {
			return result, err
		}
		if err := checkCommitHash("main's tip", tip); err != nil {
			return result, err
		}
		result.Tip = tip
		result.Passes++
		commits, err := s.column(ctx, tailStatement(picked, tip))
		if err != nil {
			return result, err
		}
		for _, commit := range commits {
			if err := checkCommitHash("a commit in main's tail", commit); err != nil {
				return result, err
			}
		}
		if len(commits) == 0 {
			if tip != picked {
				return result, fmt.Errorf(
					"doltsquash: statement %d (%s) listed no commit though main's tip %s is not %s, the commit the replay reached: a commit would be left unpicked",
					s.n, shortStatement(tailStatement(picked, tip)), tip, picked)
			}
			if quietTip(seenTip, tip, seenAt, clk.Now()) {
				return result, nil
			}
			quietWaits++
			if quietWaits > catchupQuietWaits {
				return result, fmt.Errorf(
					"doltsquash: main's tip %s stayed empty through %d quiet windows of %s each: the clock did not advance past one, so the replay cannot see a quiet tip",
					tip, catchupQuietWaits, CatchupQuietTip)
			}
			seenTip, seenAt = tip, clk.Now()
			sleep.Sleep(CatchupQuietTip)
			continue
		}
		for _, commit := range commits {
			outcome, err := s.pick(ctx, commit, sleep)
			if err != nil {
				return result, err
			}
			result.Picks++
			result.Retries += outcome.retries
			result.Cleared += outcome.cleared
			if outcome.commit == "" {
				result.Empty++
			}
		}
		// The commits through tip are replayed: the next quiet stretch starts
		// at this tip, and the windows counted before it watched an earlier
		// tail.
		picked = tip
		seenTip, seenAt = "", time.Time{}
		quietWaits = 0
	}
}

// quietTip reports whether tip may end the replay: the same tip an earlier
// empty pass observed, at least CatchupQuietTip earlier on the clock. seenTip
// is empty until an empty pass records one, so the first empty pass is never a
// quiet tip. A clock that reads before the observation is not quiet either, so
// a clock that stepped back does not end the replay.
func quietTip(seenTip, tip string, seenAt, now time.Time) bool {
	if seenTip != tip {
		return false
	}
	return now.Sub(seenAt) >= CatchupQuietTip
}

// tailStatement lists the commits after from up to tip, oldest first. Dolt's
// dolt_log takes one revision per argument, so the range is a single argument
// in git's from..tip form. Both ends are hashes the run recorded, because a
// list read from the live tip can hold a commit an earlier pass already picked,
// and the replay would pick it twice.
func tailStatement(from, tip string) string {
	return fmt.Sprintf("SELECT commit_hash FROM dolt_log(%s) ORDER BY commit_order ASC",
		quoteLiteral(from+".."+tip))
}

// pickStatement renders the pick of one commit. --allow-empty picks a commit
// that was already empty in history instead of stopping the run on it.
func pickStatement(commit string) string {
	return "CALL DOLT_CHERRY_PICK('--allow-empty', " + quoteLiteral(commit) + ")"
}

// pickContinueStatement continues a pick once its constraint violations clear.
const pickContinueStatement = "CALL DOLT_CHERRY_PICK('--continue')"

// pickAbortStatement abandons a pick a stopped run leaves in progress.
const pickAbortStatement = "CALL DOLT_CHERRY_PICK('--abort')"

// pickOutcome is what one cherry-pick did.
type pickOutcome struct {
	// commit is the hash of the commit the pick made; empty means Dolt answered
	// "nothing to commit", because the change was already on the branch.
	commit string
	// retries is how many waits the pick spent on a working set a writer held.
	retries int
	// cleared is how many foreign key violations the pick cleared to continue.
	cleared int64
}

// pick cherry-picks one commit onto the session's branch. An uncommitted
// working set is retried on sleep up to catchupRetries, and a pick that left
// only constraint violations is cleared and continued once. Every other answer
// stops the run. A record pickResult refuses, including a pick left in conflict,
// is aborted before the error returns, so no merge state stays on the branch.
func (s *designStep) pick(ctx context.Context, commit string, sleep Sleeper) (pickOutcome, error) {
	statement := pickStatement(commit)
	for retries := 0; ; retries++ {
		rows, err := s.exec(ctx, statement)
		if err == nil {
			var cleared int64
			if constraintOnly(rows) {
				if cleared, err = s.clearForeignKeyViolations(ctx); err != nil {
					return pickOutcome{retries: retries}, s.abortPick(ctx, fmt.Errorf("the pick of %s left constraint violations: %w", commit, err))
				}
				statement = pickContinueStatement
				if rows, err = s.exec(ctx, statement); err != nil {
					return pickOutcome{retries: retries}, s.abortPick(ctx, err)
				}
			}
			made, err := pickResult(commit, rows)
			if err != nil {
				return pickOutcome{retries: retries}, s.abortPick(ctx, fmt.Errorf("doltsquash: statement %d (%s): %w", s.n, shortStatement(statement), err))
			}
			return pickOutcome{commit: made, retries: retries, cleared: cleared}, nil
		}
		switch {
		case strings.Contains(err.Error(), pickNothingToCommit):
			return pickOutcome{retries: retries}, nil
		case strings.Contains(err.Error(), pickUncommittedChanges):
			if retries == catchupRetries {
				return pickOutcome{retries: retries}, err
			}
			sleep.Sleep(catchupWait(retries))
		default:
			return pickOutcome{retries: retries}, err
		}
	}
}

// pickConflictError reports a pick Dolt answered with conflict counts and no
// commit. Dolt does not fail the statement, so the result row is the only sign,
// and the branch holds a merge state the run cannot continue past. pick aborts
// it before the error returns, as it does every record pickResult refuses; the
// swap reads the type to tell this answer from every other stop.
type pickConflictError struct {
	commit                         string
	data, schema, constraintCounts string
}

// Error renders the conflict as the run's stop message.
func (e *pickConflictError) Error() string {
	return fmt.Sprintf("the pick of %s left conflicts (data %s, schema %s, constraint %s), which the run cannot continue past",
		e.commit, e.data, e.schema, e.constraintCounts)
}

// abortPick abandons the pick a stopped run leaves in progress. An abort that
// fails is joined to err, so errors.As still finds the cause.
func (s *designStep) abortPick(ctx context.Context, err error) error {
	_, abortErr := s.exec(ctx, pickAbortStatement)
	return errors.Join(err, abortErr)
}

// constraintOnly reports whether a pick's record has only constraint violations.
func constraintOnly(rows Rows) bool {
	return len(rows.Data) == 1 && len(rows.Data[0]) == 4 && rows.Data[0][1] == "0" && rows.Data[0][2] == "0" && rows.Data[0][3] != "0"
}

// pickResult refuses a pick that did not create a commit, and returns the hash
// of the one it made. A conflicting pick answers with conflict counts and no
// hash, which the caller must tell from any other stop: it is the only answer
// the recovery table has a state for.
func pickResult(commit string, rows Rows) (string, error) {
	if len(rows.Data) != 1 {
		return "", fmt.Errorf("the pick of %s returned %d records, want one naming the new commit", commit, len(rows.Data))
	}
	record := rows.Data[0]
	if len(record) != 4 {
		return "", fmt.Errorf("the pick of %s returned a record of %d values, want the new hash and three conflict counts",
			commit, len(record))
	}
	if record[1] != "0" || record[2] != "0" || record[3] != "0" {
		return "", &pickConflictError{commit: commit, data: record[1], schema: record[2], constraintCounts: record[3]}
	}
	if err := checkCommitHash("the new commit", record[0]); err != nil {
		return "", fmt.Errorf("the pick of %s returned no commit hash: %w", commit, err)
	}
	return record[0], nil
}

// catchupWait is the wait before the retry after attempt, counting from zero:
// the backoff doubled per attempt, capped.
func catchupWait(attempt int) time.Duration {
	d := catchupBackoff
	for i := 0; i < attempt; i++ {
		if d >= catchupBackoffCap/2 {
			return catchupBackoffCap
		}
		d *= 2
	}
	return d
}
