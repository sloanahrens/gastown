package registry

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/diskmaint"
)

// ErrDeferred reports that an apply left the registry alone because another run
// holds the lock that serializes deletes with pushes. The registry package does
// not import polecatimage, so the caller wraps polecatimage.ErrLockHeld in this
// sentinel, and Apply reads any error from Config.Lock that wraps it as a
// deferral rather than a failure.
var ErrDeferred = errors.New("registry apply deferred")

// errNoLedger reports a target built without a ledger. Every apply must leave a
// record, so a run that cannot write one does not start.
var errNoLedger = errors.New("registry apply: no ledger configured")

// errNotRun reports a Config.Lock that reported success without running the
// deletes it was given: the run did nothing, so it must not read as an apply.
var errNotRun = errors.New("registry apply: the lock returned without running the deletes")

// actionDelete is the only action kind a plan for this target carries; the
// planner writes it and Apply refuses anything else.
const actionDelete = "delete-manifest"

// Apply carries out a plan: it deletes each named manifest by digest, keeps
// going when one delete fails, and records the run as one ledger line. The line
// carries how long the run took and the target's size, measured before the
// first delete and again after the collect, both inside the lock; a size read
// that fails is recorded in the line's errors and leaves its field absent.
//
// The deletes run inside Config.Lock — the lock every push holds — so a delete
// cannot race a push. A lock another run holds defers the whole run: nothing is
// deleted, Result.Deferred says why, and the ledger line records the deferral.
// Config.Lock nil means the caller already holds the lock.
//
// A refused plan, and an empty one, have nothing to delete: Apply records that
// and returns before taking the lock, so it reads no size.
func (t *Target) Apply(ctx context.Context, plan diskmaint.Plan) (diskmaint.Result, error) {
	result := diskmaint.Result{Target: t.Name()}
	if t.cfg.Ledger == nil {
		return result, errNoLedger
	}
	started := time.Now()
	if t.collectOnly && !allCollectActions(plan.Actions) {
		// A collect-only target makes no deletes, so a plan that asks for one
		// is refused before the lock is taken, and the refusal is recorded.
		err := fmt.Errorf("%s apply: the plan holds an action that is not %s", collectTarget, actionCollect)
		return result, errors.Join(err, t.record(plan, result, []string{err.Error()}, started, nil, nil))
	}
	if plan.Refused != "" || len(plan.Actions) == 0 {
		return result, t.record(plan, result, nil, started, nil, nil)
	}

	var errs []string
	var before, after *int64
	var stopped error
	ran := false
	body := func(ctx context.Context) error {
		ran = true
		if t.collectOnly {
			// A collect-only target has no size to read: its Measure refuses,
			// so the line records the duration alone.
			errs = t.gc(ctx, &result)
			return nil
		}
		var note string
		before, note = t.measureBytes(ctx, "before")
		if note != "" {
			errs = append(errs, note)
		}
		var deleteErrs []string
		deleteErrs, stopped = t.deleteAll(ctx, plan.Actions, &result)
		errs = append(errs, deleteErrs...)
		// The collect reclaims what deletes freed, so it is due only when one
		// succeeded; a run that deleted nothing leaves the collect to the
		// registry-collect target.
		if len(result.Done) > 0 {
			errs = append(errs, t.gc(ctx, &result)...)
		}
		after, note = t.measureBytes(ctx, "after")
		if note != "" {
			errs = append(errs, note)
		}
		return nil
	}

	// The body's outcome is recorded whatever the lock does afterwards: a
	// release that fails must not hide the deletes that already happened.
	lockErr := t.locked(ctx, body)
	err := stopped
	switch {
	case lockErr == nil && ran:
	case !ran && errors.Is(lockErr, ErrDeferred):
		result.Deferred = lockErr.Error()
	case !ran && lockErr == nil:
		errs = append(errs, errNotRun.Error())
		err = errNotRun
	default:
		errs = append(errs, "lock: "+lockErr.Error())
		err = errors.Join(err, lockErr)
	}
	if recErr := t.record(plan, result, errs, started, before, after); recErr != nil {
		err = errors.Join(err, recErr)
	}
	return result, err
}

// locked runs fn through Config.Lock, or directly when the caller already holds
// the lock.
func (t *Target) locked(ctx context.Context, fn func(context.Context) error) error {
	if t.cfg.Lock == nil {
		return fn(ctx)
	}
	return t.cfg.Lock(ctx, fn)
}

// deleteAll applies the actions in order and returns the errors to record. One
// failed delete does not stop the run: it becomes a Failure and the rest are
// attempted. ErrDeletesDisabled is the exception — the registry turned deletes
// off, so the actions after it are counted and the run stops.
func (t *Target) deleteAll(ctx context.Context, actions []diskmaint.Action, result *diskmaint.Result) (errs []string, stopped error) {
	for i, action := range actions {
		repo, digest, err := actionRef(action)
		if err != nil {
			// A ref that fails validation is plan text nobody checked, so the
			// record names the action's position rather than quoting it.
			result.Failed = append(result.Failed, diskmaint.Failure{Action: action, Err: err.Error()})
			errs = append(errs, fmt.Sprintf("action %d: %v", i+1, err))
			continue
		}
		if err := t.client.DeleteManifest(ctx, repo, digest); err != nil {
			result.Failed = append(result.Failed, diskmaint.Failure{Action: action, Err: err.Error()})
			errs = append(errs, "delete "+action.Ref+": "+err.Error())
			if errors.Is(err, ErrDeletesDisabled) {
				errs = append(errs, fmt.Sprintf("deletes disabled: %d of %d actions not attempted", len(actions)-i-1, len(actions)))
				return errs, fmt.Errorf("delete %s: %w", action.Ref, ErrDeletesDisabled)
			}
			continue
		}
		result.Done = append(result.Done, action)
		result.BytesFreed += action.Bytes
	}
	return errs, nil
}

// actionRef splits an action's "repo@sha256:..." ref and validates both halves
// before either reaches a URL path, so a name the registry should never hear
// fails here and sends no request. The refusal does not quote the ref: it is
// plan text no validator has passed.
func actionRef(action diskmaint.Action) (repo, digest string, err error) {
	if action.Kind != actionDelete {
		return "", "", fmt.Errorf("action kind %q is not %s", action.Kind, actionDelete)
	}
	repo, digest, ok := strings.Cut(action.Ref, "@")
	if !ok || !ValidRepo(repo) || !ValidDigest(digest) {
		return "", "", fmt.Errorf("ref is not repo@sha256:<64 hex>: %w", ErrBadName)
	}
	return repo, digest, nil
}

// measureBytes reads the target's size for the ledger line's bytes_before or
// bytes_after field, returning the line to record when the read fails. A failed
// read leaves the field absent and changes nothing the run does: the sizes are a
// record, not a gate on the deletes. A caller's context that is already done
// reads no size, since the request could not complete and the run is over.
func (t *Target) measureBytes(ctx context.Context, when string) (size *int64, errLine string) {
	if ctx.Err() != nil {
		return nil, ""
	}
	m, err := t.Measure(ctx)
	if err != nil {
		return nil, "bytes " + when + ": " + err.Error()
	}
	return &m.Used, ""
}

// record appends the run's one ledger line, with how long the run took and the
// sizes it read (nil for a size the run did not read).
func (t *Target) record(plan diskmaint.Plan, result diskmaint.Result, errs []string, started time.Time, before, after *int64) error {
	durationMS := time.Since(started).Milliseconds()
	err := t.cfg.Ledger.Append(diskmaint.LedgerEntry{
		TS:          time.Now().UTC(),
		Target:      t.Name(),
		Mode:        "apply",
		Planned:     len(plan.Actions),
		Done:        len(result.Done),
		BytesFreed:  result.BytesFreed,
		DurationMS:  &durationMS,
		BytesBefore: before,
		BytesAfter:  after,
		Refused:     plan.Refused,
		Deferred:    result.Deferred,
		Errors:      errs,
	})
	if err != nil {
		return fmt.Errorf("record the apply: %w", err)
	}
	return nil
}
