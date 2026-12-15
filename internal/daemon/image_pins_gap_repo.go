package daemon

import (
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/rig"
)

// imagePinsGapRepo names the gt source rig's Forgejo owner and repository, whose
// images run holds the guard's note. gt-t5lpkq calls it; refusals never echo the URL.
func (d *Daemon) imagePinsGapRepo() (owner, repo string, err error) {
	fc := rig.ResolveForgejoConfigIn(d.repoFileOpener(), d.config.TownRoot, rebuildGTSourceRig)
	if fc != nil && strings.TrimSpace(fc.RemoteURL) != "" {
		if owner, repo, err = land.RepoFromRemoteURL(fc.RemoteURL); err == nil {
			return owner, repo, nil
		}
	}
	return "", "", fmt.Errorf("rig %s: its merge_queue.forgejo remote_url does not name an owner and repository", rebuildGTSourceRig)
}
