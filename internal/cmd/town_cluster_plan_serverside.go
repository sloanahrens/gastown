package cmd

import (
	"context"
	"fmt"

	"github.com/steveyegge/gastown/internal/update"
)

// planServerSideCreate reports whether a planned object's dry run is server-side: true
// only for a Role or ClusterRole the cluster lacks, and an error when that read fails.
func planServerSideCreate(ctx context.Context, kube update.RunFunc, read planLiveDeployment) (bool, error) {
	// A client-side create carries no name, which deployer-policy's resourceNames rule
	// refuses. Not verified: how a later client-side apply treats such a Role, which has
	// no last-applied annotation (the plan skips that warning, gt-96pctr).
	resource, cluster := "role/"+read.Name, false
	if read.Kind == clusterRoleKind && read.Name != planPolicyName {
		resource, cluster = "clusterrole/"+read.Name, true
	} else if read.Kind != roleKind {
		return false, nil
	}
	_, absent, err := readLiveObject(ctx, clusterDriftDeps{kubectl: kube}, resource, read.Namespace, cluster)
	if err != nil {
		return false, fmt.Errorf("gt town cluster plan: cannot read the live %s, so no plan was written: %w", resource, err)
	}
	return absent, nil
}
