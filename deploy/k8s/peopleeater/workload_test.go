package peopleeater

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/deploy/k8s/daemon"
)

const testImage = "registry.example.com/gt/people-eater@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func testConfig() Config {
	return Config{Namespace: "gt", Image: testImage, SecretName: "people-eater-secrets", ClaimName: "people-eater-data"}
}

// TestDeployment holds the rendered Deployment's workload, identity, storage, probes and resources to the spec.
func TestDeployment(t *testing.T) {
	t.Parallel()
	c := testConfig()
	d := Deployment(c)
	if len(d.Spec.Template.Spec.Containers) != 1 {
		t.Fatalf("Deployment has %d containers, want 1", len(d.Spec.Template.Spec.Containers))
	}
	pod, ct := d.Spec.Template.Spec, d.Spec.Template.Spec.Containers[0]
	wantLabels := map[string]string{"app.kubernetes.io/name": Name, "app.kubernetes.io/managed-by": "gt"}
	mount := func(path string) (daemon.VolumeMount, *daemon.Volume) {
		for _, m := range ct.VolumeMounts {
			for i := range pod.Volumes {
				if m.MountPath == path && pod.Volumes[i].Name == m.Name {
					return m, &pod.Volumes[i]
				}
			}
		}
		return daemon.VolumeMount{}, nil
	}
	sm, sv := mount(SecretDir)
	dm, dv := mount(DataDir)
	tm, tv := mount("/tmp")
	sc, cs := pod.SecurityContext, ct.SecurityContext
	argValue := func(prefix string) string {
		for _, a := range ct.Args {
			if v, ok := strings.CutPrefix(a, prefix); ok {
				return v
			}
		}
		return ""
	}
	tokenFile, tokenUnderMount := strings.CutPrefix(argValue("-claude-token-file="), SecretDir+"/")
	tokenFree, hasFallback, hasModel := true, slices.Contains(ct.Args, "-claude-fallback"), slices.ContainsFunc(ct.Args, func(a string) bool { return strings.HasPrefix(a, "-claude-model=") })
	for _, a := range ct.Args {
		_, v, _ := strings.Cut(a, "=")
		if a == ClaudeTokenFile || v == ClaudeTokenFile || strings.Contains(a, "sk-ant") {
			tokenFree = false
		}
	}
	rows := []struct {
		name string
		ok   bool
	}{
		{"workload", d.APIVersion == "apps/v1" && d.Kind == "Deployment" && d.Metadata.Name == Name && d.Metadata.Namespace == c.Namespace && d.Spec.Replicas == 1 && d.Spec.Strategy.Type == "Recreate" && d.Spec.Strategy.RollingUpdate == nil && maps.Equal(d.Metadata.Labels, wantLabels) && maps.Equal(d.Spec.Template.Metadata.Labels, wantLabels) && maps.Equal(d.Spec.Selector.MatchLabels, map[string]string{"app.kubernetes.io/name": Name}) && ct.Name == Name && ct.Image == c.Image && len(ct.Ports) == 1 && ct.Ports[0].ContainerPort == Port && ct.Ports[0].Protocol == "TCP" && slices.Equal(ct.Args, []string{"serve", "-addr=:8080", "-db=/var/lib/people-eater/ledger.db", "-prices=/var/run/secrets/people-eater/prices", "-callers=/var/run/secrets/people-eater/callers", "-key-file=/var/run/secrets/people-eater/deepseek-key", "-exec-dir=/var/lib/people-eater/exec", "-claude-model=sonnet", "-claude-token-file=/var/run/secrets/people-eater/claude-token", "-claude-config-dir=/var/lib/people-eater/claude", "-claude-timeout=5m0s", "-claude-slots=1", "-claude-fallback"}) && ct.Resources != nil && maps.Equal(ct.Resources.Requests, map[string]string{"cpu": "50m", "memory": "128Mi"}) && maps.Equal(ct.Resources.Limits, map[string]string{"memory": "512Mi"})},
		{"claude", tokenUnderMount && tokenFile == ClaudeTokenFile && slices.Equal(ct.Env, []daemon.EnvVar{{Name: "HOME", Value: "/tmp"}, {Name: "DISABLE_AUTOUPDATER", Value: "1"}}) && tokenFree && (!hasFallback || hasModel) && slices.Contains(ct.Args, "-key-file="+SecretDir+"/"+KeyFile)},
		{"identity", pod.AutomountServiceAccountToken != nil && !*pod.AutomountServiceAccountToken && sc != nil && sc.RunAsUser != nil && *sc.RunAsUser == Identity && sc.RunAsGroup != nil && *sc.RunAsGroup == Identity && sc.FSGroup != nil && *sc.FSGroup == Identity && cs != nil && cs.AllowPrivilegeEscalation != nil && !*cs.AllowPrivilegeEscalation && cs.ReadOnlyRootFilesystem != nil && *cs.ReadOnlyRootFilesystem && cs.Capabilities != nil && slices.Equal(cs.Capabilities.Drop, []string{"ALL"})},
		{"storage and probes", sm.MountPath == SecretDir && sm.ReadOnly && sv != nil && sv.Secret != nil && sv.Secret.SecretName == c.SecretName && sv.Secret.DefaultMode != nil && *sv.Secret.DefaultMode == 0o440 && dm.MountPath == DataDir && !dm.ReadOnly && dv != nil && dv.PersistentVolumeClaim != nil && dv.PersistentVolumeClaim.ClaimName == c.ClaimName && tm.MountPath == "/tmp" && !tm.ReadOnly && tv != nil && tv.EmptyDir != nil && ct.ReadinessProbe != nil && ct.ReadinessProbe.HTTPGet != nil && ct.ReadinessProbe.HTTPGet.Path == "/healthz" && ct.ReadinessProbe.HTTPGet.Port == Port && ct.LivenessProbe != nil && ct.LivenessProbe.HTTPGet != nil && ct.LivenessProbe.HTTPGet.Path == "/healthz" && ct.LivenessProbe.HTTPGet.Port == Port},
	}
	for _, row := range rows {
		if !row.ok {
			t.Errorf("%s: Deployment(%+v) = %+v", row.name, c, d)
		}
	}
}

// TestValidate holds each refused Config field and the accepted digest to the validation contract.
func TestValidate(t *testing.T) {
	t.Parallel()
	if err := testConfig().Validate(); err != nil {
		t.Errorf("Validate() with a full digest = %v, want nil", err)
	}
	tests := []struct {
		name  string
		mut   func(*Config)
		field string
	}{
		{"empty namespace", func(c *Config) { c.Namespace = "" }, "Config.Namespace"},
		{"empty secret name", func(c *Config) { c.SecretName = "" }, "Config.SecretName"},
		{"empty claim name", func(c *Config) { c.ClaimName = "" }, "Config.ClaimName"},
		{"image with a tag", func(c *Config) { c.Image = "registry.example.com/gt/people-eater:latest" }, "Config.Image"},
		{"image with a short digest", func(c *Config) { c.Image = "registry.example.com/gt/people-eater@sha256:abc" }, "Config.Image"},
		{"empty image", func(c *Config) { c.Image = "" }, "Config.Image"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := testConfig()
			tc.mut(&c)
			err := c.Validate()
			if err == nil {
				t.Fatalf("Validate() = nil, want an error naming %s", tc.field)
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Errorf("Validate() = %q, want it to name %s", err, tc.field)
			}
		})
	}
}
