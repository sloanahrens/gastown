package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/update"
)

// planDeferDryRun reports whether a failed server-side dry run of a phase W file may wait
// for phase P: the file holds only objects grants covers, its client dry run passes, and
// the apply identity is denied create on each object's resource. Any error names the file.
func planDeferDryRun(ctx context.Context, kube update.RunFunc, kubeconfig, dir string, file planRecordFile, grants map[string]bool) (string, bool, error) {
	if file.Phase != planPhaseWorkloads || len(grants) == 0 {
		return "", false, nil
	}
	path := filepath.Join(dir, file.Name)
	body, err := os.ReadFile(path)
	if err != nil {
		return "", false, fmt.Errorf("gt town cluster plan: cannot read %s to defer its dry run: %w", file.Name, err)
	}
	objects, granted, err := planFileGrants(body, grants)
	if err != nil {
		return "", false, fmt.Errorf("gt town cluster plan: %s: %w", file.Name, err)
	}
	if !granted {
		return "", false, nil
	}
	_, exit, err := kube(ctx, "", nil, "kubectl", "--kubeconfig", kubeconfig, "apply", "--dry-run=client", "-f", path)
	if err != nil {
		return "", false, fmt.Errorf("gt town cluster plan: the client dry run of %s could not run: %w", file.Name, err)
	}
	if exit != 0 {
		return "", false, nil
	}
	var kinds, checked []string
	for _, object := range objects {
		kind := object.Group + "/" + object.Resource
		if !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
		resource := object.Resource
		if object.Group != "" {
			resource += "." + object.Group
		}
		if key := resource + " " + object.Namespace; !slices.Contains(checked, key) {
			checked = append(checked, key)
			out, exit, err := kube(ctx, "", nil, "kubectl", "--kubeconfig", kubeconfig, "auth", "can-i", "create", resource, "-n", object.Namespace)
			if err != nil {
				return "", false, fmt.Errorf("gt town cluster plan: the auth can-i check of %s for %s could not run: %w", resource, file.Name, err)
			}
			if exit != 1 || strings.TrimSpace(out) != "no" {
				return "", false, nil
			}
		}
	}
	return "server-side dry run deferred: the plan's deployer-apply Role grants " + strings.Join(kinds, ", ") + ", applied at phase P", true, nil
}
