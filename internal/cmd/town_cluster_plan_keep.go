package cmd

import (
	"errors"
	"fmt"
	"slices"

	"gopkg.in/yaml.v3"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	k8speopleeater "github.com/steveyegge/gastown/deploy/k8s/peopleeater"
)

// planKeepsLiveImages reports whether the plan keeps the live image of a rendered object.
// gt-update rolls the other Deployments and CronJobs, but nothing rolls the people-eater
// Deployment or its funnel CronJob, so the plan applies their rendered image.
func planKeepsLiveImages(read planLiveDeployment, runner bool) bool {
	if runner {
		return false
	}
	switch read.Kind {
	case "Deployment":
		return read.Name != k8speopleeater.Name
	case "CronJob":
		return read.Name != k8speopleeater.FunnelName
	}
	return false
}

// planCountsAsRoll reports whether a plan object is an image roll the gt-update Job owns:
// a phase-W Deployment whose live image the plan keeps. The runner and the people-eater
// Deployment keep their rendered image, so the plan applies it and no roll is counted.
func planCountsAsRoll(read planLiveDeployment, phase string, runner bool) bool {
	return phase == planPhaseWorkloads && read.Kind == "Deployment" && planKeepsLiveImages(read, runner)
}

// planKeepLiveImages replaces in body every container image and the gastown.dev/polecat-image
// annotation the live Deployment or CronJob runs, returning one line per value kept; rolls belong to gt-update.
// It is called only for objects planKeepsLiveImages accepts.
// An absent or identical live object returns body with no line, and an unreadable one is an error.
func planKeepLiveImages(body []byte, live map[string]any, absent bool) ([]byte, []string, error) {
	if absent {
		return body, nil, nil
	}
	var rendered map[string]any
	if err := yaml.Unmarshal(body, &rendered); err != nil {
		return nil, nil, fmt.Errorf("cannot read the rendered Deployment: %w", err)
	}
	kind := "Deployment"
	if rawKind, _ := rendered["kind"].(string); rawKind == "CronJob" {
		kind = rawKind
	}
	renderedPod, renderedPodErr := planPodObject(rendered, kind)
	livePod, livePodErr := planPodObject(live, kind)
	if err := errors.Join(renderedPodErr, livePodErr); err != nil {
		return nil, nil, err
	}
	renderedImages, renderedImagesErr := planContainerImages(renderedPod)
	liveImages, liveImagesErr := planContainerImages(livePod)
	renderedPolecat, renderedPolecatErr := planPolecatImage(renderedPod)
	livePolecat, livePolecatErr := planPolecatImage(livePod)
	if err := errors.Join(renderedImagesErr, liveImagesErr, renderedPolecatErr, livePolecatErr); err != nil {
		return nil, nil, err
	}
	metadata, _ := rendered["metadata"].(map[string]any)
	namespace, _ := metadata["namespace"].(string)
	name, _ := metadata["name"].(string)
	// planContainerImages validated the pod spec, each entry object and its name.
	pod, _, _ := planNestedObject(renderedPod, "spec", "template", "spec")
	var lines []string
	for _, list := range []string{"initContainers", "containers", "ephemeralContainers"} {
		entries, _ := pod[list].([]any)
		for _, raw := range entries {
			entry := raw.(map[string]any)
			key := list + "/" + entry["name"].(string)
			if liveImage, ok := liveImages[key]; ok && liveImage != renderedImages[key] {
				entry["image"] = liveImage
				lines = append(lines, fmt.Sprintf(planKeptImageFormat, kind, namespace, name, key, liveImage))
			}
		}
	}
	// An annotation only one side has leaves the rendered side; planPolecatImage validated it.
	if renderedPolecat != "" && livePolecat != "" && renderedPolecat != livePolecat {
		annotations, _, _ := planNestedObject(renderedPod, "spec", "template", "metadata", "annotations")
		annotations[k8sdaemon.PolecatImageAnnotation] = livePolecat
		lines = append(lines, fmt.Sprintf(planKeptImageFormat, kind, namespace, name, k8sdaemon.PolecatImageAnnotation, livePolecat))
	}
	if len(lines) == 0 {
		return body, nil, nil
	}
	slices.Sort(lines)
	// rendered was decoded from YAML, so yaml.Marshal can write every value in it.
	out, _ := yaml.Marshal(rendered)
	return out, lines, nil
}

// planPodObject is the object holding a workload's pod template: the doc itself, or a CronJob's
// spec.jobTemplate, which has the same spec.template.spec shape.
func planPodObject(doc map[string]any, kind string) (map[string]any, error) {
	if kind != "CronJob" {
		return doc, nil
	}
	jobTemplate, ok, err := planNestedObject(doc, "spec", "jobTemplate")
	if err == nil && !ok {
		err = errors.New("the CronJob has no spec.jobTemplate, so its container images cannot be read")
	}
	return jobTemplate, err
}

// planKeptImageFormat is the plan's line for one image kept from the live object.
const planKeptImageFormat = "kept the live image: %s %s/%s %s %s"
