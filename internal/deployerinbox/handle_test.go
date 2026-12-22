package deployerinbox_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/clusterapproval"
	"github.com/steveyegge/gastown/internal/deployerinbox"
)

// handleRequestID is the id of the request each Handle test runs, in the shape
// ParseRequest accepts.
const handleRequestID = "20261119T161530Z-89abcdef"

// handleNow is the moment each Handle test passes, so the answer's time is
// exact.
var handleNow = time.Date(2026, 11, 19, 16, 15, 30, 0, time.UTC)

// handlePlan returns a valid plan: a real cluster, a 64-character lower-case
// hash and the phases in their only order.
func handlePlan() clusterapproval.Plan {
	return clusterapproval.Plan{
		Cluster:  clusterapproval.ClusterControl,
		SHA256:   strings.Repeat("a1", 32),
		Phases:   []string{"policy", "workloads"},
		Versions: map[string]string{"Deployment/control/gt": "7"},
	}
}

// handleToken is built from parts: no token-shaped literal in this file.
var handleToken = "AK" + "IA" + strings.Repeat("Q", 16)

// handleRecord returns the broker's approval record for plan, valid at
// handleNow.
func handleRecord(plan clusterapproval.Plan) clusterapproval.Record {
	return clusterapproval.Record{
		Act:        clusterapproval.ActApplyPlan,
		Cluster:    plan.Cluster,
		PlanSHA256: plan.SHA256,
		ProposalID: "0f0f0f0f0f0f",
		ApprovedAt: handleNow.Add(-time.Minute),
		ExpiresAt:  handleNow.Add(time.Minute),
	}
}

// fakeSteps is Steps in memory, recording the calls Handle made in order, what
// it handed Apply and the proposal it wrote, so a test sees the sequence and
// every step it skips.
type fakeSteps struct {
	plan        clusterapproval.Plan
	planErr     error
	readPlanErr error
	writeErr    error
	live        map[string]string
	liveErr     error
	applyErr    error
	record      clusterapproval.Record
	recordErr   error
	rollbackErr error

	// afterLive runs at the end of LiveVersions, so a test can move the files or
	// the live versions between the verify and the apply.
	afterLive func()

	calls       []string
	proposal    []byte
	proposalID  string
	recordID    string
	appliedPlan clusterapproval.Plan
	appliedLive map[string]string
	// rolledBackPlan is the plan value Handle handed Rollback.
	rolledBackPlan clusterapproval.Plan
}

func (f *fakeSteps) Plan(_ context.Context, name string) (clusterapproval.Plan, error) {
	f.calls = append(f.calls, "Plan "+name)
	return f.plan, f.planErr
}

func (f *fakeSteps) ReadPlan(_ context.Context, name string) (clusterapproval.Plan, error) {
	f.calls = append(f.calls, "ReadPlan "+name)
	return f.plan, f.readPlanErr
}

func (f *fakeSteps) WriteProposal(_ context.Context, name string, proposal []byte, id string) error {
	f.calls = append(f.calls, "WriteProposal "+name)
	f.proposal = append([]byte(nil), proposal...)
	f.proposalID = id
	return f.writeErr
}

func (f *fakeSteps) LiveVersions(_ context.Context, _ clusterapproval.Plan) (map[string]string, error) {
	f.calls = append(f.calls, "LiveVersions")
	live := maps.Clone(f.live)
	if f.afterLive != nil {
		f.afterLive()
	}
	return live, f.liveErr
}

// Apply keeps the contract of Steps.Apply: it re-derives the files' digest and
// re-reads the live versions, and refuses a moved one before applying anything.
func (f *fakeSteps) Apply(_ context.Context, _ string, verified clusterapproval.Plan, verifiedLive map[string]string) error {
	f.calls = append(f.calls, "Apply")
	f.appliedPlan = verified
	f.appliedLive = maps.Clone(verifiedLive)
	if f.plan.SHA256 != verified.SHA256 {
		return fmt.Errorf("the files' digest is no longer %s: %w", verified.SHA256, deployerinbox.ErrApplyRefused)
	}
	for _, key := range slices.Sorted(maps.Keys(verified.Versions)) {
		if f.live[key] != verifiedLive[key] {
			return fmt.Errorf("the live version of %q moved: %w", key, deployerinbox.ErrApplyRefused)
		}
	}
	return f.applyErr
}

func (f *fakeSteps) ReadRecord(_ context.Context, id string) (clusterapproval.Record, error) {
	f.calls = append(f.calls, "ReadRecord "+id)
	f.recordID = id
	return f.record, f.recordErr
}

func (f *fakeSteps) Rollback(_ context.Context, name string, verified clusterapproval.Plan) error {
	f.calls = append(f.calls, "Rollback "+name)
	f.rolledBackPlan = verified
	return f.rollbackErr
}

// warningSteps is Steps in memory that also implements deployerinbox.Warner; a
// bare fakeSteps does not, so the non-Warner row is unchanged (gt-4lmpxs).
type warningSteps struct {
	*fakeSteps
	warning string
}

func (w *warningSteps) Warning() string { return w.warning }

// NotUndone reports nothing undone: these rows test warning propagation, and a
// runner without the reporter would add the unreported notice to the answer
// (gt-tdvkz4).
func (w *warningSteps) NotUndone(context.Context, string) ([]string, error) { return nil, nil }

// TestHandleAppendsAStepWarning: a step's Warning reaches only a successful answer (gt-4lmpxs).
func TestHandleAppendsAStepWarning(t *testing.T) {
	t.Parallel()

	const warning = "the gt-deployer-apply credential expires 2026-12-16T12:00:00Z; reissue it with the gt-negjz0 sitting before then"
	plan := handlePlan()
	_, id, err := clusterapproval.NewProposal(plan)
	if err != nil {
		t.Fatalf("NewProposal(%+v) = %v, want a valid plan to have a proposal", plan, err)
	}
	ready := func() *fakeSteps {
		return &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: handleRecord(plan)}
	}
	cases := []struct {
		name   string
		steps  deployerinbox.Steps
		kind   string
		status string
		detail string
	}{
		{"proposed", &warningSteps{fakeSteps: &fakeSteps{plan: plan}, warning: warning}, deployerinbox.KindPlan, deployerinbox.StatusProposed, fmt.Sprintf("proposal %s awaits approval; %s", id, warning)},
		{"applied", &warningSteps{fakeSteps: ready(), warning: warning}, deployerinbox.KindApply, deployerinbox.StatusApplied, warning},
		{"rolled-back", &warningSteps{fakeSteps: ready(), warning: warning}, deployerinbox.KindRollback, deployerinbox.StatusRolledBack, warning},
		{"refused", &warningSteps{fakeSteps: ready(), warning: warning}, "", deployerinbox.StatusRefused, fmt.Sprintf("the kind %q is not handled", "")},
		{"failed", &warningSteps{fakeSteps: &fakeSteps{planErr: errors.New("read the plan directory")}, warning: warning}, deployerinbox.KindApply, deployerinbox.StatusFailed, "the plan step failed"},
		{"an empty warning", &warningSteps{fakeSteps: ready(), warning: ""}, deployerinbox.KindApply, deployerinbox.StatusApplied, ""},
		{"not a Warner", ready(), deployerinbox.KindApply, deployerinbox.StatusApplied, ""},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := deployerinbox.Request{ID: handleRequestID, Kind: tc.kind, Plan: "p"}
			answer := deployerinbox.Handle(context.Background(), tc.steps, req, handleNow)
			if answer.Status != tc.status || answer.Detail != tc.detail {
				t.Errorf("answer = %q %q, want %q %q", answer.Status, answer.Detail, tc.status, tc.detail)
			}
		})
	}
}

// holdSteps is fakeSteps that also takes the request's daemon_hold statement.
type holdSteps struct {
	*fakeSteps
	holds []string
}

func (h *holdSteps) SetDaemonHold(statement string) {
	h.holds = append(h.holds, statement)
	h.calls = append(h.calls, "SetDaemonHold")
}

// TestHandlePassesTheDaemonHoldToTheSteps: Handle gives the statement to a step that takes it before Plan, and refuses one a step cannot take (gt-4u4upr).
func TestHandlePassesTheDaemonHoldToTheSteps(t *testing.T) {
	t.Parallel()
	const hold = "hold landings until the staging check passes"
	plan := handlePlan()
	ready := func() *fakeSteps {
		return &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: handleRecord(plan)}
	}
	cases := []struct {
		name, kind, hold, status string
		steps                    *holdSteps
	}{
		{"a plan", deployerinbox.KindPlan, hold, deployerinbox.StatusProposed, &holdSteps{fakeSteps: &fakeSteps{plan: plan}}},
		{"an apply", deployerinbox.KindApply, hold, deployerinbox.StatusApplied, &holdSteps{fakeSteps: ready()}},
		{"a rollback", deployerinbox.KindRollback, hold, deployerinbox.StatusRolledBack, &holdSteps{fakeSteps: ready()}},
		{"no statement", deployerinbox.KindPlan, "", deployerinbox.StatusProposed, &holdSteps{fakeSteps: &fakeSteps{plan: plan}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answer := deployerinbox.Handle(context.Background(), tc.steps, deployerinbox.Request{ID: handleRequestID, Kind: tc.kind, Plan: "p", DaemonHold: tc.hold}, handleNow)
			if answer.Status != tc.status {
				t.Errorf("status = %q, want %q; detail %q", answer.Status, tc.status, answer.Detail)
			}
			if !slices.Equal(tc.steps.holds, []string{tc.hold}) {
				t.Errorf("SetDaemonHold saw %q, want once with %q", tc.steps.holds, tc.hold)
			}
			readStep := "Plan p"
			if tc.kind == deployerinbox.KindRollback {
				readStep = "ReadPlan p"
			}
			if len(tc.steps.calls) < 2 || tc.steps.calls[0] != "SetDaemonHold" || tc.steps.calls[1] != readStep {
				t.Errorf("calls = %v, want SetDaemonHold before %s", tc.steps.calls, readStep)
			}
		})
	}
	steps := &fakeSteps{plan: plan}
	answer := deployerinbox.Handle(context.Background(), steps, deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindPlan, Plan: "p", DaemonHold: hold}, handleNow)
	if answer.Status != deployerinbox.StatusRefused || answer.Detail != "the request carries a daemon_hold statement and this runner cannot take it; nothing was planned" {
		t.Errorf("answer = %q %q, want refused naming daemon_hold and saying nothing was planned", answer.Status, answer.Detail)
	}
	if len(steps.calls) != 0 {
		t.Errorf("calls = %v, want no step run", steps.calls)
	}
}

func TestDeployerInboxHandlePlan(t *testing.T) {
	t.Parallel()

	t.Run("proposes a valid plan", func(t *testing.T) {
		t.Parallel()

		plan := handlePlan()
		wantProposal, wantID, err := clusterapproval.NewProposal(plan)
		if err != nil {
			t.Fatalf("NewProposal(%+v) = %v, want a valid plan to have a proposal", plan, err)
		}
		steps := &fakeSteps{plan: plan}
		req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindPlan, Plan: "2026-11-19-first"}

		answer := deployerinbox.Handle(context.Background(), steps, req, handleNow)

		if answer.ID != req.ID || !answer.At.Equal(handleNow) {
			t.Errorf("answer names %q at %s, want %q at %s", answer.ID, answer.At, req.ID, handleNow)
		}
		if answer.Status != deployerinbox.StatusProposed {
			t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusProposed, answer.Detail)
		}
		if answer.PlanSHA256 != plan.SHA256 {
			t.Errorf("plan_sha256 = %q, want the plan's full hash %q", answer.PlanSHA256, plan.SHA256)
		}
		wantCalls := []string{"Plan " + req.Plan, "WriteProposal " + req.Plan}
		if !slices.Equal(steps.calls, wantCalls) {
			t.Errorf("calls = %v, want %v: a plan applies nothing", steps.calls, wantCalls)
		}
		if string(steps.proposal) != string(wantProposal) {
			t.Errorf("wrote the proposal %q, want the canonical proposal %q", steps.proposal, wantProposal)
		}
		if steps.proposalID != wantID {
			t.Errorf("wrote the proposal id %q, want %q", steps.proposalID, wantID)
		}
	})

	t.Run("refuses an invalid plan and writes nothing", func(t *testing.T) {
		t.Parallel()

		badCluster := handlePlan()
		badCluster.Cluster = "staging"
		badPhases := handlePlan()
		badPhases.Phases = []string{"workloads", "policy"}

		cases := []struct {
			name string
			plan clusterapproval.Plan
		}{
			{name: "an invalid cluster", plan: badCluster},
			{name: "an invalid phase order", plan: badPhases},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				_, _, err := clusterapproval.NewProposal(tc.plan)
				if err == nil {
					t.Fatalf("NewProposal(%+v) = nil error, want the plan refused", tc.plan)
				}
				steps := &fakeSteps{plan: tc.plan}
				req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindPlan, Plan: "p"}

				answer := deployerinbox.Handle(context.Background(), steps, req, handleNow)

				if answer.Status != deployerinbox.StatusRefused {
					t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusRefused, answer.Detail)
				}
				if answer.Detail != err.Error() {
					t.Errorf("detail = %q, want the reason %q", answer.Detail, err.Error())
				}
				if want := []string{"Plan p"}; !slices.Equal(steps.calls, want) {
					t.Errorf("calls = %v, want %v: an invalid plan writes nothing", steps.calls, want)
				}
				if steps.proposal != nil || steps.proposalID != "" {
					t.Errorf("wrote the proposal %q with id %q, want nothing written", steps.proposal, steps.proposalID)
				}
			})
		}
	})
}

func TestDeployerInboxHandleApply(t *testing.T) {
	t.Parallel()

	t.Run("applies the verified plan and live versions", func(t *testing.T) {
		t.Parallel()

		plan := handlePlan()
		_, id, err := clusterapproval.NewProposal(plan)
		if err != nil {
			t.Fatalf("NewProposal(%+v) = %v, want a valid plan to have a proposal", plan, err)
		}
		steps := &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: handleRecord(plan)}
		req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindApply, Plan: "p"}

		answer := deployerinbox.Handle(context.Background(), steps, req, handleNow)

		if answer.ID != req.ID || !answer.At.Equal(handleNow) {
			t.Errorf("answer names %q at %s, want %q at %s", answer.ID, answer.At, req.ID, handleNow)
		}
		if answer.Status != deployerinbox.StatusApplied {
			t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusApplied, answer.Detail)
		}
		if answer.PlanSHA256 != plan.SHA256 {
			t.Errorf("plan_sha256 = %q, want the plan's full hash %q", answer.PlanSHA256, plan.SHA256)
		}
		wantCalls := []string{"Plan p", "ReadRecord " + id, "LiveVersions", "Apply"}
		if !slices.Equal(steps.calls, wantCalls) {
			t.Errorf("calls = %v, want %v: the plan is rendered once and only the verified plan is applied", steps.calls, wantCalls)
		}
		if steps.recordID != id {
			t.Errorf("read the record of proposal %q, want %q", steps.recordID, id)
		}
		if !reflect.DeepEqual(steps.appliedPlan, plan) {
			t.Errorf("Apply was handed the plan %+v, want the verified plan %+v", steps.appliedPlan, plan)
		}
		if !maps.Equal(steps.appliedLive, plan.Versions) {
			t.Errorf("Apply was handed the live versions %v, want the verified %v", steps.appliedLive, plan.Versions)
		}
	})

	t.Run("refuses a plan that is not a proposal", func(t *testing.T) {
		t.Parallel()

		badPlan := handlePlan()
		badPlan.Cluster = "staging"
		_, _, wantErr := clusterapproval.NewProposal(badPlan)
		if wantErr == nil {
			t.Fatalf("NewProposal(%+v) = nil error, want the plan refused", badPlan)
		}
		steps := &fakeSteps{plan: badPlan, live: maps.Clone(badPlan.Versions), record: handleRecord(badPlan)}
		req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindApply, Plan: "p"}

		answer := deployerinbox.Handle(context.Background(), steps, req, handleNow)

		if answer.Status != deployerinbox.StatusRefused {
			t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusRefused, answer.Detail)
		}
		if answer.Detail != wantErr.Error() {
			t.Errorf("detail = %q, want the reason %q", answer.Detail, wantErr.Error())
		}
		if want := []string{"Plan p"}; !slices.Equal(steps.calls, want) {
			t.Errorf("calls = %v, want %v: a plan without a proposal reads no record and applies nothing", steps.calls, want)
		}
		if steps.appliedPlan.SHA256 != "" || steps.appliedLive != nil {
			t.Errorf("Apply was handed %+v and %v, want nothing applied", steps.appliedPlan, steps.appliedLive)
		}
	})
}

func TestDeployerInboxHandlePlanChangesBetweenVerifyAndApply(t *testing.T) {
	t.Parallel()

	plan := handlePlan()
	changed := plan
	changed.SHA256 = strings.Repeat("b2", 32)
	steps := &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: handleRecord(plan)}
	// The files change after LiveVersions, which Handle calls before Verify, so
	// Verify still checks the plan Handle rendered and Apply re-derives another.
	steps.afterLive = func() { steps.plan = changed }
	req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindApply, Plan: "p"}

	answer := deployerinbox.Handle(context.Background(), steps, req, handleNow)

	if answer.Status != deployerinbox.StatusRefused {
		t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusRefused, answer.Detail)
	}
	if answer.Detail != deployerinbox.ErrApplyRefused.Error() {
		t.Errorf("detail = %q, want the fixed refusal %q, not the callee's text", answer.Detail, deployerinbox.ErrApplyRefused.Error())
	}
	planCalls := 0
	for _, call := range steps.calls {
		if call == "Plan p" {
			planCalls++
		}
	}
	if planCalls != 1 {
		t.Errorf("Plan was called %d times in %v, want once: the plan applied is the plan verified", planCalls, steps.calls)
	}
	if !slices.Contains(steps.calls, "Apply") {
		t.Errorf("calls = %v, want Apply to have refused the moved files", steps.calls)
	}
	if !reflect.DeepEqual(steps.appliedPlan, plan) {
		t.Errorf("Apply was handed the plan %+v, want the verified plan %+v", steps.appliedPlan, plan)
	}
}

// TestDeployerInboxHandleLiveChangesBeforeApply: a live version that moves after Verify read it is refused by Apply, and Apply is handed the verified live versions, not a re-read map.
func TestDeployerInboxHandleLiveChangesBeforeApply(t *testing.T) {
	t.Parallel()

	plan := handlePlan()
	_, id, err := clusterapproval.NewProposal(plan)
	if err != nil {
		t.Fatalf("NewProposal(%+v) = %v, want a valid plan to have a proposal", plan, err)
	}
	steps := &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: handleRecord(plan)}
	// The object moves after LiveVersions has returned the value Verify checks,
	// so Verify passes and Apply sees the moved version.
	steps.afterLive = func() { steps.live["Deployment/control/gt"] = "8" }
	req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindApply, Plan: "p"}

	answer := deployerinbox.Handle(context.Background(), steps, req, handleNow)

	if answer.Status != deployerinbox.StatusRefused {
		t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusRefused, answer.Detail)
	}
	if answer.Detail != deployerinbox.ErrApplyRefused.Error() {
		t.Errorf("detail = %q, want the fixed refusal %q, not the callee's text", answer.Detail, deployerinbox.ErrApplyRefused.Error())
	}
	wantCalls := []string{"Plan p", "ReadRecord " + id, "LiveVersions", "Apply"}
	if !slices.Equal(steps.calls, wantCalls) {
		t.Errorf("calls = %v, want %v: live versions are read once, and Apply refuses the move", steps.calls, wantCalls)
	}
	if !maps.Equal(steps.appliedLive, plan.Versions) {
		t.Errorf("Apply was handed the live versions %v, want the verified %v, not a re-read map", steps.appliedLive, plan.Versions)
	}
}

func TestDeployerInboxHandleApplyFails(t *testing.T) {
	t.Parallel()

	plan := handlePlan()
	_, id, err := clusterapproval.NewProposal(plan)
	if err != nil {
		t.Fatalf("NewProposal(%+v) = %v, want a valid plan to have a proposal", plan, err)
	}
	cases := []struct {
		name   string
		steps  *fakeSteps
		calls  []string
		detail string
		cause  string
	}{
		{
			name:   "the plan step errors",
			steps:  &fakeSteps{planErr: errors.New("read the plan directory")},
			calls:  []string{"Plan p"},
			detail: "the plan step failed",
			cause:  "read the plan directory",
		},
		{
			name:   "the record cannot be read",
			steps:  &fakeSteps{plan: plan, recordErr: errors.New("open the record")},
			calls:  []string{"Plan p", "ReadRecord " + id},
			detail: "reading the approval record failed",
			cause:  "open the record",
		},
		{
			name:   "the live versions cannot be read",
			steps:  &fakeSteps{plan: plan, record: handleRecord(plan), liveErr: errors.New("list the objects")},
			calls:  []string{"Plan p", "ReadRecord " + id, "LiveVersions"},
			detail: "reading the live versions failed",
			cause:  "list the objects",
		},
		{
			name:   "the apply fails",
			steps:  &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: handleRecord(plan), applyErr: errors.New("kubectl: " + handleToken)},
			calls:  []string{"Plan p", "ReadRecord " + id, "LiveVersions", "Apply"},
			detail: "the apply failed",
			cause:  "kubectl: " + handleToken,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindApply, Plan: "p"}

			answer := deployerinbox.Handle(context.Background(), tc.steps, req, handleNow)

			if answer.Status != deployerinbox.StatusFailed {
				t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusFailed, answer.Detail)
			}
			if answer.Detail != tc.detail || strings.Contains(answer.Detail, tc.cause) || strings.Contains(answer.Detail, handleToken) {
				t.Errorf("detail = %q, want the fixed text %q and none of the step's error", answer.Detail, tc.detail)
			}
			if answer.Err == nil || answer.Err.Error() != tc.cause {
				t.Errorf("Err = %v, want the step's error %q outside the file", answer.Err, tc.cause)
			}
			if !slices.Equal(tc.steps.calls, tc.calls) {
				t.Errorf("calls = %v, want %v: no step runs after a failure", tc.steps.calls, tc.calls)
			}
		})
	}
}

func TestDeployerInboxHandleRefuses(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		kind string
	}{
		{name: "an empty kind", kind: ""},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			steps := &fakeSteps{plan: handlePlan()}
			req := deployerinbox.Request{ID: handleRequestID, Kind: tc.kind, Plan: "p"}

			answer := deployerinbox.Handle(context.Background(), steps, req, handleNow)

			if answer.Status != deployerinbox.StatusRefused {
				t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusRefused, answer.Detail)
			}
			if want := fmt.Sprintf("the kind %q is not handled", tc.kind); answer.Detail != want {
				t.Errorf("detail = %q, want the reason %q", answer.Detail, want)
			}
			if len(steps.calls) != 0 {
				t.Errorf("calls = %v, want no step for an unhandled kind", steps.calls)
			}
			if steps.proposal != nil || steps.proposalID != "" {
				t.Errorf("wrote the proposal %q with id %q, want nothing written", steps.proposal, steps.proposalID)
			}
		})
	}

	plan := handlePlan()
	_, id, err := clusterapproval.NewProposal(plan)
	if err != nil {
		t.Fatalf("NewProposal(%+v) = %v, want a valid plan to have a proposal", plan, err)
	}
	mismatched := handleRecord(plan)
	mismatched.PlanSHA256 = strings.Repeat("0", len(plan.SHA256))
	expired := handleRecord(plan)
	expired.ExpiresAt = handleNow.Add(-time.Second)
	movedLive := maps.Clone(plan.Versions)
	movedLive["Deployment/control/gt"] = "8"
	applyCases := []struct {
		name   string
		steps  *fakeSteps
		calls  []string
		reason string
	}{
		{
			name:   "the record is missing",
			steps:  &fakeSteps{plan: plan, recordErr: deployerinbox.ErrNoApproval},
			calls:  []string{"Plan p", "ReadRecord " + id},
			reason: fmt.Sprintf("the plan %q is not approved yet: %s", "p", deployerinbox.ErrNoApproval),
		},
		{
			name:   "the record approves another digest",
			steps:  &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: mismatched},
			calls:  []string{"Plan p", "ReadRecord " + id, "LiveVersions"},
			reason: refusedByVerify(t, mismatched, plan, plan.Versions),
		},
		{
			name:   "the record expired",
			steps:  &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: expired},
			calls:  []string{"Plan p", "ReadRecord " + id, "LiveVersions"},
			reason: refusedByVerify(t, expired, plan, plan.Versions),
		},
		{
			name:   "a live version moved before the verify",
			steps:  &fakeSteps{plan: plan, live: movedLive, record: handleRecord(plan)},
			calls:  []string{"Plan p", "ReadRecord " + id, "LiveVersions"},
			reason: refusedByVerify(t, handleRecord(plan), plan, movedLive),
		},
	}
	for _, tc := range applyCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindApply, Plan: "p"}

			answer := deployerinbox.Handle(context.Background(), tc.steps, req, handleNow)

			if answer.Status != deployerinbox.StatusRefused {
				t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusRefused, answer.Detail)
			}
			if answer.Detail != tc.reason {
				t.Errorf("detail = %q, want the reason %q", answer.Detail, tc.reason)
			}
			if !slices.Equal(tc.steps.calls, tc.calls) {
				t.Errorf("calls = %v, want %v: Apply is not reached", tc.steps.calls, tc.calls)
			}
			if tc.steps.appliedPlan.SHA256 != "" || tc.steps.appliedLive != nil {
				t.Errorf("Apply was handed %+v and %v, want nothing applied", tc.steps.appliedPlan, tc.steps.appliedLive)
			}
		})
	}
}

// refusedBy returns the reason err gives, and fails the test when err is nil, so
// each row's reason is one a check really gives.
func refusedBy(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("the check = nil, want the record or plan refused")
	}
	return err.Error()
}

// refusedByVerify returns the reason Verify gives for rec, which must refuse it.
func refusedByVerify(t *testing.T, rec clusterapproval.Record, plan clusterapproval.Plan, live map[string]string) string {
	t.Helper()
	return refusedBy(t, clusterapproval.Verify(rec, plan, live, handleNow))
}

// refusedByVerifyRollback returns the reason VerifyRollback gives for rec, which must refuse it.
func refusedByVerifyRollback(t *testing.T, rec clusterapproval.Record, plan clusterapproval.Plan) string {
	t.Helper()
	return refusedBy(t, clusterapproval.VerifyRollback(rec, plan, handleNow))
}

func TestDeployerInboxHandleFails(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		steps  *fakeSteps
		calls  []string
		detail string
		cause  string
	}{
		{
			name:   "the plan step errors",
			steps:  &fakeSteps{planErr: errors.New("read the plan directory")},
			calls:  []string{"Plan p"},
			detail: "the plan step failed",
			cause:  "read the plan directory",
		},
		{
			name:   "the proposal write errors",
			steps:  &fakeSteps{plan: handlePlan(), writeErr: errors.New("write the proposal file")},
			calls:  []string{"Plan p", "WriteProposal p"},
			detail: "writing the proposal failed",
			cause:  "write the proposal file",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindPlan, Plan: "p"}

			answer := deployerinbox.Handle(context.Background(), tc.steps, req, handleNow)

			if answer.Status != deployerinbox.StatusFailed {
				t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusFailed, answer.Detail)
			}
			if answer.Detail != tc.detail || strings.Contains(answer.Detail, tc.cause) || strings.Contains(answer.Detail, handleToken) {
				t.Errorf("detail = %q, want the fixed text %q and none of the step's error", answer.Detail, tc.detail)
			}
			if answer.Err == nil || answer.Err.Error() != tc.cause {
				t.Errorf("Err = %v, want the step's error %q outside the file", answer.Err, tc.cause)
			}
			if !slices.Equal(tc.steps.calls, tc.calls) {
				t.Errorf("calls = %v, want %v: no step runs after a failure", tc.steps.calls, tc.calls)
			}
		})
	}
}

// credentialDetail is the answer a CredentialError earns: its own text (gt-b1ou9r).
const credentialDetail = "the gt-deployer-apply credential expired 2027-01-06T13:46:00Z; reissue it with the gt-negjz0 sitting (gt town deployer csr --name gt-deployer-apply, then gt town deployer kubeconfig)"

// TestHandleRefusesACredentialError: a step's CredentialError, bare or wrapped, answers refused with its own text; any other step error still answers failed (gt-b1ou9r).
func TestHandleRefusesACredentialError(t *testing.T) {
	t.Parallel()

	plan := handlePlan()
	_, id, err := clusterapproval.NewProposal(plan)
	if err != nil {
		t.Fatalf("NewProposal(%+v) = %v, want a valid plan to have a proposal", plan, err)
	}
	credential := &deployerinbox.CredentialError{Name: "gt-deployer-apply", Problem: "expired 2027-01-06T13:46:00Z"}
	wrapped := fmt.Errorf("kubectl: %w; token=%s", credential, handleToken)
	live := maps.Clone(plan.Versions)
	cases := []struct {
		name   string
		kind   string
		steps  *fakeSteps
		calls  []string
		status string
		detail string
	}{
		{"the plan step errors", deployerinbox.KindPlan, &fakeSteps{planErr: credential}, []string{"Plan p"}, deployerinbox.StatusRefused, credentialDetail},
		{"the plan step errors during an apply", deployerinbox.KindApply, &fakeSteps{planErr: credential}, []string{"Plan p"}, deployerinbox.StatusRefused, credentialDetail},
		{"the record cannot be read", deployerinbox.KindApply, &fakeSteps{plan: plan, recordErr: credential}, []string{"Plan p", "ReadRecord " + id}, deployerinbox.StatusRefused, credentialDetail},
		{"the live versions cannot be read", deployerinbox.KindApply, &fakeSteps{plan: plan, record: handleRecord(plan), liveErr: credential}, []string{"Plan p", "ReadRecord " + id, "LiveVersions"}, deployerinbox.StatusRefused, credentialDetail},
		{"the apply fails", deployerinbox.KindApply, &fakeSteps{plan: plan, live: live, record: handleRecord(plan), applyErr: credential}, applyCalls(id), deployerinbox.StatusRefused, credentialDetail},
		{"the apply fails with a wrapped credential error", deployerinbox.KindApply, &fakeSteps{plan: plan, live: live, record: handleRecord(plan), applyErr: wrapped}, applyCalls(id), deployerinbox.StatusRefused, credentialDetail},
		{"the apply fails with an ordinary error", deployerinbox.KindApply, &fakeSteps{plan: plan, live: live, record: handleRecord(plan), applyErr: errors.New("kubectl: " + handleToken)}, applyCalls(id), deployerinbox.StatusFailed, "the apply failed"},
		{"the rollback fails", deployerinbox.KindRollback, &fakeSteps{plan: plan, live: live, record: handleRecord(plan), rollbackErr: credential}, []string{"ReadPlan p", "ReadRecord " + id, "Rollback p"}, deployerinbox.StatusRefused, credentialDetail},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := deployerinbox.Request{ID: handleRequestID, Kind: tc.kind, Plan: "p"}

			answer := deployerinbox.Handle(context.Background(), tc.steps, req, handleNow)

			if answer.Status != tc.status || answer.Detail != tc.detail {
				t.Errorf("answer = %q %q, want %q %q", answer.Status, answer.Detail, tc.status, tc.detail)
			}
			if strings.Contains(answer.Detail, handleToken) {
				t.Errorf("detail %q carries the wrapper's token; the answer file holds only the error's own text", answer.Detail)
			}
			if !slices.Equal(tc.steps.calls, tc.calls) {
				t.Errorf("calls = %v, want %v: no step runs after the failing one", tc.steps.calls, tc.calls)
			}
		})
	}
}

// TestHandleRefusesARefusalError: a step's RefusalError, bare or wrapped, answers refused with its own text, never the wrapper's; any other step error fails (gt-wmmoty).
func TestHandleRefusesARefusalError(t *testing.T) {
	t.Parallel()

	refusal := &deployerinbox.RefusalError{Text: "the plan rolls an image the deployer does not allow (gt-s3vqzy)"}
	cases := []struct {
		name, status, detail string
		steps                *fakeSteps
	}{
		{"the plan step refuses", deployerinbox.StatusRefused, refusal.Text, &fakeSteps{planErr: refusal}},
		{"the plan step wraps a refusal", deployerinbox.StatusRefused, refusal.Text, &fakeSteps{planErr: fmt.Errorf("kubectl: %w; token=%s", refusal, handleToken)}},
		{"the plan step errors", deployerinbox.StatusFailed, "the plan step failed", &fakeSteps{planErr: errors.New("kubectl: " + handleToken)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindPlan, Plan: "p"}
			answer := deployerinbox.Handle(context.Background(), tc.steps, req, handleNow)

			if answer.Status != tc.status || answer.Detail != tc.detail {
				t.Errorf("answer = %q %q, want %q %q", answer.Status, answer.Detail, tc.status, tc.detail)
			}
		})
	}
}

// applyCalls is the sequence of steps an apply runs before Apply.
func applyCalls(id string) []string {
	return []string{"Plan p", "ReadRecord " + id, "LiveVersions", "Apply"}
}

// TestDeployerInboxHandleApplyRefusesAnUnverifiedPlan: no record, or a record for another digest, is refused and Apply is not reached.
func TestDeployerInboxHandleApplyRefusesAnUnverifiedPlan(t *testing.T) {
	t.Parallel()
	plan := handlePlan()
	_, id, err := clusterapproval.NewProposal(plan)
	if err != nil {
		t.Fatalf("NewProposal(%+v) = %v, want a valid plan to have a proposal", plan, err)
	}
	other := handleRecord(plan)
	other.PlanSHA256 = strings.Repeat("0", len(plan.SHA256))
	cases := []struct {
		name  string
		steps *fakeSteps
		calls []string
	}{
		{"no record is written", &fakeSteps{plan: plan, recordErr: deployerinbox.ErrNoApproval}, []string{"Plan p", "ReadRecord " + id}},
		{"no record is written, the callee wraps its path and a token", &fakeSteps{plan: plan, recordErr: fmt.Errorf("%w: reading /secret/path token=%s", deployerinbox.ErrNoApproval, handleToken)}, []string{"Plan p", "ReadRecord " + id}},
		{"the record approves another digest", &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: other}, []string{"Plan p", "ReadRecord " + id, "LiveVersions"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindApply, Plan: "p"}
			answer := deployerinbox.Handle(context.Background(), tc.steps, req, handleNow)
			if answer.Status != deployerinbox.StatusRefused {
				t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusRefused, answer.Detail)
			}
			if !slices.Equal(tc.steps.calls, tc.calls) {
				t.Errorf("calls = %v, want %v: Apply is not reached", tc.steps.calls, tc.calls)
			}
			if strings.Contains(answer.Detail, "/secret/path") || strings.Contains(answer.Detail, handleToken) {
				t.Errorf("detail = %q, want none of the callee's path or token", answer.Detail)
			}
		})
	}
}

// TestDeployerInboxRollbackRuns: a rollback request with a verified record calls Rollback once, never Apply, and answers rolled-back.
func TestDeployerInboxRollbackRuns(t *testing.T) {
	t.Parallel()

	plan := handlePlan()
	_, id, err := clusterapproval.NewProposal(plan)
	if err != nil {
		t.Fatalf("NewProposal(%+v) = %v, want a valid plan to have a proposal", plan, err)
	}
	steps := &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: handleRecord(plan)}
	req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindRollback, Plan: "p"}

	answer := deployerinbox.Handle(context.Background(), steps, req, handleNow)

	if answer.ID != req.ID || !answer.At.Equal(handleNow) {
		t.Errorf("answer names %q at %s, want %q at %s", answer.ID, answer.At, req.ID, handleNow)
	}
	if answer.Status != deployerinbox.StatusRolledBack {
		t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusRolledBack, answer.Detail)
	}
	if answer.PlanSHA256 != plan.SHA256 {
		t.Errorf("plan_sha256 = %q, want the plan's full hash %q", answer.PlanSHA256, plan.SHA256)
	}
	wantCalls := []string{"ReadPlan p", "ReadRecord " + id, "Rollback p"}
	if !slices.Equal(steps.calls, wantCalls) {
		t.Errorf("calls = %v, want %v: the rollback reads the plan on disk, checks its record, then undoes once and applies nothing", steps.calls, wantCalls)
	}
	if !reflect.DeepEqual(steps.rolledBackPlan, plan) {
		t.Errorf("Rollback was handed the plan %+v, want the verified plan %+v: what is approved is what is undone", steps.rolledBackPlan, plan)
	}
}

// TestDeployerInboxRollbackAfterFailedApply: after a failed apply moved the live versions, a rollback undoes the plan on disk with the apply's plan (gt-7ucfl2).
func TestDeployerInboxRollbackAfterFailedApply(t *testing.T) {
	t.Parallel()

	plan := handlePlan()
	_, id, err := clusterapproval.NewProposal(plan)
	if err != nil {
		t.Fatalf("NewProposal(%+v) = %v, want a valid plan to have a proposal", plan, err)
	}
	steps := &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: handleRecord(plan), applyErr: errors.New("kubectl apply")}
	if a := deployerinbox.Handle(context.Background(), steps, deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindApply, Plan: "p"}, handleNow); a.Status != deployerinbox.StatusFailed || a.Detail != "the apply failed" {
		t.Fatalf("apply = %q %q, want failed with the apply's fixed detail", a.Status, a.Detail)
	}
	// The failed apply moved the live version, and a render of the plan now is refused as an image roll.
	steps.live["Deployment/control/gt"] = "9"
	steps.planErr = errors.New("the rendered plan is an image roll and is refused")
	applied := len(steps.calls)

	answer := deployerinbox.Handle(context.Background(), steps, deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindRollback, Plan: "p"}, handleNow)

	if answer.Status != deployerinbox.StatusRolledBack {
		t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusRolledBack, answer.Detail)
	}
	if got, want := steps.calls[applied:], []string{"ReadPlan p", "ReadRecord " + id, "Rollback p"}; !slices.Equal(got, want) {
		t.Errorf("rollback calls = %v, want %v: the rollback never renders the plan again", got, want)
	}
	if !reflect.DeepEqual(steps.rolledBackPlan, plan) {
		t.Errorf("Rollback was handed %+v, want the apply's plan %+v", steps.rolledBackPlan, plan)
	}
}

// TestDeployerInboxRollbackRefuses: a missing, mismatched, expired or other-cluster record leaves Rollback uncalled and answers refused with the reason.
func TestDeployerInboxRollbackRefuses(t *testing.T) {
	t.Parallel()

	plan := handlePlan()
	_, id, err := clusterapproval.NewProposal(plan)
	if err != nil {
		t.Fatalf("NewProposal(%+v) = %v, want a valid plan to have a proposal", plan, err)
	}
	mismatched := handleRecord(plan)
	mismatched.PlanSHA256 = strings.Repeat("0", len(plan.SHA256))
	expired := handleRecord(plan)
	expired.ExpiresAt = handleNow.Add(-time.Second)
	otherCluster := handleRecord(plan)
	otherCluster.Cluster = clusterapproval.ClusterGTSbx
	badPlan := handlePlan()
	badPlan.Cluster = "nowhere"
	_, _, badErr := clusterapproval.NewProposal(badPlan)
	cases := []struct {
		name   string
		steps  *fakeSteps
		calls  []string
		reason string
	}{
		{
			name:   "the plan is not one a proposal can name",
			steps:  &fakeSteps{plan: badPlan},
			calls:  []string{"ReadPlan p"},
			reason: refusedBy(t, badErr),
		},
		{
			name:   "the record is missing",
			steps:  &fakeSteps{plan: plan, recordErr: deployerinbox.ErrNoApproval},
			calls:  []string{"ReadPlan p", "ReadRecord " + id},
			reason: fmt.Sprintf("the plan %q is not approved yet: %s", "p", deployerinbox.ErrNoApproval),
		},
		{
			name:   "the record approves another digest",
			steps:  &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: mismatched},
			calls:  []string{"ReadPlan p", "ReadRecord " + id},
			reason: refusedByVerifyRollback(t, mismatched, plan),
		},
		{
			name:   "the record expired",
			steps:  &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: expired},
			calls:  []string{"ReadPlan p", "ReadRecord " + id},
			reason: refusedByVerifyRollback(t, expired, plan),
		},
		{
			name:   "the record is for another cluster",
			steps:  &fakeSteps{plan: plan, record: otherCluster},
			calls:  []string{"ReadPlan p", "ReadRecord " + id},
			reason: refusedByVerifyRollback(t, otherCluster, plan),
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindRollback, Plan: "p"}

			answer := deployerinbox.Handle(context.Background(), tc.steps, req, handleNow)

			if answer.Status != deployerinbox.StatusRefused {
				t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusRefused, answer.Detail)
			}
			if answer.Detail != tc.reason {
				t.Errorf("detail = %q, want the reason %q", answer.Detail, tc.reason)
			}
			if !slices.Equal(tc.steps.calls, tc.calls) {
				t.Errorf("calls = %v, want %v: Rollback is not reached", tc.steps.calls, tc.calls)
			}
			if answer.PlanSHA256 != "" {
				t.Errorf("plan_sha256 = %q, want none for a refused rollback", answer.PlanSHA256)
			}
			if tc.steps.rolledBackPlan.SHA256 != "" {
				t.Errorf("Rollback was handed %+v, want nothing undone for a refused rollback", tc.steps.rolledBackPlan)
			}
		})
	}
}

// TestDeployerInboxRollbackNotAuto: a rollback never follows an apply, so a failed or refused apply leaves Rollback uncalled.
func TestDeployerInboxRollbackNotAuto(t *testing.T) {
	t.Parallel()

	plan := handlePlan()
	_, id, err := clusterapproval.NewProposal(plan)
	if err != nil {
		t.Fatalf("NewProposal(%+v) = %v, want a valid plan to have a proposal", plan, err)
	}
	// The live version moves after Verify read it, so Apply refuses it.
	moving := &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: handleRecord(plan)}
	moving.afterLive = func() { moving.live["Deployment/control/gt"] = "8" }
	cases := []struct {
		name   string
		steps  *fakeSteps
		status string
	}{
		{
			name:   "the apply fails",
			steps:  &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: handleRecord(plan), applyErr: errors.New("kubectl apply")},
			status: deployerinbox.StatusFailed,
		},
		{
			name:   "the apply refuses a moved live version",
			steps:  moving,
			status: deployerinbox.StatusRefused,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindApply, Plan: "p"}

			answer := deployerinbox.Handle(context.Background(), tc.steps, req, handleNow)

			if answer.Status != tc.status {
				t.Errorf("status = %q, want %q; detail %q", answer.Status, tc.status, answer.Detail)
			}
			if slices.Contains(tc.steps.calls, "Rollback p") {
				t.Errorf("calls = %v, want no Rollback after a failed or refused apply", tc.steps.calls)
			}
			if !slices.Contains(tc.steps.calls, "Apply") || !slices.Contains(tc.steps.calls, "ReadRecord "+id) {
				t.Errorf("calls = %v, want the apply to have been reached", tc.steps.calls)
			}
		})
	}
}

// notUndoneSteps is fakeSteps that also reports what its rollback left in place.
type notUndoneSteps struct {
	*fakeSteps
	notUndone    []string
	notUndoneErr error
	lastPlan     string
}

func (s *notUndoneSteps) NotUndone(_ context.Context, name string) ([]string, error) {
	s.lastPlan = name
	return s.notUndone, s.notUndoneErr
}

func (s *notUndoneSteps) asked() string { return s.lastPlan }

// warningNotUndoneSteps both reports what its rollback left in place and warns,
// so one answer's detail carries the name list and the warning.
type warningNotUndoneSteps struct {
	*notUndoneSteps
	warning string
}

func (s *warningNotUndoneSteps) Warning() string { return s.warning }
func (s *warningNotUndoneSteps) asked() string   { return s.lastPlan }

// TestDeployerInboxRollbackAnswerNamesWhatItDidNotUndo: a rollback answer names
// what the reporter left in place, cuts a long list, fails fixed on a reporter
// error, floors a name too long to list, and leaves room for a step warning,
// flagging a runner that cannot report.
func TestDeployerInboxRollbackAnswerNamesWhatItDidNotUndo(t *testing.T) {
	t.Parallel()
	plan := handlePlan()
	ready := func() *fakeSteps {
		return &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: handleRecord(plan)}
	}
	// Ten 1000-byte names: at MaxDetailBytes 4096 the detail keeps the first four and ends " and 6 more".
	longNames := make([]string, 10)
	for i := range longNames {
		longNames[i] = "ClusterRole/" + fmt.Sprintf("%03d", i) + strings.Repeat("x", 985)
	}
	const prefix = "rolled back; not undone, restore by hand: "
	reporterErr := errors.New("read the rollback ledger: token=" + handleToken)
	reporting := func(names []string, err error) *notUndoneSteps {
		return &notUndoneSteps{fakeSteps: ready(), notUndone: names, notUndoneErr: err}
	}
	cut := func(t *testing.T, answer deployerinbox.Answer) {
		t.Helper()
		want := prefix + strings.Join(longNames[:4], ", ") + " and 6 more"
		if answer.Detail != want || len(answer.Detail) > deployerinbox.MaxDetailBytes {
			t.Errorf("detail = %q, want %q within %d bytes", answer.Detail, want, deployerinbox.MaxDetailBytes)
		}
		if err := deployerinbox.WriteAnswer(newMemFS(), "/state/answers", answer); err != nil {
			t.Errorf("WriteAnswer = %v, want the cut detail to publish", err)
		}
	}
	// The warning takes bytes from the list's budget: three names fit and seven
	// are left out, one more than the 300-byte-free cut above.
	warning := strings.Repeat("w", 300)
	both := func(t *testing.T, answer deployerinbox.Answer) {
		t.Helper()
		if len(answer.Detail) > deployerinbox.MaxDetailBytes || !strings.HasSuffix(answer.Detail, "; "+warning) || !strings.Contains(answer.Detail, " and 7 more") {
			t.Errorf("detail = %q, want at most %d bytes, ending %q and naming 7 more", answer.Detail, deployerinbox.MaxDetailBytes, "; "+warning)
		}
		if err := deployerinbox.WriteAnswer(newMemFS(), "/state/answers", answer); err != nil {
			t.Errorf("WriteAnswer = %v, want the warned detail to publish", err)
		}
	}
	// 5000 bytes of 2-byte runes: more than MaxDetailBytes on its own, so the
	// backstop must cut it without splitting a rune.
	multibyte := strings.Repeat(string(rune(0x00e9)), 2500)
	longWarning := func(t *testing.T, answer deployerinbox.Answer) {
		t.Helper()
		if len(answer.Detail) > deployerinbox.MaxDetailBytes || !utf8.ValidString(answer.Detail) || !strings.HasPrefix(answer.Detail, prefix) {
			t.Errorf("detail = %q, want at most %d bytes of valid UTF-8 after the prefix", answer.Detail, deployerinbox.MaxDetailBytes)
		}
		if err := deployerinbox.WriteAnswer(newMemFS(), "/state/answers", answer); err != nil {
			t.Errorf("WriteAnswer = %v, want the cut warning to publish", err)
		}
	}
	cases := []struct {
		name                 string
		steps                deployerinbox.Steps
		status, detail, hash string
		err                  error
		check                func(*testing.T, deployerinbox.Answer)
	}{
		{"one name", reporting([]string{"ClusterRole/deployer-policy"}, nil), deployerinbox.StatusRolledBack, prefix + "ClusterRole/deployer-policy", plan.SHA256, nil, nil},
		{"no names", reporting(nil, nil), deployerinbox.StatusRolledBack, "", plan.SHA256, nil, nil},
		{"a list over the limit", reporting(longNames, nil), deployerinbox.StatusRolledBack, "", plan.SHA256, nil, cut},
		{"a reporter error", reporting(nil, reporterErr), deployerinbox.StatusFailed, "reading what the rollback left failed", "", reporterErr, nil},
		{"a steps without the reporter", ready(), deployerinbox.StatusRolledBack, "rolled back; objects not undone are not reported by this runner", plan.SHA256, nil, nil},
		{"a list over the limit with a warning", &warningNotUndoneSteps{notUndoneSteps: reporting(longNames, nil), warning: warning}, deployerinbox.StatusRolledBack, "", plan.SHA256, nil, both},
		{"a warning over the limit", &warningNotUndoneSteps{notUndoneSteps: reporting([]string{"ClusterRole/deployer-policy"}, nil), warning: multibyte}, deployerinbox.StatusRolledBack, "", plan.SHA256, nil, longWarning},
		{"a name over the limit", reporting([]string{strings.Repeat("x", deployerinbox.MaxDetailBytes+1)}, nil), deployerinbox.StatusRolledBack, prefix + "1 objects, not listed here", plan.SHA256, nil, nil},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindRollback, Plan: "p"}
			answer := deployerinbox.Handle(context.Background(), tc.steps, req, handleNow)
			if answer.ID != req.ID || !answer.At.Equal(handleNow) || answer.Status != tc.status || answer.PlanSHA256 != tc.hash {
				t.Errorf("answer = %q %q at %s, want %q %q at %s", answer.ID, answer.Status, answer.At, req.ID, tc.status, handleNow)
			}
			if tc.check != nil {
				tc.check(t, answer)
			} else if answer.Detail != tc.detail {
				t.Errorf("detail = %q, want %q", answer.Detail, tc.detail)
			}
			if tc.err != nil && (!errors.Is(answer.Err, tc.err) || strings.Contains(answer.Detail, tc.err.Error())) {
				t.Errorf("Err = %v, want the reporter's error outside the detail %q", answer.Err, answer.Detail)
			} else if tc.err == nil && answer.Err != nil {
				t.Errorf("Err = %v, want none", answer.Err)
			}
			if ask, ok := tc.steps.(interface{ asked() string }); ok && ask.asked() != req.Plan {
				t.Errorf("NotUndone asked about %q, want %q after the rollback", ask.asked(), req.Plan)
			}
		})
	}
}

// TestDeployerInboxRollbackFails: a failed step answers failed with fixed text, never its own error, and no step runs after it.
func TestDeployerInboxRollbackFails(t *testing.T) {
	t.Parallel()

	plan := handlePlan()
	_, id, err := clusterapproval.NewProposal(plan)
	if err != nil {
		t.Fatalf("NewProposal(%+v) = %v, want a valid plan to have a proposal", plan, err)
	}
	cases := []struct {
		name   string
		steps  *fakeSteps
		calls  []string
		detail string
		cause  string
	}{
		{
			name:   "the plan on disk cannot be read",
			steps:  &fakeSteps{readPlanErr: errors.New("read the plan directory")},
			calls:  []string{"ReadPlan p"},
			detail: "reading the plan on disk failed",
			cause:  "read the plan directory",
		},
		{
			name:   "the record cannot be read",
			steps:  &fakeSteps{plan: plan, recordErr: errors.New("open the record")},
			calls:  []string{"ReadPlan p", "ReadRecord " + id},
			detail: "reading the approval record failed",
			cause:  "open the record",
		},
		{
			name:   "the rollback fails",
			steps:  &fakeSteps{plan: plan, live: maps.Clone(plan.Versions), record: handleRecord(plan), rollbackErr: errors.New("kubectl: " + handleToken)},
			calls:  []string{"ReadPlan p", "ReadRecord " + id, "Rollback p"},
			detail: "the rollback failed",
			cause:  "kubectl: " + handleToken,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := deployerinbox.Request{ID: handleRequestID, Kind: deployerinbox.KindRollback, Plan: "p"}

			answer := deployerinbox.Handle(context.Background(), tc.steps, req, handleNow)

			if answer.Status != deployerinbox.StatusFailed {
				t.Errorf("status = %q, want %q; detail %q", answer.Status, deployerinbox.StatusFailed, answer.Detail)
			}
			if answer.Detail != tc.detail || strings.Contains(answer.Detail, tc.cause) || strings.Contains(answer.Detail, handleToken) {
				t.Errorf("detail = %q, want the fixed text %q and none of the step's error", answer.Detail, tc.detail)
			}
			if answer.Err == nil || answer.Err.Error() != tc.cause {
				t.Errorf("Err = %v, want the step's error %q outside the file", answer.Err, tc.cause)
			}
			if !slices.Equal(tc.steps.calls, tc.calls) {
				t.Errorf("calls = %v, want %v: no step runs after a failure", tc.steps.calls, tc.calls)
			}
		})
	}
}
