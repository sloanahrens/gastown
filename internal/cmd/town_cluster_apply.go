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
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/clusterapproval"
	"github.com/steveyegge/gastown/internal/secretpreflight"
	"github.com/steveyegge/gastown/internal/update"
)

// approvalVerifier is the apply's check that an approval record authorizes the
// plan it applies. The apply takes the type so the command supplies the real
// check, whose live-version comparison is a later bead of this chain.
type approvalVerifier func(rec clusterapproval.Record, plan planRecord) error

// runTownClusterApply starts the apply: it reads the plan with loadApplyPlan
// and then the approval at approvalPath with readApplyApproval, under the flags
// the command was given, and returns the first reader's error, which names
// nothing as applied. Each file the record names must hash to the SHA-256 the
// record holds for it, checked by checkApplyPlanFiles before the approval is
// read, so a changed file refuses with no cluster call. That check also holds
// the bytes it verified, and applyPlanFiles applies those bytes, so the file
// applied is the file that was checked. An approval whose PlanSHA256 is not the
// plan record's ID authorizes another plan and is refused before verify.
// Otherwise verify is called with the record and the plan, and its error is
// returned naming nothing as applied. Each held Deployment is then re-read with
// recheckApplyDeployments; one the cluster no longer holds at the plan's
// resourceVersion refuses with nothing applied, before any apply call. Then
// applyPlanFiles applies the files, printing out's rollback lines first.
// Whatever the outcome, the run appends one line to its ledger (time, plan id,
// the files this run applied, and the result), so a refused run is recorded too.
// A line that cannot be written is an error: a change on the cluster is never
// left unrecorded.
func runTownClusterApply(ctx context.Context, kube update.RunFunc, out io.Writer, planDir, approvalPath string, kubeconfigs planFlags, verify approvalVerifier) error {
	return runTownClusterApplyLedger(ctx, kube, out, planDir, approvalPath, applyLedgerPath(approvalPath), kubeconfigs, verify)
}

func runTownClusterApplyLedger(ctx context.Context, kube update.RunFunc, out io.Writer, planDir, approvalPath, ledgerPath string, kubeconfigs planFlags, verify approvalVerifier) (err error) {
	var planID string
	var applied []string
	defer func() {
		result := applyResultRefused
		switch {
		case err == nil:
			result = applyResultApplied
		case len(applied) > 0:
			result = applyResultPartial
		}
		objects := applied
		if objects == nil {
			objects = []string{}
		}
		entry := applyLedgerEntry{TS: time.Now().UTC(), Plan: planID, Objects: objects, Result: result}
		if ledgerErr := appendApplyLedger(ledgerPath, entry); ledgerErr != nil {
			// The run's own error stays beside the ledger error; a good apply
			// whose line was not written is an error, never a silent success.
			note := "the run's outcome is not recorded: its ledger line could not be written"
			if len(applied) > 0 {
				note = "the objects were already applied, and " + note
			}
			err = errors.Join(err, fmt.Errorf("gt town cluster apply: %s: %w", note, ledgerErr))
		}
	}()
	record, held, err := loadApplyPlan(planDir, kubeconfigs)
	if err != nil {
		return err
	}
	planID = record.ID
	files, err := checkApplyPlanFiles(planDir, record)
	if err != nil {
		return err
	}
	approval, err := readApplyApproval(approvalPath)
	if err != nil {
		return err
	}
	// The approval's hash is checked here, before verify, so an approval of
	// another plan is refused without the verifier's clock and live reads.
	if approval.PlanSHA256 != record.ID {
		return fmt.Errorf("gt town cluster apply: the approval at %s is for another plan, %s, not %s, so nothing was applied", approvalPath, approval.PlanSHA256, record.ID)
	}
	if err := verify(approval, record); err != nil {
		return fmt.Errorf("gt town cluster apply: the approval at %s does not authorize this plan, so nothing was applied: %w", approvalPath, err)
	}
	if err := recheckApplyDeployments(ctx, kube, held); err != nil {
		return err
	}
	// The plan names the cluster it is for, and that picks the apply's order, so
	// the order comes from the plan the approval authorized, not from a flag.
	kubeconfigs.cluster = record.Cluster
	applied, err = applyPlanFiles(ctx, kube, out, planDir, files, kubeconfigs, record.DeferredSecrets...)
	return err
}

// applyLedgerName is the ledger an apply appends one line to per run: beside the
// approval for a run by hand, in --state for a deployer. Its 0644 mode lets the
// operator read it.
const applyLedgerName = "apply-ledger.jsonl"

// The result a ledger line records: applied is a run that applied every file,
// refused one that applied nothing, and partial one that applied some and then
// stopped.
const (
	applyResultApplied = "applied"
	applyResultRefused = "refused"
	applyResultPartial = "partial"
)

// applyLedgerEntry is one line of the apply's ledger: when the run happened, the
// plan it applied, the files it applied in order, and the result. A refused run
// names no files, and its plan id is empty until plan.json has read. A rollback
// line also names the policy-phase objects it left undone.
type applyLedgerEntry struct {
	TS        time.Time `json:"ts"`
	Plan      string    `json:"plan"`
	Objects   []string  `json:"objects"`
	Result    string    `json:"result"`
	NotUndone []string  `json:"not_undone,omitempty"`
}

// applyLedgerPath is the ledger a run by hand appends to, beside the approval.
func applyLedgerPath(approvalPath string) string {
	return filepath.Join(filepath.Dir(approvalPath), applyLedgerName)
}

// applyLedgerWriter is what an append writes through: the ledger file in
// production, and a fake in a test, so a write or close failure that a full disk
// would cause is driven without one.
type applyLedgerWriter interface {
	io.Writer
	io.Closer
}

// applyLedger appends lines to one ledger file. open is a field so a test can
// hand an append a file whose write or close fails.
type applyLedger struct {
	path string
	open func(string) (applyLedgerWriter, error)
}

// openApplyLedger opens the ledger at path for an append, creating it 0644 so
// the operator can read it. A symlink at path is refused, and so is a path that
// cannot be checked: the apply never appends through a link or a path it could
// not examine.
func openApplyLedger(path string) (applyLedgerWriter, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("the ledger %s is a symlink, and the apply appends only to a real file", path)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("the ledger %s cannot be checked: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("the ledger %s cannot be opened: %w", path, err)
	}
	return f, nil
}

// append writes one entry as a JSON line. The line goes in one Write under
// O_APPEND, so two runs' lines cannot interleave.
func (l applyLedger) append(entry applyLedgerEntry) error {
	line, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("the apply's ledger line cannot be built: %w", err)
	}
	line = append(line, '\n')
	f, err := l.open(l.path)
	if err != nil {
		return err
	}
	if _, err := f.Write(line); err != nil {
		// The write error is the failure; a close error joins it rather than
		// replacing it, and a clean close leaves the write error alone.
		err = errors.Join(err, f.Close())
		return fmt.Errorf("the ledger %s cannot be written: %w", l.path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("the ledger %s cannot be written: %w", l.path, err)
	}
	return nil
}

// appendApplyLedger appends one line for a run to the ledger at path.
func appendApplyLedger(path string, entry applyLedgerEntry) error {
	return applyLedger{path: path, open: openApplyLedger}.append(entry)
}

// applyPlanFile is one plan file with the bytes checkApplyPlanFiles read and
// verified. The apply sends these bytes rather than reading the file again, so
// the document applied is the document that was hashed and checked. doc is the
// file's first document as those bytes decode, so the apply knows a Deployment's
// name and namespace without decoding the file a second time.
type applyPlanFile struct {
	file planRecordFile
	data []byte
	doc  applyDocument
}

// checkApplyPlanFiles refuses a plan whose file bytes differ from the SHA-256
// plan.json records for them. Every file the record names is checked, held or
// not, so a Deployment the cluster does not hold is no exception. A name that is
// not a file in planDir, and a file that cannot be read, are refused too: an
// unread file never passes as matching. Each matching file's documents are then
// checked by checkApplyDocuments, from the same bytes, and those bytes are
// returned for the apply. The error names the file and never a hash, and nothing
// is applied.
func checkApplyPlanFiles(planDir string, record planRecord) ([]applyPlanFile, error) {
	files := make([]applyPlanFile, 0, len(record.Files))
	for _, file := range record.Files {
		if filepath.Base(file.Name) != file.Name {
			return nil, fmt.Errorf("gt town cluster apply: the plan names %q, which is not a file in the plan directory, so nothing was applied", file.Name)
		}
		data, err := os.ReadFile(filepath.Join(planDir, file.Name))
		if err != nil {
			return nil, fmt.Errorf("gt town cluster apply: the plan file %s cannot be read, so nothing was applied: %w", file.Name, err)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != file.SHA256 {
			return nil, fmt.Errorf("gt town cluster apply: the plan file %s does not match the sha256 plan.json records for it, so nothing was applied", file.Name)
		}
		doc, err := checkApplyDocuments(file, record.Cluster, data)
		if err != nil {
			return nil, err
		}
		files = append(files, applyPlanFile{file: file, data: data, doc: doc})
	}
	return files, nil
}

// checkApplyDocuments refuses a file holding a Secret document, in either phase,
// and a document phase W refuses for its cluster (phaseWRefuses). Every
// document of the file is decoded, so a
// Secret after the first document is refused too. A document that does not decode
// is refused, since an unread document never passes as allowed. It returns the
// file's first document that names a kind, so the apply reads a Deployment's name
// and namespace from the bytes it checked.
func checkApplyDocuments(file planRecordFile, cluster string, data []byte) (applyDocument, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var first applyDocument
	var found bool
	for {
		var doc applyDocument
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return first, nil
		}
		if err != nil {
			return applyDocument{}, fmt.Errorf("gt town cluster apply: the plan file %s does not decode as documents, so nothing was applied", file.Name)
		}
		if !found && doc.Kind != "" {
			first, found = doc, true
		}
		if err := checkApplyDocument(file, cluster, doc); err != nil {
			return applyDocument{}, err
		}
	}
}

// applyDocument is the part of a plan file's document the apply checks: its kind,
// the name and namespace a Deployment's undo line and wait read, and a List's
// documents, which kubectl applies one by one.
type applyDocument struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"metadata"`
	Items []applyDocument `yaml:"items"`
}

// checkApplyDocument refuses a document that holds a Secret or, in phase W, a
// document phaseWRefuses names for its cluster. A List holds its own documents, so
// each item is checked: a Secret wrapped in `kind: List` is refused like a bare one.
// A typed list such as SecretList names its element kind, which its items may omit,
// so that kind is checked too.
func checkApplyDocument(file planRecordFile, cluster string, doc applyDocument) error {
	kinds := []string{doc.Kind}
	if elem, ok := strings.CutSuffix(doc.Kind, "List"); ok && elem != "" {
		kinds = append(kinds, elem)
	}
	for _, kind := range kinds {
		if err := checkApplyKind(file, cluster, kind); err != nil {
			return err
		}
	}
	for _, item := range doc.Items {
		if err := checkApplyDocument(file, cluster, item); err != nil {
			return err
		}
	}
	return nil
}

const (
	mutatingPolicyKind     = "MutatingAdmissionPolicy"
	mutatingPolicyBindKind = "MutatingAdmissionPolicyBinding"
)

// phaseWRefuses reports whether phase W refuses kind on cluster; only gt-sbx takes Roles.
func phaseWRefuses(cluster, kind string) bool {
	switch kind {
	case validatingPolicyKind, validatingPolicyBindKind, mutatingPolicyKind, mutatingPolicyBindKind, clusterRoleKind, clusterRoleBindingKind:
		return true
	case roleKind, roleBindingKind:
		return cluster != clusterSbx
	}
	return false
}

// checkApplyKind refuses a Secret in either phase, and a kind phase W refuses here.
func checkApplyKind(file planRecordFile, cluster, kind string) error {
	switch {
	case kind == secretKind:
		return fmt.Errorf("gt town cluster apply: the plan file %s holds a Secret, which apply never applies, so nothing was applied", file.Name)
	case file.Phase == planPhaseWorkloads && phaseWRefuses(cluster, kind):
		return fmt.Errorf("gt town cluster apply: the plan file %s holds a %s in phase W, and phase W does not apply that kind on cluster %q, so nothing was applied", file.Name, kind, cluster)
	}
	return nil
}

// applyRolloutWait bounds the rollout status wait after each Deployment the
// apply writes: a Deployment that has not rolled out within it stops the apply.
// The apply takes no flag of its own for it.
const applyRolloutWait = 10 * time.Minute

// applyStep is one file of the apply in the order it is sent. deployment and
// statefulSet name the workload the file's document holds, empty when it holds
// none of that kind; namespace is the namespace the workload is in. They were
// checked before the file was applied: applySteps checks a Deployment, and
// applyWorkloadStep a Deployment or a StatefulSet.
type applyStep struct {
	file        applyPlanFile
	deployment  string
	statefulSet string
	namespace   string
}

// rolloutResource is the kubectl resource the step's wait reads, such as
// deployment/web, or empty when the file holds no workload to wait for.
func (s applyStep) rolloutResource() string {
	switch {
	case s.deployment != "":
		return "deployment/" + s.deployment
	case s.statefulSet != "":
		return "statefulset/" + s.statefulSet
	}
	return ""
}

// applyPlanFiles applies each file from the bytes checkApplyPlanFiles verified,
// with one plain kubectl apply per file sent on stdin: phase P's first under the
// policy kubeconfig, then phase W's under the apply kubeconfig, in the order
// applySteps gives. Every phase's kubeconfig is read before the first apply, so a
// missing flag refuses with nothing applied rather than after phase P has been
// applied, and a file whose phase is not one of the plan's two is refused rather
// than dropped. Before the first apply it prints the undo line of every
// Deployment it writes; a Deployment with no revision recorded in plan.json
// refuses with nothing applied. After each Deployment is applied it waits for its
// rollout and its Available condition before the next object, so a gateway that
// does not come back stops the apply before the daemon behind it is replaced. On a
// gt-sbx plan a StatefulSet is waited for the same way, through its ready replica
// count (waitStatefulSetReady). A failed call or a failed wait stops the run with
// no rollback, and the error names
// the files applied and not applied, never kubectl's output. Before the first
// phase W file, with phase P applied or absent, it reads each deferred Secret
// through secretpreflight.Missing under phase W's kubeconfig and refuses phase W
// when one is absent or unreadable. It returns the files it applied, in order, so
// the ledger records them; on a failure that list is the files applied before it.
func applyPlanFiles(ctx context.Context, kube update.RunFunc, out io.Writer, planDir string, files []applyPlanFile, kubeconfigs planFlags, deferred ...planDeferredSecret) ([]string, error) {
	if out == nil {
		return nil, errors.New("gt town cluster apply: the apply has nowhere to print its rollback lines, so an operator could not undo by hand, and nothing was applied")
	}
	ordered, err := applyStepsFor(kubeconfigs.cluster, files)
	if err != nil {
		return nil, err
	}
	byPhase := map[string]string{}
	for _, step := range ordered {
		phase := step.file.file.Phase
		if _, ok := byPhase[phase]; ok {
			continue
		}
		kubeconfig, err := applyPhaseKubeconfig(phase, kubeconfigs)
		if err != nil {
			return nil, err
		}
		byPhase[phase] = kubeconfig
	}
	if err := printApplyRollbackLines(out, ordered); err != nil {
		return nil, err
	}
	applied := make([]string, 0, len(ordered))
	deferredChecked := len(deferred) == 0
	for i, step := range ordered {
		f := step.file
		if !deferredChecked && f.file.Phase == planPhaseWorkloads {
			deferredChecked = true
			secret, state := checkApplyDeferredSecrets(ctx, kube, byPhase[planPhaseWorkloads], deferred)
			if state != "" {
				return applied, fmt.Errorf("gt town cluster apply: the Secret %s in namespace %s was deferred at plan time and is %s after phase P, so phase W was not applied: applied %s and not applied %s", secret.Name, secret.Namespace, state, applyFileNames(ordered[:i]), applyFileNames(ordered[i:]))
			}
		}
		// A file the plan dry-ran server-side is applied server-side too, so the
		// object carries the name the dry run checked (gt-1vs74t).
		args := []string{"--kubeconfig", byPhase[f.file.Phase], "apply"}
		if f.file.ServerSide {
			args = append(args, "--server-side")
		}
		_, exit, err := kube(withRunStdin(ctx, f.data), planDir, nil, "kubectl", append(args, "-f", "-")...)
		if err != nil || exit != 0 {
			return applied, fmt.Errorf("gt town cluster apply: the apply of %s failed, a partial apply: applied %s and not applied %s; nothing was rolled back", f.file.Name, applyFileNames(ordered[:i]), applyFileNames(ordered[i:]))
		}
		applied = append(applied, f.file.Name)
		resource := step.rolloutResource()
		if resource == "" {
			// A file that holds no workload has nothing to roll out, so the next
			// object follows at once.
			continue
		}
		if err := waitApplyRollout(ctx, kube, byPhase[f.file.Phase], out, step); err != nil {
			return applied, fmt.Errorf("gt town cluster apply: %s was applied but did not come back ready, so nothing further was applied: applied %s and not applied %s; nothing was rolled back: %w", resource, applyFileNames(ordered[:i+1]), applyFileNames(ordered[i+1:]), err)
		}
	}
	return applied, nil
}

// checkApplyDeferredSecrets reads each deferred Secret in plan order through
// secretpreflight.Missing under the phase W kubeconfig, and returns the first one
// that is absent or unreadable with that state; an empty state means every
// deferred Secret is present. A read that fails in any way is unreadable, never
// present.
func checkApplyDeferredSecrets(ctx context.Context, kube update.RunFunc, kubeconfig string, deferred []planDeferredSecret) (planDeferredSecret, string) {
	runner := planSecretRunner(kube, kubeconfig)
	for _, secret := range deferred {
		missing, err := secretpreflight.Missing(ctx, runner, planSecretContext, secret.Namespace, []string{secret.Name})
		if err != nil {
			return secret, "unreadable"
		}
		if len(missing) > 0 {
			return secret, "absent"
		}
	}
	return planDeferredSecret{}, ""
}

// applySteps returns the files in the order the apply sends them: phase P's in
// plan order, then phase W's with the bd gateway Deployment moved ahead of every
// other Deployment. The gateway leads the Deployments because each one is waited
// for before the next is applied, so the gateway is ready before the daemon it
// fronts is replaced; a gateway change and a daemon change each then work with the
// other's previous version for one roll. Each Deployment file's name and namespace
// are checked here, before the first apply, since the wait after its apply puts
// them in kubectl's arguments. A file whose phase is not one of the plan's two
// is refused rather than dropped.
func applySteps(files []applyPlanFile) ([]applyStep, error) {
	var p, w []applyStep
	for _, f := range files {
		step := applyStep{file: f}
		if f.doc.Kind == deploymentKind {
			step.deployment = f.doc.Metadata.Name
			step.namespace = f.doc.Metadata.Namespace
			if err := errors.Join(checkClusterName(step.deployment), checkClusterNamespace(step.namespace)); err != nil {
				return nil, fmt.Errorf("gt town cluster apply: the Deployment in the plan file %s is not one kubectl could wait for, so nothing was applied: %w", f.file.Name, err)
			}
		}
		switch f.file.Phase {
		case planPhaseStatic:
			p = append(p, step)
		case planPhaseWorkloads:
			w = append(w, step)
		default:
			return nil, fmt.Errorf("gt town cluster apply: %q is not a plan phase, so it has no place in the apply, and nothing was applied", f.file.Phase)
		}
	}
	return append(p, hoistGatewayDeployment(w)...), nil
}

// applyStepsFor returns the files in the order the apply sends them for cluster:
// the gt-sbx order for a gt-sbx plan, and applySteps for every other cluster.
func applyStepsFor(cluster string, files []applyPlanFile) ([]applyStep, error) {
	if cluster == clusterSbx {
		return applySbxSteps(files)
	}
	return applySteps(files)
}

// applySbxSteps returns the files in the order a gt-sbx apply sends them: phase
// P's in plan order, then the openshell objects in plan order, then the
// agent-sandbox controller Deployment, then each StatefulSet, and the gt-bootstrap
// ConfigMap last. The controller and each StatefulSet are waited for before the
// next object, and the bootstrap marker is written only once every workload in the
// set has come back. Phase P's files come first, whatever their kinds.
func applySbxSteps(files []applyPlanFile) ([]applyStep, error) {
	var p, objects, controller, statefulSets, bootstrap []applyStep
	for _, f := range files {
		step, err := applyWorkloadStep(f)
		if err != nil {
			return nil, err
		}
		switch {
		case f.file.Phase == planPhaseStatic:
			p = append(p, step)
		case f.file.Phase != planPhaseWorkloads:
			return nil, fmt.Errorf("gt town cluster apply: %q is not a plan phase, so it has no place in the apply, and nothing was applied", f.file.Phase)
		case step.statefulSet != "":
			statefulSets = append(statefulSets, step)
		case step.deployment == sbxControllerName && step.namespace == sbxControllerNamespace:
			controller = append(controller, step)
		case f.doc.Kind == configMapKind && f.doc.Metadata.Name == sbxBootstrapName:
			bootstrap = append(bootstrap, step)
		default:
			objects = append(objects, step)
		}
	}
	ordered := append(p, objects...)
	ordered = append(ordered, controller...)
	ordered = append(ordered, statefulSets...)
	return append(ordered, bootstrap...), nil
}

// applyWorkloadStep is the step for one file, with the workload its document holds:
// a Deployment or a StatefulSet, whose name and namespace the wait after its apply
// puts in kubectl's arguments, so both are checked here, before the first apply.
// Any other document names no workload.
func applyWorkloadStep(f applyPlanFile) (applyStep, error) {
	step := applyStep{file: f}
	switch f.doc.Kind {
	case deploymentKind:
		step.deployment = f.doc.Metadata.Name
	case statefulSetKind:
		step.statefulSet = f.doc.Metadata.Name
	default:
		return step, nil
	}
	step.namespace = f.doc.Metadata.Namespace
	if err := errors.Join(checkClusterName(f.doc.Metadata.Name), checkClusterNamespace(step.namespace)); err != nil {
		return applyStep{}, fmt.Errorf("gt town cluster apply: the %s in the plan file %s is not one kubectl could wait for, so nothing was applied: %w", f.doc.Kind, f.file.Name, err)
	}
	return step, nil
}

// waitApplyRollout waits for a workload step's rollout through kubeconfig: a
// Deployment's rollout and Available condition, or a StatefulSet's rollout and
// ready replica count.
func waitApplyRollout(ctx context.Context, kube update.RunFunc, kubeconfig string, out io.Writer, step applyStep) error {
	readiness := applyKubeconfigRunner(kube, kubeconfig)
	if step.statefulSet != "" {
		return waitStatefulSetReady(ctx, readiness, out, step.namespace, step.statefulSet, applyRolloutWait)
	}
	return waitDeploymentRollout(ctx, readiness, out, step.namespace, step.rolloutResource(), applyRolloutWait)
}

// waitStatefulSetReady waits for a StatefulSet's rollout within bound, then reads
// its live object and requires status.readyReplicas to equal spec.replicas. A
// StatefulSet has no Available or Ready condition to read, so the replica count
// is its readiness. A rollout that exits non-zero, a read that fails, a live object
// that is gone, a replica count that is unread, or a ready count below the desired
// one is an error, and the caller stops the apply. The controller omits
// readyReplicas at zero, so an omitted count reads as zero.
func waitStatefulSetReady(ctx context.Context, kubectl update.RunFunc, out io.Writer, namespace, name string, bound time.Duration) error {
	resource := "statefulset/" + name
	fmt.Fprintf(out, "waiting for %s to roll out (bound %s)\n", resource, bound)
	_, exit, err := kubectl(ctx, "", nil, "kubectl", "rollout", "status", resource, "-n", namespace, "--timeout="+bound.String())
	if err != nil {
		return fmt.Errorf("waiting for the rollout of %s: %w", resource, err)
	}
	if exit != 0 {
		return fmt.Errorf("%s did not complete its rollout within %s: kubectl rollout status exited %d", resource, bound, exit)
	}
	readCtx, cancel := context.WithTimeout(ctx, readinessReadWait)
	defer cancel()
	live, absent, err := readLiveObject(readCtx, clusterDriftDeps{kubectl: kubectl}, resource, namespace, false)
	if err != nil {
		return fmt.Errorf("reading the readiness of %s within %s: %w", resource, readinessReadWait, err)
	}
	if absent {
		return fmt.Errorf("%s is not in namespace %s, so its readiness was not read", resource, namespace)
	}
	desired, ready, err := statefulSetReplicas(live)
	if err != nil {
		return fmt.Errorf("%s: %w", resource, err)
	}
	if ready != desired {
		return fmt.Errorf("%s has %v ready replicas of %v, so it is not ready", resource, ready, desired)
	}
	fmt.Fprintf(out, "%s is ready\n", resource)
	return nil
}

// statefulSetReplicas reads a StatefulSet's desired and ready replica counts from
// its live object. spec.replicas must be there, since the apiserver always sets it;
// status.readyReplicas may be omitted at zero, and reads as zero then. A count that
// is not a number is an error, never zero.
func statefulSetReplicas(live map[string]any) (desired, ready float64, err error) {
	spec, _ := live["spec"].(map[string]any)
	status, _ := live["status"].(map[string]any)
	desired, ok := spec["replicas"].(float64)
	if !ok {
		return 0, 0, errors.New("its spec.replicas is not a number, so its readiness was not read")
	}
	v, present := status["readyReplicas"]
	if !present {
		return desired, 0, nil
	}
	ready, ok = v.(float64)
	if !ok {
		return 0, 0, errors.New("its status.readyReplicas is not a number, so its readiness was not read")
	}
	return desired, ready, nil
}

// deploymentKind is the kind a plan file holds when the apply waits for it.
const deploymentKind = "Deployment"

// The names the gt-sbx apply orders by, which deploy/k8s/kind/up.sh gives the
// controller and the bootstrap ConfigMap. A StatefulSet is matched by its kind
// alone, and the gt-sbx render requires exactly one.
const (
	statefulSetKind        = "StatefulSet"
	configMapKind          = "ConfigMap"
	sbxControllerName      = "agent-sandbox-controller"
	sbxControllerNamespace = "agent-sandbox-system"
	sbxBootstrapName       = "gt-bootstrap"
)

// hoistGatewayDeployment moves the bd gateway Deployment ahead of the first
// Deployment of the phase, leaving every other file where the plan put it. A
// phase with no gateway Deployment, or one whose gateway already leads, is
// returned as it is.
func hoistGatewayDeployment(steps []applyStep) []applyStep {
	gateway, first := -1, -1
	for i, step := range steps {
		if step.deployment == "" {
			continue
		}
		if first < 0 {
			first = i
		}
		if gateway < 0 && step.deployment == k8sdaemon.BdGatewayName {
			gateway = i
		}
	}
	if gateway < 0 || gateway == first {
		return steps
	}
	ordered := make([]applyStep, 0, len(steps))
	for i, step := range steps {
		if i == gateway {
			continue
		}
		if i == first {
			ordered = append(ordered, steps[gateway])
		}
		ordered = append(ordered, step)
	}
	return ordered
}

// printApplyRollbackLines prints, before the first apply, the command that undoes
// each workload the apply writes: every Deployment file the plan does not mark
// Absent, and on a gt-sbx apply each StatefulSet file, with the revision plan.json
// records for it. The plan records no per-file difference, so a Deployment whose
// bytes changed nothing gets a line too; undoing it to its recorded revision is
// harmless. A Deployment with no
// positive recorded revision refuses with nothing applied, since the command the
// operator would copy would name no revision that exists. The apply prints the
// commands and never runs one, so they need only kubectl and a kubeconfig, which
// works while the daemon is down.
func printApplyRollbackLines(out io.Writer, steps []applyStep) error {
	var lines []string
	for _, step := range steps {
		resource := step.rolloutResource()
		if resource == "" || step.file.file.Absent {
			continue
		}
		if !planRevisionIsNumber(step.file.file.Revision) {
			return fmt.Errorf("gt town cluster apply: plan.json records no revision for the plan file %s, so the undo command for %s would name none, and nothing was applied", step.file.file.Name, resource)
		}
		lines = append(lines, fmt.Sprintf("kubectl rollout undo %s -n %s --to-revision=%s", resource, step.namespace, step.file.file.Revision))
	}
	if len(lines) == 0 {
		return nil
	}
	fmt.Fprintln(out, "the apply never rolls back by itself; to undo each Deployment it writes, run:")
	for _, line := range lines {
		fmt.Fprintln(out, line)
	}
	return nil
}

// applyPhaseKubeconfig is phaseKubeconfig for the apply: it names the apply
// command, not the plan, since the apply is what refused.
func applyPhaseKubeconfig(phase string, f planFlags) (string, error) {
	flag, kubeconfig := "--policy-kubeconfig", f.policyKubeconfig
	switch phase {
	case planPhaseStatic:
	case planPhaseWorkloads:
		flag, kubeconfig = "--apply-kubeconfig", f.applyKubeconfig
	default:
		return "", fmt.Errorf("gt town cluster apply: %q is not a plan phase, so it has no kubeconfig and nothing was applied", phase)
	}
	if kubeconfig == "" {
		return "", fmt.Errorf("gt town cluster apply: phase %s has files but no %s, and the apply takes no other cluster identity, so nothing was applied", phase, flag)
	}
	return kubeconfig, nil
}

// applyFileNames lists the steps' files for a partial-apply error, or "nothing"
// when the list is empty.
func applyFileNames(steps []applyStep) string {
	if len(steps) == 0 {
		return "nothing"
	}
	names := make([]string, 0, len(steps))
	for _, step := range steps {
		names = append(names, step.file.file.Name)
	}
	return strings.Join(names, ", ")
}

// applyKubeconfigRunner binds kube to kubeconfig the way the plan's dry runs
// pass it, --kubeconfig before the verb, so a read cannot fall back to the
// operator's default cluster.
func applyKubeconfigRunner(kube update.RunFunc, kubeconfig string) update.RunFunc {
	return func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		return kube(ctx, dir, env, name, append([]string{"--kubeconfig", kubeconfig}, args...)...)
	}
}

// recheckApplyDeployments re-reads each Deployment the plan holds, through the
// kubeconfig of its phase, and refuses one the cluster no longer holds at the
// plan's resourceVersion: absent, without a resourceVersion, or at another one.
// The error names the object and never a version value, so the operator re-reads
// it rather than diffing values in a log line. A read that failed is refused too,
// so an unread cluster never reads as in step; every refusal says nothing was
// applied, and no apply call is made.
func recheckApplyDeployments(ctx context.Context, kube update.RunFunc, held []applyDeployment) error {
	for _, d := range held {
		runner := applyKubeconfigRunner(kube, d.kubeconfig)
		live, absent, err := readLiveObject(ctx, clusterDriftDeps{kubectl: runner}, "deployment/"+d.name, d.namespace, false)
		if err != nil {
			return fmt.Errorf("gt town cluster apply: cannot re-read %s, so nothing was applied: %w", d.key, err)
		}
		if absent {
			return fmt.Errorf("gt town cluster apply: the cluster no longer holds %s, which the plan names, so nothing was applied", d.key)
		}
		metadata, _ := live["metadata"].(map[string]any)
		version, _ := metadata["resourceVersion"].(string)
		if version != d.version {
			return fmt.Errorf("gt town cluster apply: the live %s is not the version the plan names, so nothing was applied", d.key)
		}
	}
	return nil
}
