package cmd

import (
	"bytes"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

func planKeepDoc(polecat, initImage, containerImage, ephemeralImage string) map[string]any {
	template := map[string]any{"spec": map[string]any{
		"initContainers":      []any{map[string]any{"name": "setup", "image": initImage}},
		"containers":          []any{map[string]any{"name": "gt", "image": containerImage}},
		"ephemeralContainers": []any{map[string]any{"name": "debug", "image": ephemeralImage}},
	}}
	if polecat != "" {
		template["metadata"] = map[string]any{"annotations": map[string]any{k8sdaemon.PolecatImageAnnotation: polecat}}
	}
	return map[string]any{"kind": "Deployment", "metadata": map[string]any{"namespace": "gastown", "name": "gt"}, "spec": map[string]any{"template": template}}
}
func planKeepYAML(t *testing.T, doc map[string]any) []byte {
	t.Helper()
	body, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("yaml.Marshal(): %v", err)
	}
	return body
}

// TestPlanKeepLiveImages keeps a differing container and annotation, each with its line.
func TestPlanKeepLiveImages(t *testing.T) {
	t.Parallel()
	body := planKeepYAML(t, planKeepDoc("polecat:rendered", "setup:rendered", "gt:rendered", "debug:rendered"))
	live := planKeepDoc("polecat:live", "setup:live", "gt:live", "debug:live")
	got, lines, err := planKeepLiveImages(body, live, false)
	want := []string{
		"kept the live image: Deployment gastown/gt containers/gt gt:live",
		"kept the live image: Deployment gastown/gt ephemeralContainers/debug debug:live",
		"kept the live image: Deployment gastown/gt gastown.dev/polecat-image polecat:live",
		"kept the live image: Deployment gastown/gt initContainers/setup setup:live",
	}
	if err != nil || !slices.Equal(lines, want) {
		t.Fatalf("planKeepLiveImages() = %v, %v, want %v", lines, err, want)
	}
	if bytes.Contains(got, []byte("gt:rendered")) || !bytes.Contains(got, []byte("gt:live")) || !bytes.Contains(got, []byte("polecat:live")) {
		t.Fatal("the plan's bytes did not take the live container image and annotation")
	}
}

func TestPlanKeepLiveImagesUnchanged(t *testing.T) {
	t.Parallel()
	same := planKeepDoc("polecat:same", "setup:same", "gt:same", "debug:same")
	body := planKeepYAML(t, same)
	for _, live := range []map[string]any{nil, same} {
		got, lines, err := planKeepLiveImages(body, live, live == nil)
		if err != nil || len(lines) > 0 || !bytes.Equal(got, body) {
			t.Fatalf("planKeepLiveImages(%v) = %v, %v, want the input and no line", live == nil, lines, err)
		}
	}
}

// TestPlanKeepLiveImagesUnreadable errors for a document, a live object and an image list it cannot read.
func TestPlanKeepLiveImagesUnreadable(t *testing.T) {
	t.Parallel()
	good := planKeepDoc("", "setup:same", "gt:same", "debug:same")
	body := planKeepYAML(t, good)
	badList := map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": "gt"}}}}
	badAnnotation := map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{"annotations": map[string]any{k8sdaemon.PolecatImageAnnotation: 7}}, "spec": map[string]any{"containers": []any{map[string]any{"name": "gt", "image": "gt:same"}}}}}}
	for _, tc := range []struct {
		body []byte
		live map[string]any
	}{
		{[]byte("kind: [\n"), good},
		{planKeepYAML(t, badList), good},
		{body, badList},
		{planKeepYAML(t, badAnnotation), good},
		{body, badAnnotation},
	} {
		if _, lines, err := planKeepLiveImages(tc.body, tc.live, false); err == nil || len(lines) > 0 {
			t.Fatalf("planKeepLiveImages() = %v, %v, want an error", lines, err)
		}
	}
}
