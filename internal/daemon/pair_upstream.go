package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/templates"
)

// upstreamWarnHeld is the upstream-warning item the rig held on the last pass.
func upstreamWarnHeld(prev []attention.Item, rig string) []attention.Item {
	for _, it := range prev {
		if it.Kind == attention.KindDeployPairUpstreamWarn && it.Rig == rig {
			return []attention.Item{it}
		}
	}
	return nil
}

// upstreamWarnItems is the rig's upstream-warning item: raised when the newest
// images build's log holds the preflight's warning about docker-mirror's recovery
// source, and gone only when that log was read and lacks it. An empty listing keeps
// a held item, and a read that fails keeps it and adds the unreadable item, so an
// unread rig never looks clean. It has no caller until the collector lands.
func upstreamWarnItems(ctx context.Context, r pairReadyRig, prev []attention.Item) []attention.Item {
	run, log, empty, err := newestImagesBuildLog(ctx, r, "for the upstream warning")
	if err != nil {
		held := upstreamWarnHeld(prev, r.Rig)
		if empty && len(held) == 0 {
			return nil
		}
		return append(held, pairReadyUnreadableItem(r.Rig, err))
	}
	i := strings.Index(log, templates.SweepDockerUpstreamWarningMarker)
	if i < 0 {
		return nil
	}
	full, _, _ := strings.Cut(log[i:], "\n")
	key := "deploy-pair-upstream-warn:" + r.Rig + ":cannot-check"
	if strings.HasPrefix(full, templates.SweepDockerUpstreamWarningMarker+" "+templates.SweepDockerUpstreamImage+" "+templates.SweepDockerUpstreamNotServed) {
		key = "deploy-pair-upstream-warn:" + r.Rig + ":not-served"
	}
	line := full
	// The 300-byte cut may split a rune; ToValidUTF8 drops that partial rune.
	line = strings.ToValidUTF8(line[:min(len(line), 300)], "")
	return []attention.Item{{
		Key: key, Kind: attention.KindDeployPairUpstreamWarn, Severity: attention.SeverityLow, Rig: r.Rig, SHA: run.CommitSHA,
		Summary: fmt.Sprintf("images build %s: %s", run.CommitSHA[:min(12, len(run.CommitSHA))], line),
	}}
}
