package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/clusterapproval"
	"github.com/steveyegge/gastown/internal/update"
)

// clusterApplyFileSHA is the hex SHA-256 of data, as plan.json records a plan file's hash.
func clusterApplyFileSHA(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// shapeWebFile is readWebFile with the hash of readWebDoc, the bytes the plan
// directory holds for it. readWebFile's placeholder hash would now be refused.
var shapeWebFile = planRecordFile{Name: readWebFile.Name, Phase: readWebFile.Phase, SHA256: clusterApplyFileSHA(readWebDoc), Revision: readWebFile.Revision, ResourceVersion: readWebFile.ResourceVersion}

// shapeAbsentDoc is a Deployment the cluster does not hold: its plan file names
// no resourceVersion, so only the hash check reads it.
var shapeAbsentDoc = []byte("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: api\n  namespace: gastown\n")

// shapeAbsentFile is the plan record's entry for shapeAbsentDoc.
var shapeAbsentFile = planRecordFile{Name: "deployment-api.yaml", Phase: planPhaseWorkloads, SHA256: clusterApplyFileSHA(shapeAbsentDoc), Absent: true}

// shapeKube is a RunFunc that counts every cluster call, so a run that applies
// nothing can be shown to have made none.
func shapeKube(calls *int) update.RunFunc {
	return func(context.Context, string, []string, string, ...string) (string, int, error) {
		*calls++
		return "", 0, nil
	}
}

// shapeVerifier is an approvalVerifier that counts its calls and returns want,
// so a run can be shown to have verified once, with a chosen result, or not at
// all.
func shapeVerifier(calls *int, want error) approvalVerifier {
	return func(clusterapproval.Record, planRecord) error {
		*calls++
		return want
	}
}

// shapeApprovalFor is an approval record approving the plan sha256 sha.
func shapeApprovalFor(sha string) []byte {
	return []byte(`{"act":"apply-plan","cluster":"control","plan_sha256":"` + sha + `","proposal_id":"0123456789ab","approved_at":"2026-11-26T08:00:00Z","expires_at":"2026-11-26T09:00:00Z"}`)
}

// shapeLiveKube is a RunFunc that records every kubectl call's arguments and
// stdin. When answer is set it answers each call through it; otherwise it
// answers every call with out at exit, failing with err, so a test can choose the
// cluster's answer and show which calls the run made.
type shapeLiveKube struct {
	calls  [][]string
	stdins []string
	out    string
	exit   int
	err    error
	answer func(args []string) (string, int, error)
}

func (k *shapeLiveKube) run(ctx context.Context, _ string, _ []string, _ string, args ...string) (string, int, error) {
	k.calls = append(k.calls, args)
	k.stdins = append(k.stdins, string(runStdinOf(ctx)))
	if k.answer != nil {
		return k.answer(args)
	}
	return k.out, k.exit, k.err
}

// shapeVerb is a recorded call's arguments with a leading --kubeconfig pair
// dropped, so a test reads the verb whatever runner the apply went through.
func shapeVerb(args []string) []string {
	if len(args) >= 2 && args[0] == "--kubeconfig" {
		return args[2:]
	}
	return args
}

// shapeAnswering answers the cluster calls an apply makes: the recheck read of a
// Deployment answers the live object at versions[name], an apply succeeds, a
// rollout status succeeds, and the Available read answers available. A Deployment
// missing from versions reads as one the cluster does not hold.
func shapeAnswering(versions map[string]string, available string) func(args []string) (string, int, error) {
	return shapeAnsweringNames(versions, func(string) string { return available })
}

// shapeAnsweringNames is shapeAnswering with the Deployment's Available condition
// read from availableFor(name), so a test can hold one Deployment back.
func shapeAnsweringNames(versions map[string]string, availableFor func(name string) string) func(args []string) (string, int, error) {
	return func(args []string) (string, int, error) {
		v := shapeVerb(args)
		switch {
		case len(v) > 0 && v[0] == "apply":
			return "", 0, nil
		case len(v) > 1 && v[0] == "rollout" && v[1] == "status":
			return "", 0, nil
		case len(v) > 2 && v[0] == "get" && (v[1] == "deployment" || strings.HasPrefix(v[1], "deployment/")):
			if strings.HasPrefix(v[len(v)-1], "jsonpath") {
				return availableFor(v[2]), 0, nil
			}
			name := strings.TrimPrefix(v[1], "deployment/")
			version, ok := versions[name]
			if !ok {
				return "", 0, nil
			}
			return `{"metadata":{"name":"` + name + `","namespace":"gastown","resourceVersion":"` + version + `"}}`, 0, nil
		}
		return "", 0, nil
	}
}

// shapeApplies counts recorded calls that carry an apply verb, so a run that
// applied nothing can be shown to have made no apply call.
func shapeApplies(calls [][]string) int {
	var n int
	for _, args := range calls {
		for _, arg := range args {
			if arg == "apply" {
				n++
				break
			}
		}
	}
	return n
}

// shapeLiveAt is the get answer for the plan's web Deployment at version.
func shapeLiveAt(version string) string {
	return `{"metadata":{"name":"web","namespace":"gastown","resourceVersion":"` + version + `"}}`
}

// TestClusterShapeApplyUnreadablePlan: a plan that cannot be read returns the
// reader's error and makes no cluster call.
func TestClusterShapeApplyUnreadablePlan(t *testing.T) {
	t.Parallel()
	var calls int
	err := runTownClusterApply(context.Background(), shapeKube(&calls), io.Discard,
		filepath.Join(t.TempDir(), "plan"), filepath.Join(t.TempDir(), "approval.json"), readKubeconfs, nil)
	if err == nil || !strings.Contains(err.Error(), "the plan record cannot be read") {
		t.Fatalf("runTownClusterApply returned %v, want the plan read error", err)
	}
	if calls != 0 {
		t.Errorf("runTownClusterApply made %d cluster calls, want none", calls)
	}
}

// shapeFlags gives both phases a kubeconfig, so a plan holding files in each can run.
var shapeFlags = planFlags{policyKubeconfig: "/keys/policy.kubeconfig", applyKubeconfig: "/keys/apply.kubeconfig"}

// shapePolicyDoc is a static ValidatingAdmissionPolicy, a document phase P applies.
var shapePolicyDoc = []byte("apiVersion: admissionregistration.k8s.io/v1\nkind: ValidatingAdmissionPolicy\nmetadata:\n  name: gt-policy\n")

// shapePolicyFile is the plan record's phase P entry for shapePolicyDoc.
var shapePolicyFile = planRecordFile{Name: "policy.yaml", Phase: planPhaseStatic, SHA256: clusterApplyFileSHA(shapePolicyDoc)}

// shapeApplyCalls returns each call that carries an apply verb, in call order,
// as its arguments and the stdin it was sent.
func shapeApplyCalls(k *shapeLiveKube) (calls [][]string, stdins []string) {
	for i, call := range k.calls {
		if slices.Contains(call, "apply") {
			calls = append(calls, call)
			stdins = append(stdins, k.stdins[i])
		}
	}
	return calls, stdins
}

// TestClusterShapeApplyReadablePlan: a plan and approval that read, an approval
// the verifier accepts, and a live Deployment at the plan's resourceVersion are
// applied: the run re-reads the Deployment under the plan's kubeconfig, then
// applies its file once under the apply kubeconfig, sending the checked bytes on
// stdin, waits for its rollout and Available condition, and returns nil.
func TestClusterShapeApplyReadablePlan(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), readWebDoc)
	writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(shapeWebFile))
	writeReadFile(t, filepath.Join(dir, "approval.json"), readApprovalOK)
	kube := &shapeLiveKube{answer: shapeAnswering(map[string]string{"web": "7"}, "True")}
	var verified int
	if err := runTownClusterApply(context.Background(), kube.run, io.Discard, dir, filepath.Join(dir, "approval.json"), readKubeconfs, shapeVerifier(&verified, nil)); err != nil {
		t.Fatalf("runTownClusterApply returned %v, want the plan applied", err)
	}
	if verified != 1 {
		t.Errorf("runTownClusterApply called verify %d times, want once", verified)
	}
	applies, stdins := shapeApplyCalls(kube)
	if len(kube.calls) != 4 || len(applies) != 1 {
		t.Fatalf("runTownClusterApply made the calls %v, want one read, one apply and the wait's two reads", kube.calls)
	}
	want := []string{"--kubeconfig", readKubeconfs.applyKubeconfig, "apply", "-f", "-"}
	if !slices.Equal(applies[0], want) {
		t.Errorf("the apply's arguments %v, want %v", applies[0], want)
	}
	if stdins[0] != string(readWebDoc) {
		t.Errorf("the apply's stdin %q, want the checked bytes %q", stdins[0], string(readWebDoc))
	}
}

// TestClusterShapeApplyPhases: phase P's file is applied first, under the policy
// kubeconfig, then phase W's, under the apply kubeconfig, each from its own
// checked bytes, and no file is applied under the other phase's.
func TestClusterShapeApplyPhases(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeReadFile(t, filepath.Join(dir, "policy.yaml"), shapePolicyDoc)
	writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), readWebDoc)
	writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(shapePolicyFile, shapeWebFile))
	approvalPath := filepath.Join(dir, "approval.json")
	writeReadFile(t, approvalPath, readApprovalOK)
	kube := &shapeLiveKube{answer: shapeAnswering(map[string]string{"web": "7"}, "True")}
	var verified int
	if err := runTownClusterApply(context.Background(), kube.run, io.Discard, dir, approvalPath, shapeFlags, shapeVerifier(&verified, nil)); err != nil {
		t.Fatalf("runTownClusterApply returned %v, want the plan applied", err)
	}
	applies, stdins := shapeApplyCalls(kube)
	want := [][]string{
		{"--kubeconfig", shapeFlags.policyKubeconfig, "apply", "-f", "-"},
		{"--kubeconfig", shapeFlags.applyKubeconfig, "apply", "-f", "-"},
	}
	if !slices.EqualFunc(applies, want, func(a, b []string) bool { return slices.Equal(a, b) }) {
		t.Errorf("runTownClusterApply applied %v, want phase P's file under the policy kubeconfig, then phase W's under the apply kubeconfig: %v", applies, want)
	}
	wantStdin := []string{string(shapePolicyDoc), string(readWebDoc)}
	if !slices.Equal(stdins, wantStdin) {
		t.Errorf("runTownClusterApply applied the stdin %q, want each file's checked bytes %q", stdins, wantStdin)
	}
}

// TestClusterApplyLedgerBesideApproval: a run by hand keeps its ledger beside the
// approval record — one applied line when it can be written, and an error saying
// the objects were applied when it cannot.
func TestClusterApplyLedgerBesideApproval(t *testing.T) {
	t.Parallel()
	t.Run("an applied run records beside the approval", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeReadFile(t, filepath.Join(dir, "policy.yaml"), shapePolicyDoc)
		writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(shapePolicyFile))
		approvalPath := filepath.Join(dir, "approval.json")
		writeReadFile(t, approvalPath, readApprovalOK)
		var calls, verified int
		if err := runTownClusterApply(context.Background(), shapeKube(&calls), io.Discard, dir, approvalPath, shapeFlags, shapeVerifier(&verified, nil)); err != nil {
			t.Fatalf("runTownClusterApply returned %v, want the plan applied", err)
		}
		data, err := os.ReadFile(applyLedgerPath(approvalPath))
		var entry applyLedgerEntry
		if err != nil || json.Unmarshal(bytes.TrimSpace(data), &entry) != nil || entry.Result != applyResultApplied {
			t.Errorf("the ledger beside the approval = %q, %v, want one applied line", data, err)
		}
	})
	t.Run("a ledger that cannot be written says the objects were already applied", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeReadFile(t, filepath.Join(dir, "policy.yaml"), shapePolicyDoc)
		writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(shapePolicyFile))
		writeReadFile(t, filepath.Join(dir, "approval.json"), readApprovalOK)
		if err := os.Mkdir(filepath.Join(dir, applyLedgerName), 0o700); err != nil {
			t.Fatal(err)
		}
		var applied, verified int
		kube := func(_ context.Context, _ string, _ []string, _ string, args ...string) (string, int, error) {
			if slices.Contains(args, "apply") {
				applied++
			}
			return "", 0, nil
		}
		err := runTownClusterApply(context.Background(), kube, io.Discard, dir, filepath.Join(dir, "approval.json"), shapeFlags, shapeVerifier(&verified, nil))
		if applied != 1 {
			t.Errorf("runTownClusterApply applied %d files, want the one file applied before the ledger failed", applied)
		}
		if err == nil || !strings.Contains(err.Error(), "the objects were already applied") {
			t.Errorf("runTownClusterApply = %v, want a ledger error saying the objects were already applied", err)
		}
	})
}

// TestClusterShapeApplyDocumentKinds: a plan file holding a Secret in either
// phase, or a static policy document or Role in phase W, is refused before any
// cluster call, so verify never runs and nothing is applied. A Secret after a
// Deployment document, or inside a List or a typed SecretList, is refused too, so
// every document and every list item is read, and a document that does not decode
// is refused.
func TestClusterShapeApplyDocumentKinds(t *testing.T) {
	t.Parallel()
	secretDoc := []byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: api-key\n  namespace: gastown\n")
	roleDoc := []byte("apiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata:\n  name: r\n  namespace: gastown\n")
	listSecretDoc := []byte("apiVersion: v1\nkind: List\nitems:\n- apiVersion: v1\n  kind: Secret\n  metadata:\n    name: api-key\n    namespace: gastown\n")
	typedListSecretDoc := []byte("apiVersion: v1\nkind: SecretList\nitems:\n- apiVersion: v1\n  metadata:\n    name: api-key\n    namespace: gastown\n")
	tests := []struct {
		name    string
		phase   string
		doc     []byte
		wantErr string
	}{
		{name: "a Secret in phase P", phase: planPhaseStatic, doc: secretDoc, wantErr: "holds a Secret"},
		{name: "a Secret in phase W", phase: planPhaseWorkloads, doc: secretDoc, wantErr: "holds a Secret"},
		{name: "a Secret after a Deployment document", phase: planPhaseWorkloads, doc: append(append([]byte{}, readWebDoc...), append([]byte("---\n"), secretDoc...)...), wantErr: "holds a Secret"},
		{name: "a Secret inside a List", phase: planPhaseWorkloads, doc: listSecretDoc, wantErr: "holds a Secret"},
		{name: "a Secret inside a SecretList", phase: planPhaseStatic, doc: typedListSecretDoc, wantErr: "holds a Secret"},
		{name: "a ValidatingAdmissionPolicy in phase W", phase: planPhaseWorkloads, doc: shapePolicyDoc, wantErr: "in phase W"},
		{name: "a Role in phase W", phase: planPhaseWorkloads, doc: roleDoc, wantErr: "in phase W"},
		{name: "a document that does not decode", phase: planPhaseWorkloads, doc: []byte("kind: [unclosed\n"), wantErr: "does not decode"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeReadFile(t, filepath.Join(dir, "doc.yaml"), tc.doc)
			writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(planRecordFile{Name: "doc.yaml", Phase: tc.phase, SHA256: clusterApplyFileSHA(tc.doc), Absent: true}))
			approvalPath := filepath.Join(dir, "approval.json")
			writeReadFile(t, approvalPath, readApprovalOK)
			kube := &shapeLiveKube{out: shapeLiveAt("7")}
			var verified int
			err := runTownClusterApply(context.Background(), kube.run, io.Discard, dir, approvalPath, shapeFlags, shapeVerifier(&verified, nil))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "nothing was applied") {
				t.Fatalf("runTownClusterApply returned %v, want a refusal naming %q and nothing applied", err, tc.wantErr)
			}
			if verified != 0 || len(kube.calls) != 0 {
				t.Errorf("runTownClusterApply called verify %d times and made the calls %v, want none", verified, kube.calls)
			}
		})
	}
}

// TestClusterShapeApplyPhaseWKinds: on a control plan, phase W refuses each policy and RBAC kind; phase P applies them.
func TestClusterShapeApplyPhaseWKinds(t *testing.T) {
	t.Parallel()
	const rbac, policy = "rbac.authorization.k8s.io/v1", "admissionregistration.k8s.io/v1"
	type row struct {
		name, cluster, phase string
		doc                  []byte
	}
	var rows []row
	for _, k := range []struct{ api, kind string }{
		{policy, validatingPolicyKind}, {policy, validatingPolicyBindKind},
		{policy, mutatingPolicyKind}, {policy, mutatingPolicyBindKind},
		{rbac, clusterRoleKind}, {rbac, clusterRoleBindingKind}, {rbac, roleKind}, {rbac, roleBindingKind},
	} {
		for _, phase := range []string{planPhaseWorkloads, planPhaseStatic} {
			rows = append(rows, row{k.kind + " in phase " + phase, clusterControl, phase, shapeDoc(k.api, k.kind, "x", "gastown")})
		}
	}
	list := []byte("apiVersion: v1\nkind: List\nitems:\n- apiVersion: " + rbac + "\n  kind: RoleBinding\n  metadata:\n    name: rb\n    namespace: gastown\n")
	rows = append(rows,
		row{"a RoleBinding inside a List in phase W", clusterControl, planPhaseWorkloads, list},
		row{"a Role in phase W with no cluster", "", planPhaseWorkloads, shapeDoc(rbac, roleKind, "x", "gastown")},
	)
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeReadFile(t, filepath.Join(dir, "doc.yaml"), tc.doc)
			data, err := json.Marshal(planRecord{Cluster: tc.cluster, ID: readSHA, Files: []planRecordFile{{Name: "doc.yaml", Phase: tc.phase, SHA256: clusterApplyFileSHA(tc.doc)}}})
			if err != nil {
				t.Fatal(err)
			}
			writeReadFile(t, filepath.Join(dir, planFileName), data)
			writeReadFile(t, filepath.Join(dir, "approval.json"), readApprovalOK)
			kube := &shapeLiveKube{out: shapeLiveAt("7")}
			var verified int
			err = runTownClusterApply(context.Background(), kube.run, io.Discard, dir, filepath.Join(dir, "approval.json"), shapeFlags, shapeVerifier(&verified, nil))
			applies, _ := shapeApplyCalls(kube)
			if tc.phase == planPhaseStatic {
				want := []string{"--kubeconfig", shapeFlags.policyKubeconfig, "apply", "-f", "-"}
				if err != nil || len(applies) != 1 || !slices.Equal(applies[0], want) {
					t.Fatalf("runTownClusterApply returned %v and applied %v, want phase P to apply it once under %v", err, applies, want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "in phase W") || !strings.Contains(err.Error(), "nothing was applied") || verified != 0 || len(kube.calls) != 0 {
				t.Fatalf("runTownClusterApply returned %v after %d verify calls and calls %v, want a phase W refusal with nothing applied", err, verified, kube.calls)
			}
		})
	}
}

// TestClusterShapeApplyMissingFlag: applyPlanFiles reads every phase's kubeconfig
// before its first apply, so a phase without its flag refuses with nothing
// applied — phase P's file is not applied before phase W's missing flag is found
// — a file whose phase is not one of the plan's two is refused rather than
// dropped, and the refusal names the apply command, not the plan.
func TestClusterShapeApplyMissingFlag(t *testing.T) {
	t.Parallel()
	policy := applyPlanFile{file: shapePolicyFile, data: shapePolicyDoc}
	web := applyPlanFile{file: shapeWebFile, data: readWebDoc}
	tests := []struct {
		name    string
		files   []applyPlanFile
		flags   planFlags
		wantErr string
	}{
		{name: "phase P's kubeconfig is missing", files: []applyPlanFile{policy}, flags: planFlags{applyKubeconfig: "/keys/apply.kubeconfig"}, wantErr: "--policy-kubeconfig"},
		{name: "phase W's kubeconfig is missing after phase P's file", files: []applyPlanFile{policy, web}, flags: planFlags{policyKubeconfig: "/keys/policy.kubeconfig"}, wantErr: "--apply-kubeconfig"},
		{name: "a file's phase is not one of the plan's two", files: []applyPlanFile{{file: planRecordFile{Name: "x.yaml", Phase: "X"}, data: shapePolicyDoc}}, flags: shapeFlags, wantErr: "is not a plan phase"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls int
			kube := func(context.Context, string, []string, string, ...string) (string, int, error) {
				calls++
				return "", 0, nil
			}
			_, err := applyPlanFiles(context.Background(), kube, io.Discard, t.TempDir(), tc.files, tc.flags)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "nothing was applied") {
				t.Fatalf("applyPlanFiles returned %v, want a refusal naming %q and nothing applied", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), "gt town cluster plan") {
				t.Errorf("applyPlanFiles returned the plan command's error %v, want the apply's", err)
			}
			if calls != 0 {
				t.Errorf("applyPlanFiles made %d calls, want none", calls)
			}
		})
	}
}

// TestClusterShapeApplyPartial: an apply that fails stops the run, with no
// further apply call, and the error names the files applied and not applied and
// says nothing was rolled back.
func TestClusterShapeApplyPartial(t *testing.T) {
	t.Parallel()
	orderedNames := []string{"policy.yaml", "deployment-web.yaml"}
	tests := []struct {
		name    string
		failing string
		wantErr string
	}{
		{name: "the phase P apply fails", failing: "policy.yaml", wantErr: "applied nothing and not applied policy.yaml, deployment-web.yaml"},
		{name: "the phase W apply fails", failing: "deployment-web.yaml", wantErr: "applied policy.yaml and not applied deployment-web.yaml"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeReadFile(t, filepath.Join(dir, "policy.yaml"), shapePolicyDoc)
			writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), readWebDoc)
			writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(shapePolicyFile, shapeWebFile))
			approvalPath := filepath.Join(dir, "approval.json")
			writeReadFile(t, approvalPath, readApprovalOK)
			var applied []string
			kube := func(_ context.Context, _ string, _ []string, _ string, args ...string) (string, int, error) {
				if !slices.Contains(args, "apply") {
					return shapeLiveAt("7"), 0, nil
				}
				file := orderedNames[len(applied)]
				applied = append(applied, file)
				if file == tc.failing {
					return "", 1, nil
				}
				return "", 0, nil
			}
			var verified int
			err := runTownClusterApply(context.Background(), kube, io.Discard, dir, approvalPath, shapeFlags, shapeVerifier(&verified, nil))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "nothing was rolled back") {
				t.Fatalf("runTownClusterApply returned %v, want a partial-apply error naming %q", err, tc.wantErr)
			}
			if applied[len(applied)-1] != tc.failing {
				t.Errorf("runTownClusterApply applied %v after the failing %s, want none", applied, tc.failing)
			}
		})
	}
}

// TestClusterShapeApplyClusterMoved: a held Deployment the cluster no longer
// holds at the plan's resourceVersion ends the run before any apply, saying
// nothing was applied: another version, no version, an object that is gone, and
// a read that failed are each refused.
func TestClusterShapeApplyClusterMoved(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		out     string
		exit    int
		err     error
		wantErr string
	}{
		{name: "the live Deployment is at another resourceVersion", out: shapeLiveAt("8"), wantErr: "not the version the plan names"},
		{name: "the live Deployment has no resourceVersion", out: `{"metadata":{}}`, wantErr: "not the version the plan names"},
		{name: "the cluster no longer holds the Deployment", wantErr: "no longer holds"},
		{name: "the read exits nonzero", out: `{}`, exit: 1, wantErr: "cannot re-read"},
		{name: "the read fails", err: errors.New("kubectl not found"), wantErr: "cannot re-read"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), readWebDoc)
			writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(shapeWebFile))
			approvalPath := filepath.Join(dir, "approval.json")
			writeReadFile(t, approvalPath, readApprovalOK)
			kube := &shapeLiveKube{out: tc.out, exit: tc.exit, err: tc.err}
			var verified int
			err := runTownClusterApply(context.Background(), kube.run, io.Discard, dir, approvalPath, readKubeconfs, shapeVerifier(&verified, nil))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "nothing was applied") {
				t.Fatalf("runTownClusterApply returned %v, want the moved-cluster refusal naming %q and nothing applied", err, tc.wantErr)
			}
			if verified != 1 {
				t.Errorf("runTownClusterApply called verify %d times, want once", verified)
			}
			if len(kube.calls) != 1 || shapeApplies(kube.calls) != 0 {
				t.Errorf("runTownClusterApply made the calls %v, want one read and no apply", kube.calls)
			}
		})
	}
}

// TestClusterShapeApplyOtherPlan: an approval that authorizes another plan's
// sha256 is refused before verify, so the verifier is never called and no
// cluster call is made.
func TestClusterShapeApplyOtherPlan(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), readWebDoc)
	writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(shapeWebFile))
	approvalPath := filepath.Join(dir, "approval.json")
	writeReadFile(t, approvalPath, shapeApprovalFor(strings.Repeat("cd", 32)))
	var calls, verified int
	err := runTownClusterApply(context.Background(), shapeKube(&calls), io.Discard, dir, approvalPath, readKubeconfs, shapeVerifier(&verified, nil))
	if err == nil || !strings.Contains(err.Error(), "another plan") || !strings.Contains(err.Error(), "nothing was applied") {
		t.Fatalf("runTownClusterApply returned %v, want an error saying the approval is for another plan and nothing was applied", err)
	}
	if verified != 0 {
		t.Errorf("runTownClusterApply called verify %d times, want none", verified)
	}
	if calls != 0 {
		t.Errorf("runTownClusterApply made %d cluster calls, want none", calls)
	}
}

// TestClusterShapeApplyVerifierError: a verifier that refuses the approval ends
// the run with its error, saying nothing was applied, and no cluster call.
func TestClusterShapeApplyVerifierError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), readWebDoc)
	writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(shapeWebFile))
	approvalPath := filepath.Join(dir, "approval.json")
	writeReadFile(t, approvalPath, readApprovalOK)
	var calls, verified int
	err := runTownClusterApply(context.Background(), shapeKube(&calls), io.Discard, dir, approvalPath, readKubeconfs, shapeVerifier(&verified, errors.New("the approval expired")))
	if err == nil || !strings.Contains(err.Error(), "the approval expired") || !strings.Contains(err.Error(), "nothing was applied") {
		t.Fatalf("runTownClusterApply returned %v, want the verifier's error saying nothing was applied", err)
	}
	if verified != 1 {
		t.Errorf("runTownClusterApply called verify %d times, want once", verified)
	}
	if calls != 0 {
		t.Errorf("runTownClusterApply made %d cluster calls, want none", calls)
	}
}

// TestClusterShapeApplyUnreadableApproval: a plan that reads and an approval
// that does not returns the approval reader's error and makes no cluster call.
func TestClusterShapeApplyUnreadableApproval(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		missing bool   // no approval file at the path
		data    []byte // the approval file's bytes when it is written
		wantErr string
	}{
		{name: "a missing approval record", missing: true, wantErr: "there is no approval record"},
		{name: "a malformed approval record", data: []byte("{}"), wantErr: "is not a valid approval record"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), readWebDoc)
			writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(shapeWebFile))
			approvalPath := filepath.Join(dir, "approval.json")
			if !tc.missing {
				writeReadFile(t, approvalPath, tc.data)
			}
			var calls int
			err := runTownClusterApply(context.Background(), shapeKube(&calls), io.Discard, dir, approvalPath, readKubeconfs, nil)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("runTownClusterApply returned %v, want an error naming %q", err, tc.wantErr)
			}
			if calls != 0 {
				t.Errorf("runTownClusterApply made %d cluster calls, want none", calls)
			}
		})
	}
}

// shapeLedgerLines reads the ledger the runs write beside the approval record at
// approvalPath, one decoded entry per line.
func shapeLedgerLines(t *testing.T, approvalPath string) []applyLedgerEntry {
	t.Helper()
	path := applyLedgerPath(approvalPath)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the ledger %s: %v", path, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	entries := make([]applyLedgerEntry, 0, len(lines))
	for _, line := range lines {
		var entry applyLedgerEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("the ledger line %q: %v", line, err)
		}
		entries = append(entries, entry)
	}
	return entries
}

// TestClusterShapeApplyLedger: every run appends one line to the ledger beside
// the approval record, a refused run included. The applied run's line names its
// plan, the file it applied and the result applied; the refused run's line says
// refused and names no file. Each line carries a time, and the ledger is created
// 0644, the mode the operator reads it in.
func TestClusterShapeApplyLedger(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), readWebDoc)
	writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(shapeWebFile))
	approvalPath := filepath.Join(dir, "approval.json")
	writeReadFile(t, approvalPath, readApprovalOK)
	kube := &shapeLiveKube{answer: shapeAnswering(map[string]string{"web": "7"}, "True")}
	var verified int
	if err := runTownClusterApply(context.Background(), kube.run, io.Discard, dir, approvalPath, readKubeconfs, shapeVerifier(&verified, nil)); err != nil {
		t.Fatalf("the applied run returned %v, want the plan applied", err)
	}
	// A refused run: the plan file no longer hashes to what plan.json records.
	writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), append(append([]byte{}, readWebDoc...), "# edited\n"...))
	if err := runTownClusterApply(context.Background(), kube.run, io.Discard, dir, approvalPath, readKubeconfs, shapeVerifier(&verified, nil)); err == nil {
		t.Fatal("the refused run was applied, want a refusal")
	}
	lines := shapeLedgerLines(t, approvalPath)
	if len(lines) != 2 {
		t.Fatalf("the ledger holds %d lines, want one per run", len(lines))
	}
	applied, refused := lines[0], lines[1]
	if applied.Result != applyResultApplied || applied.Plan != readSHA || !slices.Equal(applied.Objects, []string{"deployment-web.yaml"}) {
		t.Errorf("the applied run's line = %+v, want the plan %s, the file it applied and the result %q", applied, readSHA, applyResultApplied)
	}
	if refused.Result != applyResultRefused || len(refused.Objects) != 0 || refused.Plan != readSHA {
		t.Errorf("the refused run's line = %+v, want the plan %s, no file and the result %q", refused, readSHA, applyResultRefused)
	}
	if applied.TS.IsZero() || refused.TS.IsZero() {
		t.Errorf("the ledger lines hold the times %v and %v, want both recorded", applied.TS, refused.TS)
	}
	info, err := os.Stat(applyLedgerPath(approvalPath))
	if err != nil {
		t.Fatalf("stating the ledger: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o644 {
		t.Errorf("the ledger's mode is %04o, want 0644 so the operator can read it", perm)
	}
}

// TestClusterShapeApplyLedgerPartial: a run that applies phase P's file and then
// fails phase W's records the result partial and the one file it applied.
func TestClusterShapeApplyLedgerPartial(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeReadFile(t, filepath.Join(dir, "policy.yaml"), shapePolicyDoc)
	writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), readWebDoc)
	writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(shapePolicyFile, shapeWebFile))
	approvalPath := filepath.Join(dir, "approval.json")
	writeReadFile(t, approvalPath, readApprovalOK)
	kube := func(_ context.Context, _ string, _ []string, _ string, args ...string) (string, int, error) {
		switch {
		case !slices.Contains(args, "apply"):
			return shapeLiveAt("7"), 0, nil
		case slices.Contains(args, shapeFlags.applyKubeconfig):
			return "", 1, nil
		}
		return "", 0, nil
	}
	var verified int
	if err := runTownClusterApply(context.Background(), kube, io.Discard, dir, approvalPath, shapeFlags, shapeVerifier(&verified, nil)); err == nil {
		t.Fatal("a failed phase W apply was reported as applied, want a partial apply")
	}
	lines := shapeLedgerLines(t, approvalPath)
	if len(lines) != 1 {
		t.Fatalf("the ledger holds %d lines, want one for the run", len(lines))
	}
	if lines[0].Result != applyResultPartial || !slices.Equal(lines[0].Objects, []string{"policy.yaml"}) || lines[0].Plan != readSHA {
		t.Errorf("the partial run's line = %+v, want the plan %s, the file it applied and the result %q", lines[0], readSHA, applyResultPartial)
	}
}

// TestClusterShapeApplyLedgerNotRecorded: a run whose ledger line cannot be
// written is an error saying so — a good apply included, so an apply that
// changed the cluster is never reported as recorded — and a refused run keeps
// its own error beside it.
func TestClusterShapeApplyLedgerNotRecorded(t *testing.T) {
	t.Parallel()
	t.Run("a good apply", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), readWebDoc)
		writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(shapeWebFile))
		approvalPath := filepath.Join(dir, "approval.json")
		writeReadFile(t, approvalPath, readApprovalOK)
		// A directory at the ledger path makes the append impossible.
		if err := os.Mkdir(applyLedgerPath(approvalPath), 0o700); err != nil {
			t.Fatal(err)
		}
		kube := &shapeLiveKube{answer: shapeAnswering(map[string]string{"web": "7"}, "True")}
		var verified int
		err := runTownClusterApply(context.Background(), kube.run, io.Discard, dir, approvalPath, readKubeconfs, shapeVerifier(&verified, nil))
		if err == nil || !strings.Contains(err.Error(), "ledger line could not be written") {
			t.Fatalf("runTownClusterApply = %v, want an error saying the ledger line could not be written", err)
		}
		if shapeApplies(kube.calls) != 1 {
			t.Errorf("the run made %d apply calls, want the one apply its error still reports", shapeApplies(kube.calls))
		}
	})
	t.Run("a refused run", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), readWebDoc)
		writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(shapeWebFile))
		approvalPath := filepath.Join(dir, "approval.json") // no approval record: the run refuses
		if err := os.Mkdir(applyLedgerPath(approvalPath), 0o700); err != nil {
			t.Fatal(err)
		}
		var calls int
		err := runTownClusterApply(context.Background(), shapeKube(&calls), io.Discard, dir, approvalPath, readKubeconfs, nil)
		if err == nil || !strings.Contains(err.Error(), "there is no approval record") || !strings.Contains(err.Error(), "ledger line could not be written") {
			t.Fatalf("runTownClusterApply = %v, want the refusal and the ledger error", err)
		}
	})
}

// shapeLedgerEntry is a good ledger line for the refusal rows to append.
var shapeLedgerEntry = applyLedgerEntry{TS: time.Now().UTC(), Plan: readSHA, Objects: []string{"deployment-web.yaml"}, Result: applyResultApplied}

// shapeLedgerFake is an applyLedgerWriter whose write or close fails, the two
// failures a full disk would cause.
type shapeLedgerFake struct {
	writeErr error
	closeErr error
	written  []byte
}

func (f *shapeLedgerFake) Write(b []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	f.written = append(f.written, b...)
	return len(b), nil
}

func (f *shapeLedgerFake) Close() error { return f.closeErr }

// TestClusterShapeApplyLedgerRefuses: an append that cannot build its line, or
// whose ledger path is a symlink, cannot be checked, cannot be opened, cannot be
// written or cannot be closed, is an error and records nothing.
func TestClusterShapeApplyLedgerRefuses(t *testing.T) {
	t.Parallel()
	t.Run("a line that cannot be encoded", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), applyLedgerName)
		entry := shapeLedgerEntry
		entry.TS = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
		err := appendApplyLedger(path, entry)
		if err == nil || !strings.Contains(err.Error(), "cannot be built") {
			t.Fatalf("appendApplyLedger = %v, want the line cannot be built", err)
		}
		if _, statErr := os.Stat(path); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("appendApplyLedger wrote %s, want nothing", path)
		}
	})
	t.Run("a symlink at the ledger path", func(t *testing.T) {
		t.Parallel()
		target := filepath.Join(t.TempDir(), "target.jsonl")
		path := filepath.Join(t.TempDir(), applyLedgerName)
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		err := appendApplyLedger(path, shapeLedgerEntry)
		if err == nil || !strings.Contains(err.Error(), "is a symlink") {
			t.Fatalf("appendApplyLedger = %v, want the symlink refused", err)
		}
		if _, statErr := os.Stat(target); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("appendApplyLedger wrote through the symlink to %s, want nothing", target)
		}
	})
	t.Run("a ledger path that cannot be checked", func(t *testing.T) {
		t.Parallel()
		parent := filepath.Join(t.TempDir(), "file")
		writeReadFile(t, parent, []byte("x"))
		err := appendApplyLedger(filepath.Join(parent, applyLedgerName), shapeLedgerEntry)
		if err == nil || !strings.Contains(err.Error(), "cannot be checked") {
			t.Fatalf("appendApplyLedger = %v, want the path cannot be checked", err)
		}
	})
	t.Run("a ledger that cannot be opened", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), applyLedgerName)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		err := appendApplyLedger(path, shapeLedgerEntry)
		if err == nil || !strings.Contains(err.Error(), "cannot be opened") {
			t.Fatalf("appendApplyLedger = %v, want the ledger cannot be opened", err)
		}
	})
	t.Run("a ledger write that fails", func(t *testing.T) {
		t.Parallel()
		fake := &shapeLedgerFake{writeErr: errors.New("no space left")}
		ledger := applyLedger{path: filepath.Join(t.TempDir(), applyLedgerName), open: func(string) (applyLedgerWriter, error) { return fake, nil }}
		err := ledger.append(shapeLedgerEntry)
		if err == nil || !strings.Contains(err.Error(), "cannot be written") {
			t.Fatalf("append = %v, want the ledger cannot be written", err)
		}
		if len(fake.written) != 0 {
			t.Errorf("append wrote %q past a failing write, want nothing", fake.written)
		}
	})
	t.Run("a ledger close that fails", func(t *testing.T) {
		t.Parallel()
		fake := &shapeLedgerFake{closeErr: errors.New("close failed")}
		ledger := applyLedger{path: filepath.Join(t.TempDir(), applyLedgerName), open: func(string) (applyLedgerWriter, error) { return fake, nil }}
		err := ledger.append(shapeLedgerEntry)
		if err == nil || !strings.Contains(err.Error(), "cannot be written") {
			t.Fatalf("append = %v, want the ledger cannot be written", err)
		}
		if !strings.HasSuffix(string(fake.written), "\n") {
			t.Errorf("append wrote %q, want one complete line", fake.written)
		}
	})
}

// TestClusterShapeApplyFileHash: a plan file whose bytes differ from the sha256
// plan.json records for it, or that cannot be read, or whose name leaves the plan
// directory, is refused before the approval is read and before any cluster call,
// so no apply is made and the verifier never runs.
func TestClusterShapeApplyFileHash(t *testing.T) {
	t.Parallel()
	tamperedWeb := append(append([]byte{}, readWebDoc...), "# edited\n"...)
	tamperedAPI := append(append([]byte{}, shapeAbsentDoc...), "# edited\n"...)
	tests := []struct {
		name    string
		files   []planRecordFile
		write   map[string][]byte // the plan directory's files; a file not named here is missing
		wantErr string
	}{
		{
			name:    "a held Deployment's bytes differ from its sha256",
			files:   []planRecordFile{shapeWebFile},
			write:   map[string][]byte{"deployment-web.yaml": tamperedWeb},
			wantErr: "does not match the sha256",
		},
		{
			name:    "an absent Deployment's bytes differ from its sha256",
			files:   []planRecordFile{shapeWebFile, shapeAbsentFile},
			write:   map[string][]byte{"deployment-web.yaml": readWebDoc, "deployment-api.yaml": tamperedAPI},
			wantErr: "does not match the sha256",
		},
		{
			name:    "an absent Deployment's file is missing",
			files:   []planRecordFile{shapeWebFile, shapeAbsentFile},
			write:   map[string][]byte{"deployment-web.yaml": readWebDoc},
			wantErr: "cannot be read",
		},
		{
			name:    "a file name leaves the plan directory",
			files:   []planRecordFile{shapeWebFile, {Name: "../secret.yaml", Phase: planPhaseWorkloads, Absent: true}},
			write:   map[string][]byte{"deployment-web.yaml": readWebDoc},
			wantErr: "not a file in the plan directory",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for name, data := range tc.write {
				writeReadFile(t, filepath.Join(dir, name), data)
			}
			writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(tc.files...))
			approvalPath := filepath.Join(dir, "approval.json")
			writeReadFile(t, approvalPath, readApprovalOK)
			kube := &shapeLiveKube{out: shapeLiveAt("7")}
			var verified int
			err := runTownClusterApply(context.Background(), kube.run, io.Discard, dir, approvalPath, readKubeconfs, shapeVerifier(&verified, nil))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "nothing was applied") {
				t.Fatalf("runTownClusterApply returned %v, want a refusal naming %q and nothing applied", err, tc.wantErr)
			}
			if verified != 0 {
				t.Errorf("runTownClusterApply called verify %d times, want none", verified)
			}
			if len(kube.calls) != 0 || shapeApplies(kube.calls) != 0 {
				t.Errorf("runTownClusterApply made the calls %v, want none", kube.calls)
			}
		})
	}
}

// shapeDoc is one plan document of a kind, named in a namespace.
func shapeDoc(api, kind, name, namespace string) []byte {
	return []byte("apiVersion: " + api + "\nkind: " + kind + "\nmetadata:\n  name: " + name + "\n  namespace: " + namespace + "\n")
}

// TestClusterShapeApplyDeploymentTarget: a Deployment file the plan marks Absent
// is never re-read, so the apply checks its name and namespace itself. One that is
// not a resource name or not a namespace kubectl could take refuses before any
// cluster call, since the wait after its apply puts them in kubectl's arguments.
func TestClusterShapeApplyDeploymentTarget(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		doc     []byte
		wantErr string
	}{
		{name: "the name is not a resource name", doc: shapeDoc("apps/v1", deploymentKind, "web/x", "gt"), wantErr: "is not a resource name"},
		{name: "the namespace is not a namespace", doc: shapeDoc("apps/v1", deploymentKind, "web", "Gastown"), wantErr: "is not a Kubernetes namespace name"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), tc.doc)
			writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(planRecordFile{Name: "deployment-web.yaml", Phase: planPhaseWorkloads, SHA256: clusterApplyFileSHA(tc.doc), Absent: true}))
			approvalPath := filepath.Join(dir, "approval.json")
			writeReadFile(t, approvalPath, readApprovalOK)
			kube := &shapeLiveKube{}
			var verified int
			err := runTownClusterApply(context.Background(), kube.run, io.Discard, dir, approvalPath, readKubeconfs, shapeVerifier(&verified, nil))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "nothing was applied") {
				t.Fatalf("runTownClusterApply returned %v, want a refusal naming %q and nothing applied", err, tc.wantErr)
			}
			if len(kube.calls) != 0 {
				t.Errorf("runTownClusterApply made the calls %v, want none", kube.calls)
			}
		})
	}
}

// TestClusterShapeApplyNoOutput: an apply with nowhere to print its rollback lines
// refuses before any cluster call, so an operator is never left with a change they
// cannot undo by hand.
func TestClusterShapeApplyNoOutput(t *testing.T) {
	t.Parallel()
	docs, files := shapeDaemonPlan()
	dir, approvalPath := shapeWritePlan(t, docs, files)
	kube := &shapeLiveKube{answer: shapeAnswering(shapeDaemonHeld(), "True")}
	err := runTownClusterApply(context.Background(), kube.run, nil, dir, approvalPath, readKubeconfs, shapeVerifier(new(int), nil))
	if err == nil || !strings.Contains(err.Error(), "nowhere to print its rollback lines") || !strings.Contains(err.Error(), "nothing was applied") {
		t.Fatalf("runTownClusterApply returned %v, want a refusal naming the missing output and nothing applied", err)
	}
	if got := shapeApplies(kube.calls); got != 0 {
		t.Errorf("the run made %d apply calls, want none: %v", got, kube.calls)
	}
}

// shapeDaemonPlan is the daemon namespace's phase W set as the render writes it:
// one file per object, the claims first, then the ServiceAccount, the Services,
// and the daemon, the dashboard, trackerd and the bd gateway Deployment. Each
// Deployment's record holds the resourceVersion the apply re-reads it at and the
// revision its undo line names. It returns the files' documents and their plan
// records, so a test writes both.
func shapeDaemonPlan() (map[string][]byte, []planRecordFile) {
	objects := []struct{ kind, name, revision string }{
		{kind: "PersistentVolumeClaim", name: "town-state"},
		{kind: "ServiceAccount", name: "daemon"},
		{kind: "Service", name: "forgejo"},
		{kind: "Service", name: k8sdaemon.BdGatewayName},
		{kind: "Service", name: k8sdaemon.BdGatewayPushName},
		{kind: deploymentKind, name: k8sdaemon.Name, revision: "3"},
		{kind: deploymentKind, name: k8sdaemon.DashboardName, revision: "4"},
		{kind: deploymentKind, name: k8sdaemon.TrackerName, revision: "5"},
		{kind: deploymentKind, name: k8sdaemon.BdGatewayName, revision: "6"},
	}
	docs := make(map[string][]byte, len(objects))
	files := make([]planRecordFile, 0, len(objects))
	for i, object := range objects {
		api := "v1"
		if object.kind == deploymentKind {
			api = "apps/v1"
		}
		doc := shapeDoc(api, object.kind, object.name, "gt")
		name := fmt.Sprintf("%02d-%s-%s.yaml", i+1, strings.ToLower(object.kind), object.name)
		docs[name] = doc
		file := planRecordFile{Name: name, Phase: planPhaseWorkloads, SHA256: clusterApplyFileSHA(doc), Revision: object.revision}
		if object.kind == deploymentKind {
			file.ResourceVersion = "7"
		}
		files = append(files, file)
	}
	return docs, files
}

// shapeDaemonHeld is the resourceVersion each Deployment of shapeDaemonPlan is
// held at, as shapeAnswering reads it.
func shapeDaemonHeld() map[string]string {
	return map[string]string{
		k8sdaemon.Name:          "7",
		k8sdaemon.DashboardName: "7",
		k8sdaemon.TrackerName:   "7",
		k8sdaemon.BdGatewayName: "7",
	}
}

// shapeWritePlan writes the plan directory and the approval record that approves
// it, returning both paths.
func shapeWritePlan(t *testing.T, docs map[string][]byte, files []planRecordFile) (string, string) {
	t.Helper()
	dir := t.TempDir()
	for name, doc := range docs {
		writeReadFile(t, filepath.Join(dir, name), doc)
	}
	writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(files...))
	approvalPath := filepath.Join(dir, "approval.json")
	writeReadFile(t, approvalPath, readApprovalOK)
	return dir, approvalPath
}

// shapeApplySequence is the apply's ordering as a list of its steps: each file it
// applied, by kind and name, the rollout status it waited on and the Available
// read after it. The recheck reads and the printed undo lines are not steps.
func shapeApplySequence(t *testing.T, k *shapeLiveKube) []string {
	t.Helper()
	var steps []string
	for i, call := range k.calls {
		v := shapeVerb(call)
		switch {
		case len(v) > 0 && v[0] == "apply":
			var doc struct {
				Kind     string `yaml:"kind"`
				Metadata struct {
					Name string `yaml:"name"`
				} `yaml:"metadata"`
			}
			if err := yaml.Unmarshal([]byte(k.stdins[i]), &doc); err != nil {
				t.Fatalf("decoding the applied document: %v", err)
			}
			steps = append(steps, "apply "+strings.ToLower(doc.Kind)+"/"+doc.Metadata.Name)
		case len(v) > 1 && v[0] == "rollout" && v[1] == "status":
			steps = append(steps, "rollout "+v[2])
		case len(v) > 2 && v[0] == "get" && v[1] == "deployment" && strings.HasPrefix(v[len(v)-1], "jsonpath"):
			steps = append(steps, "available deployment/"+v[2])
		}
	}
	return steps
}

// TestClusterShapeApplyGatewayOrder: the apply sends the claims, the
// ServiceAccount and the Services, then the bd gateway Deployment, and waits for
// its rollout and its Available condition before it applies the daemon, the
// dashboard and trackerd — each applied only after the wait before it finished —
// so the gateway is ready before the daemon behind it is replaced.
func TestClusterShapeApplyGatewayOrder(t *testing.T) {
	t.Parallel()
	docs, files := shapeDaemonPlan()
	dir, approvalPath := shapeWritePlan(t, docs, files)
	kube := &shapeLiveKube{answer: shapeAnswering(shapeDaemonHeld(), "True")}
	var verified int
	if err := runTownClusterApply(context.Background(), kube.run, io.Discard, dir, approvalPath, readKubeconfs, shapeVerifier(&verified, nil)); err != nil {
		t.Fatalf("runTownClusterApply returned %v, want the plan applied", err)
	}
	want := []string{
		"apply persistentvolumeclaim/town-state",
		"apply serviceaccount/daemon",
		"apply service/forgejo",
		"apply service/bd-gateway",
		"apply service/bd-gateway-push",
		"apply deployment/bd-gateway",
		"rollout deployment/bd-gateway",
		"available deployment/bd-gateway",
		"apply deployment/daemon",
		"rollout deployment/daemon",
		"available deployment/daemon",
		"apply deployment/dashboard",
		"rollout deployment/dashboard",
		"available deployment/dashboard",
		"apply deployment/trackerd",
		"rollout deployment/trackerd",
		"available deployment/trackerd",
	}
	if got := shapeApplySequence(t, kube); !slices.Equal(got, want) {
		t.Errorf("the apply's steps = %v, want %v", got, want)
	}
}

// TestClusterShapeApplyGatewayNotReady: a gateway Deployment whose rollout
// completes but whose Available condition is not True stops the apply. No further
// object is applied, the run returns an error, and the undo line for every
// Deployment it writes is printed with its recorded revision.
func TestClusterShapeApplyGatewayNotReady(t *testing.T) {
	t.Parallel()
	docs, files := shapeDaemonPlan()
	dir, approvalPath := shapeWritePlan(t, docs, files)
	out := &bytes.Buffer{}
	kube := &shapeLiveKube{answer: shapeAnsweringNames(shapeDaemonHeld(), func(name string) string {
		if name == k8sdaemon.BdGatewayName {
			return "False"
		}
		return "True"
	})}
	var verified int
	err := runTownClusterApply(context.Background(), kube.run, out, dir, approvalPath, readKubeconfs, shapeVerifier(&verified, nil))
	if err == nil || !strings.Contains(err.Error(), "deployment/bd-gateway is not ready") {
		t.Fatalf("runTownClusterApply = %v, want the gateway's not-ready error", err)
	}
	for _, name := range []string{k8sdaemon.Name, k8sdaemon.DashboardName, k8sdaemon.TrackerName} {
		if strings.Contains(out.String(), "deployment/"+name+" is ready") {
			t.Errorf("the apply waited on deployment/%s after the gateway refused; printed:\n%s", name, out.String())
		}
	}
	sequence := shapeApplySequence(t, kube)
	if want := "apply deployment/" + k8sdaemon.BdGatewayName; !slices.Contains(sequence, want) {
		t.Errorf("the apply's steps = %v, want %q", sequence, want)
	}
	for _, name := range []string{k8sdaemon.Name, k8sdaemon.DashboardName, k8sdaemon.TrackerName} {
		if want := "apply deployment/" + name; slices.Contains(sequence, want) {
			t.Errorf("the apply applied %q after the gateway was not ready, want it stopped", want)
		}
	}
	for _, line := range []string{
		"kubectl rollout undo deployment/" + k8sdaemon.BdGatewayName + " -n gt --to-revision=6",
		"kubectl rollout undo deployment/" + k8sdaemon.Name + " -n gt --to-revision=3",
		"kubectl rollout undo deployment/" + k8sdaemon.DashboardName + " -n gt --to-revision=4",
		"kubectl rollout undo deployment/" + k8sdaemon.TrackerName + " -n gt --to-revision=5",
	} {
		if !strings.Contains(out.String(), line+"\n") {
			t.Errorf("the apply never printed the undo line %q; printed:\n%s", line, out.String())
		}
	}
}

// TestClusterShapeApplyMissingRevision: a plan whose Deployment file records no
// revision refuses with nothing applied, since the undo command the operator
// would copy would name no revision that exists.
func TestClusterShapeApplyMissingRevision(t *testing.T) {
	t.Parallel()
	docs, files := shapeDaemonPlan()
	for i := range files {
		if strings.HasSuffix(files[i].Name, "-deployment-"+k8sdaemon.BdGatewayName+".yaml") {
			files[i].Revision = ""
		}
	}
	dir, approvalPath := shapeWritePlan(t, docs, files)
	out := &bytes.Buffer{}
	kube := &shapeLiveKube{answer: shapeAnswering(shapeDaemonHeld(), "True")}
	var verified int
	err := runTownClusterApply(context.Background(), kube.run, out, dir, approvalPath, readKubeconfs, shapeVerifier(&verified, nil))
	if err == nil || !strings.Contains(err.Error(), "records no revision") || !strings.Contains(err.Error(), "nothing was applied") {
		t.Fatalf("runTownClusterApply = %v, want a refusal naming the missing revision and nothing applied", err)
	}
	if got := shapeApplies(kube.calls); got != 0 {
		t.Errorf("the run made %d apply calls, want none: %v", got, kube.calls)
	}
}

// shapeDeferredPlanJSON is readPlanJSON with deferred Secrets recorded.
func shapeDeferredPlanJSON(deferred []planDeferredSecret, files ...planRecordFile) []byte {
	data, err := json.Marshal(planRecord{ID: readSHA, DeferredSecrets: deferred, Files: files})
	if err != nil {
		panic(err)
	}
	return data
}

// TestClusterShapeApplyDeferredSecrets: after phase P and before phase W the
// apply reads each deferred Secret under phase W's kubeconfig. A present Secret
// lets phase W apply; one absent or unreadable refuses phase W naming it, sends
// no phase W file and records a partial run; none deferred reads no Secret.
func TestClusterShapeApplyDeferredSecrets(t *testing.T) {
	t.Parallel()
	const name, ns = "gt-secret", "gastown"
	deferred := []planDeferredSecret{{Namespace: ns, Name: name}}
	refusal := "gt town cluster apply: the Secret " + name + " in namespace " + ns + " was deferred at plan time and is %s after phase P, so phase W was not applied: applied policy.yaml and not applied deployment-web.yaml"
	tests := []struct {
		name        string
		deferred    []planDeferredSecret
		out         string
		exit        int
		wantErr     string
		wantApplies int
		wantResult  string
		wantObjects []string
	}{
		{"present", deferred, "NAME TYPE DATA AGE\n" + name + " Opaque 1 2d\n", 0, "", 2, applyResultApplied, []string{"policy.yaml", "deployment-web.yaml"}},
		{"absent", deferred, `Error from server (NotFound): secrets "gt-secret" not found`, 1, fmt.Sprintf(refusal, "absent"), 1, applyResultPartial, []string{"policy.yaml"}},
		{"unreadable", deferred, `Error from server (Forbidden): secrets "gt-secret" is forbidden`, 1, fmt.Sprintf(refusal, "unreadable"), 1, applyResultPartial, []string{"policy.yaml"}},
		{"no deferred Secrets", nil, "", 0, "", 2, applyResultApplied, []string{"policy.yaml", "deployment-web.yaml"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeReadFile(t, filepath.Join(dir, "policy.yaml"), shapePolicyDoc)
			writeReadFile(t, filepath.Join(dir, "deployment-web.yaml"), readWebDoc)
			writeReadFile(t, filepath.Join(dir, planFileName), shapeDeferredPlanJSON(tc.deferred, shapePolicyFile, shapeWebFile))
			approvalPath := filepath.Join(dir, "approval.json")
			writeReadFile(t, approvalPath, readApprovalOK)
			base := shapeAnswering(map[string]string{"web": "7"}, "True")
			kube := &shapeLiveKube{answer: func(args []string) (string, int, error) {
				if slices.Contains(args, "get") && slices.Contains(args, "secret") {
					return tc.out, tc.exit, nil
				}
				return base(args)
			}}
			err := runTownClusterApply(context.Background(), kube.run, io.Discard, dir, approvalPath, shapeFlags, shapeVerifier(new(int), nil))
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("runTownClusterApply = %v, want %q", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("runTownClusterApply returned %v, want the plan applied", err)
			}
			if got := shapeApplies(kube.calls); got != tc.wantApplies {
				t.Errorf("the run made %d apply calls, want %d: %v", got, tc.wantApplies, kube.calls)
			}
			if lines := shapeLedgerLines(t, approvalPath); len(lines) != 1 || lines[0].Result != tc.wantResult || !slices.Equal(lines[0].Objects, tc.wantObjects) {
				t.Errorf("the ledger lines = %+v, want one line with result %q and objects %v", lines, tc.wantResult, tc.wantObjects)
			}
			policyApply, secretRead, workloadApply := -1, -1, -1
			for i, call := range kube.calls {
				switch {
				case slices.Contains(call, "get") && slices.Contains(call, "secret"):
					if secretRead < 0 {
						secretRead = i
					}
					if !slices.Contains(call, shapeFlags.applyKubeconfig) || !slices.Contains(call, ns) || !slices.Contains(call, name) {
						t.Errorf("the deferred Secret read %v, want it under the apply kubeconfig naming %s/%s", call, ns, name)
					}
				case slices.Contains(call, "apply") && slices.Contains(call, shapeFlags.policyKubeconfig):
					policyApply = i
				case slices.Contains(call, "apply") && slices.Contains(call, shapeFlags.applyKubeconfig):
					workloadApply = i
				}
			}
			if len(tc.deferred) > 0 && (secretRead < policyApply || (tc.wantApplies == 2) != (workloadApply > secretRead)) {
				t.Errorf("the run's calls %v, want the deferred Secret read after phase P and before phase W, and phase W applied only when the Secret is present", kube.calls)
			}
			if len(tc.deferred) == 0 && secretRead >= 0 {
				t.Errorf("a plan with no deferred Secrets read the Secret: %v", kube.calls)
			}
		})
	}
}

// TestClusterApplyRunnerObjects: a plan holding the forgejo runner's ConfigMap,
// its two claims and Deployment in forgejo applies each and waits there for its rollout.
func TestClusterApplyRunnerObjects(t *testing.T) {
	t.Parallel()
	const namespace = "forgejo"
	objects := []struct{ api, kind, name, revision, version string }{
		{"v1", "ConfigMap", "forgejo-runner-config", "", ""},
		{"v1", "PersistentVolumeClaim", "forgejo-runner-dind", "", ""},
		{"v1", "PersistentVolumeClaim", "forgejo-runner-data", "", ""},
		{"apps/v1", deploymentKind, "forgejo-runner", "3", "7"},
	}
	docs := make(map[string][]byte, len(objects))
	var files []planRecordFile
	var ordered [][]byte
	for i, o := range objects {
		doc := shapeDoc(o.api, o.kind, o.name, namespace)
		name := fmt.Sprintf("%02d-%s.yaml", 90+i, o.name)
		docs[name] = doc
		ordered = append(ordered, doc)
		files = append(files, planRecordFile{Name: name, Phase: planPhaseWorkloads, SHA256: clusterApplyFileSHA(doc), Revision: o.revision, ResourceVersion: o.version})
	}
	dir, approvalPath := shapeWritePlan(t, docs, files)
	kube := &shapeLiveKube{answer: shapeAnswering(map[string]string{"forgejo-runner": "7"}, "True")}
	if err := runTownClusterApply(context.Background(), kube.run, io.Discard, dir, approvalPath, readKubeconfs, shapeVerifier(new(int), nil)); err != nil {
		t.Fatalf("runTownClusterApply returned %v, want the plan applied", err)
	}
	applies, stdins := shapeApplyCalls(kube)
	wantArgs := []string{"--kubeconfig", readKubeconfs.applyKubeconfig, "apply", "-f", "-"}
	wantRollout := []string{"rollout", "status", "deployment/forgejo-runner", "-n", namespace}
	deployed, waited := -1, -1
	for i, call := range kube.calls {
		v := shapeVerb(call)
		if len(v) > 0 && v[0] == "apply" && strings.Contains(kube.stdins[i], "name: forgejo-runner\n") {
			deployed = i
		}
		if len(v) >= len(wantRollout) && slices.Equal(v[:len(wantRollout)], wantRollout) {
			waited = i
		}
	}
	if len(applies) != len(objects) || deployed < 0 || waited <= deployed {
		t.Fatalf("the run's calls %v applied %v, want %d applies and the deployment applied before its rollout wait in %s", kube.calls, applies, len(objects), namespace)
	}
	for i, args := range applies {
		if !slices.Equal(args, wantArgs) || stdins[i] != string(ordered[i]) {
			t.Errorf("apply %d = %v with stdin %q, want %v with the checked bytes %q", i, args, stdins[i], wantArgs, ordered[i])
		}
	}
}
