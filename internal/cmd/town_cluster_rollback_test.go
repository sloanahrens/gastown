package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// rollbackSteps is the rollback's calls as steps: each undo, rollout wait and
// Available read in the order made. Any other call is listed too, so an apply shows.
func rollbackSteps(calls [][]string) []string {
	var steps []string
	for _, call := range calls {
		v := shapeVerb(call)
		switch {
		case len(v) > 2 && v[0] == "rollout" && v[1] == "undo":
			steps = append(steps, "undo "+v[2]+" "+v[len(v)-1])
		case len(v) > 2 && v[0] == "rollout" && v[1] == "status":
			steps = append(steps, "wait "+v[2])
		case len(v) > 2 && v[0] == "get" && strings.HasPrefix(v[len(v)-1], "jsonpath"):
			steps = append(steps, "ready "+v[2])
		default:
			steps = append(steps, "call "+strings.Join(v, " "))
		}
	}
	return steps
}

// rollbackLedgerLine reads the one-line rollback ledger in dir.
func rollbackLedgerLine(t *testing.T, dir string) applyLedgerEntry {
	t.Helper()
	ledger, err := os.ReadFile(filepath.Join(dir, rollbackLedgerName))
	if err != nil {
		t.Fatalf("reading the rollback ledger: %v", err)
	}
	var entry applyLedgerEntry
	if err := json.Unmarshal(ledger, &entry); err != nil {
		t.Fatalf("the rollback ledger %q is not one line: %v", ledger, err)
	}
	return entry
}

// TestTownClusterRollbackOrder: each Deployment is undone to its recorded revision in
// the reverse of the apply's order (trackerd, the dashboard, the daemon, the bd
// gateway), and each rollout and Available read finishes before the next undo.
func TestTownClusterRollbackOrder(t *testing.T) {
	t.Parallel()
	docs, files := shapeDaemonPlan()
	dir, _ := shapeWritePlan(t, docs, files)
	kube := &shapeLiveKube{answer: shapeAnswering(shapeDaemonHeld(), "True")}
	if err := runTownClusterRollback(context.Background(), kube.run, io.Discard, dir, "/keys/apply.kubeconfig"); err != nil {
		t.Fatalf("runTownClusterRollback = %v, want nil", err)
	}
	var want []string
	for _, d := range []struct{ name, revision string }{{k8sdaemon.TrackerName, "5"}, {k8sdaemon.DashboardName, "4"}, {k8sdaemon.Name, "3"}, {k8sdaemon.BdGatewayName, "6"}} {
		want = append(want, "undo deployment/"+d.name+" --to-revision="+d.revision, "wait deployment/"+d.name, "ready "+d.name)
	}
	if got := rollbackSteps(kube.calls); !slices.Equal(got, want) {
		t.Fatalf("the rollback's steps = %v, want %v", got, want)
	}
	if entry := rollbackLedgerLine(t, dir); entry.Result != rollbackResultUndone || len(entry.Objects) != 4 {
		t.Fatalf("the rollback ledger = %+v, want one undone line for four Deployments", entry)
	}
}

// TestTownClusterRollbackRefusesFlags: an empty plan, an empty kubeconfig and a
// flag-shaped kubeconfig each refuse before any read, kubectl call or ledger line.
func TestTownClusterRollbackRefusesFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, plan, kubeconfig, want string }{
		{"empty plan", "", "/keys/apply.kubeconfig", "--plan and --kubeconfig must both name a file"},
		{"empty kubeconfig", t.TempDir(), "", "--plan and --kubeconfig must both name a file"},
		{"flag-shaped kubeconfig", t.TempDir(), "-x", "starts with '-'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			kube := &shapeLiveKube{}
			err := runTownClusterRollback(context.Background(), kube.run, io.Discard, tc.plan, tc.kubeconfig)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runTownClusterRollback = %v, want a refusal naming %q", err, tc.want)
			}
			if len(kube.calls) != 0 {
				t.Errorf("the rollback made %d calls, want none: %v", len(kube.calls), kube.calls)
			}
			if tc.plan != "" {
				if _, err := os.Stat(filepath.Join(tc.plan, rollbackLedgerName)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("a refused flag left a ledger (stat: %v), want none", err)
				}
			}
		})
	}
}

// TestTownClusterRollbackUndoFails: an undo kubectl refuses stops the rollback before
// the next Deployment, the printed lines name every Deployment not undone, and the
// ledger records nothing undone.
func TestTownClusterRollbackUndoFails(t *testing.T) {
	t.Parallel()
	docs, files := shapeDaemonPlan()
	dir, _ := shapeWritePlan(t, docs, files)
	kube := &shapeLiveKube{exit: 1}
	var out strings.Builder
	err := runTownClusterRollback(context.Background(), kube.run, &out, dir, "/keys/apply.kubeconfig")
	if err == nil || !strings.Contains(err.Error(), "the undo of deployment/"+k8sdaemon.TrackerName+" failed") {
		t.Fatalf("runTownClusterRollback = %v, want the trackerd undo's failure", err)
	}
	if got := rollbackSteps(kube.calls); len(got) != 1 {
		t.Errorf("the rollback's steps = %v, want only the trackerd undo", got)
	}
	if want := "undone: none\nnot undone: gt/trackerd, gt/dashboard, gt/daemon, gt/bd-gateway\n"; !strings.HasSuffix(out.String(), want) {
		t.Errorf("the rollback printed %q, want it to end with %q", out.String(), want)
	}
	if entry := rollbackLedgerLine(t, dir); entry.Result != rollbackResultRefused || len(entry.Objects) != 0 {
		t.Errorf("the rollback ledger = %+v, want one refused line with no objects", entry)
	}
}

// TestTownClusterRollbackUndoLaterFails: an undo after the first stops the rollback
// with that Deployment not undone, and the printed lines name the trackerd undone
// and the remaining three not.
func TestTownClusterRollbackUndoLaterFails(t *testing.T) {
	t.Parallel()
	docs, files := shapeDaemonPlan()
	dir, _ := shapeWritePlan(t, docs, files)
	ready := shapeAnswering(shapeDaemonHeld(), "True")
	kube := &shapeLiveKube{answer: func(args []string) (string, int, error) {
		if v := shapeVerb(args); len(v) > 2 && v[0] == "rollout" && v[1] == "undo" && v[2] == "deployment/"+k8sdaemon.DashboardName {
			return "", 1, nil
		}
		return ready(args)
	}}
	var out strings.Builder
	err := runTownClusterRollback(context.Background(), kube.run, &out, dir, "/keys/apply.kubeconfig")
	if err == nil || !strings.Contains(err.Error(), "the undo of deployment/"+k8sdaemon.DashboardName+" failed") {
		t.Fatalf("runTownClusterRollback = %v, want the dashboard undo's failure", err)
	}
	if want := "undone: gt/trackerd\nnot undone: gt/dashboard, gt/daemon, gt/bd-gateway\n"; !strings.HasSuffix(out.String(), want) {
		t.Errorf("the rollback printed %q, want it to end with %q", out.String(), want)
	}
}

// TestTownClusterRollbackWaitFails: a Deployment undone but not ready again stops the
// rollback, the printed lines count it undone, and the ledger records it as partial.
func TestTownClusterRollbackWaitFails(t *testing.T) {
	t.Parallel()
	docs, files := shapeDaemonPlan()
	dir, _ := shapeWritePlan(t, docs, files)
	kube := &shapeLiveKube{answer: shapeAnsweringNames(shapeDaemonHeld(), func(name string) string {
		if name == k8sdaemon.TrackerName {
			return "False"
		}
		return "True"
	})}
	var out strings.Builder
	err := runTownClusterRollback(context.Background(), kube.run, &out, dir, "/keys/apply.kubeconfig")
	if err == nil || !strings.Contains(err.Error(), "deployment/"+k8sdaemon.TrackerName+" was undone but did not come back ready") {
		t.Fatalf("runTownClusterRollback = %v, want the trackerd readiness failure", err)
	}
	if want := "undone: gt/trackerd\nnot undone: gt/dashboard, gt/daemon, gt/bd-gateway\n"; !strings.HasSuffix(out.String(), want) {
		t.Errorf("the rollback printed %q, want it to end with %q", out.String(), want)
	}
	if entry := rollbackLedgerLine(t, dir); entry.Result != rollbackResultPartial || len(entry.Objects) != 1 {
		t.Errorf("the rollback ledger = %+v, want one partial line naming the undone trackerd", entry)
	}
}

// TestTownClusterRollbackMissingRevision: a Deployment with no recorded revision
// refuses before any kubectl call, since an undo to revision 0 means the previous
// one, and prints neither progress line.
func TestTownClusterRollbackMissingRevision(t *testing.T) {
	t.Parallel()
	docs, files := shapeDaemonPlan()
	for i := range files {
		if strings.HasSuffix(files[i].Name, "-deployment-"+k8sdaemon.BdGatewayName+".yaml") {
			files[i].Revision = ""
		}
	}
	dir, _ := shapeWritePlan(t, docs, files)
	kube := &shapeLiveKube{answer: shapeAnswering(shapeDaemonHeld(), "True")}
	var out strings.Builder
	err := runTownClusterRollback(context.Background(), kube.run, &out, dir, "/keys/apply.kubeconfig")
	if err == nil || !strings.Contains(err.Error(), "records no revision") || !strings.Contains(err.Error(), "nothing was rolled back") {
		t.Fatalf("runTownClusterRollback = %v, want a refusal naming the missing revision", err)
	}
	if len(kube.calls) != 0 {
		t.Errorf("the rollback made %d calls, want none: %v", len(kube.calls), kube.calls)
	}
	if out.Len() != 0 {
		t.Errorf("the refused rollback printed %q, want no progress lines", out.String())
	}
}

// TestTownClusterRollbackLedgerUnwritable: a rollback whose ledger line cannot be
// written returns that as an error, so a cluster change is never silently unrecorded.
func TestTownClusterRollbackLedgerUnwritable(t *testing.T) {
	t.Parallel()
	docs, files := shapeDaemonPlan()
	dir, _ := shapeWritePlan(t, docs, files)
	if err := os.Mkdir(filepath.Join(dir, rollbackLedgerName), 0o700); err != nil {
		t.Fatal(err)
	}
	kube := &shapeLiveKube{answer: shapeAnswering(shapeDaemonHeld(), "True")}
	err := runTownClusterRollback(context.Background(), kube.run, io.Discard, dir, "/keys/apply.kubeconfig")
	if err == nil || !strings.Contains(err.Error(), "its ledger line could not be written") {
		t.Fatalf("runTownClusterRollback = %v, want the unwritten ledger line", err)
	}
}

// TestTownClusterRollbackRefusesPlan: a plan.json that is not a plan record, a plan
// file changed after the plan was made (so it could name another Deployment), and a
// plan file whose phase is not a plan phase are each refused before any kubectl
// call, and each records one refused ledger line with no objects.
func TestTownClusterRollbackRefusesPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		plan func(t *testing.T) string
		want string
	}{
		{
			name: "the plan record is not a plan record",
			plan: func(t *testing.T) string {
				dir := t.TempDir()
				writeReadFile(t, filepath.Join(dir, planFileName), []byte("{"))
				return dir
			},
			want: "is not a plan record",
		},
		{
			name: "a plan file changed after the plan was made",
			plan: func(t *testing.T) string {
				docs, files := shapeDaemonPlan()
				dir, _ := shapeWritePlan(t, docs, files)
				changed := append(append([]byte{}, docs[files[0].Name]...), "# edited\n"...)
				writeReadFile(t, filepath.Join(dir, files[0].Name), changed)
				return dir
			},
			want: "does not match the sha256",
		},
		{
			name: "a plan file's phase is not a plan phase",
			plan: func(t *testing.T) string {
				docs, files := shapeDaemonPlan()
				files[0].Phase = "X"
				dir, _ := shapeWritePlan(t, docs, files)
				return dir
			},
			want: "is not a plan phase",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := tc.plan(t)
			kube := &shapeLiveKube{}
			err := runTownClusterRollback(context.Background(), kube.run, io.Discard, dir, "/keys/apply.kubeconfig")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runTownClusterRollback = %v, want a refusal naming %q", err, tc.want)
			}
			if len(kube.calls) != 0 {
				t.Errorf("the rollback made %d calls, want none: %v", len(kube.calls), kube.calls)
			}
			if entry := rollbackLedgerLine(t, dir); entry.Result != rollbackResultRefused || len(entry.Objects) != 0 {
				t.Errorf("the rollback ledger = %+v, want one refused line with no objects", entry)
			}
		})
	}
}

// TestTownClusterRollbackNoPlanRecord: a plan directory with no plan.json refuses
// before any kubectl call and records one refused line naming no plan.
func TestTownClusterRollbackNoPlanRecord(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	kube := &shapeLiveKube{}
	err := runTownClusterRollback(context.Background(), kube.run, io.Discard, dir, "/keys/apply.kubeconfig")
	if err == nil || !strings.Contains(err.Error(), "the plan record cannot be read") {
		t.Fatalf("runTownClusterRollback = %v, want the unread plan record", err)
	}
	if len(kube.calls) != 0 {
		t.Errorf("the rollback made %d calls, want none: %v", len(kube.calls), kube.calls)
	}
	if entry := rollbackLedgerLine(t, dir); entry.Result != rollbackResultRefused || entry.Plan != "" {
		t.Errorf("the rollback ledger = %+v, want one refused line naming no plan", entry)
	}
}

// TestTownClusterRollbackNamesChangedWorkloadObjects: a phase W object that is not
// a Deployment and whose plan.json change is set and is not none is named as not
// undone once on out and in the ledger line's not_undone; a phase W object whose
// change is none is named in neither.
func TestTownClusterRollbackNamesChangedWorkloadObjects(t *testing.T) {
	t.Parallel()
	docs, files := shapeDaemonPlan()
	const cronJobName = "CronJob/people-eater"
	const cronJobLine = "not undone: " + cronJobName + " (the rollback undoes Deployments only, so restore it by hand)"
	cronJobDoc := shapeDoc("batch/v1", "CronJob", "people-eater", "gt")
	configMapDoc := shapeDoc("v1", "ConfigMap", "daemon-config", "gt")
	docs["w-cronjob-people-eater.yaml"] = cronJobDoc
	docs["w-configmap-daemon-config.yaml"] = configMapDoc
	files = append(files,
		planRecordFile{Name: "w-cronjob-people-eater.yaml", Phase: planPhaseWorkloads, SHA256: clusterApplyFileSHA(cronJobDoc), Change: string(planChangeSpec)},
		planRecordFile{Name: "w-configmap-daemon-config.yaml", Phase: planPhaseWorkloads, SHA256: clusterApplyFileSHA(configMapDoc), Change: string(planChangeNone)},
	)
	dir, _ := shapeWritePlan(t, docs, files)
	kube := &shapeLiveKube{answer: shapeAnswering(shapeDaemonHeld(), "True")}
	var out strings.Builder
	if err := runTownClusterRollback(context.Background(), kube.run, &out, dir, "/keys/apply.kubeconfig"); err != nil {
		t.Fatalf("runTownClusterRollback = %v, want nil", err)
	}
	if strings.Count(out.String(), cronJobLine+"\n") != 1 {
		t.Errorf("the rollback printed %q, want exactly one %q line", out.String(), cronJobLine)
	}
	if strings.Contains(out.String(), "ConfigMap/") {
		t.Errorf("the rollback printed %q, want the unchanged ConfigMap not named", out.String())
	}
	entry := rollbackLedgerLine(t, dir)
	if !slices.Equal(entry.NotUndone, []string{cronJobName}) {
		t.Errorf("the rollback ledger not_undone = %v, want [%s]", entry.NotUndone, cronJobName)
	}
}

// TestTownClusterRollbackNamesPolicyObjectsItDoesNotUndo: a phase P object is named
// as not undone on out before the first undo and in the ledger line's not_undone
// whatever the outcome; a plan with no phase P file carries neither.
func TestTownClusterRollbackNamesPolicyObjectsItDoesNotUndo(t *testing.T) {
	t.Parallel()
	policyDoc := []byte("apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: deployer-policy\n")
	policyFile := planRecordFile{Name: "10-clusterrole-deployer-policy.yaml", Phase: planPhaseStatic, SHA256: clusterApplyFileSHA(policyDoc)}
	const policyName = "ClusterRole/deployer-policy"
	const policyLine = "not undone: " + policyName + " (a policy-phase object: the rollback undoes Deployments only, so restore it by hand)"
	for _, tc := range []struct {
		name        string
		policy      bool
		failSecond  bool
		wantErr     string
		wantResult  string
		wantObjects int
		wantNotDone []string
	}{
		{"names a policy object it leaves", true, false, "", rollbackResultUndone, 4, []string{policyName}},
		{"names none when the plan holds none", false, false, "", rollbackResultUndone, 4, nil},
		{"names it though a later undo fails", true, true, "the undo of deployment/" + k8sdaemon.DashboardName + " failed", rollbackResultPartial, 1, []string{policyName}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			docs, files := shapeDaemonPlan()
			if tc.policy {
				docs[policyFile.Name] = policyDoc
				files = append(files, policyFile)
			}
			dir, _ := shapeWritePlan(t, docs, files)
			ready := shapeAnswering(shapeDaemonHeld(), "True")
			kube := &shapeLiveKube{answer: func(args []string) (string, int, error) {
				if v := shapeVerb(args); tc.failSecond && len(v) > 2 && v[0] == "rollout" && v[1] == "undo" && v[2] == "deployment/"+k8sdaemon.DashboardName {
					return "", 1, nil
				}
				return ready(args)
			}}
			var out strings.Builder
			err := runTownClusterRollback(context.Background(), kube.run, &out, dir, "/keys/apply.kubeconfig")
			var gotErr string
			if err != nil {
				gotErr = err.Error()
			}
			if !strings.Contains(gotErr, tc.wantErr) || (tc.wantErr == "" && err != nil) {
				t.Fatalf("runTownClusterRollback = %v, want an error naming %q", err, tc.wantErr)
			}
			if !tc.failSecond {
				want := []string{
					"undo deployment/" + k8sdaemon.TrackerName + " --to-revision=5", "wait deployment/" + k8sdaemon.TrackerName, "ready " + k8sdaemon.TrackerName,
					"undo deployment/" + k8sdaemon.DashboardName + " --to-revision=4", "wait deployment/" + k8sdaemon.DashboardName, "ready " + k8sdaemon.DashboardName,
					"undo deployment/" + k8sdaemon.Name + " --to-revision=3", "wait deployment/" + k8sdaemon.Name, "ready " + k8sdaemon.Name,
					"undo deployment/" + k8sdaemon.BdGatewayName + " --to-revision=6", "wait deployment/" + k8sdaemon.BdGatewayName, "ready " + k8sdaemon.BdGatewayName,
				}
				if got := rollbackSteps(kube.calls); !slices.Equal(got, want) {
					t.Errorf("the rollback's steps = %v, want %v", got, want)
				}
			}
			if (tc.policy && strings.Count(out.String(), policyLine+"\n") != 1) || (!tc.policy && strings.Contains(out.String(), "not undone")) {
				t.Errorf("the rollback printed %q, want exactly one %q line only with a phase P file", out.String(), policyLine)
			}
			entry := rollbackLedgerLine(t, dir)
			if entry.Result != tc.wantResult || len(entry.Objects) != tc.wantObjects || !slices.Equal(entry.NotUndone, tc.wantNotDone) {
				t.Errorf("the rollback ledger = %+v, want result %s, %d objects and not_undone %v", entry, tc.wantResult, tc.wantObjects, tc.wantNotDone)
			}
			if raw, err := os.ReadFile(filepath.Join(dir, rollbackLedgerName)); err != nil {
				t.Fatalf("reading the rollback ledger: %v", err)
			} else if strings.Contains(string(raw), `"not_undone"`) != tc.policy {
				t.Errorf("the rollback ledger line %q carries not_undone contrary to %v", raw, tc.policy)
			}
		})
	}
}
