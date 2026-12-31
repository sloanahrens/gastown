package k8s_test

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/deploy/k8s/daemon"
	updatejob "github.com/steveyegge/gastown/deploy/k8s/update-job"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/templates"
)

// registryPruneFile is the checked-in pruning CronJob, read from the package directory.
const registryPruneFile = "registry-prune.yaml"

type registryPruneDoc struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Spec       struct {
		Suspend           bool   `yaml:"suspend"`
		ConcurrencyPolicy string `yaml:"concurrencyPolicy"`
		JobTemplate       struct {
			Spec struct {
				BackoffLimit          *int `yaml:"backoffLimit"`
				ActiveDeadlineSeconds *int `yaml:"activeDeadlineSeconds"`
				Template              struct {
					Spec struct {
						ServiceAccountName           string `yaml:"serviceAccountName"`
						AutomountServiceAccountToken *bool  `yaml:"automountServiceAccountToken"`
						Containers                   []struct {
							Image     string   `yaml:"image"`
							Args      []string `yaml:"args"`
							Resources struct {
								Requests map[string]string `yaml:"requests"`
								Limits   map[string]string `yaml:"limits"`
							} `yaml:"resources"`
							VolumeMounts []struct {
								Name      string `yaml:"name"`
								MountPath string `yaml:"mountPath"`
								SubPath   string `yaml:"subPath"`
								ReadOnly  bool   `yaml:"readOnly"`
							} `yaml:"volumeMounts"`
						} `yaml:"containers"`
						Volumes []struct {
							Name                  string `yaml:"name"`
							PersistentVolumeClaim struct {
								ClaimName string `yaml:"claimName"`
							} `yaml:"persistentVolumeClaim"`
							Secret struct {
								SecretName string `yaml:"secretName"`
							} `yaml:"secret"`
						} `yaml:"volumes"`
					} `yaml:"spec"`
				} `yaml:"template"`
			} `yaml:"spec"`
		} `yaml:"jobTemplate"`
	} `yaml:"spec"`
}

func readRegistryPrune(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.FromSlash(registryPruneFile))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// flagValue returns the argument after flag, and whether flag is there at all.
func flagValue(args []string, flag string) (string, bool) {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1], true
		}
	}
	return "", false
}

// checkRegistryPrune holds the pruning CronJob's safety fields and returns the first one not
// as written. Each refusal has a row in TestRegistryPruneRefusesUnsafeManifest.
func checkRegistryPrune(d registryPruneDoc) error {
	job := d.Spec.JobTemplate.Spec
	pod := job.Template.Spec
	if d.Spec.Suspend {
		return errors.New("spec.suspend is true, want false")
	}
	if d.Spec.ConcurrencyPolicy != "Forbid" {
		return fmt.Errorf("concurrencyPolicy is %q, want Forbid", d.Spec.ConcurrencyPolicy)
	}
	if job.BackoffLimit == nil || *job.BackoffLimit != 0 {
		return errors.New("backoffLimit is missing or not 0")
	}
	if job.ActiveDeadlineSeconds == nil || *job.ActiveDeadlineSeconds != 900 {
		return errors.New("activeDeadlineSeconds is missing or not 900")
	}
	if pod.ServiceAccountName != "gt-registry-prune" {
		return fmt.Errorf("serviceAccountName is %q, want gt-registry-prune", pod.ServiceAccountName)
	}
	if pod.AutomountServiceAccountToken == nil || !*pod.AutomountServiceAccountToken {
		return errors.New("automountServiceAccountToken is not true: the pod would read live workloads without a token")
	}
	if len(pod.Containers) != 1 {
		return fmt.Errorf("pod has %d containers, want the one prune container", len(pod.Containers))
	}
	c := pod.Containers[0]
	if len(c.Args) < 3 || !slices.Equal(c.Args[:3], []string{"update", "images", "prune"}) {
		return errors.New("command is not gt update images prune")
	}
	if !slices.Contains(c.Args, "--apply") {
		return errors.New("command has no --apply")
	}
	for _, f := range [][2]string{{"--max", "30"}, {"--if-older-than", "55m"}} {
		if v, ok := flagValue(c.Args, f[0]); !ok || v != f[1] {
			return fmt.Errorf("command has no %s %s", f[0], f[1])
		}
	}
	tokenFile, ok := flagValue(c.Args, "--registry-token-file")
	if !ok {
		return errors.New("command has no --registry-token-file")
	}
	keep, ok := flagValue(c.Args, "--keep-digest")
	if !ok {
		return errors.New("command has no --keep-digest")
	}
	digest := c.Image[strings.LastIndex(c.Image, "@")+1:]
	if keep != digest {
		return fmt.Errorf("--keep-digest %q is not the image's digest %q", keep, digest)
	}
	secret, claim := map[string]bool{}, map[string]bool{}
	for _, v := range pod.Volumes {
		secret[v.Name] = v.Secret.SecretName == "gt-registry-delete"
		claim[v.Name] = v.PersistentVolumeClaim.ClaimName == "town-state"
	}
	tokenMounted := false
	for _, m := range c.VolumeMounts {
		if secret[m.Name] && strings.HasPrefix(tokenFile, m.MountPath+"/") {
			tokenMounted = true
		}
		if claim[m.Name] && m.SubPath != ".runtime/jobs" && !m.ReadOnly {
			return fmt.Errorf("town claim is mounted writable at %s", m.MountPath)
		}
	}
	if !tokenMounted {
		return fmt.Errorf("--registry-token-file %s is not under a mount of Secret gt-registry-delete", tokenFile)
	}
	return nil
}

func TestRegistryPruneFileIsOneDocument(t *testing.T) {
	t.Parallel()
	dec := yaml.NewDecoder(strings.NewReader(string(readRegistryPrune(t))))
	if err := dec.Decode(&yaml.Node{}); err != nil {
		t.Fatalf("%s holds no document: %v", registryPruneFile, err)
	}
	if err := dec.Decode(&yaml.Node{}); !errors.Is(err, io.EOF) {
		t.Fatalf("%s holds more than one document", registryPruneFile)
	}
}

func TestRegistryPruneIsCronJob(t *testing.T) {
	t.Parallel()
	var doc registryPruneDoc
	if err := yaml.Unmarshal(readRegistryPrune(t), &doc); err != nil {
		t.Fatalf("%s is not a YAML object: %v", registryPruneFile, err)
	}
	if doc.APIVersion != "batch/v1" || doc.Kind != "CronJob" {
		t.Fatalf("%s is %s %s, want batch/v1 CronJob", registryPruneFile, doc.APIVersion, doc.Kind)
	}
}

func TestRegistryPruneRunsUnsuspended(t *testing.T) {
	t.Parallel()
	var doc registryPruneDoc
	if err := yaml.Unmarshal(readRegistryPrune(t), &doc); err != nil {
		t.Fatalf("%s is not a YAML object: %v", registryPruneFile, err)
	}
	if doc.Spec.Suspend {
		t.Fatalf("%s spec.suspend is true, want false: the prune runs switched on", registryPruneFile)
	}
}

// TestRegistryPruneRequests holds the prune container to the scheduler share it asks
// for: 100m CPU and 128Mi memory, and no limit.
func TestRegistryPruneRequests(t *testing.T) {
	t.Parallel()
	var doc registryPruneDoc
	if err := yaml.Unmarshal(readRegistryPrune(t), &doc); err != nil {
		t.Fatalf("%s is not a YAML object: %v", registryPruneFile, err)
	}
	pod := doc.Spec.JobTemplate.Spec.Template.Spec
	if len(pod.Containers) != 1 {
		t.Fatalf("pod has %d containers, want the one prune container", len(pod.Containers))
	}
	res := pod.Containers[0].Resources
	want := map[string]string{"cpu": "100m", "memory": "128Mi"}
	if !maps.Equal(res.Requests, want) {
		t.Errorf("prune container requests = %v, want %v", res.Requests, want)
	}
	if len(res.Limits) != 0 {
		t.Errorf("prune container limits = %v, want none", res.Limits)
	}
}

func TestRegistryPruneHoldsSafetyFields(t *testing.T) {
	t.Parallel()
	var doc registryPruneDoc
	if err := yaml.Unmarshal(readRegistryPrune(t), &doc); err != nil {
		t.Fatalf("%s is not a YAML object: %v", registryPruneFile, err)
	}
	if err := checkRegistryPrune(doc); err != nil {
		t.Fatalf("%s: %v", registryPruneFile, err)
	}
}

// TestRegistryPruneRefusesUnsafeManifest edits one safety field of the checked-in manifest at a
// time and asserts the check refuses that manifest.
func TestRegistryPruneRefusesUnsafeManifest(t *testing.T) {
	t.Parallel()
	raw := string(readRegistryPrune(t))
	for _, tc := range []struct{ name, old, new, want string }{
		{"suspend true", "suspend: false", "suspend: true", "spec.suspend"},
		{"concurrency Allow", "concurrencyPolicy: Forbid", "concurrencyPolicy: Allow", "concurrencyPolicy"},
		{"backoffLimit 6", "backoffLimit: 0", "backoffLimit: 6", "backoffLimit"},
		{"deadline 3600", "activeDeadlineSeconds: 900", "activeDeadlineSeconds: 3600", "activeDeadlineSeconds"},
		{"token not mounted", "automountServiceAccountToken: true", "automountServiceAccountToken: false", "automountServiceAccountToken"},
		{"token mount field missing", "          automountServiceAccountToken: true\n", "", "automountServiceAccountToken"},
		{"missing serviceAccountName", "          serviceAccountName: gt-registry-prune\n", "", "serviceAccountName"},
		{"another ServiceAccount", "serviceAccountName: gt-registry-prune", "serviceAccountName: gt-other", "serviceAccountName"},
		{"second container", "          volumes:\n", "            - name: extra\n              image: forgejo:3000/x@sha256:0\n          volumes:\n", "containers"},
		{"command not prune", "- prune\n", "- purge\n", "update images prune"},
		{"missing --apply", "- --apply", "- --applied", "--apply"},
		{"--max 31", `- "30"`, `- "31"`, "--max 30"},
		{"--if-older-than 24h", "- 55m", "- 24h", "--if-older-than 55m"},
		{"--if-older-than 1h", "- 55m", "- 1h", "--if-older-than 55m"},
		{"missing --registry-token-file", "- --registry-token-file", "- --registry-token", "--registry-token-file"},
		{"token outside its mount", "/run/gt/registry-delete/token", "/run/gt/other/token", "not under a mount"},
		{"missing --keep-digest", "- --keep-digest", "- --keep-digests", "--keep-digest"},
		{"--keep-digest not the image digest", "- sha256:REPLACE-WITH-DAEMON-DIGEST", "- sha256:0000", "--keep-digest"},
		{"token secret not gt-registry-delete", "secretName: gt-registry-delete", "secretName: gt-other", "gt-registry-delete"},
		{"town claim writable at root", "mountPath: /Users/sloan/gt\n                  readOnly: true", "mountPath: /Users/sloan/gt\n                  readOnly: false", "writable"},
		{"town claim writable off .runtime/jobs", "subPath: .runtime/jobs", "subPath: .runtime/logs", "writable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(raw, tc.old) {
				t.Fatalf("%s has no %q to mutate", registryPruneFile, tc.old)
			}
			var doc registryPruneDoc
			if err := yaml.Unmarshal([]byte(strings.Replace(raw, tc.old, tc.new, 1)), &doc); err != nil {
				t.Fatal(err)
			}
			if err := checkRegistryPrune(doc); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("check = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

// registryDeleteProblem returns why obj is refused, or "" when obj is kind and names no gt-registry-delete.
func registryDeleteProblem(t *testing.T, obj any, kind string) string {
	raw, err := yaml.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	switch out := string(raw); {
	case !strings.Contains(out, "kind: "+kind+"\n"):
		return "it is not a " + kind
	case strings.Contains(out, "gt-registry-delete"):
		return "it names Secret gt-registry-delete"
	}
	return ""
}

// daemonValues is goldenValues from deploy/k8s/daemon, which this package cannot import.
func daemonValues(t *testing.T) daemon.Values {
	data, err := os.ReadFile(filepath.FromSlash("../daemon/secrets.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := templates.ParseSecretsManifest(data)
	if err != nil {
		t.Fatalf("parsing the secrets manifest: %v", err)
	}
	return daemon.Values{
		Secrets:                 manifest.Files,
		Image:                   "registry.example.com/gt/gastown-daemon@sha256:" + strings.Repeat("0123456789abcdef", 4),
		ProxyImage:              "registry.example.com/gt/socat@sha256:" + strings.Repeat("fedcba9876543210", 4),
		CPU:                     "2",
		Memory:                  "4Gi",
		OMToken:                 true,
		ForgeHost:               "forgejo:3000",
		CloudCheckKey:           true,
		ConfirmContainerStopped: true,
		HostGatewayIP:           "192.168.5.2",
		Dashboard:               true,
	}
}

// TestRegistryDeleteSecretIsNamedByNoOtherObject refuses a rendered daemon, dashboard or update Job naming gt-registry-delete.
func TestRegistryDeleteSecretIsNamedByNoOtherObject(t *testing.T) {
	t.Parallel()
	m, err := daemon.Build(daemonValues(t))
	if err != nil {
		t.Fatalf("daemon.Build: %v", err)
	}
	job, err := updatejob.Build(updatejob.Values{
		Image:       "forgejo:3000/bot-registry/" + imagevalues.DaemonImage + "@sha256:" + strings.Repeat("0123456789abcdef", 4),
		GreenCommit: strings.Repeat("ab", 20),
		MaxRuntime:  2 * time.Hour,
	})
	if err != nil {
		t.Fatalf("updatejob.Build: %v", err)
	}
	for _, tc := range []struct {
		name, kind string
		obj        any
	}{
		{"daemon", "Deployment", m.Deployment},
		{"dashboard", "Deployment", m.DashboardDeployment},
		{"update Job", "Job", job.Job},
	} {
		if p := registryDeleteProblem(t, tc.obj, tc.kind); p != "" {
			t.Errorf("the rendered %s: %s", tc.name, p)
		}
	}
}

// TestRegistryDeleteProblemRefusesEachCase runs the refusal on a document that mounts the delete Secret and on one of the wrong kind.
func TestRegistryDeleteProblemRefusesEachCase(t *testing.T) {
	t.Parallel()
	mounted := map[string]any{"kind": "Deployment", "volumes": []any{map[string]any{"secret": map[string]any{"secretName": "gt-registry-delete"}}}}
	for _, tc := range []struct {
		name, kind string
		obj        any
		want       string
	}{
		{"names the Secret", "Deployment", mounted, "it names Secret gt-registry-delete"},
		{"wrong kind", "Job", map[string]any{"kind": "Deployment"}, "it is not a Job"},
	} {
		if got := registryDeleteProblem(t, tc.obj, tc.kind); got != tc.want {
			t.Errorf("%s: problem = %q, want %q", tc.name, got, tc.want)
		}
	}
}
