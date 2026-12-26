package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/clusterapproval"
	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerinbox"
	"github.com/steveyegge/gastown/internal/update"
)

// recordOwnerAccount and recordOwnerGroup are the account that writes the
// approval records and the group the record and its directory must be in. Both
// are looked up by name, never taken from the process's own ids.
const (
	recordOwnerAccount = "gt-forge"
	recordOwnerGroup   = "gt-deployer"
)

// applyCredentialWarn is how long before its not-after time the gt-deployer-apply
// certificate counts as near expiry. The check refuses an expired or unreadable
// certificate and warns, in a successful answer, of one that is near expiry
// (gt-fo061b, gt-4lmpxs).
const applyCredentialWarn = 7 * 24 * time.Hour

// realSteps is deployerinbox.Steps over the real plan, apply and rollback code:
// each plan is a directory under the runner's state, and the runs take the
// deployer's own kubeconfigs. render, apply, rollback and the two record-owner
// lookups are the test's seams.
type realSteps struct {
	state       string // the runner's --state
	town        string // the runner's --town: the town the plan reads; empty finds it from the working directory
	proposals   string // where WriteProposal writes
	approvals   string // where Apply reads the record its approval step wrote
	kubeconfigs planFlags
	kube        update.RunFunc
	render      func(context.Context, update.RunFunc, io.Writer, string, planFlags) error
	apply       func(context.Context, update.RunFunc, io.Writer, string, string, planFlags) error
	rollback    func(context.Context, update.RunFunc, io.Writer, string, string) error

	// lookupUser and lookupGroup resolve the record's owner account and group
	// by name; nil is os/user's Lookup and LookupGroup. Tests set them.
	lookupUser  func(string) (*user.User, error)
	lookupGroup func(string) (*user.Group, error)

	// now is the clock the apply certificate is checked against; nil is
	// time.Now. Tests set it so a certificate's state is fixed.
	now func() time.Time

	// certStatus reads the apply certificate's state; nil is
	// deployercred.CertStatus. It is a field, not a package variable, so a test
	// sets it on its own realSteps and none overwrites shared state.
	certStatus func(kubeconfig []byte, dir string, read func(path string) ([]byte, error), now time.Time, warn time.Duration) (deployercred.State, time.Time, error)

	// warning is the near-expiry phrase checkApplyCredential stores for Warning;
	// every credential check recomputes it and clears it when none is near.
	warning string

	// daemonWarning is the restart phrase Plan stores when the plan records a
	// landing hold. Plan resets it on every call, so a reused realSteps never
	// carries a phrase from an earlier plan.
	daemonWarning string
}

// The assertion makes a renamed NotUndone fail the build: Handle answers a
// rollback from this reporter, so a missing method would turn the answer
// silent (gt-i2snag).
var _ deployerinbox.NotUndoneReporter = (*realSteps)(nil)

// The assertion fails a renamed DaemonHoldSetter: Handle would refuse requests that carry a hold (gt-cgh7wf).
var _ deployerinbox.DaemonHoldSetter = (*realSteps)(nil)

// checkApplyCredential refuses when the gt-deployer-apply certificate is expired
// or cannot be read, naming the credential and its not-after time so the answer
// tells the overseer to reissue it (gt-fo061b). An unreadable credential names
// the failed check, with at most a file's base name (gt-vkhz2d). A gt-sbx run
// is checked the same way: its apply kubeconfig is the same field. Only a fresh
// or near-expiry state passes; StateUnknown never does. Every error is a
// deployerinbox.CredentialError, which Handle answers as refused; the
// kubeconfig's content and path are not quoted.
func (s *realSteps) checkApplyCredential() error {
	s.warning = ""
	now := s.now
	if now == nil {
		now = time.Now
	}
	name := string(deployercred.IdentityApply)
	unreadable := func(reason string) error {
		if reason != "" {
			reason = ": " + reason
		}
		return &deployerinbox.CredentialError{Name: name, Problem: "cannot be read" + reason}
	}
	kubeconfig, err := os.ReadFile(s.kubeconfigs.applyKubeconfig)
	if err != nil {
		return unreadable(applyKubeconfigReadReason(err))
	}
	status := s.certStatus
	if status == nil {
		status = deployercred.CertStatus
	}
	state, notAfter, err := status(kubeconfig, filepath.Dir(s.kubeconfigs.applyKubeconfig), os.ReadFile, now(), applyCredentialWarn)
	switch {
	case err != nil:
		return unreadable(err.Error())
	case state == deployercred.StateExpired:
		return &deployerinbox.CredentialError{Name: name, Problem: "expired " + notAfter.UTC().Format(time.RFC3339)}
	case state == deployercred.StateFresh:
		return nil
	case state == deployercred.StateNear:
		s.warning = "the " + name + " credential expires " + notAfter.UTC().Format(time.RFC3339) + "; reissue it with the gt-negjz0 sitting before then"
		return nil
	default:
		return unreadable("")
	}
}

// applyKubeconfigReadReason names why the apply kubeconfig could not be opened
// as a fixed phrase, never the os error text, which holds the path (gt-vkhz2d).
func applyKubeconfigReadReason(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "the kubeconfig is missing"
	case errors.Is(err, fs.ErrPermission):
		return "the kubeconfig may not be opened"
	default:
		return "the kubeconfig could not be opened"
	}
}

// Warning is the near-expiry phrase checkApplyCredential stores and the daemon
// restart phrase Plan stores under the operator's landing hold, joined by "; ";
// the near-expiry phrase is recomputed at every credential check (gt-4lmpxs, gt-cgh7wf).
func (s *realSteps) Warning() string {
	var parts []string
	for _, part := range []string{s.warning, s.daemonWarning} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, "; ")
}

// SetDaemonHold stores the operator's landing-hold statement, trimmed, for Plan.
func (s *realSteps) SetDaemonHold(statement string) {
	s.kubeconfigs.daemonHold = strings.TrimSpace(statement)
}

// newRealSteps is the steps `gt town deployer serve` runs unless a test injects
// its own. --state's parent is where `gt town deployer kubeconfig --dir` wrote
// the deployer's kubeconfigs. The proposals and approvals directories sit beside
// the inbox, as the answers directory does: the broker writes approvals into
// the directory beside the runner's inbox. --town is the town the plan reads,
// for a run under launchd, whose working directory is not the town. A gt-sbx run
// names its cluster and reads its four inputs from sbxInputs.
func newRealSteps(state, inbox, town, cluster, sbxInputs string) *realSteps {
	dir := filepath.Dir(state)
	s := &realSteps{
		state:     state,
		town:      town,
		proposals: filepath.Join(filepath.Dir(inbox), "proposals"),
		approvals: filepath.Join(filepath.Dir(inbox), "approvals"),
		kubeconfigs: planFlags{
			policyKubeconfig: filepath.Join(dir, deployerNamedKubeconfig(deployercred.IdentityPolicy)),
			applyKubeconfig:  filepath.Join(dir, deployerNamedKubeconfig(deployercred.IdentityApply)),
		},
		kube: realRunFunc(),
	}
	if cluster == clusterSbx {
		s.kubeconfigs.cluster = clusterSbx
		s.kubeconfigs.sbx = planSbxInputs{
			manifests: filepath.Join(sbxInputs, "agent-sandbox.yaml"),
			chart:     filepath.Join(sbxInputs, "chart"),
			values:    filepath.Join(sbxInputs, "values.yaml"),
			helm:      filepath.Join(sbxInputs, "helm"),
		}
	}
	s.render = func(ctx context.Context, kube update.RunFunc, out io.Writer, dir string, f planFlags) error {
		return runTownClusterPlan(ctx, s.renderDeps(out), kube, out, dir, f, atomicfile.WriteJSON)
	}
	// The ledger goes in --state: the broker owns the approvals directory.
	s.apply = func(ctx context.Context, kube update.RunFunc, out io.Writer, planDir, approvalPath string, f planFlags) error {
		return runTownClusterApplyLedger(ctx, kube, out, planDir, approvalPath, filepath.Join(s.state, applyLedgerName), f, applyRecordVerifier(time.Now))
	}
	s.rollback = func(ctx context.Context, kube update.RunFunc, out io.Writer, planDir, kubeconfig string) error {
		return runTownClusterRollback(ctx, kube, out, planDir, kubeconfig)
	}
	return s
}

// renderDeps is the plan render's host dependencies: the host's own, with
// findTown fixed to --town when the run names one, so the plan reads that town
// and never the working directory or the environment. An empty --town keeps the
// host's dependencies unchanged.
func (s *realSteps) renderDeps(out io.Writer) clusterRenderDeps {
	d := realClusterRenderDeps(out)
	if s.town != "" {
		d.findTown = func() (string, error) { return s.town, nil }
	}
	return d
}

// Plan renders the plan named name into <state>/<name>, replacing the earlier
// rendering, and reads the plan its approval record will name. An apply
// credential that is expired or cannot be read is refused first; the code's
// error is returned unchanged.
func (s *realSteps) Plan(ctx context.Context, name string) (clusterapproval.Plan, error) {
	s.daemonWarning = ""
	if err := s.checkApplyCredential(); err != nil {
		return clusterapproval.Plan{}, err
	}
	dir, err := s.planDir(name)
	if err != nil {
		return clusterapproval.Plan{}, err
	}
	if err := os.RemoveAll(dir); err != nil {
		return clusterapproval.Plan{}, fmt.Errorf("gt town deployer steps: cannot clear the plan directory %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return clusterapproval.Plan{}, fmt.Errorf("gt town deployer steps: cannot make the plan directory %s: %w", dir, err)
	}
	if err := s.render(ctx, s.kube, io.Discard, dir, s.kubeconfigs); err != nil {
		return clusterapproval.Plan{}, err
	}
	plan, hold, err := readPlanApproval(dir, s.kubeconfigs)
	if err != nil {
		return clusterapproval.Plan{}, err
	}
	if hold != "" {
		s.daemonWarning = "the daemon pod template changes, so the daemon restarts at apply; landing hold stated by the operator: " + hold
	}
	return plan, nil
}

// ReadPlan reads the plan named name as it is on disk, rendering and deleting nothing (gt-7ucfl2).
func (s *realSteps) ReadPlan(_ context.Context, name string) (clusterapproval.Plan, error) {
	s.daemonWarning = ""
	dir, err := s.planDir(name)
	if err != nil {
		return clusterapproval.Plan{}, err
	}
	plan, _, err := readPlanApproval(dir, s.kubeconfigs)
	return plan, err
}

// WriteProposal writes proposal into the proposals directory, named for the
// proposal id Handle derived from the plan. The id is part of a file path, so
// one of another form is refused before anything is written.
func (s *realSteps) WriteProposal(_ context.Context, _ string, proposal []byte, id string) error {
	if !isProposalID(id) {
		return fmt.Errorf("gt town deployer steps: the proposal id %q is not twelve lower-case hex characters, so no proposal was written", id)
	}
	return os.WriteFile(filepath.Join(s.proposals, id+".json"), proposal, 0o644)
}

// isProposalID reports whether id is twelve lower-case hex characters, the form
// clusterapproval.NewProposal returns.
func isProposalID(id string) bool {
	if len(id) != 12 {
		return false
	}
	for _, c := range id {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// Apply applies the plan named name under the approval record the plan's own
// proposal id names, and returns the apply code's error unchanged. It applies
// only the plan verified: each file's bytes are checked against the record on
// disk, and the full id those bytes make against verified.SHA256. It only
// applies while the live versions are still verifiedLive's, re-read just before.
func (s *realSteps) Apply(ctx context.Context, name string, verified clusterapproval.Plan, verifiedLive map[string]string) error {
	if err := s.checkApplyCredential(); err != nil {
		return err
	}
	dir, err := s.planDir(name)
	if err != nil {
		return err
	}
	// The record's path comes from the plan Verify checked, never from a value
	// read since: the proposal id is the plan's own hash.
	_, id, err := clusterapproval.NewProposal(verified)
	if err != nil {
		return fmt.Errorf("gt town deployer steps: the verified plan has no proposal id: %w", err)
	}
	record, _, err := loadApplyPlan(dir, s.kubeconfigs)
	if err != nil {
		return err
	}
	checked, err := checkApplyPlanFiles(dir, record)
	if err != nil {
		return err
	}
	var files []planFile
	for _, file := range checked {
		files = append(files, planFile{Name: file.file.Name, Data: file.data})
	}
	// record.ID is only what plan.json says; the id compared is the bytes' own.
	if full, _ := planIDFor(record.Cluster, files); full != verified.SHA256 {
		return fmt.Errorf("gt town deployer steps: the plan %q on disk is %s, but %s is verified, so nothing is applied", name, full, verified.SHA256)
	}
	// Re-read so the versions the record approved are the ones the apply changes.
	live, err := s.LiveVersions(ctx, verified)
	if err != nil {
		return fmt.Errorf("gt town deployer steps: cannot re-read the live versions before applying %q: %w", name, err)
	}
	if !maps.Equal(verifiedLive, live) {
		if key := liveVersionKey(verifiedLive, live); key != "" {
			return fmt.Errorf("gt town deployer steps: the live version of %q moved since the verify, so nothing is applied", key)
		}
		return fmt.Errorf("gt town deployer steps: the live versions moved since the verify, so nothing is applied")
	}
	return s.apply(ctx, s.kube, io.Discard, dir, filepath.Join(s.approvals, id+".json"), s.kubeconfigs)
}

// liveVersionKey names one key the two maps disagree on, the same one each time,
// and returns the empty string when every key that disagrees has an empty name:
// the refusal then quotes no key rather than an empty one.
func liveVersionKey(verifiedLive, live map[string]string) string {
	keys := slices.Sorted(maps.Keys(verifiedLive))
	for _, key := range slices.Sorted(maps.Keys(live)) {
		if _, ok := verifiedLive[key]; !ok {
			keys = append(keys, key)
		}
	}
	for _, key := range keys {
		if version, ok := live[key]; !ok || version != verifiedLive[key] {
			if key != "" {
				return key
			}
		}
	}
	return ""
}

// readApproval reads the broker's approval record for proposalID from the
// approvals directory beside the inbox, never from a path under --state; the
// directory and record must be owned by uid and held in group gid. A record the
// broker has not written, or an approvals directory that is not there, is
// deployerinbox.ErrNoApproval, the sentinel for "not approved yet"; any other
// unreadable path is an error naming it, with a zero Record.
func (s *realSteps) readApproval(uid, gid int, proposalID string) (clusterapproval.Record, error) {
	record, err := clusterapproval.ReadRecord(deployercred.Disk{}, uid, gid, s.approvals, proposalID)
	if errors.Is(err, clusterapproval.ErrNoApproval) {
		return clusterapproval.Record{}, fmt.Errorf("gt town deployer steps: the approval record %s is not there: %w", proposalID, deployerinbox.ErrNoApproval)
	}
	if err != nil {
		return clusterapproval.Record{}, fmt.Errorf("gt town deployer steps: cannot read the approval record %s in %s: %w", proposalID, s.approvals, err)
	}
	return record, nil
}

// LiveVersions reads the live resourceVersion of every object the plan names,
// one namespaced get each through the deployer's apply kubeconfig, and returns
// the key to version map. An empty apply kubeconfig, and one
// checkClusterKubeconfig refuses, are refused before any call with no cluster
// read; an apply credential that is expired or cannot be read is refused next;
// the first key whose read fails ends the read with a nil map; a plan with no
// versions is an empty map.
func (s *realSteps) LiveVersions(ctx context.Context, plan clusterapproval.Plan) (map[string]string, error) {
	kubeconfig := s.kubeconfigs.applyKubeconfig
	if kubeconfig == "" {
		return nil, errors.New("gt town deployer steps: no apply kubeconfig is wired, so no live version was read")
	}
	if err := checkClusterKubeconfig(kubeconfig); err != nil {
		return nil, fmt.Errorf("gt town deployer steps: %w", err)
	}
	if err := s.checkApplyCredential(); err != nil {
		return nil, err
	}
	live := make(map[string]string, len(plan.Versions))
	for _, key := range slices.Sorted(maps.Keys(plan.Versions)) {
		version, err := readLiveVersion(ctx, s.kube, kubeconfig, key)
		if err != nil {
			return nil, err
		}
		live[key] = version
	}
	return live, nil
}

// ReadRecord reads the broker's approval record for proposalID only for the
// owner recordOwner looks up: the gt-forge account's uid and the gt-deployer
// group's gid are the ids the record and its directory must hold. A failed
// lookup is returned with no record read, and readApproval's result is returned
// unchanged.
func (s *realSteps) ReadRecord(_ context.Context, proposalID string) (clusterapproval.Record, error) {
	uid, gid, err := s.recordOwner()
	if err != nil {
		return clusterapproval.Record{}, err
	}
	return s.readApproval(uid, gid, proposalID)
}

// splitLiveVersionKey reads a plan's Versions key — <kind>/<namespace>/<name> —
// as its kind, namespace and name. A key of another shape, or one whose parts
// cannot be a resource name or namespace, is refused with the key quoted.
func splitLiveVersionKey(key string) (kind, namespace, name string, err error) {
	parts := strings.Split(key, "/")
	if len(parts) != 3 {
		return "", "", "", fmt.Errorf("gt town deployer steps: the plan names %q, which is not <kind>/<namespace>/<name>, so no live version was read", key)
	}
	kind, namespace, name = parts[0], parts[1], parts[2]
	if err := checkClusterName(kind); err != nil {
		return "", "", "", fmt.Errorf("gt town deployer steps: %q: %w", key, err)
	}
	if err := checkClusterNamespace(namespace); err != nil {
		return "", "", "", fmt.Errorf("gt town deployer steps: %q: %w", key, err)
	}
	if err := checkClusterName(name); err != nil {
		return "", "", "", fmt.Errorf("gt town deployer steps: %q: %w", key, err)
	}
	return kind, namespace, name, nil
}

// readLiveVersion reads key's live resourceVersion — one namespaced get through
// kubeconfig — and returns metadata.resourceVersion. A key the split refuses
// sends no get; a read that fails or exits non-zero (naming the key and the
// kubeconfig), an object the cluster does not hold and an answer with no
// resourceVersion are each an error naming the key, with an empty version.
func readLiveVersion(ctx context.Context, kube update.RunFunc, kubeconfig, key string) (string, error) {
	kind, namespace, name, err := splitLiveVersionKey(key)
	if err != nil {
		return "", err
	}
	runner := clusterDriftDeps{kubectl: applyKubeconfigRunner(kube, kubeconfig)}
	object, absent, err := readLiveObject(ctx, runner, kind+"/"+name, namespace, false)
	if err != nil {
		return "", fmt.Errorf("gt town deployer steps: cannot read the live %s through the kubeconfig %s: %w", key, kubeconfig, err)
	}
	if absent {
		return "", fmt.Errorf("gt town deployer steps: the cluster holds no %s, so its live version was not read", key)
	}
	metadata, _ := object["metadata"].(map[string]any)
	version, _ := metadata["resourceVersion"].(string)
	if version == "" {
		return "", fmt.Errorf("gt town deployer steps: the live %s has no resourceVersion, so its version was not read", key)
	}
	return version, nil
}

// recordOwner is the uid of the account that writes the approval records and
// the gid of the group they must be in, each looked up by name. A lookup that
// fails and an id that is not a non-negative whole number are errors naming the
// account or group, with no ids returned; a failed account lookup ends the call
// before the group is looked up.
func (s *realSteps) recordOwner() (uid, gid int, err error) {
	lookupUser := s.lookupUser
	if lookupUser == nil {
		lookupUser = user.Lookup
	}
	account, err := lookupUser(recordOwnerAccount)
	if err != nil {
		return 0, 0, fmt.Errorf("gt town deployer steps: cannot look up the account %s: %w", recordOwnerAccount, err)
	}
	uid, err = recordID(recordOwnerAccount, account.Uid)
	if err != nil {
		return 0, 0, err
	}
	lookupGroup := s.lookupGroup
	if lookupGroup == nil {
		lookupGroup = user.LookupGroup
	}
	group, err := lookupGroup(recordOwnerGroup)
	if err != nil {
		return 0, 0, fmt.Errorf("gt town deployer steps: cannot look up the group %s: %w", recordOwnerGroup, err)
	}
	gid, err = recordID(recordOwnerGroup, group.Gid)
	if err != nil {
		return 0, 0, err
	}
	return uid, gid, nil
}

// recordID reads an account's or group's id as a number. Text that is not a
// non-negative whole number is an error naming the account or group, not an id.
func recordID(name, id string) (int, error) {
	n, err := strconv.Atoi(id)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("gt town deployer steps: the id %q of %s is not a uid or gid", id, name)
	}
	return n, nil
}

// Rollback undoes name only while the plan on disk is the one verified, and
// returns the rollback code's error unchanged: what is approved is what is undone.
// An apply credential that is expired or cannot be read is refused first; then a
// gt-sbx plan is refused before the plan is read: the rollback code undoes
// Deployments, and a gt-sbx plan also holds a StatefulSet.
func (s *realSteps) Rollback(ctx context.Context, name string, verified clusterapproval.Plan) error {
	if err := s.checkApplyCredential(); err != nil {
		return err
	}
	if s.kubeconfigs.cluster == clusterSbx {
		return errors.New("gt town deployer steps: a gt-sbx plan is not rolled back: the rollback code undoes Deployments, and a gt-sbx plan also holds a StatefulSet")
	}
	dir, err := s.planDir(name)
	if err != nil {
		return err
	}
	rendered, _, err := readPlanApproval(dir, s.kubeconfigs)
	if err != nil {
		return err
	}
	if rendered.SHA256 != verified.SHA256 {
		return fmt.Errorf("gt town deployer steps: the plan %q on disk is %s, but %s is approved, so nothing is undone", name, rendered.SHA256, verified.SHA256)
	}
	return s.rollback(ctx, s.kube, io.Discard, dir, s.kubeconfigs.applyKubeconfig)
}

// NotUndone returns the names of the policy objects the rollback of the plan
// named name left in place, from the not_undone field of the plan's last
// rollback ledger line, which the rollback just wrote. No ledger file means the
// rollback recorded nothing, so it returns no names. A ledger that exists but
// cannot be read, or whose last line is not one ledger line, is an error: the
// rollback ran, but what it left is unknown.
func (s *realSteps) NotUndone(_ context.Context, name string) ([]string, error) {
	dir, err := s.planDir(name)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, rollbackLedgerName)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var entry applyLedgerEntry
	if err == nil {
		lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		err = json.Unmarshal([]byte(lines[len(lines)-1]), &entry)
	}
	if err != nil {
		return nil, fmt.Errorf("gt town deployer steps: the rollback ran, but its ledger line in %s could not be read, so what it left undone is unknown: %w", path, err)
	}
	return entry.NotUndone, nil
}

// planDir is the directory the plan named name is rendered into. The name comes
// from a request file, so it is held to a plain directory name before it reaches
// a path: a name that is a path, ".", "..", or empty is refused. An empty
// --state is refused too: filepath.Join would put the plan directory and the
// ledger in the working directory.
func (s *realSteps) planDir(name string) (string, error) {
	if s.state == "" {
		return "", errors.New("gt town deployer steps: no --state directory, so the plan and its ledger have no directory")
	}
	if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
		return "", fmt.Errorf("gt town deployer steps: the plan %q is not a plan directory name", name)
	}
	return filepath.Join(s.state, name), nil
}

// readPlanApproval reads the plan the plan code wrote in dir as the approval
// record names it: the full id as its SHA-256, its phases in apply order, each
// file's name, change and phase word in the order plan.json lists it, and each
// held Deployment's resourceVersion keyed as readApplyDeployment builds it. An
// object the cluster does not hold carries no version, so it is not in the map:
// Verify checks the objects the plan names and no others. It returns the
// record's daemon_hold statement beside the plan, empty unless the daemon pod
// template changes under a hold.
func readPlanApproval(dir string, f planFlags) (clusterapproval.Plan, string, error) {
	// loadApplyPlan holds every file to its phase's kubeconfig and refuses a
	// phase but P and W, so the switch below sees only those two.
	record, held, err := loadApplyPlan(dir, f)
	if err != nil {
		return clusterapproval.Plan{}, "", fmt.Errorf("gt town deployer steps: %w", err)
	}
	plan := clusterapproval.Plan{Cluster: record.Cluster, SHA256: record.ID, Versions: map[string]string{}, DaemonHold: record.DaemonHold}
	for _, d := range held {
		plan.Versions[d.key] = d.version
	}
	phaseNames := map[string]string{planPhaseStatic: "policy", planPhaseWorkloads: "workloads"}
	for _, file := range record.Files {
		phase := phaseNames[file.Phase]
		if !slices.Contains(plan.Phases, phase) {
			plan.Phases = append(plan.Phases, phase)
		}
		plan.Files = append(plan.Files, clusterapproval.PlanFile{Phase: phase, Name: file.Name, Change: file.Change})
	}
	return plan, record.DaemonHold, nil
}
