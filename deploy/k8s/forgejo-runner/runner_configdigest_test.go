package forgejorunner

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"testing"

	"gopkg.in/yaml.v3"
)

// wantConfigDigestAnnotation is the pod template annotation an operator and the
// drift compare see. The test names it as the rendered text does, not through the
// renderer's constant, so a rename fails here.
const wantConfigDigestAnnotation = "gt.dev/config-digest"

// templateAnnotations renders m's Deployment and reads its pod template's
// annotations from the YAML, the form an operator applies, so a builder that
// stops writing them fails here rather than on a struct field.
func templateAnnotations(t *testing.T, m Manifests) map[string]string {
	t.Helper()
	var buf bytes.Buffer
	if err := YAML(&buf, m.Deployment); err != nil {
		t.Fatalf("YAML: %v", err)
	}
	var doc struct {
		Spec struct {
			Template struct {
				Metadata struct {
					Annotations map[string]string `yaml:"annotations"`
				} `yaml:"metadata"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(buf.Bytes(), &doc); err != nil {
		t.Fatalf("decoding the rendered Deployment: %v", err)
	}
	return doc.Spec.Template.Metadata.Annotations
}

// TestRunnerConfigDigestChangesWithConfig: two renders whose config.yml differ
// only in capacity must carry different pod-template digests, so the template
// changes and the Recreate strategy replaces the pod when the ConfigMap's data
// does. Before the annotation exists both reads are empty and equal, which fails
// here.
func TestRunnerConfigDigestChangesWithConfig(t *testing.T) {
	t.Parallel()
	one := goldenValues()
	one.Capacity = 1
	two := goldenValues()
	two.Capacity = 2

	first := templateAnnotations(t, mustBuild(t, one))[wantConfigDigestAnnotation]
	second := templateAnnotations(t, mustBuild(t, two))[wantConfigDigestAnnotation]
	if first == "" || second == "" {
		t.Fatalf("pod template digest = %q and %q, want the annotation on both renders", first, second)
	}
	if first == second {
		t.Errorf("two configs that differ only in capacity carry the same digest %q, so the pod would not roll", first)
	}
}

// TestRunnerConfigDigestIsDeterministic: two renders of the same values must
// carry the same digest, so a roll that changes nothing does not churn the pod.
func TestRunnerConfigDigestIsDeterministic(t *testing.T) {
	t.Parallel()
	v := goldenValues()
	v.Capacity = 2

	first := templateAnnotations(t, mustBuild(t, v))[wantConfigDigestAnnotation]
	second := templateAnnotations(t, mustBuild(t, v))[wantConfigDigestAnnotation]
	if first == "" {
		t.Fatalf("pod template digest is empty, want a digest")
	}
	if first != second {
		t.Errorf("two renders of the same values carry %q and %q, want the same digest", first, second)
	}
}

// TestRunnerConfigDigestOnBothRunners: the control and the aux runner are built
// by the same Build, so both renders must carry the annotation.
func TestRunnerConfigDigestOnBothRunners(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		values func() (Values, error)
	}{
		{name: "control", values: ControlValues},
		{name: "aux", values: AuxValues},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, err := tc.values()
			if err != nil {
				t.Fatalf("reading the %s values: %v", tc.name, err)
			}
			if got := templateAnnotations(t, mustBuild(t, v))[wantConfigDigestAnnotation]; got == "" {
				t.Errorf("the %s render carries no %q annotation", tc.name, wantConfigDigestAnnotation)
			}
		})
	}
}

// TestRunnerConfigDigestMatchesConfigMap: the annotation is the digest of the
// exact bytes the ConfigMap carries, so there is no second source for the config
// and a change to the rendered config.yml always changes the digest.
func TestRunnerConfigDigestMatchesConfigMap(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues())
	got := templateAnnotations(t, m)[wantConfigDigestAnnotation]
	want := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(m.ConfigMap.Data[configKey])))
	if got != want {
		t.Errorf("pod template digest = %q, want the sha256 of the ConfigMap's %s: %q", got, configKey, want)
	}
}
