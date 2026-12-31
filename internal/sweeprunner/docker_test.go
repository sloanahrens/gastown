package sweeprunner

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/templates"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// goldenSpec is the fixed Spec testdata/docker-render.golden.json was rendered
// from: gastown at one commit, the limits the design gives a sweep, dind on.
// Every field is a literal so the file never follows the host.
func goldenSpec() Spec {
	return Spec{
		Rig:      "gastown",
		SHA:      "4f2a9c1e8b7d6a5f4e3d2c1b0a9f8e7d6c5b4a39",
		Image:    "gt-polecat:gt-74ix9",
		CPUs:     8,
		MemoryGB: 24,
		Jobs:     4,
		OutDir:   "/Users/ops/gt/.runtime/sweep/out",
		RepoDir:  "/Users/ops/gt/gastown/.repo.git",
		Snapshot: "/Users/ops/gt/.runtime/sweep-repo/gastown.git",
		Dind:     true,
		RunID:    "mvv8asko",
		Context:  "colima-gt-sbx",
	}
}

// renderGolden is a plan as the golden file holds it: one object per step, argv
// quoted exactly.
func renderGolden(t *testing.T, plan Plan) string {
	t.Helper()
	type goldenStep struct {
		Argv     []string `json:"argv"`
		Teardown bool     `json:"teardown,omitempty"`
	}
	steps := make([]goldenStep, len(plan.Steps))
	for i, step := range plan.Steps {
		steps[i] = goldenStep{Argv: step.Argv, Teardown: step.Teardown}
	}
	encoded, err := json.MarshalIndent(steps, "", "  ")
	if err != nil {
		t.Fatalf("marshalling the plan: %v", err)
	}
	return string(encoded) + "\n"
}

// TestDockerRenderGolden renders one fixed Spec and compares it to the checked-in
// file, so any change to a step is a change the reviewer sees.
func TestDockerRenderGolden(t *testing.T) {
	t.Parallel()
	plan, err := Docker{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	got := renderGolden(t, plan)
	golden, err := os.ReadFile(filepath.Join("testdata", "docker-render.golden.json"))
	if err != nil {
		t.Fatalf("reading the golden file: %v\nrendered:\n%s", err, got)
	}
	if got != string(golden) {
		t.Errorf("rendered plan differs from testdata/docker-render.golden.json\ngot:\n%s\nwant:\n%s", got, golden)
	}

	t.Run("without dind", func(t *testing.T) {
		t.Parallel()
		spec := goldenSpec()
		spec.Dind = false
		plain, err := Docker{}.Render(spec)
		if err != nil {
			t.Fatalf("rendering a spec without dind: %v", err)
		}
		if len(plain.Steps) != 2 {
			t.Fatalf("a run without dind rendered %d steps, want the runner and its removal: %v", len(plain.Steps), plain.Steps)
		}
		if _, ok := findStep(plain, "network"); ok {
			t.Error("a run without dind rendered a network step")
		}
		for _, step := range plain.Steps {
			if slices.Contains(step.Argv, templates.SweepDindImage) {
				t.Errorf("a run without dind rendered the sidecar: %v", step.Argv)
			}
			if slices.Contains(step.Argv, "DOCKER_HOST=tcp://"+dindAddress+":"+dindPort) {
				t.Errorf("a run without dind points the runner at an engine it did not start: %v", step.Argv)
			}
		}
	})
}

// TestDockerRunnerSharesTheEngineNetworkNamespace pins the container-backed
// packages' half of the run: internal/testutil finds Docker with `docker info`
// and dials a started Dolt container at 127.0.0.1:<published port>. Two
// containers on a bridge network share no namespace, so the runner joins the
// sidecar's, and the engine listens on that shared loopback (gt-9lmam).
// Mutation: give the runner the run's bridge network instead of
// container:<sidecar> and a published port is not on its 127.0.0.1; drop the
// sidecar's --host and the privileged engine answers whatever the run network
// can reach.
func TestDockerRunnerSharesTheEngineNetworkNamespace(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Docker{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	dind, ok := stepNamed(plan, dindName(spec))
	if !ok {
		t.Fatalf("the plan renders no sidecar step named %q", dindName(spec))
	}
	runner, ok := stepNamed(plan, runnerName(spec))
	if !ok {
		t.Fatalf("the plan renders no runner step named %q", runnerName(spec))
	}

	if got, _ := valueAfter(runner.Argv, "--network"); got != "container:"+dindName(spec) {
		t.Errorf("the runner joins network %q, want container:%s: only a shared namespace puts a test container's published port on 127.0.0.1", got, dindName(spec))
	}
	if got, _ := envValue(runner.Argv, "DOCKER_HOST"); got != "tcp://"+dindAddress+":"+dindPort {
		t.Errorf("the runner's DOCKER_HOST is %q, want the sidecar on the shared loopback tcp://%s:%s", got, dindAddress, dindPort)
	}
	want := "tcp://" + dindAddress + ":" + dindPort
	if got, _ := flagValue(dind.Argv, "--host"); got != want {
		t.Errorf("the sidecar's --host is %q, want %q: the privileged engine answers only the run's own loopback", got, want)
	}

	// The sidecar has to exist before its network namespace can be joined.
	dindAt, runnerAt := -1, -1
	for i, step := range plan.Steps {
		if name, ok := valueAfter(step.Argv, "--name"); ok {
			switch name {
			case dindName(spec):
				dindAt = i
			case runnerName(spec):
				runnerAt = i
			}
		}
	}
	if dindAt < 0 || runnerAt < 0 {
		t.Fatalf("the plan's sidecar and runner steps are at %d and %d, want both", dindAt, runnerAt)
	}
	if dindAt > runnerAt {
		t.Errorf("the runner step (%d) comes before the sidecar step (%d), so --network container:%s names a container that does not exist", runnerAt, dindAt, dindName(spec))
	}
}

// flagValue returns the value a step writes as flag=value.
func flagValue(argv []string, flag string) (string, bool) {
	for _, arg := range argv {
		if value, found := strings.CutPrefix(arg, flag+"="); found {
			return value, true
		}
	}
	return "", false
}

// TestDockerRenderPassesTheTiersItWasGiven keeps the run spec whole: the runner
// tests the tiers the Spec names, in the Spec's order, as many at a time as it
// names.
func TestDockerRenderPassesTheTiersItWasGiven(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	spec.Tiers = []string{"race", "integration"}
	spec.Jobs = 6
	plan, err := Docker{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering a spec with named tiers: %v", err)
	}
	runner, ok := stepNamed(plan, runnerName(spec))
	if !ok {
		t.Fatalf("the plan renders no step named %q: %v", runnerName(spec), plan.Steps)
	}
	if got, _ := envValue(runner.Argv, EnvTiers); got != "race,integration" {
		t.Errorf("%s = %q, want the tiers in the Spec's order", EnvTiers, got)
	}
	if got, _ := envValue(runner.Argv, EnvJobs); got != "6" {
		t.Errorf("%s = %q, want the job count the Spec names", EnvJobs, got)
	}
}

// TestSpecBudgetTier: a Spec naming the budget tier is valid (gt-lomzfp).
func TestSpecBudgetTier(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	spec.Tiers = []string{tiersweep.TierBudget}
	if err := spec.Validate(); err != nil {
		t.Errorf("Validate refused a Spec naming the budget tier: %v", err)
	}
}

// TestDockerRunnerSetsDoltInitConcurrency pins the Docker backend's runner
// environment to the same test-Dolt init pool as the Kubernetes one:
// GT_TEST_DOLT_INIT_CONCURRENCY=8, the scheduler town slot count the Makefile's
// test-integration targets pass, set exactly once.
func TestDockerRunnerSetsDoltInitConcurrency(t *testing.T) {
	t.Parallel()
	const (
		envName = "GT_TEST_DOLT_INIT_CONCURRENCY"
		want    = "8"
	)
	var values []string
	for _, arg := range runnerArgv(goldenSpec()) {
		if value, found := strings.CutPrefix(arg, envName+"="); found {
			values = append(values, value)
		}
	}
	if len(values) != 1 || values[0] != want {
		t.Errorf("runner argv sets %s on %d entries, want exactly one entry with value %q", envName, len(values), want)
	}
}

// TestDockerRenderNeverMountsTheSocketAndOnlyDindIsPrivileged holds the isolation
// the design promises: the run reads the repo read-only, writes /out, publishes
// nothing, and has no Docker of its own except the sidecar it starts.
func TestDockerRenderNeverMountsTheSocketAndOnlyDindIsPrivileged(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Docker{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	privileged := 0
	for _, step := range plan.Steps {
		for i, arg := range step.Argv {
			if strings.Contains(arg, "docker.sock") {
				t.Errorf("step %v mounts the host's Docker socket at %q", step.Argv, arg)
			}
			switch arg {
			case "-p", "--publish", "-P", "--publish-all":
				t.Errorf("step %v publishes a port with %s", step.Argv, arg)
			case "--network":
				if i+1 < len(step.Argv) && step.Argv[i+1] == "host" {
					t.Errorf("step %v joins the host's network", step.Argv)
				}
			}
			if strings.HasPrefix(arg, "--publish=") || arg == "--network=host" {
				t.Errorf("step %v weakens the run's isolation with %q", step.Argv, arg)
			}
			if arg == "--privileged" {
				privileged++
				if !slices.Contains(step.Argv, templates.SweepDindImage) {
					t.Errorf("step %v is privileged but does not start the sidecar", step.Argv)
				}
			}
		}
	}
	if privileged != 1 {
		t.Errorf("rendered %d privileged steps, want the one sidecar", privileged)
	}

	mounts := map[string]string{}
	for _, step := range plan.Steps {
		for i, arg := range step.Argv {
			if arg == "--volume" && i+1 < len(step.Argv) {
				host, container, _ := strings.Cut(step.Argv[i+1], ":")
				mounts[container] = host
			}
		}
		if !step.Teardown && step.Argv[3] == "network" && !slices.Contains(step.Argv, "--internal") {
			t.Errorf("the network step %v is not internal, so the run reaches a host network", step.Argv)
		}
	}
	if !strings.HasSuffix(mounts[RepoMount+":ro"], spec.RepoDir) {
		t.Errorf("mount at %s = %q, want the repo %q read-only", RepoMount, mounts[RepoMount+":ro"], spec.RepoDir)
	}
	if _, readOnly := mounts[OutputDir+":ro"]; readOnly {
		t.Errorf("the output mount %q is read-only; the run writes result.json there", mounts[OutputDir+":ro"])
	}
	if got := mounts[OutputDir]; got != spec.OutDir {
		t.Errorf("mount at %s = %q, want the output directory %q", OutputDir, got, spec.OutDir)
	}
}

// specRow is one Spec a backend must refuse: the row's name, the field the
// error names, and the change that makes it invalid.
type specRow struct {
	name  string
	field string
	set   func(*Spec)
}

// invalidSpecRows are the Specs every backend refuses, held in one table so a
// row added for one backend is held to the other (gt-7zy61).
var invalidSpecRows = []specRow{
	{"rig escapes its directory", "rig", func(s *Spec) { s.Rig = "../x" }},
	{"rig is empty", "rig", func(s *Spec) { s.Rig = "" }},
	{"rig is dot-dot", "rig", func(s *Spec) { s.Rig = ".." }},
	{"rig holds a backslash", "rig", func(s *Spec) { s.Rig = `gas\town` }},
	{"rig reads as a flag", "rig", func(s *Spec) { s.Rig = "-x" }},
	{"sha is short", "sha", func(s *Spec) { s.SHA = "4f2a9c1e" }},
	{"sha is not hex", "sha", func(s *Spec) { s.SHA = strings.Repeat("z", 40) }},
	{"cpus is 0", "cpus", func(s *Spec) { s.CPUs = 0 }},
	{"cpus is 17", "cpus", func(s *Spec) { s.CPUs = 17 }},
	{"memory is 1", "memoryGB", func(s *Spec) { s.MemoryGB = 1 }},
	{"memory is 49", "memoryGB", func(s *Spec) { s.MemoryGB = 49 }},
	{"jobs is 0", "jobs", func(s *Spec) { s.Jobs = 0 }},
	{"jobs is 17", "jobs", func(s *Spec) { s.Jobs = 17 }},
	{"image is empty", "image", func(s *Spec) { s.Image = "" }},
	{"image reads as a flag", "image", func(s *Spec) { s.Image = "--rm" }},
	{"image holds a space", "image", func(s *Spec) { s.Image = "gt-polecat gt-74ix9" }},
	{"image holds a control character", "image", func(s *Spec) { s.Image = "gt-polecat:\n74ix9" }},
	{"tier is not one the sweep offers", "tiers", func(s *Spec) { s.Tiers = []string{"weekly"} }},
	{"tier appears twice", "tiers", func(s *Spec) { s.Tiers = []string{"integration", "integration"} }},
	{"out dir is relative", "outDir", func(s *Spec) { s.OutDir = "out" }},
	{"out dir holds a control character", "outDir", func(s *Spec) { s.OutDir = "/Users/ops/gt\n/out" }},
	{"repo dir holds a colon", "repoDir", func(s *Spec) { s.RepoDir = "/Users/ops/gt:stale/.repo.git" }},
	{"snapshot is relative", "snapshot", func(s *Spec) { s.Snapshot = "sweep-repo/gastown.git" }},
	{"snapshot holds a colon", "snapshot", func(s *Spec) { s.Snapshot = "/Users/ops/gt:x/sweep-repo/gastown.git" }},
	{"context is empty", "context", func(s *Spec) { s.Context = "" }},
	{"context holds a colon", "context", func(s *Spec) { s.Context = "colima:gt-sbx" }},
	{"run id is empty", "runID", func(s *Spec) { s.RunID = "" }},
	{"run id is empty without dind", "runID", func(s *Spec) { s.Dind, s.RunID = false, "" }},
	{"run id escapes its segment", "runID", func(s *Spec) { s.RunID = "a/b" }},
}

// TestSpecValidation refuses each bad field with an error that names it, through
// both Validate and the render a caller reaches first.
func TestSpecValidation(t *testing.T) {
	t.Parallel()
	for _, row := range invalidSpecRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			spec := goldenSpec()
			row.set(&spec)
			err := spec.Validate()
			if err == nil {
				t.Fatalf("Validate accepted %+v", spec)
			}
			var fieldErr *FieldError
			if !errors.As(err, &fieldErr) {
				t.Fatalf("Validate error %v is not a *FieldError", err)
			}
			if fieldErr.Field != row.field {
				t.Errorf("refused field %q, want %q (%v)", fieldErr.Field, row.field, err)
			}
			if !strings.Contains(err.Error(), "spec."+row.field) {
				t.Errorf("error %q does not name spec.%s", err, row.field)
			}
			if _, err := (Docker{}).Render(spec); err == nil {
				t.Errorf("Render accepted the spec Validate refuses: %+v", spec)
			}
		})
	}
}

// TestDockerRenderTeardownRemovesEveryObjectItMade keeps the plan's cleanup
// complete and flagged, so a caller that stops at the first failure still runs
// it and no container, volume or network outlives the run.
func TestDockerRenderTeardownRemovesEveryObjectItMade(t *testing.T) {
	t.Parallel()
	plan, err := Docker{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	made, removed := map[string]bool{}, map[string]bool{}
	seenTeardown := false
	for _, step := range plan.Steps {
		if !step.Teardown && seenTeardown {
			t.Fatalf("step %v runs after the teardown began", step.Argv)
		}
		seenTeardown = seenTeardown || step.Teardown
		object := step.Argv[len(step.Argv)-1]
		switch {
		case step.Teardown:
			removed[object] = true
		case step.Argv[3] == "network" || step.Argv[3] == "volume":
			made[step.Argv[len(step.Argv)-1]] = true
		default:
			if name, ok := valueAfter(step.Argv, "--name"); ok {
				made[name] = true
			}
		}
	}
	if len(removed) == 0 {
		t.Fatal("the plan renders no teardown, so a run leaves its network, volume and containers behind")
	}
	for object := range made {
		if !removed[object] {
			t.Errorf("%s is made and never removed", object)
		}
	}
	for object := range removed {
		if !made[object] {
			t.Errorf("%s is removed but no step makes it", object)
		}
	}
}

// TestDockerRenderGivesEachRunItsOwnObjects is the single-run invariant: every
// object a run makes is named for that run, so a rerun of one rig and sha neither
// inherits the first run's engine state nor has its objects removed by the other
// run's teardown (gt-74ix9).
func TestDockerRenderGivesEachRunItsOwnObjects(t *testing.T) {
	t.Parallel()
	first, second := goldenSpec(), goldenSpec()
	second.RunID = "mvv8askp"
	made := func(spec Spec) []string {
		plan, err := Docker{}.Render(spec)
		if err != nil {
			t.Fatalf("rendering the run %q: %v", spec.RunID, err)
		}
		var names []string
		for _, step := range plan.Steps {
			if step.Teardown {
				continue
			}
			if name, ok := valueAfter(step.Argv, "--name"); ok {
				names = append(names, name)
			} else if step.Argv[3] == "network" || step.Argv[3] == "volume" {
				names = append(names, step.Argv[len(step.Argv)-1])
			}
		}
		return names
	}
	firstNames, secondNames := made(first), made(second)
	if len(firstNames) != 4 {
		t.Fatalf("a dind run makes %d named objects, want the network, the volume, the sidecar and the runner: %v", len(firstNames), firstNames)
	}
	for i, name := range firstNames {
		if name == secondNames[i] {
			t.Errorf("two runs of %s make the same object %q", first.SHA[:8], name)
		}
		if !strings.Contains(name, first.RunID) {
			t.Errorf("object %q does not carry the run id %q", name, first.RunID)
		}
	}
}

// TestDockerRenderTeardownRunsAfterAFailedStart is the caller contract: the
// runner step fails, and the run still removes every object the steps before it
// made, each one named for this run alone (gt-74ix9).
func TestDockerRenderTeardownRunsAfterAFailedStart(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	plan, err := Docker{}.Render(spec)
	if err != nil {
		t.Fatalf("rendering the golden spec: %v", err)
	}
	// Run the start steps as a caller does, up to and including the runner step
	// that fails.
	made := map[string]bool{}
	for _, step := range plan.Steps {
		if step.Teardown {
			break
		}
		if name, ok := valueAfter(step.Argv, "--name"); ok {
			made[name] = true
			if name == runnerName(spec) {
				break
			}
			continue
		}
		if step.Argv[3] == "network" || step.Argv[3] == "volume" {
			made[step.Argv[len(step.Argv)-1]] = true
		}
	}
	if len(made) < 3 {
		t.Fatalf("the run failed after making %d objects, want the network, the volume and the sidecar or the runner: %v", len(made), made)
	}
	teardown := plan.Teardown()
	if len(teardown) != 4 {
		t.Fatalf("the plan renders %d teardown steps, want one per object a dind run makes: %v", len(teardown), teardown)
	}
	removed := map[string]bool{}
	for _, step := range teardown {
		name := step.Argv[len(step.Argv)-1]
		removed[name] = true
		if !strings.Contains(name, spec.RunID) {
			t.Errorf("teardown step %v names %q, which a concurrent run of this rig and sha could own", step.Argv, name)
		}
	}
	for name := range made {
		if !removed[name] {
			t.Errorf("%s was made before the runner step failed and is never removed", name)
		}
	}
}

// TestTiersOrDefaultIsTheSweepsOwnDefault holds a run naming no tier to the tiers
// a tier-sweep command line naming none runs, so the two lists cannot drift and a
// run through the runner tests what a host sweep tests (gt-74ix9).
func TestTiersOrDefaultIsTheSweepsOwnDefault(t *testing.T) {
	t.Parallel()
	var host tiersweep.Host
	host.Env = func(string) string { return "" }
	host.MkdirTemp = func(string, string) (string, error) { return "/tmp/tier-sweep.test", nil }
	host.MkdirAll = func(string, fs.FileMode) error { return nil }
	opts, err := tiersweep.ParseOptions(nil, host)
	if err != nil {
		t.Fatalf("resolving the sweep's default tiers: %v", err)
	}
	got := Spec{}.TiersOrDefault()
	if !slices.Equal(got, opts.Tiers) {
		t.Errorf("a Spec naming no tier runs %q, but a tier-sweep command line naming none runs %q", got, opts.Tiers)
	}
}

// findStep returns the first step whose verb is verb.
func findStep(plan Plan, verb string) (Step, bool) {
	for _, step := range plan.Steps {
		if len(step.Argv) > 3 && step.Argv[3] == verb {
			return step, true
		}
	}
	return Step{}, false
}

// stepNamed returns the step whose --name is name.
func stepNamed(plan Plan, name string) (Step, bool) {
	for _, step := range plan.Steps {
		if got, ok := valueAfter(step.Argv, "--name"); ok && got == name {
			return step, true
		}
	}
	return Step{}, false
}

// envValue returns the value a step sets for env.
func envValue(argv []string, env string) (string, bool) {
	for _, arg := range argv {
		if value, found := strings.CutPrefix(arg, env+"="); found {
			return value, true
		}
	}
	return "", false
}

// valueAfter returns the argument following flag.
func valueAfter(argv []string, flag string) (string, bool) {
	for i, arg := range argv {
		if arg == flag && i+1 < len(argv) {
			return argv[i+1], true
		}
	}
	return "", false
}

// The runner container is started with the command RunnerArgv names after the
// image: the image's own default is bash, which exits at once with no terminal.
// It starts under an init, so the orphans the tests kill are reaped, and as root,
// so the sweep's first processes are root's while the sweep itself runs as the
// unprivileged user. Dropping the command, the init or the user turns this red,
// as it does the golden.
func TestDockerRunnerStartsUnderAnInitAsRootAndDropsToThePolecatUser(t *testing.T) {
	t.Parallel()
	argv := runnerArgv(goldenSpec())

	image := slices.Index(argv, goldenSpec().Image)
	if image < 0 || !slices.Equal(argv[image+1:], RunnerArgv()) {
		t.Fatalf("runner argv %q does not end with the image then %q", argv, RunnerArgv())
	}
	if !slices.Contains(argv[:image], "--init") {
		t.Errorf("runner argv %q has no --init before the image: killed grandchildren would stay zombies", argv)
	}
	if user := slices.Index(argv[:image], "--user"); user < 0 || argv[user+1] != "0:0" {
		t.Errorf("runner argv %q does not start the container as root", argv)
	}
}

// RunnerArgv runs the sweep-run binary as uid and gid 10001 with no supplementary
// groups, through setpriv, with a writable HOME. The observable contract is
// checked, not the flag order.
func TestRunnerArgvDropsToThePolecatUser(t *testing.T) {
	t.Parallel()
	argv := RunnerArgv()

	if argv[0] != "setpriv" {
		t.Errorf("RunnerArgv() = %q, want it to start with setpriv", argv)
	}
	for _, flag := range []string{"--reuid", "--regid"} {
		if i := slices.Index(argv, flag); i < 0 || argv[i+1] != "10001" {
			t.Errorf("RunnerArgv() = %q, want %s 10001", argv, flag)
		}
	}
	if !slices.Contains(argv, "--clear-groups") {
		t.Errorf("RunnerArgv() = %q keeps the caller's supplementary groups", argv)
	}
	if !slices.Contains(argv, "HOME=/tmp") {
		t.Errorf("RunnerArgv() = %q sets no writable HOME", argv)
	}
	if argv[len(argv)-1] != RunnerCommand {
		t.Errorf("RunnerArgv() = %q does not end with %s", argv, RunnerCommand)
	}
}

// The sweep sidecar runs SweepDindImage, followed by dockerd as its command (gt-2u79h).
func TestDockerSidecarUsesTheSweepDindPinAndNamesDockerd(t *testing.T) {
	t.Parallel()
	if !sweepDindPinShape.MatchString(templates.SweepDindImage) {
		t.Fatalf("SweepDindImage = %q, want a reference pinned by a lowercase 64 hex digit digest", templates.SweepDindImage)
	}
	plan, err := Docker{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering: %v", err)
	}
	for _, step := range plan.Steps {
		i := slices.Index(step.Argv, templates.SweepDindImage)
		if i < 0 || !slices.Contains(step.Argv, "--privileged") {
			continue
		}
		if i+1 >= len(step.Argv) || step.Argv[i+1] != "dockerd" {
			t.Errorf("sidecar argv %q: the image is not followed by dockerd", step.Argv)
		}
		return
	}
	t.Error("no step starts the sweep dind image")
}

// sweepDindPinShape is a repository pinned by a sha256 digest in lowercase hex.
var sweepDindPinShape = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)

// The run's volume is a copy of the seed before the sidecar starts: the sidecar
// is on an internal network and cannot pull the images the tests start. The copy
// reads the seed read-only, has no network, and runs before the sidecar. Dropping
// the copy turns this red, as it does the golden.
func TestDockerRunCopiesTheSeedBeforeTheSidecarStarts(t *testing.T) {
	t.Parallel()
	plan, err := Docker{}.Render(goldenSpec())
	if err != nil {
		t.Fatalf("rendering: %v", err)
	}
	copyAt, sidecarAt := -1, -1
	for i, step := range plan.Steps {
		joined := strings.Join(step.Argv, " ")
		if strings.Contains(joined, "--entrypoint sh") && strings.Contains(joined, SeedVolume) {
			copyAt = i
			for _, want := range []string{"--network none", "--volume " + SeedVolume + ":/seed:ro", "cp -a /seed/. /var/lib/docker/", "is empty: run sweep-seed"} {
				if !strings.Contains(joined, want) {
					t.Errorf("copy step %q lacks %q", joined, want)
				}
			}
		}
		if slices.Contains(step.Argv, "dockerd") {
			sidecarAt = i
		}
	}
	if copyAt < 0 || sidecarAt < 0 || copyAt > sidecarAt {
		t.Errorf("copy step at %d, sidecar at %d: the seed must be copied before the sidecar starts", copyAt, sidecarAt)
	}
	for _, step := range plan.Teardown() {
		if slices.Contains(step.Argv, SeedVolume) {
			t.Errorf("teardown step %q removes the seed volume", step.Argv)
		}
	}
}

// The one-time seed: a temporary engine on the seed volume pulls each image, is
// stopped so its state is whole, and is removed; the volume stays.
func TestRenderSeedPullsEachImageAndKeepsTheVolume(t *testing.T) {
	t.Parallel()
	plan, err := Docker{}.RenderSeed(SeedSpec{Context: "ctx", Images: []string{"a/b:1", "c/d:2"}})
	if err != nil {
		t.Fatalf("RenderSeed: %v", err)
	}
	var lines []string
	for _, step := range plan.Steps {
		lines = append(lines, strings.Join(step.Argv, " "))
	}
	text := strings.Join(lines, "\n")
	for _, want := range []string{
		"docker --context ctx volume create " + SeedVolume,
		"docker --context ctx exec gt-sweep-seed docker pull a/b:1",
		"docker --context ctx exec gt-sweep-seed docker pull c/d:2",
		"docker --context ctx stop -t 30 gt-sweep-seed",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("seed plan lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "--internal") || strings.Contains(text, "--network") {
		t.Errorf("the seed engine must be on the default network to pull:\n%s", text)
	}
	if td := plan.Teardown(); len(td) != 1 || !slices.Contains(td[0].Argv, "rm") || slices.Contains(td[0].Argv, SeedVolume) {
		t.Errorf("seed teardown = %v, want only the temporary container removed", td)
	}
}

// A seed run docker would read as something else is refused before any step.
func TestRenderSeedRefusesWhatDockerWouldMisread(t *testing.T) {
	t.Parallel()
	for name, seed := range map[string]SeedSpec{
		"no context":      {Images: []string{"a/b:1"}},
		"flag context":    {Context: "--rm", Images: []string{"a/b:1"}},
		"control context": {Context: "c\n", Images: []string{"a/b:1"}},
		"no images":       {Context: "c"},
		"flag image":      {Context: "c", Images: []string{"--privileged"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := (Docker{}).RenderSeed(seed); err == nil {
				t.Error("RenderSeed accepted it")
			}
		})
	}
}

// The runner turns the testcontainers reaper off: the reaper is an image the
// sidecar's engine cannot pull, and the sidecar's teardown removes what the tests
// started. Without it the Dolt-backed packages fail on the reaper's image.
func TestDockerRunnerDisablesTheTestcontainersReaper(t *testing.T) {
	t.Parallel()
	argv := runnerArgv(goldenSpec())
	if !slices.Contains(argv, "TESTCONTAINERS_RYUK_DISABLED=true") {
		t.Errorf("runner argv %q does not disable the reaper", argv)
	}
}

// Every container name a run makes starts with ContainerPrefix, which sweep-seed
// uses to see a running sweep.
func TestRunContainerNamesStartWithThePrefix(t *testing.T) {
	t.Parallel()
	spec := goldenSpec()
	for _, name := range []string{runnerName(spec), dindName(spec)} {
		if !strings.HasPrefix(name, ContainerPrefix) {
			t.Errorf("container name %q does not start with %q", name, ContainerPrefix)
		}
	}
}
