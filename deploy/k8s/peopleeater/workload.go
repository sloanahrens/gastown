package peopleeater

import (
	"fmt"
	"regexp"
	"strconv"

	"github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// Identity is the uid and gid the pod runs as; SecretDir and DataDir are its mounts, and KeyFile, CallersFile, PricesFile and ClaudeTokenFile are the Secret's four key names.
const (
	Identity        = int64(65532)
	SecretDir       = "/var/run/secrets/people-eater" //nolint:gosec // a directory path, not a credential
	DataDir         = "/var/lib/people-eater"
	KeyFile         = "deepseek-key" //nolint:gosec // a Secret key name, not a credential
	CallersFile     = "callers"
	PricesFile      = "prices"
	ClaudeTokenFile = "claude-token" //nolint:gosec // a Secret key name, not a credential
	ClaudeConfigDir = DataDir + "/claude"
	ClaudeModel     = "sonnet"
	ClaudeTimeout   = "5m0s"
	secretVolume    = "secret"
	dataVolume      = "data"
	tmpVolume       = "tmp"
	healthPath      = "/healthz"
)

var imageRefRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]*@sha256:[0-9a-f]{64}$`)

// Config names the inputs Deployment renders.
type Config struct{ Namespace, Image, SecretName, ClaimName string }

// Validate refuses an empty field or an image that is not a digest reference.
func (c Config) Validate() error {
	for _, f := range []struct{ name, value string }{{"Namespace", c.Namespace}, {"SecretName", c.SecretName}, {"ClaimName", c.ClaimName}} {
		if f.value == "" {
			return fmt.Errorf("Config.%s is empty", f.name)
		}
	}
	if !imageRefRE.MatchString(c.Image) {
		return fmt.Errorf("Config.Image %q: want the image by digest (repo@sha256:<64 lowercase hex>); a tag is refused", c.Image)
	}
	return nil
}
func labels() map[string]string {
	return map[string]string{"app.kubernetes.io/name": Name, "app.kubernetes.io/managed-by": "gt"}
}

// Deployment renders people-eater's Deployment: one replica under Recreate, so two pods never open the SQLite ledger at once.
func Deployment(c Config) daemon.Deployment {
	automount, allowEscalation, readOnlyRoot := false, false, true
	mode := int32(0o440)
	runAs := Identity
	return daemon.Deployment{
		TypeMeta: daemon.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		Metadata: daemon.ObjectMeta{Name: Name, Namespace: c.Namespace, Labels: labels()},
		Spec: daemon.DeploymentSpec{
			Replicas: 1, Strategy: daemon.DeploymentStrategy{Type: "Recreate"},
			Selector: daemon.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": Name}},
			Template: daemon.PodTemplate{
				Metadata: daemon.PodTemplateMeta{Labels: labels()},
				Spec: daemon.PodSpec{
					AutomountServiceAccountToken: &automount,
					SecurityContext:              &daemon.PodSecurityContext{RunAsUser: &runAs, RunAsGroup: &runAs, FSGroup: &runAs},
					Containers: []daemon.Container{{
						Name: Name, Image: c.Image,
						Args:            []string{"serve", "-addr=:" + strconv.Itoa(Port), "-db=" + DataDir + "/ledger.db", "-prices=" + SecretDir + "/" + PricesFile, "-callers=" + SecretDir + "/" + CallersFile, "-key-file=" + SecretDir + "/" + KeyFile, "-exec-dir=" + DataDir + "/exec", "-claude-model=" + ClaudeModel, "-claude-token-file=" + SecretDir + "/" + ClaudeTokenFile, "-claude-config-dir=" + ClaudeConfigDir, "-claude-timeout=" + ClaudeTimeout, "-claude-slots=1", "-claude-fallback"},
						Env:             []daemon.EnvVar{{Name: "HOME", Value: "/tmp"}, {Name: "DISABLE_AUTOUPDATER", Value: "1"}},
						Ports:           []daemon.ContainerPort{{Name: "http", ContainerPort: Port, Protocol: "TCP"}},
						Resources:       &daemon.ContainerResources{Requests: map[string]string{"cpu": "50m", "memory": "128Mi"}, Limits: map[string]string{"memory": "512Mi"}},
						SecurityContext: &daemon.ContainerSecurityContext{AllowPrivilegeEscalation: &allowEscalation, ReadOnlyRootFilesystem: &readOnlyRoot, Capabilities: &daemon.Capabilities{Drop: []string{"ALL"}}},
						VolumeMounts:    []daemon.VolumeMount{{Name: secretVolume, MountPath: SecretDir, ReadOnly: true}, {Name: dataVolume, MountPath: DataDir}, {Name: tmpVolume, MountPath: "/tmp"}},
						ReadinessProbe:  &daemon.Probe{HTTPGet: &daemon.HTTPGetAction{Path: healthPath, Port: Port}},
						LivenessProbe:   &daemon.Probe{HTTPGet: &daemon.HTTPGetAction{Path: healthPath, Port: Port}},
					}},
					Volumes: []daemon.Volume{{Name: secretVolume, Secret: &daemon.SecretVolumeSource{SecretName: c.SecretName, DefaultMode: &mode}}, {Name: dataVolume, PersistentVolumeClaim: &daemon.PVCVolumeSource{ClaimName: c.ClaimName}}, {Name: tmpVolume, EmptyDir: &daemon.EmptyDirVolumeSource{}}},
				},
			},
		},
	}
}
