package cmd

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	k8speopleeater "github.com/steveyegge/gastown/deploy/k8s/peopleeater"
)

// peopleEaterRenderConfig is a valid config: the image is a digest reference.
func peopleEaterRenderConfig() k8speopleeater.Config {
	return k8speopleeater.Config{Namespace: "gt", Image: "registry.example/people-eater@sha256:" + strings.Repeat("a", 64), SecretName: "people-eater", ClaimName: "people-eater-data"}
}

// TestTownPeopleEaterRenderWritesEveryDocument: a valid config writes every document Documents
// lists, in its order, and no Secret.
func TestTownPeopleEaterRenderWritesEveryDocument(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	if err := runTownPeopleEaterRender(&out, peopleEaterRenderConfig(), "1Gi", k8sdaemon.DefaultStorageClass); err != nil {
		t.Fatalf("runTownPeopleEaterRender = %v, want nil", err)
	}

	dec := yaml.NewDecoder(&out)
	var kinds []string
	var err error
	for err == nil {
		var head struct {
			Kind string `yaml:"kind"`
		}
		if err = dec.Decode(&head); err == nil {
			kinds = append(kinds, head.Kind)
		}
	}
	if err != io.EOF {
		t.Fatalf("stream does not parse back: %v", err)
	}
	if slices.Contains(kinds, "Secret") {
		t.Errorf("documents = %v, want no Secret", kinds)
	}
	var want []string
	for _, obj := range k8speopleeater.Documents(peopleEaterRenderConfig(), "1Gi", k8sdaemon.DefaultStorageClass) {
		want = append(want, obj.Kind)
	}
	if !slices.Equal(kinds, want) {
		t.Errorf("documents = %v, want %v", kinds, want)
	}
}

// assertPeopleEaterRenderRefused: the call returns the prefixed error and writes no bytes.
func assertPeopleEaterRenderRefused(t *testing.T, c k8speopleeater.Config, size string) {
	t.Helper()
	var out bytes.Buffer
	err := runTownPeopleEaterRender(&out, c, size, k8sdaemon.DefaultStorageClass)
	if err == nil || !strings.HasPrefix(err.Error(), "gt town people-eater-render: ") {
		t.Errorf("runTownPeopleEaterRender = %v, want an error starting %q", err, "gt town people-eater-render: ")
	}
	if out.Len() != 0 {
		t.Errorf("wrote %d bytes on an error, want none", out.Len())
	}
}

// TestTownPeopleEaterRenderRefusesImageByTag: an image given by tag is refused.
func TestTownPeopleEaterRenderRefusesImageByTag(t *testing.T) {
	t.Parallel()
	c := peopleEaterRenderConfig()
	c.Image = "registry.example/people-eater:v1"
	assertPeopleEaterRenderRefused(t, c, "1Gi")
}

// TestTownPeopleEaterRenderRefusesEmptySize: an empty size is refused.
func TestTownPeopleEaterRenderRefusesEmptySize(t *testing.T) {
	t.Parallel()
	assertPeopleEaterRenderRefused(t, peopleEaterRenderConfig(), "")
}

// TestTownPeopleEaterRenderIsRegistered: the command is registered under town and needs --image.
func TestTownPeopleEaterRenderIsRegistered(t *testing.T) {
	t.Parallel()
	cmd := lookupCommand(townCmd, []string{"people-eater-render"})
	if cmd == nil {
		t.Fatal("gt town has no people-eater-render command")
	}
	if cmd != townPeopleEaterRenderCmd {
		t.Fatalf("townCmd people-eater-render resolves to %q; want the people-eater-render command", cmd.Name())
	}
	if err := cmd.ValidateRequiredFlags(); err == nil || !strings.Contains(err.Error(), "image") {
		t.Errorf("ValidateRequiredFlags with no --image = %v, want an error naming it", err)
	}
}
