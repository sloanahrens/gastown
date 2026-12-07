package daemon

import (
	"context"
	"fmt"

	agentconfig "github.com/steveyegge/gastown/internal/config"
)

// librarySeedAlertKey is the alert key of claim's library seed in namespace.
func librarySeedAlertKey(namespace, claim string) string {
	return "library-seed:" + namespace + "/" + claim
}

// librarySeedPass seeds claim in each namespace the trim found it in, in apply
// mode, when a profile mounting it names cache_libraries. A failure raises one
// item with the error, cleared by the next success; the trim's verdict is unchanged.
func (d *Daemon) librarySeedPass(ctx context.Context, kubeconfig string, profiles map[string]agentconfig.SandboxProfile, claim cacheTrimClaim, image string, namespaces []string, apply bool) {
	configured := false
	for _, p := range profiles {
		configured = configured || (p.Driver == agentconfig.SandboxDriverKubernetes && p.KubernetesCacheClaim == claim.ClaimName && p.CacheLibraries != nil)
	}
	if !apply || !configured {
		return
	}
	for _, namespace := range namespaces {
		key := librarySeedAlertKey(namespace, claim.ClaimName)
		err := d.librarySeedClaim(ctx, kubeconfig, claim, image, namespace)
		if err == nil {
			d.cacheTrimClearAlert(ctx, key, "the library seed of the claim "+claim.ClaimName+" succeeded")
			continue
		}
		d.cacheTrimLogf("disk_maintenance: cache trim: the library seed of %s in %s failed: %v", claim.ClaimName, namespace, err)
		d.cacheTrimNoOp.markAlertOpen(key) // marked before the send, as cacheTrimReportStuckPull does
		message := fmt.Sprintf("the library seed of the cache claim %s in %s failed: %v; the cache trim is not affected", claim.ClaimName, namespace, err)
		if sendErr := d.escalateAlertSeverityCtx(ctx, cacheTrimAlertSeverity, key, "cache_trim", message); sendErr != nil {
			d.cacheTrimLogf("disk_maintenance: cache trim: the alert for the library seed of %s in %s was not sent: %v", claim.ClaimName, namespace, sendErr)
		}
	}
}
