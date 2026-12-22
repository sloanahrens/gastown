package deployerinbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/clusterapproval"
)

// ErrNoApproval reports that the broker has written no approval record for a
// proposal; the steps return it and Handle answers the request refused
// (gt-sj8wdq).
var ErrNoApproval = errors.New("deployerinbox: the broker has written no approval record")

// ErrApplyRefused reports that Apply refused to touch the cluster because the
// files it re-derived or a live version it re-read had moved from the verified
// value; Handle answers the request refused rather than failed (gt-sj8wdq).
var ErrApplyRefused = errors.New("deployerinbox: the plan or a live version moved after the verify")

// CredentialError reports that a step cannot use the deployer's credential.
// Handle answers the request refused with its text, which the answer file shows
// (gt-b1ou9r).
type CredentialError struct {
	Name    string // the deployer identity, such as gt-deployer-apply
	Problem string // a fixed phrase, such as "expired 2027-01-06T13:46:00Z"
}

// Error names the credential and how to reissue it.
func (e *CredentialError) Error() string {
	return fmt.Sprintf("the %s credential %s; reissue it with the gt-negjz0 sitting (gt town deployer csr --name %s, then gt town deployer kubeconfig)", e.Name, e.Problem, e.Name)
}

// RefusalError reports a deliberate refusal by a step. Handle answers the request
// refused with Text (gt-wmmoty). Text is a fixed sentence the caller writes with
// no cluster output, path or token: the answer file is world-readable.
type RefusalError struct {
	Text string
}

// Error returns Text.
func (e *RefusalError) Error() string {
	return e.Text
}

// Warner is an optional Steps interface: Warning returns a phrase Handle
// appends to a successful answer's detail, such as a credential near expiry
// (gt-4lmpxs).
type Warner interface {
	Warning() string
}

// NotUndoneReporter is an optional Steps interface: NotUndone returns the names
// ("<Kind>/<name>") the rollback of the plan named name left in place, so
// Handle answers with them rather than a silent rollback (gt-tdvkz4).
type NotUndoneReporter interface {
	NotUndone(ctx context.Context, name string) ([]string, error)
}

// DaemonHoldSetter is an optional Steps interface: SetDaemonHold takes the
// request's daemon_hold statement, or empty, once per request before any other
// step (gt-4u4upr).
type DaemonHoldSetter interface {
	SetDaemonHold(statement string)
}

// Steps is the deployer's work as Handle sequences it, injected so the
// sequence runs in a test without a cluster (gt-v3nzkf).
type Steps interface {
	// Plan renders and hashes the plan named name, reading no approval record.
	Plan(ctx context.Context, name string) (clusterapproval.Plan, error)
	// ReadPlan reads the plan named name as it is on disk: it renders nothing,
	// deletes nothing and reads no broker approval record, which ReadRecord
	// reads (gt-7ucfl2).
	ReadPlan(ctx context.Context, name string) (clusterapproval.Plan, error)
	// WriteProposal writes proposal as the proposal of the plan named name.
	WriteProposal(ctx context.Context, name string, proposal []byte, id string) error
	// LiveVersions returns the live resourceVersion of every object p names.
	LiveVersions(ctx context.Context, p clusterapproval.Plan) (map[string]string, error)
	// Apply applies exactly verified to the cluster whose live versions were
	// verifiedLive; when the files or a verified key's live version have moved
	// since Verify read them, it applies nothing and wraps ErrApplyRefused
	// (gt-sj8wdq).
	Apply(ctx context.Context, name string, verified clusterapproval.Plan, verifiedLive map[string]string) error
	// ReadRecord returns the broker's approval record for proposalID, and
	// ErrNoApproval when it has written none.
	ReadRecord(ctx context.Context, proposalID string) (clusterapproval.Record, error)
	// Rollback undoes the applied plan named name to its recorded revisions, and
	// undoes exactly verified, the plan whose approval record Verify checked: an
	// implementation that finds another plan under name (a different digest) acts
	// on nothing. Handle calls it only for a rollback request whose approval
	// record verified, with the same plan value it hands Apply (gt-iiccy3).
	Rollback(ctx context.Context, name string, verified clusterapproval.Plan) error
}

// Handle runs one inbox request through steps and returns the answer it earns
// (gt-v3nzkf). The apply kind applies only the plan value Verify checked, and
// the rollback kind undoes the plan only on that same verified record
// (gt-iiccy3). Every other kind is refused here. Every answer leaves through
// appendWarning, so a successful one carries a step's warning (gt-4lmpxs).
func Handle(ctx context.Context, steps Steps, req Request, now time.Time) Answer {
	answer := Answer{ID: req.ID, At: now}
	setter, canHold := steps.(DaemonHoldSetter)
	if canHold {
		setter.SetDaemonHold(req.DaemonHold)
	} else if req.DaemonHold != "" {
		return appendWarning(steps, answerRefused(answer, errors.New("the request carries a daemon_hold statement and this runner cannot take it; nothing was planned")))
	}
	switch req.Kind {
	case KindPlan:
		plan, err := steps.Plan(ctx, req.Plan)
		if err != nil {
			return appendWarning(steps, stepAnswer(answer, detailPlanFailed, err))
		}
		proposal, id, err := clusterapproval.NewProposal(plan)
		if err != nil {
			return appendWarning(steps, answerRefused(answer, err))
		}
		if err := steps.WriteProposal(ctx, req.Plan, proposal, id); err != nil {
			return appendWarning(steps, answerFailed(answer, detailWriteFailed, err))
		}
		answer.Status = StatusProposed
		answer.PlanSHA256 = plan.SHA256
		answer.Detail = fmt.Sprintf("proposal %s awaits approval", id)
		return appendWarning(steps, answer)
	case KindApply:
		return appendWarning(steps, handleApply(ctx, steps, req, answer, now))
	case KindRollback:
		return appendWarning(steps, handleRollback(ctx, steps, req, answer, now))
	default:
		return appendWarning(steps, answerRefused(answer, fmt.Errorf("the kind %q is not handled", req.Kind)))
	}
}

// appendWarning adds a step's warning to a successful answer's detail so the
// overseer reads it in the answer file: after the existing detail and a "; ",
// or as the whole detail when the answer has none; a refused or failed answer,
// an empty warning and a non-Warner are unchanged. The answer never passes
// MaxDetailBytes (gt-4lmpxs, gt-tdvkz4): when the detail and warning together
// would, the warning is cut on a UTF-8 rune boundary to the bytes that fit.
func appendWarning(steps Steps, answer Answer) Answer {
	warner, ok := steps.(Warner)
	if !ok || (answer.Status != StatusProposed && answer.Status != StatusApplied && answer.Status != StatusRolledBack) {
		return answer
	}
	warning := warner.Warning()
	if warning == "" {
		return answer
	}
	if answer.Detail == "" {
		answer.Detail = cutToFit(warning, MaxDetailBytes)
		return answer
	}
	const separator = "; "
	room := MaxDetailBytes - len(answer.Detail) - len(separator)
	if room < 0 {
		// The detail alone is over the limit, which notUndoneDetail's budget
		// rules out on the rollback path: add nothing rather than overflow.
		return answer
	}
	answer.Detail += separator + cutToFit(warning, room)
	return answer
}

// handleApply verifies the approval, then hands Apply the plan and live versions
// Verify checked, so what Apply applies is what Verify checked (gt-sj8wdq).
func handleApply(ctx context.Context, steps Steps, req Request, answer Answer, now time.Time) Answer {
	plan, live, answer, ok := verifyApproval(ctx, steps, req, answer, now)
	if !ok {
		return answer
	}
	if err := steps.Apply(ctx, req.Plan, plan, live); err != nil {
		if errors.Is(err, ErrApplyRefused) {
			return answerRefused(answer, ErrApplyRefused)
		}
		return stepAnswer(answer, detailApplyFailed, err)
	}
	answer.Status = StatusApplied
	answer.PlanSHA256 = plan.SHA256
	return answer
}

// handleRollback undoes the plan on disk once its approval record verifies. It
// never renders the plan or compares live versions: an apply has moved the live
// versions, and a render would delete the plan (gt-7ucfl2). Handle reaches it
// for a rollback request alone, so a failed apply never leads to one (gt-iiccy3).
func handleRollback(ctx context.Context, steps Steps, req Request, answer Answer, now time.Time) Answer {
	plan, err := steps.ReadPlan(ctx, req.Plan)
	if err != nil {
		return stepAnswer(answer, detailReadPlanFailed, err)
	}
	record, answer, ok := readRecordFor(ctx, steps, req, plan, answer)
	if !ok {
		return answer
	}
	if err := clusterapproval.VerifyRollback(record, plan, now); err != nil {
		return answerRefused(answer, err)
	}
	if err := steps.Rollback(ctx, req.Plan, plan); err != nil {
		return stepAnswer(answer, detailRollbackFailed, err)
	}
	reporter, ok := steps.(NotUndoneReporter)
	if !ok {
		answer.Status = StatusRolledBack
		answer.PlanSHA256 = plan.SHA256
		answer.Detail = detailNotUndoneUnreported
		return answer
	}
	notUndone, err := reporter.NotUndone(ctx, req.Plan)
	if err != nil {
		return answerFailed(answer, detailNotUndoneFailed, err)
	}
	answer.Status = StatusRolledBack
	answer.PlanSHA256 = plan.SHA256
	// Leave room for the warning appendWarning adds to this answer afterwards.
	budget := MaxDetailBytes
	if warner, ok := steps.(Warner); ok {
		if warning := warner.Warning(); warning != "" {
			budget -= len("; ") + len(warning)
		}
	}
	answer.Detail = notUndoneDetail(notUndone, budget)
	return answer
}

// notUndoneDetail names the objects a rollback left in place within budget
// bytes, so the warning appendWarning appends after it still fits under
// MaxDetailBytes. A list too long stops at the last name that fits and counts
// the rest; when not even one name fits, the detail names the count alone, so
// the loop never forms an index below zero (gt-tdvkz4).
func notUndoneDetail(names []string, budget int) string {
	if len(names) == 0 {
		return ""
	}
	const prefix = "rolled back; not undone, restore by hand: "
	for k := len(names); k >= 1; k-- {
		detail := prefix + strings.Join(names[:k], ", ")
		if k < len(names) {
			detail += fmt.Sprintf(" and %d more", len(names)-k)
		}
		if len(detail) <= budget {
			return detail
		}
	}
	return prefix + fmt.Sprintf("%d objects, not listed here", len(names))
}

// cutToFit returns s cut to at most n bytes, never splitting a UTF-8 rune.
func cutToFit(s string, n int) string {
	if n >= len(s) {
		return s
	}
	if n < 0 {
		n = 0
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// verifyApproval plans once, reads the approval record for that plan, and
// verifies it against the plan and the live versions. It returns the plan and
// the live versions Verify checked, and true; or, when a step or check refuses
// or fails, the answer to send and false. Only handleApply calls it, so Apply
// is never handed a plan Verify did not check (gt-sj8wdq).
func verifyApproval(ctx context.Context, steps Steps, req Request, answer Answer, now time.Time) (clusterapproval.Plan, map[string]string, Answer, bool) {
	plan, err := steps.Plan(ctx, req.Plan)
	if err != nil {
		return clusterapproval.Plan{}, nil, stepAnswer(answer, detailPlanFailed, err), false
	}
	record, answer, ok := readRecordFor(ctx, steps, req, plan, answer)
	if !ok {
		return clusterapproval.Plan{}, nil, answer, false
	}
	live, err := steps.LiveVersions(ctx, plan)
	if err != nil {
		return clusterapproval.Plan{}, nil, stepAnswer(answer, detailLiveFailed, err), false
	}
	if err := clusterapproval.Verify(record, plan, live, now); err != nil {
		return clusterapproval.Plan{}, nil, answerRefused(answer, err), false
	}
	return plan, live, answer, true
}

// readRecordFor derives plan's proposal id and reads the broker's approval
// record for it. When the id or the read refuses or fails, it returns the answer
// to send and false. verifyApproval and handleRollback both read the record
// this way (gt-7ucfl2).
func readRecordFor(ctx context.Context, steps Steps, req Request, plan clusterapproval.Plan, answer Answer) (clusterapproval.Record, Answer, bool) {
	_, id, err := clusterapproval.NewProposal(plan)
	if err != nil {
		return clusterapproval.Record{}, answerRefused(answer, err), false
	}
	record, err := steps.ReadRecord(ctx, id)
	if err != nil {
		if errors.Is(err, ErrNoApproval) {
			// ErrNoApproval's own text, never the callee's wrapping of it.
			return clusterapproval.Record{}, answerRefused(answer, fmt.Errorf("the plan %q is not approved yet: %w", req.Plan, ErrNoApproval)), false
		}
		return clusterapproval.Record{}, stepAnswer(answer, detailRecordFailed, err), false
	}
	return record, answer, true
}

// The detail of a failed step is fixed text naming the step, never the step's
// own error: the answer file sits in a directory others read, and a callee's
// error can carry what it was handling (a kubectl stderr, a path, a token).
const (
	detailPlanFailed     = "the plan step failed"
	detailWriteFailed    = "writing the proposal failed"
	detailRecordFailed   = "reading the approval record failed"
	detailLiveFailed     = "reading the live versions failed"
	detailApplyFailed    = "the apply failed"
	detailRollbackFailed = "the rollback failed"
	detailReadPlanFailed = "reading the plan on disk failed"

	// detailNotUndoneFailed answers a reporter that failed after the rollback
	// ran, so the requester looks; the cause stays out of the answer file.
	// detailNotUndoneUnreported answers a runner that cannot say what it left.
	detailNotUndoneFailed     = "reading what the rollback left failed"
	detailNotUndoneUnreported = "rolled back; objects not undone are not reported by this runner"
)

// answerFailed records that a step errored and nothing further ran (gt-8ghj5q).
func answerFailed(answer Answer, detail string, cause error) Answer {
	answer.Status = StatusFailed
	answer.Detail = detail
	answer.Err = cause
	return answer
}

// answerRefused records that a check refused the request before any write.
func answerRefused(answer Answer, cause error) Answer {
	answer.Status = StatusRefused
	answer.Detail = cause.Error()
	return answer
}

// stepAnswer answers a step that errored. A CredentialError or RefusalError, bare
// or wrapped, is refused with its own text, never the wrapper's; any other error
// fails with the fixed detail (gt-b1ou9r, gt-wmmoty).
func stepAnswer(answer Answer, detail string, err error) Answer {
	var credential *CredentialError
	if errors.As(err, &credential) {
		return answerRefused(answer, credential)
	}
	var refusal *RefusalError
	if errors.As(err, &refusal) {
		return answerRefused(answer, refusal)
	}
	return answerFailed(answer, detail, err)
}
