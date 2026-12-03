// Package forgejorunner renders the Kubernetes objects that run the landing
// gate's Forgejo runner on the control cluster (gt-67qco): the Deployment and
// its docker-in-docker sidecar, the ConfigMap holding config.yml, and the two
// claims that keep the engine's images and cache volumes and the runner's
// registration across pod restarts. It renders only, so no apply path and no
// Kubernetes client lives here.
//
// The renderer pins the runner image at Version and the engine at DindTag, runs
// one replica under the Recreate strategy so a rollout never overlaps two pods
// on one claim, gives each container requests equal to its limits (runner
// DefaultRunnerCPU and DefaultRunnerMemory, engine DefaultDindCPU and
// DefaultDindMemory) unless Values.DindRequests asks for less than the engine's
// limit, and defaults the engine claim to DefaultDindStorage. Values may
// override the shares, set the engine's requests below its limit, both claim
// sizes, the capacity and the labels; the labels and the Forgejo host address
// have no default, because a runner with no label takes no job and a pod that
// cannot resolve forgejo cannot register.
//
// Values.GoCacheProg switches the job image's Go build cache program on: jobs
// mount its store and runner.envs carries GOCACHEPROG (needs image gt-yiohwp).
//
// An operator verifies after applying what this package cannot: that the engine
// issues its client certificate and the runner's TLS handshake succeeds, that a
// job container mounts its cache volumes, and that the forgejo alias
// reaches Forgejo from the pod and from its job containers.
package forgejorunner

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// Version is the Forgejo runner release the Deployment pins, exactly. It is a
	// constant and not an input, so no caller can render a different release.
	Version = "13.2.0"
	// Image is the runner container's image.
	Image = runnerRepository + ":" + Version
	// DindTag is the tag the engine sidecar's image carries in the registry.
	DindTag = "dind"
	// DindImage is the docker-in-docker sidecar's image.
	DindImage = dindRepository + ":" + DindTag
	// Name is the stem of every object's name when Values.Name is empty.
	Name = "forgejo-runner"
	// maxNameLength is the longest Values.Name the renderer accepts (gt-6mlp5w).
	maxNameLength = 57
	// DefaultNamespace is the namespace the objects land in when Values names none.
	DefaultNamespace = "forgejo"
	// PriorityClassName is the class the pod runs at, defined in
	// deploy/k8s/priority-classes.yaml.
	PriorityClassName = "gt-ci-gate"
	// ForgejoHostname is the name the pod's hostAliases and the job containers'
	// --add-host give Values.ForgejoHostIP.
	ForgejoHostname = "forgejo"
	// RunnerTimeout is the longest a job may run.
	RunnerTimeout = "3h"
	// ShutdownTimeout is how long the runner lets a running job finish after a
	// shutdown starts, before it cancels the job. It ends before TerminationGrace,
	// so the runner exits on its own before the kubelet sends SIGKILL.
	ShutdownTimeout = "10m"
	// TerminationGrace is the seconds the kubelet waits after SIGTERM before it
	// sends SIGKILL to the pod. It is longer than ShutdownTimeout, so the runner's
	// wait ends first. The engine sidecar still gets SIGTERM with the runner, so
	// this alone does not keep a running job alive.
	TerminationGrace = 660
	// Recreate is the Deployment's update strategy: a rollout stops the old pod
	// before it starts the new one, so two engines never mount one dind data
	// claim and two runners never open one registration file.
	Recreate = "Recreate"

	// DefaultCapacity is the most jobs the runner takes at once when Values sets
	// none.
	DefaultCapacity = 1
	// DefaultDindStorage is the engine claim's size when Values names none: large
	// enough for the pulled images and the three cache volumes.
	DefaultDindStorage = "40Gi"
	// DefaultRunnerStorage is the runner data claim's size when Values names none.
	// It holds the registration result and little else.
	DefaultRunnerStorage = "1Gi"
	// DefaultRunnerCPU and DefaultRunnerMemory are the runner container's share
	// when Values name none.
	DefaultRunnerCPU    = "1"
	DefaultRunnerMemory = "1Gi"
	// DefaultDindCPU and DefaultDindMemory are the engine sidecar's share when
	// Values name none.
	DefaultDindCPU    = "8"
	DefaultDindMemory = "12Gi"
)

const (
	runnerRepository = "data.forgejo.org/forgejo/runner"
	dindRepository   = "data.forgejo.org/oci/docker"

	dindPort         = 2376
	dindAddress      = "127.0.0.1"
	certsDir         = "/certs"
	certsClientDir   = certsDir + "/client"
	dindDataDir      = "/var/lib/docker"
	runnerDataDir    = "/data"
	configDir        = "/config"
	configKey        = "config.yml"
	containerNetwork = "host"

	// configDigestAnnotation is the pod template annotation carrying the digest
	// of the rendered config.yml. act_runner reads config.yml only at start, so a
	// ConfigMap data change alone leaves the running pod on the old config; the
	// annotation makes the template change, and the Recreate strategy rolls the
	// pod (gt-mf71ao).
	configDigestAnnotation = "gt.dev/config-digest"

	// dindInsecureRegistry is the engine argument that lets a job pull from
	// Forgejo's package registry: it listens on the HTTP port 3000, which no
	// certificate covers.
	dindInsecureRegistry = "--insecure-registry=" + ForgejoHostname + ":3000"

	// runnerFileName is where the operator's register step leaves the
	// registration result: under the runner data mount, so the claim keeps it and
	// no manifest carries it.
	runnerFileName = ".runner"

	runnerContainerName = "runner"
	// DindContainerName is the engine sidecar's container name, the one the
	// resize patches and the drift compare reads (gt-c54n1f).
	DindContainerName = "dind"

	// The pod's volumes: each claim, the certificate directory the sidecar and
	// the runner share, and the ConfigMap.
	dindDataVolume   = "dind-data"
	runnerDataVolume = "data"
	certsVolume      = "docker-certs"
	configVolume     = "config"

	// cacheMountRoot is the ci user's home in the job image: the account the live
	// runner image gives jobs, whose home holds the Go and npm caches.
	cacheMountRoot = "/home/ci"
	// gomodMountPath is the Go path the image creates for the ci user, not the
	// module cache inside it: a named volume first mounted at a path the image
	// lacks is created root-owned, and the job user cannot write it (gt-9ui7q).
	gomodMountPath   = cacheMountRoot + "/go"
	gocacheMountPath = cacheMountRoot + "/.cache/go-build"
	npmMountPath     = cacheMountRoot + "/.npm"
	// lintCacheDir is golangci-lint's cache: a directory inside the ci-gomod volume,
	// which the job user owns, so it survives between jobs with no volume of its own
	// (gt-76s9vc).
	lintCacheDir = gomodMountPath + "/golangci-lint-cache"

	gomodCacheVolume = "ci-gomod"
	gocacheVolume    = "ci-gocache"
	npmCacheVolume   = "ci-npm"

	// The cache program's store (gt-8sng1g), kept out of the cache volumes the
	// walk trim trims; path and command come from the gate job image (gt-yiohwp).
	gocacheprogVolume    = "ci-gocacheprog"
	gocacheprogMountPath = cacheMountRoot + "/.cache/gt-gocacheprog"
	gocacheprogCommand   = "/usr/local/bin/gt-gocacheprog"
)

var (
	dns1123LabelRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	// storageRE is the whole grammar this builder accepts: a non-zero whole number
	// and one of the four binary suffixes. It is narrower than Kubernetes' own
	// quantity grammar on purpose, and the error names what it accepts.
	storageRE = regexp.MustCompile(`^[1-9][0-9]*(Ki|Mi|Gi|Ti)$`)
	// cpuRE is the CPU grammar this builder accepts: a positive whole or decimal
	// number of cores, or a whole number of millicores. It is narrower than
	// Kubernetes' quantity grammar on purpose, and the error names what it accepts.
	cpuRE = regexp.MustCompile(`^([1-9][0-9]*m?|[1-9][0-9]*\.[0-9]+|0\.[0-9]*[1-9][0-9]*)$`)
	// memoryRE is the memory grammar: the same whole-number-and-suffix shape as
	// storage.
	memoryRE = storageRE
	// wholeCoresRE is the CPU quota grammar: a positive whole number of cores.
	wholeCoresRE = regexp.MustCompile(`^[1-9][0-9]*$`)
)

// labelSeparator joins a runner label's name to its image in "name:docker://image".
const labelSeparator = ":docker://"

// cacheMounts pairs each cache volume with the path a job container mounts it at.
// The names match the live host runner's, so a job moves between the two runners
// without changing where it reads its caches.
var cacheMounts = []struct {
	volume string
	path   string
}{
	{gomodCacheVolume, gomodMountPath},
	{gocacheVolume, gocacheMountPath},
	{npmCacheVolume, npmMountPath},
}

// jobEnvs reach every job step through runner.envs. The engine shares the pod's
// network namespace, so the step reaches it on loopback, and the client
// certificates the engine writes are mounted into the job at certsClientDir.
var jobEnvs = []EnvVar{
	{Name: "DOCKER_HOST", Value: "tcp://localhost:" + strconv.Itoa(dindPort)},
	{Name: "DOCKER_TLS_VERIFY", Value: "1"},
	{Name: "DOCKER_CERT_PATH", Value: certsClientDir},
	{Name: "GOLANGCI_LINT_CACHE", Value: lintCacheDir},
}

// Share is a container's CPU and memory quantities. A container with no
// requests share asks for its whole limit, so the scheduler promises it that
// share rather than allowing it to burst into a neighbour's.
type Share struct {
	CPU    string
	Memory string
}

// Values is what the caller supplies. Labels and ForgejoHostIP have no default:
// a runner with no label takes no job, and a pod that cannot resolve forgejo
// cannot register.
type Values struct {
	// Name is the stem of every object's name, label and selector; the constant Name when empty.
	Name string
	// Namespace is the namespace every object lands in; DefaultNamespace when empty.
	Namespace string
	// Labels are the runner's labels, each "name:docker://image".
	Labels []string
	// Capacity is the most jobs the runner runs at once; DefaultCapacity when zero.
	Capacity int
	// ForgejoHostIP is the address the name forgejo resolves to in the pod and in
	// its job containers, such as the host gateway 192.168.5.2.
	ForgejoHostIP string
	// DindStorage is the engine claim's requested size; DefaultDindStorage when empty.
	DindStorage string
	// RunnerStorage is the runner data claim's requested size; DefaultRunnerStorage
	// when empty.
	RunnerStorage string
	// RunnerResources is the runner container's share; each empty field takes its
	// default.
	RunnerResources Share
	// DindResources is the engine sidecar's share; each empty field takes its
	// default.
	DindResources Share
	// DindRequests is the engine sidecar's requests when they must be smaller
	// than its limits, so the scheduler promises less than the pod may use;
	// DindResources stays the limit. An empty field takes the limit, and
	// validate refuses a request larger than it (gt-d6a3mh).
	DindRequests Share
	// CPUQuota is the whole cores a job may use, written as CI_CPU_QUOTA; it must
	// be a positive whole number no larger than the engine limit's whole cores.
	// Empty derives those whole cores from DindResources.CPU (gt-j0da7b).
	CPUQuota string
	// GoCacheProg switches the job image's Go build cache program on (gt-8sng1g);
	// GoCacheProgMaxBytes caps its store and must be positive when it is true.
	GoCacheProg         bool
	GoCacheProgMaxBytes int64
}

// Manifests is what Build returns, in the order Render writes them.
type Manifests struct {
	DindClaim   PersistentVolumeClaim
	RunnerClaim PersistentVolumeClaim
	ConfigMap   ConfigMap
	Deployment  Deployment
}

// Build returns the manifests for v, or the reason v cannot be rendered.
func Build(v Values) (Manifests, error) {
	v = v.withDefaults()
	if err := v.validate(); err != nil {
		return Manifests{}, err
	}
	namespace := v.Namespace
	if namespace == "" {
		namespace = DefaultNamespace
	}
	config, err := configYAML(v)
	if err != nil {
		return Manifests{}, err
	}
	// The annotation is the digest of the exact bytes the ConfigMap carries, so
	// the two cannot drift and editing config.yml alone changes the pod template.
	podAnnotations := map[string]string{configDigestAnnotation: configDigest(config)}
	shareProcessNamespace := true

	return Manifests{
		DindClaim:   claim(v.Name+"-dind", namespace, v.Name, v.DindStorage),
		RunnerClaim: claim(v.Name+"-data", namespace, v.Name, v.RunnerStorage),
		ConfigMap: ConfigMap{
			TypeMeta: TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
			Metadata: objectMeta(v.Name+"-config", namespace, v.Name),
			Data:     map[string]string{configKey: config},
		},
		Deployment: Deployment{
			TypeMeta: TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
			Metadata: objectMeta(v.Name, namespace, v.Name),
			Spec: DeploymentSpec{
				// One replica: two would share the engine claim, and one
				// registration file. Recreate, so a rollout never overlaps the
				// old pod with the new one on either.
				Replicas: 1,
				Strategy: DeploymentStrategy{Type: Recreate},
				Selector: LabelSelector{MatchLabels: selectorLabels(v.Name)},
				Template: PodTemplate{
					Metadata: TemplateMeta{Labels: labels(v.Name), Annotations: podAnnotations},
					Spec: PodSpec{
						PriorityClassName:             PriorityClassName,
						TerminationGracePeriodSeconds: TerminationGrace,
						HostAliases: []HostAlias{{
							IP:        v.ForgejoHostIP,
							Hostnames: []string{ForgejoHostname},
						}},
						ShareProcessNamespace: &shareProcessNamespace,
						InitContainers:        []Container{dindContainer(v)},
						Containers:            []Container{runnerContainer(v)},
						Volumes: []Volume{
							{Name: configVolume, ConfigMap: &ConfigMapVolumeSource{Name: v.Name + "-config"}},
							// The engine writes its TLS material here and the runner
							// reads the client half; both die with the pod, so the
							// certificates are never committed.
							{Name: certsVolume, EmptyDir: &EmptyDirVolumeSource{}},
							{Name: runnerDataVolume, PersistentVolumeClaim: &PersistentVolumeClaimRef{ClaimName: v.Name + "-data"}},
							{Name: dindDataVolume, PersistentVolumeClaim: &PersistentVolumeClaimRef{ClaimName: v.Name + "-dind"}},
						},
					},
				},
			},
		},
	}, nil
}

// claim is a ReadWriteOnce claim of size, named name in namespace and labeled with stem.
func claim(name, namespace, stem, size string) PersistentVolumeClaim {
	return PersistentVolumeClaim{
		TypeMeta: TypeMeta{APIVersion: "v1", Kind: "PersistentVolumeClaim"},
		Metadata: objectMeta(name, namespace, stem),
		Spec: PVCSpec{
			AccessModes: []string{"ReadWriteOnce"},
			Resources:   ResourceRequirements{Requests: map[string]string{"storage": size}},
		},
	}
}

// runnerContainer is the container that registers with Forgejo and runs jobs.
func runnerContainer(v Values) Container {
	return Container{
		Name:    runnerContainerName,
		Image:   Image,
		Command: []string{"forgejo-runner", "--config", configDir + "/" + configKey, "daemon"},
		// The registration file is relative, so the runner must resolve it under
		// the data mount.
		WorkingDir: runnerDataDir,
		Env: []EnvVar{
			// The sidecar shares the pod's network namespace, so the client
			// reaches the engine on loopback.
			{Name: "DOCKER_HOST", Value: "tcp://" + dindAddress + ":" + strconv.Itoa(dindPort)},
			{Name: "DOCKER_TLS_VERIFY", Value: "1"},
			{Name: "DOCKER_CERT_PATH", Value: certsClientDir},
		},
		Resources: containerResources(v.RunnerResources, Share{}),
		VolumeMounts: []VolumeMount{
			// The registration result is the only thing the runner writes.
			{Name: runnerDataVolume, MountPath: runnerDataDir},
			{Name: certsVolume, MountPath: certsDir, ReadOnly: true},
			{Name: configVolume, MountPath: configDir, ReadOnly: true},
		},
	}
}

// dindContainer is the pod's only privileged container: the engine that runs the
// gate's job containers. It is a native sidecar, an init container with
// restartPolicy Always, so the kubelet stops it only after the runner has exited
// and the engine stays up while the runner drains its jobs.
func dindContainer(v Values) Container {
	return Container{
		Name:  DindContainerName,
		Image: DindImage,
		// The image's entrypoint generates the CA and a client certificate into
		// the shared directory and starts dockerd with TLS verification. The
		// arguments are dockerd's: the entrypoint passes everything starting
		// with a dash through to it.
		Args:            []string{dindInsecureRegistry},
		Env:             []EnvVar{{Name: "DOCKER_TLS_CERTDIR", Value: certsDir}},
		Resources:       containerResources(v.DindResources, v.DindRequests),
		SecurityContext: &SecurityContext{Privileged: true},
		VolumeMounts: []VolumeMount{
			{Name: certsVolume, MountPath: certsDir},
			{Name: dindDataVolume, MountPath: dindDataDir},
		},
		// The kubelet starts the runner only once this probe passes, so the runner
		// never starts before the engine has issued its client certificate.
		StartupProbe:  dindStartupProbe(),
		RestartPolicy: "Always",
	}
}

// dindStartupProbe passes once the engine has written its client certificate:
// 60 checks, 2 seconds apart, so the engine has two minutes to come up.
func dindStartupProbe() *Probe {
	return &Probe{
		Exec:             &ExecAction{Command: []string{"test", "-f", certsClientDir + "/cert.pem"}},
		PeriodSeconds:    2,
		FailureThreshold: 60,
	}
}

// containerResources returns limits as the limits and requests as the requests,
// with each empty requests field taking its limit.
func containerResources(limits, requests Share) ContainerResources {
	limit := ResourceList{CPU: limits.CPU, Memory: limits.Memory}
	request := ResourceList{CPU: requests.CPU, Memory: requests.Memory}
	if request.CPU == "" {
		request.CPU = limit.CPU
	}
	if request.Memory == "" {
		request.Memory = limit.Memory
	}
	return ContainerResources{Requests: request, Limits: limit}
}

// objectMeta is the metadata every object carries, named name and labeled with the
// runner's stem. Each call builds its own map, so editing one leaves the others.
func objectMeta(name, namespace, stem string) ObjectMeta {
	return ObjectMeta{Name: name, Namespace: namespace, Labels: labels(stem)}
}

// labels are on every object; selectorLabels is the subset a selector matches.
func labels(stem string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       stem,
		"app.kubernetes.io/managed-by": "gt",
	}
}

// selectorLabels are what the Deployment selects its pods by, so they carry only
// the stem.
func selectorLabels(stem string) map[string]string {
	return map[string]string{"app.kubernetes.io/name": stem}
}

func (v Values) withDefaults() Values {
	if v.Name == "" {
		v.Name = Name
	}
	if v.Capacity == 0 {
		v.Capacity = DefaultCapacity
	}
	if v.DindStorage == "" {
		v.DindStorage = DefaultDindStorage
	}
	if v.RunnerStorage == "" {
		v.RunnerStorage = DefaultRunnerStorage
	}
	if v.RunnerResources.CPU == "" {
		v.RunnerResources.CPU = DefaultRunnerCPU
	}
	if v.RunnerResources.Memory == "" {
		v.RunnerResources.Memory = DefaultRunnerMemory
	}
	if v.DindResources.CPU == "" {
		v.DindResources.CPU = DefaultDindCPU
	}
	if v.DindResources.Memory == "" {
		v.DindResources.Memory = DefaultDindMemory
	}
	return v
}

func (v Values) validate() error {
	// Every object name and the name label derive from the stem. An empty stem is
	// left alone: withDefaults fills it with the constant before Build renders.
	if v.Name != "" && (!validDNS1123Label(v.Name) || len(v.Name) > maxNameLength) {
		return fmt.Errorf("Values.Name %q: want a DNS-1123 label of at most %d characters", v.Name, maxNameLength)
	}
	if v.Namespace != "" && !validDNS1123Label(v.Namespace) {
		return fmt.Errorf("the namespace %q: want a DNS-1123 label of at most 63 characters", v.Namespace)
	}
	if len(v.Labels) == 0 {
		return errors.New("Values.Labels is empty: name at least one label a job selects the runner by")
	}
	for i, label := range v.Labels {
		if label == "" {
			return fmt.Errorf("Values.Labels[%d] is empty", i)
		}
		if strings.ContainsAny(label, " \t\r\n") {
			return fmt.Errorf("Values.Labels[%d] %q contains whitespace", i, label)
		}
		// A label with no separator has no image, so it takes the same refusal.
		if at := strings.Index(label, labelSeparator); at <= 0 || at+len(labelSeparator) == len(label) {
			return fmt.Errorf("Values.Labels[%d] %q: want name%simage, such as gate:docker://example:1", i, label, labelSeparator)
		}
	}
	switch {
	case v.ForgejoHostIP == "":
		return errors.New("Values.ForgejoHostIP is empty: name the host gateway address the forgejo alias resolves to")
	case strings.ContainsAny(v.ForgejoHostIP, " \t\r\n"):
		return fmt.Errorf("Values.ForgejoHostIP %q contains whitespace", v.ForgejoHostIP)
	case !validIPv4(v.ForgejoHostIP):
		return fmt.Errorf("Values.ForgejoHostIP %q: want a dotted IPv4 address such as 192.168.5.2", v.ForgejoHostIP)
	}
	if v.Capacity < 0 {
		return fmt.Errorf("Values.Capacity %d: want a job count of zero or more", v.Capacity)
	}
	if err := validateShare("Values.RunnerResources", v.RunnerResources); err != nil {
		return err
	}
	if err := validateShare("Values.DindResources", v.DindResources); err != nil {
		return err
	}
	if err := validateDindRequests(v.DindRequests, v.DindResources); err != nil {
		return err
	}
	if err := validateCPUQuota(v.CPUQuota, v.DindResources.CPU); err != nil {
		return err
	}
	if v.GoCacheProg && v.GoCacheProgMaxBytes <= 0 {
		return fmt.Errorf("Values.GoCacheProgMaxBytes %d: want a positive byte cap when Values.GoCacheProg is true", v.GoCacheProgMaxBytes)
	}
	if !storageRE.MatchString(v.DindStorage) {
		return fmt.Errorf("the engine claim storage %q: want a whole number and one of Ki, Mi, Gi or Ti, such as 40Gi", v.DindStorage)
	}
	if !storageRE.MatchString(v.RunnerStorage) {
		return fmt.Errorf("the runner data claim storage %q: want a whole number and one of Ki, Mi, Gi or Ti, such as 1Gi", v.RunnerStorage)
	}
	return nil
}

// validateShare refuses a share whose CPU or memory is outside the grammar this
// builder accepts. field names the Values field in the error, so the caller
// knows which one to correct.
func validateShare(field string, s Share) error {
	if !cpuRE.MatchString(s.CPU) {
		return fmt.Errorf("%s.CPU %q: want a positive core count such as 1 or 2.5, or millicores such as 500m", field, s.CPU)
	}
	if !memoryRE.MatchString(s.Memory) {
		return fmt.Errorf("%s.Memory %q: want a whole number and one of Ki, Mi, Gi or Ti, such as 1Gi", field, s.Memory)
	}
	return nil
}

// validateDindRequests refuses a Values.DindRequests field larger than the
// matching Values.DindResources limit. A field the caller leaves empty takes the
// limit, so it has nothing to compare.
func validateDindRequests(requests, limits Share) error {
	if requests.CPU != "" {
		request, requestOK := cpuCores(requests.CPU)
		limit, limitOK := cpuCores(limits.CPU)
		if !requestOK || !limitOK {
			return fmt.Errorf("Values.DindRequests.CPU %q against the Values.DindResources limit %q: want a positive core count such as 1 or 2.5, or millicores such as 500m", requests.CPU, limits.CPU)
		}
		if request.Cmp(limit) > 0 {
			return fmt.Errorf("Values.DindRequests.CPU %q is larger than the Values.DindResources limit %q: want a request at most the limit", requests.CPU, limits.CPU)
		}
	}
	if requests.Memory != "" {
		request, requestOK := memoryBytes(requests.Memory)
		limit, limitOK := memoryBytes(limits.Memory)
		if !requestOK || !limitOK {
			return fmt.Errorf("Values.DindRequests.Memory %q against the Values.DindResources limit %q: want a whole number and one of Ki, Mi, Gi or Ti, such as 1Gi", requests.Memory, limits.Memory)
		}
		if request.Cmp(limit) > 0 {
			return fmt.Errorf("Values.DindRequests.Memory %q is larger than the Values.DindResources limit %q: want a request at most the limit", requests.Memory, limits.Memory)
		}
	}
	return nil
}

// validateCPUQuota refuses a Values.CPUQuota that is not a positive whole number,
// or that is more cores than the engine limit's whole cores. An empty quota takes
// the derived default, so it has nothing to check. An empty limit takes
// DefaultDindCPU: decodeValues validates before withDefaults fills it.
func validateCPUQuota(quota, limit string) error {
	if quota == "" {
		return nil
	}
	if !wholeCoresRE.MatchString(quota) {
		return fmt.Errorf("Values.CPUQuota %q: want a positive whole number of cores, such as 8", quota)
	}
	if limit == "" {
		limit = DefaultDindCPU
	}
	whole, err := wholeCPUs(limit)
	if err != nil {
		return fmt.Errorf("Values.DindResources.CPU for Values.CPUQuota: %w", err)
	}
	cores, err := strconv.Atoi(quota)
	if err != nil {
		return fmt.Errorf("Values.CPUQuota %q: the whole cores it names do not fit an int: want a positive whole number of cores, such as 8", quota)
	}
	if cores > whole {
		return fmt.Errorf("Values.CPUQuota %q is more than the engine limit %q's %d whole cores: want a quota at most that", quota, limit, whole)
	}
	return nil
}

// cpuCores parses a CPU quantity into exact cores. ok is false when cpu is
// outside cpuRE, the grammar validateShare accepts.
func cpuCores(cpu string) (*big.Rat, bool) {
	if !cpuRE.MatchString(cpu) {
		return nil, false
	}
	cores, ok := new(big.Rat).SetString(strings.TrimSuffix(cpu, "m"))
	if !ok {
		return nil, false
	}
	if strings.HasSuffix(cpu, "m") {
		cores.Quo(cores, big.NewRat(1000, 1))
	}
	return cores, true
}

// memoryMultipliers maps each suffix memoryRE accepts to its binary multiplier.
var memoryMultipliers = map[string]int64{"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40}

// memoryBytes parses a memory quantity into bytes. ok is false when mem is
// outside memoryRE, the grammar validateShare accepts.
func memoryBytes(mem string) (*big.Int, bool) {
	if !memoryRE.MatchString(mem) {
		return nil, false
	}
	multiplier, known := memoryMultipliers[mem[len(mem)-2:]]
	if !known {
		return nil, false
	}
	value, ok := new(big.Int).SetString(mem[:len(mem)-2], 10)
	if !ok {
		return nil, false
	}
	return value.Mul(value, big.NewInt(multiplier)), true
}

// validDNS1123Label reports whether name is a DNS-1123 label: lowercase
// alphanumerics and interior hyphens, at most 63 characters.
func validDNS1123Label(name string) bool {
	return len(name) <= 63 && dns1123LabelRE.MatchString(name)
}

// validIPv4 reports whether s is a dotted-quad IPv4 address with each octet at
// most 255.
func validIPv4(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return false
	}
	for _, part := range parts {
		if len(part) == 0 || len(part) > 3 {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
		if n, err := strconv.Atoi(part); err != nil || n > 255 {
			return false
		}
	}
	return true
}

// configYAML returns config.yml for v. It is written as text rather than
// encoded from a struct, so every value is quoted as a YAML scalar of its own
// and a label's text cannot change the document's shape.
func configYAML(v Values) (string, error) {
	// The quota is the dind limit's whole cores unless the caller names one: the
	// same DindResources.CPU the engine container renders as its limit, so the two
	// cannot drift (gt-j0i8ap).
	quota := v.CPUQuota
	if quota == "" {
		whole, err := wholeCPUs(v.DindResources.CPU)
		if err != nil {
			return "", err
		}
		quota = strconv.Itoa(whole)
	}
	var b strings.Builder
	b.WriteString("runner:\n")
	fmt.Fprintf(&b, "  file: %s\n", yamlScalar(runnerFileName))
	fmt.Fprintf(&b, "  capacity: %d\n", v.Capacity)
	b.WriteString("  envs:\n")
	for _, env := range jobEnvs {
		fmt.Fprintf(&b, "    %s: %s\n", env.Name, yamlScalar(env.Value))
	}
	// The gate's cpuquota command reads the cores a job may use (gt-fvi3ny).
	fmt.Fprintf(&b, "    CI_CPU_QUOTA: %s\n", yamlScalar(quota))
	if v.GoCacheProg {
		fmt.Fprintf(&b, "    GOCACHEPROG: %s\n", yamlScalar(gocacheprogValue(v)))
	}
	fmt.Fprintf(&b, "  timeout: %s\n", yamlScalar(RunnerTimeout))
	fmt.Fprintf(&b, "  shutdown_timeout: %s\n", yamlScalar(ShutdownTimeout))
	b.WriteString("  labels:\n")
	for _, label := range v.Labels {
		fmt.Fprintf(&b, "    - %s\n", yamlScalar(label))
	}
	b.WriteString("container:\n")
	fmt.Fprintf(&b, "  network: %s\n", yamlScalar(containerNetwork))
	fmt.Fprintf(&b, "  options: %s\n", yamlScalar(containerOptions(v)))
	b.WriteString("  valid_volumes:\n")
	for _, mount := range cacheMounts {
		fmt.Fprintf(&b, "    - %s\n", yamlScalar(mount.volume))
	}
	if v.GoCacheProg {
		fmt.Fprintf(&b, "    - %s\n", yamlScalar(gocacheprogVolume))
	}
	fmt.Fprintf(&b, "    - %s\n", yamlScalar(certsClientDir))
	return b.String(), nil
}

// configDigest is the pod template annotation value for a rendered config.yml:
// the sha256 of its bytes, prefixed with the algorithm. It reads the same string
// the ConfigMap's data carries, so the annotation and the data cannot disagree.
func configDigest(config string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(config)))
}

// gocacheprogValue is the GOCACHEPROG command runner.envs carries: the program,
// its store directory and the store's cap in bytes.
func gocacheprogValue(v Values) string {
	return fmt.Sprintf("%s -dir %s -max-bytes %d", gocacheprogCommand, gocacheprogMountPath, v.GoCacheProgMaxBytes)
}

// wholeCPUs returns the whole number of cores cpu rounds up to: "6500m" is 7 and
// "2.5" is 3. It refuses a quantity it cannot read or whose whole cores do not
// fit the platform's int, so no caller writes a zero or wrapped quota in its
// place.
func wholeCPUs(cpu string) (int, error) {
	cores, ok := new(big.Rat).SetString(strings.TrimSuffix(cpu, "m"))
	if !ok {
		return 0, fmt.Errorf("the CPU %q: want a core count such as 4 or 2.5, or millicores such as 6500m", cpu)
	}
	if strings.HasSuffix(cpu, "m") {
		cores.Quo(cores, big.NewRat(1000, 1))
	}
	whole := new(big.Int).Quo(cores.Num(), cores.Denom())
	if !cores.IsInt() {
		whole.Add(whole, big.NewInt(1))
	}
	if !fitsInt(whole, math.MaxInt) {
		return 0, fmt.Errorf("the CPU %q: the whole cores it rounds up to do not fit an int", cpu)
	}
	return int(whole.Int64()), nil
}

// fitsInt reports whether whole fits a signed int whose maximum is limit, so
// wholeCPUs's conversion cannot wrap. The limit is a parameter because
// math.MaxInt depends on the build: the test drives the 32-bit refusal with
// math.MaxInt32 on a 64-bit machine (gt-zi0tmu).
func fitsInt(whole *big.Int, limit int64) bool {
	if !whole.IsInt64() {
		return false
	}
	return whole.Int64() <= limit
}

// containerOptions is what every job container is started with: the forgejo
// alias its own /etc/hosts lacks, an init process that reaps orphans, the three
// cache volumes (plus the program's store when GoCacheProg is on), and the
// engine's client certificates DOCKER_CERT_PATH names.
func containerOptions(v Values) string {
	parts := make([]string, 0, 6+2*len(cacheMounts))
	parts = append(parts, "--add-host="+ForgejoHostname+":"+v.ForgejoHostIP, "--init")
	for _, mount := range cacheMounts {
		parts = append(parts, "-v", mount.volume+":"+mount.path)
	}
	if v.GoCacheProg {
		parts = append(parts, "-v", gocacheprogVolume+":"+gocacheprogMountPath)
	}
	parts = append(parts, "-v", certsClientDir+":"+certsClientDir)
	return strings.Join(parts, " ")
}

// yamlScalar quotes s as a single-quoted YAML scalar: the one form that carries
// any string, since the single quote is its only escape, doubled.
func yamlScalar(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// Render writes m to w as one multi-document YAML stream, or returns the reason
// the stream could not be written.
func Render(w io.Writer, m Manifests) error {
	return encode(w, m.DindClaim, m.RunnerClaim, m.ConfigMap, m.Deployment)
}

// YAML writes v to w as one YAML document, or returns the reason it could not
// be written.
func YAML(w io.Writer, v any) error {
	return encode(w, v)
}

// encode writes each document in order. Close reports a failed document's write
// error a second time, so the first error is the one kept.
func encode(w io.Writer, docs ...any) error {
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	var err error
	for _, doc := range docs {
		if err = enc.Encode(doc); err != nil {
			break
		}
	}
	if closeErr := enc.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("encoding the manifest: %w", err)
	}
	return nil
}

// TypeMeta is the apiVersion and kind every object carries.
type TypeMeta struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
}

// ObjectMeta is the subset of an object's metadata the manifests set.
type ObjectMeta struct {
	Name      string            `yaml:"name"`
	Namespace string            `yaml:"namespace,omitempty"`
	Labels    map[string]string `yaml:"labels,omitempty"`
}

// TemplateMeta is a pod template's metadata: labels and annotations, and no name
// or namespace. The annotations carry the config digest, so a config change
// alters the template and rolls the pod (gt-mf71ao).
type TemplateMeta struct {
	Labels      map[string]string `yaml:"labels"`
	Annotations map[string]string `yaml:"annotations,omitempty"`
}

// LabelSelector is the subset of a selector the Deployment sets.
type LabelSelector struct {
	MatchLabels map[string]string `yaml:"matchLabels"`
}

// Deployment is the subset of apps/v1's Deployment the builder renders.
type Deployment struct {
	TypeMeta `yaml:",inline"`
	Metadata ObjectMeta     `yaml:"metadata"`
	Spec     DeploymentSpec `yaml:"spec"`
}

// DeploymentSpec is the subset of a Deployment's spec the builder sets.
type DeploymentSpec struct {
	Replicas int32              `yaml:"replicas"`
	Strategy DeploymentStrategy `yaml:"strategy"`
	Selector LabelSelector      `yaml:"selector"`
	Template PodTemplate        `yaml:"template"`
}

// DeploymentStrategy is how a rollout replaces the pod. The builder sets only
// the type, Recreate, so the old pod is stopped before the new one starts.
type DeploymentStrategy struct {
	Type string `yaml:"type"`
}

// PodTemplate is the pod the Deployment creates.
type PodTemplate struct {
	Metadata TemplateMeta `yaml:"metadata"`
	Spec     PodSpec      `yaml:"spec"`
}

// PodSpec is the subset of a pod's spec the builder sets.
type PodSpec struct {
	PriorityClassName             string      `yaml:"priorityClassName,omitempty"`
	TerminationGracePeriodSeconds int         `yaml:"terminationGracePeriodSeconds,omitempty"`
	HostAliases                   []HostAlias `yaml:"hostAliases,omitempty"`
	// ShareProcessNamespace makes the pod's containers share one process table. The
	// runner pod sets it so the pause container is PID 1 and reaps the children a
	// job leaves behind (gt-p97r7p).
	ShareProcessNamespace *bool `yaml:"shareProcessNamespace,omitempty"`
	// InitContainers carries the native sidecars: a container with restartPolicy
	// Always, which the kubelet stops only after every regular container has exited.
	InitContainers []Container `yaml:"initContainers,omitempty"`
	Containers     []Container `yaml:"containers"`
	Volumes        []Volume    `yaml:"volumes"`
}

// HostAlias is one /etc/hosts entry the pod's containers share: every hostname
// resolves to IP.
type HostAlias struct {
	IP        string   `yaml:"ip"`
	Hostnames []string `yaml:"hostnames"`
}

// Container is one container of the pod.
type Container struct {
	Name            string             `yaml:"name"`
	Image           string             `yaml:"image"`
	Command         []string           `yaml:"command,omitempty"`
	Args            []string           `yaml:"args,omitempty"`
	WorkingDir      string             `yaml:"workingDir,omitempty"`
	Env             []EnvVar           `yaml:"env,omitempty"`
	Resources       ContainerResources `yaml:"resources"`
	SecurityContext *SecurityContext   `yaml:"securityContext,omitempty"`
	VolumeMounts    []VolumeMount      `yaml:"volumeMounts,omitempty"`
	StartupProbe    *Probe             `yaml:"startupProbe,omitempty"`
	// RestartPolicy is Always on a native sidecar (an init container), and empty on
	// every other container.
	RestartPolicy string `yaml:"restartPolicy,omitempty"`
}

// Probe is the check the kubelet runs against a container: a command, how often it
// runs, and how many failures end it.
type Probe struct {
	Exec             *ExecAction `yaml:"exec,omitempty"`
	PeriodSeconds    int32       `yaml:"periodSeconds,omitempty"`
	FailureThreshold int32       `yaml:"failureThreshold,omitempty"`
}

// ExecAction is a probe command, run inside the container.
type ExecAction struct {
	Command []string `yaml:"command"`
}

// EnvVar is one environment variable.
type EnvVar struct {
	Name  string `yaml:"name"`
	Value string `yaml:"value"`
}

// ContainerResources is a container's requests and limits.
type ContainerResources struct {
	Requests ResourceList `yaml:"requests"`
	Limits   ResourceList `yaml:"limits"`
}

// ResourceList is the CPU and memory quantities of a ContainerResources.
type ResourceList struct {
	CPU    string `yaml:"cpu"`
	Memory string `yaml:"memory"`
}

// SecurityContext is the capability a container needs: the dind sidecar runs
// the pod's only privileged container.
type SecurityContext struct {
	Privileged bool `yaml:"privileged,omitempty"`
}

// VolumeMount is one mount of a container.
type VolumeMount struct {
	Name      string `yaml:"name"`
	MountPath string `yaml:"mountPath"`
	ReadOnly  bool   `yaml:"readOnly,omitempty"`
}

// Volume is one volume of the pod, named by exactly one source: a claim, scratch
// space that lives as long as the pod, or a ConfigMap.
type Volume struct {
	Name                  string                    `yaml:"name"`
	PersistentVolumeClaim *PersistentVolumeClaimRef `yaml:"persistentVolumeClaim,omitempty"`
	EmptyDir              *EmptyDirVolumeSource     `yaml:"emptyDir,omitempty"`
	ConfigMap             *ConfigMapVolumeSource    `yaml:"configMap,omitempty"`
}

// PersistentVolumeClaimRef names the claim a volume mounts.
type PersistentVolumeClaimRef struct {
	ClaimName string `yaml:"claimName"`
}

// EmptyDirVolumeSource is scratch space that lives as long as the pod.
type EmptyDirVolumeSource struct{}

// ConfigMapVolumeSource names the ConfigMap a volume mounts.
type ConfigMapVolumeSource struct {
	Name string `yaml:"name"`
}

// ConfigMap is the subset of v1's ConfigMap the builder renders.
type ConfigMap struct {
	TypeMeta `yaml:",inline"`
	Metadata ObjectMeta        `yaml:"metadata"`
	Data     map[string]string `yaml:"data"`
}

// PersistentVolumeClaim is the subset of v1's PersistentVolumeClaim the builder
// renders.
type PersistentVolumeClaim struct {
	TypeMeta `yaml:",inline"`
	Metadata ObjectMeta `yaml:"metadata"`
	Spec     PVCSpec    `yaml:"spec"`
}

// PVCSpec is the subset of a claim's spec the builder sets.
type PVCSpec struct {
	AccessModes []string             `yaml:"accessModes"`
	Resources   ResourceRequirements `yaml:"resources"`
}

// ResourceRequirements is the claim's requested storage.
type ResourceRequirements struct {
	Requests map[string]string `yaml:"requests"`
}
