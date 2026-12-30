package vmstart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// startTries is how many times Start tries one VM before it records the step as
// failed, and startPause the wait between failed tries: the launchd job's
// inline loop tried three times, 20 seconds apart (gt-igzpx9).
const (
	startTries = 3
	startPause = 20 * time.Second
)

// containerStartArgv starts the sandbox VM's kind nodes and registry. The
// docker context is named here because colima start switches Docker's global
// context to the VM it started, so the global one cannot be trusted to reach
// the sandbox VM (gt-igzpx9).
var containerStartArgv = []string{"docker", "--context", "colima-" + profileSandbox,
	"start", "gt-sbx-control-plane", "gt-sbx-worker", "gt-sbx-worker2", "gt-registry"}

// databaseStartArgv starts the town's database containers on Docker Desktop.
// The context is named because colima start switches Docker's global context,
// so the global one cannot be trusted to reach Docker Desktop (gt-igzpx9).
var databaseStartArgv = []string{"docker", "--context", "desktop-linux", "start",
	"gt-dolt", "hm-postgres", "forgejo-db-1", "tracker-tracker-db-1"}

// profileKind is the VM started last, and only when colima lists it: a colima
// start of a missing profile would create a default-sized VM (gt-na3ujb).
const profileKind = "gt-kind"

var kindListArgv = []string{"colima", "list", "--json"}

// kindNodeStartArgv starts the gt-kind node after its VM; the docker context is
// named because the global one cannot be trusted, and the node holds the cluster (gt-r4cgp0).
var kindNodeStartArgv = []string{"docker", "--context", "colima-" + profileKind, "start", "gt-local-control-plane"}

// A failed repair's report row names the repair rather than a command: the
// error it carries already names the command that failed, and a repair that
// failed in a read ran no repair command at all (gt-4eig1r).
const (
	dnsRepairRow      = "repair DNS"
	registryRepairRow = "repair the registry forward"
)

// Row is one step run: the VM profile it was run for, the command line, and the
// error the command returned, if any.
type Row struct {
	Profile string
	Command string
	Err     error
}

// Report is what Start ran, in order: one row per step run, so a retried start
// shows each attempt (gt-igzpx9).
type Report []Row

func (r *Report) add(profile, command string, err error) {
	*r = append(*r, Row{Profile: profile, Command: command, Err: err})
}

// String prints one line per row: the profile, the command and "ok" or the
// error.
func (r Report) String() string {
	var b strings.Builder
	for _, row := range r {
		outcome := "ok"
		if row.Err != nil {
			outcome = "error: " + row.Err.Error()
		}
		fmt.Fprintf(&b, "%s  %s  %s\n", row.Profile, row.Command, outcome)
	}
	return b.String()
}

// StartStep is one step of a start and the work it runs.
type StartStep struct {
	// Name is the step's name, which `gt town vms start --dry-run` prints.
	Name string
	// profile is the VM a VM start brings up, empty for the other steps.
	profile string
	// run is the step's work, passed its own entry so one func serves both VM
	// steps.
	run func(*startRun, StartStep)
}

// startPlan is every step a start runs, in the order Start runs them, so the
// order the dry run prints cannot disagree with the run (gt-dzduz6). The
// databases go first because they do not depend on the VMs, and Forgejo and the
// bd gateway in gt-control need them. The sandbox VM goes before gt-control
// because the launchd job started gt-control first, which let its 5001 forward
// loop while the sandbox registry had not yet bound the port (gt-igzpx9).
var startPlan = []StartStep{
	{Name: "databases", run: (*startRun).startDatabases},
	{Name: profileSandbox, profile: profileSandbox, run: (*startRun).startVM},
	{Name: profileControl, profile: profileControl, run: (*startRun).startVM},
	{Name: "containers", run: (*startRun).startContainers},
	{Name: "DNS", run: (*startRun).repairDNS},
	{Name: "registry", run: (*startRun).repairRegistry},
	{Name: profileKind, run: (*startRun).startKind},
}

// StartPlan returns the steps a start runs, in order, as a copy (gt-2dbzp1).
func StartPlan() []StartStep {
	return append([]StartStep(nil), startPlan...)
}

// startRun is one run of Start: the plan it runs, what it runs commands
// through, and what it has recorded so far.
type startRun struct {
	// plan is the copy of the start steps this run works from; the DNS step
	// repairs this list's VM steps.
	plan   []StartStep
	ctx    context.Context
	run    Runner
	sleep  func(time.Duration)
	now    func() time.Time
	home   string
	report Report
	failed []error
}

// Start runs the steps of StartPlan() in order and returns the report of every
// step run; a failed step is recorded and the later steps that can still run are
// still tried, and Start returns one error naming each failed step at the end,
// never a success (gt-igzpx9, gt-4eig1r). A canceled context stops the run
// before the next step or try (gt-v6trh9).
func Start(ctx context.Context, run Runner, sleep func(time.Duration), now func() time.Time, home string) (Report, error) {
	if run == nil {
		return nil, errors.New("Start: nil runner")
	}
	if sleep == nil {
		return nil, errors.New("Start: nil sleep")
	}
	s := &startRun{plan: StartPlan(), ctx: ctx, run: run, sleep: sleep, now: now, home: home}
	for _, step := range s.plan {
		if err := ctx.Err(); err != nil {
			s.failed = append(s.failed, fmt.Errorf("start stopped before %s: %w", step.Name, err))
			break
		}
		step.run(s, step)
	}
	if len(s.failed) > 0 {
		return s.report, fmt.Errorf("start: %w", errors.Join(s.failed...))
	}
	return s.report, nil
}

// startVM brings the step's VM up, retried by startWithRetries.
func (s *startRun) startVM(step StartStep) {
	argv := []string{"colima", "start", "-p", step.profile, "--activate=false"}
	if err := s.startWithRetries(step.profile, argv); err != nil {
		s.failed = append(s.failed, fmt.Errorf("%s: %w", strings.Join(argv, " "), err))
	}
}

// startWithRetries runs a start up to startTries times, a report row per try and
// startPause between failed tries; a canceled context stops it (gt-v6trh9).
func (s *startRun) startWithRetries(profile string, argv []string) (err error) {
	for try := 1; try <= startTries; try++ {
		_, err = s.run(s.ctx, argv[0], argv[1:]...)
		s.report.add(profile, strings.Join(argv, " "), err)
		if err == nil || s.ctx.Err() != nil || try == startTries {
			break
		}
		s.sleep(startPause)
	}
	return err
}

// startDatabases starts the database containers on Docker Desktop, retried as a
// VM start is: the launchd job can run before Docker Desktop answers (gt-72mtsr).
func (s *startRun) startDatabases(StartStep) {
	if err := s.startWithRetries("desktop-linux", databaseStartArgv); err != nil {
		s.failed = append(s.failed, fmt.Errorf("%s: %w", strings.Join(databaseStartArgv, " "), err))
	}
}

func (s *startRun) startContainers(StartStep) {
	_, err := s.run(s.ctx, containerStartArgv[0], containerStartArgv[1:]...)
	s.report.add(profileSandbox, strings.Join(containerStartArgv, " "), err)
	if err != nil {
		s.failed = append(s.failed, fmt.Errorf("%s: %w", strings.Join(containerStartArgv, " "), err))
	}
}

// repairDNS repairs each VM the plan starts, in plan order, so the repairs
// follow the starts (gt-4eig1r).
func (s *startRun) repairDNS(StartStep) {
	for _, step := range s.plan {
		if step.profile == "" {
			continue
		}
		steps, err := RepairDNS(s.ctx, s.run, step.profile, s.now)
		for _, repair := range steps {
			s.report.add(step.profile, repair.Command, nil)
		}
		if err != nil {
			s.report.add(step.profile, dnsRepairRow, err)
			s.failed = append(s.failed, err)
		}
	}
}

// repairRegistry waits for a starting registry to settle, then repairs the
// registry forward once from the owner the wait read, for the sandbox VM whose
// registry the repair restarts; canceling gt-control's forward of the port is
// part of that same repair (gt-4eig1r, gt-hdhtid). A failed owner read fails
// the step with that error and runs no repair.
func (s *startRun) repairRegistry(StartStep) {
	owner, err := waitRegistrySettled(s.ctx, s.run, s.sleep)
	if err != nil {
		err = fmt.Errorf("%s: wait for the registry to settle: %w", registryRepairRow, err)
		s.report.add(profileSandbox, registryRepairRow, err)
		s.failed = append(s.failed, err)
		return
	}
	steps, err := repairRegistryOwner(s.ctx, s.run, s.home, owner)
	for _, step := range steps {
		s.report.add(profileSandbox, step.Command, nil)
	}
	if err != nil {
		s.report.add(profileSandbox, registryRepairRow, err)
		s.failed = append(s.failed, err)
	}
}

// startKind starts the gt-kind VM when colima lists it, then its control-plane
// node once the VM started. A failed list, or output that is empty or does not
// decode, is a failed step, never read as "not listed" (gt-na3ujb, gt-r4cgp0).
func (s *startRun) startKind(StartStep) {
	listed, err := kindListed(s.ctx, s.run)
	if err != nil {
		command := strings.Join(kindListArgv, " ")
		s.report.add(profileKind, command, err)
		s.failed = append(s.failed, fmt.Errorf("%s: %w", command, err))
		return
	}
	if listed {
		// startVM records a failed start in s.failed, so an unchanged count is a
		// success.
		failed := len(s.failed)
		s.startVM(StartStep{Name: profileKind, profile: profileKind})
		if len(s.failed) == failed {
			s.startKindNode()
		}
	}
}

// startKindNode starts the gt-kind VM's control-plane node (gt-r4cgp0).
func (s *startRun) startKindNode() {
	_, err := s.run(s.ctx, kindNodeStartArgv[0], kindNodeStartArgv[1:]...)
	s.report.add(profileKind, strings.Join(kindNodeStartArgv, " "), err)
	if err != nil {
		s.failed = append(s.failed, fmt.Errorf("%s: %w", strings.Join(kindNodeStartArgv, " "), err))
	}
}

// kindListed reports whether colima lists the gt-kind VM in any status. The
// decoder's error is replaced by a fixed one, because its text quotes a byte of
// the output.
func kindListed(ctx context.Context, run Runner) (bool, error) {
	out, err := run(ctx, kindListArgv[0], kindListArgv[1:]...)
	if err != nil {
		return false, err
	}
	text := strings.TrimSpace(string(out))
	if text == "" {
		return false, errors.New("no output")
	}
	listed := false
	for _, line := range strings.Split(text, "\n") {
		var vm struct {
			Name string `json:"name"`
		}
		if json.Unmarshal([]byte(line), &vm) != nil {
			return false, errors.New("output does not decode")
		}
		listed = listed || vm.Name == profileKind
	}
	return listed, nil
}
