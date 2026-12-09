package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/clusterapproval"
)

// stepsRollbackProduction builds newRealSteps over the daemon plan at state/<name>, with kubectl the only fake and an approvals directory beside the inbox that refuses a ledger write.
func stepsRollbackProduction(t *testing.T, name string) (*realSteps, string, string, *shapeLiveKube) {
	approvals := stepsApprovalsDir(t)
	//testpolicy:allow no-exec-files — the target is the approvals directory, and its search bit must stay to read the record inside: the write bit is what the test drops
	if err := errors.Join(os.Mkdir(filepath.Join(approvals, rollbackLedgerName), 0o700), os.Chmod(approvals, 0o550)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		//testpolicy:allow no-exec-files — the same directory, and its search bit must stay so the temp tree can be walked and removed
		if err := os.Chmod(approvals, 0o750); err != nil {
			t.Errorf("restore the approvals directory mode for cleanup: %v", err)
		}
	})
	dir := filepath.Join(stepsTempDir(t), "state", name)
	docs, files := shapeDaemonPlan()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for file, doc := range docs {
		writeReadFile(t, filepath.Join(dir, file), doc)
	}
	writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(files...))
	kube := &shapeLiveKube{answer: shapeAnswering(shapeDaemonHeld(), "True")}
	s := newRealSteps(filepath.Dir(dir), filepath.Join(filepath.Dir(approvals), "inbox"), "", "", "")
	s.now, s.kubeconfigs.applyKubeconfig = stepsNow, stepsKubeconfigPath(t)
	s.kube = kube.run
	return s, dir, approvals, kube
}

// TestTownDeployerStepsRollbackProductionUndoes: a verified plan is undone through the production steps in reverse apply order, to its recorded revisions, with one undone ledger line in the plan directory.
func TestTownDeployerStepsRollbackProductionUndoes(t *testing.T) {
	t.Parallel()
	s, dir, _, kube := stepsRollbackProduction(t, "undo")
	if err := s.Rollback(context.Background(), "undo", clusterapproval.Plan{SHA256: readSHA}); err != nil {
		t.Fatalf("Rollback = %v, want nil", err)
	}
	var want []string
	for _, d := range []struct{ name, revision string }{{k8sdaemon.TrackerName, "5"}, {k8sdaemon.DashboardName, "4"}, {k8sdaemon.Name, "3"}, {k8sdaemon.BdGatewayName, "6"}} {
		want = append(want, "undo deployment/"+d.name+" --to-revision="+d.revision, "wait deployment/"+d.name, "ready "+d.name)
	}
	if got := rollbackSteps(kube.calls); !slices.Equal(got, want) {
		t.Errorf("the rollback's steps = %v, want %v", got, want)
	}
	if entry := rollbackLedgerLine(t, dir); entry.Result != rollbackResultUndone || entry.Plan != readSHA || len(entry.Objects) != 4 {
		t.Errorf("the rollback ledger = %+v, want one undone line for %s and four objects", entry, readSHA)
	}
}

// TestTownDeployerStepsRollbackProductionRefusesAndStops: another digest approved undoes nothing with no ledger, and a failed second undo writes one partial ledger line naming the one undone object.
func TestTownDeployerStepsRollbackProductionRefusesAndStops(t *testing.T) {
	t.Parallel()
	s, dir, approvals, kube := stepsRollbackProduction(t, "rollback")
	err := s.Rollback(context.Background(), "rollback", clusterapproval.Plan{SHA256: strings.Repeat("b2", 32)})
	if err == nil || !strings.Contains(err.Error(), readSHA) || !strings.Contains(err.Error(), strings.Repeat("b2", 32)) || len(kube.calls) != 0 {
		t.Fatalf("Rollback = %v after %d calls, want a refusal naming both digests and no call", err, len(kube.calls))
	}
	if _, err := os.Stat(filepath.Join(dir, rollbackLedgerName)); !os.IsNotExist(err) {
		t.Errorf("a refused rollback left a ledger (stat: %v), want none", err)
	}
	kube.answer = func(args []string) (string, int, error) {
		if v := shapeVerb(args); len(v) > 2 && v[1] == "undo" && v[2] == "deployment/"+k8sdaemon.DashboardName {
			return "", 1, nil
		}
		return shapeAnswering(shapeDaemonHeld(), "True")(args)
	}
	err = s.Rollback(context.Background(), "rollback", clusterapproval.Plan{SHA256: readSHA})
	if err == nil || !strings.Contains(err.Error(), "the undo of deployment/"+k8sdaemon.DashboardName+" failed") {
		t.Fatalf("Rollback = %v, want the dashboard undo's failure", err)
	}
	if entry := rollbackLedgerLine(t, dir); entry.Result != rollbackResultPartial || !slices.Equal(entry.Objects, []string{"deployment/gt/" + k8sdaemon.TrackerName}) {
		t.Errorf("the rollback ledger = %+v, want one partial line naming the undone trackerd", entry)
	}
	if entries, err := os.ReadDir(approvals); err != nil || len(entries) != 1 || !entries[0].IsDir() {
		t.Errorf("the approvals directory = %v, %v; want only the directory at its ledger path and no outcome", entries, err)
	}
}
