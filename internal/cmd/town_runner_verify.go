package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	forgejorunner "github.com/steveyegge/gastown/deploy/k8s/forgejo-runner"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/update"
	"gopkg.in/yaml.v3"
)

// engineReadWait bounds one read of the runner's engine: a kubectl exec under
// the roll's deadline-less signal context, which would otherwise hold the
// landing hold open (gt-wvicts).
const engineReadWait = 30 * time.Second

// capacityReadWait bounds the sweep preflight's one cluster listing, which runs
// under the same deadline-less signal context (gt-q6sarm).
const capacityReadWait = 30 * time.Second

// sweepPreflightSeam is the seam a runnerApplier carries for the tier sweep's
// capacity preflight. It is an alias, so town_runner.go names the seam without
// importing sweeprunner.
type sweepPreflightSeam = func() *sweeprunner.Preflight

// Verify checks the live runner against its render: each label whose image has
// no registry host must be held by the engine, and a label on a registry host
// is not checked (gt-wvicts). It then checks that the tier sweep Job still fits
// beside the control plane's requests (gt-q6sarm).
func (a runnerApplier) Verify(ctx context.Context) ([]string, error) {
	if a.kubectl == nil {
		return nil, errors.New("no cluster client is wired, so the runner's images cannot be checked")
	}
	m, err := a.manifests()
	if err != nil {
		return nil, err
	}
	labels, err := runnerConfigLabels(m.ConfigMap)
	if err != nil {
		return nil, err
	}
	e, err := engineForDeployment(m.Deployment)
	if err != nil {
		return nil, err
	}
	lines := make([]string, 0, len(labels)+1)
	for _, label := range labels {
		name, image, err := runnerLabelImage(label)
		if err != nil {
			return nil, err
		}
		line, err := e.checkImage(ctx, a.kubectl, name, image)
		if err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	line, err := a.checkSweepCapacity(ctx)
	if err != nil {
		return nil, err
	}
	return append(lines, line), nil
}

// checkSweepCapacity runs the sweep preflight's Step through the applier's kubectl
// seam and judges its listing with the preflight's own Read, so the Job's amount
// and tolerations come from the sweep plan and are never copied here. A decline
// is an error carrying the report's own line. A check that did not answer is an
// error too, never a pass (gt-q6sarm).
func (a runnerApplier) checkSweepCapacity(ctx context.Context) (string, error) {
	if a.sweepPreflight == nil {
		return "", errors.New("the sweep capacity preflight is not wired, so the roll cannot check that the tier sweep Job fits beside the control plane")
	}
	pre := a.sweepPreflight()
	if pre == nil || pre.Read == nil {
		return "", errors.New("the sweep capacity preflight names no listing reader, so the roll cannot check that the tier sweep Job fits")
	}
	argv := pre.Step.Argv
	if len(argv) == 0 {
		return "", errors.New("the sweep capacity preflight names no command to read the cluster, so the roll cannot check that the tier sweep Job fits")
	}
	if argv[0] != "kubectl" {
		return "", fmt.Errorf("the sweep capacity preflight reads the cluster with %q, not kubectl, so the roll cannot check the tier sweep Job", argv[0])
	}
	ctx, cancel := context.WithTimeout(withRunStdin(ctx, pre.Step.Stdin), capacityReadWait)
	defer cancel()
	out, exit, err := a.kubectl(ctx, "", nil, argv[0], argv[1:]...)
	if err != nil {
		return "", fmt.Errorf("the sweep capacity preflight could not run its cluster read: %w", err)
	}
	if exit != 0 {
		return "", fmt.Errorf("the sweep capacity preflight's cluster read exited %d, so the node listing is unread", exit)
	}
	listing, err := withoutSweepPods([]byte(out))
	if err != nil {
		return "", fmt.Errorf("the sweep capacity preflight could not read the node listing: %w", err)
	}
	report, err := pre.Read(listing)
	var noRoom *sweeprunner.NoRoomError
	switch {
	case errors.As(err, &noRoom):
		return "", fmt.Errorf("the tier sweep Job does not fit beside the control plane: %w", err)
	case err != nil:
		return "", fmt.Errorf("the sweep capacity preflight could not read the node listing: %w", err)
	}
	return "tier sweep capacity: " + report.String(), nil
}

// withoutSweepPods drops the tier sweep's pods from the node listing, so Verify
// judges the next sweep Job's room rather than the running one's. A listing it
// cannot parse is an error, never a pass (gt-furw1j).
func withoutSweepPods(stdout []byte) ([]byte, error) {
	var listing struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(stdout, &listing); err != nil {
		return nil, err
	}
	kept := make([]json.RawMessage, 0, len(listing.Items))
	for _, raw := range listing.Items {
		var item struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Namespace string `json:"namespace"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		if item.Kind != "Pod" || item.Metadata.Namespace != config.DefaultSweepNamespace {
			kept = append(kept, raw)
		}
	}
	return json.Marshal(struct {
		Items []json.RawMessage `json:"items"`
	}{Items: kept})
}

// runnerConfigLabels is the labels the rendered ConfigMap carries, decoded from
// its one data value, so a ConfigMap that renders none refuses rather than
// checking nothing.
func runnerConfigLabels(cm forgejorunner.ConfigMap) ([]string, error) {
	if len(cm.Data) != 1 {
		return nil, fmt.Errorf("the rendered ConfigMap %s holds %d data keys; want the runner config alone", cm.Metadata.Name, len(cm.Data))
	}
	var doc struct {
		Runner struct {
			Labels []string `yaml:"labels"`
		} `yaml:"runner"`
	}
	for _, config := range cm.Data {
		if err := yaml.Unmarshal([]byte(config), &doc); err != nil {
			return nil, fmt.Errorf("reading the rendered runner config: %w", err)
		}
	}
	if len(doc.Runner.Labels) == 0 {
		return nil, errors.New("the rendered runner config names no labels, so no image can be checked")
	}
	return doc.Runner.Labels, nil
}

// runnerLabelImage splits a rendered "name:docker://image" label. A label the
// render should never produce is refused, never skipped.
func runnerLabelImage(label string) (string, string, error) {
	name, ref, ok := strings.Cut(label, ":")
	if !ok || name == "" {
		return "", "", fmt.Errorf("the runner label %q names no image; want name:docker://image", label)
	}
	image, ok := strings.CutPrefix(ref, "docker://")
	if !ok || image == "" {
		return "", "", fmt.Errorf("the runner label %q names no docker:// image; want name:docker://image", label)
	}
	return name, image, nil
}

// imageRegistryHost is the registry host an image names, or "" for none: docker
// reads the first path component as one when it holds a dot or a port, or is
// localhost.
func imageRegistryHost(image string) string {
	first, _, ok := strings.Cut(image, "/")
	if ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		return first
	}
	return ""
}

// runnerEngineSidecar is the pod the checks run in.
type runnerEngineSidecar struct {
	namespace, deployment, container, cli, image string
}

// engineForDeployment reads the sidecar and the CLI its image provides from the
// render; one naming no Deployment, namespace or engine container is refused.
func engineForDeployment(d forgejorunner.Deployment) (runnerEngineSidecar, error) {
	e := runnerEngineSidecar{namespace: d.Metadata.Namespace, deployment: d.Metadata.Name, container: forgejorunner.DindContainerName}
	if e.namespace == "" || e.deployment == "" {
		return runnerEngineSidecar{}, fmt.Errorf("the rendered Deployment is named %q in namespace %q, so the engine cannot be reached", e.deployment, e.namespace)
	}
	for _, c := range d.Spec.Template.Spec.InitContainers {
		if c.Name == forgejorunner.DindContainerName {
			e.image, e.cli = c.Image, engineCLI(c.Image)
		}
	}
	if e.cli == "" {
		return runnerEngineSidecar{}, errors.New("the rendered Deployment has no engine sidecar image, so its CLI cannot be named")
	}
	return e, nil
}

// engineCLI is the command the engine's image provides: its repository's last
// path component, "docker" for data.forgejo.org/oci/docker:dind.
func engineCLI(image string) string {
	if at := strings.Index(image, "@"); at >= 0 {
		image = image[:at]
	}
	image = image[strings.LastIndex(image, "/")+1:]
	if colon := strings.LastIndex(image, ":"); colon >= 0 {
		image = image[:colon]
	}
	return image
}

// execEngine runs one engine command in the sidecar, returning its exit status
// apart from the error so a command that refused is told from one that did not
// run.
func (e runnerEngineSidecar) execEngine(ctx context.Context, kubectl update.RunFunc, args ...string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, engineReadWait)
	defer cancel()
	argv := append([]string{"exec", "-n", e.namespace, "deploy/" + e.deployment, "-c", e.container, "--", e.cli}, args...)
	_, exit, err := kubectl(ctx, "", nil, "kubectl", argv...)
	return exit, err
}

// checkImage answers for one label. An image on a registry host is pulled on
// demand, so it is skipped and never reported missing; the engine is not asked
// about it. An image with no registry host can come only from the engine, so
// the engine must hold it (gt-wvicts).
func (e runnerEngineSidecar) checkImage(ctx context.Context, kubectl update.RunFunc, label, image string) (string, error) {
	if host := imageRegistryHost(image); host != "" {
		return fmt.Sprintf("label %s: image %s is pulled on demand from %s, not checked", label, image, host), nil
	}
	exit, err := e.execEngine(ctx, kubectl, "image", "inspect", image)
	if err != nil {
		return "", fmt.Errorf("asking the engine %s whether it holds image %s of label %s: %w", e.image, image, label, err)
	}
	if exit != 0 {
		return "", fmt.Errorf("label %s names image %s, which has no registry host, and the engine %s does not hold it", label, image, e.image)
	}
	return fmt.Sprintf("label %s: the engine holds image %s", label, image), nil
}
