package cmd

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"maps"
	"math/big"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/clusterapproval"
	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerinbox"
	"github.com/steveyegge/gastown/internal/update"
	"github.com/steveyegge/gastown/internal/workspace"
)

// TestTownDeployerStepsCalls: the plan and apply steps call the plan and apply
// code once with the deployer's kubeconfigs and return its error unchanged, and
// Plan returns the plan the record names (gt-1afrbd).
func TestTownDeployerStepsCalls(t *testing.T) {
	t.Parallel()
	kubeconfigs := stepsKubeconfigs(t)
	name := "2026-11-19-first"
	sentinel := errors.New("the code failed")

	t.Run("Plan calls the plan code once with the deployer's kubeconfigs", func(t *testing.T) {
		t.Parallel()
		state := t.TempDir()
		s := &realSteps{state: state, kubeconfigs: kubeconfigs, now: stepsNow}
		id := strings.Repeat("a1", 32)
		var calls int
		var dir string
		var got planFlags
		s.render = func(_ context.Context, _ update.RunFunc, _ io.Writer, d string, f planFlags) error {
			calls, dir, got = calls+1, d, f
			return writeStepsPlan(t, d, id)
		}

		plan, err := s.Plan(context.Background(), name)

		if err != nil {
			t.Fatalf("Plan = %v", err)
		}
		if calls != 1 || dir != filepath.Join(state, name) || got != kubeconfigs {
			t.Errorf("the plan code ran %d times at %q with %+v, want once at %q with %+v", calls, dir, got, filepath.Join(state, name), kubeconfigs)
		}
		wantVersions := map[string]string{"deployment/gt-system/gt-daemon": "7"}
		if plan.Cluster != clusterapproval.ClusterControl || plan.SHA256 != id || !slices.Equal(plan.Phases, []string{"policy", "workloads"}) || !maps.Equal(plan.Versions, wantVersions) {
			t.Errorf("Plan = %+v, want the plan the record names", plan)
		}
		s.render = func(context.Context, update.RunFunc, io.Writer, string, planFlags) error { return sentinel }
		if _, err := s.Plan(context.Background(), name); err != sentinel {
			t.Errorf("Plan = %v, want the plan code's error unchanged", err)
		}
	})

	t.Run("Apply calls the apply code once with the deployer's kubeconfigs", func(t *testing.T) {
		t.Parallel()
		state, approvals := t.TempDir(), "/d/state/approvals"
		s := &realSteps{state: state, approvals: approvals, kubeconfigs: kubeconfigs, now: stepsNow}
		verified := writeStepsRealPlan(t, filepath.Join(state, name))
		_, id, err := clusterapproval.NewProposal(verified)
		if err != nil {
			t.Fatalf("the verified plan is not a proposal: %v", err)
		}
		var calls int
		var gotDir, approval string
		var got planFlags
		s.kube = func(context.Context, string, []string, string, ...string) (string, int, error) {
			return `{"metadata":{"resourceVersion":"7"}}`, 0, nil
		}
		s.apply = func(_ context.Context, _ update.RunFunc, _ io.Writer, d, a string, f planFlags) error {
			calls, gotDir, approval, got = calls+1, d, a, f
			return sentinel
		}

		err = s.Apply(context.Background(), name, verified, verified.Versions)

		if err != sentinel {
			t.Fatalf("Apply = %v, want the apply code's error unchanged", err)
		}
		if calls != 1 || gotDir != filepath.Join(state, name) || approval != filepath.Join(approvals, id+".json") || got != kubeconfigs {
			t.Errorf("the apply code ran %d times at %q with approval %q and %+v, want once at %q with %q and %+v", calls, gotDir, approval, got, filepath.Join(state, name), filepath.Join(approvals, id+".json"), kubeconfigs)
		}
	})

	t.Run("refuses a plan that is not a directory name or a proposal, and runs no code", func(t *testing.T) {
		t.Parallel()
		for _, bad := range []string{"", ".", "..", "../x", "a/b"} {
			s := &realSteps{state: t.TempDir(), kubeconfigs: kubeconfigs, now: stepsNow}
			called := false
			s.render = func(context.Context, update.RunFunc, io.Writer, string, planFlags) error { called = true; return nil }
			s.apply = func(context.Context, update.RunFunc, io.Writer, string, string, planFlags) error {
				called = true
				return nil
			}
			s.rollback = func(context.Context, update.RunFunc, io.Writer, string, string) error { called = true; return nil }
			if _, err := s.Plan(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "not a plan directory name") {
				t.Errorf("Plan(%q) = %v, want a refusal naming the plan", bad, err)
			}
			if err := s.Apply(context.Background(), bad, clusterapproval.Plan{}, nil); err == nil || !strings.Contains(err.Error(), "not a plan directory name") {
				t.Errorf("Apply(%q) = %v, want a refusal naming the plan", bad, err)
			}
			if err := s.Rollback(context.Background(), bad, clusterapproval.Plan{}); err == nil || !strings.Contains(err.Error(), "not a plan directory name") {
				t.Errorf("Rollback(%q) = %v, want a refusal naming the plan", bad, err)
			}
			if called {
				t.Errorf("the code ran for the name %q, want nothing", bad)
			}
		}
		s := &realSteps{state: t.TempDir(), kubeconfigs: kubeconfigs, now: stepsNow}
		called := false
		s.apply = func(context.Context, update.RunFunc, io.Writer, string, string, planFlags) error {
			called = true
			return nil
		}
		if err := s.Apply(context.Background(), name, clusterapproval.Plan{}, nil); err == nil || !strings.Contains(err.Error(), "no proposal id") {
			t.Errorf("Apply = %v, want a refusal naming the proposal id", err)
		}
		if called {
			t.Error("the apply code ran for a plan that is not a proposal")
		}
	})

	t.Run("Plan reports a plan directory and a plan record it cannot read", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		file := filepath.Join(root, "state-file")
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := (&realSteps{state: file, kubeconfigs: kubeconfigs, now: stepsNow}).Plan(context.Background(), name); err == nil || !strings.Contains(err.Error(), "clear the plan directory") {
			t.Errorf("Plan over a state file = %v, want a refusal naming the plan directory", err)
		}
		dangling := filepath.Join(root, "dangling")
		if err := os.Symlink(filepath.Join(root, "missing"), dangling); err != nil {
			t.Fatal(err)
		}
		if _, err := (&realSteps{state: dangling, kubeconfigs: kubeconfigs, now: stepsNow}).Plan(context.Background(), name); err == nil || !strings.Contains(err.Error(), "make the plan directory") {
			t.Errorf("Plan over a dangling state = %v, want a refusal naming the plan directory", err)
		}
		s := &realSteps{state: t.TempDir(), kubeconfigs: kubeconfigs, now: stepsNow}
		s.render = func(context.Context, update.RunFunc, io.Writer, string, planFlags) error { return nil }
		if _, err := s.Plan(context.Background(), name); err == nil || !strings.Contains(err.Error(), "plan record") {
			t.Errorf("Plan without a plan.json = %v, want a refusal naming the plan record", err)
		}
	})

	t.Run("WriteProposal writes the proposal under the proposals directory", func(t *testing.T) {
		t.Parallel()
		proposals := t.TempDir()
		data := []byte(`{"act":"apply-plan"}`)
		if err := (&realSteps{proposals: proposals}).WriteProposal(context.Background(), name, data, "0123456789ab"); err != nil {
			t.Fatalf("WriteProposal = %v", err)
		}
		if got, err := os.ReadFile(filepath.Join(proposals, "0123456789ab.json")); err != nil || !bytes.Equal(got, data) {
			t.Errorf("the proposal file = %q, %v; want the proposal's bytes", got, err)
		}
	})

	t.Run("newRealSteps takes the deployer's kubeconfigs from --state's parent", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		state := filepath.Join(dir, "state")
		s := newRealSteps(state, filepath.Join(dir, "inbox"), "", "", "")
		want := planFlags{
			policyKubeconfig: filepath.Join(dir, "gt-deployer-policy.kubeconfig"),
			applyKubeconfig:  filepath.Join(dir, "gt-deployer-apply.kubeconfig"),
		}
		if s.kubeconfigs != want {
			t.Errorf("the kubeconfigs = %+v, want %+v", s.kubeconfigs, want)
		}
		if s.proposals != filepath.Join(dir, "proposals") || s.approvals != filepath.Join(dir, "approvals") {
			t.Errorf("the proposals and approvals directories = %q and %q, want both beside the inbox", s.proposals, s.approvals)
		}
		if s.rollback == nil {
			t.Error("newRealSteps does not wire the rollback code")
		}
	})
}

// TestTownDeployerStepsPlanRefusals: a render error that is a plan's refusal by
// design answers refused with its sentence through Plan and Handle; any other
// render error answers failed (gt-s641uc).
func TestTownDeployerStepsPlanRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, status, detail string
		render               error
	}{
		{"an image roll", deployerinbox.StatusRefused, planImageRollRefusal().Error(), planImageRollRefusal()},
		{"an unreviewed Secret", deployerinbox.StatusRefused, "gt town cluster plan: the plan holds Secret gt-sweeps/sweep-runner-token, which deploy/k8s does not review, and Secrets stay operator-created, so no plan.json was written", planUnreviewedSecretRefusal(`Secret gt-sweeps/sweep-runner-token carrying stringData key "token"`)},
		{"another render error", deployerinbox.StatusFailed, "the plan step failed", errors.New("the render failed")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &realSteps{state: t.TempDir(), kubeconfigs: stepsKubeconfigs(t), now: stepsNow}
			s.render = func(context.Context, update.RunFunc, io.Writer, string, planFlags) error { return tc.render }
			req := deployerinbox.Request{ID: "gt-s641uc", Kind: deployerinbox.KindPlan, Plan: "2026-12-18-refused"}
			if answer := deployerinbox.Handle(context.Background(), s, req, stepsNow()); answer.Status != tc.status || answer.Detail != tc.detail {
				t.Errorf("answer = %q %q, want %q %q", answer.Status, answer.Detail, tc.status, tc.detail)
			}
		})
	}
}

// TestTownDeployerStepsDaemonHold: SetDaemonHold hands the trimmed hold statement
// to the plan code, and a plan whose plan.json records it warns with the restart phrase (gt-cgh7wf).
func TestTownDeployerStepsDaemonHold(t *testing.T) {
	t.Parallel()
	const hold = "held by the overseer"
	const phrase = "the daemon pod template changes, so the daemon restarts at apply; landing hold stated by the operator: " + hold
	fresh, near := stepsClock.Add(365*24*time.Hour), stepsClock.Add(2*24*time.Hour)
	tests := []struct {
		name, statement, recordHold, wantFlags, wantWarning string
		notAfter                                            time.Time
		setHold                                             bool
	}{
		{"SetDaemonHold hands the trimmed statement to the render", " " + hold + " ", "", hold, "", fresh, true},
		{"without SetDaemonHold the render gets no statement", "", "", "", "", fresh, false},
		{"a recorded daemon_hold puts the restart phrase in Warning", hold, hold, hold, phrase, fresh, true},
		{"a plan record without daemon_hold adds no phrase", hold, "", hold, "", fresh, true},
		{"the daemon phrase joins a near-expiry credential warning", hold, hold, hold, "the gt-deployer-apply credential expires " + near.UTC().Format(time.RFC3339) + "; reissue it with the gt-negjz0 sitting before then; " + phrase, near, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(stepsTempDir(t), "gt-deployer-apply.kubeconfig")
			stepsWriteKubeconfig(t, path, tc.notAfter)
			s := &realSteps{state: t.TempDir(), kubeconfigs: planFlags{policyKubeconfig: "/d/policy.kubeconfig", applyKubeconfig: path}, now: stepsNow}
			var got planFlags
			s.render = func(_ context.Context, _ update.RunFunc, _ io.Writer, dir string, f planFlags) error {
				got = f
				record := `{"cluster":"control","id":"` + strings.Repeat("a1", 32) + `"`
				if tc.recordHold != "" {
					record += `,"daemon_hold":"` + tc.recordHold + `"`
				}
				record += `,"files":[{"name":"01-priorityclass-x.yaml","phase":"P","sha256":"aa","dry_run":"ok"}]}`
				return os.WriteFile(filepath.Join(dir, planFileName), []byte(record), 0o644)
			}
			if tc.setHold {
				s.SetDaemonHold(tc.statement)
			}
			plan, err := s.Plan(context.Background(), "2026-12-18-plan")
			if err != nil {
				t.Fatalf("Plan = %v", err)
			}
			if plan.DaemonHold != tc.recordHold {
				t.Errorf("Plan.DaemonHold = %q, want the record's %q", plan.DaemonHold, tc.recordHold)
			}
			if got.daemonHold != tc.wantFlags {
				t.Errorf("the render got daemonHold %q, want %q", got.daemonHold, tc.wantFlags)
			}
			if warning := s.Warning(); warning != tc.wantWarning {
				t.Errorf("Warning = %q, want %q", warning, tc.wantWarning)
			}
		})
	}
}

// TestTownDeployerStepsDaemonHoldAcrossPlans: one realSteps runs two Plans, and
// the second answers with the restart phrase only when its own plan records a
// hold; the same hold planned twice names the phrase once (gt-cgh7wf).
func TestTownDeployerStepsDaemonHoldAcrossPlans(t *testing.T) {
	t.Parallel()
	const hold = "held by the overseer"
	const phrase = "the daemon pod template changes, so the daemon restarts at apply; landing hold stated by the operator: " + hold
	tests := []struct {
		name         string
		holds, wants []string
	}{
		{"a plan with no hold after one with a hold has no restart phrase", []string{hold, ""}, []string{phrase, ""}},
		{"two plans under the same hold name the restart once", []string{hold, hold}, []string{phrase, phrase}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(stepsTempDir(t), "gt-deployer-apply.kubeconfig")
			stepsWriteKubeconfig(t, path, stepsClock.Add(365*24*time.Hour))
			s := &realSteps{state: t.TempDir(), kubeconfigs: planFlags{policyKubeconfig: "/d/policy.kubeconfig", applyKubeconfig: path}, now: stepsNow}
			var recordHold string
			s.render = func(_ context.Context, _ update.RunFunc, _ io.Writer, dir string, _ planFlags) error {
				record := `{"cluster":"control","id":"` + strings.Repeat("a1", 32) + `"`
				if recordHold != "" {
					record += `,"daemon_hold":"` + recordHold + `"`
				}
				record += `,"files":[{"name":"01-priorityclass-x.yaml","phase":"P","sha256":"aa","dry_run":"ok"}]}`
				return os.WriteFile(filepath.Join(dir, planFileName), []byte(record), 0o644)
			}
			for i, hold := range tc.holds {
				s.SetDaemonHold(hold)
				recordHold = hold
				if _, err := s.Plan(context.Background(), "2026-12-18-plan"); err != nil {
					t.Fatalf("Plan %d = %v", i+1, err)
				}
				if warning := s.Warning(); warning != tc.wants[i] {
					t.Errorf("Plan %d: Warning = %q, want %q", i+1, warning, tc.wants[i])
				}
			}
		})
	}
}

// TestTownDeployerStepsProposalCarriesDaemonHold: a plan under a hold makes the
// proposal the plan makes without one plus the daemon_hold key, under another
// id (gt-6afvx5).
func TestTownDeployerStepsProposalCarriesDaemonHold(t *testing.T) {
	t.Parallel()
	const hold = "held by the overseer"
	proposalUnder := func(t *testing.T, recordHold string) ([]byte, string) {
		path := filepath.Join(stepsTempDir(t), "gt-deployer-apply.kubeconfig")
		stepsWriteKubeconfig(t, path, stepsClock.Add(365*24*time.Hour))
		s := &realSteps{state: t.TempDir(), kubeconfigs: planFlags{policyKubeconfig: "/d/policy.kubeconfig", applyKubeconfig: path}, now: stepsNow}
		s.render = func(_ context.Context, _ update.RunFunc, _ io.Writer, dir string, _ planFlags) error {
			record := `{"cluster":"control","id":"` + strings.Repeat("a1", 32) + `"`
			if recordHold != "" {
				record += `,"daemon_hold":"` + recordHold + `"`
			}
			// The file carries change none because readPlanApproval puts it in the proposal, which refuses a file with no change class.
			record += `,"files":[{"name":"01-priorityclass-x.yaml","phase":"P","sha256":"aa","dry_run":"ok","change":"none"}]}`
			return os.WriteFile(filepath.Join(dir, planFileName), []byte(record), 0o644)
		}
		plan, err := s.Plan(context.Background(), "2026-12-18-plan")
		if err != nil {
			t.Fatalf("Plan = %v", err)
		}
		body, id, err := clusterapproval.NewProposal(plan)
		if err != nil {
			t.Fatalf("NewProposal = %v", err)
		}
		return body, id
	}
	without, withoutID := proposalUnder(t, "")
	with, withID := proposalUnder(t, hold)
	var held, unheld map[string]any
	if err := json.Unmarshal(with, &held); err != nil {
		t.Fatalf("the proposal under a hold is not JSON: %v", err)
	}
	if err := json.Unmarshal(without, &unheld); err != nil {
		t.Fatalf("the proposal is not JSON: %v", err)
	}
	if held["daemon_hold"] != hold {
		t.Errorf("the proposal under a hold has daemon_hold %v, want %q", held["daemon_hold"], hold)
	}
	delete(held, "daemon_hold")
	if !reflect.DeepEqual(held, unheld) {
		t.Errorf("the proposal under a hold, less daemon_hold, = %v, want the proposal without a hold %v", held, unheld)
	}
	if withID == withoutID {
		t.Errorf("the proposal under a hold has the id %s, the same as without a hold", withID)
	}
}

// TestReadPlanApprovalFiles: the plan read from disk carries each plan.json file
// in order, with its name, change and phase word, and a plan.json file with no
// change key is refused at the proposal (gt-ae1jx1).
func TestReadPlanApprovalFiles(t *testing.T) {
	t.Parallel()
	flags := planFlags{policyKubeconfig: "/keys/policy.kubeconfig", applyKubeconfig: "/keys/apply.kubeconfig"}
	read := func(t *testing.T, planJSON []byte) (clusterapproval.Plan, error) {
		t.Helper()
		state := t.TempDir()
		dir := filepath.Join(state, "plan")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeReadFile(t, filepath.Join(dir, planFileName), planJSON)
		return (&realSteps{state: state, kubeconfigs: flags}).ReadPlan(context.Background(), "plan")
	}
	t.Run("each file is carried in order with its phase word and change", func(t *testing.T) {
		t.Parallel()
		plan, err := read(t, readPlanJSON(
			planRecordFile{Name: "namespace-gt.yaml", Phase: planPhaseStatic, Change: string(planChangeNone)},
			planRecordFile{Name: "daemon-deployment.yaml", Phase: planPhaseWorkloads, Change: string(planChangeSpec)},
		))
		if err != nil {
			t.Fatalf("ReadPlan = %v", err)
		}
		want := []clusterapproval.PlanFile{
			{Phase: "policy", Name: "namespace-gt.yaml", Change: "none"},
			{Phase: "workloads", Name: "daemon-deployment.yaml", Change: "spec"},
		}
		if !slices.Equal(plan.Files, want) {
			t.Errorf("plan.Files = %+v, want %+v", plan.Files, want)
		}
		if !slices.Equal(plan.Phases, []string{"policy", "workloads"}) {
			t.Errorf("plan.Phases = %v, want [policy workloads]", plan.Phases)
		}
	})
	t.Run("a file with no change key is refused at the proposal", func(t *testing.T) {
		t.Parallel()
		plan, err := read(t, []byte(`{"cluster":"control","id":"`+readSHA+`","files":[{"name":"namespace-gt.yaml","phase":"P","sha256":"aa","dry_run":"ok"}]}`))
		if err != nil {
			t.Fatalf("ReadPlan = %v", err)
		}
		body, id, err := clusterapproval.NewProposal(plan)
		if err == nil || !strings.Contains(err.Error(), `not one of ["none" "annotation-only" "spec"]`) {
			t.Errorf("NewProposal = %s, %q, %v; want a refusal of the file's change", body, id, err)
		}
		if body != nil || id != "" {
			t.Errorf("NewProposal returned bytes %s and id %q with its error, want neither", body, id)
		}
	})
}

// TestTownDeployerStepsLiveKey: splitLiveVersionKey returns the three parts of
// <kind>/<namespace>/<name>, and a key of another shape or with a kind,
// namespace or name that cannot be one is an error quoting the key with no
// parts returned (gt-jk0q0v).
func TestTownDeployerStepsLiveKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, key                string
		kind, namespace, resName string
		wantErr                  bool
	}{
		{"a good key", "deployment/gt-system/gt-daemon", "deployment", "gt-system", "gt-daemon", false},
		{"two parts", "deployment/gt-daemon", "", "", "", true},
		{"four parts", "deployment/gt-system/gt-daemon/x", "", "", "", true},
		{"an empty key", "", "", "", "", true},
		{"a kind that is a flag", "-deployment/gt-system/gt-daemon", "", "", "", true},
		{"an empty kind", "/gt-system/gt-daemon", "", "", "", true},
		{"a namespace that is not a DNS label", "deployment/GT/gt-daemon", "", "", "", true},
		{"an empty namespace", "deployment//gt-daemon", "", "", "", true},
		{"a name that is not a resource name", "deployment/gt-system/-gt-daemon", "", "", "", true},
		{"an empty name", "deployment/gt-system/", "", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			kind, namespace, name, err := splitLiveVersionKey(tt.key)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("splitLiveVersionKey(%q) = %q, %q, %q, want an error", tt.key, kind, namespace, name)
				}
				if !strings.Contains(err.Error(), strconv.Quote(tt.key)) {
					t.Errorf("splitLiveVersionKey(%q) = %v, want it to quote the key", tt.key, err)
				}
				if kind != "" || namespace != "" || name != "" {
					t.Errorf("splitLiveVersionKey(%q) = %q, %q, %q beside its error, want no parts", tt.key, kind, namespace, name)
				}
				return
			}
			if err != nil {
				t.Fatalf("splitLiveVersionKey(%q) = %v", tt.key, err)
			}
			if kind != tt.kind || namespace != tt.namespace || name != tt.resName {
				t.Errorf("splitLiveVersionKey(%q) = %q, %q, %q, want %q, %q, %q", tt.key, kind, namespace, name, tt.kind, tt.namespace, tt.resName)
			}
		})
	}
}

// TestTownDeployerStepsLiveObject: readLiveVersion sends one namespaced get
// through the given kubeconfig and returns the object's resourceVersion; a key
// the split refuses sends nothing, and a failed read, a non-zero exit, an
// object the cluster does not hold and an answer with no resourceVersion are
// each an error naming the key, with an empty version (gt-prjalg).
func TestTownDeployerStepsLiveObject(t *testing.T) {
	t.Parallel()
	const kubeconfig, key = "/d/apply.kubeconfig", "deployment/gt-system/gt-daemon"

	t.Run("one get through the given kubeconfig returns the resourceVersion", func(t *testing.T) {
		t.Parallel()
		var calls int
		kube := func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
			calls++
			want := []string{"--kubeconfig", kubeconfig, "get", "deployment/gt-daemon", "-n", "gt-system", "--ignore-not-found", "-o", "json"}
			if name != "kubectl" || !slices.Equal(args, want) {
				return "", 1, errors.New("an unexpected kubectl call")
			}
			return `{"metadata":{"resourceVersion":"7"}}`, 0, nil
		}

		version, err := readLiveVersion(context.Background(), kube, kubeconfig, key)

		if err != nil || version != "7" {
			t.Fatalf("readLiveVersion = %q, %v; want the object's resourceVersion 7", version, err)
		}
		if calls != 1 {
			t.Errorf("the cluster was read %d times, want one get", calls)
		}
	})

	t.Run("a bad key sends nothing, and every failed read is an error naming the key", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name    string
			key     string
			answer  string
			exit    int
			err     error
			want    []string
			wantGet bool
		}{
			{"a key that is not kind/namespace/name", "gt-daemon", "", 0, nil, []string{"gt-daemon", "not <kind>/<namespace>/<name>"}, false},
			{"the read fails", key, "", 0, errors.New("kubectl is not there"), []string{key, kubeconfig, "kubectl is not there"}, true},
			{"kubectl exits non-zero", key, "", 1, nil, []string{key, kubeconfig, "exited 1"}, true},
			{"the cluster holds no object", key, "", 0, nil, []string{key, "holds no"}, true},
			{"the object has no resourceVersion", key, `{"metadata":{"name":"gt-daemon"}}`, 0, nil, []string{key, "no resourceVersion"}, true},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				var calls int
				kube := func(context.Context, string, []string, string, ...string) (string, int, error) {
					calls++
					return tt.answer, tt.exit, tt.err
				}

				version, err := readLiveVersion(context.Background(), kube, kubeconfig, tt.key)

				if err == nil {
					t.Fatalf("readLiveVersion = %q, nil; want an error", version)
				}
				if version != "" {
					t.Errorf("readLiveVersion returned %q beside its error, want an empty version", version)
				}
				for _, want := range tt.want {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("readLiveVersion = %v, want it to name %q", err, want)
					}
				}
				if got := calls > 0; got != tt.wantGet {
					t.Errorf("the cluster was read %v, want %v", got, tt.wantGet)
				}
			})
		}
	})
}

// TestTownDeployerStepsLiveVersions: LiveVersions reads every key of the plan
// with one get through the apply kubeconfig and returns the key to version map;
// an empty kubeconfig and one that is not a path give an error and a nil map
// with no call, the first key whose read fails ends the read with a nil map, and
// a plan with no versions is an empty map (gt-awk1iw).
func TestTownDeployerStepsLiveVersions(t *testing.T) {
	t.Parallel()
	const daemon, web = "deployment/gt-system/gt-daemon", "deployment/gt-system/gt-web"
	kubeconfig := stepsKubeconfigPath(t)
	plan := clusterapproval.Plan{Versions: map[string]string{daemon: "7", web: "9"}}
	answers := map[string]string{"deployment/gt-daemon": `{"metadata":{"resourceVersion":"7"}}`, "deployment/gt-web": `{"metadata":{"resourceVersion":"9"}}`}
	steps := func(kubeconfig string, kube update.RunFunc) *realSteps {
		return &realSteps{kubeconfigs: planFlags{policyKubeconfig: "/d/policy.kubeconfig", applyKubeconfig: kubeconfig}, kube: kube, now: stepsNow}
	}

	t.Run("every key is read with a get through the apply kubeconfig", func(t *testing.T) {
		t.Parallel()
		var calls int
		s := steps(kubeconfig, func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
			calls++
			want := []string{"--kubeconfig", kubeconfig, "get", args[3], "-n", "gt-system", "--ignore-not-found", "-o", "json"}
			if name != "kubectl" || !slices.Equal(args, want) {
				return "", 1, errors.New("an unexpected kubectl call")
			}
			return answers[args[3]], 0, nil
		})

		got, err := s.LiveVersions(context.Background(), plan)

		if err != nil || !maps.Equal(got, plan.Versions) {
			t.Fatalf("LiveVersions = %v, %v; want the plan's versions %v", got, err, plan.Versions)
		}
		if calls != len(plan.Versions) {
			t.Errorf("the cluster was read %d times, want one get per object (%d)", calls, len(plan.Versions))
		}
	})

	t.Run("an unreadable map is an error and a nil map", func(t *testing.T) {
		t.Parallel()
		for _, tt := range []struct {
			name, kubeconfig, fail string
			want                   []string
			calls                  int
		}{
			{"no apply kubeconfig", "", "", []string{"no apply kubeconfig"}, 0},
			{"a kubeconfig that is not a path", "-evil", "", []string{"not a path"}, 0},
			{"the first key's read fails", kubeconfig, "deployment/gt-daemon", []string{daemon, kubeconfig}, 1},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				calls := 0
				s := steps(tt.kubeconfig, func(_ context.Context, _ string, _ []string, _ string, args ...string) (string, int, error) {
					calls++
					if args[3] == tt.fail {
						return "", 0, errors.New("the read failed")
					}
					return answers[args[3]], 0, nil
				})

				got, err := s.LiveVersions(context.Background(), plan)

				if err == nil || got != nil {
					t.Fatalf("LiveVersions = %v, %v; want an error and a nil map", got, err)
				}
				for _, want := range tt.want {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("LiveVersions = %v, want it to name %q", err, want)
					}
				}
				if calls != tt.calls {
					t.Errorf("the cluster was read %d times, want %d", calls, tt.calls)
				}
			})
		}
	})

	t.Run("a plan with no versions is an empty map and no error", func(t *testing.T) {
		t.Parallel()
		s := steps(kubeconfig, func(context.Context, string, []string, string, ...string) (string, int, error) {
			t.Error("the cluster was read for a plan naming no object")
			return "", 0, nil
		})

		got, err := s.LiveVersions(context.Background(), clusterapproval.Plan{})

		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("LiveVersions = %v, %v; want an empty map and no error", got, err)
		}
	})
}

// TestTownDeployerStepsRecordOwner: recordOwner asks for the gt-forge account
// and the gt-deployer group by name and returns both ids; an account or group
// that is not known, a lookup that fails and an id that is not a non-negative
// whole number are each an error naming it with no ids, and a failed account
// stops the call before the group lookup (gt-ijb6pv).
func TestTownDeployerStepsRecordOwner(t *testing.T) {
	t.Parallel()
	t.Run("the owner is the gt-forge account and the gt-deployer group", func(t *testing.T) {
		t.Parallel()
		var accounts, groups []string
		s := &realSteps{
			lookupUser: func(name string) (*user.User, error) {
				accounts = append(accounts, name)
				return &user.User{Uid: "4021"}, nil
			},
			lookupGroup: func(name string) (*user.Group, error) {
				groups = append(groups, name)
				return &user.Group{Gid: "3001"}, nil
			},
		}

		uid, gid, err := s.recordOwner()

		if err != nil || uid != 4021 || gid != 3001 {
			t.Fatalf("recordOwner = %d, %d, %v; want 4021, 3001", uid, gid, err)
		}
		if !slices.Equal(accounts, []string{"gt-forge"}) || !slices.Equal(groups, []string{"gt-deployer"}) {
			t.Errorf("the lookups asked for accounts %q and groups %q, want gt-forge and gt-deployer", accounts, groups)
		}
	})
	t.Run("a lookup or an id that cannot name the owner or group is an error naming it", func(t *testing.T) {
		t.Parallel()
		accountOK := func(string) (*user.User, error) { return &user.User{Uid: "4021"}, nil }
		groupOK := func(string) (*user.Group, error) { return &user.Group{Gid: "3001"}, nil }
		tests := []struct {
			name        string
			lookupUser  func(string) (*user.User, error)
			lookupGroup func(string) (*user.Group, error)
			want        []string
			groupLooked bool
		}{
			{"the account is not known", func(name string) (*user.User, error) { return nil, user.UnknownUserError(name) }, groupOK, []string{"gt-forge"}, false},
			{"the account lookup fails", func(string) (*user.User, error) { return nil, errors.New("the directory service is down") }, groupOK, []string{"gt-forge", "directory service"}, false},
			{"the account id is not a number", func(string) (*user.User, error) { return &user.User{Uid: "staff"}, nil }, groupOK, []string{"gt-forge", "staff"}, false},
			{"the account id is negative", func(string) (*user.User, error) { return &user.User{Uid: "-1"}, nil }, groupOK, []string{"gt-forge", "-1"}, false},
			{"the group is not known", accountOK, func(name string) (*user.Group, error) { return nil, user.UnknownGroupError(name) }, []string{"gt-deployer"}, true},
			{"the group lookup fails", accountOK, func(string) (*user.Group, error) { return nil, errors.New("the directory service is down") }, []string{"gt-deployer", "directory service"}, true},
			{"the group id is not a number", accountOK, func(string) (*user.Group, error) { return &user.Group{Gid: "wheel"}, nil }, []string{"gt-deployer", "wheel"}, true},
			{"the group id is negative", accountOK, func(string) (*user.Group, error) { return &user.Group{Gid: "-1"}, nil }, []string{"gt-deployer", "-1"}, true},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				groupLooked := false
				s := &realSteps{
					lookupUser: tt.lookupUser,
					lookupGroup: func(name string) (*user.Group, error) {
						groupLooked = true
						return tt.lookupGroup(name)
					},
				}

				uid, gid, err := s.recordOwner()

				if err == nil {
					t.Fatalf("recordOwner = %d, %d, nil; want an error", uid, gid)
				}
				for _, want := range tt.want {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("recordOwner = %v, want it to name %q", err, want)
					}
				}
				if uid != 0 || gid != 0 {
					t.Errorf("recordOwner = %d, %d beside its error, want zero ids", uid, gid)
				}
				if groupLooked != tt.groupLooked {
					t.Errorf("the group was looked up %v, want %v", groupLooked, tt.groupLooked)
				}
			})
		}
	})
}

// TestTownDeployerStepsReadApproval: readApproval returns the broker's record
// from the approvals directory, answers deployerinbox.ErrNoApproval when no
// record is there, and reports an approvals path that is a file as a different
// error naming the path; every failure comes with a zero Record (gt-dfkhxx).
func TestTownDeployerStepsReadApproval(t *testing.T) {
	t.Parallel()
	want := clusterapproval.Record{
		Act:        clusterapproval.ActApplyPlan,
		Cluster:    clusterapproval.ClusterControl,
		PlanSHA256: strings.Repeat("a1", 32),
		ProposalID: stepsProposalID,
		ApprovedAt: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC),
		ExpiresAt:  time.Date(2026, 11, 18, 18, 0, 0, 0, time.UTC),
	}

	t.Run("the record in the approvals directory is returned", func(t *testing.T) {
		t.Parallel()
		dir := writeStepsApprovals(t)

		rec, err := (&realSteps{approvals: dir}).readApproval(os.Getuid(), os.Getgid(), stepsProposalID)

		if err != nil || rec != want {
			t.Errorf("readApproval = %+v, %v; want the broker's record %+v", rec, err, want)
		}
	})

	t.Run("a missing record is ErrNoApproval with no record", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			dir  string
		}{
			{"an approvals directory holding no record", stepsApprovalsDir(t)},
			{"no approvals directory", filepath.Join(stepsTempDir(t), "approvals")},
		} {
			rec, err := (&realSteps{approvals: tc.dir}).readApproval(os.Getuid(), os.Getgid(), stepsProposalID)

			if !errors.Is(err, deployerinbox.ErrNoApproval) {
				t.Errorf("%s: readApproval = %v, want ErrNoApproval", tc.name, err)
			}
			if rec != (clusterapproval.Record{}) {
				t.Errorf("%s: readApproval returned %+v beside its error, want no record", tc.name, rec)
			}
		}
	})

	t.Run("an approvals path that is a file is a different error naming the path", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(stepsTempDir(t), "approvals")
		if err := os.WriteFile(dir, nil, 0o600); err != nil {
			t.Fatal(err)
		}

		rec, err := (&realSteps{approvals: dir}).readApproval(os.Getuid(), os.Getgid(), stepsProposalID)

		if err == nil || !strings.Contains(err.Error(), dir) {
			t.Errorf("readApproval over a file = %v, want an error naming the path %s", err, dir)
		}
		if errors.Is(err, deployerinbox.ErrNoApproval) {
			t.Errorf("readApproval over a file = %v, want an error that is not ErrNoApproval: an unreadable path is not an absent record", err)
		}
		if rec != (clusterapproval.Record{}) {
			t.Errorf("readApproval returned %+v beside its error, want no record", rec)
		}
	})
}

// TestTownDeployerStepsReadRecord: ReadRecord reads the broker's record only
// for the owner the lookups give: it returns the record for the gt-forge uid
// and gt-deployer gid, refuses a looked-up uid or gid that is not the tree's,
// and returns a failed lookup's error before any record is read (gt-bo8415).
func TestTownDeployerStepsReadRecord(t *testing.T) {
	t.Parallel()
	want, err := clusterapproval.ParseRecord([]byte(stepsRecordJSON()))
	if err != nil {
		t.Fatalf("the fixture record does not parse: %v", err)
	}

	t.Run("the record is returned for the looked-up owner", func(t *testing.T) {
		t.Parallel()
		lookupUser, lookupGroup := stepsLookups(os.Getuid(), os.Getgid())

		rec, err := (&realSteps{approvals: writeStepsApprovals(t), lookupUser: lookupUser, lookupGroup: lookupGroup}).ReadRecord(context.Background(), stepsProposalID)

		if err != nil || rec != want {
			t.Errorf("ReadRecord = %+v, %v; want the broker's record %+v", rec, err, want)
		}
	})

	t.Run("a record is read only for the looked-up owner", func(t *testing.T) {
		t.Parallel()
		approvals := writeStepsApprovals(t)
		// A path the record reader cannot open stands in for the approvals
		// directory: an error naming it would prove the read was reached.
		unreadable := filepath.Join(stepsTempDir(t), "approvals")
		if err := os.WriteFile(unreadable, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		lookupUserOK, lookupGroupOK := stepsLookups(os.Getuid(), os.Getgid())
		lookupUserOther, lookupGroupOther := stepsLookups(os.Getuid()+1, os.Getgid()+1)
		for _, tc := range []struct {
			name        string
			approvals   string
			lookupUser  func(string) (*user.User, error)
			lookupGroup func(string) (*user.Group, error)
			want        []string
		}{
			{"a uid that is not the tree's", approvals, lookupUserOther, lookupGroupOK, []string{"owned by uid", strconv.Itoa(os.Getuid() + 1)}},
			{"a gid that is not the tree's", approvals, lookupUserOK, lookupGroupOther, []string{"in group", strconv.Itoa(os.Getgid() + 1)}},
			{"the account lookup fails", unreadable, func(string) (*user.User, error) { return nil, user.UnknownUserError(recordOwnerAccount) }, lookupGroupOK, []string{recordOwnerAccount}},
			{"the group lookup fails", unreadable, lookupUserOK, func(string) (*user.Group, error) { return nil, user.UnknownGroupError(recordOwnerGroup) }, []string{recordOwnerGroup}},
		} {
			rec, err := (&realSteps{approvals: tc.approvals, lookupUser: tc.lookupUser, lookupGroup: tc.lookupGroup}).ReadRecord(context.Background(), stepsProposalID)

			if err == nil || rec != (clusterapproval.Record{}) {
				t.Fatalf("%s: ReadRecord = %+v, %v; want a refusal with no record", tc.name, rec, err)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s: ReadRecord = %v, want it to name %q", tc.name, err, want)
				}
			}
			if tc.approvals == unreadable && strings.Contains(err.Error(), unreadable) {
				t.Errorf("%s: ReadRecord = %v, want no record read, but the error names the approvals path", tc.name, err)
			}
		}
	})
}

// stepsLookups fakes the record-owner lookups: the account and the group
// resolve to uid and gid whatever name is asked for.
func stepsLookups(uid, gid int) (func(string) (*user.User, error), func(string) (*user.Group, error)) {
	return func(string) (*user.User, error) { return &user.User{Uid: strconv.Itoa(uid)}, nil },
		func(string) (*user.Group, error) { return &user.Group{Gid: strconv.Itoa(gid)}, nil }
}

// TestTownDeployerStepsProposalID: WriteProposal writes a proposal only under an
// id of twelve lower-case hex characters: an id with a path separator, an
// upper-case one and a short one are refused, naming the id and writing nothing,
// and a good one is written (gt-0mhygj).
func TestTownDeployerStepsProposalID(t *testing.T) {
	t.Parallel()
	data := []byte(`{"act":"apply-plan"}`)
	for _, id := range []string{"0123/4567890", "0123456789AB", "0123456789a"} {
		proposals := t.TempDir()
		err := (&realSteps{proposals: proposals}).WriteProposal(context.Background(), "p", data, id)
		if err == nil || !strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), "not twelve lower-case hex characters") {
			t.Errorf("WriteProposal(%q) = %v, want a refusal naming the id", id, err)
		}
		if entries, readErr := os.ReadDir(proposals); readErr != nil || len(entries) != 0 {
			t.Errorf("WriteProposal(%q) left %d entries in the proposals directory, %v; want nothing written", id, len(entries), readErr)
		}
	}
	proposals := t.TempDir()
	if err := (&realSteps{proposals: proposals}).WriteProposal(context.Background(), "p", data, "0123456789ab"); err != nil {
		t.Fatalf("WriteProposal with a good id = %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(proposals, "0123456789ab.json")); err != nil || !bytes.Equal(got, data) {
		t.Errorf("the proposal file = %q, %v; want the proposal's bytes", got, err)
	}
}

// TestTownDeployerStepsApplyRefuses: Apply refuses a changed file byte, another
// plan's digest and an unreadable plan with no apply call, and applies the verified plan (gt-61x4wp).
func TestTownDeployerStepsApplyRefuses(t *testing.T) {
	t.Parallel()
	kubeconfigs := stepsKubeconfigs(t)
	name, deployment := "2026-11-19-first", "02-deployment-gt-daemon.yaml"
	// steps is the steps over state; an Apply that returns sentinel reached its apply code.
	sentinel := errors.New("the apply code ran")
	steps := func(state string) *realSteps {
		s := &realSteps{state: state, kubeconfigs: kubeconfigs, now: stepsNow}
		s.kube = func(context.Context, string, []string, string, ...string) (string, int, error) {
			return `{"metadata":{"resourceVersion":"7"}}`, 0, nil
		}
		s.apply = func(context.Context, update.RunFunc, io.Writer, string, string, planFlags) error { return sentinel }
		return s
	}
	t.Run("a matching plan reaches the apply code", func(t *testing.T) {
		state := t.TempDir()
		verified := writeStepsRealPlan(t, filepath.Join(state, name))
		if err := steps(state).Apply(context.Background(), name, verified, verified.Versions); err != sentinel {
			t.Errorf("Apply = %v, want the apply code's error unchanged", err)
		}
	})
	t.Run("a changed file byte refuses and names the file", func(t *testing.T) {
		state := t.TempDir()
		dir := filepath.Join(state, name)
		verified := writeStepsRealPlan(t, dir)
		if err := os.WriteFile(filepath.Join(dir, deployment), []byte("kind: Deployment\nmetadata:\n  name: gt-daemon\n  namespace: gt-system\n  labels:\n    x: y\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := steps(state).Apply(context.Background(), name, verified, nil)
		if err == nil || errors.Is(err, sentinel) || !strings.Contains(err.Error(), deployment) || !strings.Contains(err.Error(), "does not match") {
			t.Errorf("Apply over a changed byte = %v, want a refusal naming the file and no apply", err)
		}
	})
	t.Run("a verified digest of another plan refuses naming both", func(t *testing.T) {
		state := t.TempDir()
		verified := writeStepsRealPlan(t, filepath.Join(state, name))
		disk := verified.SHA256
		other, _ := planIDFor(verified.Cluster, []planFile{{Name: "01-priorityclass-x.yaml", Data: []byte("kind: PriorityClass\nmetadata:\n  name: y\n")}})
		verified.SHA256 = other
		err := steps(state).Apply(context.Background(), name, verified, nil)
		if err == nil || errors.Is(err, sentinel) || !strings.Contains(err.Error(), disk) || !strings.Contains(err.Error(), other) {
			t.Errorf("Apply over the disk plan %s as %s = %v, want a refusal naming both and no apply", disk, other, err)
		}
	})
	t.Run("an unreadable plan refuses", func(t *testing.T) {
		for _, drop := range []string{planFileName, deployment} {
			state := t.TempDir()
			verified := writeStepsRealPlan(t, filepath.Join(state, name))
			if err := os.Remove(filepath.Join(state, name, drop)); err != nil {
				t.Fatal(err)
			}
			if err := steps(state).Apply(context.Background(), name, verified, nil); err == nil || errors.Is(err, sentinel) {
				t.Errorf("Apply without %s = %v, want a refusal and no apply", drop, err)
			}
		}
	})
}

// TestTownDeployerStepsApplyLive: Apply re-reads the plan's live versions after
// the plan check and refuses, with no apply call, a version that moved, a
// verified key the re-read lacks, a key the verify did not hold, a failed
// re-read and a disagreeing key with no name; equal maps reach the apply code,
// nil and empty included (gt-j1qe29).
func TestTownDeployerStepsApplyLive(t *testing.T) {
	t.Parallel()
	const daemon, web, plan = "deployment/gt-system/gt-daemon", "deployment/gt-system/gt-web", "2026-11-19-first"
	kubeconfig := stepsKubeconfigPath(t)
	kubeconfigs := planFlags{policyKubeconfig: "/d/policy.kubeconfig", applyKubeconfig: kubeconfig}
	sentinel := errors.New("the apply code ran")
	// live answers each get; want names the refusal, or "" wants the apply code.
	for _, tt := range []struct {
		name                         string
		planVersions, live, verified map[string]string
		kubeErr                      error
		want                         string
		wantCalls                    int
	}{
		{"a moved version refuses", nil, map[string]string{daemon: "8"}, map[string]string{daemon: "7"}, nil, daemon, 1},
		{"a verified key the re-read lacks refuses", nil, map[string]string{daemon: "7"}, map[string]string{daemon: "7", web: "9"}, nil, web, 1},
		{"a key the verify did not hold refuses", map[string]string{daemon: "7", web: "9"}, map[string]string{daemon: "7", web: "9"}, map[string]string{daemon: "7"}, nil, web, 2},
		{"a key with no name refuses without quoting one", map[string]string{}, nil, map[string]string{"": "7"}, nil, "the live versions moved since the verify", 0},
		{"a failed re-read is wrapped", nil, nil, map[string]string{daemon: "7"}, errors.New("the cluster is unreachable"), "re-read the live versions", 1},
		{"equal maps reach the apply code", nil, map[string]string{daemon: "7"}, map[string]string{daemon: "7"}, nil, "", 1},
		{"a plan naming nothing applies with a nil map", map[string]string{}, nil, nil, nil, "", 0},
		{"a plan naming nothing applies with an empty map", map[string]string{}, nil, map[string]string{}, nil, "", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			state := t.TempDir()
			verified := writeStepsRealPlan(t, filepath.Join(state, plan))
			if tt.planVersions != nil {
				verified.Versions = tt.planVersions
			}
			calls := 0
			s := &realSteps{state: state, kubeconfigs: kubeconfigs, now: stepsNow}
			s.kube = func(_ context.Context, _ string, _ []string, program string, args ...string) (string, int, error) {
				calls++
				if tt.kubeErr != nil {
					return "", 0, tt.kubeErr
				}
				// Read the get's resource and namespace, never an argument's position.
				resource, namespace := "", ""
				for i := 0; i+1 < len(args); i++ {
					switch args[i] {
					case "get":
						resource = args[i+1]
					case "-n":
						namespace = args[i+1]
					}
				}
				kind, name, ok := strings.Cut(resource, "/")
				if program != "kubectl" || !ok || namespace == "" {
					t.Errorf("the apply's re-read made the call %q %q, which the fake cannot place", program, args)
					return "", 1, errors.New("the fake cannot place the call " + strings.Join(args, " "))
				}
				key := kind + "/" + namespace + "/" + name
				version, ok := tt.live[key]
				if !ok {
					t.Errorf("the apply's re-read read %q, which the row's live map does not answer", key)
					return "", 1, errors.New("the fake holds no version for " + key)
				}
				return `{"metadata":{"resourceVersion":"` + version + `"}}`, 0, nil
			}
			s.apply = func(context.Context, update.RunFunc, io.Writer, string, string, planFlags) error { return sentinel }
			err := s.Apply(context.Background(), plan, verified, tt.verified)
			if tt.want == "" && err != sentinel {
				t.Fatalf("Apply = %v, want the apply code's error unchanged", err)
			} else if tt.want != "" && (err == nil || errors.Is(err, sentinel) || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("Apply = %v, want a refusal naming %q and no apply", err, tt.want)
			}
			if calls != tt.wantCalls {
				t.Errorf("the cluster was read %d times, want %d", calls, tt.wantCalls)
			}
		})
	}
}

const stepsLedgerPlan = "2026-12-08-ledger"

// TestTownDeployerStepsApplyLedger: a deployer apply records in --state even when
// the approvals directory refuses its ledger write, and says the objects were
// applied if the ledger fails.
func TestTownDeployerStepsApplyLedger(t *testing.T) {
	t.Parallel()
	t.Run("an approvals directory that refuses the ledger write records in the state directory and succeeds", func(t *testing.T) {
		t.Parallel()
		state, approvals := stepsTempDir(t), stepsApprovalsDir(t)
		s, verified, applies := stepsLedgerSteps(t, state, approvals)
		// Drop write from the approvals directory for a non-root writer, and put
		// a directory at the ledger path, which refuses an append for root too,
		// where a mode bit denies nothing. The apply reads the record, not the
		// directory's mode, so the read still succeeds.
		if err := os.Mkdir(filepath.Join(approvals, applyLedgerName), 0o700); err != nil {
			t.Fatal(err)
		}
		//testpolicy:allow no-exec-files — the target is the approvals directory, and its search bit must stay to read the record inside: the write bit is what the test drops
		if err := os.Chmod(approvals, 0o550); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			//testpolicy:allow no-exec-files — the same directory, and its search bit must stay so the temp tree can be walked and removed
			if err := os.Chmod(approvals, 0o750); err != nil {
				t.Errorf("restore the approvals directory mode for cleanup: %v", err)
			}
		})
		if err := s.Apply(context.Background(), stepsLedgerPlan, verified, nil); err != nil || *applies != 1 {
			t.Fatalf("Apply = %v after %d applies, want the plan applied once", err, *applies)
		}
		data, err := os.ReadFile(filepath.Join(state, applyLedgerName))
		var entry applyLedgerEntry
		if err != nil || json.Unmarshal(bytes.TrimSpace(data), &entry) != nil || entry.Result != applyResultApplied || entry.Plan != verified.SHA256 {
			t.Errorf("the state ledger = %q, %v, want one applied line for %s", data, err, verified.SHA256)
		}
	})
	t.Run("a ledger that cannot be written says the objects were already applied", func(t *testing.T) {
		t.Parallel()
		state := stepsTempDir(t)
		if err := os.Mkdir(filepath.Join(state, applyLedgerName), 0o700); err != nil {
			t.Fatal(err)
		}
		s, verified, applies := stepsLedgerSteps(t, state, stepsApprovalsDir(t))
		if err := s.Apply(context.Background(), stepsLedgerPlan, verified, nil); err == nil || !strings.Contains(err.Error(), "the objects were already applied") || *applies != 1 {
			t.Errorf("Apply = %v after %d applies, want a ledger refusal saying the objects were already applied after one apply", err, *applies)
		}
	})
	t.Run("an empty --state refuses rather than writing the ledger in the working directory", func(t *testing.T) {
		t.Parallel()
		s := newRealSteps("", filepath.Join(stepsTempDir(t), "inbox"), "", "", "")
		s.now, s.kubeconfigs.applyKubeconfig = stepsNow, stepsKubeconfigPath(t)
		if err := s.Apply(context.Background(), stepsLedgerPlan, clusterapproval.Plan{}, nil); err == nil || !strings.Contains(err.Error(), "--state") {
			t.Errorf("Apply with no --state = %v, want a refusal naming --state", err)
		}
	})
}

// stepsLedgerSteps is newRealSteps over state: it writes a one-PriorityClass plan
// under state and the broker's record for it into approvals; kubectl applies count.
func stepsLedgerSteps(t *testing.T, state, approvals string) (*realSteps, clusterapproval.Plan, *int) {
	t.Helper()
	file := planFile{Name: "01-priorityclass-x.yaml", Data: []byte("kind: PriorityClass\nmetadata:\n  name: x\n")}
	sum := sha256.Sum256(file.Data)
	pr := planRecord{Cluster: clusterapproval.ClusterControl, Files: []planRecordFile{{Name: file.Name, Phase: planPhaseStatic, SHA256: hex.EncodeToString(sum[:]), DryRun: "ok"}}}
	pr.ID, _ = planIDFor(pr.Cluster, []planFile{file})
	dir := filepath.Join(state, stepsLedgerPlan)
	data, err := json.Marshal(pr)
	if err := errors.Join(err, os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, file.Name), file.Data, 0o644), os.WriteFile(filepath.Join(dir, planFileName), data, 0o644)); err != nil {
		t.Fatal(err)
	}
	verified := clusterapproval.Plan{Cluster: pr.Cluster, SHA256: pr.ID, Phases: []string{"policy"}}
	_, id, err := clusterapproval.NewProposal(verified)
	now := time.Now().UTC()
	record := `{"act":"apply-plan","cluster":"control","plan_sha256":"` + verified.SHA256 + `","proposal_id":"` + id +
		`","approved_at":"` + now.Add(-time.Hour).Format(time.RFC3339) + `","expires_at":"` + now.Add(time.Hour).Format(time.RFC3339) + `"}`
	if err := errors.Join(err, os.WriteFile(filepath.Join(approvals, id+".json"), []byte(record), 0o640)); err != nil {
		t.Fatal(err)
	}
	applies := new(int)
	s := newRealSteps(state, filepath.Join(filepath.Dir(approvals), "inbox"), "", "", "")
	s.now, s.kubeconfigs.applyKubeconfig = stepsNow, stepsKubeconfigPath(t)
	s.kube = func(_ context.Context, _ string, _ []string, _ string, args ...string) (string, int, error) {
		if slices.Contains(args, "apply") {
			*applies++
		}
		return "", 0, nil
	}
	return s, verified, applies
}

// TestTownDeployerStepsRollback: the verified plan calls the rollback code once
// with the deployer-apply kubeconfig and its error is returned unchanged; a plan
// directory holding another digest or no plan record undoes nothing (gt-ws27qr).
func TestTownDeployerStepsRollback(t *testing.T) {
	t.Parallel()
	kubeconfigs := stepsKubeconfigs(t)
	approved, other := strings.Repeat("a1", 32), strings.Repeat("b2", 32)
	sentinel := errors.New("the rollback failed")
	dir := filepath.Join(t.TempDir(), "plan")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	calls, kubeconfig := 0, ""
	s := &realSteps{state: filepath.Dir(dir), kubeconfigs: kubeconfigs, now: stepsNow}
	s.rollback = func(_ context.Context, _ update.RunFunc, _ io.Writer, _, k string) error {
		calls, kubeconfig = calls+1, k
		return sentinel
	}
	if err := writeStepsPlan(t, dir, approved); err != nil {
		t.Fatal(err)
	}

	if err := s.Rollback(context.Background(), "plan", clusterapproval.Plan{SHA256: approved}); err != sentinel || calls != 1 || kubeconfig != kubeconfigs.applyKubeconfig {
		t.Errorf("Rollback = %v after %d calls with kubeconfig %q, want the error unchanged from one call with the apply kubeconfig", err, calls, kubeconfig)
	}
	if err := s.Rollback(context.Background(), "plan", clusterapproval.Plan{SHA256: other}); err == nil || !strings.Contains(err.Error(), approved) || !strings.Contains(err.Error(), other) || calls != 1 {
		t.Errorf("Rollback = %v after %d calls, want a refusal naming both digests %s and %s and no call", err, calls, approved, other)
	}
	// A state with no plan record is refused before the code runs: the fake
	// rollback returns sentinel, which names no plan record.
	s.state = t.TempDir()
	if err := s.Rollback(context.Background(), "plan", clusterapproval.Plan{SHA256: approved}); err == nil || !strings.Contains(err.Error(), "plan record") {
		t.Errorf("Rollback with no plan record = %v, want a refusal naming the plan record", err)
	}
}

// TestTownDeployerStepsProduction: with no injected steps the serve run builds
// the production steps, which hold the approvals and proposals directories beside
// the inbox, where the broker writes approvals, and the deployer's kubeconfigs
// from --state's parent; an injected value is returned unchanged (gt-htcwsc).
func TestTownDeployerStepsProduction(t *testing.T) {
	t.Parallel()
	const (
		inbox = "/srv/gt-deployer/inbox"
		state = "/srv/gt-deployer/state"
	)

	t.Run("no injected steps builds the production steps with the paths the broker uses", func(t *testing.T) {
		t.Parallel()
		got, ok := deployerSteps(nil, state, inbox, "/srv/town", "", "").(*realSteps)
		if !ok {
			t.Fatalf("deployerSteps(nil, ...) is not the production steps")
		}
		if got.town != "/srv/town" {
			t.Errorf("town = %q, want the --town /srv/town", got.town)
		}
		if got.approvals != "/srv/gt-deployer/approvals" {
			t.Errorf("approvals = %q, want the broker's /srv/gt-deployer/approvals beside the inbox", got.approvals)
		}
		if got.proposals != "/srv/gt-deployer/proposals" {
			t.Errorf("proposals = %q, want /srv/gt-deployer/proposals beside the inbox", got.proposals)
		}
		if got.state != "/srv/gt-deployer/state" {
			t.Errorf("state = %q, want /srv/gt-deployer/state", got.state)
		}
		wantKubeconfigs := planFlags{
			policyKubeconfig: "/srv/gt-deployer/gt-deployer-policy.kubeconfig",
			applyKubeconfig:  "/srv/gt-deployer/gt-deployer-apply.kubeconfig",
		}
		if got.kubeconfigs != wantKubeconfigs {
			t.Errorf("the kubeconfigs = %+v, want %+v", got.kubeconfigs, wantKubeconfigs)
		}
	})

	t.Run("injected steps are returned unchanged", func(t *testing.T) {
		t.Parallel()
		injected := &realSteps{state: "injected"}
		if got := deployerSteps(injected, state, inbox, "", "", ""); got != injected {
			t.Errorf("deployerSteps(injected, ...) = %v, want the injected steps unchanged", got)
		}
	})
}

// TestTownDeployerStepsCluster: control keeps the plan flags it always had;
// gt-sbx names the cluster and its four inputs and refuses Rollback (gt-fu89x8).
func TestTownDeployerStepsCluster(t *testing.T) {
	t.Parallel()
	const (
		state = "/srv/gt-deployer/state"
		inbox = "/srv/gt-deployer/inbox"
		sbx   = "/srv/gt-deployer/sbx-inputs"
	)
	control := planFlags{
		policyKubeconfig: "/srv/gt-deployer/gt-deployer-policy.kubeconfig",
		applyKubeconfig:  "/srv/gt-deployer/gt-deployer-apply.kubeconfig",
	}
	sbxFlags := control
	sbxFlags.cluster = clusterSbx
	sbxFlags.sbx = planSbxInputs{
		manifests: filepath.Join(sbx, "agent-sandbox.yaml"),
		chart:     filepath.Join(sbx, "chart"),
		values:    filepath.Join(sbx, "values.yaml"),
		helm:      filepath.Join(sbx, "helm"),
	}
	tests := []struct{ name, cluster, sbxInputs string }{
		{"no --cluster", "", ""},
		{"--cluster control", clusterControl, ""},
		{"--cluster gt-sbx", clusterSbx, sbx},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, ok := deployerSteps(nil, state, inbox, "/srv/town", tc.cluster, tc.sbxInputs).(*realSteps)
			if !ok {
				t.Fatalf("deployerSteps(nil, ...) with --cluster %q is not the production steps", tc.cluster)
			}
			want := control
			if tc.cluster == clusterSbx {
				want = sbxFlags
			}
			if s.kubeconfigs != want {
				t.Errorf("the kubeconfigs = %+v, want %+v", s.kubeconfigs, want)
			}
		})
	}

	t.Run("a gt-sbx Rollback refuses and runs no command", func(t *testing.T) {
		t.Parallel()
		s := &realSteps{state: t.TempDir(), kubeconfigs: sbxFlags, now: stepsNow}
		s.kubeconfigs.applyKubeconfig = stepsKubeconfigPath(t)
		called := false
		s.rollback = func(context.Context, update.RunFunc, io.Writer, string, string) error { called = true; return nil }
		err := s.Rollback(context.Background(), "2026-11-19-first", clusterapproval.Plan{})
		if err == nil || !strings.Contains(err.Error(), "StatefulSet") {
			t.Errorf("Rollback of a gt-sbx plan = %v, want a refusal naming the StatefulSet", err)
		}
		if called {
			t.Error("the rollback code ran for a gt-sbx plan")
		}
	})
}

// TestTownDeployerStepsPlanTown: the plan render reads the town --town names,
// so a run under launchd needs no town of its own, and an empty --town keeps the
// host's lookup from the working directory (gt-8pae9o).
func TestTownDeployerStepsPlanTown(t *testing.T) {
	t.Parallel()

	t.Run("the plan reads the town --town names", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		town := filepath.Join(dir, "town")
		if err := os.MkdirAll(town, 0o755); err != nil {
			t.Fatal(err)
		}
		s := newRealSteps(filepath.Join(dir, "state"), filepath.Join(dir, "inbox"), town, "", "")
		s.now, s.kubeconfigs.applyKubeconfig = stepsNow, stepsKubeconfigPath(t)

		_, err := s.Plan(context.Background(), "plan")

		if want := filepath.Join(town, "gastown", renderFlagsRelPath); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("Plan with --town %s = %v, want the refusal to name %s", town, err, want)
		}
	})

	t.Run("an empty --town keeps the host's town lookup", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		s := newRealSteps(filepath.Join(dir, "state"), filepath.Join(dir, "inbox"), "", "", "")
		got := reflect.ValueOf(s.renderDeps(io.Discard).findTown).Pointer()
		want := reflect.ValueOf(workspace.FindFromCwdOrError).Pointer()
		if got != want {
			t.Error("an empty --town replaced the host's town lookup")
		}
	})
}

// writeStepsPlan writes the plan.json a plan run leaves in dir, with a phase P
// file, a held Deployment in phase W and a Service the cluster does not hold, so
// the read drops the absent object's version.
func writeStepsPlan(t *testing.T, dir, id string) error {
	t.Helper()
	files := []planRecordFile{
		{Name: "01-priorityclass-x.yaml", Phase: planPhaseStatic, SHA256: "aa", DryRun: "ok"},
		{Name: "02-deployment-gt-daemon.yaml", Phase: planPhaseWorkloads, SHA256: "bb", ResourceVersion: "7", DryRun: "ok"},
		{Name: "03-service-x.yaml", Phase: planPhaseWorkloads, SHA256: "cc", Absent: true, DryRun: "ok"},
	}
	data, err := json.Marshal(planRecord{Cluster: clusterapproval.ClusterControl, ID: id, Files: files})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, planFileName), data, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "02-deployment-gt-daemon.yaml"), []byte("kind: Deployment\nmetadata:\n  name: gt-daemon\n  namespace: gt-system\n"), 0o644)
}

// writeStepsRealPlan writes in dir the plan the plan code leaves: a static
// document and a held Deployment, plan.json hashing each file's own bytes and
// carrying the id those files make, so the plan on disk is the plan its id names.
func writeStepsRealPlan(t *testing.T, dir string) clusterapproval.Plan {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := []planFile{
		{Name: "01-priorityclass-x.yaml", Data: []byte("kind: PriorityClass\nmetadata:\n  name: x\n")},
		{Name: "02-deployment-gt-daemon.yaml", Data: []byte("kind: Deployment\nmetadata:\n  name: gt-daemon\n  namespace: gt-system\n")},
	}
	record := planRecord{Cluster: clusterapproval.ClusterControl, Files: []planRecordFile{
		{Name: files[0].Name, Phase: planPhaseStatic, DryRun: "ok"},
		{Name: files[1].Name, Phase: planPhaseWorkloads, ResourceVersion: "7", DryRun: "ok"},
	}}
	for i, file := range files {
		sum := sha256.Sum256(file.Data)
		record.Files[i].SHA256 = hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(dir, file.Name), file.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	record.ID, _ = planIDFor(record.Cluster, files)
	if data, err := json.Marshal(record); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(filepath.Join(dir, planFileName), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return clusterapproval.Plan{Cluster: record.Cluster, SHA256: record.ID, Phases: []string{"policy", "workloads"}, Versions: map[string]string{"deployment/gt-system/gt-daemon": "7"}}
}

// stepsProposalID is the id of the approval record the read test writes.
const stepsProposalID = "0123456789ab"

// stepsRecordJSON is a valid approval record for stepsProposalID.
func stepsRecordJSON() string {
	return `{"act":"apply-plan","cluster":"control","plan_sha256":"` + strings.Repeat("a1", 32) +
		`","proposal_id":"` + stepsProposalID + `","approved_at":"2026-11-18T12:00:00Z","expires_at":"2026-11-18T18:00:00Z"}`
}

// stepsTempDir is t.TempDir with its symlinks resolved: macOS keeps the temp
// tree under /var, a symlink the approval reader refuses.
func stepsTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// stepsApprovalsDir makes the approvals directory with the exact 0750 the
// reader requires, in the test's group, and returns it.
func stepsApprovalsDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(stepsTempDir(t), "approvals")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	//testpolicy:allow no-exec-files — the target is the approvals directory: the reader requires 0750, whose owner-execute bit is the directory search bit
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	// macOS gives a new file its parent directory's group, which is group 0 under /private/tmp.
	if err := os.Chown(dir, -1, os.Getgid()); err != nil {
		t.Fatal(err)
	}
	return dir
}

// writeStepsApprovals writes the broker's record into the approvals directory
// with the exact 0640 the reader requires, in the test's group, and returns the
// directory.
func writeStepsApprovals(t *testing.T) string {
	t.Helper()
	dir := stepsApprovalsDir(t)
	file := filepath.Join(dir, stepsProposalID+".json")
	if err := os.WriteFile(file, []byte(stepsRecordJSON()), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(file, -1, os.Getgid()); err != nil {
		t.Fatal(err)
	}
	return dir
}

// stepsClock is the fixed time the apply-credential tests check certificates
// against; stepsNow reads it.
var stepsClock = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func stepsNow() time.Time { return stepsClock }

// stepsCertPEM returns a self-signed CERTIFICATE PEM that expires at notAfter.
func stepsCertPEM(t *testing.T, notAfter time.Time) []byte {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate the test key: %v", err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: notAfter.Add(-time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatalf("create the test certificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// stepsWriteKubeconfig writes at path the production writer's kubeconfig whose
// client certificate, in the file beside it, expires at notAfter; it returns the
// certificate's path.
func stepsWriteKubeconfig(t *testing.T, path string, notAfter time.Time) string {
	t.Helper()
	certPath := path + ".crt"
	if err := os.WriteFile(certPath, stepsCertPEM(t, notAfter), 0o600); err != nil {
		t.Fatal(err)
	}
	doc, err := deployercred.Kubeconfig("https://127.0.0.1:6443", stepsCertPEM(t, time.Date(2035, 1, 1, 0, 0, 0, 0, time.UTC)), certPath, path+".key", "gt-deployer-apply")
	if err != nil {
		t.Fatalf("the kubeconfig writer refused the fixture: %v", err)
	}
	if err := os.WriteFile(path, doc, 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath
}

// stepsKubeconfigPath writes a fresh apply kubeconfig into a new temp directory
// and returns its path.
func stepsKubeconfigPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(stepsTempDir(t), "gt-deployer-apply.kubeconfig")
	stepsWriteKubeconfig(t, path, stepsClock.Add(365*24*time.Hour))
	return path
}

// stepsKubeconfigs is planFlags whose apply kubeconfig holds a fresh certificate.
func stepsKubeconfigs(t *testing.T) planFlags {
	return planFlags{policyKubeconfig: "/d/policy.kubeconfig", applyKubeconfig: stepsKubeconfigPath(t)}
}

// stepsCredentialSteps is a realSteps over a state plan whose apply kubeconfig
// holds a client certificate expiring at notAfter. Its render, apply, rollback
// and kubectl seams name themselves in *ran and return sentinel (kubectl returns
// the plan's held Deployment version), so a test sees which steps ran.
func stepsCredentialSteps(t *testing.T, notAfter time.Time, ran *[]string) (*realSteps, clusterapproval.Plan, error) {
	t.Helper()
	sentinel := errors.New("the step ran")
	dir := stepsTempDir(t)
	path := filepath.Join(dir, "gt-deployer-apply.kubeconfig")
	stepsWriteKubeconfig(t, path, notAfter)
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	verified := writeStepsRealPlan(t, filepath.Join(state, "plan"))
	s := &realSteps{state: state, kubeconfigs: planFlags{policyKubeconfig: "/d/policy.kubeconfig", applyKubeconfig: path}, now: stepsNow}
	s.kube = func(context.Context, string, []string, string, ...string) (string, int, error) {
		*ran = append(*ran, "kubectl")
		return `{"metadata":{"resourceVersion":"7"}}`, 0, nil
	}
	s.render = func(context.Context, update.RunFunc, io.Writer, string, planFlags) error {
		*ran = append(*ran, "render")
		return sentinel
	}
	s.apply = func(context.Context, update.RunFunc, io.Writer, string, string, planFlags) error {
		*ran = append(*ran, "apply")
		return sentinel
	}
	s.rollback = func(context.Context, update.RunFunc, io.Writer, string, string) error {
		*ran = append(*ran, "rollback")
		return sentinel
	}
	return s, verified, sentinel
}

// TestRealStepsRefuseAnExpiredApplyCredential: Plan, LiveVersions, Apply and
// Rollback refuse with a CredentialError naming gt-deployer-apply and its
// not-after time, and run no render, apply, rollback or kubectl call (gt-fo061b).
func TestRealStepsRefuseAnExpiredApplyCredential(t *testing.T) {
	t.Parallel()
	notAfter := stepsClock.Add(-24 * time.Hour)
	var ran []string
	s, plan, _ := stepsCredentialSteps(t, notAfter, &ran)
	for _, method := range []struct {
		name string
		call func() error
	}{
		{"Plan", func() error { _, err := s.Plan(context.Background(), "plan"); return err }},
		{"LiveVersions", func() error { _, err := s.LiveVersions(context.Background(), plan); return err }},
		{"Apply", func() error { return s.Apply(context.Background(), "plan", plan, plan.Versions) }},
		{"Rollback", func() error { return s.Rollback(context.Background(), "plan", plan) }},
	} {
		t.Run(method.name, func(t *testing.T) {
			err := method.call()
			var credential *deployerinbox.CredentialError
			if !errors.As(err, &credential) || credential.Name != "gt-deployer-apply" || credential.Problem != "expired "+notAfter.UTC().Format(time.RFC3339) {
				t.Fatalf("%s = %v, want a CredentialError naming gt-deployer-apply and the expired %s", method.name, err, notAfter.UTC().Format(time.RFC3339))
			}
		})
	}
	if len(ran) != 0 {
		t.Errorf("the refused methods ran %v, want no render, apply, rollback or kubectl call", ran)
	}
}

// TestRealStepsRefuseAnUnreadableApplyCredential: missing, directory,
// other-content kubeconfig, missing or unparseable certificate and StateUnknown
// with no error each refuse Plan, LiveVersions, Apply and Rollback naming the
// failed check, quoting neither content nor path (gt-fo061b, gt-vkhz2d).
func TestRealStepsRefuseAnUnreadableApplyCredential(t *testing.T) {
	t.Parallel()
	const secret = "the certificate bytes must never reach the answer"
	dir := stepsTempDir(t)
	missing := filepath.Join(dir, "missing.kubeconfig")
	withContent := filepath.Join(dir, "content.kubeconfig")
	if err := os.WriteFile(withContent, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(dir, "directory.kubeconfig")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	missingCert := filepath.Join(dir, "missing-cert.kubeconfig")
	if err := os.Remove(stepsWriteKubeconfig(t, missingCert, stepsClock.Add(365*24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	notParse := filepath.Join(dir, "not-parse.kubeconfig")
	notParseCert := stepsWriteKubeconfig(t, notParse, stepsClock.Add(365*24*time.Hour))
	if err := os.WriteFile(notParseCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte(secret)}), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, kubeconfig string
		unknown          bool
		want             string
	}{
		{"a missing kubeconfig", missing, false, "cannot be read: the kubeconfig is missing"},
		{"a kubeconfig path that is a directory", directory, false, "cannot be read: the kubeconfig could not be opened"},
		{"a kubeconfig that holds other content", withContent, false, "cannot be read: the data is not a kubeconfig"},
		{"a missing certificate file", missingCert, false, "cannot be read: could not read the certificate file missing-cert.kubeconfig.crt"},
		{"a certificate that does not parse", notParse, false, "cannot be read: the certificate in not-parse.kubeconfig.crt does not parse"},
		{"a StateUnknown with no error", notParse, true, "cannot be read"},
	}
	verbs := []struct {
		name string
		call func(*realSteps, clusterapproval.Plan) error
	}{
		{"Plan", func(s *realSteps, _ clusterapproval.Plan) error {
			_, err := s.Plan(context.Background(), "2026-12-09-plan")
			return err
		}},
		{"LiveVersions", func(s *realSteps, plan clusterapproval.Plan) error {
			_, err := s.LiveVersions(context.Background(), plan)
			return err
		}},
		{"Apply", func(s *realSteps, plan clusterapproval.Plan) error {
			return s.Apply(context.Background(), "2026-12-09-plan", plan, plan.Versions)
		}},
		{"Rollback", func(s *realSteps, plan clusterapproval.Plan) error {
			return s.Rollback(context.Background(), "2026-12-09-plan", plan)
		}},
	}
	for _, tt := range tests {
		for _, verb := range verbs {
			t.Run(tt.name+"/"+verb.name, func(t *testing.T) {
				t.Parallel()
				s := &realSteps{state: t.TempDir(), kubeconfigs: planFlags{applyKubeconfig: tt.kubeconfig}, now: stepsNow}
				if tt.unknown {
					s.certStatus = func([]byte, string, func(string) ([]byte, error), time.Time, time.Duration) (deployercred.State, time.Time, error) {
						return deployercred.StateUnknown, time.Time{}, nil
					}
				}
				err := verb.call(s, clusterapproval.Plan{})
				var credential *deployerinbox.CredentialError
				if !errors.As(err, &credential) || credential.Name != "gt-deployer-apply" || credential.Problem != tt.want {
					t.Fatalf("%s = %v, want a CredentialError naming gt-deployer-apply whose problem is %q", verb.name, err, tt.want)
				}
				if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), dir) {
					t.Errorf("%s = %v, want neither the file's content nor its path quoted", verb.name, err)
				}
			})
		}
	}
}

// TestRealStepsKubeconfigReadReason: applyKubeconfigReadReason names each wrapped kubeconfig error by its sentinel (gt-vkhz2d).
func TestRealStepsKubeconfigReadReason(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"missing", errors.Join(errors.New("open /secret/missing"), fs.ErrNotExist), "the kubeconfig is missing"},
		{"permission", errors.Join(errors.New("open /secret/perm"), fs.ErrPermission), "the kubeconfig may not be opened"},
		{"other", errors.New("open /secret/other: too many open files"), "the kubeconfig could not be opened"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := applyKubeconfigReadReason(tc.err); got != tc.want {
				t.Errorf("applyKubeconfigReadReason = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRealStepsWarnOfANearExpiryApplyCredential: after a step has run, Warning
// names gt-deployer-apply and its date when near expiry, and is empty when fresh (gt-4lmpxs).
func TestRealStepsWarnOfANearExpiryApplyCredential(t *testing.T) {
	t.Parallel()

	near := stepsClock.Add(2 * 24 * time.Hour)
	cases := []struct {
		name     string
		notAfter time.Time
		want     string
	}{
		{"near", near, "the gt-deployer-apply credential expires " + near.UTC().Format(time.RFC3339) + "; reissue it with the gt-negjz0 sitting before then"},
		{"fresh", stepsClock.Add(60 * 24 * time.Hour), ""},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var ran []string
			s, plan, _ := stepsCredentialSteps(t, tc.notAfter, &ran)
			if _, err := s.LiveVersions(context.Background(), plan); err != nil {
				t.Fatalf("LiveVersions = %v, want the live versions read so the credential check ran", err)
			}
			if got := s.Warning(); got != tc.want {
				t.Errorf("Warning = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRealStepsRecomputeTheNearExpiryWarning: a later check recomputes Warning (gt-yzbrsm).
func TestRealStepsRecomputeTheNearExpiryWarning(t *testing.T) {
	t.Parallel()
	near, later := stepsClock.Add(2*24*time.Hour), stepsClock.Add(3*24*time.Hour)
	phrase := func(at time.Time) string {
		return "the gt-deployer-apply credential expires " + at.UTC().Format(time.RFC3339) + "; reissue it with the gt-negjz0 sitting before then"
	}
	for _, tc := range []struct {
		name     string
		state    deployercred.State
		notAfter time.Time
		want     string
	}{
		{"fresh after near", deployercred.StateFresh, stepsClock.Add(60 * 24 * time.Hour), ""},
		{"later near after near", deployercred.StateNear, later, phrase(later)},
		{"expired after near", deployercred.StateExpired, stepsClock.Add(-24 * time.Hour), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, plan, _ := stepsCredentialSteps(t, near, new([]string))
			calls := 0
			s.certStatus = func(_ []byte, _ string, _ func(string) ([]byte, error), _ time.Time, _ time.Duration) (deployercred.State, time.Time, error) {
				if calls++; calls == 1 {
					return deployercred.StateNear, near, nil
				}
				return tc.state, tc.notAfter, nil
			}
			if _, err := s.LiveVersions(context.Background(), plan); err != nil || s.Warning() != phrase(near) {
				t.Fatalf("near LiveVersions = %v with Warning %q, want the near-expiry phrase", err, s.Warning())
			}
			_, err := s.LiveVersions(context.Background(), plan)
			refused := tc.state == deployercred.StateExpired
			if (err != nil) != refused || (refused && !errors.As(err, new(*deployerinbox.CredentialError))) {
				t.Errorf("second LiveVersions = %v, want refused %t with a CredentialError", err, refused)
			}
			if got := s.Warning(); got != tc.want {
				t.Errorf("Warning = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRealStepsLetAUsableApplyCredentialThrough: a fresh or near-expiry apply
// certificate lets Plan, LiveVersions, Apply and Rollback reach their step
// unchanged (gt-fo061b).
func TestRealStepsLetAUsableApplyCredentialThrough(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		notAfter time.Time
	}{
		{"fresh", stepsClock.Add(60 * 24 * time.Hour)},
		{"near", stepsClock.Add(2 * 24 * time.Hour)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var ran []string
			s, verified, sentinel := stepsCredentialSteps(t, tt.notAfter, &ran)
			ctx := context.Background()

			if _, err := s.LiveVersions(ctx, verified); err != nil {
				t.Errorf("LiveVersions = %v, want the live versions read", err)
			}
			if err := s.Apply(ctx, "plan", verified, verified.Versions); err != sentinel {
				t.Errorf("Apply = %v, want the apply step's error", err)
			}
			if err := s.Rollback(ctx, "plan", verified); err != sentinel {
				t.Errorf("Rollback = %v, want the rollback step's error", err)
			}
			if _, err := s.Plan(ctx, "plan"); err != sentinel {
				t.Errorf("Plan = %v, want the render step's error", err)
			}
		})
	}
}

// TestRealStepsRelativeCertificate: a kubeconfig naming its client certificate
// by a path relative to the kubeconfig's folder is resolved against that folder,
// and Plan passes the credential check to reach the render step (gt-fefrud).
func TestRealStepsRelativeCertificate(t *testing.T) {
	t.Parallel()
	dir := stepsTempDir(t)
	certPath := filepath.Join(dir, "certs", "apply.crt")
	if err := os.MkdirAll(filepath.Dir(certPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, stepsCertPEM(t, stepsClock.Add(60*24*time.Hour)), 0o600); err != nil {
		t.Fatal(err)
	}
	kubeconfig := filepath.Join(dir, "gt-deployer-apply.kubeconfig")
	doc := []byte("apiVersion: v1\nkind: Config\nusers:\n- name: gt-deployer-apply\n  user:\n    client-certificate: certs/apply.crt\n")
	if err := os.WriteFile(kubeconfig, doc, 0o600); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("the render step ran")
	s := &realSteps{state: filepath.Join(dir, "state"), kubeconfigs: planFlags{applyKubeconfig: kubeconfig}, now: stepsNow}
	s.render = func(context.Context, update.RunFunc, io.Writer, string, planFlags) error { return sentinel }
	if _, err := s.Plan(context.Background(), "2026-12-09-plan"); err != sentinel {
		t.Fatalf("Plan = %v, want the render step reached", err)
	}
	if got := s.Warning(); got != "" {
		t.Errorf("Warning = %q, want empty for a fresh certificate", got)
	}
}
