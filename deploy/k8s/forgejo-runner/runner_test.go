package forgejorunner

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// updatingGoldens reports whether -update was passed. The flag is registered in
// TestMain, so no test can change it while another reads it: a run without it
// compares the goldens, so a change to the rendered output fails loudly (gt-67qco).
func updatingGoldens() bool {
	f := flag.Lookup("update")
	return f != nil && f.Value.String() == "true"
}

// goldenValues is the configuration the goldens record.
func goldenValues() Values {
	return Values{
		Labels: []string{
			"docker-cli:docker://data.forgejo.org/oci/docker:28.5-cli",
			"node:docker://data.forgejo.org/oci/node:20.19",
			"ci-base:docker://ci-base:latest",
		},
		ForgejoHostIP: "192.168.5.2",
	}
}

func mustBuild(t *testing.T, v Values) Manifests {
	t.Helper()
	m, err := Build(v)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return m
}

// goldenReporter is the part of testing.T compareGolden reports through, so a
// test can drive the function the golden tests use and observe the failure it
// produces (gt-4zt32).
type goldenReporter interface {
	Helper()
	Error(args ...any)
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
}

// compareGolden compares got with the golden file dir/file, or rewrites it when
// -update is set. The directory is a parameter so a test can drive this function
// against a file it owns instead of rewriting testdata (gt-4zt32).
func compareGolden(t goldenReporter, dir, file string, got []byte) {
	t.Helper()
	path := filepath.Join(dir, file)
	if updatingGoldens() {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	if msg := goldenMismatch(path, got, want); msg != "" {
		t.Error(msg)
	}
}

// goldenMismatch returns the message a golden comparison reports, or "" when got
// is exactly want.
func goldenMismatch(path string, got, want []byte) string {
	if bytes.Equal(got, want) {
		return ""
	}
	return fmt.Sprintf("%s does not match the renderer; re-run with -update if the change is intended\n--- %s\n%s--- renderer\n%s", path, path, want, got)
}

// allContainers is the pod's native sidecars followed by its regular containers,
// so a check over every container reaches the engine as well as the runner.
func allContainers(pod PodSpec) []Container {
	return append(slices.Clone(pod.InitContainers), pod.Containers...)
}

func containerNamed(t *testing.T, pod PodSpec, name string) Container {
	t.Helper()
	for _, c := range allContainers(pod) {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("the pod has no container %q", name)
	return Container{}
}

func volumeNamed(t *testing.T, volumes []Volume, name string) Volume {
	t.Helper()
	for _, v := range volumes {
		if v.Name == name {
			return v
		}
	}
	t.Fatalf("the pod has no volume %q", name)
	return Volume{}
}

// optionMounts returns the bind mounts a container.options string carries, keyed
// by source. It reads the string the runner hands to the engine, so a mount
// built with the wrong target is reported rather than matched as a prefix.
func optionMounts(t *testing.T, options string) map[string]string {
	t.Helper()
	fields := strings.Fields(options)
	mounts := make(map[string]string)
	for i, field := range fields {
		if field != "-v" {
			continue
		}
		if i+1 >= len(fields) {
			t.Fatalf("container.options %q ends with a -v and no mount", options)
		}
		src, dst, ok := strings.Cut(fields[i+1], ":")
		if !ok {
			t.Fatalf("container.options %q carries %q, which has no destination", options, fields[i+1])
		}
		mounts[src] = dst
	}
	return mounts
}

// configDoc is config.yml as the test reads it back: a shape separate from the
// renderer's, so a renamed or dropped setting fails the read.
type configDoc struct {
	Runner struct {
		File            string            `yaml:"file"`
		Capacity        int               `yaml:"capacity"`
		Envs            map[string]string `yaml:"envs"`
		Timeout         string            `yaml:"timeout"`
		ShutdownTimeout string            `yaml:"shutdown_timeout"`
		Labels          []string          `yaml:"labels"`
	} `yaml:"runner"`
	Container struct {
		Network      string   `yaml:"network"`
		Options      string   `yaml:"options"`
		ValidVolumes []string `yaml:"valid_volumes"`
	} `yaml:"container"`
}

func decodeConfig(t *testing.T, m Manifests) configDoc {
	t.Helper()
	raw := m.ConfigMap.Data[configKey]
	var doc configDoc
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("config.yml is not valid YAML: %v\n%s", err, raw)
	}
	return doc
}

func TestRenderDeploymentGolden(t *testing.T) {
	t.Parallel()
	v := goldenValues()
	m := mustBuild(t, v)
	var buf bytes.Buffer
	if err := YAML(&buf, m.Deployment); err != nil {
		t.Fatalf("YAML: %v", err)
	}
	compareGolden(t, "testdata", "deployment.yaml", buf.Bytes())

	pod := m.Deployment.Spec.Template.Spec
	if pod.PriorityClassName != PriorityClassName {
		t.Errorf("priorityClassName = %q, want %q", pod.PriorityClassName, PriorityClassName)
	}
	if len(pod.HostAliases) != 1 {
		t.Fatalf("the pod has %d host aliases, want one", len(pod.HostAliases))
	}
	alias := pod.HostAliases[0]
	if alias.IP != v.ForgejoHostIP || !slices.Equal(alias.Hostnames, []string{ForgejoHostname}) {
		t.Errorf("hostAlias = %+v, want %s -> %v", alias, v.ForgejoHostIP, []string{ForgejoHostname})
	}
	if len(pod.Containers) != 1 || len(pod.InitContainers) != 1 {
		t.Fatalf("the pod has %d containers and %d init containers, want the runner and the engine as a native sidecar", len(pod.Containers), len(pod.InitContainers))
	}
	runner := containerNamed(t, pod, runnerContainerName)
	dind := containerNamed(t, pod, DindContainerName)
	if want := "data.forgejo.org/forgejo/runner:13.2.0"; runner.Image != want {
		t.Errorf("runner image = %q, want %q", runner.Image, want)
	}
	if !strings.HasSuffix(runner.Image, ":"+Version) {
		t.Errorf("runner image = %q, want it tagged with Version %q", runner.Image, Version)
	}
	if want := "data.forgejo.org/oci/docker:dind"; dind.Image != want {
		t.Errorf("engine image = %q, want %q", dind.Image, want)
	}
	if dind.SecurityContext == nil || !dind.SecurityContext.Privileged {
		t.Errorf("engine securityContext = %+v, want it privileged", dind.SecurityContext)
	}
	if runner.SecurityContext != nil && runner.SecurityContext.Privileged {
		t.Error("the runner container is privileged; the engine is the pod's only privileged container")
	}
}

// TestDindIsANativeSidecar drives the engine's place in the pod. As a native
// sidecar (an init container with restartPolicy Always) the kubelet stops it only
// after the runner has exited, and its startup probe holds the runner back until
// the engine has issued its client certificate. The runner is the only regular
// container.
func TestDindIsANativeSidecar(t *testing.T) {
	t.Parallel()
	pod := mustBuild(t, goldenValues()).Deployment.Spec.Template.Spec

	if len(pod.InitContainers) != 1 || pod.InitContainers[0].Name != DindContainerName {
		t.Fatalf("init containers = %+v, want the engine alone", pod.InitContainers)
	}
	dind := pod.InitContainers[0]
	if dind.RestartPolicy != "Always" {
		t.Errorf("engine restartPolicy = %q, want Always: the kubelet stops a native sidecar only after the regular containers exit", dind.RestartPolicy)
	}
	probe := dind.StartupProbe
	if probe == nil || probe.Exec == nil {
		t.Fatalf("engine startupProbe = %+v, want an exec probe", probe)
	}
	if want := []string{"test", "-f", "/certs/client/cert.pem"}; !slices.Equal(probe.Exec.Command, want) {
		t.Errorf("engine startupProbe command = %q, want %q", probe.Exec.Command, want)
	}
	if probe.PeriodSeconds != 2 || probe.FailureThreshold != 60 {
		t.Errorf("engine startupProbe period %ds and %d failures, want 2s and 60", probe.PeriodSeconds, probe.FailureThreshold)
	}

	if len(pod.Containers) != 1 || pod.Containers[0].Name != runnerContainerName {
		t.Fatalf("containers = %+v, want the runner alone", pod.Containers)
	}
	if rp := pod.Containers[0].RestartPolicy; rp != "" {
		t.Errorf("runner restartPolicy = %q, want none: only a native sidecar carries one", rp)
	}
}

// TestDindKeepsItsRenderedContainer drives the engine's own settings, which the move
// to a native sidecar must leave alone: the image, arguments, environment, shares,
// privilege and mounts are the ones the previous golden recorded.
func TestDindKeepsItsRenderedContainer(t *testing.T) {
	t.Parallel()
	dind := containerNamed(t, mustBuild(t, goldenValues()).Deployment.Spec.Template.Spec, DindContainerName)

	if want := "data.forgejo.org/oci/docker:dind"; dind.Image != want {
		t.Errorf("engine image = %q, want %q", dind.Image, want)
	}
	if want := []string{"--insecure-registry=forgejo:3000"}; !slices.Equal(dind.Args, want) {
		t.Errorf("engine args = %q, want %q", dind.Args, want)
	}
	if want := []EnvVar{{Name: "DOCKER_TLS_CERTDIR", Value: "/certs"}}; !slices.Equal(dind.Env, want) {
		t.Errorf("engine env = %+v, want %+v", dind.Env, want)
	}
	share := ResourceList{CPU: "8", Memory: "12Gi"}
	if want := (ContainerResources{Requests: share, Limits: share}); dind.Resources != want {
		t.Errorf("engine resources = %+v, want %+v", dind.Resources, want)
	}
	if dind.SecurityContext == nil || !dind.SecurityContext.Privileged {
		t.Errorf("engine securityContext = %+v, want it privileged", dind.SecurityContext)
	}
	want := []VolumeMount{
		{Name: "docker-certs", MountPath: "/certs"},
		{Name: "dind-data", MountPath: "/var/lib/docker"},
	}
	if !slices.Equal(dind.VolumeMounts, want) {
		t.Errorf("engine mounts = %+v, want %+v", dind.VolumeMounts, want)
	}
}

// TestGoldenDeploymentIsASidecarPod reads the golden the operator applies and checks
// it carries the native sidecar, so a hand-edit that drops the restartPolicy or the
// probe fails here as well as in the byte comparison of TestRenderDeploymentGolden.
func TestGoldenDeploymentIsASidecarPod(t *testing.T) {
	t.Parallel()
	path := filepath.Join("testdata", "deployment.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var golden Deployment
	if err := yaml.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decoding %s: %v", path, err)
	}
	pod := golden.Spec.Template.Spec
	if len(pod.InitContainers) != 1 || pod.InitContainers[0].Name != DindContainerName {
		t.Fatalf("%s has init containers %+v, want the engine alone", path, pod.InitContainers)
	}
	if got := pod.InitContainers[0]; got.RestartPolicy != "Always" || got.StartupProbe == nil {
		t.Errorf("%s engine = restartPolicy %q, startupProbe %+v; want Always and a startup probe", path, got.RestartPolicy, got.StartupProbe)
	}
	if len(pod.Containers) != 1 || pod.Containers[0].Name != runnerContainerName {
		t.Errorf("%s has containers %+v, want the runner alone", path, pod.Containers)
	}
}

// TestRenderDeploymentRecreates drives the update strategy: Recreate stops the
// old pod before it starts the new one, so a rollout never runs two engines on
// one dind data claim or two runners on one registration file.
func TestRenderDeploymentRecreates(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues())
	if got := m.Deployment.Spec.Strategy.Type; got != Recreate {
		t.Errorf("strategy type = %q, want %q", got, Recreate)
	}

	// The golden is what an operator applies, so it must carry the strategy too.
	path := filepath.Join("testdata", "deployment.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var golden Deployment
	if err := yaml.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decoding %s: %v", path, err)
	}
	if got := golden.Spec.Strategy.Type; got != Recreate {
		t.Errorf("%s sets strategy type %q, want %q", path, got, Recreate)
	}
}

// TestRenderDeploymentTerminationGrace drives the grace period the kubelet gives
// the pod before it sends SIGKILL. Each row reads one object, the rendered
// Deployment or the golden, not a struct field, so a builder that drops the
// setting, or a golden that loses it, fails here.
func TestRenderDeploymentTerminationGrace(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues())
	var buf bytes.Buffer
	if err := YAML(&buf, m.Deployment); err != nil {
		t.Fatalf("YAML: %v", err)
	}
	var rendered map[string]any
	if err := yaml.Unmarshal(buf.Bytes(), &rendered); err != nil {
		t.Fatalf("decoding the rendered Deployment: %v", err)
	}

	path := filepath.Join("testdata", "deployment.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var golden map[string]any
	if err := yaml.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decoding %s: %v", path, err)
	}

	tests := []struct {
		name string
		doc  map[string]any
	}{
		{name: "rendered Deployment", doc: rendered},
		{name: "golden", doc: golden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := renderedPodSpec(t, tc.doc)["terminationGracePeriodSeconds"]; got != 660 {
				t.Errorf("%s terminationGracePeriodSeconds = %v (%T), want 660", tc.name, got, got)
			}
		})
	}
}

// shutdownBeforeGrace reports whether the runner's shutdown wait ends strictly
// before the kubelet's grace period does. An equal pair is refused: the SIGKILL
// would land as the wait ends, so the runner would not exit on its own.
func shutdownBeforeGrace(shutdown, grace time.Duration) bool {
	return shutdown < grace
}

// TestRenderConfigShutdownTimeout drives the runner's shutdown wait and the job
// timeout. The shutdown wait must end before the kubelet's grace period does, so
// the runner exits on its own; the job timeout stays 3h.
func TestRenderConfigShutdownTimeout(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues())
	doc := decodeConfig(t, m)
	if doc.Runner.ShutdownTimeout != "10m" {
		t.Errorf("shutdown_timeout = %q, want %q", doc.Runner.ShutdownTimeout, "10m")
	}
	if doc.Runner.Timeout != "3h" {
		t.Errorf("timeout = %q, want %q: a job may run three hours", doc.Runner.Timeout, "3h")
	}

	shutdown, err := time.ParseDuration(ShutdownTimeout)
	if err != nil {
		t.Fatalf("ShutdownTimeout %q does not parse: %v", ShutdownTimeout, err)
	}
	tests := []struct {
		name     string
		shutdown time.Duration
		grace    time.Duration
		want     bool
	}{
		{name: "shipped constants: the wait ends before the grace", shutdown: shutdown, grace: time.Duration(TerminationGrace) * time.Second, want: true},
		{name: "an equal pair is refused", shutdown: 10 * time.Minute, grace: 10 * time.Minute, want: false},
		{name: "a longer wait is refused", shutdown: 11 * time.Minute, grace: 10 * time.Minute, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := shutdownBeforeGrace(tc.shutdown, tc.grace); got != tc.want {
				t.Errorf("shutdownBeforeGrace(%s, %s) = %t, want %t", tc.shutdown, tc.grace, got, tc.want)
			}
		})
	}
}

// diskPressureTaint is the taint the runner's Deployment must not tolerate
// (gt-gg9hv.59, docs/guides/control-cluster-disk.md).
const diskPressureTaint = "node.kubernetes.io/disk-pressure"

// TestRunnerDoesNotTolerateDiskPressure fails when the runner Deployment
// tolerates node.kubernetes.io/disk-pressure. It reads the rendered object an
// operator applies, not a struct field, so a toleration added to the builder
// later still fails here.
func TestRunnerDoesNotTolerateDiskPressure(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues())
	var buf bytes.Buffer
	if err := YAML(&buf, m.Deployment); err != nil {
		t.Fatalf("YAML: %v", err)
	}
	var rendered map[string]any
	if err := yaml.Unmarshal(buf.Bytes(), &rendered); err != nil {
		t.Fatalf("decoding the rendered Deployment: %v", err)
	}
	if msg := diskPressureToleration(renderedPodSpec(t, rendered)); msg != "" {
		t.Error(msg)
	}
}

// TestDiskPressureTolerationIsReported drives every branch of
// diskPressureToleration: a pod with no tolerations or an unrelated one is
// clean, while a disk-pressure toleration, or a tolerations value that is not a
// list of maps, is reported.
func TestDiskPressureTolerationIsReported(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		podSpec map[string]any
		want    string
	}{
		{name: "no tolerations", podSpec: map[string]any{}},
		{name: "unrelated toleration", podSpec: map[string]any{"tolerations": []any{
			map[string]any{"key": "node.kubernetes.io/not-ready"},
		}}},
		{name: "disk-pressure toleration", podSpec: map[string]any{"tolerations": []any{
			map[string]any{"key": diskPressureTaint},
		}}, want: "the runner tolerates " + diskPressureTaint},
		{name: "disk-pressure after another toleration", podSpec: map[string]any{"tolerations": []any{
			map[string]any{"key": "node.kubernetes.io/not-ready"},
			map[string]any{"key": diskPressureTaint},
		}}, want: "the runner tolerates " + diskPressureTaint},
		{name: "tolerations not a list", podSpec: map[string]any{"tolerations": map[string]any{"key": diskPressureTaint}}, want: "want a list"},
		{name: "toleration not a map", podSpec: map[string]any{"tolerations": []any{diskPressureTaint}}, want: "want a map"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := diskPressureToleration(tc.podSpec)
			if tc.want == "" {
				if got != "" {
					t.Errorf("diskPressureToleration = %q, want no message", got)
				}
				return
			}
			if !strings.Contains(got, tc.want) {
				t.Errorf("diskPressureToleration = %q, want it to contain %q", got, tc.want)
			}
		})
	}
}

// diskPressureToleration returns a message when a rendered pod spec tolerates
// diskPressureTaint, or when its tolerations are not shaped as a list of maps.
// "" means the runner stays out of the taint.
func diskPressureToleration(podSpec map[string]any) string {
	raw, has := podSpec["tolerations"]
	if !has {
		return ""
	}
	tols, ok := raw.([]any)
	if !ok {
		return fmt.Sprintf("rendered tolerations = %v (%T), want a list", raw, raw)
	}
	for _, entry := range tols {
		tol, ok := entry.(map[string]any)
		if !ok {
			return fmt.Sprintf("rendered toleration = %v (%T), want a map", entry, entry)
		}
		if tol["key"] == diskPressureTaint {
			return fmt.Sprintf("the runner tolerates %s (%v); it must stay Pending under disk pressure", diskPressureTaint, tol)
		}
	}
	return ""
}

// renderedPodSpec walks a decoded Deployment to its pod template spec and fails
// the test when a step is missing or is not a map.
func renderedPodSpec(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	cur := doc
	for _, k := range []string{"spec", "template", "spec"} {
		next, ok := cur[k].(map[string]any)
		if !ok {
			t.Fatalf("rendered Deployment has no map at %q", k)
		}
		cur = next
	}
	return cur
}

func TestRenderConfigMapGolden(t *testing.T) {
	t.Parallel()
	v := goldenValues()
	m := mustBuild(t, v)
	compareGolden(t, "testdata", "config.yaml", []byte(m.ConfigMap.Data[configKey]))

	if want := Name + "-config"; m.ConfigMap.Metadata.Name != want {
		t.Errorf("ConfigMap name = %q, want %q", m.ConfigMap.Metadata.Name, want)
	}
	doc := decodeConfig(t, m)
	if doc.Runner.Capacity != DefaultCapacity {
		t.Errorf("capacity = %d, want the default %d", doc.Runner.Capacity, DefaultCapacity)
	}
	if !slices.Equal(doc.Runner.Labels, v.Labels) {
		t.Errorf("labels = %q, want the Values' %q", doc.Runner.Labels, v.Labels)
	}
	if doc.Runner.Timeout != RunnerTimeout {
		t.Errorf("timeout = %q, want %q", doc.Runner.Timeout, RunnerTimeout)
	}
	if doc.Runner.ShutdownTimeout != ShutdownTimeout {
		t.Errorf("shutdown_timeout = %q, want %q", doc.Runner.ShutdownTimeout, ShutdownTimeout)
	}
	if doc.Container.Network != containerNetwork {
		t.Errorf("container.network = %q, want %q", doc.Container.Network, containerNetwork)
	}

	t.Run("capacity and labels come from Values", func(t *testing.T) {
		t.Parallel()
		values := goldenValues()
		values.Capacity = 3
		values.Labels = []string{"gate:docker://example:1"}
		doc := decodeConfig(t, mustBuild(t, values))
		if doc.Runner.Capacity != 3 {
			t.Errorf("capacity = %d, want the Values' 3", doc.Runner.Capacity)
		}
		if !slices.Equal(doc.Runner.Labels, values.Labels) {
			t.Errorf("labels = %q, want %q", doc.Runner.Labels, values.Labels)
		}
	})

	t.Run("options mount the three cache volumes", func(t *testing.T) {
		t.Parallel()
		doc := decodeConfig(t, m)
		for _, mount := range cacheMounts {
			if want := "-v " + mount.volume + ":" + mount.path; !strings.Contains(doc.Container.Options, want) {
				t.Errorf("container.options %q does not mount %q", doc.Container.Options, want)
			}
		}
		if want := "--add-host=" + ForgejoHostname + ":" + v.ForgejoHostIP; !strings.Contains(doc.Container.Options, want) {
			t.Errorf("container.options %q does not carry %q", doc.Container.Options, want)
		}
		if want := []string{gomodCacheVolume, gocacheVolume, npmCacheVolume, certsClientDir}; !slices.Equal(doc.Container.ValidVolumes, want) {
			t.Errorf("valid_volumes = %q, want %q", doc.Container.ValidVolumes, want)
		}
	})
}

// TestDindArgsInsecureRegistry drives the engine argument: a job's image comes
// from Forgejo's package registry, which speaks plain HTTP, so dockerd must be
// told that registry is insecure.
func TestDindArgsInsecureRegistry(t *testing.T) {
	t.Parallel()
	pod := mustBuild(t, goldenValues()).Deployment.Spec.Template.Spec
	dind := containerNamed(t, pod, DindContainerName)
	if want := "--insecure-registry=forgejo:3000"; !slices.Contains(dind.Args, want) {
		t.Errorf("the engine args = %q, want them to carry %q", dind.Args, want)
	}
	// The runner's entrypoint is forgejo-runner, which has no such flag: the
	// argument belongs to the engine alone.
	if args := containerNamed(t, pod, runnerContainerName).Args; len(args) != 0 {
		t.Errorf("the runner args = %q, want none", args)
	}
}

// TestGomodMountsAtGoPath drives the module cache mount: the volume mounts the
// Go path the image owns, not a directory inside it, so the job user can write
// its module cache.
func TestGomodMountsAtGoPath(t *testing.T) {
	t.Parallel()
	doc := decodeConfig(t, mustBuild(t, goldenValues()))
	mounts := optionMounts(t, doc.Container.Options)
	if got, want := mounts[gomodCacheVolume], "/home/ci/go"; got != want {
		t.Errorf("container.options mounts %s at %q, want %q", gomodCacheVolume, got, want)
	}
	for src, dst := range mounts {
		if dst == "/home/ci/go/pkg/mod" || strings.HasPrefix(dst, "/home/ci/go/") {
			t.Errorf("container.options mounts %s at %q, inside the Go path", src, dst)
		}
	}
}

// TestRunnerEnvsReachEngine drives runner.envs: they are how a job step learns
// where the engine listens and which client certificate to present.
func TestRunnerEnvsReachEngine(t *testing.T) {
	t.Parallel()
	doc := decodeConfig(t, mustBuild(t, goldenValues()))
	want := map[string]string{
		"DOCKER_HOST":         "tcp://localhost:2376",
		"DOCKER_TLS_VERIFY":   "1",
		"DOCKER_CERT_PATH":    "/certs/client",
		"GOLANGCI_LINT_CACHE": "/home/ci/go/golangci-lint-cache",
		"CI_CPU_QUOTA":        strconv.Itoa(roundedUpCPUs(t, DefaultDindCPU)),
	}
	for name, value := range want {
		if got := doc.Runner.Envs[name]; got != value {
			t.Errorf("runner.envs %s = %q, want %q", name, got, value)
		}
	}
	if len(doc.Runner.Envs) != len(want) {
		t.Errorf("runner.envs = %q, want exactly %d entries", doc.Runner.Envs, len(want))
	}
}

// TestBuildRendersLintCacheEnv drives the lint cache a job step reads from
// runner.envs: golangci-lint takes its cache directory from GOLANGCI_LINT_CACHE,
// so the variable must reach every job, or the lint runs cold on each gate.
func TestBuildRendersLintCacheEnv(t *testing.T) {
	t.Parallel()
	doc := decodeConfig(t, mustBuild(t, goldenValues()))
	if got, want := doc.Runner.Envs["GOLANGCI_LINT_CACHE"], "/home/ci/go/golangci-lint-cache"; got != want {
		t.Errorf("runner.envs GOLANGCI_LINT_CACHE = %q, want %q", got, want)
	}
}

// TestLintCacheDirIsInsideTheGomodVolume drives where the lint cache lives: a
// directory inside the ci-gomod volume the job user owns, so it survives between
// jobs without a volume of its own. It must not sit under pkg/mod, which the
// module cache owns.
func TestLintCacheDirIsInsideTheGomodVolume(t *testing.T) {
	t.Parallel()
	doc := decodeConfig(t, mustBuild(t, goldenValues()))
	dir := doc.Runner.Envs["GOLANGCI_LINT_CACHE"]
	mount, ok := optionMounts(t, doc.Container.Options)[gomodCacheVolume]
	if !ok {
		t.Fatalf("container.options %q does not mount %s", doc.Container.Options, gomodCacheVolume)
	}
	if !strings.HasPrefix(dir, mount+"/") {
		t.Errorf("GOLANGCI_LINT_CACHE = %q, want a directory under the %s mount %q", dir, gomodCacheVolume, mount)
	}
	if strings.HasPrefix(dir, mount+"/pkg/mod") {
		t.Errorf("GOLANGCI_LINT_CACHE = %q, want it outside pkg/mod", dir)
	}
}

// TestJobOptionsInitAndCerts drives the job container's own settings: an init
// process, the engine's client certificates mounted where DOCKER_CERT_PATH
// points, and that path allowed as a volume.
func TestJobOptionsInitAndCerts(t *testing.T) {
	t.Parallel()
	doc := decodeConfig(t, mustBuild(t, goldenValues()))
	if !slices.Contains(strings.Fields(doc.Container.Options), "--init") {
		t.Errorf("container.options %q does not carry --init", doc.Container.Options)
	}
	if got := optionMounts(t, doc.Container.Options)["/certs/client"]; got != "/certs/client" {
		t.Errorf("container.options mounts /certs/client at %q, want %q", got, "/certs/client")
	}
	if !slices.Contains(doc.Container.ValidVolumes, "/certs/client") {
		t.Errorf("valid_volumes = %q, want it to allow %q", doc.Container.ValidVolumes, "/certs/client")
	}
}

// TestJobOptionsCarryNoTmpfs drives the job container's temp directory: it must
// carry no --tmpfs, so a job's temp files stay on the container's overlay
// filesystem instead of a memory-backed mount a large link step can fill
// (gt-es9zfi).
func TestJobOptionsCarryNoTmpfs(t *testing.T) {
	t.Parallel()
	doc := decodeConfig(t, mustBuild(t, goldenValues()))
	for _, field := range strings.Fields(doc.Container.Options) {
		if field == "--tmpfs" || strings.HasPrefix(field, "--tmpfs=") {
			t.Errorf("container.options %q carries %q, want no tmpfs so the job's /tmp stays on the overlay filesystem", doc.Container.Options, field)
		}
	}
}

// roundedUpCPUs is the whole cores a CPU quantity rounds up to, read independently
// of the renderer: "6500m" is 6.5 cores.
func roundedUpCPUs(t *testing.T, cpu string) int {
	t.Helper()
	cores, millis := strings.CutSuffix(cpu, "m")
	n, err := strconv.ParseFloat(cores, 64)
	if err != nil {
		t.Fatalf("CPU quantity %q does not parse: %v", cpu, err)
	}
	if millis {
		n /= 1000
	}
	return int(math.Ceil(n))
}

// TestRunnerConfigCPUQuota drives runner.envs CI_CPU_QUOTA against the dind limit
// the engine container renders, rounded up.
func TestRunnerConfigCPUQuota(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		dindCPU string
		want    string
	}{
		{name: "whole cores", dindCPU: "4", want: "4"},
		{name: "millicores round up", dindCPU: "6500m", want: "7"},
		{name: "decimal cores round up", dindCPU: "2.5", want: "3"},
		{name: "sub-core share rounds up to one", dindCPU: "500m", want: "1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			v := goldenValues()
			v.DindResources.CPU = tt.dindCPU
			m := mustBuild(t, v)
			got := decodeConfig(t, m).Runner.Envs["CI_CPU_QUOTA"]
			if got != tt.want {
				t.Errorf("runner.envs CI_CPU_QUOTA = %q, want %q", got, tt.want)
			}
			limit := containerNamed(t, m.Deployment.Spec.Template.Spec, DindContainerName).Resources.Limits.CPU
			if want := strconv.Itoa(roundedUpCPUs(t, limit)); got != want {
				t.Errorf("runner.envs CI_CPU_QUOTA = %q, want the dind limit %q rounded up: %q", got, limit, want)
			}
		})
	}
}

// TestWholeCPUsRefusesUnreadableQuantity drives the refusal in wholeCPUs: a
// quantity it cannot read is an error, never a zero quota. Build's validation
// stops such a value first, so this row is the only way the branch is driven.
func TestWholeCPUsRefusesUnreadableQuantity(t *testing.T) {
	t.Parallel()
	for _, cpu := range []string{"ten", "6500mm", ""} {
		if got, err := wholeCPUs(cpu); err == nil {
			t.Errorf("wholeCPUs(%q) = %d, want a refusal", cpu, got)
		}
	}
}

// TestWholeCPUsFitsInt drives fitsInt at the 32-bit int's limit: wholeCPUs
// calls it with math.MaxInt, so a 64-bit build cannot drive the narrow refusal,
// and the helper takes the limit as an argument. The count equal to the limit
// fits; one above it does not.
func TestWholeCPUsFitsInt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		whole *big.Int
		want  bool
	}{
		{name: "the int32 limit fits", whole: big.NewInt(math.MaxInt32), want: true},
		{name: "one above the int32 limit does not fit", whole: new(big.Int).Add(big.NewInt(math.MaxInt32), big.NewInt(1)), want: false},
		{name: "beyond int64 does not fit", whole: new(big.Int).SetUint64(math.MaxUint64), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := fitsInt(tt.whole, math.MaxInt32); got != tt.want {
				t.Errorf("fitsInt(%s, math.MaxInt32) = %t, want %t", tt.whole, got, tt.want)
			}
		})
	}
}

// TestWholeCPUsRefusesIntOverflow: a quantity whose whole cores overflow an int
// is refused by name, saying they do not fit an int.
func TestWholeCPUsRefusesIntOverflow(t *testing.T) {
	t.Parallel()
	const cpu = "99999999999999999999"
	_, err := wholeCPUs(cpu)
	if err == nil {
		t.Fatalf("wholeCPUs(%q) = no error, want a refusal", cpu)
	}
	if !strings.Contains(err.Error(), cpu) {
		t.Errorf("wholeCPUs(%q) error %q does not name the CPU", cpu, err)
	}
	if !strings.Contains(err.Error(), "do not fit an int") {
		t.Errorf("wholeCPUs(%q) error %q does not say the whole cores do not fit an int", cpu, err)
	}
}

// TestRunnerConfigCPUQuotaRefusesOverflow: a CPU cpuRE accepts whose whole cores
// overflow an int is refused by name, never rendered with a wrapped quota.
func TestRunnerConfigCPUQuotaRefusesOverflow(t *testing.T) {
	t.Parallel()
	v := goldenValues()
	v.DindResources.CPU = "99999999999999999999"
	if _, err := Build(v); err == nil || !strings.Contains(err.Error(), v.DindResources.CPU) {
		t.Errorf("Build with a dind CPU of %q = %v, want a refusal naming the CPU", v.DindResources.CPU, err)
	}
}

// TestRunnerConfigCPUQuotaDefault: the default render carries DefaultDindCPU's cores.
func TestRunnerConfigCPUQuotaDefault(t *testing.T) {
	t.Parallel()
	want := strconv.Itoa(roundedUpCPUs(t, DefaultDindCPU))
	if got := decodeConfig(t, mustBuild(t, goldenValues())).Runner.Envs["CI_CPU_QUOTA"]; got != want {
		t.Errorf("default CI_CPU_QUOTA = %q, want %q, the whole cores of DefaultDindCPU %q", got, want, DefaultDindCPU)
	}
}

// goldenRecorder collects the failures compareGolden reports, so a test can
// drive it without failing on the failures it asserts.
type goldenRecorder struct {
	messages []string
}

func (r *goldenRecorder) Helper() {}

func (r *goldenRecorder) Error(args ...any) {
	r.messages = append(r.messages, fmt.Sprint(args...))
}

func (r *goldenRecorder) Errorf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

func (r *goldenRecorder) Fatalf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

// TestGoldenMismatchIsReported drives compareGolden, the comparison the golden
// tests use: a document that matches its golden must pass, and one that differs
// must be reported, so a hand-edited golden or a comparison that stopped
// comparing cannot pass.
func TestGoldenMismatchIsReported(t *testing.T) {
	t.Parallel()
	if updatingGoldens() {
		// -update rewrites the file and returns before comparing, so this mode
		// has no mismatch to report; the golden tests exercise the rewrite.
		return
	}
	dir := t.TempDir()
	const file = "deployment.yaml"
	want := []byte("replicas: 1\n")
	if err := os.WriteFile(filepath.Join(dir, file), want, 0o644); err != nil {
		t.Fatalf("writing the golden: %v", err)
	}

	matched := &goldenRecorder{}
	compareGolden(matched, dir, file, want)
	if len(matched.messages) != 0 {
		t.Fatalf("comparing a document with its own golden reported %q, want no failure", matched.messages)
	}

	path := filepath.Join(dir, file)
	mismatched := &goldenRecorder{}
	compareGolden(mismatched, dir, file, []byte("replicas: 2\n"))
	if len(mismatched.messages) != 1 || !strings.Contains(mismatched.messages[0], path) {
		t.Errorf("a changed document produced %q, want one mismatch naming %s", mismatched.messages, path)
	}
}

func TestRenderClaimsAndLimits(t *testing.T) {
	t.Parallel()
	v := goldenValues()
	m := mustBuild(t, v)

	checkClaimGolden(t, m.DindClaim, "dind-claim.yaml")
	checkClaimGolden(t, m.RunnerClaim, "runner-claim.yaml")

	t.Run("defaults", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			claim PersistentVolumeClaim
			size  string
		}{
			{"engine", m.DindClaim, DefaultDindStorage},
			{"runner data", m.RunnerClaim, DefaultRunnerStorage},
		} {
			if got := tc.claim.Spec.Resources.Requests["storage"]; got != tc.size {
				t.Errorf("the %s claim requests %q, want the default %q", tc.name, got, tc.size)
			}
		}
		pod := m.Deployment.Spec.Template.Spec
		for _, tc := range []struct {
			name string
			got  ResourceList
			want ResourceList
		}{
			{"runner", containerNamed(t, pod, runnerContainerName).Resources.Requests, ResourceList{CPU: DefaultRunnerCPU, Memory: DefaultRunnerMemory}},
			{"engine", containerNamed(t, pod, DindContainerName).Resources.Requests, ResourceList{CPU: DefaultDindCPU, Memory: DefaultDindMemory}},
		} {
			if tc.got != tc.want {
				t.Errorf("the %s container requests %+v, want %+v", tc.name, tc.got, tc.want)
			}
		}
	})

	t.Run("requests equal limits", func(t *testing.T) {
		t.Parallel()
		pod := m.Deployment.Spec.Template.Spec
		for _, c := range allContainers(pod) {
			if c.Resources.Requests != c.Resources.Limits {
				t.Errorf("container %q requests %+v but limits %+v", c.Name, c.Resources.Requests, c.Resources.Limits)
			}
		}
	})

	t.Run("shares and claim sizes come from Values", func(t *testing.T) {
		t.Parallel()
		values := goldenValues()
		values.DindStorage = "80Gi"
		values.RunnerStorage = "2Gi"
		values.RunnerResources = Share{CPU: "2", Memory: "3Gi"}
		values.DindResources = Share{CPU: "8", Memory: "16Gi"}
		m := mustBuild(t, values)
		if got := m.DindClaim.Spec.Resources.Requests["storage"]; got != "80Gi" {
			t.Errorf("the engine claim requests %q, want 80Gi", got)
		}
		if got := m.RunnerClaim.Spec.Resources.Requests["storage"]; got != "2Gi" {
			t.Errorf("the runner data claim requests %q, want 2Gi", got)
		}
		pod := m.Deployment.Spec.Template.Spec
		if got, want := containerNamed(t, pod, runnerContainerName).Resources.Requests, (ResourceList{CPU: "2", Memory: "3Gi"}); got != want {
			t.Errorf("the runner container requests %+v, want %+v", got, want)
		}
		if got, want := containerNamed(t, pod, DindContainerName).Resources.Requests, (ResourceList{CPU: "8", Memory: "16Gi"}); got != want {
			t.Errorf("the engine container requests %+v, want %+v", got, want)
		}
	})

	t.Run("values the deployment cannot start with are refused", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			mutate func(*Values)
			field  string
		}{
			{"no labels", func(v *Values) { v.Labels = nil }, "Values.Labels"},
			{"no Forgejo host IP", func(v *Values) { v.ForgejoHostIP = "" }, "Values.ForgejoHostIP"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				values := goldenValues()
				tc.mutate(&values)
				_, err := Build(values)
				if err == nil {
					t.Fatalf("Build accepted %+v", values)
				}
				if !strings.Contains(err.Error(), tc.field) {
					t.Errorf("error = %q, want it to name %q", err, tc.field)
				}
			})
		}
	})
}

// checkClaimGolden writes claim as YAML and compares it with testdata's file.
func checkClaimGolden(t *testing.T, claim PersistentVolumeClaim, file string) {
	t.Helper()
	var buf bytes.Buffer
	if err := YAML(&buf, claim); err != nil {
		t.Fatalf("YAML(%s): %v", file, err)
	}
	compareGolden(t, "testdata", file, buf.Bytes())
}

// secretWords are names a credential-bearing field is given in a manifest.
var secretWords = []string{"token", "password", "secret", "registration"}

// secretShapes are the forms a credential's value takes in rendered text. A
// value is what leaks; a word only says a manifest talks about credentials.
var secretShapes = []struct {
	name string
	re   *regexp.Regexp
}{
	{"a 40-character hex token", regexp.MustCompile(`\b[0-9a-fA-F]{40}\b`)},
	{"a JWT", regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.`)},
	{"a PEM private key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
	{"a base64 run of 32 characters or more", regexp.MustCompile(`[A-Za-z0-9+/_-]{32,}`)},
}

// scanSecretText reports every credential word and every credential shape in
// text, naming the rule rather than echoing the value: a failure message must
// not print the credential it found.
func scanSecretText(text string) []string {
	var findings []string
	lower := strings.ToLower(text)
	for _, word := range secretWords {
		if strings.Contains(lower, word) {
			findings = append(findings, fmt.Sprintf("the word %q", word))
		}
	}
	for _, shape := range secretShapes {
		if shape.re.MatchString(text) {
			findings = append(findings, shape.name)
		}
	}
	return findings
}

// TestSecretScanFindsCredentials drives the scan: a text holding a registration
// token, a JWT and a private key must be reported, and the text a manifest
// legitimately carries must not.
func TestSecretScanFindsCredentials(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		text     string
		findings []string
	}{
		{
			name: "credentials",
			text: "registration_token: 0123456789abcdef0123456789abcdef01234567\nclient: eyJhbGciOiJIUzI1NiJ9.payload\n" +
				"key: -----BEGIN RSA PRIVATE KEY-----\n",
			findings: []string{
				`the word "registration"`,
				`the word "token"`,
				"a 40-character hex token",
				"a JWT",
				"a PEM private key",
				"a base64 run of 32 characters or more",
			},
		},
		{name: "a manifest's own text", text: "name: forgejo-runner\nimage: data.forgejo.org/forgejo/runner:13.2.0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := scanSecretText(tc.text)
			for _, want := range tc.findings {
				if !slices.Contains(got, want) {
					t.Errorf("the scan reported %q, want it to report %q", got, want)
				}
			}
			if len(tc.findings) == 0 && len(got) != 0 {
				t.Errorf("the scan reported %q for text that carries no credential", got)
			}
		})
	}
}

func TestNoSecretInRender(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues())
	var buf bytes.Buffer
	if err := Render(&buf, m); err != nil {
		t.Fatalf("Render: %v", err)
	}
	text := buf.String()
	if findings := scanSecretText(text); len(findings) != 0 {
		t.Errorf("the rendered manifests carry %s; the registration token never reaches a manifest", strings.Join(findings, ", "))
	}
	if strings.Contains(text, "kind: Secret") {
		t.Error("the stream holds a Secret; the renderer has no secret value to put in one")
	}

	// Every environment variable is one of the four below, so a credential
	// cannot arrive through an env var by default: a new one is a deliberate
	// edit here as well as in the renderer.
	allowedEnv := []string{"DOCKER_HOST", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH", "DOCKER_TLS_CERTDIR"}
	for _, c := range allContainers(m.Deployment.Spec.Template.Spec) {
		for _, env := range c.Env {
			if !slices.Contains(allowedEnv, env.Name) {
				t.Errorf("container %q sets the unvetted environment variable %q", c.Name, env.Name)
			}
		}
	}

	// The registration result is written under the data mount: the only mount
	// the runner can write to, and a claim, so it survives a pod restart and no
	// rendered object carries it.
	pod := m.Deployment.Spec.Template.Spec
	runner := containerNamed(t, pod, runnerContainerName)
	var data *VolumeMount
	for i := range runner.VolumeMounts {
		mount := runner.VolumeMounts[i]
		if mount.MountPath == runnerDataDir {
			data = &runner.VolumeMounts[i]
			continue
		}
		if !mount.ReadOnly {
			t.Errorf("the runner can write to %s; the data mount is its only writable mount", mount.MountPath)
		}
	}
	if data == nil {
		t.Fatalf("the runner mounts nothing at %s", runnerDataDir)
	}
	volume := volumeNamed(t, pod.Volumes, data.Name)
	if volume.PersistentVolumeClaim == nil || volume.PersistentVolumeClaim.ClaimName != Name+"-data" {
		t.Errorf("the data mount is backed by %+v, want the %s-data claim", volume, Name)
	}
}

func TestImagesArePinned(t *testing.T) {
	t.Parallel()
	if Version != "13.2.0" {
		t.Errorf("Version = %q, want the pinned 13.2.0", Version)
	}
	if Image != "data.forgejo.org/forgejo/runner:13.2.0" {
		t.Errorf("Image = %q, want the runner at the pinned version", Image)
	}
	if DindImage != "data.forgejo.org/oci/docker:dind" {
		t.Errorf("DindImage = %q, want the registry's dind tag", DindImage)
	}
	pod := mustBuild(t, goldenValues()).Deployment.Spec.Template.Spec
	if got := containerNamed(t, pod, DindContainerName).Image; got != DindImage {
		t.Errorf("engine image = %q, want %q", got, DindImage)
	}
}

// failingWriter refuses every write, standing in for a full disk or a closed
// pipe at the moment the manifest is written.
type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestRenderReportsAWriteFailure(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues())
	refused := errors.New("the disk is full")
	for _, tc := range []struct {
		name string
		call func(w io.Writer) error
	}{
		{"one document", func(w io.Writer) error { return YAML(w, m.Deployment) }},
		{"the stream", func(w io.Writer) error { return Render(w, m) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.call(failingWriter{err: refused})
			if err == nil {
				t.Fatal("the write was refused, but no error came back")
			}
			for _, want := range []string{"encoding the manifest", refused.Error()} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to name %q", err, want)
				}
			}
			// Close can report the write failure Encode already returned, so the
			// cause is counted: a reader debugging a failed write needs it once.
			if n := strings.Count(err.Error(), refused.Error()); n != 1 {
				t.Errorf("error = %q, names the cause %d times, want once", err, n)
			}
		})
	}
}

func TestRenderEmitsTheFourObjectsInOrder(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues())
	var buf bytes.Buffer
	if err := Render(&buf, m); err != nil {
		t.Fatalf("Render: %v", err)
	}
	docs := bytes.Split(buf.Bytes(), []byte("\n---\n"))
	if len(docs) != 4 {
		t.Fatalf("the stream holds %d documents, want four:\n%s", len(docs), buf.Bytes())
	}
	kinds := []string{
		"kind: PersistentVolumeClaim",
		"kind: PersistentVolumeClaim",
		"kind: ConfigMap",
		"kind: Deployment",
	}
	for i, kind := range kinds {
		if !bytes.Contains(docs[i], []byte(kind)) {
			t.Errorf("document %d does not contain %q", i+1, kind)
		}
	}
}

func TestObjectsDoNotShareLabelMaps(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues())
	m.DindClaim.Metadata.Labels["edited"] = "true"
	for name, labels := range map[string]map[string]string{
		"runner claim": m.RunnerClaim.Metadata.Labels,
		"ConfigMap":    m.ConfigMap.Metadata.Labels,
		"Deployment":   m.Deployment.Metadata.Labels,
		"pod template": m.Deployment.Spec.Template.Metadata.Labels,
	} {
		if _, ok := labels["edited"]; ok {
			t.Errorf("editing the engine claim's labels also edited the %s's", name)
		}
	}
	if _, ok := m.Deployment.Spec.Selector.MatchLabels["edited"]; ok {
		t.Error("editing the engine claim's labels also edited the Deployment's selector")
	}
}

func TestNamespaceDefaultsToForgejo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, given, want string }{
		{"default", "", DefaultNamespace},
		{"stated", "runner-rehearsal", "runner-rehearsal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := goldenValues()
			v.Namespace = tc.given
			m := mustBuild(t, v)
			for _, namespace := range []string{
				m.DindClaim.Metadata.Namespace,
				m.RunnerClaim.Metadata.Namespace,
				m.ConfigMap.Metadata.Namespace,
				m.Deployment.Metadata.Namespace,
			} {
				if namespace != tc.want {
					t.Errorf("namespace = %q, want %q", namespace, tc.want)
				}
			}
		})
	}
}

func TestValuesReachTheManifests(t *testing.T) {
	t.Parallel()
	v := Values{
		Namespace:     "runner-rehearsal",
		Labels:        []string{"gate:docker://gate:1"},
		Capacity:      4,
		ForgejoHostIP: "10.0.0.7",
		DindStorage:   "80Gi",
		RunnerStorage: "2Gi",
	}
	m := mustBuild(t, v)
	if got := m.Deployment.Metadata.Namespace; got != v.Namespace {
		t.Errorf("Deployment namespace = %q, want %q", got, v.Namespace)
	}
	if got := m.DindClaim.Spec.Resources.Requests["storage"]; got != v.DindStorage {
		t.Errorf("engine storage = %q, want %q", got, v.DindStorage)
	}
	if got := m.RunnerClaim.Spec.Resources.Requests["storage"]; got != v.RunnerStorage {
		t.Errorf("runner storage = %q, want %q", got, v.RunnerStorage)
	}
	pod := m.Deployment.Spec.Template.Spec
	if got := pod.HostAliases[0].IP; got != v.ForgejoHostIP {
		t.Errorf("host alias IP = %q, want %q", got, v.ForgejoHostIP)
	}
	doc := decodeConfig(t, m)
	if doc.Runner.Capacity != v.Capacity {
		t.Errorf("capacity = %d, want %d", doc.Runner.Capacity, v.Capacity)
	}
	if !strings.Contains(doc.Container.Options, "--add-host="+ForgejoHostname+":"+v.ForgejoHostIP) {
		t.Errorf("container.options %q does not name the host alias IP %q", doc.Container.Options, v.ForgejoHostIP)
	}
}

func TestBuildRefusesInvalidValues(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*Values)
		want   string
	}{
		{"namespace is not a label", func(v *Values) { v.Namespace = "Runner_Rehearsal" }, "namespace"},
		{"labels are empty", func(v *Values) { v.Labels = nil }, "Values.Labels"},
		{"a label is empty", func(v *Values) { v.Labels = []string{"gate:docker://gate:1", ""} }, "Values.Labels[1]"},
		{"a label has whitespace", func(v *Values) { v.Labels = []string{"gate label"} }, "whitespace"},
		{"a label names no image", func(v *Values) { v.Labels = []string{"gate"} }, "Values.Labels[0]"},
		{"a label name is empty", func(v *Values) { v.Labels = []string{":docker://gate:1"} }, "Values.Labels[0]"},
		{"a label image is empty", func(v *Values) { v.Labels = []string{"gate:docker://"} }, "Values.Labels[0]"},
		{"host IP is empty", func(v *Values) { v.ForgejoHostIP = "" }, "Values.ForgejoHostIP"},
		{"host IP is a name", func(v *Values) { v.ForgejoHostIP = "forgejo.internal" }, "dotted IPv4"},
		{"host IP has whitespace", func(v *Values) { v.ForgejoHostIP = "192.168.5.2 " }, "whitespace"},
		{"host IP octet is over 255", func(v *Values) { v.ForgejoHostIP = "192.168.5.256" }, "dotted IPv4"},
		{"capacity is negative", func(v *Values) { v.Capacity = -1 }, "Values.Capacity"},
		{"runner CPU is not a quantity", func(v *Values) { v.RunnerResources.CPU = "one" }, "Values.RunnerResources.CPU"},
		{"runner CPU is zero", func(v *Values) { v.RunnerResources.CPU = "0" }, "Values.RunnerResources.CPU"},
		{"engine CPU is negative", func(v *Values) { v.DindResources.CPU = "-1" }, "Values.DindResources.CPU"},
		{"engine memory has no suffix", func(v *Values) { v.DindResources.Memory = "12" }, "Values.DindResources.Memory"},
		{"engine storage is not a quantity", func(v *Values) { v.DindStorage = "40GB" }, "engine claim storage"},
		{"engine storage is zero", func(v *Values) { v.DindStorage = "0Gi" }, "engine claim storage"},
		{"runner storage has no suffix", func(v *Values) { v.RunnerStorage = "10" }, "runner data claim storage"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := goldenValues()
			tc.mutate(&v)
			_, err := Build(v)
			if err == nil {
				t.Fatalf("Build accepted %+v", v)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to name %q", err, tc.want)
			}
		})
	}
}

// TestDindCPUShare drives the engine's CPU share: the default matches the
// rendered gate runner engine share, and a Values override still reaches both
// the requests and the limits.
func TestDindCPUShare(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cpu  string
		want string
	}{
		{"default is 8 cores", "", "8"},
		{"override of 6 is kept", "6", "6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			values := goldenValues()
			values.DindResources = Share{CPU: tc.cpu}
			pod := mustBuild(t, values).Deployment.Spec.Template.Spec
			dind := containerNamed(t, pod, DindContainerName)
			if got := dind.Resources.Limits.CPU; got != tc.want {
				t.Errorf("the engine CPU limit = %q, want %q", got, tc.want)
			}
			if got := dind.Resources.Requests.CPU; got != tc.want {
				t.Errorf("the engine CPU request = %q, want %q (requests equal limits)", got, tc.want)
			}
		})
	}
}

// TestContainerResourcesRequests drives the split between a container's limits
// and its optional requests: an empty requests share asks for the limits, a
// requests share is carried with the limits unchanged, and an empty request
// field takes its limit. The last subtest drives both rendered containers, so
// the rendered pod keeps asking for each container's whole share.
func TestContainerResourcesRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		limits       Share
		requests     Share
		wantRequests ResourceList
		wantLimits   ResourceList
	}{
		{
			name:         "empty requests share asks for the limits",
			limits:       Share{CPU: "4", Memory: "8Gi"},
			requests:     Share{},
			wantRequests: ResourceList{CPU: "4", Memory: "8Gi"},
			wantLimits:   ResourceList{CPU: "4", Memory: "8Gi"},
		},
		{
			name:         "requests share is carried with the limits unchanged",
			limits:       Share{CPU: "8", Memory: "12Gi"},
			requests:     Share{CPU: "4", Memory: "8Gi"},
			wantRequests: ResourceList{CPU: "4", Memory: "8Gi"},
			wantLimits:   ResourceList{CPU: "8", Memory: "12Gi"},
		},
		{
			name:         "empty request field takes its limit",
			limits:       Share{CPU: "8", Memory: "12Gi"},
			requests:     Share{CPU: "4"},
			wantRequests: ResourceList{CPU: "4", Memory: "12Gi"},
			wantLimits:   ResourceList{CPU: "8", Memory: "12Gi"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := containerResources(tc.limits, tc.requests)
			if got.Requests != tc.wantRequests {
				t.Errorf("the requests = %+v, want %+v", got.Requests, tc.wantRequests)
			}
			if got.Limits != tc.wantLimits {
				t.Errorf("the limits = %+v, want %+v", got.Limits, tc.wantLimits)
			}
		})
	}
	t.Run("the rendered containers ask for their whole share", func(t *testing.T) {
		t.Parallel()
		pod := mustBuild(t, goldenValues()).Deployment.Spec.Template.Spec
		containers := slices.Concat(pod.InitContainers, pod.Containers)
		if len(containers) == 0 {
			t.Fatal("the rendered pod holds no container, so the check read nothing")
		}
		for _, c := range containers {
			if c.Resources.Requests != c.Resources.Limits {
				t.Errorf("the container %q requests %+v, want its limits %+v", c.Name, c.Resources.Requests, c.Resources.Limits)
			}
		}
	})
}

// TestDindRequestsRender drives the rendered engine sidecar's requests: a set
// Values.DindRequests is what the dind container asks for while its limits stay
// Values.DindResources, an empty one asks for the limits, and the runner
// container keeps asking for its whole share either way.
func TestDindRequestsRender(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		limits       Share
		requests     Share
		wantRequests ResourceList
		wantLimits   ResourceList
	}{
		{
			name:         "requests render with the limits unchanged",
			limits:       Share{CPU: "8", Memory: "12Gi"},
			requests:     Share{CPU: "4", Memory: "8Gi"},
			wantRequests: ResourceList{CPU: "4", Memory: "8Gi"},
			wantLimits:   ResourceList{CPU: "8", Memory: "12Gi"},
		},
		{
			name:         "empty requests take the limits",
			limits:       Share{CPU: "8", Memory: "12Gi"},
			requests:     Share{},
			wantRequests: ResourceList{CPU: "8", Memory: "12Gi"},
			wantLimits:   ResourceList{CPU: "8", Memory: "12Gi"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			values := goldenValues()
			values.DindResources = tc.limits
			values.DindRequests = tc.requests
			dind := containerNamed(t, mustBuild(t, values).Deployment.Spec.Template.Spec, DindContainerName)
			if dind.Resources.Requests != tc.wantRequests {
				t.Errorf("the engine requests = %+v, want %+v", dind.Resources.Requests, tc.wantRequests)
			}
			if dind.Resources.Limits != tc.wantLimits {
				t.Errorf("the engine limits = %+v, want %+v", dind.Resources.Limits, tc.wantLimits)
			}
		})
	}
	t.Run("the runner keeps asking for its whole share", func(t *testing.T) {
		t.Parallel()
		values := goldenValues()
		values.DindRequests = Share{CPU: "4", Memory: "8Gi"}
		runner := containerNamed(t, mustBuild(t, values).Deployment.Spec.Template.Spec, runnerContainerName)
		if runner.Resources.Requests != runner.Resources.Limits {
			t.Errorf("the runner requests %+v, want its limits %+v", runner.Resources.Requests, runner.Resources.Limits)
		}
	})
}

// TestDindRequestsValidateAgainstTheLimit drives the optional engine request
// share: a request above its Values.DindResources limit is refused with an error
// naming Values.DindRequests, and one at or below the limit, or left empty,
// builds.
func TestDindRequestsValidateAgainstTheLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		limits   Share
		requests Share
		wantErr  string
	}{
		{"empty share takes the limit", Share{}, Share{}, ""},
		{"cpu below the limit", Share{CPU: "4"}, Share{CPU: "2"}, ""},
		{"cpu at the limit", Share{CPU: "4"}, Share{CPU: "4"}, ""},
		{"cpu at the limit in millicores", Share{CPU: "4"}, Share{CPU: "4000m"}, ""},
		{"cpu at the fractional limit", Share{CPU: "2.5"}, Share{CPU: "2500m"}, ""},
		{"cpu above the limit", Share{CPU: "4"}, Share{CPU: "6"}, "Values.DindRequests"},
		{"cpu above the limit in millicores", Share{CPU: "4"}, Share{CPU: "4500m"}, "Values.DindRequests"},
		{"cpu above the default limit", Share{}, Share{CPU: "9"}, "Values.DindRequests"},
		{"cpu is not a quantity", Share{}, Share{CPU: "two"}, "Values.DindRequests.CPU"},
		{"cpu is a fraction outside the grammar", Share{}, Share{CPU: "1/3"}, "Values.DindRequests.CPU"},
		{"memory below the limit", Share{Memory: "8Gi"}, Share{Memory: "4Gi"}, ""},
		{"memory at the limit", Share{Memory: "8Gi"}, Share{Memory: "8Gi"}, ""},
		{"memory at the limit in another suffix", Share{Memory: "8Gi"}, Share{Memory: "8192Mi"}, ""},
		{"memory above the limit", Share{Memory: "8Gi"}, Share{Memory: "12Gi"}, "Values.DindRequests"},
		{"memory above the default limit", Share{}, Share{Memory: "13Gi"}, "Values.DindRequests"},
		{"memory has no suffix", Share{}, Share{Memory: "8"}, "Values.DindRequests.Memory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := goldenValues()
			v.DindResources = tc.limits
			v.DindRequests = tc.requests
			m, err := Build(v)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Build refused requests %+v within limits %+v: %v", tc.requests, tc.limits, err)
				}
				dind := containerNamed(t, m.Deployment.Spec.Template.Spec, DindContainerName)
				if dind.Resources.Limits.CPU == "" || dind.Resources.Limits.Memory == "" {
					t.Errorf("the engine limits = %+v, want the limit rendered", dind.Resources.Limits)
				}
				return
			}
			if err == nil {
				t.Fatalf("Build accepted requests %+v above limits %+v", tc.requests, tc.limits)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to name %q", err, tc.wantErr)
			}
		})
	}
}

// TestRunnerNameRendersEveryObject drives Values.Name: every object name, the name
// label, the selector and each volume's reference derive from the stem, and a site
// still naming the constant fails its own row. The goldens pin an empty Name.
func TestRunnerNameRendersEveryObject(t *testing.T) {
	t.Parallel()
	const stem = "forgejo-runner-aux"
	named := goldenValues()
	named.Name = stem
	m := mustBuild(t, named)
	pod := m.Deployment.Spec.Template.Spec
	configVol := volumeNamed(t, pod.Volumes, configVolume).ConfigMap
	dataVol := volumeNamed(t, pod.Volumes, runnerDataVolume).PersistentVolumeClaim
	dindVol := volumeNamed(t, pod.Volumes, dindDataVolume).PersistentVolumeClaim
	if configVol == nil || dataVol == nil || dindVol == nil {
		t.Fatal("a volume carries no source, so it references no object")
	}
	for _, tc := range []struct{ name, got, want string }{
		{"the Deployment", m.Deployment.Metadata.Name, stem},
		{"the ConfigMap", m.ConfigMap.Metadata.Name, stem + "-config"},
		{"the engine claim", m.DindClaim.Metadata.Name, stem + "-dind"},
		{"the data claim", m.RunnerClaim.Metadata.Name, stem + "-data"},
		{"the config volume's ConfigMap", configVol.Name, stem + "-config"},
		{"the data volume's claim", dataVol.ClaimName, stem + "-data"},
		{"the engine volume's claim", dindVol.ClaimName, stem + "-dind"},
		{"the Deployment's name label", m.Deployment.Metadata.Labels["app.kubernetes.io/name"], stem},
		{"the ConfigMap's name label", m.ConfigMap.Metadata.Labels["app.kubernetes.io/name"], stem},
		{"the engine claim's name label", m.DindClaim.Metadata.Labels["app.kubernetes.io/name"], stem},
		{"the data claim's name label", m.RunnerClaim.Metadata.Labels["app.kubernetes.io/name"], stem},
		{"the pod template's name label", m.Deployment.Spec.Template.Metadata.Labels["app.kubernetes.io/name"], stem},
		{"the selector", m.Deployment.Spec.Selector.MatchLabels["app.kubernetes.io/name"], stem},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

// TestRunnerNameIsRefused drives Values.Name's validation: a stem that is not a
// DNS-1123 label, and one longer than the cap, are refused with the field named.
func TestRunnerNameIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stem string }{
		{"a bad character", "forgejo_runner"},
		{"longer than the cap", strings.Repeat("a", maxNameLength+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := goldenValues()
			v.Name = tc.stem
			if _, err := Build(v); err == nil || !strings.Contains(err.Error(), "Values.Name") {
				t.Errorf("Build with Values.Name %q = %v, want a refusal naming the field", tc.stem, err)
			}
		})
	}
}

// TestGoCacheProgRenders drives the Go build cache program switch (gt-8sng1g)
// through the production path: a values file naming both keys renders the
// program's volume mount, its valid_volumes row and the exact GOCACHEPROG
// command; a file naming neither leaves the job environment, the mounts and the
// valid volumes as today; and true with no positive cap is refused.
func TestGoCacheProgRenders(t *testing.T) {
	t.Parallel()
	const base = `labels:
  - "gate:docker://gate:1"
forgejoHostIP: "10.0.0.7"
dindStorage: 40Gi
runnerStorage: 1Gi
runnerResources: {cpu: "1", memory: 1Gi}
dindResources: {cpu: "8", memory: 12Gi}
`
	const (
		volume    = "ci-gocacheprog"
		mountPath = "/home/ci/.cache/gt-gocacheprog"
		wantEnv   = "/usr/local/bin/gt-gocacheprog -dir /home/ci/.cache/gt-gocacheprog -max-bytes 5368709120"
	)
	decode := func(t *testing.T, extra string) Values {
		t.Helper()
		v, err := decodeValues("values.control.yaml", []byte(base+extra))
		if err != nil {
			t.Fatalf("decodeValues: %v", err)
		}
		return v
	}
	t.Run("both keys render the program", func(t *testing.T) {
		t.Parallel()
		doc := decodeConfig(t, mustBuild(t, decode(t, "goCacheProg: true\ngoCacheProgMaxBytes: 5368709120\n")))
		if got := doc.Runner.Envs["GOCACHEPROG"]; got != wantEnv {
			t.Errorf("GOCACHEPROG = %q, want %q", got, wantEnv)
		}
		if got := optionMounts(t, doc.Container.Options)[volume]; got != mountPath {
			t.Errorf("the job containers mount %q at %q, want %q", volume, got, mountPath)
		}
		if !slices.Contains(doc.Container.ValidVolumes, volume) {
			t.Errorf("valid_volumes = %q, want it to list %q", doc.Container.ValidVolumes, volume)
		}
	})
	t.Run("no keys leave the manifests as today", func(t *testing.T) {
		t.Parallel()
		doc := decodeConfig(t, mustBuild(t, decode(t, "")))
		if got, ok := doc.Runner.Envs["GOCACHEPROG"]; ok {
			t.Errorf("GOCACHEPROG is set without the value: %q", got)
		}
		if strings.Contains(doc.Container.Options, volume) || slices.Contains(doc.Container.ValidVolumes, volume) {
			t.Errorf("the volume reaches config.yml without the value")
		}
	})
	t.Run("true without a positive cap is refused", func(t *testing.T) {
		t.Parallel()
		for _, max := range []int64{0, -1} {
			v := goldenValues()
			v.GoCacheProg, v.GoCacheProgMaxBytes = true, max
			if _, err := Build(v); err == nil || !strings.Contains(err.Error(), "Values.GoCacheProgMaxBytes") {
				t.Errorf("with max %d, Build error = %v, want one naming Values.GoCacheProgMaxBytes", max, err)
			}
		}
	})
}

// TestConfigYAMLQuotesAnyLabel drives the scalar quoting: a label holding a
// single quote and a YAML comment character must read back as the label it was,
// not as a document a reader would have to repair.
func TestConfigYAMLQuotesAnyLabel(t *testing.T) {
	t.Parallel()
	v := goldenValues()
	v.Labels = []string{"gate:docker://gate:1", "a'b#c:docker://gate:1"}
	doc := decodeConfig(t, mustBuild(t, v))
	if !slices.Equal(doc.Runner.Labels, v.Labels) {
		t.Errorf("labels read back as %q, want %q", doc.Runner.Labels, v.Labels)
	}
}
