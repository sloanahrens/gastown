package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/update"
)

// errPlanAbsent reports a Deployment the cluster does not hold: a get of it exits
// non-zero with kubectl's NotFound text.
var errPlanAbsent = errors.New("the cluster does not hold the daemon Deployment")

// planDaemonTemplateChanges reports whether the planned daemon Deployment's pod
// template differs from the one the cluster holds. Both come from the server, so
// defaulted fields match: the dry run names the namespace the held one is read in.
// A Deployment the cluster does not hold changes no pod, so it reads false.
func planDaemonTemplateChanges(ctx context.Context, kube update.RunFunc, kubeconfig, dir string, file planRecordFile) (bool, error) {
	dry := []string{"--kubeconfig", kubeconfig, "apply", "--dry-run=server"}
	if file.ServerSide {
		dry = append(dry, "--server-side")
	}
	dry = append(dry, "-o", "json", "-f", filepath.Join(dir, file.Name))
	namespace, planned, err := planDaemonRead(ctx, kube, dry, false)
	if err != nil {
		return false, err
	}
	get := []string{"--kubeconfig", kubeconfig, "get", "deployment", k8sdaemon.Name, "-n", namespace, "-o", "json"}
	_, held, err := planDaemonRead(ctx, kube, get, true)
	if errors.Is(err, errPlanAbsent) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !reflect.DeepEqual(planned, held), nil
}

// planDaemonRead runs one kubectl call and reads its output as a single JSON object
// with a namespace and a spec.template. A failed run, a non-zero exit (unless absentOK
// and the output is NotFound) or any other answer is an error naming the call, never
// its output.
func planDaemonRead(ctx context.Context, kube update.RunFunc, args []string, absentOK bool) (string, map[string]any, error) {
	call := "kubectl " + strings.Join(args, " ")
	out, exit, err := kube(ctx, "", nil, "kubectl", args...)
	switch {
	case err != nil:
		return "", nil, fmt.Errorf("gt town cluster plan: %s could not run: %w", call, err)
	case exit != 0 && absentOK && strings.Contains(out, "(NotFound)"):
		return "", nil, errPlanAbsent
	case exit != 0:
		return "", nil, fmt.Errorf("gt town cluster plan: %s exited %d", call, exit)
	}
	var object struct {
		Metadata struct {
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		Spec struct {
			Template map[string]any `json:"template"`
		} `json:"spec"`
	}
	if json.Unmarshal([]byte(out), &object) != nil || object.Spec.Template == nil || object.Metadata.Namespace == "" {
		return "", nil, fmt.Errorf("gt town cluster plan: %s printed no single JSON object with a namespace and spec.template", call)
	}
	return object.Metadata.Namespace, object.Spec.Template, nil
}
