package cmd

import (
	"context"
	"fmt"

	"github.com/steveyegge/gastown/internal/update"
)

// planServerSideCreate reports whether a phase P Role or ClusterRole the cluster lacks
// is dry-run server-side: a client-side create carries no name, which deployer-policy's
// resourceNames rule refuses. Other objects make no call. Not verified: how a later
// client-side apply treats such a Role (gt-96pctr).
func planServerSideCreate(ctx context.Context, kube update.RunFunc, read planLiveDeployment) (bool, error) {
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
