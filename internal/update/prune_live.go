package update

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/imagevalues"
)

// pruneLiveContainer is one entry of a workload's containers or initContainers.
type pruneLiveContainer struct {
	Image string `json:"image"`
}

// pruneLivePod is a Pod's container set, or the pod template a workload runs.
type pruneLivePod struct {
	Containers     []pruneLiveContainer `json:"containers"`
	InitContainers []pruneLiveContainer `json:"initContainers"`
}

// pruneLivePodTemplate is the template field of a Deployment, Job or CronJob.
type pruneLivePodTemplate struct {
	Spec pruneLivePod `json:"spec"`
}

// pruneLiveJobTemplate is a CronJob's job template, whose pod template is at
// spec.template.
type pruneLiveJobTemplate struct {
	Template pruneLivePodTemplate `json:"template"`
}

// pruneLiveObject is the part of a Deployment, CronJob, Job or Pod the prune
// reads: the kind and name it is reported by, the container set at that kind's
// path, and the status that says whether it is finished.
type pruneLiveObject struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		pruneLivePod
		Template    pruneLivePodTemplate `json:"template"`
		JobTemplate struct {
			Spec pruneLiveJobTemplate `json:"spec"`
		} `json:"jobTemplate"`
	} `json:"spec"`
	Status struct {
		Phase      string `json:"phase"`
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

// PruneLiveDigests returns, for each sha256 digest a live workload of the gt
// namespace names, the first `<Kind>/<name>` in sorted order that names it, from
// `kubectl -n gt get deployment,cronjob,job,pod -o json`. Only the repositories
// in pruneImages count. It refuses, with a nil map, a listing it cannot read in
// full or one that names no gastown digest.
func PruneLiveDigests(listing []byte) (map[string]string, error) {
	if !json.Valid(listing) {
		return nil, fmt.Errorf("%w: the listing does not parse as JSON", ErrPruneRefused)
	}
	var doc struct {
		Kind  string            `json:"kind"`
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(listing, &doc); err != nil {
		return nil, fmt.Errorf("%w: the document does not decode: %v", ErrPruneRefused, err)
	}
	if doc.Kind != "List" {
		return nil, fmt.Errorf("%w: the document is a %q, not a List", ErrPruneRefused, doc.Kind)
	}
	digests := map[string]string{}
	deployments := 0
	for _, raw := range doc.Items {
		var obj pruneLiveObject
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, fmt.Errorf("%w: an item does not decode: %v", ErrPruneRefused, err)
		}
		switch obj.Kind {
		case "Deployment", "CronJob", "Job", "Pod":
		default:
			return nil, fmt.Errorf("%w: %s %q is not a Deployment, CronJob, Job or Pod", ErrPruneRefused, obj.Kind, obj.Metadata.Name)
		}
		if obj.Metadata.Name == "" {
			return nil, fmt.Errorf("%w: a %s has no name", ErrPruneRefused, obj.Kind)
		}
		if obj.Kind == "Deployment" {
			deployments++
		}
		// A finished object's image is not pulled again, so it spares no digest.
		if obj.finished() {
			continue
		}
		spec := obj.podSpec()
		if len(spec.Containers)+len(spec.InitContainers) == 0 {
			return nil, fmt.Errorf("%w: %s %q has no container", ErrPruneRefused, obj.Kind, obj.Metadata.Name)
		}
		for _, c := range append(spec.Containers, spec.InitContainers...) {
			if c.Image == "" {
				return nil, fmt.Errorf("%w: %s %q has a container with no image", ErrPruneRefused, obj.Kind, obj.Metadata.Name)
			}
			if !isPruneLiveImage(c.Image) {
				continue
			}
			digest, ok := pruneLiveDigest(c.Image)
			if !ok {
				return nil, fmt.Errorf("%w: %s %q runs a gastown image with no sha256 digest", ErrPruneRefused, obj.Kind, obj.Metadata.Name)
			}
			owner := obj.Kind + "/" + obj.Metadata.Name
			if first, seen := digests[digest]; !seen || owner < first {
				digests[digest] = owner
			}
		}
	}
	if deployments == 0 {
		return nil, fmt.Errorf("%w: the listing has no Deployment", ErrPruneRefused)
	}
	if len(digests) == 0 {
		return nil, fmt.Errorf("%w: the listing names no gastown image digest", ErrPruneRefused)
	}
	return digests, nil
}

// finished reports whether obj's image is not pulled again: a Job whose Complete
// or Failed condition is "True", or a Pod that is Succeeded or Failed.
func (o pruneLiveObject) finished() bool {
	switch o.Kind {
	case "Job":
		for _, c := range o.Status.Conditions {
			if (c.Type == "Complete" || c.Type == "Failed") && c.Status == "True" {
				return true
			}
		}
	case "Pod":
		return o.Status.Phase == "Succeeded" || o.Status.Phase == "Failed"
	}
	return false
}

// podSpec is the container set at obj's kind's path: a Pod's own spec, a
// Deployment's or Job's pod template, or a CronJob's job template's pod
// template.
func (o pruneLiveObject) podSpec() pruneLivePod {
	switch o.Kind {
	case "Deployment", "Job":
		return o.Spec.Template.Spec
	case "CronJob":
		return o.Spec.JobTemplate.Spec.Template.Spec
	}
	return o.Spec.pruneLivePod
}

// isPruneLiveImage reports whether image's repository is one pruneImages names,
// comparing the last path segment after its digest and any tag are dropped.
func isPruneLiveImage(image string) bool {
	if i := strings.IndexByte(image, '@'); i >= 0 {
		image = image[:i]
	}
	if i := strings.LastIndexByte(image, '/'); i >= 0 {
		image = image[i+1:]
	}
	if i := strings.IndexByte(image, ':'); i >= 0 {
		image = image[:i]
	}
	for _, name := range pruneImages {
		if image == name {
			return true
		}
	}
	return false
}

// pruneLiveDigest is the valid sha256 digest at the end of image, and whether it
// has one.
func pruneLiveDigest(image string) (string, bool) {
	i := strings.LastIndex(image, "sha256:")
	if i < 0 {
		return "", false
	}
	d := image[i:]
	return d, imagevalues.ValidDigest(d)
}
