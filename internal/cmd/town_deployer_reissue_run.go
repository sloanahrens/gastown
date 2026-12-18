package cmd

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// forwardedServer is the control cluster's API address through the local forward.
const forwardedServer = "https://127.0.0.1:64459"

// identityResult is one identity's not-after, zero when its reissue did not finish.
type identityResult struct {
	id       deployercred.Identity
	notAfter time.Time
}

// runReissue is the break-glass window: it fetches the admin kubeconfig into dir,
// reads the cluster CA from it and reissues ids in order. The file is closed on
// every exit, and a Close error is joined to err. A failing identity stops the run.
func runReissue(ctx context.Context, env reissueEnv, fetch deployerreissue.Fetcher, clusterCA func(kubeconfigPath string) ([]byte, error), dir string, ids []deployercred.Identity, stamp string) (results []identityResult, err error) {
	results = make([]identityResult, len(ids))
	for i, id := range ids {
		results[i].id = id
	}
	bg, err := deployerreissue.Fetch(ctx, fetch, dir)
	if err != nil {
		return results, err
	}
	defer func() { err = errors.Join(err, bg.Close()) }()
	if env.CA, err = clusterCA(bg.Path()); err != nil {
		return results, fmt.Errorf("read the cluster CA: %w", err)
	}
	env.Server = forwardedServer
	for i, id := range ids {
		if results[i].notAfter, err = reissueIdentity(ctx, env, id, stamp); err != nil {
			return results, err
		}
	}
	return results, nil
}
