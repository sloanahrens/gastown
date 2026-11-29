package k8s

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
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
						AutomountServiceAccountToken *bool `yaml:"automountServiceAccountToken"`
						Containers                   []struct {
							Image        string   `yaml:"image"`
							Args         []string `yaml:"args"`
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
	if !d.Spec.Suspend {
		return errors.New("spec.suspend is false, want true")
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
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		return errors.New("automountServiceAccountToken is not false: the pod would mount a ServiceAccount token")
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
	for _, f := range [][2]string{{"--max", "30"}, {"--if-older-than", "24h"}} {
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
	if docs := splitDocuments(readRegistryPrune(t)); len(docs) != 1 {
		t.Fatalf("%s holds %d documents, want 1", registryPruneFile, len(docs))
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

func TestRegistryPruneIsSuspended(t *testing.T) {
	t.Parallel()
	var doc registryPruneDoc
	if err := yaml.Unmarshal(readRegistryPrune(t), &doc); err != nil {
		t.Fatalf("%s is not a YAML object: %v", registryPruneFile, err)
	}
	if !doc.Spec.Suspend {
		t.Fatalf("%s spec.suspend is false, want true: the overseer switches it on after the dry run", registryPruneFile)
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
		{"suspend false", "suspend: true", "suspend: false", "spec.suspend"},
		{"concurrency Allow", "concurrencyPolicy: Forbid", "concurrencyPolicy: Allow", "concurrencyPolicy"},
		{"backoffLimit 6", "backoffLimit: 0", "backoffLimit: 6", "backoffLimit"},
		{"deadline 3600", "activeDeadlineSeconds: 900", "activeDeadlineSeconds: 3600", "activeDeadlineSeconds"},
		{"token automounted", "automountServiceAccountToken: false", "automountServiceAccountToken: true", "automountServiceAccountToken"},
		{"second container", "          volumes:\n", "            - name: extra\n              image: forgejo:3000/x@sha256:0\n          volumes:\n", "containers"},
		{"command not prune", "- prune\n", "- purge\n", "update images prune"},
		{"missing --apply", "- --apply", "- --applied", "--apply"},
		{"--max 31", `- "30"`, `- "31"`, "--max 30"},
		{"--if-older-than 25h", "- 24h", "- 25h", "--if-older-than 24h"},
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
