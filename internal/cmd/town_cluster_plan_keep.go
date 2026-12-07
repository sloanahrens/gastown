package cmd

import (
	"errors"
	"fmt"
	"slices"

	"gopkg.in/yaml.v3"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// planKeepLiveImages replaces in body every container image and the gastown.dev/polecat-image
// annotation the live Deployment runs, returning one line per value kept; rolls belong to gt-update.
// An absent or identical live object returns body with no line, and an unreadable one is an error.
func planKeepLiveImages(body []byte, live map[string]any, absent bool) ([]byte, []string, error) {
	if absent {
		return body, nil, nil
	}
	var rendered map[string]any
	if err := yaml.Unmarshal(body, &rendered); err != nil {
		return nil, nil, fmt.Errorf("cannot read the rendered Deployment: %w", err)
	}
	renderedImages, renderedImagesErr := planContainerImages(rendered)
	liveImages, liveImagesErr := planContainerImages(live)
	renderedPolecat, renderedPolecatErr := planPolecatImage(rendered)
	livePolecat, livePolecatErr := planPolecatImage(live)
	if err := errors.Join(renderedImagesErr, liveImagesErr, renderedPolecatErr, livePolecatErr); err != nil {
		return nil, nil, err
	}
	metadata, _ := rendered["metadata"].(map[string]any)
	namespace, _ := metadata["namespace"].(string)
	name, _ := metadata["name"].(string)
	// planContainerImages validated the pod spec, each entry object and its name.
	pod, _, _ := planNestedObject(rendered, "spec", "template", "spec")
	var lines []string
	for _, list := range []string{"initContainers", "containers", "ephemeralContainers"} {
		entries, _ := pod[list].([]any)
		for _, raw := range entries {
			entry := raw.(map[string]any)
			key := list + "/" + entry["name"].(string)
			if liveImage, ok := liveImages[key]; ok && liveImage != renderedImages[key] {
				entry["image"] = liveImage
				lines = append(lines, fmt.Sprintf(planKeptImageFormat, namespace, name, key, liveImage))
			}
		}
	}
	// An annotation only one side has leaves the rendered side; planPolecatImage validated it.
	if renderedPolecat != "" && livePolecat != "" && renderedPolecat != livePolecat {
		annotations, _, _ := planNestedObject(rendered, "spec", "template", "metadata", "annotations")
		annotations[k8sdaemon.PolecatImageAnnotation] = livePolecat
		lines = append(lines, fmt.Sprintf(planKeptImageFormat, namespace, name, k8sdaemon.PolecatImageAnnotation, livePolecat))
	}
	if len(lines) == 0 {
		return body, nil, nil
	}
	slices.Sort(lines)
	// rendered was decoded from YAML, so yaml.Marshal can write every value in it.
	out, _ := yaml.Marshal(rendered)
	return out, lines, nil
}

// planKeptImageFormat is the plan's line for one image kept from the live object.
const planKeptImageFormat = "kept the live image: Deployment %s/%s %s %s"
